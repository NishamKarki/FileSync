// Author: Rabindra Neupane
//
// HTTPS/mTLS peer server wiring discovery, device registry, chunk inventory,
// metadata pull, whole-file upload, and incremental transfer routes.

package network

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PingResponse exposes a peer's public name, coordinator flag, and CA
// fingerprint during unauthenticated LAN discovery.
type PingResponse struct {
	Success       bool   `json:"success"`
	Message       string `json:"message"`
	DeviceName    string `json:"deviceName"`
	Coordinator   bool   `json:"coordinator"`
	CAFingerprint string `json:"caFingerprint,omitempty"`
}

// ValidateRelativeFilePath verifies that rawRelPath is a clean forward-slash
// relative workspace path free of traversal tokens, colons, or backslashes.
func ValidateRelativeFilePath(rawRelPath string) (string, error) {
	if rawRelPath == "" || strings.ContainsAny(rawRelPath, ":\x00\\") {
		return "", fmt.Errorf("invalid relative file path")
	}
	if strings.HasPrefix(rawRelPath, "/") {
		return "", fmt.Errorf("relative file path must not start with /")
	}

	pathParts := strings.Split(rawRelPath, "/")
	for _, partSegment := range pathParts {
		if partSegment == "" || partSegment == "." || partSegment == ".." {
			return "", fmt.Errorf("invalid relative file path segment")
		}
	}
	return strings.Join(pathParts, "/"), nil
}

// isLowercaseDigest confirms that digestText encodes 32 lowercase SHA-256 hex bytes.
func isLowercaseDigest(digestText string) bool {
	decodedHash, hexErr := hex.DecodeString(digestText)
	return hexErr == nil && len(decodedHash) == sha256.Size && digestText == strings.ToLower(digestText)
}

// validateFileMetadata enforces path safety, version bounds, chunk-count
// arithmetic, lowercase SHA-256 formatting, and a registered 16-byte device ID.
func validateFileMetadata(metaSpecObj FileMetadata) error {
	cleanRelPath, relPathErr := ValidateRelativeFilePath(metaSpecObj.FileName)
	if relPathErr != nil || cleanRelPath != metaSpecObj.FileName || metaSpecObj.FileID != metaSpecObj.FileName {
		return fmt.Errorf("Invalid file identity: expected a safe relative file path and matching file ID")
	}
	if metaSpecObj.Version < 1 {
		return fmt.Errorf("Invalid version metadata")
	}
	if metaSpecObj.FileSize < 0 || metaSpecObj.ChunkSize <= 0 {
		return fmt.Errorf("Invalid file or chunk size")
	}

	// Verify chunk count matches declared file size and chunk byte size.
	expectedBlockCount := metaSpecObj.FileSize / metaSpecObj.ChunkSize
	if metaSpecObj.FileSize%metaSpecObj.ChunkSize != 0 {
		expectedBlockCount++
	}
	if int64(len(metaSpecObj.ChunkHashes)) != expectedBlockCount {
		return fmt.Errorf("Chunk count does not match file size")
	}

	if !isLowercaseDigest(metaSpecObj.FileHash) {
		return fmt.Errorf("Invalid file SHA-256 hash")
	}
	if metaSpecObj.BaseHash != "" && !isLowercaseDigest(metaSpecObj.BaseHash) {
		return fmt.Errorf("Invalid base SHA-256 hash")
	}

	// Require a 16-byte lowercase hex registered sender device ID.
	devIdBytes, hexErr := hex.DecodeString(metaSpecObj.DeviceID)
	if hexErr != nil || len(devIdBytes) != 16 || metaSpecObj.DeviceID != strings.ToLower(metaSpecObj.DeviceID) {
		return fmt.Errorf("A persistent registered sender deviceId is required; update both peers")
	}

	for _, blockDigest := range metaSpecObj.ChunkHashes {
		if !isLowercaseDigest(blockDigest) {
			return fmt.Errorf("Invalid chunk SHA-256 hash")
		}
	}

	if metaSpecObj.FileSize == 0 {
		emptyFileSum := sha256.Sum256(nil)
		if metaSpecObj.FileHash != hex.EncodeToString(emptyFileSum[:]) {
			return fmt.Errorf("Invalid empty file hash")
		}
	}
	return nil
}

// handleDiscoveryPing responds to /ping probes with public device name,
// coordinator visibility, and CA fingerprint when acting as coordinator.
func handleDiscoveryPing(respWriter http.ResponseWriter, _ *http.Request, peerRegistryRef *DeviceRegistry) {
	respWriter.Header().Set("Content-Type", "application/json")
	localHostTitle, hostnameErr := os.Hostname()
	if hostnameErr != nil {
		localHostTitle = "Unknown Device"
	}

	pingReplyObj := PingResponse{
		Success:    true,
		Message:    "FileSync Client is Online",
		DeviceName: localHostTitle,
	}
	if peerRegistryRef != nil {
		regStatusSnap := peerRegistryRef.Status()
		if regStatusSnap.DeviceName != "" {
			pingReplyObj.DeviceName = regStatusSnap.DeviceName
		}
		pingReplyObj.Coordinator = regStatusSnap.Coordinator && regStatusSnap.Discoverable
		if regStatusSnap.Coordinator {
			pingReplyObj.CAFingerprint = peerRegistryRef.CAFingerprint()
		}
	}
	json.NewEncoder(respWriter).Encode(pingReplyObj)
}

// fileMetadataHandler serves GET /files/metadata?name=<file> over mTLS for
// peer pull operations.
func fileMetadataHandler(metaLookupFn func(string) (FileMetadata, error), peerRegistryRef *DeviceRegistry) http.HandlerFunc {
	return func(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
		if inboundHttpReq.Method != http.MethodGet {
			respWriter.Header().Set("Allow", http.MethodGet)
			http.Error(respWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, authErr := authenticatePeerMTLS(peerRegistryRef, inboundHttpReq, ""); authErr != nil {
			http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
			return
		}
		if metaLookupFn == nil {
			http.Error(respWriter, "File metadata pull unavailable", http.StatusServiceUnavailable)
			return
		}

		// Confine metadata queries to a single filename without path separators.
		requestedFileName := inboundHttpReq.URL.Query().Get("name")
		if requestedFileName == "" || requestedFileName == "." || requestedFileName == ".." || strings.ContainsAny(requestedFileName, "/\\:\x00") {
			http.Error(respWriter, "Invalid file name", http.StatusBadRequest)
			return
		}

		metaSnapshot, lookupErr := metaLookupFn(requestedFileName)
		if lookupErr != nil {
			http.Error(respWriter, lookupErr.Error(), http.StatusNotFound)
			return
		}
		writeTransferJSON(respWriter, metaSnapshot)
	}
}

// StartServer binds listenPortStr in the current working directory and runs
// the FileSync HTTPS/mTLS server until callerCancelCtx cancels.
// Author: Rabindra Neupane / Nisham Karki
func StartServer(
	callerCancelCtx context.Context,
	listenPortStr string,
	applyTransferFn func(FileMetadata, string, ReceivedTransferStats) error,
	peerRegistryRef *DeviceRegistry,
	onAcceptedFn func(),
	metaLookupHooks ...func(string) (FileMetadata, error),
) {
	workingRootDir, cwdErr := os.Getwd()
	if cwdErr != nil {
		fmt.Println("Cannot locate transfer storage:", cwdErr)
		return
	}
	tcpListener, listenErr := net.Listen("tcp", ":"+listenPortStr)
	if listenErr != nil {
		fmt.Println("Network server error:", listenErr)
		return
	}
	StartServerAtRoot(callerCancelCtx, tcpListener, workingRootDir, applyTransferFn, peerRegistryRef, onAcceptedFn, metaLookupHooks...)
}

// StartServerAtRoot mounts all FileSync HTTP handlers onto tcpListener under
// projectRootDir and serves mTLS connections with graceful shutdown support.
func StartServerAtRoot(
	callerCancelCtx context.Context,
	tcpListener net.Listener,
	projectRootDir string,
	applyTransferFn func(FileMetadata, string, ReceivedTransferStats) error,
	peerRegistryRef *DeviceRegistry,
	onAcceptedFn func(),
	metaLookupHooks ...func(string) (FileMetadata, error),
) {
	chunkIndexRef := peerRegistryRef.ChunkFileIndex()
	if chunkIndexRef == nil {
		chunkIndexRef = NewChunkFileIndex(filepath.Join(projectRootDir, "File Chunks"))
		if peerRegistryRef != nil {
			peerRegistryRef.SetChunkFileIndex(chunkIndexRef)
		}
	}

	httpRouteMux := http.NewServeMux()
	httpRouteMux.HandleFunc("/ping", func(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
		handleDiscoveryPing(respWriter, inboundHttpReq, peerRegistryRef)
	})
	if peerRegistryRef != nil {
		httpRouteMux.HandleFunc("/chunks/report", peerRegistryRef.receiveChunkInventory)
		httpRouteMux.HandleFunc("/chunks/locations", peerRegistryRef.locatePeerChunk)
		httpRouteMux.Handle("/devices", peerRegistryRef.Handler())
		httpRouteMux.Handle("/devices/", peerRegistryRef.Handler())
	}
	httpRouteMux.HandleFunc("/chunks/data", chunkDataHandler(projectRootDir, peerRegistryRef, chunkIndexRef))

	var metaLookupFn func(string) (FileMetadata, error)
	if len(metaLookupHooks) > 0 {
		metaLookupFn = metaLookupHooks[0]
	}
	httpRouteMux.HandleFunc("/files/metadata", fileMetadataHandler(metaLookupFn, peerRegistryRef))
	httpRouteMux.Handle("/file", NewWholeFileSendHandler(projectRootDir, applyTransferFn, onAcceptedFn, peerRegistryRef, chunkIndexRef))
	httpRouteMux.Handle("/transfer/", NewTransferHandlerWithContext(callerCancelCtx, projectRootDir, applyTransferFn, onAcceptedFn, peerRegistryRef, chunkIndexRef))

	fmt.Println("FileSync HTTPS/mTLS Server Starting...", tcpListener.Addr().String())
	fmt.Println("Listening on port:", tcpListener.Addr().String())

	httpServerInst := &http.Server{
		Handler:           httpRouteMux,
		TLSConfig:         peerRegistryRef.ServerTLSConfig(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       90 * time.Second,
	}

	// Shut down the HTTP server gracefully when callerCancelCtx ends.
	serverExitChan := make(chan struct{})
	defer close(serverExitChan)
	go func() {
		select {
		case <-callerCancelCtx.Done():
		case <-serverExitChan:
			return
		}
		shutTimedCtx, cancelShutFn := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelShutFn()
		httpServerInst.Shutdown(shutTimedCtx)
	}()

	if serveErr := httpServerInst.ServeTLS(tcpListener, "", ""); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		fmt.Println("Network server error:", serveErr)
	}
}
