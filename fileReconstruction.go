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

// Rabindra Neupane
// ReconstructFile assembles a local file from its chunk cache into Reconstructed Files,
// fetching any missing blocks from peers first and validating the final SHA-256 digest.
func (app *App) ReconstructFile(fileName string) error {
	cleanPath, err := validateSyncedRelativePath(fileName)
	if err != nil {
		return err
	}
	fileName = cleanPath

	if recoveryErr := app.recoverMissingChunksFromPeers(fileName); recoveryErr != nil {
		fmt.Println("Peer chunk recovery notice:", recoveryErr)
	}

	if err := app.reconstructStoredFile(fileName, nil); err != nil {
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
