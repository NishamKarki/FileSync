// Author: Rabindra Neupane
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
	maxConcurrentTransfersPerPeer  = 4
	defaultTransferStagingTTL      = time.Hour
	defaultTransferCleanupInterval = time.Minute
)

// incomingTransfer tracks a staged receiver-side transfer session and caches its final outcome for safe retries.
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

// transferReceiver manages staged chunked transfers across HTTP handlers.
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

func newTransferReceiver(root string, reconstruct func(FileMetadata, string, ReceivedTransferStats) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex) *transferReceiver {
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

// NewTransferHandlerWithContext registers /transfer/start, /transfer/chunk, and /transfer/complete and starts background cleanup.
func NewTransferHandlerWithContext(ctx context.Context, root string, reconstruct func(FileMetadata, string, ReceivedTransferStats) error, transferAccepted func(), registry *DeviceRegistry, chunkIndex *ChunkFileIndex) http.Handler {
	rx := newTransferReceiver(root, reconstruct, transferAccepted, registry, chunkIndex)
	if ctx != nil {
		go rx.cleanupLoop(ctx)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/transfer/start", rx.start)
	mux.HandleFunc("/transfer/chunk", rx.chunk)
	mux.HandleFunc("/transfer/complete", rx.complete)
	return mux
}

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

func (rx *transferReceiver) cleanupExpiredAndStaleStaging() {
	now := time.Now()
	ttl := rx.stagingTTL
	if ttl <= 0 {
		ttl = defaultTransferStagingTTL
	}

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

	stagingBase := filepath.Join(rx.projectRoot, "File Chunks", ".transfers")
	entries, err := os.ReadDir(stagingBase)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dirPath := filepath.Clean(filepath.Join(stagingBase, entry.Name()))
		if inUse[dirPath] {
			continue
		}
		if info, statErr := entry.Info(); statErr == nil && now.Sub(info.ModTime()) > ttl {
			_ = os.RemoveAll(dirPath)
		}
	}
}

func (rx *transferReceiver) start(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	peerID, authErr := authenticatePeerMTLS(rx.registry, r, "")
	if authErr != nil {
		http.Error(w, authErr.Error(), http.StatusUnauthorized)
		return
	}

	var meta FileMetadata
	if err := readTransferJSON(w, r, &meta); err != nil {
		http.Error(w, "Invalid transfer metadata", http.StatusBadRequest)
		return
	}
	if err := validateFileMetadata(meta); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if meta.DeviceID != peerID {
		http.Error(w, "Sender device identity does not match authenticated mTLS certificate", http.StatusUnauthorized)
		return
	}
	if meta.ChunkSize > maxTransferChunkSize {
		http.Error(w, "Chunk size exceeds 16 MiB transfer limit", http.StatusBadRequest)
		return
	}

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
		http.Error(w, "Too many concurrent transfers for this peer", http.StatusTooManyRequests)
		return
	}
	if len(rx.transfers) >= 64 {
		http.Error(w, "Too many active transfers", http.StatusServiceUnavailable)
		return
	}

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		http.Error(w, "Cannot create transfer ID", http.StatusInternalServerError)
		return
	}
	transferID := hex.EncodeToString(nonce[:])

	stagingBase := filepath.Join(rx.projectRoot, "File Chunks", ".transfers")
	if err := os.MkdirAll(stagingBase, 0755); err != nil {
		http.Error(w, "Cannot create transfer storage", http.StatusInternalServerError)
		return
	}
	safePrefix := strings.NewReplacer("/", "_", "\\", "_", "*", "_").Replace(meta.FileName)
	stageRoot, err := os.MkdirTemp(stagingBase, safePrefix+"-incoming-")
	if err != nil {
		http.Error(w, "Cannot create transfer folder", http.StatusInternalServerError)
		return
	}
	stageDir := filepath.Join(stageRoot, filepath.FromSlash(meta.FileName))
	if err := os.MkdirAll(stageDir, 0755); err != nil {
		http.Error(w, "Cannot create chunk folder", http.StatusInternalServerError)
		return
	}

	priorDirs := findPriorStagingFolders(stagingBase, safePrefix+"-incoming-", stageRoot)
	missing := make([]int, 0)
	reused := make([]bool, len(meta.ChunkHashes))

	for idx := range meta.ChunkHashes {
		blkName := fmt.Sprintf("chunk_%d.chunk", idx)
		cachedPath := filepath.Join(rx.projectRoot, "File Chunks", meta.FileName, blkName)
		_, readErr := readVerifiedChunk(cachedPath, meta, idx)
		switch {
		case os.IsNotExist(readErr) || readErr == errChunkMismatch || errors.Is(readErr, ErrReceivedChunkIntegrity):
			if resumed, ok := readResumedStagedChunk(priorDirs, meta, idx); ok {
				if os.WriteFile(filepath.Join(stageDir, blkName), resumed, 0644) == nil {
					continue
				}
			}
			missing = append(missing, idx)
		case readErr != nil:
			http.Error(w, "Cannot read cached chunk", http.StatusInternalServerError)
			return
		default:
			reused[idx] = true
		}
	}

	ttl := rx.stagingTTL
	if ttl <= 0 {
		ttl = defaultTransferStagingTTL
	}
	rx.transfers[transferID] = &incomingTransfer{
		senderKey:      peerID,
		metadata:       meta,
		root:           stageRoot,
		reusedChunks:   reused,
		receivedChunks: make(map[int]int),
		expires:        time.Now().Add(ttl),
	}
	writeTransferJSON(w, TransferPlan{TransferID: transferID, NeededChunks: missing})
}

var errChunkMismatch = fmt.Errorf("chunk size or hash mismatch")

func readVerifiedChunk(path string, meta FileMetadata, idx int) ([]byte, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	wantSize := meta.ChunkSize
	if idx == len(meta.ChunkHashes)-1 {
		wantSize = meta.FileSize - int64(idx)*meta.ChunkSize
	}
	if wantSize > maxTransferChunkSize {
		return nil, fmt.Errorf("chunk size exceeds transfer limit")
	}

	buf, err := io.ReadAll(io.LimitReader(handle, wantSize+1))
	if err != nil {
		return nil, err
	}
	if err := ValidateReceivedChunkIntegrity(meta, idx, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func (rx *transferReceiver) chunk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	peerID, authErr := authenticatePeerMTLS(rx.registry, r, "")
	if authErr != nil {
		http.Error(w, authErr.Error(), http.StatusUnauthorized)
		return
	}

	rx.mutex.Lock()
	session := rx.transfers[r.URL.Query().Get("transferId")]
	rx.mutex.Unlock()
	if session == nil {
		http.Error(w, "Unknown or expired transfer", http.StatusNotFound)
		return
	}

	session.mu.RLock()
	defer session.mu.RUnlock()
	if session.senderKey != peerID {
		http.Error(w, "Transfer belongs to a different peer", http.StatusUnauthorized)
		return
	}
	if time.Now().After(session.expires) {
		http.Error(w, "Unknown or expired transfer", http.StatusNotFound)
		return
	}
	if session.completed {
		http.Error(w, "Transfer already completed", http.StatusConflict)
		return
	}

	idx, err := strconv.Atoi(r.URL.Query().Get("chunkIndex"))
	if err != nil || idx < 0 || idx >= len(session.metadata.ChunkHashes) {
		http.Error(w, "Invalid chunk index", http.StatusBadRequest)
		return
	}
	wantSize := session.metadata.ChunkSize
	if idx == len(session.metadata.ChunkHashes)-1 {
		wantSize = session.metadata.FileSize - int64(idx)*session.metadata.ChunkSize
	}
	if wantSize > maxTransferChunkSize {
		http.Error(w, "Chunk exceeds transfer limit", http.StatusBadRequest)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, wantSize+1)
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Cannot read chunk", http.StatusBadRequest)
		return
	}
	if err := ValidateReceivedChunkIntegrity(session.metadata, idx, payload); err != nil {
		http.Error(w, "Chunk size or hash mismatch", http.StatusBadRequest)
		return
	}

	dest := filepath.Join(session.root, session.metadata.FileName, fmt.Sprintf("chunk_%d.chunk", idx))
	if err := os.WriteFile(dest, payload, 0644); err != nil {
		http.Error(w, "Cannot save chunk", http.StatusInternalServerError)
		return
	}

	// Count each verified chunk once even when the sender retries an upload.
	session.receivedMu.Lock()
	session.receivedChunks[idx] = len(payload)
	session.receivedMu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (rx *transferReceiver) complete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	peerID, authErr := authenticatePeerMTLS(rx.registry, r, "")
	if authErr != nil {
		http.Error(w, authErr.Error(), http.StatusUnauthorized)
		return
	}

	var req struct {
		TransferID string `json:"transferId"`
	}
	if err := readTransferJSON(w, r, &req); err != nil {
		http.Error(w, "Invalid completion request", http.StatusBadRequest)
		return
	}

	rx.mutex.Lock()
	session := rx.transfers[req.TransferID]
	rx.mutex.Unlock()
	if session == nil {
		http.Error(w, "Unknown or expired transfer", http.StatusNotFound)
		return
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	if session.senderKey != peerID {
		http.Error(w, "Transfer belongs to a different peer", http.StatusUnauthorized)
		return
	}
	if time.Now().After(session.expires) {
		http.Error(w, "Unknown or expired transfer", http.StatusNotFound)
		return
	}
	if session.completed {
		writeTransferJSON(w, TransferCompletion{
			TransferID:   req.TransferID,
			Completed:    session.conflictFile == "" && !session.keepLocal,
			ConflictFile: session.conflictFile,
			KeepLocal:    session.keepLocal,
			FileHash:     session.metadata.FileHash,
		})
		return
	}

	if !rx.materializeAndVerifyStaging(w, r, req.TransferID, session) {
		return
	}

	// Reconstruction implementation: Nisham Karki.
	if rx.reconstruct == nil {
		http.Error(w, "Reconstruction unavailable", http.StatusInternalServerError)
		return
	}
	// Count network data while the session lock keeps uploads out.
	stats := ReceivedTransferStats{ChunksReceived: len(session.receivedChunks)}
	for _, size := range session.receivedChunks {
		stats.BytesReceived += int64(size)
	}

	if applyErr := rx.reconstruct(session.metadata, session.root, stats); applyErr != nil {
		var keepErr *KeepLocalError
		var conflictErr *SyncConflictError
		switch {
		case errors.As(applyErr, &keepErr):
			session.completed, session.keepLocal = true, true
			os.RemoveAll(session.root)
			writeTransferJSON(w, TransferCompletion{TransferID: req.TransferID, KeepLocal: true})
		case errors.As(applyErr, &conflictErr):
			session.completed = true
			session.conflictFile = conflictErr.ConflictFile
			os.RemoveAll(session.root)
			writeTransferJSON(w, TransferCompletion{TransferID: req.TransferID, ConflictFile: conflictErr.ConflictFile})
		default:
			reportTransferFailure(w, req.TransferID, session.metadata.FileName, "Apply verified file", applyErr, http.StatusInternalServerError)
		}
		return
	}

	if err := cacheVerifiedTransfer(rx.projectRoot, session.root, session.metadata, rx.chunkIndex); err != nil {
		reportTransferFailure(w, req.TransferID, session.metadata.FileName, "Cache verified chunks", err, http.StatusInternalServerError)
		return
	}
	cleanupFileStagingFolders(filepath.Join(rx.projectRoot, "File Chunks", ".transfers"), strings.ReplaceAll(session.metadata.FileName, "*", "_")+"-incoming-")
	if rx.transferAccepted != nil {
		go rx.transferAccepted()
	}
	session.completed = true
	writeTransferJSON(w, TransferCompletion{TransferID: req.TransferID, Completed: true, FileHash: session.metadata.FileHash})
}

func (rx *transferReceiver) materializeAndVerifyStaging(w http.ResponseWriter, r *http.Request, transferID string, session *incomingTransfer) bool {
	for idx, isReused := range session.reusedChunks {
		if !isReused {
			continue
		}
		blkName := fmt.Sprintf("chunk_%d.chunk", idx)
		cachedPath := filepath.Join(rx.projectRoot, "File Chunks", session.metadata.FileName, blkName)
		payload, err := readVerifiedChunk(cachedPath, session.metadata, idx)
		if err != nil {
			reportTransferFailure(w, transferID, session.metadata.FileName, fmt.Sprintf("Read cached chunk %d", idx), err, http.StatusConflict)
			return false
		}
		stagedPath := filepath.Join(session.root, session.metadata.FileName, blkName)
		if err := os.WriteFile(stagedPath, payload, 0644); err != nil {
			reportTransferFailure(w, transferID, session.metadata.FileName, fmt.Sprintf("Stage cached chunk %d", idx), err, http.StatusInternalServerError)
			return false
		}
	}

	for idx, wantHash := range session.metadata.ChunkHashes {
		blkPath := filepath.Join(session.root, session.metadata.FileName, fmt.Sprintf("chunk_%d.chunk", idx))
		if _, err := readVerifiedChunk(blkPath, session.metadata, idx); err != nil {
			if rx.registry != nil && rx.registry.Status().Registered {
				if peerBytes, _, peerErr := rx.registry.RetrieveChunk(r.Context(), wantHash); peerErr == nil {
					if os.WriteFile(blkPath, peerBytes, 0644) == nil {
						if _, recheckErr := readVerifiedChunk(blkPath, session.metadata, idx); recheckErr == nil {
							// Count a verified peer fetch as network data for this chunk.
							session.receivedChunks[idx] = len(peerBytes)
							continue
						}
					}
				}
			}
			reportTransferFailure(w, transferID, session.metadata.FileName, fmt.Sprintf("Verify chunk %d", idx), err, http.StatusConflict)
			return false
		}
	}
	return true
}

func findPriorStagingFolders(stagingRoot, prefix, currentRoot string) []string {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		candidate := filepath.Join(stagingRoot, entry.Name())
		if filepath.Clean(candidate) != filepath.Clean(currentRoot) {
			dirs = append(dirs, candidate)
		}
	}
	return dirs
}

func readResumedStagedChunk(priorDirs []string, meta FileMetadata, idx int) ([]byte, bool) {
	blkName := fmt.Sprintf("chunk_%d.chunk", idx)
	for _, dir := range priorDirs {
		p := filepath.Join(dir, meta.FileName, blkName)
		if data, err := readVerifiedChunk(p, meta, idx); err == nil {
			return data, true
		}
	}
	return nil, false
}

func cleanupFileStagingFolders(stagingRoot, prefix string) {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), prefix) {
			_ = os.RemoveAll(filepath.Join(stagingRoot, entry.Name()))
		}
	}
}
