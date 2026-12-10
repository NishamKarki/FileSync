// Author: Rabindra Neupane
//
// Receiver-side chunk transfer handling for FileSync.
// This file manages transfer sessions, validates incoming chunks, reuses valid
// cached chunks, stages received data, and hands a verified transfer to the
// reconstruction logic once all required chunks are available.
package network

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Limit how many unfinished transfers a single authenticated peer can hold.
	maxConcurrentTransfersPerPeer = 4

	// Staged transfers expire if they are not completed within this period.
	defaultTransferStagingTTL = time.Hour

	// Background cleanup periodically removes expired transfer staging folders.
	defaultTransferCleanupInterval = time.Minute
)

// incomingTransfer tracks one receiver-side staged transfer.
//
// Each session stores the authenticated sender, file metadata, reused chunks,
// uploaded chunks, final conflict state, and expiration time. The session
// mutex also prevents completion and incoming uploads from modifying the same
// transfer state at the same time.
type incomingTransfer struct {
	mu             sync.RWMutex
	senderKey      string
	metadata       FileMetadata
	root           string
	reusedChunks   []bool
	receivedMu     sync.Mutex
	receivedChunks map[int]int
	completed      bool
	conflictFile   string
	keepLocal      bool
	expires        time.Time
}

// transferReceiver manages all currently staged chunk transfers received
// through the HTTP transfer endpoints.
type transferReceiver struct {
	mutex            sync.Mutex
	projectRoot      string
	reconstruct      func(FileMetadata, string, ReceivedTransferStats) error
	transferAccepted func()
	registry         *DeviceRegistry
	chunkIndex       *ChunkFileIndex
	transfers        map[string]*incomingTransfer
	stagingTTL       time.Duration
	cleanupInterval  time.Duration
}

// newTransferReceiver creates the receiver state used by the transfer HTTP
// handlers and applies the default staging/cleanup intervals.
func newTransferReceiver(
	root string,
	reconstruct func(FileMetadata, string, ReceivedTransferStats) error,
	transferAccepted func(),
	registry *DeviceRegistry,
	chunkIndex *ChunkFileIndex,
) *transferReceiver {
	return &transferReceiver{
		projectRoot:      root,
		reconstruct:      reconstruct,
		transferAccepted: transferAccepted,
		registry:         registry,
		chunkIndex:       chunkIndex,
		transfers:        make(map[string]*incomingTransfer),
		stagingTTL:       defaultTransferStagingTTL,
		cleanupInterval:  defaultTransferCleanupInterval,
	}
}

// NewTransferHandlerWithContext registers the three endpoints used by
// FileSync's incremental transfer protocol and starts staging cleanup.
//
// /transfer/start    negotiates which chunks are needed.
// /transfer/chunk    receives one verified chunk.
// /transfer/complete verifies and applies the completed staged transfer.
func NewTransferHandlerWithContext(
	ctx context.Context,
	root string,
	reconstruct func(FileMetadata, string, ReceivedTransferStats) error,
	transferAccepted func(),
	registry *DeviceRegistry,
	chunkIndex *ChunkFileIndex,
) http.Handler {
	rx := newTransferReceiver(
		root,
		reconstruct,
		transferAccepted,
		registry,
		chunkIndex,
	)

	// Cleanup follows the supplied context so it stops with the network service.
	if ctx != nil {
		go rx.cleanupLoop(ctx)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/transfer/start", rx.start)
	mux.HandleFunc("/transfer/chunk", rx.chunk)
	mux.HandleFunc("/transfer/complete", rx.complete)

	return mux
}

// cleanupLoop periodically removes expired receiver sessions and stale
// staging directories until the parent network context is cancelled.
func (rx *transferReceiver) cleanupLoop(ctx context.Context) {
	interval := rx.cleanupInterval
	if interval <= 0 {
		interval = defaultTransferCleanupInterval
	}

	tick := time.NewTicker(interval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-tick.C:
			rx.cleanupExpiredAndStaleStaging()
		}
	}
}

// cleanupExpiredAndStaleStaging removes expired in-memory transfers and old
// staging directories that are no longer associated with an active session.
func (rx *transferReceiver) cleanupExpiredAndStaleStaging() {
	now := time.Now()

	ttl := rx.stagingTTL
	if ttl <= 0 {
		ttl = defaultTransferStagingTTL
	}

	/*
		First clean the active transfer map and collect the staging directories
		that still belong to valid sessions. Those directories must not be
		removed by the filesystem cleanup below.
	*/
	rx.mutex.Lock()

	inUse := make(map[string]bool)

	for id, session := range rx.transfers {
		if now.After(session.expires) {
			os.RemoveAll(session.root)
			delete(rx.transfers, id)
			continue
		}

		if session.root != "" {
			inUse[filepath.Clean(session.root)] = true
		}
	}

	rx.mutex.Unlock()

	/*
		Then scan the staging directory for abandoned folders left by previous
		sessions or interrupted runs. Only directories older than the TTL and
		not referenced by a current transfer are removed.
	*/
	stagingBase := filepath.Join(
		rx.projectRoot,
		"File Chunks",
		".transfers",
	)

	entries, err := os.ReadDir(stagingBase)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		dirPath := filepath.Clean(
			filepath.Join(stagingBase, entry.Name()),
		)

		if inUse[dirPath] {
			continue
		}

		if info, statErr := entry.Info(); statErr == nil &&
			now.Sub(info.ModTime()) > ttl {
			_ = os.RemoveAll(dirPath)
		}
	}
}

// start begins a new incoming incremental transfer.
//
// The sender is authenticated through mTLS, metadata is validated, reusable
// local chunks are detected, and the sender receives a TransferPlan listing
// only the chunk indexes that still need to be transmitted.
func (rx *transferReceiver) start(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(
			w,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	/*
		Authenticate the sending peer using its mTLS certificate before trusting
		any transfer metadata supplied in the request body.
	*/
	peerID, authErr := authenticatePeerMTLS(
		rx.registry,
		r,
		"",
	)

	if authErr != nil {
		http.Error(
			w,
			authErr.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	var meta FileMetadata

	if err := readTransferJSON(w, r, &meta); err != nil {
		http.Error(
			w,
			"Invalid transfer metadata",
			http.StatusBadRequest,
		)
		return
	}

	if err := validateFileMetadata(meta); err != nil {
		http.Error(
			w,
			err.Error(),
			http.StatusBadRequest,
		)
		return
	}

	// The metadata sender ID must match the identity authenticated by mTLS.
	if meta.DeviceID != peerID {
		http.Error(
			w,
			"Sender device identity does not match authenticated mTLS certificate",
			http.StatusUnauthorized,
		)
		return
	}

	if meta.ChunkSize > maxTransferChunkSize {
		http.Error(
			w,
			"Chunk size exceeds 16 MiB transfer limit",
			http.StatusBadRequest,
		)
		return
	}

	/*
		Transfer creation is protected by the receiver mutex because this block
		removes expired sessions, checks concurrency limits, and adds the new
		session to the shared transfer map.
	*/
	rx.mutex.Lock()
	defer rx.mutex.Unlock()

	now := time.Now()
	peerActive := 0

	for id, session := range rx.transfers {
		if now.After(session.expires) {
			os.RemoveAll(session.root)
			delete(rx.transfers, id)
			continue
		}

		if session.senderKey == peerID && !session.completed {
			peerActive++
		}
	}

	if peerActive >= maxConcurrentTransfersPerPeer {
		http.Error(
			w,
			"Too many concurrent transfers for this peer",
			http.StatusTooManyRequests,
		)
		return
	}

	// Also place a global ceiling on staged receiver sessions.
	if len(rx.transfers) >= 64 {
		http.Error(
			w,
			"Too many active transfers",
			http.StatusServiceUnavailable,
		)
		return
	}

	// Generate a random transfer identifier instead of using predictable IDs.
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		http.Error(
			w,
			"Cannot create transfer ID",
			http.StatusInternalServerError,
		)
		return
	}

	transferID := hex.EncodeToString(nonce[:])

	/*
		Create an isolated temporary staging directory. Chunks remain here until
		the transfer is complete and verified, preventing incomplete incoming
		data from being installed directly into the active workspace.
	*/
	stagingBase := filepath.Join(
		rx.projectRoot,
		"File Chunks",
		".transfers",
	)

	if err := os.MkdirAll(stagingBase, 0755); err != nil {
		http.Error(
			w,
			"Cannot create transfer storage",
			http.StatusInternalServerError,
		)
		return
	}

	safePrefix := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		"*", "_",
	).Replace(meta.FileName)

	stageRoot, err := os.MkdirTemp(
		stagingBase,
		safePrefix+"-incoming-",
	)

	if err != nil {
		http.Error(
			w,
			"Cannot create transfer folder",
			http.StatusInternalServerError,
		)
		return
	}

	stageDir := filepath.Join(
		stageRoot,
		filepath.FromSlash(meta.FileName),
	)

	if err := os.MkdirAll(stageDir, 0755); err != nil {
		http.Error(
			w,
			"Cannot create chunk folder",
			http.StatusInternalServerError,
		)
		return
	}

	/*
		Compare the expected chunk hashes against the receiver's existing cache.
		Valid cached chunks are marked for reuse. Missing or corrupt chunks can
		first be recovered from an older interrupted staging folder before the
		sender is asked to upload them again.
	*/
	priorDirs := findPriorStagingFolders(
		stagingBase,
		safePrefix+"-incoming-",
		stageRoot,
	)

	missing := make([]int, 0)
	reused := make([]bool, len(meta.ChunkHashes))

	for idx := range meta.ChunkHashes {
		blkName := fmt.Sprintf(
			"chunk_%d.chunk",
			idx,
		)

		cachedPath := filepath.Join(
			rx.projectRoot,
			"File Chunks",
			meta.FileName,
			blkName,
		)

		_, readErr := readVerifiedChunk(
			cachedPath,
			meta,
			idx,
		)

		switch {
		case os.IsNotExist(readErr) ||
			readErr == errChunkMismatch ||
			errors.Is(readErr, ErrReceivedChunkIntegrity):

			// Resume a valid chunk from a previous incomplete transfer if possible.
			if resumed, ok := readResumedStagedChunk(
				priorDirs,
				meta,
				idx,
			); ok {
				if os.WriteFile(
					filepath.Join(stageDir, blkName),
					resumed,
					0644,
				) == nil {
					continue
				}
			}

			missing = append(missing, idx)

		case readErr != nil:
			http.Error(
				w,
				"Cannot read cached chunk",
				http.StatusInternalServerError,
			)
			return

		default:
			reused[idx] = true
		}
	}

	ttl := rx.stagingTTL
	if ttl <= 0 {
		ttl = defaultTransferStagingTTL
	}

	// Store the negotiated session before returning its requested chunk indexes.
	rx.transfers[transferID] = &incomingTransfer{
		senderKey:      peerID,
		metadata:       meta,
		root:           stageRoot,
		reusedChunks:   reused,
		receivedChunks: make(map[int]int),
		expires:        time.Now().Add(ttl),
	}

	writeTransferJSON(
		w,
		TransferPlan{
			TransferID:   transferID,
			NeededChunks: missing,
		},
	)
}

// errChunkMismatch identifies a locally cached chunk whose size or content
// does not match the transfer metadata.
var errChunkMismatch = fmt.Errorf(
	"chunk size or hash mismatch",
)

// readVerifiedChunk reads a chunk from disk and verifies it against the
// expected size and SHA-based integrity metadata before returning its bytes.
func readVerifiedChunk(
	path string,
	meta FileMetadata,
	idx int,
) ([]byte, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	defer handle.Close()

	/*
		Normal chunks use the configured chunk size. The final chunk may be
		shorter because it contains only the remaining bytes of the file.
	*/
	wantSize := meta.ChunkSize

	if idx == len(meta.ChunkHashes)-1 {
		wantSize =
			meta.FileSize -
				int64(idx)*meta.ChunkSize
	}

	if wantSize > maxTransferChunkSize {
		return nil, fmt.Errorf(
			"chunk size exceeds transfer limit",
		)
	}

	/*
		Read at most one byte beyond the expected size. This lets integrity
		validation detect an oversized chunk without loading unlimited data.
	*/
	buf, err := io.ReadAll(
		io.LimitReader(handle, wantSize+1),
	)

	if err != nil {
		return nil, err
	}

	if err := ValidateReceivedChunkIntegrity(
		meta,
		idx,
		buf,
	); err != nil {
		return nil, err
	}

	return buf, nil
}

// chunk receives one chunk belonging to an existing transfer session.
//
// The peer identity, transfer ID, chunk index, payload size, and integrity are
// all checked before the chunk is written into the staging directory.
func (rx *transferReceiver) chunk(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(
			w,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	peerID, authErr := authenticatePeerMTLS(
		rx.registry,
		r,
		"",
	)

	if authErr != nil {
		http.Error(
			w,
			authErr.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	// Locate the transfer without holding the receiver-wide mutex afterward.
	rx.mutex.Lock()
	session :=
		rx.transfers[r.URL.Query().Get("transferId")]
	rx.mutex.Unlock()

	if session == nil {
		http.Error(
			w,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		The session read lock prevents completion from changing or removing
		transfer state while this chunk upload is being validated and stored.
	*/
	session.mu.RLock()
	defer session.mu.RUnlock()

	if session.senderKey != peerID {
		http.Error(
			w,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	if time.Now().After(session.expires) {
		http.Error(
			w,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	if session.completed {
		http.Error(
			w,
			"Transfer already completed",
			http.StatusConflict,
		)
		return
	}

	// The chunk index must refer to one of the hashes declared at transfer start.
	idx, err := strconv.Atoi(
		r.URL.Query().Get("chunkIndex"),
	)

	if err != nil ||
		idx < 0 ||
		idx >= len(session.metadata.ChunkHashes) {
		http.Error(
			w,
			"Invalid chunk index",
			http.StatusBadRequest,
		)
		return
	}

	wantSize := session.metadata.ChunkSize

	if idx == len(session.metadata.ChunkHashes)-1 {
		wantSize =
			session.metadata.FileSize -
				int64(idx)*session.metadata.ChunkSize
	}

	if wantSize > maxTransferChunkSize {
		http.Error(
			w,
			"Chunk exceeds transfer limit",
			http.StatusBadRequest,
		)
		return
	}

	/*
		Limit the HTTP body before reading it so a peer cannot send an
		arbitrarily large payload for a small expected chunk.
	*/
	r.Body = http.MaxBytesReader(
		w,
		r.Body,
		wantSize+1,
	)

	payload, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(
			w,
			"Cannot read chunk",
			http.StatusBadRequest,
		)
		return
	}

	// Reject the chunk unless its expected size and hash both match.
	if err := ValidateReceivedChunkIntegrity(
		session.metadata,
		idx,
		payload,
	); err != nil {
		http.Error(
			w,
			"Chunk size or hash mismatch",
			http.StatusBadRequest,
		)
		return
	}

	dest := filepath.Join(
		session.root,
		session.metadata.FileName,
		fmt.Sprintf("chunk_%d.chunk", idx),
	)

	if err := os.WriteFile(
		dest,
		payload,
		0644,
	); err != nil {
		http.Error(
			w,
			"Cannot save chunk",
			http.StatusInternalServerError,
		)
		return
	}

	// Count each verified chunk once even when the sender retries an upload.
	session.receivedMu.Lock()
	session.receivedChunks[idx] = len(payload)
	session.receivedMu.Unlock()

	w.WriteHeader(http.StatusOK)
}

// complete finalizes a staged transfer.
//
// It verifies/materializes every required chunk, passes the complete staged
// file to reconstruction, handles conflict outcomes, caches accepted chunks,
// and returns a TransferCompletion result to the sender.
func (rx *transferReceiver) complete(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(
			w,
			"Only POST requests are allowed",
			http.StatusMethodNotAllowed,
		)
		return
	}

	peerID, authErr := authenticatePeerMTLS(
		rx.registry,
		r,
		"",
	)

	if authErr != nil {
		http.Error(
			w,
			authErr.Error(),
			http.StatusUnauthorized,
		)
		return
	}

	var req struct {
		TransferID string `json:"transferId"`
	}

	if err := readTransferJSON(
		w,
		r,
		&req,
	); err != nil {
		http.Error(
			w,
			"Invalid completion request",
			http.StatusBadRequest,
		)
		return
	}

	rx.mutex.Lock()
	session := rx.transfers[req.TransferID]
	rx.mutex.Unlock()

	if session == nil {
		http.Error(
			w,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		Completion takes the exclusive session lock so no additional chunk
		uploads can modify the staged transfer while it is being verified and
		applied.
	*/
	session.mu.Lock()
	defer session.mu.Unlock()

	if session.senderKey != peerID {
		http.Error(
			w,
			"Transfer belongs to a different peer",
			http.StatusUnauthorized,
		)
		return
	}

	if time.Now().After(session.expires) {
		http.Error(
			w,
			"Unknown or expired transfer",
			http.StatusNotFound,
		)
		return
	}

	/*
		Completion is idempotent. If the sender retries after receiving an
		uncertain response, return the already recorded final outcome instead
		of reconstructing the file again.
	*/
	if session.completed {
		writeTransferJSON(
			w,
			TransferCompletion{
				TransferID: req.TransferID,
				Completed: session.conflictFile == "" &&
					!session.keepLocal,
				ConflictFile: session.conflictFile,
				KeepLocal:    session.keepLocal,
				FileHash:     session.metadata.FileHash,
			},
		)

		return
	}

	/*
		Bring reusable cached chunks into the staging directory and then verify
		every chunk before reconstruction is allowed to begin.
	*/
	if !rx.materializeAndVerifyStaging(
		w,
		r,
		req.TransferID,
		session,
	) {
		return
	}

	// The reconstruction logic in this transfer flow was implemented by Nisham Karki.
	if rx.reconstruct == nil {
		http.Error(
			w,
			"Reconstruction unavailable",
			http.StatusInternalServerError,
		)
		return
	}

	// Count network data while the session lock keeps uploads out.
	stats := ReceivedTransferStats{
		ChunksReceived: len(session.receivedChunks),
	}

	for _, size := range session.receivedChunks {
		stats.BytesReceived += int64(size)
	}

	/*
		The reconstruction/apply callback can produce three broad outcomes:
		success, keep the existing local copy, or create a conflict record.
		Expected conflict decisions are returned to the sender as normal transfer
		results rather than generic server failures.
	*/
	if applyErr := rx.reconstruct(
		session.metadata,
		session.root,
		stats,
	); applyErr != nil {
		var keepErr *KeepLocalError
		var conflictErr *SyncConflictError

		switch {
		case errors.As(applyErr, &keepErr):
			session.completed = true
			session.keepLocal = true

			os.RemoveAll(session.root)

			writeTransferJSON(
				w,
				TransferCompletion{
					TransferID: req.TransferID,
					KeepLocal:  true,
				},
			)

		case errors.As(applyErr, &conflictErr):
			session.completed = true
			session.conflictFile =
				conflictErr.ConflictFile

			os.RemoveAll(session.root)

			writeTransferJSON(
				w,
				TransferCompletion{
					TransferID: req.TransferID,
					ConflictFile: conflictErr.
						ConflictFile,
				},
			)

		default:
			reportTransferFailure(
				w,
				req.TransferID,
				session.metadata.FileName,
				"Apply verified file",
				applyErr,
				http.StatusInternalServerError,
			)
		}

		return
	}

	/*
		Only after reconstruction succeeds are the verified staged chunks copied
		into FileSync's normal chunk cache for later reuse.
	*/
	if err := cacheVerifiedTransfer(
		rx.projectRoot,
		session.root,
		session.metadata,
		rx.chunkIndex,
	); err != nil {
		reportTransferFailure(
			w,
			req.TransferID,
			session.metadata.FileName,
			"Cache verified chunks",
			err,
			http.StatusInternalServerError,
		)
		return
	}

	// Remove old staging folders belonging to this file after successful apply.
	cleanupFileStagingFolders(
		filepath.Join(
			rx.projectRoot,
			"File Chunks",
			".transfers",
		),
		strings.ReplaceAll(
			session.metadata.FileName,
			"*",
			"_",
		)+"-incoming-",
	)

	// Notify the application that a remote transfer was accepted.
	if rx.transferAccepted != nil {
		go rx.transferAccepted()
	}

	session.completed = true

	writeTransferJSON(
		w,
		TransferCompletion{
			TransferID: req.TransferID,
			Completed:  true,
			FileHash:   session.metadata.FileHash,
		},
	)
}

// materializeAndVerifyStaging prepares the staging folder for reconstruction.
//
// Valid chunks that were reused from the local cache are copied into staging,
// then every expected staged chunk is independently verified. If one is
// unavailable locally, FileSync may attempt retrieval from another registered
// peer using the expected chunk hash.
func (rx *transferReceiver) materializeAndVerifyStaging(
	w http.ResponseWriter,
	r *http.Request,
	transferID string,
	session *incomingTransfer,
) bool {

	/*
		Copy locally reusable chunks into the transfer's isolated staging area.
		They are re-read through readVerifiedChunk so reuse never bypasses
		integrity validation.
	*/
	for idx, isReused := range session.reusedChunks {
		if !isReused {
			continue
		}

		blkName := fmt.Sprintf(
			"chunk_%d.chunk",
			idx,
		)

		cachedPath := filepath.Join(
			rx.projectRoot,
			"File Chunks",
			session.metadata.FileName,
			blkName,
		)

		payload, err := readVerifiedChunk(
			cachedPath,
			session.metadata,
			idx,
		)

		if err != nil {
			reportTransferFailure(
				w,
				transferID,
				session.metadata.FileName,
				fmt.Sprintf(
					"Read cached chunk %d",
					idx,
				),
				err,
				http.StatusConflict,
			)

			return false
		}

		stagedPath := filepath.Join(
			session.root,
			session.metadata.FileName,
			blkName,
		)

		if err := os.WriteFile(
			stagedPath,
			payload,
			0644,
		); err != nil {
			reportTransferFailure(
				w,
				transferID,
				session.metadata.FileName,
				fmt.Sprintf(
					"Stage cached chunk %d",
					idx,
				),
				err,
				http.StatusInternalServerError,
			)

			return false
		}
	}

	/*
		Verify every expected chunk in the staging directory. If a chunk is
		missing or invalid, ask the device registry for another peer that can
		provide the expected hash, then verify that fetched copy again.
	*/
	for idx, wantHash := range session.metadata.ChunkHashes {

		blkPath := filepath.Join(
			session.root,
			session.metadata.FileName,
			fmt.Sprintf(
				"chunk_%d.chunk",
				idx,
			),
		)

		if _, err := readVerifiedChunk(
			blkPath,
			session.metadata,
			idx,
		); err != nil {

			if rx.registry != nil &&
				rx.registry.Status().Registered {

				if peerBytes, _, peerErr :=
					rx.registry.RetrieveChunk(
						r.Context(),
						wantHash,
					); peerErr == nil {

					if os.WriteFile(
						blkPath,
						peerBytes,
						0644,
					) == nil {

						if _, recheckErr :=
							readVerifiedChunk(
								blkPath,
								session.metadata,
								idx,
							); recheckErr == nil {

							// Count a verified peer fetch as network data for this chunk.
							session.receivedChunks[idx] =
								len(peerBytes)

							continue
						}
					}
				}
			}

			reportTransferFailure(
				w,
				transferID,
				session.metadata.FileName,
				fmt.Sprintf(
					"Verify chunk %d",
					idx,
				),
				err,
				http.StatusConflict,
			)

			return false
		}
	}

	return true
}

// findPriorStagingFolders returns older staging directories for the same file,
// excluding the directory belonging to the newly created transfer session.
func findPriorStagingFolders(
	stagingRoot string,
	prefix string,
	currentRoot string,
) []string {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return nil
	}

	var dirs []string

	for _, entry := range entries {
		if !entry.IsDir() ||
			!strings.HasPrefix(
				entry.Name(),
				prefix,
			) {
			continue
		}

		candidate := filepath.Join(
			stagingRoot,
			entry.Name(),
		)

		if filepath.Clean(candidate) !=
			filepath.Clean(currentRoot) {
			dirs = append(
				dirs,
				candidate,
			)
		}
	}

	return dirs
}

// readResumedStagedChunk searches previous staging folders for the requested
// chunk and returns it only when it still passes current integrity validation.
func readResumedStagedChunk(
	priorDirs []string,
	meta FileMetadata,
	idx int,
) ([]byte, bool) {
	blkName := fmt.Sprintf(
		"chunk_%d.chunk",
		idx,
	)

	for _, dir := range priorDirs {
		p := filepath.Join(
			dir,
			meta.FileName,
			blkName,
		)

		if data, err :=
			readVerifiedChunk(
				p,
				meta,
				idx,
			); err == nil {
			return data, true
		}
	}

	return nil, false
}

// cleanupFileStagingFolders removes all temporary incoming staging directories
// whose names match the supplied file-specific prefix.
func cleanupFileStagingFolders(
	stagingRoot string,
	prefix string,
) {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if entry.IsDir() &&
			strings.HasPrefix(
				entry.Name(),
				prefix,
			) {
			_ = os.RemoveAll(
				filepath.Join(
					stagingRoot,
					entry.Name(),
				),
			)
		}
	}
}
