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

// StoredChunk represents a chunk file that already exists
// inside the local File Chunks folder.
type StoredChunk struct {
	Index    int
	FilePath string
}

// ReconstructFile rebuilds the original file from its stored chunks.
//
// FileSync finds the folder belonging to the selected file,
// reads all chunk files from that folder, arranges them by their
// numerical chunk index, and writes them into one complete file.
//
// The reconstructed file is first created as a temporary file outside
// the Synced Files folder. This prevents FileSync from leaving a
// partially reconstructed file in the sync folder if reconstruction fails.
//
// Rabindra Neupane
// ReconstructFile manually rebuilds a file into Reconstructed Files.
// Incoming transfers reconstruct in
// isolation before applyIncomingTransfer installs the verified file in Synced Files.
func (app *App) ReconstructFile(fileName string) error {
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return pathError
	}

	fileName = cleanRelPath

	// Nisham Karki
	// Load the exact current version and its expected chunk hashes
	// before any reconstruction begins.
	metadata, wasSynced, metadataError :=
		app.loadReconstructionMetadata(fileName)

	if metadataError != nil {
		return fmt.Errorf(
			"cannot load reconstruction metadata: %w",
			metadataError,
		)
	}

	fmt.Printf(
		"\nRECONSTRUCTION INTEGRITY CHECK: %s version %d\n",
		fileName,
		metadata.Version,
	)

	// Verify every chunk against the database.
	// Any missing/corrupt chunk must be repaired before reconstruction.
	if recoveryError :=
		app.repairChunksBeforeReconstruction(
			fileName,
			metadata,
			wasSynced,
		); recoveryError != nil {

		return fmt.Errorf(
			"reconstruction stopped because damaged chunks could not be repaired: %w",
			recoveryError,
		)
	}

	// Reconstruction now receives trusted version metadata.
	// reconstructStoredFile will also verify the final complete-file
	// size and SHA-256 before saving the result.
	reconstructionError :=
		app.reconstructStoredFile(
			fileName,
			metadata,
		)

	if reconstructionError != nil {
		return reconstructionError
	}

	fmt.Println(
		"FILE INTEGRITY VERIFIED:",
		fileName,
	)

	app.emitSystemLog(
		"info",
		"Integrity",
		"Chunks repaired/verified and file reconstructed: "+fileName,
	)

	return nil
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Transfer size and hash verification: Rabindra Neupane
// reconstructStoredFile rebuilds ordered chunks and verifies transfer metadata.
func (app *App) reconstructStoredFile(fileName string, metadata *network.FileMetadata) error {
	cleanRelPath, pathError := validateSyncedRelativePath(fileName)
	if pathError != nil {
		return pathError
	}
	fileName = cleanRelPath

	// Locate the folder containing the stored chunks for this file.
	fileChunkFolder := filepath.Join(
		app.chunkStoragePath,
		filepath.FromSlash(fileName),
	)

	// Read all files stored inside the file's chunk folder.
	chunkFolderContents, chunkFolderReadError :=
		os.ReadDir(fileChunkFolder)

	if chunkFolderReadError != nil {
		return fmt.Errorf(
			"failed to read chunk folder: %w",
			chunkFolderReadError,
		)
	}

	// Store the valid chunk files found inside the folder.
	var storedChunks []StoredChunk

	for index := 0; index < len(chunkFolderContents); index++ {

		chunkFolderEntry := chunkFolderContents[index]

		// Ignore folders because reconstruction only needs chunk files.
		if chunkFolderEntry.IsDir() {
			continue
		}

		chunkFileName := chunkFolderEntry.Name()

		// Ignore anything that does not follow the FileSync
		// chunk naming format: chunk_NUMBER.chunk
		if !strings.HasPrefix(
			chunkFileName,
			"chunk_",
		) {
			continue
		}

		if !strings.HasSuffix(
			chunkFileName,
			".chunk",
		) {
			continue
		}

		// Remove the text around the chunk number.
		chunkIndexText := strings.TrimPrefix(
			chunkFileName,
			"chunk_",
		)

		chunkIndexText = strings.TrimSuffix(
			chunkIndexText,
			".chunk",
		)

		// Convert the chunk number from text into an integer.
		chunkIndex, chunkIndexConversionError :=
			strconv.Atoi(chunkIndexText)

		if chunkIndexConversionError != nil {
			continue
		}

		// Save the chunk index and its complete path.
		storedChunk := StoredChunk{
			Index: chunkIndex,
			FilePath: filepath.Join(
				fileChunkFolder,
				chunkFileName,
			),
		}

		storedChunks = append(
			storedChunks,
			storedChunk,
		)
	}

	// If no chunks exist, check whether the original file is actually empty.
	// An empty file correctly produces zero chunks, so FileSync should
	// reconstruct it as an empty file instead of treating it as an error.
	if metadata != nil && len(storedChunks) != len(metadata.ChunkHashes) {
		return fmt.Errorf("stored chunk count does not match transfer metadata")
	}
	if len(storedChunks) == 0 && metadata == nil {

		originalFilePath := filepath.Join(
			app.syncFolderPath,
			filepath.FromSlash(fileName),
		)

		originalFileInfo, originalFileInfoError :=
			os.Stat(originalFilePath)

		if originalFileInfoError != nil {
			return fmt.Errorf(
				"failed to check original file: %w",
				originalFileInfoError,
			)
		}

		// Zero-byte files do not need chunks.
		if originalFileInfo.Size() == 0 {

			reconstructedFilePath := filepath.Join(
				app.reconstructedFilesPath,
				filepath.FromSlash(fileName),
			)
			if mkdirError := os.MkdirAll(filepath.Dir(reconstructedFilePath), 0755); mkdirError != nil {
				return fmt.Errorf("failed to create reconstructed folder: %w", mkdirError)
			}

			// Create or truncate the reconstructed file so it becomes empty.
			emptyFile, emptyFileCreationError :=
				os.Create(reconstructedFilePath)

			if emptyFileCreationError != nil {
				return fmt.Errorf(
					"failed to create empty reconstructed file: %w",
					emptyFileCreationError,
				)
			}

			emptyFile.Close()

			fmt.Println(
				"EMPTY FILE RECONSTRUCTED:",
				reconstructedFilePath,
			)

			return nil
		}

		// A non-empty file should always have at least one chunk.
		return fmt.Errorf(
			"no chunks found for non-empty file: %s",
			fileName,
		)
	}

	// Sort chunks using their numerical index.
	//
	// This is important because alphabetical sorting could produce:
	// chunk_1, chunk_10, chunk_11, chunk_2
	//
	// Numerical sorting produces the correct reconstruction order:
	// chunk_0, chunk_1, chunk_2 ... chunk_10
	sort.Slice(
		storedChunks,
		func(firstIndex int, secondIndex int) bool {
			return storedChunks[firstIndex].Index <
				storedChunks[secondIndex].Index
		},
	)

	// Create temporary output in the configured folder outside Synced Files.
	temporaryFile, temporaryFileCreationError :=
		os.CreateTemp(
			app.reconstructedFilesPath,
			"reconstruct-*",
		)

	if temporaryFileCreationError != nil {
		return fmt.Errorf(
			"failed to create temporary reconstructed file: %w",
			temporaryFileCreationError,
		)
	}

	temporaryFilePath := temporaryFile.Name()

	// Remove the temporary file if reconstruction fails before completion.
	defer os.Remove(temporaryFilePath)

	// Write each chunk into the temporary file in numerical order.
	for index := 0; index < len(storedChunks); index++ {

		storedChunk := storedChunks[index]

		// Every chunk should appear consecutively starting from zero.
		// If one is missing, rebuilding the file would create corrupted data.
		if storedChunk.Index != index {

			temporaryFile.Close()

			return fmt.Errorf(
				"missing chunk %d while reconstructing %s",
				index,
				fileName,
			)
		}

		// Open the next stored chunk.
		chunkFile, chunkOpenError :=
			os.Open(storedChunk.FilePath)

		if chunkOpenError != nil {

			temporaryFile.Close()

			return fmt.Errorf(
				"failed to open chunk %d: %w",
				storedChunk.Index,
				chunkOpenError,
			)
		}

		// Append the chunk data to the reconstructed file.
		_, chunkCopyError :=
			io.Copy(
				temporaryFile,
				chunkFile,
			)

		chunkFile.Close()

		if chunkCopyError != nil {

			temporaryFile.Close()

			return fmt.Errorf(
				"failed to write chunk %d: %w",
				storedChunk.Index,
				chunkCopyError,
			)
		}

		fmt.Println(
			"RECONSTRUCTED CHUNK:",
			storedChunk.Index,
		)
	}

	// Close the completed temporary file before moving it.
	temporaryFileCloseError :=
		temporaryFile.Close()

	if temporaryFileCloseError != nil {
		return temporaryFileCloseError
	}

	// Verify the temporary output before touching an existing reconstructed file.
	if metadata != nil {

		// Open the completed temporary reconstruction.
		output, reconstructedFileOpeningError :=
			os.Open(temporaryFilePath)

		if reconstructedFileOpeningError != nil {
			return reconstructedFileOpeningError
		}

		// Calculate SHA-256 over the ENTIRE reconstructed file.
		hasher := sha256.New()

		size, reconstructedFileReadingError :=
			io.Copy(
				hasher,
				output,
			)

		reconstructedFileClosingError :=
			output.Close()

		if reconstructedFileReadingError != nil {
			return reconstructedFileReadingError
		}

		if reconstructedFileClosingError != nil {
			return reconstructedFileClosingError
		}

		// Convert the calculated whole-file SHA-256 to text.
		reconstructedFileHash :=
			hex.EncodeToString(
				hasher.Sum(nil),
			)

		expectedFileHash :=
			metadata.FileHash

		// Nisham Karki
		// Display the final complete-file integrity comparison.
		fmt.Println()
		fmt.Println(
			"WHOLE-FILE INTEGRITY VERIFICATION",
		)

		fmt.Println(
			"Expected file checksum:     ",
			expectedFileHash,
		)

		fmt.Println(
			"Reconstructed checksum:     ",
			reconstructedFileHash,
		)

		fmt.Println(
			"Expected file size:         ",
			metadata.FileSize,
			"bytes",
		)

		fmt.Println(
			"Reconstructed file size:    ",
			size,
			"bytes",
		)

		// Both size and whole-file SHA-256 must match.
		if size != metadata.FileSize {

			return fmt.Errorf(
				"whole-file integrity verification failed: expected %d bytes, reconstructed %d bytes",
				metadata.FileSize,
				size,
			)
		}

		if reconstructedFileHash != expectedFileHash {

			return fmt.Errorf(
				"whole-file integrity verification failed: SHA-256 checksums do not match",
			)
		}

		fmt.Println(
			"WHOLE-FILE SHA-256 MATCH: VERIFIED",
		)
		fmt.Println()
	}

	// Create the final location of the reconstructed file.
	destinationFilePath := filepath.Join(
		app.reconstructedFilesPath,
		filepath.FromSlash(fileName),
	)
	if mkdirError := os.MkdirAll(filepath.Dir(destinationFilePath), 0755); mkdirError != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", mkdirError)
	}

	// Reconstruction implementation: Nisham Karki
	// Replace without deleting the previous output first.
	if reconstructedFileReplacementError := replaceVerifiedFile(temporaryFilePath, destinationFilePath); reconstructedFileReplacementError != nil {
		return fmt.Errorf("failed to replace reconstructed file: %w", reconstructedFileReplacementError)
	}
	fmt.Println(
		"FILE RECONSTRUCTED:",
		destinationFilePath,
	)

	return nil
}

// Rabindra Neupane
// replaceVerifiedFile atomically replaces a destination after verification.
// Go's Windows rename uses MOVEFILE_REPLACE_EXISTING. A failed rename leaves
// the original destination in place; retry temporary locks without deleting it.
func replaceVerifiedFile(source, destination string) error {
	// Keep the latest rename error for the caller.
	var fileRenameError error
	// Retry short Windows file locks without deleting the current destination.
	for attempt := 0; attempt < 5; attempt++ {
		// Replace the destination in one rename operation.
		fileRenameError = os.Rename(source, destination)
		// Return immediately after a successful replacement.
		if fileRenameError == nil {
			return nil
		}
		// Wait briefly before another attempt when the file is locked.
		if attempt < 4 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	// Return the final rename error after all retries fail.
	return fileRenameError
}

// Nisham Karki
// loadReconstructionMetadata loads the exact current file version,
// its whole-file SHA-256 and every expected chunk SHA-256 from SQLite.
func (app *App) loadReconstructionMetadata(
	fileName string,
) (*network.FileMetadata, bool, error) {

	if app.db == nil {
		return nil, false, fmt.Errorf(
			"metadata database is unavailable",
		)
	}

	var versionID int64
	var currentVersion int
	var fileSize int64
	var fileHash string
	var lastSyncedHash string

	metadataError :=
		app.db.QueryRow(
			`
			SELECT
				v.id,
				f.current_version,
				f.size,
				COALESCE(v.content_hash, ''),
				COALESCE(f.last_synced_hash, '')
			FROM files f
			JOIN file_versions v
			  ON v.file_id = f.id
			 AND v.version_number = f.current_version
			WHERE f.id = ?
			ORDER BY v.id DESC
			LIMIT 1
			`,
			fileName,
		).Scan(
			&versionID,
			&currentVersion,
			&fileSize,
			&fileHash,
			&lastSyncedHash,
		)

	if metadataError != nil {
		return nil, false, metadataError
	}

	if fileHash == "" {
		return nil, false, fmt.Errorf(
			"current version does not contain a complete-file SHA-256 hash",
		)
	}

	chunkRows, chunkQueryError :=
		app.db.Query(
			`
			SELECT
				chunk_index,
				chunk_hash
			FROM chunks
			WHERE file_version_id = ?
			ORDER BY chunk_index
			`,
			versionID,
		)

	if chunkQueryError != nil {
		return nil, false, chunkQueryError
	}

	defer chunkRows.Close()

	var chunkHashes []string

	for chunkRows.Next() {

		var chunkIndex int
		var chunkHash string

		if chunkScanError :=
			chunkRows.Scan(
				&chunkIndex,
				&chunkHash,
			); chunkScanError != nil {

			return nil, false, chunkScanError
		}

		// Chunk history must be:
		// 0, 1, 2, 3 ...
		if chunkIndex != len(chunkHashes) {
			return nil, false, fmt.Errorf(
				"chunk history is incomplete: expected index %d but database returned %d",
				len(chunkHashes),
				chunkIndex,
			)
		}

		chunkHashes =
			append(
				chunkHashes,
				chunkHash,
			)
	}

	if rowError := chunkRows.Err(); rowError != nil {
		return nil, false, rowError
	}

	metadata :=
		&network.FileMetadata{
			FileID:      fileName,
			FileName:    fileName,
			Version:     currentVersion,
			FileSize:    fileSize,
			ChunkSize:   int64(defaultChunkSize),
			ChunkHashes: chunkHashes,
			FileHash:    fileHash,
		}

	// If last_synced_hash exists, this version has participated
	// in synchronization and peer recovery should be preferred.
	wasSynced :=
		lastSyncedHash != ""

	return metadata, wasSynced, nil
}

// Nisham Karki
// expectedReconstructionChunkSize calculates the valid size
// for one chunk of the current file version.
func expectedReconstructionChunkSize(
	metadata *network.FileMetadata,
	index int,
) (int64, error) {

	if index < 0 ||
		index >= len(metadata.ChunkHashes) {

		return 0, fmt.Errorf(
			"invalid chunk index %d",
			index,
		)
	}

	expectedSize :=
		metadata.ChunkSize

	// Only the final chunk may be smaller.
	if index ==
		len(metadata.ChunkHashes)-1 {

		expectedSize =
			metadata.FileSize -
				int64(index)*metadata.ChunkSize
	}

	if expectedSize < 0 {
		return 0, fmt.Errorf(
			"invalid expected size for chunk %d",
			index,
		)
	}

	return expectedSize, nil
}

// Nisham Karki
// verifyChunkData checks both the expected byte count
// and SHA-256 value for one chunk.
func verifyChunkData(
	metadata *network.FileMetadata,
	index int,
	chunkData []byte,
) error {

	expectedSize, sizeError :=
		expectedReconstructionChunkSize(
			metadata,
			index,
		)

	if sizeError != nil {
		return sizeError
	}

	if int64(len(chunkData)) != expectedSize {
		return fmt.Errorf(
			"SIZE_MISMATCH: expected %d bytes, found %d bytes",
			expectedSize,
			len(chunkData),
		)
	}

	hash :=
		sha256.Sum256(
			chunkData,
		)

	actualHash :=
		hex.EncodeToString(
			hash[:],
		)

	expectedHash :=
		metadata.ChunkHashes[index]

	if actualHash != expectedHash {
		return fmt.Errorf(
			"HASH_MISMATCH: expected %s, found %s",
			expectedHash,
			actualHash,
		)
	}

	return nil
}

// Nisham Karki
// verifyStoredChunk checks a chunk already stored in File Chunks.
func verifyStoredChunk(
	chunkPath string,
	metadata *network.FileMetadata,
	index int,
) ([]byte, error) {

	expectedSize, sizeError :=
		expectedReconstructionChunkSize(
			metadata,
			index,
		)

	if sizeError != nil {
		return nil, sizeError
	}

	chunkFile, openError :=
		os.Open(chunkPath)

	if openError != nil {
		return nil, openError
	}

	defer chunkFile.Close()

	// Read one extra byte so oversized chunks are also detected.
	chunkData, readError :=
		io.ReadAll(
			io.LimitReader(
				chunkFile,
				expectedSize+1,
			),
		)

	if readError != nil {
		return nil, readError
	}

	if verificationError :=
		verifyChunkData(
			metadata,
			index,
			chunkData,
		); verificationError != nil {

		return nil, verificationError
	}

	return chunkData, nil
}

// Nisham Karki
// recoverChunkFromOriginalFile attempts to rebuild one damaged chunk
// from the complete copy currently in Synced Files.
//
// The recovered bytes are still checked against the historical
// database SHA-256 before being accepted.
func (app *App) recoverChunkFromOriginalFile(
	fileName string,
	metadata *network.FileMetadata,
	index int,
) ([]byte, error) {

	originalPath :=
		filepath.Join(
			app.syncFolderPath,
			filepath.FromSlash(fileName),
		)

	originalFile, openError :=
		os.Open(originalPath)

	if openError != nil {
		return nil, openError
	}

	defer originalFile.Close()

	expectedSize, sizeError :=
		expectedReconstructionChunkSize(
			metadata,
			index,
		)

	if sizeError != nil {
		return nil, sizeError
	}

	offset :=
		int64(index) *
			metadata.ChunkSize

	chunkData :=
		make(
			[]byte,
			int(expectedSize),
		)

	bytesRead, readError :=
		originalFile.ReadAt(
			chunkData,
			offset,
		)

	if readError != nil {
		return nil, readError
	}

	if bytesRead != len(chunkData) {
		return nil, fmt.Errorf(
			"original file returned only %d of %d bytes",
			bytesRead,
			len(chunkData),
		)
	}

	// Critical:
	// even the original file is not blindly trusted.
	// Its extracted chunk must match the database hash.
	if verificationError :=
		verifyChunkData(
			metadata,
			index,
			chunkData,
		); verificationError != nil {

		return nil, fmt.Errorf(
			"local source does not contain the expected version: %w",
			verificationError,
		)
	}

	return chunkData, nil
}

// Nisham Karki
// saveRecoveredChunk safely replaces one corrupted/missing chunk.
func saveRecoveredChunk(
	chunkPath string,
	chunkData []byte,
) error {

	if directoryError :=
		os.MkdirAll(
			filepath.Dir(chunkPath),
			0755,
		); directoryError != nil {

		return directoryError
	}

	tempChunk, tempError :=
		os.CreateTemp(
			filepath.Dir(chunkPath),
			".recovered-chunk-*",
		)

	if tempError != nil {
		return tempError
	}

	tempPath :=
		tempChunk.Name()

	defer os.Remove(tempPath)

	if _, writeError :=
		tempChunk.Write(
			chunkData,
		); writeError != nil {

		tempChunk.Close()
		return writeError
	}

	if closeError :=
		tempChunk.Close(); closeError != nil {

		return closeError
	}

	return replaceVerifiedFile(
		tempPath,
		chunkPath,
	)
}

// Nisham Karki
// recoverChunkLocally repairs a damaged chunk by rechunking
// the corresponding bytes from the complete local file.
func (app *App) recoverChunkLocally(
	fileName string,
	metadata *network.FileMetadata,
	index int,
	chunkPath string,
) error {

	fmt.Printf(
		"Attempting local recovery for chunk %d...\n",
		index,
	)

	chunkData, recoveryError :=
		app.recoverChunkFromOriginalFile(
			fileName,
			metadata,
			index,
		)

	if recoveryError != nil {
		return recoveryError
	}

	if saveError :=
		saveRecoveredChunk(
			chunkPath,
			chunkData,
		); saveError != nil {

		return saveError
	}

	fmt.Printf(
		"RECOVERED CHUNK %d FROM VERIFIED LOCAL FILE\n",
		index,
	)

	return nil
}

// Nisham Karki / Rabindra Neupane
// recoverChunkFromPeers requests only the specific missing/corrupt
// chunk whose SHA-256 is known from the current version database.
func (app *App) recoverChunkFromPeers(
	fileName string,
	metadata *network.FileMetadata,
	index int,
) error {

	if app.deviceRegistry == nil {
		return fmt.Errorf(
			"device registry is unavailable",
		)
	}

	if !app.deviceRegistry.Status().Registered {
		return fmt.Errorf(
			"device is not registered with FileSync coordinator",
		)
	}

	fmt.Printf(
		"Searching FileSync peers for chunk %d...\n",
		index,
	)

	expectedHash :=
		metadata.ChunkHashes[index]

	if chunkFetchError :=
		app.FetchMissingChunkFromPeers(
			app.ctx,
			fileName,
			index,
			expectedHash,
		); chunkFetchError != nil {

		return chunkFetchError
	}

	// Never assume the peer gave us good data.
	// Verify the stored replacement independently.
	chunkPath :=
		filepath.Join(
			app.chunkStoragePath,
			filepath.FromSlash(fileName),
			fmt.Sprintf(
				"chunk_%d.chunk",
				index,
			),
		)

	if _, verificationError :=
		verifyStoredChunk(
			chunkPath,
			metadata,
			index,
		); verificationError != nil {

		return fmt.Errorf(
			"peer replacement failed integrity verification: %w",
			verificationError,
		)
	}

	fmt.Printf(
		"RECOVERED CHUNK %d FROM VERIFIED PEER\n",
		index,
	)

	return nil
}

// Nisham Karki
// repairChunksBeforeReconstruction verifies every chunk before reconstruction.
//
// Unsynced/local file:
//
//	local complete file first -> peer fallback
//
// Previously synchronized file:
//
//	peer first -> local complete file fallback
func (app *App) repairChunksBeforeReconstruction(
	fileName string,
	metadata *network.FileMetadata,
	wasSynced bool,
) error {

	chunkFolder :=
		filepath.Join(
			app.chunkStoragePath,
			filepath.FromSlash(fileName),
		)

	if directoryError :=
		os.MkdirAll(
			chunkFolder,
			0755,
		); directoryError != nil {

		return directoryError
	}

	repairedChunks := 0

	for index := range metadata.ChunkHashes {

		chunkPath :=
			filepath.Join(
				chunkFolder,
				fmt.Sprintf(
					"chunk_%d.chunk",
					index,
				),
			)

		// Existing chunk is safe.
		if _, verificationError :=
			verifyStoredChunk(
				chunkPath,
				metadata,
				index,
			); verificationError == nil {

			fmt.Printf(
				"CHUNK %d: VERIFIED\n",
				index,
			)

			continue
		} else {

			fmt.Printf(
				"CHUNK %d: CORRUPT OR MISSING (%v)\n",
				index,
				verificationError,
			)
		}

		var firstRecoveryError error
		var secondRecoveryError error

		if wasSynced {

			// This file participated in synchronization.
			// Prefer distributed recovery from another verified copy.
			firstRecoveryError =
				app.recoverChunkFromPeers(
					fileName,
					metadata,
					index,
				)

			if firstRecoveryError != nil {

				secondRecoveryError =
					app.recoverChunkLocally(
						fileName,
						metadata,
						index,
						chunkPath,
					)
			}

		} else {

			// File has not been synchronized.
			// Re-create the chunk from the complete local source first.
			firstRecoveryError =
				app.recoverChunkLocally(
					fileName,
					metadata,
					index,
					chunkPath,
				)

			if firstRecoveryError != nil {

				secondRecoveryError =
					app.recoverChunkFromPeers(
						fileName,
						metadata,
						index,
					)
			}
		}

		if firstRecoveryError != nil &&
			secondRecoveryError != nil {

			return fmt.Errorf(
				"chunk %d recovery failed; primary source: %v; fallback source: %v",
				index,
				firstRecoveryError,
				secondRecoveryError,
			)
		}

		// Final independent check after repair.
		if _, verificationError :=
			verifyStoredChunk(
				chunkPath,
				metadata,
				index,
			); verificationError != nil {

			return fmt.Errorf(
				"chunk %d still failed verification after recovery: %w",
				index,
				verificationError,
			)
		}

		fmt.Printf(
			"CHUNK %d: REPAIRED AND VERIFIED\n",
			index,
		)

		repairedChunks++
	}

	fmt.Printf(
		"INTEGRITY CHECK COMPLETE: %d chunk(s) repaired, %d chunk(s) verified\n",
		repairedChunks,
		len(metadata.ChunkHashes),
	)

	return nil
}
