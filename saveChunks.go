// Author: Nisham Karki

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Rabindra Neupane
// saveChunks persists modified chunks into the local chunk store and prunes obsolete trailing blocks.
// Chunk storage implementation: Nisham Karki. Error propagation: Rabindra Neupane.
func (app *App) saveChunks(filePath string, chunks []Chunk) error {
	relativeKey := app.chunkStoreKey(filePath)
	chunkDir := filepath.Join(app.chunkStoragePath, relativeKey)
	if err := os.MkdirAll(chunkDir, 0755); err != nil {
		fmt.Println("Chunk folder creation error:", err)
		return err
	}

	for _, blk := range chunks {
		blockName := fmt.Sprintf("chunk_%d.chunk", blk.Index)
		blockPath := filepath.Join(chunkDir, blockName)

		if existingBytes, readErr := os.ReadFile(blockPath); readErr == nil {
			existingDigest := fmt.Sprintf("%x", sha256.Sum256(existingBytes))
			if existingDigest == blk.Hash {
				fmt.Println("CHUNK UNCHANGED: ", blockName)
				if app.chunkIndex != nil {
					app.chunkIndex.Add(blk.Hash, blockPath)
				}
				continue
			}
			fmt.Println("CHANGED/NEW CHUNK:", blockName)
		}

		if err := os.WriteFile(blockPath, blk.Data, 0644); err != nil {
			fmt.Println("Chunk saving error:", err)
			return err
		}
		if app.chunkIndex != nil {
			app.chunkIndex.Add(blk.Hash, blockPath)
		}
	}

	return app.pruneExcessChunks(chunkDir, len(chunks))
}

func (app *App) chunkStoreKey(filePath string) string {
	key := filepath.Base(filePath)
	if app.syncFolderPath == "" {
		return key
	}
	if rel, err := filepath.Rel(app.syncFolderPath, filePath); err == nil && rel != "." && !filepath.IsAbs(rel) {
		return rel
	}
	return key
}

func (app *App) pruneExcessChunks(chunkDir string, activeCount int) error {
	entries, err := os.ReadDir(chunkDir)
	if err != nil {
		fmt.Println("Chunk folder reading error:", err)
		return err
	}

	for idx := activeCount; idx < len(entries); idx++ {
		staleName := fmt.Sprintf("chunk_%d.chunk", idx)
		stalePath := filepath.Join(chunkDir, staleName)
		if err := os.Remove(stalePath); err != nil {
			fmt.Println("Old chunk removal error:", err)
			return err
		}
		if app.chunkIndex != nil {
			app.chunkIndex.RemovePath(stalePath)
		}
		fmt.Println("Removed old chunk:", staleName)
	}
	return nil
}
