// Author: Nisham Karki
//
// Reconstruction orders cached chunks by index and assembles them into a staged file. Available
// metadata verifies the bytes before publication, and repair can fill missing chunks from local
// data or registered peers.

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

// StoredChunk contains the sequential index and filesystem location of a cached block.
//
// Reconstruction uses the numeric index to restore the original byte order.
// FilePath identifies the verified local chunk file that will be streamed into
// the reconstructed output.
type StoredChunk struct {
	StoredChunkIndex int    `json:"Index"`
	StoredChunkPath  string `json:"FilePath"`
}

// Rabindra Neupane / Nisham Karki
// ReconstructStoredFileContents confirms and repairs damaged/missing chunks from local source or peers,
// assembles the file into Reconstructed Files, and validates the final SHA-256 digest.
//
// The reconstruction workflow is intentionally defensive. When metadata is
// available, every expected chunk is checked before assembly and any damaged
// block must be repaired successfully before the complete file is produced.
func (fileSyncApp *App) ReconstructStoredFileContents(workspaceFileName string) error {
	// Standardize and confine the requested file path before using it to access Synced Files, File
	// Chunks, or Reconstructed Files.
	validatedRelativePath, currentOperationError := validateSyncedRelativePath(workspaceFileName)
	if currentOperationError != nil {
		return currentOperationError
	}
	workspaceFileName = validatedRelativePath

	// Metadata provides the expected file version, complete-file SHA-256, chunk
	// hashes, and expected chunk count used during integrity verification.
	var transferFileMetadata *network.FileMetadata

	// When SQLite is available, use the current recorded version as the trusted
	// reconstruction specification and repair every invalid chunk first.
	if fileSyncApp.syncMetadataDatabase != nil {
		loadedFileMetadata, wasPreviouslySynced, metadataReadError := fileSyncApp.loadReconstructionMetadata(workspaceFileName)
		if metadataReadError != nil {
			return fmt.Errorf("cannot load reconstruction metadata: %w", metadataReadError)
		}

		fmt.Printf("\nRECONSTRUCTION INTEGRITY CHECK: %s version %d\n", workspaceFileName, loadedFileMetadata.FileRevisionNumber)

		// Reconstruction stops if any expected chunk cannot be restored from a
		// verified source. This prevents assembling a knowingly incomplete file.
		if chunkRepairError := fileSyncApp.repairChunksBeforeReconstruction(workspaceFileName, loadedFileMetadata, wasPreviouslySynced); chunkRepairError != nil {
			return fmt.Errorf("reconstruction stopped because damaged chunks could not be repaired: %w", chunkRepairError)
		}

		transferFileMetadata = loadedFileMetadata

		// Without the metadata database, attempt the older peer-recovery path.
		// Failure is reported as a notice because reconstruction can still inspect
		// whatever chunks are already present locally.
	} else if chunkRecoveryError := fileSyncApp.recoverMissingChunksFromPeers(workspaceFileName); chunkRecoveryError != nil {
		fmt.Println("Peer chunk recovery notice:", chunkRecoveryError)
	}

	// Assemble the cached chunk files into a staged complete file. Metadata,
	// when available, is used inside the helper for count and hash verification.
	if currentOperationError := fileSyncApp.reconstructStoredFile(workspaceFileName, transferFileMetadata); currentOperationError != nil {
		return currentOperationError
	}

	// Determine the active source and newly reconstructed output paths for the final independent
	// whole-file integrity comparison.
	sourceInputPath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(workspaceFileName))
	reconstructedFilePath := filepath.Join(fileSyncApp.reconstructedFilesPath, filepath.FromSlash(workspaceFileName))

	// Hash both files from disk rather than trusting the earlier chunk checks.
	// Matching SHA-256 digests prove that reconstruction reproduced the exact
	// byte sequence of the current source file.
	didPatternMatch, currentOperationError := VerifyFileIntegrity(sourceInputPath, reconstructedFilePath)
	if currentOperationError != nil {
		return fmt.Errorf("file integrity verification error: %w", currentOperationError)
	}

	// A successful assembly is not accepted when its final digest differs.
	if !didPatternMatch {
		return fmt.Errorf("file integrity verification failed: SHA-256 checksums do not match")
	}

	fmt.Println("FILE INTEGRITY VERIFIED:", workspaceFileName)
	fileSyncApp.emitSystemLog("info", "Integrity", "Reconstructed and SHA-256 verified "+workspaceFileName)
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
func (fileSyncApp *App) reconstructStoredFile(workspaceFileName string, transferFileMetadata *network.FileMetadata) error {
	// Check the relative path again because this helper can also be called independently from
	// ReconstructStoredFileContents.
	validatedRelativePath, currentOperationError := validateSyncedRelativePath(workspaceFileName)
	if currentOperationError != nil {
		return currentOperationError
	}
	workspaceFileName = validatedRelativePath

	// Locate the cache directory belonging to this file and collect only valid
	// FileSync chunk filenames in numeric order.
	chunkStorageDirectory := filepath.Join(fileSyncApp.chunkStoragePath, filepath.FromSlash(workspaceFileName))
	orderedStoredChunks, currentOperationError := collectOrderedChunks(chunkStorageDirectory)
	if currentOperationError != nil {
		return currentOperationError
	}

	// When transfer metadata is known, the number of cached chunks must match
	// the expected hash list before any assembly begins.
	if transferFileMetadata != nil && len(orderedStoredChunks) != len(transferFileMetadata.OrderedChunkDigests) {
		return fmt.Errorf("stored chunk count does not match transfer metadata")
	}

	// A file with no chunks is legitimate only in the metadata-free path when
	// the original source itself is confirmed to be empty.
	if len(orderedStoredChunks) == 0 && transferFileMetadata == nil {
		return fileSyncApp.writeEmptyReconstructedFile(workspaceFileName)
	}

	// Stage reconstruction in a temporary file under Reconstructed Files.
	// The temporary path is cleaned automatically if any later step fails.
	stagedOutputFile, currentOperationError := os.CreateTemp(fileSyncApp.reconstructedFilesPath, "reconstruct-*")
	if currentOperationError != nil {
		return fmt.Errorf("failed to create temporary reconstructed file: %w", currentOperationError)
	}

	stagedFilePath := stagedOutputFile.Name()
	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(stagedFilePath)

	// Stream every ordered chunk into the staged output. The helper also checks
	// for missing numeric indexes before writing each block.
	if currentOperationError := assembleOrderedChunks(stagedOutputFile, orderedStoredChunks, workspaceFileName); currentOperationError != nil {
		stagedOutputFile.Close()
		return currentOperationError
	}

	// Close the staged file before hashing or renaming it so all written data is
	// finalized on the filesystem.
	if resourceCloseError := stagedOutputFile.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	// When authoritative metadata exists, verify both the final byte count and
	// whole-file SHA-256 before publishing the reconstruction.
	if transferFileMetadata != nil {
		if currentOperationError := verifyStagedFileMetadata(stagedFilePath, transferFileMetadata); currentOperationError != nil {
			return currentOperationError
		}
	}

	// Recreate any nested parent directories required by the original relative path.
	targetEntryPath := filepath.Join(fileSyncApp.reconstructedFilesPath, filepath.FromSlash(workspaceFileName))
	if directoryCreationError := os.MkdirAll(filepath.Dir(targetEntryPath), 0755); directoryCreationError != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", directoryCreationError)
	}

	// Reconstruction implementation: Nisham Karki
	// Publish the completed staged file only after assembly and integrity
	// verification have succeeded.
	if currentOperationError := replaceVerifiedFile(stagedFilePath, targetEntryPath); currentOperationError != nil {
		return fmt.Errorf("failed to replace reconstructed file: %w", currentOperationError)
	}

	fmt.Println("FILE RECONSTRUCTED:", targetEntryPath)
	return nil
}

// collectOrderedChunks discovers FileSync chunk files and returns them in numeric index order.
//
// Chunk filenames cannot be sorted lexically because chunk_10 would otherwise
// appear before chunk_2. Numeric parsing ensures reconstruction follows the
// original byte sequence.
func collectOrderedChunks(chunkStorageDirectory string) ([]StoredChunk, error) {
	// Read the per-file chunk directory before reconstruction begins.
	currentDirectoryEntries, directoryReadError := os.ReadDir(chunkStorageDirectory)
	if directoryReadError != nil {
		return nil, fmt.Errorf("failed to read chunk folder: %w", directoryReadError)
	}

	var orderedFileChunks []StoredChunk

	// Inspect each directory entry and accept only normal FileSync chunk names.
	for _, currentDirectoryEntry := range currentDirectoryEntries {
		if currentDirectoryEntry.IsDir() {
			continue
		}

		// Use the cached entry's filename to recover its numeric chunk index.
		currentEntryName := currentDirectoryEntry.Name()

		// Ignore temporary files or unrelated files that do not follow the
		// chunk_<index>.chunk naming convention.
		if !strings.HasPrefix(currentEntryName, "chunk_") || !strings.HasSuffix(currentEntryName, ".chunk") {
			continue
		}

		// Pull out the numeric index from the filename. Invalid names are ignored because their
		// ordering cannot be trusted during reconstruction.
		rawChunkIndex := strings.TrimSuffix(strings.TrimPrefix(currentEntryName, "chunk_"), ".chunk")
		currentChunkIndex, inputParseError := strconv.Atoi(rawChunkIndex)
		if inputParseError != nil {
			continue
		}

		orderedFileChunks = append(orderedFileChunks, StoredChunk{
			StoredChunkIndex: currentChunkIndex,
			StoredChunkPath:  filepath.Join(chunkStorageDirectory, currentEntryName),
		})
	}

	// Order numerically so chunk bytes are written in their original positions.
	sort.Slice(orderedFileChunks, func(leftSortIndex, rightLoopIndex int) bool {
		return orderedFileChunks[leftSortIndex].StoredChunkIndex < orderedFileChunks[rightLoopIndex].StoredChunkIndex
	})

	return orderedFileChunks, nil
}

// writeEmptyReconstructedFile handles reconstruction of a legitimate zero-byte file.
//
// No chunk files exist for an empty source, so the original file size is checked
// before creating an empty output. This prevents a missing chunk directory from
// being mistaken for a valid empty file.
func (fileSyncApp *App) writeEmptyReconstructedFile(workspaceFileName string) error {
	// Verify the active source file still exists and is truly empty.
	sourceInputPath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(workspaceFileName))
	currentFileDetails, fileStatError := os.Stat(sourceInputPath)
	if fileStatError != nil {
		return fmt.Errorf("failed to check original file: %w", fileStatError)
	}

	// A non-empty file with zero cached chunks indicates missing reconstruction
	// data and must fail instead of silently producing an empty output.
	if currentFileDetails.Size() != 0 {
		return fmt.Errorf("no chunks found for non-empty file: %s", workspaceFileName)
	}

	// Recreate the destination hierarchy before creating the zero-byte file.
	targetEntryPath := filepath.Join(fileSyncApp.reconstructedFilesPath, filepath.FromSlash(workspaceFileName))
	if directoryCreationError := os.MkdirAll(filepath.Dir(targetEntryPath), 0755); directoryCreationError != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", directoryCreationError)
	}

	emptyOutputFile, fileStatError := os.Create(targetEntryPath)
	if fileStatError != nil {
		return fmt.Errorf("failed to create empty reconstructed file: %w", fileStatError)
	}
	emptyOutputFile.Close()

	fmt.Println("EMPTY FILE RECONSTRUCTED:", targetEntryPath)
	return nil
}

// assembleOrderedChunks streams cached chunks into the reconstruction output in sequence.
//
// Contiguous numeric indexes are required. A gap indicates that reconstruction
// is missing part of the original byte stream and must fail immediately.
func assembleOrderedChunks(destinationFileHandle *os.File, orderedFileChunks []StoredChunk, targetFileName string) error {
	for expectedSequenceIndex, currentFileChunk := range orderedFileChunks {
		// The sorted position must match the stored chunk index. This catches
		// missing indexes such as chunk_0, chunk_1, chunk_3.
		if currentFileChunk.StoredChunkIndex != expectedSequenceIndex {
			return fmt.Errorf("missing chunk %d while reconstructing %s", expectedSequenceIndex, targetFileName)
		}

		// Open each chunk only when it is ready to be appended to the output.
		sourceInputFile, inputOpenError := os.Open(currentFileChunk.StoredChunkPath)
		if inputOpenError != nil {
			return fmt.Errorf("failed to open chunk %d: %w", currentFileChunk.StoredChunkIndex, inputOpenError)
		}

		// Stream the complete chunk into the staged reconstruction.
		_, fileCopyError := io.Copy(destinationFileHandle, sourceInputFile)
		sourceInputFile.Close()

		// A partial or failed chunk write invalidates the reconstructed byte sequence.
		if fileCopyError != nil {
			return fmt.Errorf("failed to write chunk %d: %w", currentFileChunk.StoredChunkIndex, fileCopyError)
		}

		fmt.Println("RECONSTRUCTED CHUNK:", currentFileChunk.StoredChunkIndex)
	}

	return nil
}

// verifyStagedFileMetadata checks a reconstructed staging file against transfer metadata.
//
// Both size and SHA-256 are checked. Size catches truncation or extra bytes,
// while the cryptographic digest detects content changes even when the file
// length remains identical.
func verifyStagedFileMetadata(stagedFilePath string, proposedFileMetadata *network.FileMetadata) error {
	// Reopen the completed staged output so verification measures the bytes
	// actually written to disk.
	openedInputFile, inputOpenError := os.Open(stagedFilePath)
	if inputOpenError != nil {
		return inputOpenError
	}

	// Hash the entire staged file while counting the number of bytes read.
	computedContentDigest := sha256.New()
	writtenByteCount, inputReadError := io.Copy(computedContentDigest, openedInputFile)
	fileCloseError := openedInputFile.Close()

	if inputReadError != nil {
		return inputReadError
	}
	if fileCloseError != nil {
		return fileCloseError
	}

	// Require both the expected file size and complete-file SHA-256 before the
	// staged output is eligible for atomic installation.
	if writtenByteCount != proposedFileMetadata.FileContentSize || hex.EncodeToString(computedContentDigest.Sum(nil)) != proposedFileMetadata.WholeFileDigest {
		return fmt.Errorf("reconstructed file failed size or SHA-256 verification")
	}

	return nil
}

// Rabindra Neupane
// replaceVerifiedFile swaps the staged file into place with brief retries for transient Windows locks.
//
// Some Windows applications hold files briefly after access. Retrying avoids
// failing an otherwise valid reconstruction because of a short-lived lock.
func replaceVerifiedFile(verifiedSourcePath, outputDestinationPath string) error {
	var fileRenameError error

	// Retry the rename a small fixed number of times rather than waiting indefinitely.
	for currentRetryAttempt := 0; currentRetryAttempt < 5; currentRetryAttempt++ {
		fileRenameError = os.Rename(verifiedSourcePath, outputDestinationPath)
		if fileRenameError == nil {
			return nil
		}

		// Pause only when another attempt remains.
		if currentRetryAttempt < 4 {
			time.Sleep(100 * time.Millisecond)
		}
	}

	return fileRenameError
}

// Rabindra Neupane
// recoverMissingChunksFromPeers pulls absent or corrupted chunks from online peers based on the active DB version.
//
// This compatibility recovery path uses SQLite to determine which chunk hashes
// belong to the file's current version, then requests only the blocks that are
// absent or fail their local hash check.
func (fileSyncApp *App) recoverMissingChunksFromPeers(workspaceFileName string) error {
	// Peer recovery requires both version metadata and a registered coordinator identity.
	if fileSyncApp.syncMetadataDatabase == nil || fileSyncApp.peerDeviceRegistry == nil || !fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {
		return nil
	}

	// Query the chunk hashes belonging specifically to the file's current version.
	// Ordering by chunk_index preserves the expected reconstruction sequence.
	databaseResultRows, databaseQueryError := fileSyncApp.syncMetadataDatabase.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, workspaceFileName)
	if databaseQueryError != nil {
		return databaseQueryError
	}

	defer databaseResultRows.Close()

	// Keep only the expected index/hash pair required for local validation and recovery.
	type chunkExpectation struct {
		expectedChunkIndex  int
		expectedChunkDigest string
	}

	var expectedRevisionValue []chunkExpectation
	for databaseResultRows.Next() {
		var currentResultItem chunkExpectation
		if rowScanError := databaseResultRows.Scan(&currentResultItem.expectedChunkIndex, &currentResultItem.expectedChunkDigest); rowScanError != nil {
			return rowScanError
		}
		expectedRevisionValue = append(expectedRevisionValue, currentResultItem)
	}

	// Surface database iteration errors that occur after the query begins.
	if rowIterationError := databaseResultRows.Err(); rowIterationError != nil {
		return rowIterationError
	}

	// Verify every locally cached chunk against the expected SHA-256. Valid
	// chunks are reused immediately; only missing or mismatched blocks are fetched.
	for _, currentResultItem := range expectedRevisionValue {
		localWorkspacePath := filepath.Join(fileSyncApp.chunkStoragePath, workspaceFileName, fmt.Sprintf("chunk_%d.chunk", currentResultItem.expectedChunkIndex))
		localFileDigest, contentHashError := hashStoredFile(localWorkspacePath)
		if contentHashError == nil && localFileDigest == currentResultItem.expectedChunkDigest {
			continue
		}

		// Ask the distributed chunk-location system for another verified copy.
		if peerFetchError := fileSyncApp.FetchMissingChunkFromPeers(fileSyncApp.desktopRuntimeContext, workspaceFileName, currentResultItem.expectedChunkIndex, currentResultItem.expectedChunkDigest); peerFetchError != nil {
			return fmt.Errorf("recover chunk %d of %s: %w", currentResultItem.expectedChunkIndex, workspaceFileName, peerFetchError)
		}
	}

	return nil
}

// Nisham Karki
// loadReconstructionMetadata loads the current version, chunk hashes, and sync history from
// SQLite.
//
// The returned metadata becomes the trusted reconstruction specification.
// The boolean indicates whether the file has a previous shared synchronization
// base, which later influences the preferred recovery source.
func (fileSyncApp *App) loadReconstructionMetadata(workspaceFileName string) (*network.FileMetadata, bool, error) {
	var databaseVersionID int64
	var trackedVersionNumber int
	var currentFileSize int64
	var wholeFileDigest, lastSyncedHash string

	// Load the currently active file version together with its complete-file
	// digest and the last hash shared between peers.
	currentOperationError := fileSyncApp.syncMetadataDatabase.QueryRow(`
		SELECT v.id, f.current_version, f.size, COALESCE(v.content_hash, ''), COALESCE(f.last_synced_hash, '')
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ?
		ORDER BY v.id DESC
		LIMIT 1`, workspaceFileName,
	).Scan(&databaseVersionID, &trackedVersionNumber, &currentFileSize, &wholeFileDigest, &lastSyncedHash)
	if currentOperationError != nil {
		return nil, false, currentOperationError
	}

	// Reconstruction requires a trusted complete-file digest. Without it,
	// chunk-level verification alone cannot prove the final file is correct.
	if wholeFileDigest == "" {
		return nil, false, fmt.Errorf("current version does not contain a complete-file SHA-256 hash")
	}

	// Load the ordered hash history for each chunk belonging to this exact file version.
	databaseResultRows, currentOperationError := fileSyncApp.syncMetadataDatabase.Query(`
		SELECT chunk_index, chunk_hash
		FROM chunks
		WHERE file_version_id = ?
		ORDER BY chunk_index`, databaseVersionID,
	)
	if currentOperationError != nil {
		return nil, false, currentOperationError
	}

	defer databaseResultRows.Close()

	var orderedChunkDigests []string

	// Assemble the hash list while ensuring the database contains contiguous chunk indexes.
	for databaseResultRows.Next() {
		var currentChunkIndex int
		var currentContentDigest string
		if rowScanError := databaseResultRows.Scan(&currentChunkIndex, &currentContentDigest); rowScanError != nil {
			return nil, false, rowScanError
		}

		// A gap in history means FileSync cannot safely map each expected digest
		// to its reconstruction position.
		if currentChunkIndex != len(orderedChunkDigests) {
			return nil, false, fmt.Errorf("chunk history is incomplete: expected index %d but database returned %d", len(orderedChunkDigests), currentChunkIndex)
		}

		orderedChunkDigests = append(orderedChunkDigests, currentContentDigest)
	}

	// Check the context before starting the next unit of work so cancellation can end the
	// operation.
	if contextCancellationError := databaseResultRows.Err(); contextCancellationError != nil {
		return nil, false, contextCancellationError
	}

	// Reconstruct the network metadata structure used by the existing integrity
	// helpers so local reconstruction follows the same verification model as transfer.
	proposedFileMetadata := &network.FileMetadata{
		TrackedFileID:       workspaceFileName,
		RelativeFileName:    workspaceFileName,
		FileRevisionNumber:  trackedVersionNumber,
		FileContentSize:     currentFileSize,
		FixedChunkSize:      int64(fileSyncApp.effectiveChunkSize()),
		OrderedChunkDigests: orderedChunkDigests,
		WholeFileDigest:     wholeFileDigest,
	}

	// A non-empty last_synced_hash means this file previously participated in a
	// successful peer sync and peer recovery is therefore preferred later.
	return proposedFileMetadata, lastSyncedHash != "", nil
}

// Nisham Karki
// expectedReconstructionChunkSize calculates the exact byte length expected for one chunk.
//
// Each chunk except the last uses the configured fixed size. The final chunk may be shorter
// because the file size rarely divides evenly by the chunk size.
func expectedReconstructionChunkSize(proposedFileMetadata *network.FileMetadata, reconstructionChunkIndex int) (int64, error) {
	// Refuse indexes outside the metadata hash list before performing arithmetic.
	if reconstructionChunkIndex < 0 || reconstructionChunkIndex >= len(proposedFileMetadata.OrderedChunkDigests) {
		return 0, fmt.Errorf("invalid chunk index %d", reconstructionChunkIndex)
	}

	// Normal chunks use the complete fixed block size.
	expectedFieldValue := proposedFileMetadata.FixedChunkSize

	// Determine the final chunk length from total file size so a truncated or oversized last block
	// cannot pass integrity verification.
	if reconstructionChunkIndex == len(proposedFileMetadata.OrderedChunkDigests)-1 {
		expectedFieldValue = proposedFileMetadata.FileContentSize - int64(reconstructionChunkIndex)*proposedFileMetadata.FixedChunkSize
	}

	// Negative size indicates internally inconsistent metadata.
	if expectedFieldValue < 0 {
		return 0, fmt.Errorf("invalid expected size for chunk %d", reconstructionChunkIndex)
	}

	return expectedFieldValue, nil
}

// Nisham Karki
// verifyChunkData checks one chunk against both its expected size and SHA-256 digest.
//
// Checking both properties catches truncation/extra bytes as well as same-size
// content corruption.
func verifyChunkData(proposedFileMetadata *network.FileMetadata, reconstructionChunkIndex int, candidateChunkBytes []byte) error {
	// Identify the exact byte length expected at this chunk position.
	expectedPayloadSize, currentOperationError := expectedReconstructionChunkSize(proposedFileMetadata, reconstructionChunkIndex)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Refuse incorrect byte counts before computing the cryptographic digest.
	if int64(len(candidateChunkBytes)) != expectedPayloadSize {
		return fmt.Errorf("SIZE_MISMATCH: expected %d bytes, found %d bytes", expectedPayloadSize, len(candidateChunkBytes))
	}

	// Hash the supplied bytes and compare them with the digest recorded for the
	// active file version.
	computedDigestBytes := sha256.Sum256(candidateChunkBytes)
	receivedChunkDigest := hex.EncodeToString(computedDigestBytes[:])
	expectedChunkHash := proposedFileMetadata.OrderedChunkDigests[reconstructionChunkIndex]
	if receivedChunkDigest != expectedChunkHash {
		return fmt.Errorf("HASH_MISMATCH: expected %s, found %s", expectedChunkHash, receivedChunkDigest)
	}

	return nil
}

// Nisham Karki
// verifyStoredChunk loads one cached chunk with a strict size bound and validates its contents.
//
// Reading at most expected-size + 1 allows the verifier to detect an oversized
// chunk without loading arbitrarily large corrupted files into memory.
func verifyStoredChunk(cachedChunkPath string, proposedFileMetadata *network.FileMetadata, reconstructionChunkIndex int) ([]byte, error) {
	// Compute the maximum legitimate size for this particular chunk.
	expectedPayloadSize, currentOperationError := expectedReconstructionChunkSize(proposedFileMetadata, reconstructionChunkIndex)
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// Missing chunk files naturally fail here and can then enter recovery.
	openedInputFile, currentOperationError := os.Open(cachedChunkPath)
	if currentOperationError != nil {
		return nil, currentOperationError
	}
	defer openedInputFile.Close()

	// Read one byte beyond the expected size so oversized content cannot appear valid.
	storedChunkBytes, currentOperationError := io.ReadAll(io.LimitReader(openedInputFile, expectedPayloadSize+1))
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	// Apply the same size and SHA-256 validation used for recovered chunk data.
	if currentOperationError := verifyChunkData(proposedFileMetadata, reconstructionChunkIndex, storedChunkBytes); currentOperationError != nil {
		return nil, currentOperationError
	}

	return storedChunkBytes, nil
}

// Nisham Karki
// recoverChunkFromOriginalFile reads out one expected chunk directly from the active Synced Files
// copy.
//
// The local file is trusted only after the extracted bytes independently match
// the stored size and SHA-256 metadata for the requested chunk.
func (fileSyncApp *App) recoverChunkFromOriginalFile(workspaceFileName string, proposedFileMetadata *network.FileMetadata, reconstructionChunkIndex int) ([]byte, error) {
	// Open the current workspace file as a possible recovery source.
	sourceWorkspacePath := filepath.Join(fileSyncApp.syncFolderPath, filepath.FromSlash(workspaceFileName))
	openedInputFile, inputOpenError := os.Open(sourceWorkspacePath)
	if inputOpenError != nil {
		return nil, inputOpenError
	}
	defer openedInputFile.Close()

	// Allocate exactly the number of bytes expected for this chunk position.
	expectedPayloadSize, inputOpenError := expectedReconstructionChunkSize(proposedFileMetadata, reconstructionChunkIndex)
	if inputOpenError != nil {
		return nil, inputOpenError
	}

	chunkReadBuffer := make([]byte, int(expectedPayloadSize))

	// Fixed-size chunking makes each chunk's byte offset deterministic:
	// index multiplied by the configured chunk size.
	processedByteCount, inputOpenError := openedInputFile.ReadAt(chunkReadBuffer, int64(reconstructionChunkIndex)*proposedFileMetadata.FixedChunkSize)
	if inputOpenError != nil {
		return nil, inputOpenError
	}

	// A short read means the active source cannot represent the expected version.
	if processedByteCount != len(chunkReadBuffer) {
		return nil, fmt.Errorf("original file returned only %d of %d bytes", processedByteCount, len(chunkReadBuffer))
	}

	// Never trust local recovery only because the read succeeded. The extracted
	// bytes must still match the metadata hash for this version.
	if currentOperationError := verifyChunkData(proposedFileMetadata, reconstructionChunkIndex, chunkReadBuffer); currentOperationError != nil {
		return nil, fmt.Errorf("local source does not contain the expected version: %w", currentOperationError)
	}

	return chunkReadBuffer, nil
}

// Nisham Karki
// saveRecoveredChunk stages verified recovery bytes before replacing the cached chunk.
//
// Temporary staging avoids leaving a partially written chunk at the canonical
// cache path if writing fails.
func saveRecoveredChunk(cachedChunkPath string, recoveredChunkBytes []byte) error {
	// Make sure nested per-file chunk directories exist.
	if directoryCreationError := os.MkdirAll(filepath.Dir(cachedChunkPath), 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	// Write recovery data to a sibling temporary file first.
	temporaryFileHandle, stagingFileCreationError := os.CreateTemp(filepath.Dir(cachedChunkPath), ".recovered-chunk-*")
	if stagingFileCreationError != nil {
		return stagingFileCreationError
	}

	temporaryStagingPath := temporaryFileHandle.Name()
	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(temporaryStagingPath)

	// A failed write or close prevents the temporary data from being published.
	if _, outputWriteError := temporaryFileHandle.Write(recoveredChunkBytes); outputWriteError != nil {
		temporaryFileHandle.Close()
		return outputWriteError
	}
	// Check for a close error here because it can surface a failure completing the output.
	if resourceCloseError := temporaryFileHandle.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	// Replace the existing corrupt/missing cache entry only after the complete
	// recovered block has been written successfully.
	return replaceVerifiedFile(temporaryStagingPath, cachedChunkPath)
}

// Nisham Karki
// recoverChunkLocally repairs one cached chunk from the current verified workspace file.
func (fileSyncApp *App) recoverChunkLocally(workspaceFileName string, proposedFileMetadata *network.FileMetadata, reconstructionChunkIndex int, cachedChunkPath string) error {
	fmt.Printf("Attempting local recovery for chunk %d...\n", reconstructionChunkIndex)

	// Pull out the exact chunk range and verify it against the expected metadata.
	recoveredLocalChunkBytes, currentOperationError := fileSyncApp.recoverChunkFromOriginalFile(workspaceFileName, proposedFileMetadata, reconstructionChunkIndex)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Publish the verified bytes through temporary-file replacement.
	if currentOperationError := saveRecoveredChunk(cachedChunkPath, recoveredLocalChunkBytes); currentOperationError != nil {
		return currentOperationError
	}

	fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED LOCAL FILE\n", reconstructionChunkIndex)
	return nil
}

// Nisham Karki / Rabindra Neupane
// recoverChunkFromPeers asks the distributed chunk-location system for a replacement block.
//
// Peer data is verified again after it reaches the local cache. Recovery is
// considered successful only when the stored bytes match this file version's
// expected chunk size and SHA-256.
func (fileSyncApp *App) recoverChunkFromPeers(workspaceFileName string, proposedFileMetadata *network.FileMetadata, reconstructionChunkIndex int) error {
	// Remote recovery requires an active coordinator-backed device registry.
	if fileSyncApp.peerDeviceRegistry == nil {
		return fmt.Errorf("device registry is unavailable")
	}
	if !fileSyncApp.peerDeviceRegistry.GetDeviceRegistrationState().IsDeviceRegistered {
		return fmt.Errorf("device is not registered with FileSync coordinator")
	}

	fmt.Printf("Searching FileSync peers for chunk %d...\n", reconstructionChunkIndex)

	// Request the exact expected content hash. The distributed retrieval helper
	// locates an advertising peer, downloads the bytes, verifies SHA-256, and
	// installs them in local chunk storage.
	sourcePeerDevice, currentOperationError := fileSyncApp.fetchMissingChunkFromPeers(fileSyncApp.desktopRuntimeContext, workspaceFileName, reconstructionChunkIndex, proposedFileMetadata.OrderedChunkDigests[reconstructionChunkIndex])
	if currentOperationError != nil {
		return currentOperationError
	}

	// Independently reopen and verify the newly stored peer chunk before allowing
	// reconstruction to rely on it.
	cachedChunkPath := filepath.Join(fileSyncApp.chunkStoragePath, filepath.FromSlash(workspaceFileName), fmt.Sprintf("chunk_%d.chunk", reconstructionChunkIndex))
	if _, currentOperationError := verifyStoredChunk(cachedChunkPath, proposedFileMetadata, reconstructionChunkIndex); currentOperationError != nil {
		return fmt.Errorf("peer replacement failed integrity verification: %w", currentOperationError)
	}

	// Assemble the most useful available peer label for diagnostics and logs.
	remotePeerLabel := sourcePeerDevice.PeerDeviceName
	if remotePeerLabel == "" {
		remotePeerLabel = sourcePeerDevice.PeerDeviceID
	}
	if remotePeerLabel == "" {
		remotePeerLabel = "unknown peer"
	}

	// Include IP information in console output when the registry supplied it.
	if sourcePeerDevice.PeerDeviceIP != "" {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s (%s)\n", reconstructionChunkIndex, remotePeerLabel, sourcePeerDevice.PeerDeviceIP)
	} else {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s\n", reconstructionChunkIndex, remotePeerLabel)
	}

	fileSyncApp.emitSystemLog("info", "Recovery", fmt.Sprintf("Recovered chunk %d of %s from peer %s", reconstructionChunkIndex, workspaceFileName, remotePeerLabel))
	return nil
}

// Nisham Karki
// repairChunksBeforeReconstruction confirms every stored chunk against SQLite metadata and repairs
// missing or corrupted chunks from peers or the verified local source.
//
// Recovery source priority depends on file history. Previously synchronized files
// prefer a peer because the peer may still hold the agreed version. Locally
// created/unsynced files prefer the active local source first.
func (fileSyncApp *App) repairChunksBeforeReconstruction(workspaceFileName string, proposedFileMetadata *network.FileMetadata, wasPreviouslySynced bool) error {
	// Make sure the file has a cache directory where repaired chunks can be installed.
	cachedChunkFolder := filepath.Join(fileSyncApp.chunkStoragePath, filepath.FromSlash(workspaceFileName))
	if directoryCreationError := os.MkdirAll(cachedChunkFolder, 0755); directoryCreationError != nil {
		return directoryCreationError
	}

	wasChunkRepaired := 0

	// Walk every expected chunk from metadata rather than trusting whichever
	// files happen to exist in the cache directory.
	for reconstructionChunkIndex := range proposedFileMetadata.OrderedChunkDigests {
		cachedChunkPath := filepath.Join(cachedChunkFolder, fmt.Sprintf("chunk_%d.chunk", reconstructionChunkIndex))

		// Valid cached chunks are reused immediately. Missing, wrong-sized, or
		// hash-mismatched chunks enter recovery.
		if _, currentOperationError := verifyStoredChunk(cachedChunkPath, proposedFileMetadata, reconstructionChunkIndex); currentOperationError == nil {
			fmt.Printf("CHUNK %d: VERIFIED\n", reconstructionChunkIndex)
			continue
		} else {
			fmt.Printf("CHUNK %d: CORRUPT OR MISSING (%v)\n", reconstructionChunkIndex, currentOperationError)
		}

		var primarySourceError, fallbackOperationError error

		// Files that were previously synchronized prefer peer recovery because
		// the expected metadata represents a version shared between devices.
		if wasPreviouslySynced {
			primarySourceError = fileSyncApp.recoverChunkFromPeers(workspaceFileName, proposedFileMetadata, reconstructionChunkIndex)
			if primarySourceError != nil {
				fallbackOperationError = fileSyncApp.recoverChunkLocally(workspaceFileName, proposedFileMetadata, reconstructionChunkIndex, cachedChunkPath)
			}

			// For files without prior shared history, prefer the current local source
			// and use the network only when local recovery cannot reproduce the hash.
		} else {
			primarySourceError = fileSyncApp.recoverChunkLocally(workspaceFileName, proposedFileMetadata, reconstructionChunkIndex, cachedChunkPath)
			if primarySourceError != nil {
				fallbackOperationError = fileSyncApp.recoverChunkFromPeers(workspaceFileName, proposedFileMetadata, reconstructionChunkIndex)
			}
		}

		// Reconstruction fails closed only when neither trusted recovery source
		// can provide the expected chunk.
		if primarySourceError != nil && fallbackOperationError != nil {
			return fmt.Errorf("chunk %d recovery failed; primary source: %v; fallback source: %v", reconstructionChunkIndex, primarySourceError, fallbackOperationError)
		}

		// Verify the installed replacement one final time regardless of which
		// recovery source succeeded. Recovery success alone is never trusted.
		if _, currentOperationError := verifyStoredChunk(cachedChunkPath, proposedFileMetadata, reconstructionChunkIndex); currentOperationError != nil {
			return fmt.Errorf("chunk %d still failed verification after recovery: %w", reconstructionChunkIndex, currentOperationError)
		}

		fmt.Printf("CHUNK %d: REPAIRED AND VERIFIED\n", reconstructionChunkIndex)
		wasChunkRepaired++
	}

	fmt.Printf("INTEGRITY CHECK COMPLETE: %d chunk(s) repaired, %d chunk(s) verified\n", wasChunkRepaired, len(proposedFileMetadata.OrderedChunkDigests))
	return nil
}
