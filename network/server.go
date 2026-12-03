// Author: Rabindra Neupane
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
type PingResponse struct {
	Success       bool   `json:"success"`
	Message       string `json:"message"`
	DeviceName    string `json:"deviceName"`
	Coordinator   bool   `json:"coordinator"`
	CAFingerprint string `json:"caFingerprint,omitempty"`
}

func pingHandler(w http.ResponseWriter, _ *http.Request, registry *DeviceRegistry) {
	w.Header().Set("Content-Type", "application/json")

	hostName, err := os.Hostname()
	if err != nil {
		hostName = "Unknown Device"
	}
	reply := PingResponse{
		Success:    true,
		Message:    "FileSync Client is Online",
		DeviceName: hostName,
	}
	if registry != nil {
		st := registry.Status()
		if st.DeviceName != "" {
			reply.DeviceName = st.DeviceName
		}
		reply.Coordinator = st.Coordinator && st.Discoverable
		if st.Coordinator {
			reply.CAFingerprint = registry.CAFingerprint()
		}
	}
	json.NewEncoder(w).Encode(reply)
}

// StartServer binds the configured TCP port and launches the FileSync HTTPS/mTLS server.
// Reconstruction implementation: Nisham Karki. Network integration: Rabindra Neupane.
func StartServer(ctx context.Context, port string, completeTransfer func(FileMetadata, string, ReceivedTransferStats) error, registry *DeviceRegistry, transferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	rootDir, err := os.Getwd()
	if err != nil {
		fmt.Println("Cannot locate transfer storage:", err)
		return
	}
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		fmt.Println("Network server error:", err)
		return
	}
	StartServerAtRoot(ctx, ln, rootDir, completeTransfer, registry, transferAccepted, getFileMetadata...)
}

// StartServerAtRoot wires all FileSync HTTP routes and serves TLS over the provided listener.
func StartServerAtRoot(ctx context.Context, listener net.Listener, rootDir string, completeTransfer func(FileMetadata, string, ReceivedTransferStats) error, registry *DeviceRegistry, transferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	chunkIdx := registry.ChunkFileIndex()
	if chunkIdx == nil {
		chunkIdx = NewChunkFileIndex(filepath.Join(rootDir, "File Chunks"))
		if registry != nil {
			registry.SetChunkFileIndex(chunkIdx)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		pingHandler(w, r, registry)
	})
	if registry != nil {
		mux.HandleFunc("/chunks/report", registry.reportChunks)
		mux.HandleFunc("/chunks/locations", registry.locateChunk)
		mux.Handle("/devices", registry.Handler())
		mux.Handle("/devices/", registry.Handler())
	}
	mux.HandleFunc("/chunks/data", chunkDataHandler(rootDir, registry, chunkIdx))

	var metaLookup func(string) (FileMetadata, error)
	if len(getFileMetadata) > 0 {
		metaLookup = getFileMetadata[0]
	}
	mux.HandleFunc("/files/metadata", fileMetadataHandler(metaLookup, registry))
	mux.Handle("/file", NewWholeFileSendHandler(rootDir, completeTransfer, transferAccepted, registry, chunkIdx))
	mux.Handle("/transfer/", NewTransferHandlerWithContext(ctx, rootDir, completeTransfer, transferAccepted, registry, chunkIdx))

	fmt.Println("FileSync HTTPS/mTLS Server Starting...", listener.Addr().String())
	fmt.Println("Listening on port:", listener.Addr().String())

	srv := &http.Server{
		Handler:           mux,
		TLSConfig:         registry.ServerTLSConfig(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       90 * time.Second,
	}

	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-ctx.Done():
		case <-doneCh:
			return
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutCtx)
	}()

	if serveErr := srv.ServeTLS(listener, "", ""); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		fmt.Println("Network server error:", serveErr)
	}
}

// ValidateRelativeFilePath verifies that rawPath is a clean forward-slash relative path inside Synced Files.
func ValidateRelativeFilePath(rawPath string) (string, error) {
	if rawPath == "" || strings.ContainsAny(rawPath, ":\x00\\") {
		return "", fmt.Errorf("invalid relative file path")
	}
	if strings.HasPrefix(rawPath, "/") {
		return "", fmt.Errorf("relative file path must not start with /")
	}
	segments := strings.Split(rawPath, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid relative file path segment")
		}
	}
	return strings.Join(segments, "/"), nil
}

func isLowerSHA256Hex(val string) bool {
	raw, err := hex.DecodeString(val)
	return err == nil && len(raw) == sha256.Size && val == strings.ToLower(val)
}

// validateFileMetadata enforces path safety, version bounds, size/chunk consistency, and SHA-256 formatting.
func validateFileMetadata(meta FileMetadata) error {
	cleanPath, err := ValidateRelativeFilePath(meta.FileName)
	if err != nil || cleanPath != meta.FileName || meta.FileID != meta.FileName {
		return fmt.Errorf("Invalid file identity: expected a safe relative file path and matching file ID")
	}
	if meta.Version < 1 {
		return fmt.Errorf("Invalid version metadata")
	}
	if meta.FileSize < 0 || meta.ChunkSize <= 0 {
		return fmt.Errorf("Invalid file or chunk size")
	}

	expectedChunks := meta.FileSize / meta.ChunkSize
	if meta.FileSize%meta.ChunkSize != 0 {
		expectedChunks++
	}
	if int64(len(meta.ChunkHashes)) != expectedChunks {
		return fmt.Errorf("Chunk count does not match file size")
	}
	if !isLowerSHA256Hex(meta.FileHash) {
		return fmt.Errorf("Invalid file SHA-256 hash")
	}
	if meta.BaseHash != "" && !isLowerSHA256Hex(meta.BaseHash) {
		return fmt.Errorf("Invalid base SHA-256 hash")
	}

	devBytes, devErr := hex.DecodeString(meta.DeviceID)
	if devErr != nil || len(devBytes) != 16 || meta.DeviceID != strings.ToLower(meta.DeviceID) {
		return fmt.Errorf("A persistent registered sender deviceId is required; update both peers")
	}
	for _, h := range meta.ChunkHashes {
		if !isLowerSHA256Hex(h) {
			return fmt.Errorf("Invalid chunk SHA-256 hash")
		}
	}
	if meta.FileSize == 0 {
		emptyDigest := sha256.Sum256(nil)
		if meta.FileHash != hex.EncodeToString(emptyDigest[:]) {
			return fmt.Errorf("Invalid empty file hash")
		}
	}
	return nil
}

func fileMetadataHandler(lookup func(string) (FileMetadata, error), registry *DeviceRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, authErr := authenticatePeerMTLS(registry, r, ""); authErr != nil {
			http.Error(w, authErr.Error(), http.StatusUnauthorized)
			return
		}
		if lookup == nil {
			http.Error(w, "File metadata pull unavailable", http.StatusServiceUnavailable)
			return
		}
		targetName := r.URL.Query().Get("name")
		if targetName == "" || targetName == "." || targetName == ".." || strings.ContainsAny(targetName, "/\\:\x00") {
			http.Error(w, "Invalid file name", http.StatusBadRequest)
			return
		}
		meta, err := lookup(targetName)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeTransferJSON(w, meta)
	}
}
