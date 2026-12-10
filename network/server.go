// Author: Rabindra Neupane
//
// FileSync HTTPS/mTLS server setup and request validation.
//
// This file exposes the main peer-to-peer network endpoints, wires transfer
// and metadata handlers into one server, validates incoming file metadata,
// and protects file operations from unsafe relative paths.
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

// pingHandler returns the public identity information used by FileSync's LAN
// discovery process.
func pingHandler(w http.ResponseWriter, _ *http.Request, registry *DeviceRegistry) {
	w.Header().Set("Content-Type", "application/json")

	// Fall back to the operating-system hostname when registry state is unavailable.
	hostName, err := os.Hostname()
	if err != nil {
		hostName = "Unknown Device"
	}
	reply := PingResponse{
		Success:    true,
		Message:    "FileSync Client is Online",
		DeviceName: hostName,
	}

	/*
		When registry state is available, prefer its configured display name and
		expose coordinator information only when discovery is enabled.
	*/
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
//
// Reconstruction implementation: Nisham Karki.
// Network integration: Rabindra Neupane.
func StartServer(ctx context.Context, port string, completeTransfer func(FileMetadata, string, ReceivedTransferStats) error, registry *DeviceRegistry, transferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	// Use the current project directory as the root for FileSync network storage.
	rootDir, err := os.Getwd()
	if err != nil {
		fmt.Println("Cannot locate transfer storage:", err)
		return
	}

	// Bind the requested TCP port before handing the listener to the TLS server.
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		fmt.Println("Network server error:", err)
		return
	}

	StartServerAtRoot(ctx, ln, rootDir, completeTransfer, registry, transferAccepted, getFileMetadata...)
}

// StartServerAtRoot wires all FileSync HTTP routes and serves TLS over the provided listener.
//
// This function connects discovery, device registration, chunk lookup,
// metadata requests, whole-file transfer, and incremental chunk transfer
// handlers to one shared mTLS-enabled HTTP server.
func StartServerAtRoot(ctx context.Context, listener net.Listener, rootDir string, completeTransfer func(FileMetadata, string, ReceivedTransferStats) error, registry *DeviceRegistry, transferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	/*
		Use the registry's existing chunk index when available. Otherwise create
		one from the local File Chunks directory and attach it to the registry.
	*/
	chunkIdx := registry.ChunkFileIndex()
	if chunkIdx == nil {
		chunkIdx = NewChunkFileIndex(filepath.Join(rootDir, "File Chunks"))
		if registry != nil {
			registry.SetChunkFileIndex(chunkIdx)
		}
	}

	// Register the public discovery endpoint.
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		pingHandler(w, r, registry)
	})

	/*
		Registry-dependent endpoints expose chunk inventory, chunk locations,
		device registration, heartbeats, and revocation updates.
	*/
	if registry != nil {
		mux.HandleFunc("/chunks/report", registry.reportChunks)
		mux.HandleFunc("/chunks/locations", registry.locateChunk)
		mux.Handle("/devices", registry.Handler())
		mux.Handle("/devices/", registry.Handler())
	}

	// Serve verified chunk data to authorized peers.
	mux.HandleFunc("/chunks/data", chunkDataHandler(rootDir, registry, chunkIdx))

	// Use the optional application callback for peer metadata requests.
	var metaLookup func(string) (FileMetadata, error)
	if len(getFileMetadata) > 0 {
		metaLookup = getFileMetadata[0]
	}

	mux.HandleFunc("/files/metadata", fileMetadataHandler(metaLookup, registry))

	// Whole-file transfer is retained for comparison/benchmark operation.
	mux.Handle("/file", NewWholeFileSendHandler(rootDir, completeTransfer, transferAccepted, registry, chunkIdx))

	// Normal incremental synchronization uses the staged chunk-transfer routes.
	mux.Handle("/transfer/", NewTransferHandlerWithContext(ctx, rootDir, completeTransfer, transferAccepted, registry, chunkIdx))

	fmt.Println("FileSync HTTPS/mTLS Server Starting...", listener.Addr().String())
	fmt.Println("Listening on port:", listener.Addr().String())

	/*
		The registry supplies the TLS configuration used to authenticate FileSync
		peers. Server timeouts prevent stalled clients from holding connections
		indefinitely.
	*/
	srv := &http.Server{
		Handler:           mux,
		TLSConfig:         registry.ServerTLSConfig(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       90 * time.Second,
	}

	/*
		Watch the application context and gracefully shut down the HTTP server
		when FileSync exits. doneCh prevents the goroutine from shutting down a
		server that has already returned normally.
	*/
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

	// ServeTLS uses the certificates already supplied through the TLSConfig.
	if serveErr := srv.ServeTLS(listener, "", ""); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		fmt.Println("Network server error:", serveErr)
	}
}

// ValidateRelativeFilePath verifies that rawPath is a clean forward-slash relative path inside Synced Files.
//
// It rejects absolute paths, Windows-style separators, drive/colon syntax,
// null bytes, and traversal segments before a network-supplied path can be used.
func ValidateRelativeFilePath(rawPath string) (string, error) {
	// Reject empty paths and characters that could escape the intended file namespace.
	if rawPath == "" || strings.ContainsAny(rawPath, ":\x00\\") {
		return "", fmt.Errorf("invalid relative file path")
	}
	if strings.HasPrefix(rawPath, "/") {
		return "", fmt.Errorf("relative file path must not start with /")
	}

	// Validate every path component independently to block traversal sequences.
	segments := strings.Split(rawPath, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid relative file path segment")
		}
	}

	return strings.Join(segments, "/"), nil
}

// isLowerSHA256Hex checks that a digest is exactly one lowercase SHA-256 value
// encoded as hexadecimal text.
func isLowerSHA256Hex(val string) bool {
	raw, err := hex.DecodeString(val)
	return err == nil && len(raw) == sha256.Size && val == strings.ToLower(val)
}

// validateFileMetadata enforces path safety, version bounds, size/chunk consistency, and SHA-256 formatting.
//
// Metadata is validated before FileSync trusts chunk indexes, file paths,
// sender identity, or expected integrity hashes supplied over the network.
func validateFileMetadata(meta FileMetadata) error {
	// FileName and FileID must describe the same safe relative path.
	cleanPath, err := ValidateRelativeFilePath(meta.FileName)
	if err != nil || cleanPath != meta.FileName || meta.FileID != meta.FileName {
		return fmt.Errorf("Invalid file identity: expected a safe relative file path and matching file ID")
	}

	// Versions begin at one and file/chunk sizes must be internally valid.
	if meta.Version < 1 {
		return fmt.Errorf("Invalid version metadata")
	}
	if meta.FileSize < 0 || meta.ChunkSize <= 0 {
		return fmt.Errorf("Invalid file or chunk size")
	}

	/*
		Calculate how many fixed-size chunks the declared file should contain.
		The final chunk may be shorter when the file size is not evenly divisible.
	*/
	expectedChunks := meta.FileSize / meta.ChunkSize
	if meta.FileSize%meta.ChunkSize != 0 {
		expectedChunks++
	}
	if int64(len(meta.ChunkHashes)) != expectedChunks {
		return fmt.Errorf("Chunk count does not match file size")
	}

	// Whole-file and optional base hashes must be canonical lowercase SHA-256 values.
	if !isLowerSHA256Hex(meta.FileHash) {
		return fmt.Errorf("Invalid file SHA-256 hash")
	}
	if meta.BaseHash != "" && !isLowerSHA256Hex(meta.BaseHash) {
		return fmt.Errorf("Invalid base SHA-256 hash")
	}

	/*
		Require the sender to provide a persistent 16-byte registered device ID,
		encoded in lowercase hexadecimal form.
	*/
	devBytes, devErr := hex.DecodeString(meta.DeviceID)
	if devErr != nil || len(devBytes) != 16 || meta.DeviceID != strings.ToLower(meta.DeviceID) {
		return fmt.Errorf("A persistent registered sender deviceId is required; update both peers")
	}

	// Validate every ordered chunk digest before the transfer protocol uses it.
	for _, h := range meta.ChunkHashes {
		if !isLowerSHA256Hex(h) {
			return fmt.Errorf("Invalid chunk SHA-256 hash")
		}
	}

	// Empty files must use SHA-256 of an empty byte sequence as their whole-file hash.
	if meta.FileSize == 0 {
		emptyDigest := sha256.Sum256(nil)
		if meta.FileHash != hex.EncodeToString(emptyDigest[:]) {
			return fmt.Errorf("Invalid empty file hash")
		}
	}

	return nil
}

// fileMetadataHandler creates the authenticated endpoint used by peers to
// request the current metadata for a named synchronized file.
func fileMetadataHandler(lookup func(string) (FileMetadata, error), registry *DeviceRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Metadata retrieval is read-only and therefore accepts GET requests only.
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Require a valid authorized FileSync peer certificate before exposing metadata.
		if _, authErr := authenticatePeerMTLS(registry, r, ""); authErr != nil {
			http.Error(w, authErr.Error(), http.StatusUnauthorized)
			return
		}

		if lookup == nil {
			http.Error(w, "File metadata pull unavailable", http.StatusServiceUnavailable)
			return
		}

		/*
			This endpoint intentionally accepts a single file name rather than an
			arbitrary path, preventing metadata requests from escaping the intended
			synchronized-file namespace.
		*/
		targetName := r.URL.Query().Get("name")
		if targetName == "" || targetName == "." || targetName == ".." || strings.ContainsAny(targetName, "/\\:\x00") {
			http.Error(w, "Invalid file name", http.StatusBadRequest)
			return
		}

		// Ask the application layer for the current metadata snapshot.
		meta, err := lookup(targetName)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}

		writeTransferJSON(w, meta)
	}
}
