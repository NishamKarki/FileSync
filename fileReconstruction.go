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

	// Use only the file name.
	fileName =
		filepath.Base(fileName)

	// Recover any missing or corrupted local chunks from registered peers before rebuilding.
	if recoveryError := app.recoverMissingChunksFromPeers(fileName); recoveryError != nil {
		fmt.Println("Peer chunk recovery notice:", recoveryError)
	}

	// Reconstruct the file from the locally stored chunks.
	reconstructionError :=
		app.reconstructStoredFile(
			fileName,
			nil,
		)

	if reconstructionError != nil {
		return reconstructionError
	}

	// Create path to the original file.
	originalFilePath :=
		filepath.Join(
			app.syncFolderPath,
			fileName,
		)

	// Create path to the completed reconstructed file.
	reconstructedFilePath :=
		filepath.Join(
			app.reconstructedFilesPath,
			fileName,
		)

	// Compare SHA-256 checksums of both complete files.
	integrityVerified, integrityVerificationError :=
		VerifyFileIntegrity(
			originalFilePath,
			reconstructedFilePath,
		)

	if integrityVerificationError != nil {
		return fmt.Errorf(
			"file integrity verification error: %w",
			integrityVerificationError,
		)
	}

	if !integrityVerified {
		return fmt.Errorf(
			"file integrity verification failed: SHA-256 checksums do not match",
		)
	}

	fmt.Println(
		"FILE INTEGRITY VERIFIED:",
		fileName,
	)

	return nil
}

// Rabindra Neupane
// Reconstruction implementation: Nisham Karki
// Transfer size and hash verification: Rabindra Neupane
// reconstructStoredFile rebuilds ordered chunks and verifies transfer metadata.
func (app *App) reconstructStoredFile(fileName string, metadata *network.FileMetadata) error {

	// Use only the actual file name to prevent folder paths
	// from being included in the reconstruction request.
	fileName = filepath.Base(fileName)

	// Locate the folder containing the stored chunks for this file.
	fileChunkFolder := filepath.Join(
		app.chunkStoragePath,
		fileName,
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
			fileName,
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
				fileName,
			)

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
		// Open the reconstructed output for complete size and hash verification.
		output, reconstructedFileOpeningError := os.Open(temporaryFilePath)
		if reconstructedFileOpeningError != nil {
			return reconstructedFileOpeningError
		}
		// Hash the complete reconstructed output while counting its bytes.
		hasher := sha256.New()
		size, reconstructedFileReadingError := io.Copy(hasher, output)
		reconstructedFileClosingError := output.Close()
		// Return a reading error before trusting the reconstructed output.
		if reconstructedFileReadingError != nil {
			return reconstructedFileReadingError
		}
		// Return a closing error because buffered reads may be incomplete.
		if reconstructedFileClosingError != nil {
			return reconstructedFileClosingError
		}
		// Require both the declared size and complete SHA-256 hash to match.
		if size != metadata.FileSize || hex.EncodeToString(hasher.Sum(nil)) != metadata.FileHash {
			return fmt.Errorf("reconstructed file failed size or SHA-256 verification")
		}
	}

	// Create the final location of the reconstructed file.
	destinationFilePath := filepath.Join(
		app.reconstructedFilesPath,
		fileName,
	)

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

// Rabindra Neupane
// recoverMissingChunksFromPeers fetches missing or damaged local chunks from online peers.
func (app *App) recoverMissingChunksFromPeers(fileName string) error {
	if app.db == nil || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil
	}
	chunkRows, chunkQueryError := app.db.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, fileName)
	if chunkQueryError != nil {
		return chunkQueryError
	}
	defer chunkRows.Close()

	type expectedChunk struct {
		index int
		hash  string
	}
	var expectedChunks []expectedChunk
	for chunkRows.Next() {
		var chunkRecord expectedChunk
		if chunkScanError := chunkRows.Scan(&chunkRecord.index, &chunkRecord.hash); chunkScanError != nil {
			return chunkScanError
		}
		expectedChunks = append(expectedChunks, chunkRecord)
	}
	if rowIterationError := chunkRows.Err(); rowIterationError != nil {
		return rowIterationError
	}

	// Download any chunk that is missing or no longer matches its recorded hash.
	for _, chunkRecord := range expectedChunks {
		chunkPath := filepath.Join(app.chunkStoragePath, fileName, fmt.Sprintf("chunk_%d.chunk", chunkRecord.index))
		storedHash, chunkHashError := hashStoredFile(chunkPath)
		if chunkHashError == nil && storedHash == chunkRecord.hash {
			continue
		}
		if chunkFetchError := app.FetchMissingChunkFromPeers(app.ctx, fileName, chunkRecord.index, chunkRecord.hash); chunkFetchError != nil {
			return fmt.Errorf("recover chunk %d of %s: %w", chunkRecord.index, fileName, chunkFetchError)
		}
	}
	return nil
}

// RecoverMissingChunksFromPeers restores missing verified chunks from registered peers and rebuilds the file copy.
func (app *App) RecoverMissingChunksFromPeers(fileName string) (*PeerRecoveryResult, error) {
	// Validate the file name before reading metadata or chunk storage.
	if fileName == "" || filepath.Base(fileName) != fileName {
		return nil, fmt.Errorf("select a valid file name")
	}
	if app.db == nil || app.deviceRegistry == nil || !app.deviceRegistry.Status().Registered {
		return nil, fmt.Errorf("peer chunk recovery requires a registered device")
	}
	// Read the ordered current-version chunk records used for reconstruction.
	chunkRows, chunkQueryError := app.db.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, fileName)
	if chunkQueryError != nil {
		return nil, fmt.Errorf("read file chunks: %w", chunkQueryError)
	}
	defer chunkRows.Close()
	type expectedChunk struct {
		index int
		hash  string
	}
	expectedChunks := make([]expectedChunk, 0)
	for chunkRows.Next() {
		var chunk expectedChunk
		if chunkScanError := chunkRows.Scan(&chunk.index, &chunk.hash); chunkScanError != nil {
			return nil, fmt.Errorf("read chunk record: %w", chunkScanError)
		}
		expectedChunks = append(expectedChunks, chunk)
	}
	if chunkRowsError := chunkRows.Err(); chunkRowsError != nil {
		return nil, fmt.Errorf("iterate chunk records: %w", chunkRowsError)
	}
	if len(expectedChunks) == 0 {
		return nil, fmt.Errorf("no recorded chunks are available for %s", fileName)
	}
	// Retrieve only the chunks that are absent or fail their stored SHA-256 check.
	result := &PeerRecoveryResult{FileName: fileName, SuppliedBy: make([]PeerRecoveryChunk, 0)}
	for _, expected := range expectedChunks {
		chunkPath := filepath.Join(app.chunkStoragePath, fileName, fmt.Sprintf("chunk_%d.chunk", expected.index))
		if storedHash, storedHashError := hashStoredFile(chunkPath); storedHashError == nil && storedHash == expected.hash {
			continue
		}
		provider, fetchError := app.fetchMissingChunkFromPeers(app.ctx, fileName, expected.index, expected.hash)
		if fetchError != nil {
			return nil, fmt.Errorf("recover chunk %d: %w", expected.index, fetchError)
		}
		result.RecoveredChunks++
		result.SuppliedBy = append(result.SuppliedBy, PeerRecoveryChunk{ChunkIndex: expected.index, PeerName: provider.DeviceName, PeerID: provider.DeviceID})
	}
	// Rebuild the verified file after every required chunk is present locally.
	if reconstructionError := app.ReconstructFile(fileName); reconstructionError != nil {
		return nil, reconstructionError
	}
	result.Reconstructed = true
	return result, nil
}

// SimulateMissingLocalChunks removes one cached chunk so the recovery demonstration can retrieve it from a peer.
func (app *App) SimulateMissingLocalChunks(fileName string) error {
	// Validate the demonstration target to keep deletion inside a file's chunk folder.
	if fileName == "" || filepath.Base(fileName) != fileName {
		return fmt.Errorf("select a valid file name")
	}
	// Read only normal chunk files and remove the highest index to preserve a predictable demo.
	chunkFolder := filepath.Join(app.chunkStoragePath, fileName)
	entries, readError := os.ReadDir(chunkFolder)
	if readError != nil {
		return fmt.Errorf("read local chunks: %w", readError)
	}
	chunkNames := make([]string, 0)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "chunk_") && strings.HasSuffix(entry.Name(), ".chunk") {
			chunkNames = append(chunkNames, entry.Name())
		}
	}
	if len(chunkNames) == 0 {
		return fmt.Errorf("no cached chunks are available to simulate a missing chunk")
	}
	sort.Strings(chunkNames)
	// Delete exactly one cache artifact; the source file and metadata remain untouched.
	if removeError := os.Remove(filepath.Join(chunkFolder, chunkNames[len(chunkNames)-1])); removeError != nil {
		return fmt.Errorf("simulate missing chunk: %w", removeError)
	}
	app.scheduleLocalChunkInventoryReport()
	return nil
}
