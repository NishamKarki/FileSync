// Wails-exported workspace method aliases forwarding to core App operations
// while preserving full Go-to-TypeScript binding compatibility.

package main

import "FileSyncWails/network"

// ImportSelectedWorkspaceFiles opens a file picker to import files into Synced Files.
func (syncAppHost *App) ImportSelectedWorkspaceFiles() (*FileImportResult, error) {
	return syncAppHost.AddFiles()
}

// ImportSelectedWorkspaceFolder opens a folder picker to import a directory tree.
func (syncAppHost *App) ImportSelectedWorkspaceFolder() (*FileImportResult, error) {
	return syncAppHost.AddFolder()
}

// CheckArchiveCopyIntegrity verifies SHA-256 digests of retained archive files.
func (syncAppHost *App) CheckArchiveCopyIntegrity() (ArchiveCheckSummary, error) {
	return syncAppHost.CheckArchive()
}

// ChunkWorkspaceFileContents splits and hashes localSourcePath into indexed blocks.
func (syncAppHost *App) ChunkWorkspaceFileContents(localSourcePath string) ([]Chunk, error) {
	return syncAppHost.ChunkFile(localSourcePath)
}

// ConfigureCoordinatorConnection applies role, address, and pairing credentials.
func (syncAppHost *App) ConfigureCoordinatorConnection(enableCoordRole bool, coordNetAddr string, pairingCodeInput string) error {
	return syncAppHost.ConfigureCoordinator(enableCoordRole, coordNetAddr, pairingCodeInput)
}

// DisconnectFromCoordinator pauses coordinator connectivity while keeping registration.
func (syncAppHost *App) DisconnectFromCoordinator() error {
	return syncAppHost.DisconnectCoordinator()
}

// DiscoverSyncPeerDevices returns peer devices currently visible on the LAN.
func (syncAppHost *App) DiscoverSyncPeerDevices() []network.Device {
	return syncAppHost.DiscoverDevices()
}

// StartWorkspaceFileWatcher begins monitoring syncRootFolder for file changes.
func (syncAppHost *App) StartWorkspaceFileWatcher(syncRootFolder string) error {
	return syncAppHost.FileWatcher(syncRootFolder)
}

// GetOpenFileConflicts lists unresolved three-way conflicts from SQLite.
func (syncAppHost *App) GetOpenFileConflicts() ([]ConflictRecord, error) {
	return syncAppHost.GetConflicts()
}

// PullFileFromPeer downloads targetRelPath from peerEndpointAddr.
func (syncAppHost *App) PullFileFromPeer(peerEndpointAddr, targetRelPath string) (*SyncResult, error) {
	return syncAppHost.PullFile(peerEndpointAddr, targetRelPath)
}

// ReconnectToCoordinator re-establishes the coordinator session from saved state.
func (syncAppHost *App) ReconnectToCoordinator() error {
	return syncAppHost.ReconnectCoordinator()
}

// ReconstructStoredFileContents rebuilds and verifies targetRelPath from chunks.
func (syncAppHost *App) ReconstructStoredFileContents(targetRelPath string) error {
	return syncAppHost.ReconstructFile(targetRelPath)
}

// ResolveFileVersionConflict applies chosenActionStr to conflict targetRowID.
func (syncAppHost *App) ResolveFileVersionConflict(targetRowID int64, chosenActionStr string) (ConflictResolution, error) {
	return syncAppHost.ResolveConflict(targetRowID, chosenActionStr)
}

// SendWholeFileToPeer transmits the entire file to peerEndpointAddr for benchmarking.
func (syncAppHost *App) SendWholeFileToPeer(peerEndpointAddr, targetRelPath string) (*SyncResult, error) {
	return syncAppHost.SendFile(peerEndpointAddr, targetRelPath)
}

// StopCoordinatorRegistry shuts down the local coordinator service.
func (syncAppHost *App) StopCoordinatorRegistry() error {
	return syncAppHost.StopCoordinator()
}

// SyncFileWithPeer pushes incremental chunks of targetRelPath to peerEndpointAddr.
func (syncAppHost *App) SyncFileWithPeer(peerEndpointAddr, targetRelPath string) (*SyncResult, error) {
	return syncAppHost.SyncFile(peerEndpointAddr, targetRelPath)
}
