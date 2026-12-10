package main

import "FileSyncWails/network"

// The workspace command names added by the upstream frontend share their
// implementations with the existing Wails methods. Both sets of bindings expose
// the same behavior and return values.

// ImportSelectedWorkspaceFiles prompts for files to copy into the workspace.
func (fileSyncApplication *App) ImportSelectedWorkspaceFiles() (*FileImportResult, error) {
	return fileSyncApplication.AddFiles()
}

// ImportSelectedWorkspaceFolder prompts for a folder to copy into the workspace.
func (fileSyncApplication *App) ImportSelectedWorkspaceFolder() (*FileImportResult, error) {
	return fileSyncApplication.AddFolder()
}

// CheckArchiveCopyIntegrity verifies the copies retained in the archive.
func (fileSyncApplication *App) CheckArchiveCopyIntegrity() (ArchiveCheckSummary, error) {
	return fileSyncApplication.CheckArchive()
}

// ChunkWorkspaceFileContents reads and hashes the blocks of a local file.
func (fileSyncApplication *App) ChunkWorkspaceFileContents(sourceFilePath string) ([]Chunk, error) {
	return fileSyncApplication.ChunkFile(sourceFilePath)
}

// ConfigureCoordinatorConnection applies the device role and pairing settings.
func (fileSyncApplication *App) ConfigureCoordinatorConnection(useCoordinatorRole bool, coordinatorNetworkAddress string, enteredPairingCode string) error {
	return fileSyncApplication.ConfigureCoordinator(useCoordinatorRole, coordinatorNetworkAddress, enteredPairingCode)
}

// DisconnectFromCoordinator pauses the connection while retaining registration.
func (fileSyncApplication *App) DisconnectFromCoordinator() error {
	return fileSyncApplication.DisconnectCoordinator()
}

// DiscoverSyncPeerDevices returns devices discovered on the local network.
func (fileSyncApplication *App) DiscoverSyncPeerDevices() []network.Device {
	return fileSyncApplication.DiscoverDevices()
}

// StartWorkspaceFileWatcher starts monitoring the supplied workspace folder.
func (fileSyncApplication *App) StartWorkspaceFileWatcher(syncFolderPath string) error {
	return fileSyncApplication.FileWatcher(syncFolderPath)
}

// GetOpenFileConflicts lists conflicts that still need resolution.
func (fileSyncApplication *App) GetOpenFileConflicts() ([]ConflictRecord, error) {
	return fileSyncApplication.GetConflicts()
}

// PullFileFromPeer retrieves a workspace file from the selected peer.
func (fileSyncApplication *App) PullFileFromPeer(targetPeerAddress, workspaceFileName string) (*SyncResult, error) {
	return fileSyncApplication.PullFile(targetPeerAddress, workspaceFileName)
}

// ReconnectToCoordinator resumes the connection using saved registration.
func (fileSyncApplication *App) ReconnectToCoordinator() error {
	return fileSyncApplication.ReconnectCoordinator()
}

// ReconstructStoredFileContents rebuilds and verifies a file from its chunks.
func (fileSyncApplication *App) ReconstructStoredFileContents(workspaceFileName string) error {
	return fileSyncApplication.ReconstructFile(workspaceFileName)
}

// ResolveFileVersionConflict applies the selected resolution to a saved conflict.
func (fileSyncApplication *App) ResolveFileVersionConflict(activeConflictID int64, selectedConflictResolution string) (ConflictResolution, error) {
	return fileSyncApplication.ResolveConflict(activeConflictID, selectedConflictResolution)
}

// SendWholeFileToPeer sends the full file for transfer benchmarking.
func (fileSyncApplication *App) SendWholeFileToPeer(targetPeerAddress, workspaceFileName string) (*SyncResult, error) {
	return fileSyncApplication.SendFile(targetPeerAddress, workspaceFileName)
}

// StopCoordinatorRegistry ends the active coordinator session on this device.
func (fileSyncApplication *App) StopCoordinatorRegistry() error {
	return fileSyncApplication.StopCoordinator()
}

// SyncFileWithPeer sends the chunks requested by the selected peer.
func (fileSyncApplication *App) SyncFileWithPeer(targetPeerAddress, workspaceFileName string) (*SyncResult, error) {
	return fileSyncApplication.SyncFile(targetPeerAddress, workspaceFileName)
}
