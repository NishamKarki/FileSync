// Author: Rabindra Neupane

// The peer HTTP server exposes discovery, transfer, and registry routes.
// Authenticated operations check the peer identity before using request metadata.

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

// PingResponse describes a node's public identity, coordinator role, and CA fingerprint.
//
// This response is used during LAN discovery so other FileSync installations
// can identify reachable peers without exposing private registration material.
type PingResponse struct {
	Success       bool   `json:"success"`
	Message       string `json:"message"`
	DeviceName    string `json:"deviceName"`
	Coordinator   bool   `json:"coordinator"`
	CAFingerprint string `json:"caFingerprint,omitempty"`
}

// handleDiscoveryPing returns the public identity information used by FileSync's LAN
// discovery process.
func handleDiscoveryPing(httpResponseWriter http.ResponseWriter, _ *http.Request, discoveryPingRegistry *DeviceRegistry) {
	httpResponseWriter.Header().Set("Content-Type", "application/json")

	// Fall back to the operating-system hostname when registry state is unavailable.
	serverHostName, operationHostnameError := os.Hostname()
	if operationHostnameError != nil {
		serverHostName = "Unknown Device"
	}
	pingResponseReply := PingResponse{
		Success:    true,
		Message:    "FileSync Client is Online",
		DeviceName: serverHostName,
	}

	/*
		When registry state is available, prefer its configured display name and
		expose coordinator information only when discovery is enabled.
	*/
	if discoveryPingRegistry != nil {
		discoveryPingSt := discoveryPingRegistry.Status()
		if discoveryPingSt.DeviceName != "" {
			pingResponseReply.DeviceName = discoveryPingSt.DeviceName
		}
		pingResponseReply.Coordinator = discoveryPingSt.Coordinator && discoveryPingSt.Discoverable
		if discoveryPingSt.Coordinator {
			pingResponseReply.CAFingerprint = discoveryPingRegistry.CAFingerprint()
		}
	}

	json.NewEncoder(httpResponseWriter).Encode(pingResponseReply)
}

// StartServer binds the configured TCP port and launches the FileSync HTTPS/mTLS server.
//
// Reconstruction implementation: Nisham Karki.
// Network integration: Rabindra Neupane.
func StartServer(activeRequestContext context.Context, startServerPort string, serverCompleteTransfer func(FileMetadata, string, ReceivedTransferStats) error, startServerRegistry *DeviceRegistry, serverTransferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	// Use the current project directory as the root for FileSync network storage.
	serverRootDir, operationGetwdError := os.Getwd()
	if operationGetwdError != nil {
		fmt.Println("Cannot locate transfer storage:", operationGetwdError)
		return
	}

	// Bind the requested TCP port before handing the listener to the TLS server.
	startServerLn, operationGetwdError := net.Listen("tcp", ":"+startServerPort)
	if operationGetwdError != nil {
		fmt.Println("Network server error:", operationGetwdError)
		return
	}

	StartServerAtRoot(activeRequestContext, startServerLn, serverRootDir, serverCompleteTransfer, startServerRegistry, serverTransferAccepted, getFileMetadata...)
}

// StartServerAtRoot wires all FileSync HTTP routes and serves TLS over the provided listener.
//
// This function connects discovery, device registration, chunk lookup,
// metadata requests, whole-file transfer, and incremental chunk transfer
// handlers to one shared mTLS-enabled HTTP server.
func StartServerAtRoot(activeRequestContext context.Context, registeredEventListener net.Listener, serverRootDir string, serverCompleteTransfer func(FileMetadata, string, ReceivedTransferStats) error, atRootRegistry *DeviceRegistry, serverTransferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	/*
		Use the registry's existing chunk index when available. Otherwise create
		one from the local File Chunks directory and attach it to the registry.
	*/
	serverChunkIdx := atRootRegistry.ChunkFileIndex()
	if serverChunkIdx == nil {
		serverChunkIdx = NewChunkFileIndex(filepath.Join(serverRootDir, "File Chunks"))
		if atRootRegistry != nil {
			atRootRegistry.SetChunkFileIndex(serverChunkIdx)
		}
	}

	// Register the public discovery endpoint.
	serveMuxMux := http.NewServeMux()
	serveMuxMux.HandleFunc("/ping", func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		handleDiscoveryPing(httpResponseWriter, incomingHTTPRequest, atRootRegistry)
	})

	/*
		Registry-dependent endpoints expose chunk inventory, chunk locations,
		device registration, heartbeats, and revocation updates.
	*/
	if atRootRegistry != nil {
		serveMuxMux.HandleFunc("/chunks/report", atRootRegistry.receiveChunkInventory)
		serveMuxMux.HandleFunc("/chunks/locations", atRootRegistry.locatePeerChunk)
		serveMuxMux.Handle("/devices", atRootRegistry.Handler())
		serveMuxMux.Handle("/devices/", atRootRegistry.Handler())
	}

	// Serve verified chunk data to authorized peers.
	serveMuxMux.HandleFunc("/chunks/data", chunkDataHandler(serverRootDir, atRootRegistry, serverChunkIdx))

	// Use the optional application callback for peer metadata requests.
	var serverMetaLookup func(string) (FileMetadata, error)
	if len(getFileMetadata) > 0 {
		serverMetaLookup = getFileMetadata[0]
	}

	serveMuxMux.HandleFunc("/files/metadata", fileMetadataHandler(serverMetaLookup, atRootRegistry))

	// Whole-file transfer is retained for comparison/benchmark operation.
	serveMuxMux.Handle("/file", NewWholeFileSendHandler(serverRootDir, serverCompleteTransfer, serverTransferAccepted, atRootRegistry, serverChunkIdx))

	// Normal incremental synchronization uses the staged chunk-transfer routes.
	serveMuxMux.Handle("/transfer/", NewTransferHandlerWithContext(activeRequestContext, serverRootDir, serverCompleteTransfer, serverTransferAccepted, atRootRegistry, serverChunkIdx))

	fmt.Println("FileSync HTTPS/mTLS Server Starting...", registeredEventListener.Addr().String())
	fmt.Println("Listening on port:", registeredEventListener.Addr().String())

	/*
		The registry supplies the TLS configuration used to authenticate FileSync
		peers. Server timeouts prevent stalled clients from holding connections
		indefinitely.
	*/
	atRootSrv := &http.Server{
		Handler:           serveMuxMux,
		TLSConfig:         atRootRegistry.ServerTLSConfig(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       90 * time.Second,
	}

	/*
		Watch the application context and gracefully shut down the HTTP server
		when FileSync exits. doneCh prevents the goroutine from shutting down a
		server that has already returned normally.
	*/
	serverDoneCh := make(chan struct{})
	defer close(serverDoneCh)
	go func() {
		select {
		case <-activeRequestContext.Done():
		case <-serverDoneCh:
			return
		}
		serverShutCtx, cancelActiveRequest := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelActiveRequest()
		atRootSrv.Shutdown(serverShutCtx)
	}()

	// ServeTLS uses the certificates already supplied through the TLSConfig.
	if serveTLSError := atRootSrv.ServeTLS(registeredEventListener, "", ""); serveTLSError != nil && !errors.Is(serveTLSError, http.ErrServerClosed) {
		fmt.Println("Network server error:", serveTLSError)
	}
}

// ValidateRelativeFilePath verifies that serverRawPath is a clean forward-slash relative path inside Synced Files.
//
// It rejects absolute paths, Windows-style separators, drive/colon syntax,
// null bytes, and traversal segments before a network-supplied path can be used.
func ValidateRelativeFilePath(serverRawPath string) (string, error) {
	// Reject empty paths and characters that could escape the intended file namespace.
	if serverRawPath == "" || strings.ContainsAny(serverRawPath, ":\x00\\") {
		return "", fmt.Errorf("invalid relative file path")
	}
	if strings.HasPrefix(serverRawPath, "/") {
		return "", fmt.Errorf("relative file path must not start with /")
	}

	// Validate every path component independently to block traversal sequences.
	filePathSegments := strings.Split(serverRawPath, "/")
	for _, rangeValueSeg := range filePathSegments {
		if rangeValueSeg == "" || rangeValueSeg == "." || rangeValueSeg == ".." {
			return "", fmt.Errorf("invalid relative file path segment")
		}
	}

	return strings.Join(filePathSegments, "/"), nil
}

// isLowercaseDigest checks that a digest is exactly one lowercase SHA-256 value
// encoded as hexadecimal text.
func isLowercaseDigest(lowercaseDigestVal string) bool {
	rawInputBytes, decodeStringError := hex.DecodeString(lowercaseDigestVal)
	return decodeStringError == nil && len(rawInputBytes) == sha256.Size && lowercaseDigestVal == strings.ToLower(lowercaseDigestVal)
}

// validateFileMetadata enforces path safety, version bounds, size/chunk consistency, and SHA-256 formatting.
//
// Metadata is validated before FileSync trusts chunk indexes, file paths,
// sender identity, or expected integrity hashes supplied over the network.
func validateFileMetadata(fileMetadataMeta FileMetadata) error {
	// FileName and FileID must describe the same safe relative path.
	serverCleanPath, validateRelativeError := ValidateRelativeFilePath(fileMetadataMeta.FileName)
	if validateRelativeError != nil || serverCleanPath != fileMetadataMeta.FileName || fileMetadataMeta.FileID != fileMetadataMeta.FileName {
		return fmt.Errorf("Invalid file identity: expected a safe relative file path and matching file ID")
	}

	// Versions begin at one and file/chunk sizes must be internally valid.
	if fileMetadataMeta.Version < 1 {
		return fmt.Errorf("Invalid version metadata")
	}
	if fileMetadataMeta.FileSize < 0 || fileMetadataMeta.ChunkSize <= 0 {
		return fmt.Errorf("Invalid file or chunk size")
	}

	/*
		Calculate how many fixed-size chunks the declared file should contain.
		The final chunk may be shorter when the file size is not evenly divisible.
	*/
	serverExpectedChunks := fileMetadataMeta.FileSize / fileMetadataMeta.ChunkSize
	if fileMetadataMeta.FileSize%fileMetadataMeta.ChunkSize != 0 {
		serverExpectedChunks++
	}
	if int64(len(fileMetadataMeta.ChunkHashes)) != serverExpectedChunks {
		return fmt.Errorf("Chunk count does not match file size")
	}

	// Whole-file and optional base hashes must be canonical lowercase SHA-256 values.
	if !isLowercaseDigest(fileMetadataMeta.FileHash) {
		return fmt.Errorf("Invalid file SHA-256 hash")
	}
	if fileMetadataMeta.BaseHash != "" && !isLowercaseDigest(fileMetadataMeta.BaseHash) {
		return fmt.Errorf("Invalid base SHA-256 hash")
	}

	/*
		Require the sender to provide a persistent 16-byte registered device ID,
		encoded in lowercase hexadecimal form.
	*/
	serverDevBytes, decodeStringError := hex.DecodeString(fileMetadataMeta.DeviceID)
	if decodeStringError != nil || len(serverDevBytes) != 16 || fileMetadataMeta.DeviceID != strings.ToLower(fileMetadataMeta.DeviceID) {
		return fmt.Errorf("A persistent registered sender deviceId is required; update both peers")
	}

	// Validate every ordered chunk digest before the transfer protocol uses it.
	for _, rangeValueH := range fileMetadataMeta.ChunkHashes {
		if !isLowercaseDigest(rangeValueH) {
			return fmt.Errorf("Invalid chunk SHA-256 hash")
		}
	}

	// Empty files must use SHA-256 of an empty byte sequence as their whole-file hash.
	if fileMetadataMeta.FileSize == 0 {
		serverEmptyDigest := sha256.Sum256(nil)
		if fileMetadataMeta.FileHash != hex.EncodeToString(serverEmptyDigest[:]) {
			return fmt.Errorf("Invalid empty file hash")
		}
	}

	return nil
}

// fileMetadataHandler creates the authenticated endpoint used by peers to
// request the current metadata for a named synchronized file.
func fileMetadataHandler(metadataHandlerLookup func(string) (FileMetadata, error), metadataHandlerRegistry *DeviceRegistry) http.HandlerFunc {
	return func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		// Metadata retrieval is read-only and therefore accepts GET requests only.
		if incomingHTTPRequest.Method != http.MethodGet {
			httpResponseWriter.Header().Set("Allow", http.MethodGet)
			http.Error(httpResponseWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Require a valid authorized FileSync peer certificate before exposing metadata.
		if _, authenticatePeerError := authenticatePeerMTLS(metadataHandlerRegistry, incomingHTTPRequest, ""); authenticatePeerError != nil {
			http.Error(httpResponseWriter, authenticatePeerError.Error(), http.StatusUnauthorized)
			return
		}

		if metadataHandlerLookup == nil {
			http.Error(httpResponseWriter, "File metadata pull unavailable", http.StatusServiceUnavailable)
			return
		}

		/*
			This endpoint intentionally accepts a single file name rather than an
			arbitrary path, preventing metadata requests from escaping the intended
			synchronized-file namespace.
		*/
		serverTargetName := incomingHTTPRequest.URL.Query().Get("name")
		if serverTargetName == "" || serverTargetName == "." || serverTargetName == ".." || strings.ContainsAny(serverTargetName, "/\\:\x00") {
			http.Error(httpResponseWriter, "Invalid file name", http.StatusBadRequest)
			return
		}

		// Ask the application layer for the current metadata snapshot.
		metadataHandlerMeta, operationLookupError := metadataHandlerLookup(serverTargetName)
		if operationLookupError != nil {
			http.Error(httpResponseWriter, operationLookupError.Error(), http.StatusNotFound)
			return
		}

		writeTransferJSON(httpResponseWriter, metadataHandlerMeta)
	}
}
