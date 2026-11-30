package network

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Nisham Karki
// hashTestData creates the SHA-256 value used by the integrity tests.
func hashTestData(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// Nisham Karki
// createIntegrityTestMetadata creates valid FileSync metadata for test data.
func createIntegrityTestMetadata(
	fileName string,
	fileData []byte,
	chunkSize int64,
) FileMetadata {

	var chunkHashes []string

	for start := int64(0); start < int64(len(fileData)); start += chunkSize {

		end := start + chunkSize

		if end > int64(len(fileData)) {
			end = int64(len(fileData))
		}

		chunkHashes = append(
			chunkHashes,
			hashTestData(fileData[start:end]),
		)
	}

	return FileMetadata{
		DeviceID:    "00112233445566778899aabbccddeeff",
		FileID:      fileName,
		FileName:    fileName,
		Version:     1,
		FileSize:    int64(len(fileData)),
		ChunkSize:   chunkSize,
		ChunkHashes: chunkHashes,
		FileHash:    hashTestData(fileData),
	}
}

// Nisham Karki
// Test 1:
// A correct chunk should pass all received-chunk integrity checks.
func TestValidReceivedChunkAccepted(t *testing.T) {

	fileData := []byte("ABCDEFGH")

	metadata :=
		createIntegrityTestMetadata(
			"valid_test.bin",
			fileData,
			4,
		)

	validChunk := []byte("ABCD")

	verificationError :=
		ValidateReceivedChunkIntegrity(
			metadata,
			0,
			validChunk,
		)

	if verificationError != nil {
		t.Fatalf(
			"valid chunk was rejected: %v",
			verificationError,
		)
	}

	t.Log(
		"PASS: valid chunk size and SHA-256 were verified successfully",
	)
}

// Nisham Karki
// Test 2:
// Change the contents without changing the number of bytes.
// The chunk should fail specifically because its SHA-256 no longer matches.
func TestCorruptedChunkRejected(t *testing.T) {

	fileData := []byte("ABCDEFGH")

	metadata :=
		createIntegrityTestMetadata(
			"corruption_test.bin",
			fileData,
			4,
		)

	// Expected chunk is ABCD.
	// WXYZ has the same size but different contents.
	corruptedChunk := []byte("WXYZ")

	verificationError :=
		ValidateReceivedChunkIntegrity(
			metadata,
			0,
			corruptedChunk,
		)

	if verificationError == nil {
		t.Fatal(
			"corrupted chunk was incorrectly accepted",
		)
	}

	var integrityError *ReceivedChunkIntegrityError

	if !errors.As(
		verificationError,
		&integrityError,
	) {
		t.Fatalf(
			"expected ReceivedChunkIntegrityError, received: %v",
			verificationError,
		)
	}

	if integrityError.Code != IntegrityHashMismatch {
		t.Fatalf(
			"expected HASH_MISMATCH, received %s",
			integrityError.Code,
		)
	}

	t.Logf(
		"PASS: corrupted chunk rejected with %s",
		integrityError.Code,
	)
}

// Nisham Karki
// Test 3:
// Remove bytes from a chunk to simulate an incomplete network transfer.
// FileSync should reject it before the data can be used.
func TestTruncatedChunkRejected(t *testing.T) {

	fileData := []byte("ABCDEFGH")

	metadata :=
		createIntegrityTestMetadata(
			"truncated_test.bin",
			fileData,
			4,
		)

	// Expected size is four bytes: ABCD.
	// This intentionally contains only three bytes.
	truncatedChunk := []byte("ABC")

	verificationError :=
		ValidateReceivedChunkIntegrity(
			metadata,
			0,
			truncatedChunk,
		)

	if verificationError == nil {
		t.Fatal(
			"truncated chunk was incorrectly accepted",
		)
	}

	var integrityError *ReceivedChunkIntegrityError

	if !errors.As(
		verificationError,
		&integrityError,
	) {
		t.Fatalf(
			"expected ReceivedChunkIntegrityError, received: %v",
			verificationError,
		)
	}

	if integrityError.Code != IntegritySizeMismatch {
		t.Fatalf(
			"expected SIZE_MISMATCH, received %s",
			integrityError.Code,
		)
	}

	t.Logf(
		"PASS: incomplete chunk rejected with %s",
		integrityError.Code,
	)
}

// Nisham Karki
// Test 4:
// A corrupted staged chunk must not replace an already stored chunk.
func TestCorruptedChunkDoesNotReplaceStoredData(t *testing.T) {

	root := t.TempDir()

	fileName := "preservation_test.bin"

	expectedData := []byte("GOOD")

	metadata :=
		createIntegrityTestMetadata(
			fileName,
			expectedData,
			4,
		)

	// --------------------------------------------------------
	// Create previously stored data.
	// --------------------------------------------------------

	storedFolder :=
		filepath.Join(
			root,
			"File Chunks",
			fileName,
		)

	if directoryCreationError :=
		os.MkdirAll(
			storedFolder,
			0755,
		); directoryCreationError != nil {

		t.Fatal(directoryCreationError)
	}

	storedPath :=
		filepath.Join(
			storedFolder,
			"chunk_0.chunk",
		)

	previousStoredData := []byte("OLD!")

	if writingError :=
		os.WriteFile(
			storedPath,
			previousStoredData,
			0644,
		); writingError != nil {

		t.Fatal(writingError)
	}

	// --------------------------------------------------------
	// Create an incoming transfer containing corrupt data.
	// --------------------------------------------------------

	stagingRoot :=
		filepath.Join(
			root,
			"temporary-transfer",
		)

	stagingFolder :=
		filepath.Join(
			stagingRoot,
			fileName,
		)

	if directoryCreationError :=
		os.MkdirAll(
			stagingFolder,
			0755,
		); directoryCreationError != nil {

		t.Fatal(directoryCreationError)
	}

	corruptedIncomingData := []byte("BADD")

	if writingError :=
		os.WriteFile(
			filepath.Join(
				stagingFolder,
				"chunk_0.chunk",
			),
			corruptedIncomingData,
			0644,
		); writingError != nil {

		t.Fatal(writingError)
	}

	// --------------------------------------------------------
	// Attempt to commit the corrupted transfer.
	// --------------------------------------------------------

	cacheError :=
		cacheVerifiedTransfer(
			root,
			stagingRoot,
			metadata,
		)

	if cacheError == nil {
		t.Fatal(
			"corrupted staged chunk was incorrectly committed",
		)
	}

	// --------------------------------------------------------
	// Verify that the previous stored chunk was preserved.
	// --------------------------------------------------------

	storedDataAfterFailure, readingError :=
		os.ReadFile(storedPath)

	if readingError != nil {
		t.Fatal(readingError)
	}

	if string(storedDataAfterFailure) !=
		string(previousStoredData) {

		t.Fatalf(
			"previous stored data was modified: expected %q, received %q",
			previousStoredData,
			storedDataAfterFailure,
		)
	}

	t.Log(
		"PASS: corrupted incoming chunk was rejected and previous stored data was preserved",
	)
}

// Nisham Karki
// reconstructIntegrityTestFile performs the same important integrity rule
// required before reconstruction: every chunk must independently pass
// verification before the final file can be considered valid.
func reconstructIntegrityTestFile(
	stagingRoot string,
	metadata FileMetadata,
) ([]byte, error) {

	var reconstructedData []byte

	for chunkIndex := range metadata.ChunkHashes {

		chunkPath :=
			filepath.Join(
				stagingRoot,
				metadata.FileName,
				fmt.Sprintf(
					"chunk_%d.chunk",
					chunkIndex,
				),
			)

		chunkData, verificationError :=
			readVerifiedChunk(
				chunkPath,
				metadata,
				chunkIndex,
			)

		if verificationError != nil {
			return nil, fmt.Errorf(
				"reconstruction blocked at chunk %d: %w",
				chunkIndex,
				verificationError,
			)
		}

		reconstructedData =
			append(
				reconstructedData,
				chunkData...,
			)
	}

	// Verify total reconstructed size.
	if int64(len(reconstructedData)) !=
		metadata.FileSize {

		return nil, fmt.Errorf(
			"reconstructed file size mismatch",
		)
	}

	// Verify the entire reconstructed file.
	finalHash :=
		hashTestData(
			reconstructedData,
		)

	if finalHash != metadata.FileHash {
		return nil, fmt.Errorf(
			"whole-file SHA-256 mismatch",
		)
	}

	return reconstructedData, nil
}

// Nisham Karki
// Test 5:
// Deliberately corrupt one chunk, prove reconstruction is blocked,
// replace it with valid data, reconstruct again, and verify the
// final complete-file SHA-256.
func TestCorruptionRecoveryAndFinalHashVerification(
	t *testing.T,
) {

	originalFile :=
		[]byte("ABCDEFGH")

	fileName :=
		"recovery_test.bin"

	metadata :=
		createIntegrityTestMetadata(
			fileName,
			originalFile,
			4,
		)

	stagingRoot :=
		t.TempDir()

	stagingFolder :=
		filepath.Join(
			stagingRoot,
			fileName,
		)

	if directoryCreationError :=
		os.MkdirAll(
			stagingFolder,
			0755,
		); directoryCreationError != nil {

		t.Fatal(directoryCreationError)
	}

	// Correct first chunk.
	if writingError :=
		os.WriteFile(
			filepath.Join(
				stagingFolder,
				"chunk_0.chunk",
			),
			[]byte("ABCD"),
			0644,
		); writingError != nil {

		t.Fatal(writingError)
	}

	// Deliberately corrupt the second chunk.
	if writingError :=
		os.WriteFile(
			filepath.Join(
				stagingFolder,
				"chunk_1.chunk",
			),
			[]byte("XXXX"),
			0644,
		); writingError != nil {

		t.Fatal(writingError)
	}

	// --------------------------------------------------------
	// First reconstruction attempt MUST fail.
	// --------------------------------------------------------

	_, firstReconstructionError :=
		reconstructIntegrityTestFile(
			stagingRoot,
			metadata,
		)

	if firstReconstructionError == nil {
		t.Fatal(
			"reconstruction incorrectly succeeded with corrupted data",
		)
	}

	t.Logf(
		"PASS: reconstruction correctly blocked corrupted chunk: %v",
		firstReconstructionError,
	)

	// --------------------------------------------------------
	// Replace the corrupted chunk with the correct data.
	// --------------------------------------------------------

	if writingError :=
		os.WriteFile(
			filepath.Join(
				stagingFolder,
				"chunk_1.chunk",
			),
			[]byte("EFGH"),
			0644,
		); writingError != nil {

		t.Fatal(writingError)
	}

	// --------------------------------------------------------
	// Retry reconstruction.
	// --------------------------------------------------------

	reconstructedFile, secondReconstructionError :=
		reconstructIntegrityTestFile(
			stagingRoot,
			metadata,
		)

	if secondReconstructionError != nil {
		t.Fatalf(
			"reconstruction failed after valid replacement: %v",
			secondReconstructionError,
		)
	}

	// Confirm reconstructed contents.
	if string(reconstructedFile) !=
		string(originalFile) {

		t.Fatalf(
			"reconstructed contents differ: expected %q, received %q",
			originalFile,
			reconstructedFile,
		)
	}

	// Confirm complete-file SHA-256.
	reconstructedHash :=
		hashTestData(
			reconstructedFile,
		)

	if reconstructedHash !=
		metadata.FileHash {

		t.Fatalf(
			"final SHA-256 mismatch: expected %s, received %s",
			metadata.FileHash,
			reconstructedHash,
		)
	}

	t.Log(
		"PASS: valid replacement accepted, reconstruction completed, and whole-file SHA-256 matched",
	)
}
