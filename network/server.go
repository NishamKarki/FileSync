// Author: Rabindra Neupane
//
// The peer server installs the transfer, metadata, and coordinator routes. Common validators check
// workspace paths and advertised chunk layouts before a request reaches storage.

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

// PingResponse represents a node's public identity, coordinator role, and CA fingerprint.
//
// This response is used during LAN discovery so other FileSync installations
// can identify reachable peers without exposing private registration material.
type PingResponse struct {
	PeerPingSucceeded        bool   `json:"success"`
	PeerPingMessage          string `json:"message"`
	PeerDeviceName           string `json:"deviceName"`
	IsCoordinatorDevice      bool   `json:"coordinator"`
	CoordinatorCAFingerprint string `json:"caFingerprint,omitempty"`
}

// handlePeerPingRequest reports the public identity information used by FileSync's LAN discovery process.
func handlePeerPingRequest(httpResponseWriter http.ResponseWriter, _ *http.Request, localDeviceRegistry *DeviceRegistry) {
	httpResponseWriter.Header().Set("Content-Type", "application/json")

	// Fall back to the operating-system hostname when registry state is unavailable.
	localHostName, currentOperationError := os.Hostname()
	if currentOperationError != nil {
		localHostName = "Unknown Device"
	}
	peerResponsePayload := PingResponse{
		PeerPingSucceeded: true,
		PeerPingMessage:   "FileSync Client is Online",
		PeerDeviceName:    localHostName,
	}

	/*
		When registry state is available, prefer its configured display name and
		expose coordinator information only when discovery is enabled.
	*/
	if localDeviceRegistry != nil {
		currentFileStatus := localDeviceRegistry.GetDeviceRegistrationState()
		if currentFileStatus.LocalDeviceName != "" {
			peerResponsePayload.PeerDeviceName = currentFileStatus.LocalDeviceName
		}
		peerResponsePayload.IsCoordinatorDevice = currentFileStatus.IsCoordinatorDevice && currentFileStatus.IsCoordinatorDiscoverable
		if currentFileStatus.IsCoordinatorDevice {
			peerResponsePayload.CoordinatorCAFingerprint = localDeviceRegistry.CoordinatorRootCAFingerprint()
		}
	}

	json.NewEncoder(httpResponseWriter).Encode(peerResponsePayload)
}

// StartPeerTransferServer binds the configured TCP port and launches the FileSync HTTPS/mTLS server.
//
// Reconstruction implementation: Nisham Karki.
// Network integration: Rabindra Neupane.
func StartPeerTransferServer(operationRequestContext context.Context, serverListenPort string, completeTransferCallback func(FileMetadata, string, ReceivedTransferStats) error, localDeviceRegistry *DeviceRegistry, onTransferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	// Use the current project directory as the root for FileSync network storage.
	rootStorageDirectory, currentOperationError := os.Getwd()
	if currentOperationError != nil {
		fmt.Println("Cannot locate transfer storage:", currentOperationError)
		return
	}

	// Bind the requested TCP port before handing the listener to the TLS server.
	peerNetworkListener, currentOperationError := net.Listen("tcp", ":"+serverListenPort)
	if currentOperationError != nil {
		fmt.Println("Network server error:", currentOperationError)
		return
	}

	StartServerAtRoot(operationRequestContext, peerNetworkListener, rootStorageDirectory, completeTransferCallback, localDeviceRegistry, onTransferAccepted, getFileMetadata...)
}

// StartServerAtRoot wires all FileSync HTTP routes and serves TLS over the provided listener.
//
// This function connects discovery, device registration, chunk lookup,
// metadata requests, whole-file transfer, and incremental chunk transfer
// handlers to one shared mTLS-enabled HTTP server.
func StartServerAtRoot(operationRequestContext context.Context, serverNetworkListener net.Listener, rootStorageDirectory string, completeTransferCallback func(FileMetadata, string, ReceivedTransferStats) error, localDeviceRegistry *DeviceRegistry, onTransferAccepted func(), getFileMetadata ...func(string) (FileMetadata, error)) {
	/*
		Use the registry's existing chunk index when available. Otherwise create
		one from the local File Chunks directory and attach it to the registry.
	*/
	requestedChunkIndex := localDeviceRegistry.ChunkFileIndex()
	if requestedChunkIndex == nil {
		requestedChunkIndex = NewChunkFileIndex(filepath.Join(rootStorageDirectory, "File Chunks"))
		if localDeviceRegistry != nil {
			localDeviceRegistry.SetChunkFileIndex(requestedChunkIndex)
		}
	}

	// Install the public discovery endpoint.
	httpRouteMultiplexer := http.NewServeMux()
	httpRouteMultiplexer.HandleFunc("/ping", func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		handlePeerPingRequest(httpResponseWriter, incomingHTTPRequest, localDeviceRegistry)
	})

	/*
		Registry-dependent endpoints expose chunk inventory, chunk locations,
		device registration, heartbeats, and revocation updates.
	*/
	if localDeviceRegistry != nil {
		httpRouteMultiplexer.HandleFunc("/chunks/report", localDeviceRegistry.handleCachedChunkReport)
		httpRouteMultiplexer.HandleFunc("/chunks/locations", localDeviceRegistry.handlePeerChunkLookup)
		httpRouteMultiplexer.Handle("/devices", localDeviceRegistry.BuildRegistryHTTPHandler())
		httpRouteMultiplexer.Handle("/devices/", localDeviceRegistry.BuildRegistryHTTPHandler())
	}

	// Serve verified chunk data to authorized peers.
	httpRouteMultiplexer.HandleFunc("/chunks/data", chunkDataHandler(rootStorageDirectory, localDeviceRegistry, requestedChunkIndex))

	// Use the optional application callback for peer metadata requests.
	var lookupFileMetadata func(string) (FileMetadata, error)
	if len(getFileMetadata) > 0 {
		lookupFileMetadata = getFileMetadata[0]
	}

	// Expose metadata lookup on the same server so a pull can learn the file layout before
	// requesting bytes.
	httpRouteMultiplexer.HandleFunc("/files/metadata", fileMetadataHandler(lookupFileMetadata, localDeviceRegistry))

	// Whole-file transfer is retained for comparison/benchmark operation.
	httpRouteMultiplexer.Handle("/file", NewWholeFileSendHandler(rootStorageDirectory, completeTransferCallback, onTransferAccepted, localDeviceRegistry, requestedChunkIndex))

	// Normal incremental synchronization uses the staged chunk-transfer routes.
	httpRouteMultiplexer.Handle("/transfer/", NewTransferHandlerWithContext(operationRequestContext, rootStorageDirectory, completeTransferCallback, onTransferAccepted, localDeviceRegistry, requestedChunkIndex))

	fmt.Println("FileSync HTTPS/mTLS Server Starting...", serverNetworkListener.Addr().String())
	fmt.Println("Listening on port:", serverNetworkListener.Addr().String())

	/*
		The registry supplies the TLS configuration used to authenticate FileSync
		peers. Server timeouts prevent stalled clients from holding connections
		indefinitely.
	*/
	peerHTTPServer := &http.Server{
		Handler:           httpRouteMultiplexer,
		TLSConfig:         localDeviceRegistry.ServerTLSConfig(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       90 * time.Second,
	}

	/*
		Watch the application context and gracefully shut down the HTTP server
		when FileSync exits. doneCh prevents the goroutine from shutting down a
		server that has already returned normally.
	*/
	serverShutdownSignal := make(chan struct{})
	defer close(serverShutdownSignal)
	go func() {
		select {
		// Exit this wait when the context is canceled or reaches its deadline.
		case <-operationRequestContext.Done():
		case <-serverShutdownSignal:
			return
		}
		shutdownTimeoutContext, cancelOperationContext := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelOperationContext()
		peerHTTPServer.Shutdown(shutdownTimeoutContext)
	}()

	// ServeTLS uses the certificates already supplied through the TLSConfig.
	if peerServerError := peerHTTPServer.ServeTLS(serverNetworkListener, "", ""); peerServerError != nil && !errors.Is(peerServerError, http.ErrServerClosed) {
		fmt.Println("Network server error:", peerServerError)
	}
}

// ValidateRelativeFilePath confirms that rawPath is a clean forward-slash relative path inside
// Synced Files.
//
// It rejects absolute paths, Windows-style separators, drive/colon syntax,
// null bytes, and traversal segments before a network-supplied path can be used.
func ValidateRelativeFilePath(unvalidatedWorkspacePath string) (string, error) {
	// Refuse empty paths and characters that could escape the intended file namespace.
	if unvalidatedWorkspacePath == "" || strings.ContainsAny(unvalidatedWorkspacePath, ":\x00\\") {
		return "", fmt.Errorf("invalid relative file path")
	}
	if strings.HasPrefix(unvalidatedWorkspacePath, "/") {
		return "", fmt.Errorf("relative file path must not start with /")
	}

	// Check every path component independently to block traversal sequences.
	relativePathSegments := strings.Split(unvalidatedWorkspacePath, "/")
	for _, currentPathSegment := range relativePathSegments {
		if currentPathSegment == "" || currentPathSegment == "." || currentPathSegment == ".." {
			return "", fmt.Errorf("invalid relative file path segment")
		}
	}

	return strings.Join(relativePathSegments, "/"), nil
}

// isLowerSHA256Hex examines that a digest is exactly one lowercase SHA-256 value encoded as
// hexadecimal text.
func isLowerSHA256Hex(currentColumnValue string) bool {
	rawInputBytes, currentOperationError := hex.DecodeString(currentColumnValue)
	return currentOperationError == nil && len(rawInputBytes) == sha256.Size && currentColumnValue == strings.ToLower(currentColumnValue)
}

// validateFileMetadata enforces path safety, version bounds, size/chunk consistency, and SHA-256 formatting.
//
// Metadata is validated before FileSync trusts chunk indexes, file paths,
// sender identity, or expected integrity hashes supplied over the network.
func validateFileMetadata(proposedFileMetadata FileMetadata) error {
	// FileName and FileID must describe the same safe relative path.
	validatedRelativePath, currentOperationError := ValidateRelativeFilePath(proposedFileMetadata.RelativeFileName)
	if currentOperationError != nil || validatedRelativePath != proposedFileMetadata.RelativeFileName || proposedFileMetadata.TrackedFileID != proposedFileMetadata.RelativeFileName {
		return fmt.Errorf("Invalid file identity: expected a safe relative file path and matching file ID")
	}

	// Versions begin at one and file/chunk sizes must be internally valid.
	if proposedFileMetadata.FileRevisionNumber < 1 {
		return fmt.Errorf("Invalid version metadata")
	}
	if proposedFileMetadata.FileContentSize < 0 || proposedFileMetadata.FixedChunkSize <= 0 {
		return fmt.Errorf("Invalid file or chunk size")
	}

	/*
		Compute how many fixed-size chunks the declared file should contain. The final chunk may
		be shorter when the file size is not evenly divisible.
	*/
	expectedChunkCount := proposedFileMetadata.FileContentSize / proposedFileMetadata.FixedChunkSize
	if proposedFileMetadata.FileContentSize%proposedFileMetadata.FixedChunkSize != 0 {
		expectedChunkCount++
	}
	if int64(len(proposedFileMetadata.OrderedChunkDigests)) != expectedChunkCount {
		return fmt.Errorf("Chunk count does not match file size")
	}

	// Whole-file and optional base hashes must be canonical lowercase SHA-256 values.
	if !isLowerSHA256Hex(proposedFileMetadata.WholeFileDigest) {
		return fmt.Errorf("Invalid file SHA-256 hash")
	}
	if proposedFileMetadata.AgreedBaseDigest != "" && !isLowerSHA256Hex(proposedFileMetadata.AgreedBaseDigest) {
		return fmt.Errorf("Invalid base SHA-256 hash")
	}

	/*
		Require the sender to provide a persistent 16-byte registered device ID,
		encoded in lowercase hexadecimal form.
	*/
	deviceIdentifierBytes, deviceLookupError := hex.DecodeString(proposedFileMetadata.RequestingDeviceID)
	if deviceLookupError != nil || len(deviceIdentifierBytes) != 16 || proposedFileMetadata.RequestingDeviceID != strings.ToLower(proposedFileMetadata.RequestingDeviceID) {
		return fmt.Errorf("A persistent registered sender deviceId is required; update both peers")
	}

	// Check every ordered chunk digest before the transfer protocol uses it.
	for _, advertisedChunkDigest := range proposedFileMetadata.OrderedChunkDigests {
		if !isLowerSHA256Hex(advertisedChunkDigest) {
			return fmt.Errorf("Invalid chunk SHA-256 hash")
		}
	}

	// Empty files must use SHA-256 of an empty byte sequence as their hash of the complete file.
	if proposedFileMetadata.FileContentSize == 0 {
		emptyFileDigest := sha256.Sum256(nil)
		if proposedFileMetadata.WholeFileDigest != hex.EncodeToString(emptyFileDigest[:]) {
			return fmt.Errorf("Invalid empty file hash")
		}
	}

	return nil
}

// fileMetadataHandler sets up the authenticated endpoint used by peers to request the current
// metadata for a named synchronized file.
func fileMetadataHandler(lookupFileMetadata func(string) (FileMetadata, error), localDeviceRegistry *DeviceRegistry) http.HandlerFunc {
	return func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		// Metadata retrieval is read-only and therefore accepts GET requests only.
		if incomingHTTPRequest.Method != http.MethodGet {
			httpResponseWriter.Header().Set("Allow", http.MethodGet)
			http.Error(httpResponseWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
			return
		}

		// Require a valid authorized FileSync peer certificate before exposing metadata.
		if _, peerAuthenticationError := authenticatePeerMTLS(localDeviceRegistry, incomingHTTPRequest, ""); peerAuthenticationError != nil {
			http.Error(httpResponseWriter, peerAuthenticationError.Error(), http.StatusUnauthorized)
			return
		}

		if lookupFileMetadata == nil {
			http.Error(httpResponseWriter, "File metadata pull unavailable", http.StatusServiceUnavailable)
			return
		}

		/*
			This endpoint intentionally accepts a single file name rather than an
			arbitrary path, preventing metadata requests from escaping the intended
			synchronized-file namespace.
		*/
		destinationEntryName := incomingHTTPRequest.URL.Query().Get("name")
		if destinationEntryName == "" || destinationEntryName == "." || destinationEntryName == ".." || strings.ContainsAny(destinationEntryName, "/\\:\x00") {
			http.Error(httpResponseWriter, "Invalid file name", http.StatusBadRequest)
			return
		}

		// Ask the application layer for the current metadata snapshot.
		proposedFileMetadata, currentOperationError := lookupFileMetadata(destinationEntryName)
		if currentOperationError != nil {
			http.Error(httpResponseWriter, currentOperationError.Error(), http.StatusNotFound)
			return
		}

		writeTransferJSON(httpResponseWriter, proposedFileMetadata)
	}
}
