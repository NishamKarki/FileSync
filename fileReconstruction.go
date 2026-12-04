// Author: Nisham Karki

package main

import (
	"FileSyncWails/network"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// StoredChunk holds the sequential index and filesystem location of a cached block.
type StoredChunk struct {
	Index    int
	FilePath string
}

// Rabindra Neupane / Nisham Karki
// ReconstructFile verifies and repairs damaged/missing chunks from local source or peers,
// assembles the file into Reconstructed Files, and validates the final SHA-256 digest.
func (app *App) ReconstructFile(fileName string) error {
	cleanPath, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return err
	}
	fileName = cleanPath

	var metadata *network.FileMetadata
	if app.db != nil {
		loadedMeta, wasSynced, metaErr := app.loadReconstructionMetadata(fileName)
		if metaErr != nil {
			return fmt.Errorf("cannot load reconstruction metadata: %w", metaErr)
		}
		fmt.Printf("\nRECONSTRUCTION INTEGRITY CHECK: %s version %d\n", fileName, loadedMeta.Version)
		if repairErr := app.repairChunksBeforeReconstruction(fileName, loadedMeta, wasSynced); repairErr != nil {
			return fmt.Errorf("reconstruction stopped because damaged chunks could not be repaired: %w", repairErr)
		}
		metadata = loadedMeta
	} else if recoveryErr := app.recoverMissingChunksFromPeers(fileName); recoveryErr != nil {
		fmt.Println("Peer chunk recovery notice:", recoveryErr)
	}

	if err := app.reconstructStoredFile(fileName, metadata); err != nil {
		return err
	}

	sourcePath := filepath.Join(app.syncFolderPath, filepath.FromSlash(fileName))
	rebuiltPath := filepath.Join(app.reconstructedFilesPath, filepath.FromSlash(fileName))

	matched, err := VerifyFileIntegrity(sourcePath, rebuiltPath)
	if err != nil {
		return fmt.Errorf("file integrity verification error: %w", err)
	}
	if !matched {
		return fmt.Errorf("file integrity verification failed: SHA-256 checksums do not match")
	}

	fmt.Println("FILE INTEGRITY VERIFIED:", fileName)
	app.emitSystemLog("info", "Integrity", "Reconstructed and SHA-256 verified "+fileName)
	return nil
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Transfer size and hash verification: Rabindra Neupane
// reconstructStoredFile gathers cached chunks in order, stages a temporary assembly, and atomically installs it.
func (app *App) reconstructStoredFile(fileName string, metadata *network.FileMetadata) error {
	cleanPath, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return err
	}
	fileName = cleanPath

	chunkDir := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))
	orderedChunks, err := collectOrderedChunks(chunkDir)
	if err != nil {
		return err
	}

	if metadata != nil && len(orderedChunks) != len(metadata.ChunkHashes) {
		return fmt.Errorf("stored chunk count does not match transfer metadata")
	}
	if len(orderedChunks) == 0 && metadata == nil {
		return app.writeEmptyReconstructedFile(fileName)
	}

	stagedFile, err := os.CreateTemp(app.reconstructedFilesPath, "reconstruct-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary reconstructed file: %w", err)
	}
	stagedPath := stagedFile.Name()
	defer os.Remove(stagedPath)

	if err := assembleOrderedChunks(stagedFile, orderedChunks, fileName); err != nil {
		stagedFile.Close()
		return err
	}
	if err := stagedFile.Close(); err != nil {
		return err
	}

	if metadata != nil {
		if err := verifyStagedFileMetadata(stagedPath, metadata); err != nil {
			return err
		}
	}

	targetPath := filepath.Join(app.reconstructedFilesPath, filepath.FromSlash(fileName))
	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", err)
	}

	// Reconstruction implementation: Nisham Karki
	if err := replaceVerifiedFile(stagedPath, targetPath); err != nil {
		return fmt.Errorf("failed to replace reconstructed file: %w", err)
	}

	fmt.Println("FILE RECONSTRUCTED:", targetPath)
	return nil
}

func collectOrderedChunks(chunkDir string) ([]StoredChunk, error) {
	entries, err := os.ReadDir(chunkDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read chunk folder: %w", err)
	}

	var chunks []StoredChunk
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "chunk_") || !strings.HasSuffix(name, ".chunk") {
			continue
		}
		rawIdx := strings.TrimSuffix(strings.TrimPrefix(name, "chunk_"), ".chunk")
		idx, parseErr := strconv.Atoi(rawIdx)
		if parseErr != nil {
			continue
		}
		chunks = append(chunks, StoredChunk{
			Index:    idx,
			FilePath: filepath.Join(chunkDir, name),
		})
	}

	sort.Slice(chunks, func(i, j int) bool {
		return chunks[i].Index < chunks[j].Index
	})
	return chunks, nil
}

func (app *App) writeEmptyReconstructedFile(fileName string) error {
	sourcePath := filepath.Join(app.syncFolderPath, filepath.FromSlash(fileName))
	info, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("failed to check original file: %w", err)
	}
	if info.Size() != 0 {
		return fmt.Errorf("no chunks found for non-empty file: %s", fileName)
	}

	targetPath := filepath.Join(app.reconstructedFilesPath, filepath.FromSlash(fileName))
	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", err)
	}
	emptyOut, err := os.Create(targetPath)
	if err != nil {
		return fmt.Errorf("failed to create empty reconstructed file: %w", err)
	}
	emptyOut.Close()

	fmt.Println("EMPTY FILE RECONSTRUCTED:", targetPath)
	return nil
}

func assembleOrderedChunks(dst *os.File, chunks []StoredChunk, fileName string) error {
	for expectedIdx, blk := range chunks {
		if blk.Index != expectedIdx {
			return fmt.Errorf("missing chunk %d while reconstructing %s", expectedIdx, fileName)
		}
		src, err := os.Open(blk.FilePath)
		if err != nil {
			return fmt.Errorf("failed to open chunk %d: %w", blk.Index, err)
		}
		_, copyErr := io.Copy(dst, src)
		src.Close()
		if copyErr != nil {
			return fmt.Errorf("failed to write chunk %d: %w", blk.Index, copyErr)
		}
		fmt.Println("RECONSTRUCTED CHUNK:", blk.Index)
	}
	return nil
}

func verifyStagedFileMetadata(stagedPath string, meta *network.FileMetadata) error {
	handle, err := os.Open(stagedPath)
	if err != nil {
		return err
	}
	digest := sha256.New()
	written, readErr := io.Copy(digest, handle)
	closeErr := handle.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written != meta.FileSize || hex.EncodeToString(digest.Sum(nil)) != meta.FileHash {
		return fmt.Errorf("reconstructed file failed size or SHA-256 verification")
	}
	return nil
}

// Rabindra Neupane
// replaceVerifiedFile swaps the staged file into place with brief retries for transient Windows locks.
func replaceVerifiedFile(source, destination string) error {
	var renameErr error
	for try := 0; try < 5; try++ {
		renameErr = os.Rename(source, destination)
		if renameErr == nil {
			return nil
		}
		if try < 4 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return renameErr
}

// Rabindra Neupane
// recoverMissingChunksFromPeers pulls absent or corrupted chunks from online peers based on the active DB version.
func (app *App) recoverMissingChunksFromPeers(fileName string) error {
	if app.db == nil || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil
	}
	rows, err := app.db.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, fileName)
	if err != nil {
		return err
	}
	defer rows.Close()

	type chunkExpectation struct {
		idx    int
		digest string
	}
	var expected []chunkExpectation
	for rows.Next() {
		var item chunkExpectation
		if scanErr := rows.Scan(&item.idx, &item.digest); scanErr != nil {
			return scanErr
		}
		expected = append(expected, item)
	}
	if iterErr := rows.Err(); iterErr != nil {
		return iterErr
	}

	for _, item := range expected {
		localPath := filepath.Join(app.chunkStoragePath, fileName, fmt.Sprintf("chunk_%d.chunk", item.idx))
		localDigest, hashErr := hashStoredFile(localPath)
		if hashErr == nil && localDigest == item.digest {
			continue
		}
		if fetchErr := app.FetchMissingChunkFromPeers(app.ctx, fileName, item.idx, item.digest); fetchErr != nil {
			return fmt.Errorf("recover chunk %d of %s: %w", item.idx, fileName, fetchErr)
		}
	}
	return nil
}

// Nisham Karki
// loadReconstructionMetadata reads the current version, chunk hashes, and sync history from SQLite.
func (app *App) loadReconstructionMetadata(fileName string) (*network.FileMetadata, bool, error) {
	var versionID int64
	var currentVersion int
	var fileSize int64
	var fileHash, lastSyncedHash string

	err := app.db.QueryRow(`
		SELECT v.id, f.current_version, f.size, COALESCE(v.content_hash, ''), COALESCE(f.last_synced_hash, '')
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ?
		ORDER BY v.id DESC
		LIMIT 1`, fileName,
	).Scan(&versionID, &currentVersion, &fileSize, &fileHash, &lastSyncedHash)
	if err != nil {
		return nil, false, err
	}
	if fileHash == "" {
		return nil, false, fmt.Errorf("current version does not contain a complete-file SHA-256 hash")
	}

	rows, err := app.db.Query(`
		SELECT chunk_index, chunk_hash
		FROM chunks
		WHERE file_version_id = ?
		ORDER BY chunk_index`, versionID,
	)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	var chunkHashes []string
	for rows.Next() {
		var idx int
		var hash string
		if scanErr := rows.Scan(&idx, &hash); scanErr != nil {
			return nil, false, scanErr
		}
		if idx != len(chunkHashes) {
			return nil, false, fmt.Errorf("chunk history is incomplete: expected index %d but database returned %d", len(chunkHashes), idx)
		}
		chunkHashes = append(chunkHashes, hash)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	meta := &network.FileMetadata{
		FileID:      fileName,
		FileName:    fileName,
		Version:     currentVersion,
		FileSize:    fileSize,
		ChunkSize:   int64(app.effectiveChunkSize()),
		ChunkHashes: chunkHashes,
		FileHash:    fileHash,
	}
	return meta, lastSyncedHash != "", nil
}

// Nisham Karki
func expectedReconstructionChunkSize(meta *network.FileMetadata, index int) (int64, error) {
	if index < 0 || index >= len(meta.ChunkHashes) {
		return 0, fmt.Errorf("invalid chunk index %d", index)
	}
	want := meta.ChunkSize
	if index == len(meta.ChunkHashes)-1 {
		want = meta.FileSize - int64(index)*meta.ChunkSize
	}
	if want < 0 {
		return 0, fmt.Errorf("invalid expected size for chunk %d", index)
	}
	return want, nil
}

// Nisham Karki
func verifyChunkData(meta *network.FileMetadata, index int, data []byte) error {
	wantSize, err := expectedReconstructionChunkSize(meta, index)
	if err != nil {
		return err
	}
	if int64(len(data)) != wantSize {
		return fmt.Errorf("SIZE_MISMATCH: expected %d bytes, found %d bytes", wantSize, len(data))
	}
	sum := sha256.Sum256(data)
	gotHash := hex.EncodeToString(sum[:])
	wantHash := meta.ChunkHashes[index]
	if gotHash != wantHash {
		return fmt.Errorf("HASH_MISMATCH: expected %s, found %s", wantHash, gotHash)
	}
	return nil
}

// Nisham Karki
func verifyStoredChunk(chunkPath string, meta *network.FileMetadata, index int) ([]byte, error) {
	wantSize, err := expectedReconstructionChunkSize(meta, index)
	if err != nil {
		return nil, err
	}
	handle, err := os.Open(chunkPath)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	data, err := io.ReadAll(io.LimitReader(handle, wantSize+1))
	if err != nil {
		return nil, err
	}
	if err := verifyChunkData(meta, index, data); err != nil {
		return nil, err
	}
	return data, nil
}

// Nisham Karki
func (app *App) recoverChunkFromOriginalFile(fileName string, meta *network.FileMetadata, index int) ([]byte, error) {
	srcPath := filepath.Join(app.syncFolderPath, filepath.FromSlash(fileName))
	handle, err := os.Open(srcPath)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	wantSize, err := expectedReconstructionChunkSize(meta, index)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, int(wantSize))
	n, err := handle.ReadAt(buf, int64(index)*meta.ChunkSize)
	if err != nil {
		return nil, err
	}
	if n != len(buf) {
		return nil, fmt.Errorf("original file returned only %d of %d bytes", n, len(buf))
	}
	if err := verifyChunkData(meta, index, buf); err != nil {
		return nil, fmt.Errorf("local source does not contain the expected version: %w", err)
	}
	return buf, nil
}

// Nisham Karki
func saveRecoveredChunk(chunkPath string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(chunkPath), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(chunkPath), ".recovered-chunk-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return replaceVerifiedFile(tmpPath, chunkPath)
}

// Nisham Karki
func (app *App) recoverChunkLocally(fileName string, meta *network.FileMetadata, index int, chunkPath string) error {
	fmt.Printf("Attempting local recovery for chunk %d...\n", index)
	data, err := app.recoverChunkFromOriginalFile(fileName, meta, index)
	if err != nil {
		return err
	}
	if err := saveRecoveredChunk(chunkPath, data); err != nil {
		return err
	}
	fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED LOCAL FILE\n", index)
	return nil
}

// Nisham Karki / Rabindra Neupane
func (app *App) recoverChunkFromPeers(fileName string, meta *network.FileMetadata, index int) error {
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registry is unavailable")
	}
	if !app.deviceRegistry.Status().Registered {
		return fmt.Errorf("device is not registered with FileSync coordinator")
	}
	fmt.Printf("Searching FileSync peers for chunk %d...\n", index)
	sourceDevice, err := app.fetchMissingChunkFromPeers(app.ctx, fileName, index, meta.ChunkHashes[index])
	if err != nil {
		return err
	}
	chunkPath := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName), fmt.Sprintf("chunk_%d.chunk", index))
	if _, err := verifyStoredChunk(chunkPath, meta, index); err != nil {
		return fmt.Errorf("peer replacement failed integrity verification: %w", err)
	}
	peerLabel := sourceDevice.DeviceName
	if peerLabel == "" {
		peerLabel = sourceDevice.DeviceID
	}
	if peerLabel == "" {
		peerLabel = "unknown peer"
	}
	if sourceDevice.DeviceIP != "" {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s (%s)\n", index, peerLabel, sourceDevice.DeviceIP)
	} else {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s\n", index, peerLabel)
	}
	app.emitSystemLog("info", "Recovery", fmt.Sprintf("Recovered chunk %d of %s from peer %s", index, fileName, peerLabel))
	return nil
}

// Nisham Karki
// repairChunksBeforeReconstruction verifies every stored chunk against SQLite metadata
// and repairs missing or corrupted chunks from peers or the verified local source.
func (app *App) repairChunksBeforeReconstruction(fileName string, meta *network.FileMetadata, wasSynced bool) error {
	chunkFolder := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))
	if err := os.MkdirAll(chunkFolder, 0755); err != nil {
		return err
	}

	repaired := 0
	for index := range meta.ChunkHashes {
		chunkPath := filepath.Join(chunkFolder, fmt.Sprintf("chunk_%d.chunk", index))
		if _, err := verifyStoredChunk(chunkPath, meta, index); err == nil {
			fmt.Printf("CHUNK %d: VERIFIED\n", index)
			continue
		} else {
			fmt.Printf("CHUNK %d: CORRUPT OR MISSING (%v)\n", index, err)
		}

		var primaryErr, fallbackErr error
		if wasSynced {
			primaryErr = app.recoverChunkFromPeers(fileName, meta, index)
			if primaryErr != nil {
				fallbackErr = app.recoverChunkLocally(fileName, meta, index, chunkPath)
			}
		} else {
			primaryErr = app.recoverChunkLocally(fileName, meta, index, chunkPath)
			if primaryErr != nil {
				fallbackErr = app.recoverChunkFromPeers(fileName, meta, index)
			}
		}

		if primaryErr != nil && fallbackErr != nil {
			return fmt.Errorf("chunk %d recovery failed; primary source: %v; fallback source: %v", index, primaryErr, fallbackErr)
		}
		if _, err := verifyStoredChunk(chunkPath, meta, index); err != nil {
			return fmt.Errorf("chunk %d still failed verification after recovery: %w", index, err)
		}
		fmt.Printf("CHUNK %d: REPAIRED AND VERIFIED\n", index)
		repaired++
	}

	fmt.Printf("INTEGRITY CHECK COMPLETE: %d chunk(s) repaired, %d chunk(s) verified\n", repaired, len(meta.ChunkHashes))
	return nil
}
