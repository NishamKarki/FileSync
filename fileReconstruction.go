// Author: Nisham Karki
//
// File reconstruction, chunk verification, and recovery logic for FileSync.
//
// This file rebuilds complete files from cached chunks while validating every
// stage against stored metadata. Missing or corrupted chunks can be recovered
// from the current local source or from another registered FileSync peer before
// reconstruction continues. Final files are staged first and verified with
// SHA-256 before being installed into Reconstructed Files.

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
//
// Reconstruction uses the numeric index to restore the original byte order.
// FilePath identifies the verified local chunk file that will be streamed into
// the reconstructed output.
type StoredChunk struct {
	Index    int
	FilePath string
}

// Rabindra Neupane / Nisham Karki
// ReconstructFile verifies and repairs damaged/missing chunks from local source or peers,
// assembles the file into Reconstructed Files, and validates the final SHA-256 digest.
//
// The reconstruction workflow is intentionally defensive. When metadata is
// available, every expected chunk is checked before assembly and any damaged
// block must be repaired successfully before the complete file is produced.
func (app *App) ReconstructFile(fileName string) error {
	// Normalize and confine the requested file path before using it to access
	// Synced Files, File Chunks, or Reconstructed Files.
	cleanPath, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return err
	}
	fileName = cleanPath

	// Metadata provides the expected file version, complete-file SHA-256, chunk
	// hashes, and expected chunk count used during integrity verification.
	var metadata *network.FileMetadata

	// When SQLite is available, use the current recorded version as the trusted
	// reconstruction specification and repair every invalid chunk first.
	if app.db != nil {
		loadedMeta, wasSynced, metaErr := app.loadReconstructionMetadata(fileName)
		if metaErr != nil {
			return fmt.Errorf("cannot load reconstruction metadata: %w", metaErr)
		}

		fmt.Printf("\nRECONSTRUCTION INTEGRITY CHECK: %s version %d\n", fileName, loadedMeta.Version)

		// Reconstruction stops if any expected chunk cannot be restored from a
		// verified source. This prevents assembling a knowingly incomplete file.
		if repairErr := app.repairChunksBeforeReconstruction(fileName, loadedMeta, wasSynced); repairErr != nil {
			return fmt.Errorf("reconstruction stopped because damaged chunks could not be repaired: %w", repairErr)
		}

		metadata = loadedMeta

		// Without the metadata database, attempt the older peer-recovery path.
		// Failure is reported as a notice because reconstruction can still inspect
		// whatever chunks are already present locally.
	} else if recoveryErr := app.recoverMissingChunksFromPeers(fileName); recoveryErr != nil {
		fmt.Println("Peer chunk recovery notice:", recoveryErr)
	}

	// Assemble the cached chunk files into a staged complete file. Metadata,
	// when available, is used inside the helper for count and hash verification.
	if err := app.reconstructStoredFile(fileName, metadata); err != nil {
		return err
	}

	// Resolve the active source and newly reconstructed output paths for the
	// final independent whole-file integrity comparison.
	sourcePath := filepath.Join(app.syncFolderPath, filepath.FromSlash(fileName))
	rebuiltPath := filepath.Join(app.reconstructedFilesPath, filepath.FromSlash(fileName))

	// Hash both files from disk rather than trusting the earlier chunk checks.
	// Matching SHA-256 digests prove that reconstruction reproduced the exact
	// byte sequence of the current source file.
	matched, err := VerifyFileIntegrity(sourcePath, rebuiltPath)
	if err != nil {
		return fmt.Errorf("file integrity verification error: %w", err)
	}

	// A successful assembly is not accepted when its final digest differs.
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
//
// The final destination is never written directly. Chunks are assembled into a
// temporary file first so incomplete reconstruction cannot overwrite a previous
// valid output.
func (app *App) reconstructStoredFile(fileName string, metadata *network.FileMetadata) error {
	// Validate the relative path again because this helper can also be called
	// independently from ReconstructFile.
	cleanPath, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return err
	}
	fileName = cleanPath

	// Locate the cache directory belonging to this file and collect only valid
	// FileSync chunk filenames in numeric order.
	chunkDir := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))
	orderedChunks, err := collectOrderedChunks(chunkDir)
	if err != nil {
		return err
	}

	// When transfer metadata is known, the number of cached chunks must match
	// the expected hash list before any assembly begins.
	if metadata != nil && len(orderedChunks) != len(metadata.ChunkHashes) {
		return fmt.Errorf("stored chunk count does not match transfer metadata")
	}

	// A file with no chunks is legitimate only in the metadata-free path when
	// the original source itself is confirmed to be empty.
	if len(orderedChunks) == 0 && metadata == nil {
		return app.writeEmptyReconstructedFile(fileName)
	}

	// Stage reconstruction in a temporary file under Reconstructed Files.
	// The temporary path is cleaned automatically if any later step fails.
	stagedFile, err := os.CreateTemp(app.reconstructedFilesPath, "reconstruct-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary reconstructed file: %w", err)
	}

	stagedPath := stagedFile.Name()
	defer os.Remove(stagedPath)

	// Stream every ordered chunk into the staged output. The helper also checks
	// for missing numeric indexes before writing each block.
	if err := assembleOrderedChunks(stagedFile, orderedChunks, fileName); err != nil {
		stagedFile.Close()
		return err
	}

	// Close the staged file before hashing or renaming it so all written data is
	// finalized on the filesystem.
	if err := stagedFile.Close(); err != nil {
		return err
	}

	// When authoritative metadata exists, verify both the final byte count and
	// whole-file SHA-256 before publishing the reconstruction.
	if metadata != nil {
		if err := verifyStagedFileMetadata(stagedPath, metadata); err != nil {
			return err
		}
	}

	// Recreate any nested parent directories required by the original relative path.
	targetPath := filepath.Join(app.reconstructedFilesPath, filepath.FromSlash(fileName))
	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", err)
	}

	// Reconstruction implementation: Nisham Karki
	// Publish the completed staged file only after assembly and integrity
	// verification have succeeded.
	if err := replaceVerifiedFile(stagedPath, targetPath); err != nil {
		return fmt.Errorf("failed to replace reconstructed file: %w", err)
	}

	fmt.Println("FILE RECONSTRUCTED:", targetPath)
	return nil
}

// collectOrderedChunks discovers FileSync chunk files and returns them in numeric index order.
//
// Chunk filenames cannot be sorted lexically because chunk_10 would otherwise
// appear before chunk_2. Numeric parsing ensures reconstruction follows the
// original byte sequence.
func collectOrderedChunks(chunkDir string) ([]StoredChunk, error) {
	// Read the per-file chunk directory before reconstruction begins.
	entries, err := os.ReadDir(chunkDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read chunk folder: %w", err)
	}

	var chunks []StoredChunk

	// Inspect each directory entry and accept only normal FileSync chunk names.
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		name := entry.Name()

		// Ignore temporary files or unrelated files that do not follow the
		// chunk_<index>.chunk naming convention.
		if !strings.HasPrefix(name, "chunk_") || !strings.HasSuffix(name, ".chunk") {
			continue
		}

		// Extract the numeric index from the filename. Invalid names are ignored
		// because their ordering cannot be trusted during reconstruction.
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

	// Sort numerically so chunk bytes are written in their original positions.
	sort.Slice(chunks, func(i, j int) bool {
		return chunks[i].Index < chunks[j].Index
	})

	return chunks, nil
}

// writeEmptyReconstructedFile handles reconstruction of a legitimate zero-byte file.
//
// No chunk files exist for an empty source, so the original file size is checked
// before creating an empty output. This prevents a missing chunk directory from
// being mistaken for a valid empty file.
func (app *App) writeEmptyReconstructedFile(fileName string) error {
	// Verify the active source file still exists and is truly empty.
	sourcePath := filepath.Join(app.syncFolderPath, filepath.FromSlash(fileName))
	info, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("failed to check original file: %w", err)
	}

	// A non-empty file with zero cached chunks indicates missing reconstruction
	// data and must fail instead of silently producing an empty output.
	if info.Size() != 0 {
		return fmt.Errorf("no chunks found for non-empty file: %s", fileName)
	}

	// Recreate the destination hierarchy before creating the zero-byte file.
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

// assembleOrderedChunks streams cached chunks into the reconstruction output in sequence.
//
// Contiguous numeric indexes are required. A gap indicates that reconstruction
// is missing part of the original byte stream and must fail immediately.
func assembleOrderedChunks(dst *os.File, chunks []StoredChunk, fileName string) error {
	for expectedIdx, blk := range chunks {
		// The sorted position must match the stored chunk index. This catches
		// missing indexes such as chunk_0, chunk_1, chunk_3.
		if blk.Index != expectedIdx {
			return fmt.Errorf("missing chunk %d while reconstructing %s", expectedIdx, fileName)
		}

		// Open each chunk only when it is ready to be appended to the output.
		src, err := os.Open(blk.FilePath)
		if err != nil {
			return fmt.Errorf("failed to open chunk %d: %w", blk.Index, err)
		}

		// Stream the complete chunk into the staged reconstruction.
		_, copyErr := io.Copy(dst, src)
		src.Close()

		// A partial or failed chunk write invalidates the reconstructed byte sequence.
		if copyErr != nil {
			return fmt.Errorf("failed to write chunk %d: %w", blk.Index, copyErr)
		}

		fmt.Println("RECONSTRUCTED CHUNK:", blk.Index)
	}

	return nil
}

// verifyStagedFileMetadata validates a reconstructed staging file against transfer metadata.
//
// Both size and SHA-256 are checked. Size catches truncation or extra bytes,
// while the cryptographic digest detects content changes even when the file
// length remains identical.
func verifyStagedFileMetadata(stagedPath string, meta *network.FileMetadata) error {
	// Reopen the completed staged output so verification measures the bytes
	// actually written to disk.
	handle, err := os.Open(stagedPath)
	if err != nil {
		return err
	}

	// Hash the entire staged file while counting the number of bytes read.
	digest := sha256.New()
	written, readErr := io.Copy(digest, handle)
	closeErr := handle.Close()

	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}

	// Require both the expected file size and complete-file SHA-256 before the
	// staged output is eligible for atomic installation.
	if written != meta.FileSize || hex.EncodeToString(digest.Sum(nil)) != meta.FileHash {
		return fmt.Errorf("reconstructed file failed size or SHA-256 verification")
	}

	return nil
}

// Rabindra Neupane
// replaceVerifiedFile swaps the staged file into place with brief retries for transient Windows locks.
//
// Some Windows applications hold files briefly after access. Retrying avoids
// failing an otherwise valid reconstruction because of a short-lived lock.
func replaceVerifiedFile(source, destination string) error {
	var renameErr error

	// Retry the rename a small fixed number of times rather than waiting indefinitely.
	for try := 0; try < 5; try++ {
		renameErr = os.Rename(source, destination)
		if renameErr == nil {
			return nil
		}

		// Pause only when another attempt remains.
		if try < 4 {
			time.Sleep(100 * time.Millisecond)
		}
	}

	return renameErr
}

// Rabindra Neupane
// recoverMissingChunksFromPeers pulls absent or corrupted chunks from online peers based on the active DB version.
//
// This compatibility recovery path uses SQLite to determine which chunk hashes
// belong to the file's current version, then requests only the blocks that are
// absent or fail their local hash check.
func (app *App) recoverMissingChunksFromPeers(fileName string) error {
	// Peer recovery requires both version metadata and a registered coordinator identity.
	if app.db == nil || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil
	}

	// Query the chunk hashes belonging specifically to the file's current version.
	// Ordering by chunk_index preserves the expected reconstruction sequence.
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

	// Keep only the expected index/hash pair required for local validation and recovery.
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

	// Surface database iteration errors that occur after the query begins.
	if iterErr := rows.Err(); iterErr != nil {
		return iterErr
	}

	// Verify every locally cached chunk against the expected SHA-256. Valid
	// chunks are reused immediately; only missing or mismatched blocks are fetched.
	for _, item := range expected {
		localPath := filepath.Join(app.chunkStoragePath, fileName, fmt.Sprintf("chunk_%d.chunk", item.idx))
		localDigest, hashErr := hashStoredFile(localPath)
		if hashErr == nil && localDigest == item.digest {
			continue
		}

		// Ask the distributed chunk-location system for another verified copy.
		if fetchErr := app.FetchMissingChunkFromPeers(app.ctx, fileName, item.idx, item.digest); fetchErr != nil {
			return fmt.Errorf("recover chunk %d of %s: %w", item.idx, fileName, fetchErr)
		}
	}

	return nil
}

// Nisham Karki
// loadReconstructionMetadata reads the current version, chunk hashes, and sync history from SQLite.
//
// The returned metadata becomes the trusted reconstruction specification.
// The boolean indicates whether the file has a previous shared synchronization
// base, which later influences the preferred recovery source.
func (app *App) loadReconstructionMetadata(fileName string) (*network.FileMetadata, bool, error) {
	var versionID int64
	var currentVersion int
	var fileSize int64
	var fileHash, lastSyncedHash string

	// Load the currently active file version together with its complete-file
	// digest and the last hash shared between peers.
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

	// Reconstruction requires a trusted complete-file digest. Without it,
	// chunk-level verification alone cannot prove the final file is correct.
	if fileHash == "" {
		return nil, false, fmt.Errorf("current version does not contain a complete-file SHA-256 hash")
	}

	// Load the ordered hash history for every chunk belonging to this exact
	// file version.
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

	// Build the hash list while ensuring the database contains contiguous chunk indexes.
	for rows.Next() {
		var idx int
		var hash string
		if scanErr := rows.Scan(&idx, &hash); scanErr != nil {
			return nil, false, scanErr
		}

		// A gap in history means FileSync cannot safely map each expected digest
		// to its reconstruction position.
		if idx != len(chunkHashes) {
			return nil, false, fmt.Errorf("chunk history is incomplete: expected index %d but database returned %d", len(chunkHashes), idx)
		}

		chunkHashes = append(chunkHashes, hash)
	}

	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	// Reconstruct the network metadata structure used by the existing integrity
	// helpers so local reconstruction follows the same verification model as transfer.
	meta := &network.FileMetadata{
		FileID:      fileName,
		FileName:    fileName,
		Version:     currentVersion,
		FileSize:    fileSize,
		ChunkSize:   int64(app.effectiveChunkSize()),
		ChunkHashes: chunkHashes,
		FileHash:    fileHash,
	}

	// A non-empty last_synced_hash means this file previously participated in a
	// successful peer sync and peer recovery is therefore preferred later.
	return meta, lastSyncedHash != "", nil
}

// Nisham Karki
// expectedReconstructionChunkSize calculates the exact byte length expected for one chunk.
//
// Every chunk except the last uses the configured fixed size. The final chunk
// may be shorter because the file size rarely divides evenly by the chunk size.
func expectedReconstructionChunkSize(meta *network.FileMetadata, index int) (int64, error) {
	// Reject indexes outside the metadata hash list before performing arithmetic.
	if index < 0 || index >= len(meta.ChunkHashes) {
		return 0, fmt.Errorf("invalid chunk index %d", index)
	}

	// Normal chunks use the complete fixed block size.
	want := meta.ChunkSize

	// Derive the final chunk length from total file size so a truncated or
	// oversized last block cannot pass integrity verification.
	if index == len(meta.ChunkHashes)-1 {
		want = meta.FileSize - int64(index)*meta.ChunkSize
	}

	// Negative size indicates internally inconsistent metadata.
	if want < 0 {
		return 0, fmt.Errorf("invalid expected size for chunk %d", index)
	}

	return want, nil
}

// Nisham Karki
// verifyChunkData validates one chunk against both its expected size and SHA-256 digest.
//
// Checking both properties catches truncation/extra bytes as well as same-size
// content corruption.
func verifyChunkData(meta *network.FileMetadata, index int, data []byte) error {
	// Determine the exact byte length expected at this chunk position.
	wantSize, err := expectedReconstructionChunkSize(meta, index)
	if err != nil {
		return err
	}

	// Reject incorrect byte counts before computing the cryptographic digest.
	if int64(len(data)) != wantSize {
		return fmt.Errorf("SIZE_MISMATCH: expected %d bytes, found %d bytes", wantSize, len(data))
	}

	// Hash the supplied bytes and compare them with the digest recorded for the
	// active file version.
	sum := sha256.Sum256(data)
	gotHash := hex.EncodeToString(sum[:])
	wantHash := meta.ChunkHashes[index]
	if gotHash != wantHash {
		return fmt.Errorf("HASH_MISMATCH: expected %s, found %s", wantHash, gotHash)
	}

	return nil
}

// Nisham Karki
// verifyStoredChunk reads one cached chunk with a strict size bound and validates its contents.
//
// Reading at most expected-size + 1 allows the verifier to detect an oversized
// chunk without loading arbitrarily large corrupted files into memory.
func verifyStoredChunk(chunkPath string, meta *network.FileMetadata, index int) ([]byte, error) {
	// Calculate the maximum legitimate size for this particular chunk.
	wantSize, err := expectedReconstructionChunkSize(meta, index)
	if err != nil {
		return nil, err
	}

	// Missing chunk files naturally fail here and can then enter recovery.
	handle, err := os.Open(chunkPath)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	// Read one byte beyond the expected size so oversized content cannot appear valid.
	data, err := io.ReadAll(io.LimitReader(handle, wantSize+1))
	if err != nil {
		return nil, err
	}

	// Apply the same size and SHA-256 validation used for recovered chunk data.
	if err := verifyChunkData(meta, index, data); err != nil {
		return nil, err
	}

	return data, nil
}

// Nisham Karki
// recoverChunkFromOriginalFile extracts one expected chunk directly from the active Synced Files copy.
//
// The local file is trusted only after the extracted bytes independently match
// the stored size and SHA-256 metadata for the requested chunk.
func (app *App) recoverChunkFromOriginalFile(fileName string, meta *network.FileMetadata, index int) ([]byte, error) {
	// Open the current workspace file as a possible recovery source.
	srcPath := filepath.Join(app.syncFolderPath, filepath.FromSlash(fileName))
	handle, err := os.Open(srcPath)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	// Allocate exactly the number of bytes expected for this chunk position.
	wantSize, err := expectedReconstructionChunkSize(meta, index)
	if err != nil {
		return nil, err
	}

	buf := make([]byte, int(wantSize))

	// Fixed-size chunking makes each chunk's byte offset deterministic:
	// index multiplied by the configured chunk size.
	n, err := handle.ReadAt(buf, int64(index)*meta.ChunkSize)
	if err != nil {
		return nil, err
	}

	// A short read means the active source cannot represent the expected version.
	if n != len(buf) {
		return nil, fmt.Errorf("original file returned only %d of %d bytes", n, len(buf))
	}

	// Never trust local recovery only because the read succeeded. The extracted
	// bytes must still match the metadata hash for this version.
	if err := verifyChunkData(meta, index, buf); err != nil {
		return nil, fmt.Errorf("local source does not contain the expected version: %w", err)
	}

	return buf, nil
}

// Nisham Karki
// saveRecoveredChunk stages verified recovery bytes before replacing the cached chunk.
//
// Temporary staging avoids leaving a partially written chunk at the canonical
// cache path if writing fails.
func saveRecoveredChunk(chunkPath string, data []byte) error {
	// Ensure nested per-file chunk directories exist.
	if err := os.MkdirAll(filepath.Dir(chunkPath), 0755); err != nil {
		return err
	}

	// Write recovery data to a sibling temporary file first.
	tmp, err := os.CreateTemp(filepath.Dir(chunkPath), ".recovered-chunk-*")
	if err != nil {
		return err
	}

	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	// A failed write or close prevents the temporary data from being published.
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	// Replace the existing corrupt/missing cache entry only after the complete
	// recovered block has been written successfully.
	return replaceVerifiedFile(tmpPath, chunkPath)
}

// Nisham Karki
// recoverChunkLocally repairs one cached chunk from the current verified workspace file.
func (app *App) recoverChunkLocally(fileName string, meta *network.FileMetadata, index int, chunkPath string) error {
	fmt.Printf("Attempting local recovery for chunk %d...\n", index)

	// Extract the exact chunk range and verify it against the expected metadata.
	data, err := app.recoverChunkFromOriginalFile(fileName, meta, index)
	if err != nil {
		return err
	}

	// Publish the verified bytes through temporary-file replacement.
	if err := saveRecoveredChunk(chunkPath, data); err != nil {
		return err
	}

	fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED LOCAL FILE\n", index)
	return nil
}

// Nisham Karki / Rabindra Neupane
// recoverChunkFromPeers asks the distributed chunk-location system for a replacement block.
//
// Peer data is verified again after it reaches the local cache. Recovery is
// considered successful only when the stored bytes match this file version's
// expected chunk size and SHA-256.
func (app *App) recoverChunkFromPeers(fileName string, meta *network.FileMetadata, index int) error {
	// Remote recovery requires an active coordinator-backed device registry.
	if app.deviceRegistry == nil {
		return fmt.Errorf("device registry is unavailable")
	}
	if !app.deviceRegistry.Status().Registered {
		return fmt.Errorf("device is not registered with FileSync coordinator")
	}

	fmt.Printf("Searching FileSync peers for chunk %d...\n", index)

	// Request the exact expected content hash. The distributed retrieval helper
	// locates an advertising peer, downloads the bytes, verifies SHA-256, and
	// installs them in local chunk storage.
	sourceDevice, err := app.fetchMissingChunkFromPeers(app.ctx, fileName, index, meta.ChunkHashes[index])
	if err != nil {
		return err
	}

	// Independently reopen and verify the newly stored peer chunk before allowing
	// reconstruction to rely on it.
	chunkPath := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName), fmt.Sprintf("chunk_%d.chunk", index))
	if _, err := verifyStoredChunk(chunkPath, meta, index); err != nil {
		return fmt.Errorf("peer replacement failed integrity verification: %w", err)
	}

	// Build the most useful available peer label for diagnostics and logs.
	peerLabel := sourceDevice.DeviceName
	if peerLabel == "" {
		peerLabel = sourceDevice.DeviceID
	}
	if peerLabel == "" {
		peerLabel = "unknown peer"
	}

	// Include IP information in console output when the registry supplied it.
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
//
// Recovery source priority depends on file history. Previously synchronized files
// prefer a peer because the peer may still hold the agreed version. Locally
// created/unsynced files prefer the active local source first.
func (app *App) repairChunksBeforeReconstruction(fileName string, meta *network.FileMetadata, wasSynced bool) error {
	// Ensure the file has a cache directory where repaired chunks can be installed.
	chunkFolder := filepath.Join(app.chunkStoragePath, filepath.FromSlash(fileName))
	if err := os.MkdirAll(chunkFolder, 0755); err != nil {
		return err
	}

	repaired := 0

	// Walk every expected chunk from metadata rather than trusting whichever
	// files happen to exist in the cache directory.
	for index := range meta.ChunkHashes {
		chunkPath := filepath.Join(chunkFolder, fmt.Sprintf("chunk_%d.chunk", index))

		// Valid cached chunks are reused immediately. Missing, wrong-sized, or
		// hash-mismatched chunks enter recovery.
		if _, err := verifyStoredChunk(chunkPath, meta, index); err == nil {
			fmt.Printf("CHUNK %d: VERIFIED\n", index)
			continue
		} else {
			fmt.Printf("CHUNK %d: CORRUPT OR MISSING (%v)\n", index, err)
		}

		var primaryErr, fallbackErr error

		// Files that were previously synchronized prefer peer recovery because
		// the expected metadata represents a version shared between devices.
		if wasSynced {
			primaryErr = app.recoverChunkFromPeers(fileName, meta, index)
			if primaryErr != nil {
				fallbackErr = app.recoverChunkLocally(fileName, meta, index, chunkPath)
			}

			// For files without prior shared history, prefer the current local source
			// and use the network only when local recovery cannot reproduce the hash.
		} else {
			primaryErr = app.recoverChunkLocally(fileName, meta, index, chunkPath)
			if primaryErr != nil {
				fallbackErr = app.recoverChunkFromPeers(fileName, meta, index)
			}
		}

		// Reconstruction fails closed only when neither trusted recovery source
		// can provide the expected chunk.
		if primaryErr != nil && fallbackErr != nil {
			return fmt.Errorf("chunk %d recovery failed; primary source: %v; fallback source: %v", index, primaryErr, fallbackErr)
		}

		// Verify the installed replacement one final time regardless of which
		// recovery source succeeded. Recovery success alone is never trusted.
		if _, err := verifyStoredChunk(chunkPath, meta, index); err != nil {
			return fmt.Errorf("chunk %d still failed verification after recovery: %w", index, err)
		}

		fmt.Printf("CHUNK %d: REPAIRED AND VERIFIED\n", index)
		repaired++
	}

	fmt.Printf("INTEGRITY CHECK COMPLETE: %d chunk(s) repaired, %d chunk(s) verified\n", repaired, len(meta.ChunkHashes))
	return nil
}
