// Author: Nisham Karki
//
// Chunk-level integrity verification, local/peer block repair, staged assembly,
// and whole-file SHA-256 validation for reconstructed workspace files.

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

// StoredChunk pairs a block's zero-based sequence ordinal with its cached
// filesystem path for ordered reassembly.
type StoredChunk struct {
	Index    int
	FilePath string
}

// ReconstructFile verifies or repairs every block of targetRelPath, stages a
// full reconstruction into Reconstructed Files, and confirms SHA-256 equality.
// Author: Rabindra Neupane / Nisham Karki
func (syncAppHost *App) ReconstructFile(targetRelPath string) error {
	// Sanitize the relative path before resolving any workspace or cache folder.
	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return pathValidErr
	}
	targetRelPath = cleanRelPath

	// When SQLite is active, repair any missing or corrupt blocks against metadata.
	var activeMetaSpec *network.FileMetadata
	if syncAppHost.localMetadataDatabase != nil {
		loadedMetaSpec, hadPriorSync, metaLoadErr := syncAppHost.loadReconstructionMetadata(targetRelPath)
		if metaLoadErr != nil {
			return fmt.Errorf("cannot load reconstruction metadata: %w", metaLoadErr)
		}

		fmt.Printf("\nRECONSTRUCTION INTEGRITY CHECK: %s version %d\n", targetRelPath, loadedMetaSpec.Version)
		if blockRepairErr := syncAppHost.repairReconstructionChunks(targetRelPath, loadedMetaSpec, hadPriorSync); blockRepairErr != nil {
			return fmt.Errorf("reconstruction stopped because damaged chunks could not be repaired: %w", blockRepairErr)
		}
		activeMetaSpec = loadedMetaSpec
	} else if peerNoticeErr := syncAppHost.recoverMissingChunks(targetRelPath); peerNoticeErr != nil {
		// Fall back to best-effort peer recovery when SQLite metadata is absent.
		fmt.Println("Peer chunk recovery notice:", peerNoticeErr)
	}

	// Assemble verified chunks into a temporary file and atomically promote it.
	if stageBuildErr := syncAppHost.reconstructStoredFile(targetRelPath, activeMetaSpec); stageBuildErr != nil {
		return stageBuildErr
	}

	// Independently hash both the original workspace file and the rebuilt output.
	diskSourcePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(targetRelPath))
	diskRebuiltPath := filepath.Join(syncAppHost.rebuiltOutputPath, filepath.FromSlash(targetRelPath))
	hashesEqualFlag, integrityCheckErr := VerifyFileIntegrity(diskSourcePath, diskRebuiltPath)
	if integrityCheckErr != nil {
		return fmt.Errorf("file integrity verification error: %w", integrityCheckErr)
	}

	// Reject the output if the final whole-file SHA-256 digests diverge.
	if !hashesEqualFlag {
		return fmt.Errorf("file integrity verification failed: SHA-256 checksums do not match")
	}

	fmt.Println("FILE INTEGRITY VERIFIED:", targetRelPath)
	syncAppHost.emitSystemLog("info", "Integrity", "Reconstructed and SHA-256 verified "+targetRelPath)
	return nil
}

// loadReconstructionMetadata fetches the active version's size, file digest,
// chunk hash sequence, and prior sync state from SQLite.
// Author: Nisham Karki
func (syncAppHost *App) loadReconstructionMetadata(targetRelPath string) (*network.FileMetadata, bool, error) {
	var dbVersionRowID int64
	var dbVersionNum int
	var dbTotalBytes int64
	var dbWholeHash, priorSyncHash string

	// Query the latest active version metadata for targetRelPath.
	rowScanErr := syncAppHost.localMetadataDatabase.QueryRow(`
		SELECT v.id, f.current_version, f.size, COALESCE(v.content_hash, ''), COALESCE(f.last_synced_hash, '')
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE f.id = ?
		ORDER BY v.id DESC
		LIMIT 1`, targetRelPath,
	).Scan(&dbVersionRowID, &dbVersionNum, &dbTotalBytes, &dbWholeHash, &priorSyncHash)
	if rowScanErr != nil {
		return nil, false, rowScanErr
	}

	// Refuse reconstruction when no complete-file SHA-256 was recorded.
	if dbWholeHash == "" {
		return nil, false, fmt.Errorf("current version does not contain a complete-file SHA-256 hash")
	}

	// Retrieve ordered chunk digests belonging to the active file version.
	chunkHashRows, queryExecErr := syncAppHost.localMetadataDatabase.Query(`
		SELECT chunk_index, chunk_hash
		FROM chunks
		WHERE file_version_id = ?
		ORDER BY chunk_index`, dbVersionRowID,
	)
	if queryExecErr != nil {
		return nil, false, queryExecErr
	}
	defer chunkHashRows.Close()

	// Verify contiguous zero-based chunk indices while building the digest slice.
	var orderedDigestList []string
	for chunkHashRows.Next() {
		var rowChunkIndex int
		var rowChunkDigest string
		if itemScanErr := chunkHashRows.Scan(&rowChunkIndex, &rowChunkDigest); itemScanErr != nil {
			return nil, false, itemScanErr
		}
		if rowChunkIndex != len(orderedDigestList) {
			return nil, false, fmt.Errorf("chunk history is incomplete: expected index %d but database returned %d", len(orderedDigestList), rowChunkIndex)
		}
		orderedDigestList = append(orderedDigestList, rowChunkDigest)
	}

	// Propagate any cursor iteration error before returning metadata.
	if cursorIterErr := chunkHashRows.Err(); cursorIterErr != nil {
		return nil, false, cursorIterErr
	}

	builtMetaSpec := &network.FileMetadata{
		FileID:      targetRelPath,
		FileName:    targetRelPath,
		Version:     dbVersionNum,
		FileSize:    dbTotalBytes,
		ChunkSize:   int64(syncAppHost.effectiveChunkSize()),
		ChunkHashes: orderedDigestList,
		FileHash:    dbWholeHash,
	}
	return builtMetaSpec, priorSyncHash != "", nil
}

// expectedRebuildBytes computes the exact byte count required for blockIdx,
// accounting for a potentially shorter trailing block.
// Author: Nisham Karki
func expectedRebuildBytes(metaSpecObj *network.FileMetadata, blockIdx int) (int64, error) {
	if blockIdx < 0 || blockIdx >= len(metaSpecObj.ChunkHashes) {
		return 0, fmt.Errorf("invalid chunk index %d", blockIdx)
	}

	// Trailing block length equals total file bytes minus all preceding blocks.
	targetByteLen := metaSpecObj.ChunkSize
	if blockIdx == len(metaSpecObj.ChunkHashes)-1 {
		targetByteLen = metaSpecObj.FileSize - int64(blockIdx)*metaSpecObj.ChunkSize
	}

	if targetByteLen < 0 {
		return 0, fmt.Errorf("invalid expected size for chunk %d", blockIdx)
	}
	return targetByteLen, nil
}

// verifyChunkData checks that rawBlockBytes matches both expected byte length
// and the recorded SHA-256 digest for blockIdx.
// Author: Nisham Karki
func verifyChunkData(metaSpecObj *network.FileMetadata, blockIdx int, rawBlockBytes []byte) error {
	targetByteLen, byteCalcErr := expectedRebuildBytes(metaSpecObj, blockIdx)
	if byteCalcErr != nil {
		return byteCalcErr
	}

	// Enforce exact byte length before computing the SHA-256 digest.
	if int64(len(rawBlockBytes)) != targetByteLen {
		return fmt.Errorf("SIZE_MISMATCH: expected %d bytes, found %d bytes", targetByteLen, len(rawBlockBytes))
	}

	// Compare actual hex SHA-256 against the authoritative metadata digest.
	actualShaBytes := sha256.Sum256(rawBlockBytes)
	actualHexDigest := hex.EncodeToString(actualShaBytes[:])
	wantedHexDigest := metaSpecObj.ChunkHashes[blockIdx]
	if actualHexDigest != wantedHexDigest {
		return fmt.Errorf("HASH_MISMATCH: expected %s, found %s", wantedHexDigest, actualHexDigest)
	}
	return nil
}

// verifyStoredChunk reads up to expected+1 bytes from blockFilePath so
// oversized corrupt files are rejected without unbounded memory allocation.
// Author: Nisham Karki
func verifyStoredChunk(blockFilePath string, metaSpecObj *network.FileMetadata, blockIdx int) ([]byte, error) {
	targetByteLen, byteCalcErr := expectedRebuildBytes(metaSpecObj, blockIdx)
	if byteCalcErr != nil {
		return nil, byteCalcErr
	}

	// Open the cached block file; missing files naturally fail here.
	blockFileHandle, blockOpenErr := os.Open(blockFilePath)
	if blockOpenErr != nil {
		return nil, blockOpenErr
	}
	defer blockFileHandle.Close()

	// Bounded read catches extra trailing bytes while capping RAM usage.
	rawBlockBytes, boundedReadErr := io.ReadAll(io.LimitReader(blockFileHandle, targetByteLen+1))
	if boundedReadErr != nil {
		return nil, boundedReadErr
	}

	if dataValidErr := verifyChunkData(metaSpecObj, blockIdx, rawBlockBytes); dataValidErr != nil {
		return nil, dataValidErr
	}
	return rawBlockBytes, nil
}

// repairReconstructionChunks validates every expected block on disk and repairs
// missing or corrupted blocks from peers or the verified local workspace file.
// Author: Nisham Karki
func (syncAppHost *App) repairReconstructionChunks(targetRelPath string, metaSpecObj *network.FileMetadata, hadPriorSync bool) error {
	cacheFolderPath := filepath.Join(syncAppHost.chunkStoragePath, filepath.FromSlash(targetRelPath))
	if dirEnsureErr := os.MkdirAll(cacheFolderPath, 0755); dirEnsureErr != nil {
		return dirEnsureErr
	}

	repairedBlockTotal := 0
	for blockIdx := range metaSpecObj.ChunkHashes {
		blockFilePath := filepath.Join(cacheFolderPath, fmt.Sprintf("chunk_%d.chunk", blockIdx))

		// Skip recovery whenever the cached block already passes size and hash checks.
		if _, cacheValidErr := verifyStoredChunk(blockFilePath, metaSpecObj, blockIdx); cacheValidErr == nil {
			fmt.Printf("CHUNK %d: VERIFIED\n", blockIdx)
			continue
		} else {
			fmt.Printf("CHUNK %d: CORRUPT OR MISSING (%v)\n", blockIdx, cacheValidErr)
		}

		// Previously synced files prefer peer recovery; unsynced files prefer local source.
		var primarySourceErr, backupSourceErr error
		if hadPriorSync {
			primarySourceErr = syncAppHost.recoverPeerChunk(targetRelPath, metaSpecObj, blockIdx)
			if primarySourceErr != nil {
				backupSourceErr = syncAppHost.recoverChunkLocally(targetRelPath, metaSpecObj, blockIdx, blockFilePath)
			}
		} else {
			primarySourceErr = syncAppHost.recoverChunkLocally(targetRelPath, metaSpecObj, blockIdx, blockFilePath)
			if primarySourceErr != nil {
				backupSourceErr = syncAppHost.recoverPeerChunk(targetRelPath, metaSpecObj, blockIdx)
			}
		}

		// Fail closed if both primary and fallback recovery paths failed.
		if primarySourceErr != nil && backupSourceErr != nil {
			return fmt.Errorf("chunk %d recovery failed; primary source: %v; fallback source: %v", blockIdx, primarySourceErr, backupSourceErr)
		}

		// Re-verify the repaired block on disk before accepting the repair.
		if _, postRepairErr := verifyStoredChunk(blockFilePath, metaSpecObj, blockIdx); postRepairErr != nil {
			return fmt.Errorf("chunk %d still failed verification after recovery: %w", blockIdx, postRepairErr)
		}

		fmt.Printf("CHUNK %d: REPAIRED AND VERIFIED\n", blockIdx)
		repairedBlockTotal++
	}

	fmt.Printf("INTEGRITY CHECK COMPLETE: %d chunk(s) repaired, %d chunk(s) verified\n", repairedBlockTotal, len(metaSpecObj.ChunkHashes))
	return nil
}

// recoverPeerChunk fetches a replacement block from registered peers and
// re-validates it on disk against metaSpecObj.
// Author: Nisham Karki / Rabindra Neupane
func (syncAppHost *App) recoverPeerChunk(targetRelPath string, metaSpecObj *network.FileMetadata, blockIdx int) error {
	if syncAppHost.localDeviceRegistry == nil {
		return fmt.Errorf("device registry is unavailable")
	}
	if !syncAppHost.localDeviceRegistry.Status().Registered {
		return fmt.Errorf("device is not registered with FileSync coordinator")
	}

	fmt.Printf("Searching FileSync peers for chunk %d...\n", blockIdx)

	// Request the exact expected SHA-256 block from peer chunk locations.
	donorPeerInfo, peerFetchErr := syncAppHost.fetchMissingChunk(syncAppHost.wailsRuntimeContext, targetRelPath, blockIdx, metaSpecObj.ChunkHashes[blockIdx])
	if peerFetchErr != nil {
		return peerFetchErr
	}

	// Confirm the downloaded block on disk satisfies expected size and digest.
	blockFilePath := filepath.Join(syncAppHost.chunkStoragePath, filepath.FromSlash(targetRelPath), fmt.Sprintf("chunk_%d.chunk", blockIdx))
	if _, diskVerifyErr := verifyStoredChunk(blockFilePath, metaSpecObj, blockIdx); diskVerifyErr != nil {
		return fmt.Errorf("peer replacement failed integrity verification: %w", diskVerifyErr)
	}

	// Format a readable peer identifier for console diagnostics and system logs.
	donorPeerTitle := donorPeerInfo.DeviceName
	if donorPeerTitle == "" {
		donorPeerTitle = donorPeerInfo.DeviceID
	}
	if donorPeerTitle == "" {
		donorPeerTitle = "unknown peer"
	}

	if donorPeerInfo.DeviceIP != "" {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s (%s)\n", blockIdx, donorPeerTitle, donorPeerInfo.DeviceIP)
	} else {
		fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED PEER: %s\n", blockIdx, donorPeerTitle)
	}

	syncAppHost.emitSystemLog("info", "Recovery", fmt.Sprintf("Recovered chunk %d of %s from peer %s", blockIdx, targetRelPath, donorPeerTitle))
	return nil
}

// recoverChunkLocally extracts a missing block from the local workspace file
// and installs it into the chunk cache via staged replacement.
// Author: Nisham Karki
func (syncAppHost *App) recoverChunkLocally(targetRelPath string, metaSpecObj *network.FileMetadata, blockIdx int, blockFilePath string) error {
	fmt.Printf("Attempting local recovery for chunk %d...\n", blockIdx)

	// Extract and verify the exact byte slice from Synced Files.
	rawBlockBytes, localExtractErr := syncAppHost.recoverOriginalChunk(targetRelPath, metaSpecObj, blockIdx)
	if localExtractErr != nil {
		return localExtractErr
	}

	// Stage and atomically swap the verified block into the cache directory.
	if cacheSaveErr := saveRecoveredChunk(blockFilePath, rawBlockBytes); cacheSaveErr != nil {
		return cacheSaveErr
	}

	fmt.Printf("RECOVERED CHUNK %d FROM VERIFIED LOCAL FILE\n", blockIdx)
	return nil
}

// recoverOriginalChunk reads the byte range for blockIdx from Synced Files
// and rejects it if size or SHA-256 disagrees with metaSpecObj.
// Author: Nisham Karki
func (syncAppHost *App) recoverOriginalChunk(targetRelPath string, metaSpecObj *network.FileMetadata, blockIdx int) ([]byte, error) {
	diskSourcePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(targetRelPath))
	sourceReader, sourceOpenErr := os.Open(diskSourcePath)
	if sourceOpenErr != nil {
		return nil, sourceOpenErr
	}
	defer sourceReader.Close()

	// Size the read buffer to the exact expected byte length at blockIdx.
	targetByteLen, byteCalcErr := expectedRebuildBytes(metaSpecObj, blockIdx)
	if byteCalcErr != nil {
		return nil, byteCalcErr
	}

	sliceReadBuf := make([]byte, int(targetByteLen))
	bytesReadTotal, rangeReadErr := sourceReader.ReadAt(sliceReadBuf, int64(blockIdx)*metaSpecObj.ChunkSize)
	if rangeReadErr != nil {
		return nil, rangeReadErr
	}

	// Reject short reads and verify SHA-256 against the authoritative version.
	if bytesReadTotal != len(sliceReadBuf) {
		return nil, fmt.Errorf("original file returned only %d of %d bytes", bytesReadTotal, len(sliceReadBuf))
	}
	if dataValidErr := verifyChunkData(metaSpecObj, blockIdx, sliceReadBuf); dataValidErr != nil {
		return nil, fmt.Errorf("local source does not contain the expected version: %w", dataValidErr)
	}
	return sliceReadBuf, nil
}

// saveRecoveredChunk stages recovered block bytes in a sibling temporary file
// before replacing blockFilePath atomically.
// Author: Nisham Karki
func saveRecoveredChunk(blockFilePath string, rawBlockBytes []byte) error {
	if dirEnsureErr := os.MkdirAll(filepath.Dir(blockFilePath), 0755); dirEnsureErr != nil {
		return dirEnsureErr
	}

	// Create a hidden sibling temp file so partial writes never corrupt cache.
	tempBlockFile, tempCreateErr := os.CreateTemp(filepath.Dir(blockFilePath), ".recovered-chunk-*")
	if tempCreateErr != nil {
		return tempCreateErr
	}
	tempBlockPath := tempBlockFile.Name()
	defer os.Remove(tempBlockPath)

	// Flush and close the temporary file before swapping it into place.
	if _, tempWriteErr := tempBlockFile.Write(rawBlockBytes); tempWriteErr != nil {
		tempBlockFile.Close()
		return tempWriteErr
	}
	if tempCloseErr := tempBlockFile.Close(); tempCloseErr != nil {
		return tempCloseErr
	}

	return replaceVerifiedFile(tempBlockPath, blockFilePath)
}

// recoverMissingChunks provides fallback peer recovery for older callers when
// SQLite version metadata is queried directly without full repair.
// Author: Rabindra Neupane
func (syncAppHost *App) recoverMissingChunks(targetRelPath string) error {
	if syncAppHost.localMetadataDatabase == nil || syncAppHost.localDeviceRegistry == nil || !syncAppHost.localDeviceRegistry.Status().Registered {
		return nil
	}

	// Query chunk indices and digests for the file's active version.
	expectedRows, rowQueryErr := syncAppHost.localMetadataDatabase.Query(`SELECT c.chunk_index, c.chunk_hash
		FROM files f
		JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		JOIN chunks c ON c.file_version_id = v.id
		WHERE f.id = ?
		ORDER BY c.chunk_index`, targetRelPath)
	if rowQueryErr != nil {
		return rowQueryErr
	}
	defer expectedRows.Close()

	type expectedBlockPair struct {
		blockSeqNum   int
		blockHexHash  string
	}

	// Collect all expected index/hash pairs before checking local cache files.
	var expectedBlockList []expectedBlockPair
	for expectedRows.Next() {
		var rowPairItem expectedBlockPair
		if pairScanErr := expectedRows.Scan(&rowPairItem.blockSeqNum, &rowPairItem.blockHexHash); pairScanErr != nil {
			return pairScanErr
		}
		expectedBlockList = append(expectedBlockList, rowPairItem)
	}
	if cursorIterErr := expectedRows.Err(); cursorIterErr != nil {
		return cursorIterErr
	}

	// Fetch any missing or mismatched blocks from registered network peers.
	for _, blockPairItem := range expectedBlockList {
		localBlockPath := filepath.Join(syncAppHost.chunkStoragePath, targetRelPath, fmt.Sprintf("chunk_%d.chunk", blockPairItem.blockSeqNum))
		localHexHash, diskHashErr := hashStoredFile(localBlockPath)
		if diskHashErr == nil && localHexHash == blockPairItem.blockHexHash {
			continue
		}
		if peerRecoverErr := syncAppHost.FetchMissingChunkFromPeers(syncAppHost.wailsRuntimeContext, targetRelPath, blockPairItem.blockSeqNum, blockPairItem.blockHexHash); peerRecoverErr != nil {
			return fmt.Errorf("recover chunk %d of %s: %w", blockPairItem.blockSeqNum, targetRelPath, peerRecoverErr)
		}
	}
	return nil
}

// reconstructStoredFile gathers cached blocks in numeric order, assembles them
// into a temporary output, verifies metadata if present, and swaps it in.
// Author: Rabindra Neupane / Nisham Karki
func (syncAppHost *App) reconstructStoredFile(targetRelPath string, metaSpecObj *network.FileMetadata) error {
	cleanRelPath, pathValidErr := validateWorkspacePath(targetRelPath)
	if pathValidErr != nil {
		return pathValidErr
	}
	targetRelPath = cleanRelPath

	// Collect and numerically sort all chunk_<index>.chunk files for this file.
	cacheFolderPath := filepath.Join(syncAppHost.chunkStoragePath, filepath.FromSlash(targetRelPath))
	sortedChunkList, chunkCollectErr := collectOrderedChunks(cacheFolderPath)
	if chunkCollectErr != nil {
		return chunkCollectErr
	}

	// Abort if the cached chunk count disagrees with known transfer metadata.
	if metaSpecObj != nil && len(sortedChunkList) != len(metaSpecObj.ChunkHashes) {
		return fmt.Errorf("stored chunk count does not match transfer metadata")
	}

	// Handle legitimate zero-byte files only when no metadata expects chunks.
	if len(sortedChunkList) == 0 && metaSpecObj == nil {
		return syncAppHost.reconstructEmptyFile(targetRelPath)
	}

	// Stage output into a temporary file under Reconstructed Files first.
	stagedOutFile, stageCreateErr := os.CreateTemp(syncAppHost.rebuiltOutputPath, "reconstruct-*")
	if stageCreateErr != nil {
		return fmt.Errorf("failed to create temporary reconstructed file: %w", stageCreateErr)
	}
	stagedOutPath := stagedOutFile.Name()
	defer os.Remove(stagedOutPath)

	// Stream ordered chunks into the staged file and close it before hashing.
	if streamBuildErr := assembleOrderedChunks(stagedOutFile, sortedChunkList, targetRelPath); streamBuildErr != nil {
		stagedOutFile.Close()
		return streamBuildErr
	}
	if stageCloseErr := stagedOutFile.Close(); stageCloseErr != nil {
		return stageCloseErr
	}

	// Verify final byte length and whole-file SHA-256 when metadata is present.
	if metaSpecObj != nil {
		if digestValidErr := verifyReconstructionDigest(stagedOutPath, metaSpecObj); digestValidErr != nil {
			return digestValidErr
		}
	}

	// Ensure target parent folders exist, then atomically install the output.
	finalOutputPath := filepath.Join(syncAppHost.rebuiltOutputPath, filepath.FromSlash(targetRelPath))
	if dirEnsureErr := os.MkdirAll(filepath.Dir(finalOutputPath), 0755); dirEnsureErr != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", dirEnsureErr)
	}
	if swapOutErr := replaceVerifiedFile(stagedOutPath, finalOutputPath); swapOutErr != nil {
		return fmt.Errorf("failed to replace reconstructed file: %w", swapOutErr)
	}

	fmt.Println("FILE RECONSTRUCTED:", finalOutputPath)
	return nil
}

// collectOrderedChunks scans cacheFolderPath for chunk_<index>.chunk files
// and returns them sorted numerically by index.
func collectOrderedChunks(cacheFolderPath string) ([]StoredChunk, error) {
	cacheDirItems, cacheReadErr := os.ReadDir(cacheFolderPath)
	if cacheReadErr != nil {
		return nil, fmt.Errorf("failed to read chunk folder: %w", cacheReadErr)
	}

	// Parse numeric indices from valid chunk filenames, ignoring unrelated files.
	var sortedChunkList []StoredChunk
	for _, dirItemEntry := range cacheDirItems {
		if dirItemEntry.IsDir() {
			continue
		}
		entryFileName := dirItemEntry.Name()
		if !strings.HasPrefix(entryFileName, "chunk_") || !strings.HasSuffix(entryFileName, ".chunk") {
			continue
		}

		rawIndexText := strings.TrimSuffix(strings.TrimPrefix(entryFileName, "chunk_"), ".chunk")
		parsedBlockIdx, parseIntErr := strconv.Atoi(rawIndexText)
		if parseIntErr != nil {
			continue
		}

		sortedChunkList = append(sortedChunkList, StoredChunk{
			Index:    parsedBlockIdx,
			FilePath: filepath.Join(cacheFolderPath, entryFileName),
		})
	}

	// Sort numerically so chunk_10 follows chunk_9 rather than chunk_1.
	sort.Slice(sortedChunkList, func(leftPos, rightPos int) bool {
		return sortedChunkList[leftPos].Index < sortedChunkList[rightPos].Index
	})
	return sortedChunkList, nil
}

// reconstructEmptyFile creates an empty output file only after confirming
// the corresponding source file in Synced Files is genuinely zero bytes.
func (syncAppHost *App) reconstructEmptyFile(targetRelPath string) error {
	diskSourcePath := filepath.Join(syncAppHost.syncFolderPath, filepath.FromSlash(targetRelPath))
	sourceStatInfo, sourceStatErr := os.Stat(diskSourcePath)
	if sourceStatErr != nil {
		return fmt.Errorf("failed to check original file: %w", sourceStatErr)
	}

	// Reject non-empty sources that have zero cached chunks.
	if sourceStatInfo.Size() != 0 {
		return fmt.Errorf("no chunks found for non-empty file: %s", targetRelPath)
	}

	// Create parent directories and write the empty reconstructed output.
	finalOutputPath := filepath.Join(syncAppHost.rebuiltOutputPath, filepath.FromSlash(targetRelPath))
	if dirEnsureErr := os.MkdirAll(filepath.Dir(finalOutputPath), 0755); dirEnsureErr != nil {
		return fmt.Errorf("failed to create reconstructed folder: %w", dirEnsureErr)
	}

	emptyOutHandle, createOutErr := os.Create(finalOutputPath)
	if createOutErr != nil {
		return fmt.Errorf("failed to create empty reconstructed file: %w", createOutErr)
	}
	emptyOutHandle.Close()

	fmt.Println("EMPTY FILE RECONSTRUCTED:", finalOutputPath)
	return nil
}

// assembleOrderedChunks streams sortedChunkList sequentially into outFileHandle,
// failing immediately if any numeric index is missing.
func assembleOrderedChunks(outFileHandle *os.File, sortedChunkList []StoredChunk, targetRelPath string) error {
	for expectedSeqNum, storedBlockItem := range sortedChunkList {
		// Enforce contiguous indices to catch missing blocks before assembly.
		if storedBlockItem.Index != expectedSeqNum {
			return fmt.Errorf("missing chunk %d while reconstructing %s", expectedSeqNum, targetRelPath)
		}

		// Stream the cached block directly into the staged output handle.
		blockStreamReader, blockOpenErr := os.Open(storedBlockItem.FilePath)
		if blockOpenErr != nil {
			return fmt.Errorf("failed to open chunk %d: %w", storedBlockItem.Index, blockOpenErr)
		}
		_, blockCopyErr := io.Copy(outFileHandle, blockStreamReader)
		blockStreamReader.Close()

		if blockCopyErr != nil {
			return fmt.Errorf("failed to write chunk %d: %w", storedBlockItem.Index, blockCopyErr)
		}
		fmt.Println("RECONSTRUCTED CHUNK:", storedBlockItem.Index)
	}
	return nil
}

// verifyReconstructionDigest confirms that the staged output file matches the
// expected byte length and complete-file SHA-256 digest in metaSpecObj.
func verifyReconstructionDigest(stagedOutPath string, metaSpecObj *network.FileMetadata) error {
	stagedReadHandle, stageOpenErr := os.Open(stagedOutPath)
	if stageOpenErr != nil {
		return stageOpenErr
	}

	// Stream through SHA-256 while counting total bytes written to disk.
	wholeShaHasher := sha256.New()
	totalReadBytes, hashCopyErr := io.Copy(wholeShaHasher, stagedReadHandle)
	stageCloseErr := stagedReadHandle.Close()
	if hashCopyErr != nil {
		return hashCopyErr
	}
	if stageCloseErr != nil {
		return stageCloseErr
	}

	// Require both exact size and SHA-256 equality before promotion.
	if totalReadBytes != metaSpecObj.FileSize || hex.EncodeToString(wholeShaHasher.Sum(nil)) != metaSpecObj.FileHash {
		return fmt.Errorf("reconstructed file failed size or SHA-256 verification")
	}
	return nil
}

// replaceVerifiedFile renames stagedSourcePath over destTargetPath with short
// retries to tolerate transient Windows file-handle locks.
// Author: Rabindra Neupane
func replaceVerifiedFile(stagedSourcePath, destTargetPath string) error {
	var lastRenameErr error
	for attemptCounter := 0; attemptCounter < 5; attemptCounter++ {
		lastRenameErr = os.Rename(stagedSourcePath, destTargetPath)
		if lastRenameErr == nil {
			return nil
		}
		if attemptCounter < 4 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return lastRenameErr
}
