// Author: Nisham Karki

// Reconstruction combines cached chunks in their recorded order.
// A missing or invalid chunk can be recovered and checked before the full file is published.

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
func (fileSyncApplication *App) ReconstructFile(workspaceFileName string) error {
	// Normalize and confine the requested file path before using it to access
	// Synced Files, File Chunks, or Reconstructed Files.
	rebuildCleanPath, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}
	workspaceFileName = rebuildCleanPath

	// Metadata provides the expected file version, complete-file SHA-256, chunk
	// hashes, and expected chunk count used during integrity verification.
	var reconstructFileMetadata *network.FileMetadata

	// When SQLite is available, use the current recorded version as the trusted
	// reconstruction specification and repair every invalid chunk first.
	if fileSyncApplication.localMetadataDatabase != nil {
		rebuildLoadedMeta, rebuildWasSynced, loadReconstructionError := fileSyncApplication.loadReconstructionMetadata(workspaceFileName)
		if loadReconstructionError != nil {
			return fmt.Errorf("cannot load reconstruction metadata: %w", loadReconstructionError)
		}

		fmt.Printf("\nRECONSTRUCTION INTEGRITY CHECK: %s version %d\n", workspaceFileName, rebuildLoadedMeta.Version)

		// Reconstruction stops if any expected chunk cannot be restored from a
		// verified source. This prevents assembling a knowingly incomplete file.
		if repairReconstructionError := fileSyncApplication.repairReconstructionChunks(workspaceFileName, rebuildLoadedMeta, rebuildWasSynced); repairReconstructionError != nil {
			return fmt.Errorf("reconstruction stopped because damaged chunks could not be repaired: %w", repairReconstructionError)
		}

		reconstructFileMetadata = rebuildLoadedMeta

		// Without the metadata database, attempt the older peer-recovery path.
		// Failure is reported as a notice because reconstruction can still inspect
		// whatever chunks are already present locally.
	} else if recoverMissingError := fileSyncApplication.recoverMissingChunks(workspaceFileName); recoverMissingError != nil {
		fmt.Println("Peer chunk recovery notice:", recoverMissingError)
	}

	// Assemble the cached chunk files into a staged complete file. Metadata,
	// when available, is used inside the helper for count and hash verification.
	if reconstructStoredError := fileSyncApplication.reconstructStoredFile(workspaceFileName, reconstructFileMetadata); reconstructStoredError != nil {
		return reconstructStoredError
	}

	// Resolve the active source and newly reconstructed output paths for the
	// final independent whole-file integrity comparison.
	rebuildSourcePath := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceFileName))
	rebuildRebuiltPath := filepath.Join(fileSyncApplication.rebuiltOutputPath, filepath.FromSlash(workspaceFileName))

	// Hash both files from disk rather than trusting the earlier chunk checks.
	// Matching SHA-256 digests prove that reconstruction reproduced the exact
	// byte sequence of the current source file.
	fileIntegrityMatched, validateWorkspaceError := VerifyFileIntegrity(rebuildSourcePath, rebuildRebuiltPath)
	if validateWorkspaceError != nil {
		return fmt.Errorf("file integrity verification error: %w", validateWorkspaceError)
	}

	// A successful assembly is not accepted when its final digest differs.
	if !fileIntegrityMatched {
		return fmt.Errorf("file integrity verification failed: SHA-256 checksums do not match")
	}

	fmt.Println("FILE INTEGRITY VERIFIED:", workspaceFileName)
	fileSyncApplication.emitSystemLog("info", "Integrity", "Reconstructed and SHA-256 verified "+workspaceFileName)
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
func (fileSyncApplication *App) reconstructStoredFile(workspaceFileName string, storedFileMetadata *network.FileMetadata) error {
	// Validate the relative path again because this helper can also be called
	// independently from ReconstructFile.
	rebuildCleanPath, validateWorkspaceError := validateWorkspacePath(workspaceFileName)
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}
	workspaceFileName = rebuildCleanPath

	// Locate the cache directory belonging to this file and collect only valid
	// FileSync chunk filenames in numeric order.
	rebuildChunkDir := filepath.Join(fileSyncApplication.chunkStoragePath, filepath.FromSlash(workspaceFileName))
	rebuildOrderedChunks, validateWorkspaceError := collectOrderedChunks(rebuildChunkDir)
	if validateWorkspaceError != nil {
		return validateWorkspaceError
	}

	// When transfer metadata is known, the number of cached chunks must match
	// the expected hash list before any assembly begins.
	if storedFileMetadata != nil && len(rebuildOrderedChunks) != len(storedFileMetadata.ChunkHashes) {
		return fmt.Errorf("stored chunk count does not match transfer metadata")
	}

	// A file with no chunks is legitimate only in the metadata-free path when
	// the original source itself is confirmed to be empty.
	if len(rebuildOrderedChunks) == 0 && storedFileMetadata == nil {
		return fileSyncApplication.reconstructEmptyFile(workspaceFileName)
	}

	// Stage reconstruction in a temporary file under Reconstructed Files.
	// The temporary path is cleaned automatically if any later step fails.
	rebuildStagedFile, validateWorkspaceError := os.CreateTemp(fileSyncApplication.rebuiltOutputPath, "reconstruct-*")
	if validateWorkspaceError != nil {
		return fmt.Errorf("failed to create temporary reconstructed file: %w", validateWorkspaceError)
	}

	rebuildStagedPath := rebuildStagedFile.Name()
	defer os.Remove(rebuildStagedPath)

	// Stream every ordered chunk into the staged output. The helper also checks
	// for missing numeric indexes before writing each block.
	if assembleOrderedError := assembleOrderedChunks(rebuildStagedFile, rebuildOrderedChunks, workspaceFileName); assembleOrderedError != nil {
		rebuildStagedFile.Close()
		return assembleOrderedError
	}

	// Close the staged file before hashing or renaming it so all written data is
	// finalized on the filesystem.
	if resourceCloseError := rebuildStagedFile.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	// When authoritative metadata exists, verify both the final byte count and
	// whole-file SHA-256 before publishing the reconstruction.
	if storedFileMetadata != nil {
		if verifyReconstructionError := verifyReconstructionDigest(rebuildStagedPath, storedFileMetadata); verifyReconstructionError != nil {
			return verifyReconstructionError
		}
	}

	// Recreate any nested parent directories required by the original relative path.
	rebuildTargetPath := filepath.Join(fileSyncApplication.rebuiltOutputPath, filepath.FromSlash(workspaceFileName))
	if mkdirAllError := os.MkdirAll(filepath.Dir(rebuildTargetPath), 0755); mkdirAllError != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", mkdirAllError)
	}

	// Reconstruction implementation: Nisham Karki
	// Publish the completed staged file only after assembly and integrity
	// verification have succeeded.
	if replaceVerifiedError := replaceVerifiedFile(rebuildStagedPath, rebuildTargetPath); replaceVerifiedError != nil {
		return fmt.Errorf("failed to replace reconstructed file: %w", replaceVerifiedError)
	}

	fmt.Println("FILE RECONSTRUCTED:", rebuildTargetPath)
	return nil
}

// collectOrderedChunks discovers FileSync chunk files and returns them in numeric index order.
//
// Chunk filenames cannot be sorted lexically because chunk_10 would otherwise
// appear before chunk_2. Numeric parsing ensures reconstruction follows the
// original byte sequence.
func collectOrderedChunks(rebuildChunkDir string) ([]StoredChunk, error) {
	// Read the per-file chunk directory before reconstruction begins.
	readDirEntries, readDirError := os.ReadDir(rebuildChunkDir)
	if readDirError != nil {
		return nil, fmt.Errorf("failed to read chunk folder: %w", readDirError)
	}

	var preparedFileBlocks []StoredChunk

	// Inspect each directory entry and accept only normal FileSync chunk names.
	for _, currentListEntry := range readDirEntries {
		if currentListEntry.IsDir() {
			continue
		}

		orderedChunksName := currentListEntry.Name()

		// Ignore temporary files or unrelated files that do not follow the
		// chunk_<index>.chunk naming convention.
		if !strings.HasPrefix(orderedChunksName, "chunk_") || !strings.HasSuffix(orderedChunksName, ".chunk") {
			continue
		}

		// Extract the numeric index from the filename. Invalid names are ignored
		// because their ordering cannot be trusted during reconstruction.
		rebuildRawIdx := strings.TrimSuffix(strings.TrimPrefix(orderedChunksName, "chunk_"), ".chunk")
		currentChunkIndex, numberParseError := strconv.Atoi(rebuildRawIdx)
		if numberParseError != nil {
			continue
		}

		preparedFileBlocks = append(preparedFileBlocks, StoredChunk{
			Index:    currentChunkIndex,
			FilePath: filepath.Join(rebuildChunkDir, orderedChunksName),
		})
	}

	// Sort numerically so chunk bytes are written in their original positions.
	sort.Slice(preparedFileBlocks, func(currentItemIndex, nextItemIndex int) bool {
		return preparedFileBlocks[currentItemIndex].Index < preparedFileBlocks[nextItemIndex].Index
	})

	return preparedFileBlocks, nil
}

// reconstructEmptyFile handles reconstruction of a legitimate zero-byte file.
//
// No chunk files exist for an empty source, so the original file size is checked
// before creating an empty output. This prevents a missing chunk directory from
// being mistaken for a valid empty file.
func (fileSyncApplication *App) reconstructEmptyFile(workspaceFileName string) error {
	// Verify the active source file still exists and is truly empty.
	rebuildSourcePath := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceFileName))
	emptyFileInfo, operationStatError := os.Stat(rebuildSourcePath)
	if operationStatError != nil {
		return fmt.Errorf("failed to check original file: %w", operationStatError)
	}

	// A non-empty file with zero cached chunks indicates missing reconstruction
	// data and must fail instead of silently producing an empty output.
	if emptyFileInfo.Size() != 0 {
		return fmt.Errorf("no chunks found for non-empty file: %s", workspaceFileName)
	}

	// Recreate the destination hierarchy before creating the zero-byte file.
	rebuildTargetPath := filepath.Join(fileSyncApplication.rebuiltOutputPath, filepath.FromSlash(workspaceFileName))
	if mkdirAllError := os.MkdirAll(filepath.Dir(rebuildTargetPath), 0755); mkdirAllError != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", mkdirAllError)
	}

	rebuildEmptyOut, operationStatError := os.Create(rebuildTargetPath)
	if operationStatError != nil {
		return fmt.Errorf("failed to create empty reconstructed file: %w", operationStatError)
	}
	rebuildEmptyOut.Close()

	fmt.Println("EMPTY FILE RECONSTRUCTED:", rebuildTargetPath)
	return nil
}

// assembleOrderedChunks streams cached chunks into the reconstruction output in sequence.
//
// Contiguous numeric indexes are required. A gap indicates that reconstruction
// is missing part of the original byte stream and must fail immediately.
func assembleOrderedChunks(destinationFilePath *os.File, preparedFileBlocks []StoredChunk, workspaceFileName string) error {
	for rebuildExpectedIdx, currentFileBlock := range preparedFileBlocks {
		// The sorted position must match the stored chunk index. This catches
		// missing indexes such as chunk_0, chunk_1, chunk_3.
		if currentFileBlock.Index != rebuildExpectedIdx {
			return fmt.Errorf("missing chunk %d while reconstructing %s", rebuildExpectedIdx, workspaceFileName)
		}

		// Open each chunk only when it is ready to be appended to the output.
		orderedChunksSrc, operationOpenError := os.Open(currentFileBlock.FilePath)
		if operationOpenError != nil {
			return fmt.Errorf("failed to open chunk %d: %w", currentFileBlock.Index, operationOpenError)
		}

		// Stream the complete chunk into the staged reconstruction.
		_, streamCopyError := io.Copy(destinationFilePath, orderedChunksSrc)
		orderedChunksSrc.Close()

		// A partial or failed chunk write invalidates the reconstructed byte sequence.
		if streamCopyError != nil {
			return fmt.Errorf("failed to write chunk %d: %w", currentFileBlock.Index, streamCopyError)
		}

		fmt.Println("RECONSTRUCTED CHUNK:", currentFileBlock.Index)
	}

	return nil
}

// verifyReconstructionDigest validates a reconstructed staging file against transfer metadata.
//
// Both size and SHA-256 are checked. Size catches truncation or extra bytes,
// while the cryptographic digest detects content changes even when the file
// length remains identical.
func verifyReconstructionDigest(rebuildStagedPath string, reconstructionDigestMeta *network.FileMetadata) error {
	// Reopen the completed staged output so verification measures the bytes
	// actually written to disk.
	openedFileStream, operationOpenError := os.Open(rebuildStagedPath)
	if operationOpenError != nil {
		return operationOpenError
	}

	// Hash the entire staged file while counting the number of bytes read.
	computedFileDigest := sha256.New()
	reconstructionDigestWritten, streamCopyError := io.Copy(computedFileDigest, openedFileStream)
	resourceCloseError := openedFileStream.Close()

	if streamCopyError != nil {
		return streamCopyError
	}
	if resourceCloseError != nil {
		return resourceCloseError
	}

	// Require both the expected file size and complete-file SHA-256 before the
	// staged output is eligible for atomic installation.
	if reconstructionDigestWritten != reconstructionDigestMeta.FileSize || hex.EncodeToString(computedFileDigest.Sum(nil)) != reconstructionDigestMeta.FileHash {
		return fmt.Errorf("reconstructed file failed size or SHA-256 verification")
	}

	return nil
}

// Rabindra Neupane
// replaceVerifiedFile swaps the staged file into place with brief retries for transient Windows locks.
//
// Some Windows applications hold files briefly after access. Retrying avoids
// failing an otherwise valid reconstruction because of a short-lived lock.
func replaceVerifiedFile(currentEventSource, verifiedFileDestination string) error {
	var rebuildRenameErr error

	// Retry the rename a small fixed number of times rather than waiting indefinitely.
	for verifiedFileTry := 0; verifiedFileTry < 5; verifiedFileTry++ {
		rebuildRenameErr = os.Rename(currentEventSource, verifiedFileDestination)
		if rebuildRenameErr == nil {
			return nil
		}

		// Pause only when another attempt remains.
		if verifiedFileTry < 4 {
			time.Sleep(100 * time.Millisecond)
		}
	}

	return rebuildRenameErr
}

// Rabindra Neupane
// recoverMissingChunks pulls absent or corrupted chunks from online peers based on the active DB version.
//
// This compatibility recovery path uses SQLite to determine which chunk hashes
// belong to the file's current version, then requests only the blocks that are
// absent or fail their local hash check.
func (fileSyncApplication *App) recoverMissingChunks(workspaceFileName string) error {
	// Peer recovery requires both version metadata and a registered coordinator identity.
	if fileSyncApplication.localMetadataDatabase == nil || fileSyncApplication.localDeviceRegistry == nil || !fileSyncApplication.localDeviceRegistry.Status().Registered {
		return nil
	}

	// Query the chunk hashes belonging specifically to the file's current version.
	// Ordering by chunk_index preserves the expected reconstruction sequence.
	queryResultRows, databaseQueryError := fileSyncApplication.localMetadataDatabase.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, workspaceFileName)
	if databaseQueryError != nil {
		return databaseQueryError
	}

	defer queryResultRows.Close()

	// Keep only the expected index/hash pair required for local validation and recovery.
	type reconstructionChunkExpectation struct {
		currentChunkIndex  int
		computedFileDigest string
	}

	var missingChunksExpected []reconstructionChunkExpectation
	for queryResultRows.Next() {
		var currentListItem reconstructionChunkExpectation
		if databaseScanError := queryResultRows.Scan(&currentListItem.currentChunkIndex, &currentListItem.computedFileDigest); databaseScanError != nil {
			return databaseScanError
		}
		missingChunksExpected = append(missingChunksExpected, currentListItem)
	}

	// Surface database iteration errors that occur after the query begins.
	if requestContextError := queryResultRows.Err(); requestContextError != nil {
		return requestContextError
	}

	// Verify every locally cached chunk against the expected SHA-256. Valid
	// chunks are reused immediately; only missing or mismatched blocks are fetched.
	for _, rangeValueItem := range missingChunksExpected {
		rebuildLocalPath := filepath.Join(fileSyncApplication.chunkStoragePath, workspaceFileName, fmt.Sprintf("chunk_%d.chunk", rangeValueItem.currentChunkIndex))
		rebuildLocalDigest, hashStoredError := hashStoredFile(rebuildLocalPath)
		if hashStoredError == nil && rebuildLocalDigest == rangeValueItem.computedFileDigest {
			continue
		}

		// Ask the distributed chunk-location system for another verified copy.
		if fetchMissingError := fileSyncApplication.FetchMissingChunkFromPeers(fileSyncApplication.wailsRuntimeContext, workspaceFileName, rangeValueItem.currentChunkIndex, rangeValueItem.computedFileDigest); fetchMissingError != nil {
			return fmt.Errorf("recover chunk %d of %s: %w", rangeValueItem.currentChunkIndex, workspaceFileName, fetchMissingError)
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
func (fileSyncApplication *App) loadReconstructionMetadata(workspaceFileName string) (*network.FileMetadata, bool, error) {
	var rebuildVersionID int64
	var rebuildCurrentVersion int
	var rebuildFileSize int64
	var rebuildFileHash, lastSyncedHash string

	// Load the currently active file version together with its complete-file
	// digest and the last hash shared between peers.
	databaseScanError := fileSyncApplication.localMetadataDatabase.QueryRow(`
		SELECT v.id, f.current_version, f.size, COALESCE(v.content_hash, ''), COALESCE(f.last_synced_hash, '')
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ?
		ORDER BY v.id DESC
		LIMIT 1`, workspaceFileName,
	).Scan(&rebuildVersionID, &rebuildCurrentVersion, &rebuildFileSize, &rebuildFileHash, &lastSyncedHash)
	if databaseScanError != nil {
		return nil, false, databaseScanError
	}

	// Reconstruction requires a trusted complete-file digest. Without it,
	// chunk-level verification alone cannot prove the final file is correct.
	if rebuildFileHash == "" {
		return nil, false, fmt.Errorf("current version does not contain a complete-file SHA-256 hash")
	}

	// Load the ordered hash history for every chunk belonging to this exact
	// file version.
	queryResultRows, databaseScanError := fileSyncApplication.localMetadataDatabase.Query(`
		SELECT chunk_index, chunk_hash
		FROM chunks
		WHERE file_version_id = ?
		ORDER BY chunk_index`, rebuildVersionID,
	)
	if databaseScanError != nil {
		return nil, false, databaseScanError
	}

	defer queryResultRows.Close()

	var rebuildChunkHashes []string

	// Build the hash list while ensuring the database contains contiguous chunk indexes.
	for queryResultRows.Next() {
		var currentChunkIndex int
		var expectedFileDigest string
		if operationScanError := queryResultRows.Scan(&currentChunkIndex, &expectedFileDigest); operationScanError != nil {
			return nil, false, operationScanError
		}

		// A gap in history means FileSync cannot safely map each expected digest
		// to its reconstruction position.
		if currentChunkIndex != len(rebuildChunkHashes) {
			return nil, false, fmt.Errorf("chunk history is incomplete: expected index %d but database returned %d", len(rebuildChunkHashes), currentChunkIndex)
		}

		rebuildChunkHashes = append(rebuildChunkHashes, expectedFileDigest)
	}

	if requestContextError := queryResultRows.Err(); requestContextError != nil {
		return nil, false, requestContextError
	}

	// Reconstruct the network metadata structure used by the existing integrity
	// helpers so local reconstruction follows the same verification model as transfer.
	fileMetadataMeta := &network.FileMetadata{
		FileID:      workspaceFileName,
		FileName:    workspaceFileName,
		Version:     rebuildCurrentVersion,
		FileSize:    rebuildFileSize,
		ChunkSize:   int64(fileSyncApplication.effectiveChunkSize()),
		ChunkHashes: rebuildChunkHashes,
		FileHash:    rebuildFileHash,
	}

	// A non-empty last_synced_hash means this file previously participated in a
	// successful peer sync and peer recovery is therefore preferred later.
	return fileMetadataMeta, lastSyncedHash != "", nil
}

// Nisham Karki
// expectedRebuildBytes calculates the exact byte length expected for one chunk.
//
// Every chunk except the last uses the configured fixed size. The final chunk
// may be shorter because the file size rarely divides evenly by the chunk size.
func expectedRebuildBytes(rebuildBytesMeta *network.FileMetadata, currentItemIndex int) (int64, error) {
	// Reject indexes outside the metadata hash list before performing arithmetic.
	if currentItemIndex < 0 || currentItemIndex >= len(rebuildBytesMeta.ChunkHashes) {
		return 0, fmt.Errorf("invalid chunk index %d", currentItemIndex)
	}

	// Normal chunks use the complete fixed block size.
	chunkSizeWant := rebuildBytesMeta.ChunkSize

	// Derive the final chunk length from total file size so a truncated or
	// oversized last block cannot pass integrity verification.
	if currentItemIndex == len(rebuildBytesMeta.ChunkHashes)-1 {
		chunkSizeWant = rebuildBytesMeta.FileSize - int64(currentItemIndex)*rebuildBytesMeta.ChunkSize
	}

	// Negative size indicates internally inconsistent metadata.
	if chunkSizeWant < 0 {
		return 0, fmt.Errorf("invalid expected size for chunk %d", currentItemIndex)
	}

	return chunkSizeWant, nil
}

// Nisham Karki
// verifyChunkData validates one chunk against both its expected size and SHA-256 digest.
//
// Checking both properties catches truncation/extra bytes as well as same-size
// content corruption.
func verifyChunkData(chunkDataMeta *network.FileMetadata, currentItemIndex int, currentPayloadData []byte) error {
	// Determine the exact byte length expected at this chunk position.
	rebuildWantSize, expectedRebuildError := expectedRebuildBytes(chunkDataMeta, currentItemIndex)
	if expectedRebuildError != nil {
		return expectedRebuildError
	}

	// Reject incorrect byte counts before computing the cryptographic digest.
	if int64(len(currentPayloadData)) != rebuildWantSize {
		return fmt.Errorf("SIZE_MISMATCH: expected %d bytes, found %d bytes", rebuildWantSize, len(currentPayloadData))
	}

	// Hash the supplied bytes and compare them with the digest recorded for the
	// active file version.
	computedChunkDigest := sha256.Sum256(currentPayloadData)
	rebuildGotHash := hex.EncodeToString(computedChunkDigest[:])
	rebuildWantHash := chunkDataMeta.ChunkHashes[currentItemIndex]
	if rebuildGotHash != rebuildWantHash {
		return fmt.Errorf("HASH_MISMATCH: expected %s, found %s", rebuildWantHash, rebuildGotHash)
	}

	return nil
}

// Nisham Karki
// verifyStoredChunk reads one cached chunk with a strict size bound and validates its contents.
//
// Reading at most expected-size + 1 allows the verifier to detect an oversized
// chunk without loading arbitrarily large corrupted files into memory.
func verifyStoredChunk(rebuildChunkPath string, storedChunkMeta *network.FileMetadata, currentItemIndex int) ([]byte, error) {
	// Calculate the maximum legitimate size for this particular chunk.
	rebuildWantSize, expectedRebuildError := expectedRebuildBytes(storedChunkMeta, currentItemIndex)
	if expectedRebuildError != nil {
		return nil, expectedRebuildError
	}

	// Missing chunk files naturally fail here and can then enter recovery.
	openedFileStream, expectedRebuildError := os.Open(rebuildChunkPath)
	if expectedRebuildError != nil {
		return nil, expectedRebuildError
	}
	defer openedFileStream.Close()

	// Read one byte beyond the expected size so oversized content cannot appear valid.
	currentPayloadData, expectedRebuildError := io.ReadAll(io.LimitReader(openedFileStream, rebuildWantSize+1))
	if expectedRebuildError != nil {
		return nil, expectedRebuildError
	}

	// Apply the same size and SHA-256 validation used for recovered chunk data.
	if verifyChunkError := verifyChunkData(storedChunkMeta, currentItemIndex, currentPayloadData); verifyChunkError != nil {
		return nil, verifyChunkError
	}

	return currentPayloadData, nil
}

// Nisham Karki
// recoverOriginalChunk extracts one expected chunk directly from the active Synced Files copy.
//
// The local file is trusted only after the extracted bytes independently match
// the stored size and SHA-256 metadata for the requested chunk.
func (fileSyncApplication *App) recoverOriginalChunk(workspaceFileName string, originalChunkMeta *network.FileMetadata, currentItemIndex int) ([]byte, error) {
	// Open the current workspace file as a possible recovery source.
	rebuildSrcPath := filepath.Join(fileSyncApplication.syncFolderPath, filepath.FromSlash(workspaceFileName))
	openedFileStream, operationOpenError := os.Open(rebuildSrcPath)
	if operationOpenError != nil {
		return nil, operationOpenError
	}
	defer openedFileStream.Close()

	// Allocate exactly the number of bytes expected for this chunk position.
	rebuildWantSize, operationOpenError := expectedRebuildBytes(originalChunkMeta, currentItemIndex)
	if operationOpenError != nil {
		return nil, operationOpenError
	}

	fileReadBuffer := make([]byte, int(rebuildWantSize))

	// Fixed-size chunking makes each chunk's byte offset deterministic:
	// index multiplied by the configured chunk size.
	currentItemCount, operationOpenError := openedFileStream.ReadAt(fileReadBuffer, int64(currentItemIndex)*originalChunkMeta.ChunkSize)
	if operationOpenError != nil {
		return nil, operationOpenError
	}

	// A short read means the active source cannot represent the expected version.
	if currentItemCount != len(fileReadBuffer) {
		return nil, fmt.Errorf("original file returned only %d of %d bytes", currentItemCount, len(fileReadBuffer))
	}

	// Never trust local recovery only because the read succeeded. The extracted
	// bytes must still match the metadata hash for this version.
	if verifyChunkError := verifyChunkData(originalChunkMeta, currentItemIndex, fileReadBuffer); verifyChunkError != nil {
		return nil, fmt.Errorf("local source does not contain the expected version: %w", verifyChunkError)
	}

	return fileReadBuffer, nil
}

// Nisham Karki
// saveRecoveredChunk stages verified recovery bytes before replacing the cached chunk.
//
// Temporary staging avoids leaving a partially written chunk at the canonical
// cache path if writing fails.
func saveRecoveredChunk(rebuildChunkPath string, currentPayloadData []byte) error {
	// Ensure nested per-file chunk directories exist.
	if mkdirAllError := os.MkdirAll(filepath.Dir(rebuildChunkPath), 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	// Write recovery data to a sibling temporary file first.
	createTempTmp, createTempError := os.CreateTemp(filepath.Dir(rebuildChunkPath), ".recovered-chunk-*")
	if createTempError != nil {
		return createTempError
	}

	rebuildTmpPath := createTempTmp.Name()
	defer os.Remove(rebuildTmpPath)

	// A failed write or close prevents the temporary data from being published.
	if _, operationWriteError := createTempTmp.Write(currentPayloadData); operationWriteError != nil {
		createTempTmp.Close()
		return operationWriteError
	}
	if resourceCloseError := createTempTmp.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	// Replace the existing corrupt/missing cache entry only after the complete
	// recovered block has been written successfully.
	return replaceVerifiedFile(rebuildTmpPath, rebuildChunkPath)
}

// Nisham Karki
// recoverChunkLocally repairs one cached chunk from the current verified workspace file.
func (fileSyncApplication *App) recoverChunkLocally(workspaceFileName string, chunkLocallyMeta *network.FileMetadata, currentItemIndex int, rebuildChunkPath string) error {
	fmt.Printf("Attempting local recovery for chunk %d...\n", currentItemIndex)

	// Extract the exact chunk range and verify it against the expected metadata.
	currentPayloadData, recoverOriginalError := fileSyncApplication.recoverOriginalChunk(workspaceFileName, chunkLocallyMeta, currentItemIndex)
	if recoverOriginalError != nil {
		return recoverOriginalError
	}

	// Publish the verified bytes through temporary-file replacement.
	if saveRecoveredError := saveRecoveredChunk(rebuildChunkPath, currentPayloadData); saveRecoveredError != nil {
		return saveRecoveredError
	}

	fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED LOCAL FILE\n", currentItemIndex)
	return nil
}

// Nisham Karki / Rabindra Neupane
// recoverPeerChunk asks the distributed chunk-location system for a replacement block.
//
// Peer data is verified again after it reaches the local cache. Recovery is
// considered successful only when the stored bytes match this file version's
// expected chunk size and SHA-256.
func (fileSyncApplication *App) recoverPeerChunk(workspaceFileName string, peerChunkMeta *network.FileMetadata, currentItemIndex int) error {
	// Remote recovery requires an active coordinator-backed device registry.
	if fileSyncApplication.localDeviceRegistry == nil {
		return fmt.Errorf("device registry is unavailable")
	}
	if !fileSyncApplication.localDeviceRegistry.Status().Registered {
		return fmt.Errorf("device is not registered with FileSync coordinator")
	}

	fmt.Printf("Searching FileSync peers for chunk %d...\n", currentItemIndex)

	// Request the exact expected content hash. The distributed retrieval helper
	// locates an advertising peer, downloads the bytes, verifies SHA-256, and
	// installs them in local chunk storage.
	rebuildSourceDevice, fetchMissingError := fileSyncApplication.fetchMissingChunk(fileSyncApplication.wailsRuntimeContext, workspaceFileName, currentItemIndex, peerChunkMeta.ChunkHashes[currentItemIndex])
	if fetchMissingError != nil {
		return fetchMissingError
	}

	// Independently reopen and verify the newly stored peer chunk before allowing
	// reconstruction to rely on it.
	rebuildChunkPath := filepath.Join(fileSyncApplication.chunkStoragePath, filepath.FromSlash(workspaceFileName), fmt.Sprintf("chunk_%d.chunk", currentItemIndex))
	if _, verifyStoredError := verifyStoredChunk(rebuildChunkPath, peerChunkMeta, currentItemIndex); verifyStoredError != nil {
		return fmt.Errorf("peer replacement failed integrity verification: %w", verifyStoredError)
	}

	// Build the most useful available peer label for diagnostics and logs.
	rebuildPeerLabel := rebuildSourceDevice.DeviceName
	if rebuildPeerLabel == "" {
		rebuildPeerLabel = rebuildSourceDevice.DeviceID
	}
	if rebuildPeerLabel == "" {
		rebuildPeerLabel = "unknown peer"
	}

	// Include IP information in console output when the registry supplied it.
	if rebuildSourceDevice.DeviceIP != "" {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s (%s)\n", currentItemIndex, rebuildPeerLabel, rebuildSourceDevice.DeviceIP)
	} else {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s\n", currentItemIndex, rebuildPeerLabel)
	}

	fileSyncApplication.emitSystemLog("info", "Recovery", fmt.Sprintf("Recovered chunk %d of %s from peer %s", currentItemIndex, workspaceFileName, rebuildPeerLabel))
	return nil
}

// Nisham Karki
// repairReconstructionChunks verifies every stored chunk against SQLite metadata
// and repairs missing or corrupted chunks from peers or the verified local source.
//
// Recovery source priority depends on file history. Previously synchronized files
// prefer a peer because the peer may still hold the agreed version. Locally
// created/unsynced files prefer the active local source first.
func (fileSyncApplication *App) repairReconstructionChunks(workspaceFileName string, reconstructionChunksMeta *network.FileMetadata, rebuildWasSynced bool) error {
	// Ensure the file has a cache directory where repaired chunks can be installed.
	rebuildChunkFolder := filepath.Join(fileSyncApplication.chunkStoragePath, filepath.FromSlash(workspaceFileName))
	if mkdirAllError := os.MkdirAll(rebuildChunkFolder, 0755); mkdirAllError != nil {
		return mkdirAllError
	}

	reconstructionChunksRepaired := 0

	// Walk every expected chunk from metadata rather than trusting whichever
	// files happen to exist in the cache directory.
	for currentItemIndex := range reconstructionChunksMeta.ChunkHashes {
		rebuildChunkPath := filepath.Join(rebuildChunkFolder, fmt.Sprintf("chunk_%d.chunk", currentItemIndex))

		// Valid cached chunks are reused immediately. Missing, wrong-sized, or
		// hash-mismatched chunks enter recovery.
		if _, verifyStoredError := verifyStoredChunk(rebuildChunkPath, reconstructionChunksMeta, currentItemIndex); verifyStoredError == nil {
			fmt.Printf("CHUNK %d: VERIFIED\n", currentItemIndex)
			continue
		} else {
			fmt.Printf("CHUNK %d: CORRUPT OR MISSING (%v)\n", currentItemIndex, verifyStoredError)
		}

		var rebuildPrimaryErr, rebuildFallbackErr error

		// Files that were previously synchronized prefer peer recovery because
		// the expected metadata represents a version shared between devices.
		if rebuildWasSynced {
			rebuildPrimaryErr = fileSyncApplication.recoverPeerChunk(workspaceFileName, reconstructionChunksMeta, currentItemIndex)
			if rebuildPrimaryErr != nil {
				rebuildFallbackErr = fileSyncApplication.recoverChunkLocally(workspaceFileName, reconstructionChunksMeta, currentItemIndex, rebuildChunkPath)
			}

			// For files without prior shared history, prefer the current local source
			// and use the network only when local recovery cannot reproduce the hash.
		} else {
			rebuildPrimaryErr = fileSyncApplication.recoverChunkLocally(workspaceFileName, reconstructionChunksMeta, currentItemIndex, rebuildChunkPath)
			if rebuildPrimaryErr != nil {
				rebuildFallbackErr = fileSyncApplication.recoverPeerChunk(workspaceFileName, reconstructionChunksMeta, currentItemIndex)
			}
		}

		// Reconstruction fails closed only when neither trusted recovery source
		// can provide the expected chunk.
		if rebuildPrimaryErr != nil && rebuildFallbackErr != nil {
			return fmt.Errorf("chunk %d recovery failed; primary source: %v; fallback source: %v", currentItemIndex, rebuildPrimaryErr, rebuildFallbackErr)
		}

		// Verify the installed replacement one final time regardless of which
		// recovery source succeeded. Recovery success alone is never trusted.
		if _, storedChunkError := verifyStoredChunk(rebuildChunkPath, reconstructionChunksMeta, currentItemIndex); storedChunkError != nil {
			return fmt.Errorf("chunk %d still failed verification after recovery: %w", currentItemIndex, storedChunkError)
		}

		fmt.Printf("CHUNK %d: REPAIRED AND VERIFIED\n", currentItemIndex)
		reconstructionChunksRepaired++
	}

	fmt.Printf("INTEGRITY CHECK COMPLETE: %d chunk(s) repaired, %d chunk(s) verified\n", reconstructionChunksRepaired, len(reconstructionChunksMeta.ChunkHashes))
	return nil
}
