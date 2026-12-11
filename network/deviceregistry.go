// Author: Rabindra Neupane
//
// The registry owns persisted device settings and the active coordinator or client role. Its HTTP
// handlers maintain registered devices and share current authorization state.

package network

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SavedClientProfile was implemented by Rabindra Neupane.
// DeviceSettings records this installation's persistent identity and coordinator choice.
type SavedClientProfile struct {
	SavedClientDeviceID           string `json:"deviceId"`
	SavedCoordinatorDeviceID      string `json:"coordinatorId,omitempty"`
	SavedCoordinatorCAFingerprint string `json:"caFingerprint,omitempty"`
	SavedCoordinatorAddress       string `json:"coordinatorAddress"`
}

// DeviceSettings records the complete persistent configuration for this FileSync installation,
// including its registration identity, role, coordinator trust information, display preferences,
// and saved client profile.
type DeviceSettings struct {
	DeviceRegistrationKey        string              `json:"registrationKey"`
	InstallationDeviceID         string              `json:"deviceId"`
	RegisteredCoordinatorID      string              `json:"coordinatorId,omitempty"`
	CoordinatorCAFingerprint     string              `json:"caFingerprint,omitempty"`
	IsCoordinatorDevice          bool                `json:"coordinator"`
	ConfiguredCoordinatorAddress string              `json:"coordinatorAddress"`
	CustomDeviceName             string              `json:"customName,omitempty"`
	HiddenFromDiscovery          bool                `json:"hiddenFromDiscovery,omitempty"`
	PairingWindowMinutes         int                 `json:"pairingMinutes,omitempty"`
	SavedClientProfile           *SavedClientProfile `json:"savedClient,omitempty"`
}

// RegistrationStatus was implemented by Rabindra Neupane.
// RegistrationStatus exposes public registry state without the private key.
type RegistrationStatus struct {
	LocalDeviceID                string `json:"deviceId"`
	LocalDeviceName              string `json:"deviceName"`
	LocalDeviceAddress           string `json:"localAddress"`
	IsCoordinatorDevice          bool   `json:"coordinator"`
	ConfiguredCoordinatorAddress string `json:"coordinatorAddress"`
	IsRegistrationConfigured     bool   `json:"configured"`
	IsDeviceRegistered           bool   `json:"registered"`
	CurrentRegistrationState     string `json:"state"`
	RetryInSeconds               int    `json:"retryInSeconds"`
	PairingAttemptsRemaining     int    `json:"pairingAttemptsRemaining"`
	PairingBlockedUntil          string `json:"pairingBlockedUntil,omitempty"`
	LastRegistrationError        string `json:"lastError"`
	IsCoordinatorDiscoverable    bool   `json:"discoverable"`
	PairingWindowMinutes         int    `json:"pairingMinutes"`
}

// RegistrationState was implemented by Rabindra Neupane.
// RegistrationState represents one clear step in the coordinator connection lifecycle.
type RegistrationState string

const (
	// Show that no coordinator has been configured on this device.
	RegistrationNotConfigured RegistrationState = "not-configured"
	// Ask the user for a pairing code before registration can proceed.
	RegistrationPairingNeeded RegistrationState = "pairing-required"
	// Show that registration is currently in progress.
	DeviceRegistrationInProgress RegistrationState = "registering"
	// Flag the device as registered after the coordinator accepts it.
	DeviceRegistrationConfirmed RegistrationState = "registered"
	// Show that an existing registration is attempting to reconnect.
	DeviceRegistrationReconnecting RegistrationState = "reconnecting"
	// Show that the coordinator revoked this device's registration.
	DeviceRegistrationRevoked RegistrationState = "revoked"
	// Show that the client intentionally disconnected while keeping saved registration data.
	DeviceRegistrationDisconnected RegistrationState = "disconnected"
	// Show that automatic reconnection failed after max retries and awaits manual Reconnect.
	RegistrationReconnectFailed RegistrationState = "reconnect-failed"
)

// Coordinator error codes give the client stable machine-readable states for
// pairing, authentication, revocation, connectivity, and trust failures.
const (
	// Tell the client a pairing code is required.
	coordinatorErrorPairingRequired = "PAIRING_REQUIRED"
	// Tell the client the submitted code was not accepted.
	coordinatorErrorPairingInvalid = "PAIRING_INVALID"
	// Tell the client its pairing attempts are temporarily blocked.
	coordinatorErrorPairingBlocked = "PAIRING_BLOCKED"
	// Tell the client the coordinator has revoked its registration.
	coordinatorErrorDeviceRevoked = "DEVICE_REVOKED"
	// Report a request that failed device authentication.
	coordinatorErrorAuthentication = "AUTHENTICATION_FAILED"
	// Report an unreachable or unresponsive coordinator.
	coordinatorErrorUnavailable = "COORDINATOR_UNAVAILABLE"
	// Ask the user to review trust when the coordinator identity changes.
	coordinatorErrorIdentityChanged = "COORDINATOR_IDENTITY_CHANGED"
)

// coordinatorError and its recovery metadata were implemented by Rabindra Neupane.
// coordinatorError gives clients a stable recovery code instead of fragile error text.
type coordinatorError struct {
	CoordinatorErrorCode     string `json:"code"`
	CoordinatorErrorMessage  string `json:"message"`
	RemainingPairingAttempts int    `json:"attemptsRemaining,omitempty"`
	NextPairingTime          string `json:"retryAt,omitempty"`
	ResponseStatusCode       int    `json:"-"`
}

// This coordinator error helper was implemented by Rabindra Neupane.
// Error reports the readable coordinator failure message.
func (reportedFailureDetails *coordinatorError) Error() string {
	// Return the user-facing explanation for the coordinator error.
	return reportedFailureDetails.CoordinatorErrorMessage
}

// This coordinator error response helper was implemented by Rabindra Neupane.
// writeCoordinatorError transmits a bounded JSON error that clients can classify safely.
func writeCoordinatorError(httpResponseWriter http.ResponseWriter, reportedFailureDetails *coordinatorError) {
	// Transmit the coordinator error details as JSON with the matching HTTP status.
	httpResponseWriter.Header().Set("Content-Type", "application/json")
	httpResponseWriter.WriteHeader(reportedFailureDetails.ResponseStatusCode)
	_ = json.NewEncoder(httpResponseWriter).Encode(reportedFailureDetails)
}

// The private coordinator registration request model was implemented by Rabindra Neupane.
// registrationRequest is the private registration message exchanged with the
// coordinator. The registration key identifies one FileSync installation.
type registrationRequest struct {
	DeviceRegistrationKey     string `json:"registrationKey,omitempty"`
	RequestingDeviceID        string `json:"deviceId"`
	RequestingDeviceName      string `json:"name"`
	RequestingServerPort      int    `json:"port"`
	SubmittedPairingCode      string `json:"pairingCode,omitempty"`
	PeerCertificateRequestPEM string `json:"csrPem,omitempty"`
}

// registrationResponse reports the assigned device identity together with coordinator CA
// information, an optional signed peer certificate, and the latest authorization/revocation
// snapshot.
type registrationResponse struct {
	Device
	CACertPEM                string   `json:"caCertPem,omitempty"`
	CoordinatorCAFingerprint string   `json:"caFingerprint,omitempty"`
	PeerCertPEM              string   `json:"peerCertPem,omitempty"`
	AuthorizedDeviceIDs      []string `json:"authorizedDeviceIds,omitempty"`
	RevokedDeviceIDs         []string `json:"revokedDeviceIds,omitempty"`
}

// revocationNotice holds the coordinator's latest authorization state to already connected peers
// after a device is revoked.
type revocationNotice struct {
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds"`
}

// DeviceRegistry and its coordinator/device state management were implemented by Rabindra Neupane.
// DeviceRegistry owns persistent identity, coordinator settings, heartbeat
// state, registered-device queries, mTLS credentials, and chunk-location tracking.
type DeviceRegistry struct {
	chunkLocationStore           ChunkLocationStore
	cachedChunkFileIndex         *ChunkFileIndex
	registryStateMutex           sync.Mutex
	registryTLSMutex             sync.RWMutex
	coordinatorMetadataDatabase  *sql.DB
	currentDeviceSettings        DeviceSettings
	securityConfigDirectory      string
	deviceSettingsFilePath       string
	localDeviceName              string
	localServerPort              int
	localDeviceAddress           string
	isDeviceRegistered           bool
	currentRegistrationState     RegistrationState
	lastRegistrationError        string
	registrationRetryDelay       time.Duration
	nextRegistrationAttempt      time.Time
	settingsRevisionNumber       uint64
	isRegistryServiceStarted     int64
	registryServiceContext       context.Context
	cancelRegistryService        context.CancelFunc
	registryWakeSignal           chan struct{}
	registryCompletionSignal     chan struct{}
	pendingPairingCode           string
	pairingRetryPaused           bool
	consecutiveReconnectFailures int
	pairingAttemptsRemaining     int
	pairingBlockedUntil          time.Time
	activePairingCode            string
	activePairingUntil           time.Time
	usedRequestNonces            map[string]time.Time
	pairingAttemptsByAddress     map[string]pairingAttempt
	authorizedPeerDevices        map[string]bool
	revokedPeerDevices           map[string]bool
	coordinatorCACertificate     *x509.Certificate
	coordinatorCAPrivateKey      *ecdsa.PrivateKey
	caCertPEM                    string
	coordinatorCAFingerprint     string
	coordinatorTrustPool         *x509.CertPool
	localPeerPrivateKey          *ecdsa.PrivateKey
	localPeerTLSCertificate      *x509.Certificate
	peerTLSCert                  tls.Certificate
	bootstrapTLSCertificate      tls.Certificate
	peerTransferHTTPClient       *http.Client
	coordinatorRequestClient     *http.Client
	chunkRetrievalClient         *http.Client
}

// This secure device-token generator was implemented by Rabindra Neupane.
// newDeviceToken sets up a random lowercase identifier used for registration keys and
// coordinator-assigned device IDs.
func newDeviceToken() (string, error) {
	// Read secure random bytes for a registration key or device ID.
	var generatedDeviceToken [16]byte
	if _, tokenGenerationError := rand.Read(generatedDeviceToken[:]); tokenGenerationError != nil {
		return "", tokenGenerationError
	}
	return hex.EncodeToString(generatedDeviceToken[:]), nil
}

// Device registry startup and configuration loading were implemented by Rabindra Neupane.
// OpenDeviceRegistry retains keys and certificates in the user's private OS config directory and
// starts registration.
func OpenDeviceRegistry(parentApplicationContext context.Context, syncMetadataDatabase *sql.DB, _ string, peerServerPort int) (*DeviceRegistry, error) {
	// Determine the standard configuration directory before opening the registry.
	applicationConfigDirectory, configDirectoryError := defaultSecurityConfigDir()
	if configDirectoryError != nil {
		return nil, configDirectoryError
	}
	return OpenDeviceRegistryWithConfigDir(parentApplicationContext, syncMetadataDatabase, applicationConfigDirectory, peerServerPort)
}

// This configurable registry initialization path was implemented by Rabindra Neupane.
// OpenDeviceRegistryWithConfigDir initializes DeviceRegistry with credentials stored inside configDirectory.
func OpenDeviceRegistryWithConfigDir(parentApplicationContext context.Context, syncMetadataDatabase *sql.DB, applicationConfigDirectory string, peerServerPort int) (*DeviceRegistry, error) {
	if directoryCreationError := os.MkdirAll(applicationConfigDirectory, 0700); directoryCreationError != nil {
		return nil, fmt.Errorf("create config directory: %w", directoryCreationError)
	}
	_ = os.Chmod(applicationConfigDirectory, 0700)

	// Load any saved identity and decrypt the local registration key.
	deviceSettingsPath := filepath.Join(applicationConfigDirectory, deviceSettingsFileName)
	persistedDeviceSettings := DeviceSettings{}
	encodedDeviceSettings, settingsReadingError := os.ReadFile(deviceSettingsPath)
	if settingsReadingError == nil {
		// Read the saved device identity and role before starting the registry.
		if settingsDecodingError := json.Unmarshal(encodedDeviceSettings, &persistedDeviceSettings); settingsDecodingError != nil {
			return nil, fmt.Errorf("read device settings: %w", settingsDecodingError)
		}
		if persistedDeviceSettings.DeviceRegistrationKey != "" {
			unprotectedKeyBytes, secretDecryptionError := unprotectLocalSecret([]byte(persistedDeviceSettings.DeviceRegistrationKey))
			if secretDecryptionError != nil {
				return nil, fmt.Errorf("unprotect registration key in %s: %w", deviceSettingsPath, secretDecryptionError)
			}
			persistedDeviceSettings.DeviceRegistrationKey = string(unprotectedKeyBytes)
		}
	} else if !os.IsNotExist(settingsReadingError) {
		return nil, settingsReadingError
	}

	// Set up a registration key for a new FileSync installation.
	if persistedDeviceSettings.DeviceRegistrationKey == "" {
		var tokenGenerationError error
		persistedDeviceSettings.DeviceRegistrationKey, tokenGenerationError = newDeviceToken()
		if tokenGenerationError != nil {
			return nil, tokenGenerationError
		}
	}

	// Decode and validate the saved registration key.
	decodedPrivateKey, registrationKeyDecodingError := hex.DecodeString(persistedDeviceSettings.DeviceRegistrationKey)
	if registrationKeyDecodingError != nil || len(decodedPrivateKey) != 16 {
		return nil, fmt.Errorf("invalid device registration key in %s", deviceSettingsPath)
	}

	// Check a saved remote coordinator address before using it.
	if persistedDeviceSettings.ConfiguredCoordinatorAddress != "" {
		if addressValidationError := validateCoordinatorAddress(persistedDeviceSettings.ConfiguredCoordinatorAddress); addressValidationError != nil {
			return nil, addressValidationError
		}
	}

	// Read the computer name shown to other registered devices.
	registeredDeviceName, deviceHostnameReadingError := os.Hostname()
	if deviceHostnameReadingError != nil {
		return nil, deviceHostnameReadingError
	}

	// Prefer the saved custom name when it contains non-whitespace text.
	if customDeviceName := strings.TrimSpace(persistedDeviceSettings.CustomDeviceName); customDeviceName != "" {
		registeredDeviceName = customDeviceName
	}

	// Resolve the local listener address even when the device has no coordinator.
	var localListenerAddress string
	if localDeviceIP, addressLookupError := GetLocalIP(); addressLookupError == nil {
		localListenerAddress = net.JoinHostPort(localDeviceIP, strconv.Itoa(peerServerPort))
	}

	// Set up a cancellable context for the background registration service.
	backgroundServiceContext, cancelServiceContext := context.WithCancel(parentApplicationContext)

	// Set up the registry with its saved identity and runtime channels.
	initialRegistrationState := RegistrationNotConfigured
	if persistedDeviceSettings.IsCoordinatorDevice || persistedDeviceSettings.ConfiguredCoordinatorAddress != "" {
		initialRegistrationState = DeviceRegistrationInProgress
	}

	if !persistedDeviceSettings.IsCoordinatorDevice && persistedDeviceSettings.ConfiguredCoordinatorAddress != "" && persistedDeviceSettings.InstallationDeviceID == "" {
		initialRegistrationState = RegistrationPairingNeeded
	}

	// Open persistent chunk-location storage and revocation table before accepting registry requests.
	chunkLocationStore, chunkLocationStoreOpeningError := newSQLiteChunkLocationStore(syncMetadataDatabase)
	if chunkLocationStoreOpeningError != nil {
		cancelServiceContext()
		return nil, chunkLocationStoreOpeningError
	}

	if _, revokedTableError := syncMetadataDatabase.Exec(`CREATE TABLE IF NOT EXISTS revoked_devices (
		device_id TEXT PRIMARY KEY,
		revoked_at INTEGER NOT NULL
	)`); revokedTableError != nil {
		cancelServiceContext()
		return nil, fmt.Errorf("create revoked devices table: %w", revokedTableError)
	}

	localDeviceRegistry := &DeviceRegistry{
		chunkLocationStore:          chunkLocationStore,
		coordinatorMetadataDatabase: syncMetadataDatabase,
		currentDeviceSettings:       persistedDeviceSettings,
		securityConfigDirectory:     applicationConfigDirectory,
		deviceSettingsFilePath:      deviceSettingsPath,
		localDeviceName:             registeredDeviceName,
		localServerPort:             peerServerPort,
		localDeviceAddress:          localListenerAddress,
		isRegistryServiceStarted:    time.Now().UnixNano(),
		registryServiceContext:      backgroundServiceContext,
		cancelRegistryService:       cancelServiceContext,
		registryWakeSignal:          make(chan struct{}, 1),
		registryCompletionSignal:    make(chan struct{}),
		usedRequestNonces:           make(map[string]time.Time),
		pairingAttemptsByAddress:    make(map[string]pairingAttempt),
		authorizedPeerDevices:       make(map[string]bool),
		revokedPeerDevices:          make(map[string]bool),
		currentRegistrationState:    initialRegistrationState,
		registrationRetryDelay:      5 * time.Second,
		pairingRetryPaused:          initialRegistrationState == RegistrationPairingNeeded,
		pairingAttemptsRemaining:    5,
	}

	if tlsInitError := localDeviceRegistry.initTLSState(); tlsInitError != nil {
		cancelServiceContext()
		return nil, fmt.Errorf("initialize mTLS credentials: %w", tlsInitError)
	}

	// Store the complete settings so a new key survives future restarts.
	if settingsSavingError := localDeviceRegistry.saveSettingsLocked(persistedDeviceSettings); settingsSavingError != nil {
		cancelServiceContext()
		return nil, settingsSavingError
	}

	// Begin registration and heartbeat work in the background.
	go localDeviceRegistry.runDeviceRegistryService()

	// Return the ready registry to the application.
	return localDeviceRegistry, nil
}

// SetChunkFileIndex associates the registry with the application's accepted chunk index.
func (localDeviceRegistry *DeviceRegistry) SetChunkFileIndex(currentItemIndex *ChunkFileIndex) {
	// Inspect that the registry exists before replacing its chunk index.
	if localDeviceRegistry == nil {
		return
	}

	localDeviceRegistry.registryStateMutex.Lock()
	localDeviceRegistry.cachedChunkFileIndex = currentItemIndex
	localDeviceRegistry.registryStateMutex.Unlock()
}

// ChunkFileIndex reports the configured chunk file index, if any.
func (localDeviceRegistry *DeviceRegistry) ChunkFileIndex() *ChunkFileIndex {
	// Return no chunk index when the registry is unavailable.
	if localDeviceRegistry == nil {
		return nil
	}

	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	return localDeviceRegistry.cachedChunkFileIndex
}

// Persistent device-settings storage was implemented by Rabindra Neupane.
// saveSettingsLocked safeguards the local registration key, writes the settings through a
// temporary file, and atomically replaces the persistent settings file.
func (localDeviceRegistry *DeviceRegistry) saveSettingsLocked(currentDeviceSettings DeviceSettings) error {
	persistedSettingsCopy := currentDeviceSettings
	if persistedSettingsCopy.DeviceRegistrationKey != "" {
		encryptedSecretBytes, currentOperationError := protectLocalSecret([]byte(persistedSettingsCopy.DeviceRegistrationKey))
		if currentOperationError != nil {
			return fmt.Errorf("protect registration key: %w", currentOperationError)
		}
		persistedSettingsCopy.DeviceRegistrationKey = string(encryptedSecretBytes)
	}

	encodedOutputBytes, currentOperationError := json.MarshalIndent(persistedSettingsCopy, "", "  ")
	if currentOperationError != nil {
		return currentOperationError
	}

	if directoryCreationError := os.MkdirAll(filepath.Dir(localDeviceRegistry.deviceSettingsFilePath), 0700); directoryCreationError != nil {
		return directoryCreationError
	}

	temporaryFileHandle, currentOperationError := os.CreateTemp(filepath.Dir(localDeviceRegistry.deviceSettingsFilePath), ".filesync-device-*.tmp")
	if currentOperationError != nil {
		return currentOperationError
	}

	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(temporaryFileHandle.Name())
	if filePermissionError := temporaryFileHandle.Chmod(0600); filePermissionError != nil {
		temporaryFileHandle.Close()
		return filePermissionError
	}

	_, outputWriteError := temporaryFileHandle.Write(encodedOutputBytes)
	fileCloseError := temporaryFileHandle.Close()
	if outputWriteError != nil {
		return outputWriteError
	}

	if fileCloseError != nil {
		return fileCloseError
	}

	// Check the rename before proceeding so the caller can react if the destination was never
	// installed.
	if fileRenameError := os.Rename(temporaryFileHandle.Name(), localDeviceRegistry.deviceSettingsFilePath); fileRenameError != nil {
		return fileRenameError
	}

	_ = os.Chmod(localDeviceRegistry.deviceSettingsFilePath, 0600)
	return nil
}

// Coordinator-address validation was implemented by Rabindra Neupane.
// validateCoordinatorAddress ensures the coordinator endpoint is a valid host:port string.
func validateCoordinatorAddress(requestedNetworkAddress string) error {
	targetNetworkHost, serverPortText, networkAddressParsingError := net.SplitHostPort(requestedNetworkAddress)
	if networkAddressParsingError != nil || targetNetworkHost == "" || strings.ContainsAny(targetNetworkHost, "/\\?#@ \t\r\n") {
		return fmt.Errorf("enter a coordinator address as IP:port, for example 192.168.1.10:8080")
	}

	serverListenPort, networkAddressParsingError := strconv.Atoi(serverPortText)
	if networkAddressParsingError != nil || serverListenPort < 1 || serverListenPort > 65535 {
		return fmt.Errorf("invalid coordinator port")
	}

	return nil
}

// Coordinator/client role configuration was implemented by Rabindra Neupane.
// ConfigureDeviceRegistryRole transitions the node between coordinator and client modes or updates its coordinator address.
func (localDeviceRegistry *DeviceRegistry) ConfigureDeviceRegistryRole(isCoordinatorRole bool, targetCoordinatorAddress string, devicePairingCode string) error {
	targetCoordinatorAddress = strings.TrimSpace(targetCoordinatorAddress)
	devicePairingCode = strings.TrimSpace(devicePairingCode)

	if isCoordinatorRole {
		targetCoordinatorAddress = ""
	} else if targetCoordinatorAddress != "" {
		if currentOperationError := validateCoordinatorAddress(targetCoordinatorAddress); currentOperationError != nil {
			return currentOperationError
		}
	}

	if !isCoordinatorRole && devicePairingCode != "" {
		if targetCoordinatorAddress == "" {
			return fmt.Errorf("enter a coordinator address before using a pairing code")
		}
		if len(devicePairingCode) != 6 || strings.Trim(devicePairingCode, "0123456789") != "" {
			return fmt.Errorf("pairing code must contain six digits")
		}
	}

	// Lock the registry while changing and saving its configuration.
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	if isCoordinatorRole && !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice && (localDeviceRegistry.isDeviceRegistered || localDeviceRegistry.currentRegistrationState == DeviceRegistrationConfirmed) {
		return fmt.Errorf("disconnect or forget the current coordinator before switching to Coordinator mode")
	}

	if !isCoordinatorRole && localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	// Duplicate the current settings before applying the requested changes.
	nextDeviceSettings := localDeviceRegistry.currentDeviceSettings
	roleOrCoordinatorChanged := isCoordinatorRole != nextDeviceSettings.IsCoordinatorDevice || targetCoordinatorAddress != nextDeviceSettings.ConfiguredCoordinatorAddress

	// Preserve paired client credentials when switching to Coordinator so returning to Client doesn't require re-pairing.
	if isCoordinatorRole && !nextDeviceSettings.IsCoordinatorDevice && nextDeviceSettings.ConfiguredCoordinatorAddress != "" && nextDeviceSettings.InstallationDeviceID != "" {
		nextDeviceSettings.SavedClientProfile = &SavedClientProfile{
			SavedClientDeviceID:           nextDeviceSettings.InstallationDeviceID,
			SavedCoordinatorDeviceID:      nextDeviceSettings.RegisteredCoordinatorID,
			SavedCoordinatorCAFingerprint: nextDeviceSettings.CoordinatorCAFingerprint,
			SavedCoordinatorAddress:       nextDeviceSettings.ConfiguredCoordinatorAddress,
		}
		localDeviceRegistry.backupClientTLSMaterial()
	}

	// Clear the assigned ID when switching to a different coordinator.
	if roleOrCoordinatorChanged {
		nextDeviceSettings.InstallationDeviceID = ""
		nextDeviceSettings.RegisteredCoordinatorID = ""
		nextDeviceSettings.CoordinatorCAFingerprint = ""
		localDeviceRegistry.clearPeerTLSMaterial()
		localDeviceRegistry.authorizedPeerDevices = make(map[string]bool)
		localDeviceRegistry.revokedPeerDevices = make(map[string]bool)
	}

	// Record the selected role and coordinator address in the copied settings.
	nextDeviceSettings.IsCoordinatorDevice, nextDeviceSettings.ConfiguredCoordinatorAddress = isCoordinatorRole, targetCoordinatorAddress

	// Close every coordinator-only pairing window immediately when changing to Client.
	if !isCoordinatorRole {
		localDeviceRegistry.activePairingCode = ""
		localDeviceRegistry.activePairingUntil = time.Time{}
		localDeviceRegistry.pairingAttemptsByAddress = make(map[string]pairingAttempt)
	}

	// Store the updated settings before exposing them to the running service.
	if settingsSavingError := localDeviceRegistry.saveSettingsLocked(nextDeviceSettings); settingsSavingError != nil {
		return settingsSavingError
	}

	// Reset registration state so the background service registers again.
	previousRegistrationState := localDeviceRegistry.currentRegistrationState
	localDeviceRegistry.currentDeviceSettings = nextDeviceSettings

	// Load or create the credentials needed to serve as coordinator.
	if isCoordinatorRole {
		if coordinatorPKIError := localDeviceRegistry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
			return coordinatorPKIError
		}
	}

	localDeviceRegistry.pendingPairingCode = devicePairingCode
	localDeviceRegistry.pairingRetryPaused = false
	localDeviceRegistry.pairingAttemptsRemaining = 5
	localDeviceRegistry.pairingBlockedUntil = time.Time{}
	localDeviceRegistry.settingsRevisionNumber++
	localDeviceRegistry.isDeviceRegistered = false
	localDeviceRegistry.currentRegistrationState = DeviceRegistrationInProgress
	localDeviceRegistry.lastRegistrationError = "Registering..."

	// Leave an address-less client inactive until the user selects a coordinator.
	if !isCoordinatorRole && targetCoordinatorAddress == "" {
		localDeviceRegistry.currentRegistrationState = RegistrationNotConfigured
		localDeviceRegistry.pairingRetryPaused = false
		localDeviceRegistry.lastRegistrationError = "Choose a coordinator to connect"
	} else if !isCoordinatorRole && devicePairingCode == "" && (nextDeviceSettings.InstallationDeviceID == "" || previousRegistrationState == DeviceRegistrationRevoked) {
		localDeviceRegistry.currentRegistrationState = RegistrationPairingNeeded
		localDeviceRegistry.pairingRetryPaused = true
		localDeviceRegistry.lastRegistrationError = "A pairing code is required"
	}

	localDeviceRegistry.registrationRetryDelay = 5 * time.Second
	localDeviceRegistry.nextRegistrationAttempt = time.Time{}
	localDeviceRegistry.consecutiveReconnectFailures = 0

	// Wake the background service without blocking if it is already awake.
	select {
	case localDeviceRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	// Return after the new configuration is saved and queued.
	return nil
}

// DisconnectRegistryFromCoordinator pauses client registration and heartbeats without erasing saved certificates or the stored device ID.
// DisconnectRegistryFromCoordinator pauses coordinator communication for a client while preserving
// its saved identity and certificates so it can reconnect without re-pairing.
func (localDeviceRegistry *DeviceRegistry) DisconnectRegistryFromCoordinator() error {
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	if localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return fmt.Errorf("disconnect is only available in client mode")
	}

	if localDeviceRegistry.currentDeviceSettings.ConfiguredCoordinatorAddress == "" && localDeviceRegistry.currentDeviceSettings.InstallationDeviceID == "" {
		return fmt.Errorf("not connected to a coordinator")
	}

	localDeviceRegistry.pairingRetryPaused = true
	localDeviceRegistry.isDeviceRegistered = false
	localDeviceRegistry.currentRegistrationState = DeviceRegistrationDisconnected
	localDeviceRegistry.lastRegistrationError = "Disconnected from coordinator"
	localDeviceRegistry.settingsRevisionNumber++
	select {
	case localDeviceRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	return nil
}

// RestoreClientOrReset switches back to Client mode and restores any saved Client pairing
// credentials as Disconnected so the user can reconnect without re-entering a pairing code.
// RestoreClientOrReset restores a stored earlier client identity when valid TLS material is still
// available; otherwise it falls back to a clean client state.
func (localDeviceRegistry *DeviceRegistry) RestoreClientOrReset() error {
	localDeviceRegistry.registryStateMutex.Lock()
	if localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		localDeviceRegistry.registryStateMutex.Unlock()
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice && localDeviceRegistry.currentDeviceSettings.ConfiguredCoordinatorAddress != "" && localDeviceRegistry.currentDeviceSettings.InstallationDeviceID != "" {
		localDeviceRegistry.registryStateMutex.Unlock()
		return nil
	}

	wasArchiveSaved := localDeviceRegistry.currentDeviceSettings.SavedClientProfile
	if wasArchiveSaved == nil || wasArchiveSaved.SavedCoordinatorAddress == "" || wasArchiveSaved.SavedClientDeviceID == "" {
		localDeviceRegistry.registryStateMutex.Unlock()
		return localDeviceRegistry.ConfigureDeviceRegistryRole(false, "", "")
	}

	if !localDeviceRegistry.restoreClientTLSMaterial(wasArchiveSaved.SavedClientDeviceID, wasArchiveSaved.SavedCoordinatorCAFingerprint) {
		nextDeviceSettings := localDeviceRegistry.currentDeviceSettings
		nextDeviceSettings.SavedClientProfile = nil
		_ = localDeviceRegistry.saveSettingsLocked(nextDeviceSettings)
		localDeviceRegistry.currentDeviceSettings = nextDeviceSettings
		localDeviceRegistry.clearSavedClientTLSMaterial()
		localDeviceRegistry.registryStateMutex.Unlock()
		return localDeviceRegistry.ConfigureDeviceRegistryRole(false, "", "")
	}

	nextDeviceSettings := localDeviceRegistry.currentDeviceSettings
	nextDeviceSettings.IsCoordinatorDevice = false
	nextDeviceSettings.ConfiguredCoordinatorAddress = wasArchiveSaved.SavedCoordinatorAddress
	nextDeviceSettings.InstallationDeviceID = wasArchiveSaved.SavedClientDeviceID
	nextDeviceSettings.RegisteredCoordinatorID = wasArchiveSaved.SavedCoordinatorDeviceID
	nextDeviceSettings.CoordinatorCAFingerprint = wasArchiveSaved.SavedCoordinatorCAFingerprint
	localDeviceRegistry.activePairingCode = ""
	localDeviceRegistry.activePairingUntil = time.Time{}
	localDeviceRegistry.pairingAttemptsByAddress = make(map[string]pairingAttempt)
	if currentOperationError := localDeviceRegistry.saveSettingsLocked(nextDeviceSettings); currentOperationError != nil {
		localDeviceRegistry.registryStateMutex.Unlock()
		return currentOperationError
	}

	localDeviceRegistry.currentDeviceSettings = nextDeviceSettings
	localDeviceRegistry.pendingPairingCode = ""
	localDeviceRegistry.pairingRetryPaused = true
	localDeviceRegistry.consecutiveReconnectFailures = 0
	localDeviceRegistry.isDeviceRegistered = false
	localDeviceRegistry.currentRegistrationState = DeviceRegistrationDisconnected
	localDeviceRegistry.lastRegistrationError = "Disconnected from coordinator"
	localDeviceRegistry.settingsRevisionNumber++
	select {
	case localDeviceRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	localDeviceRegistry.registryStateMutex.Unlock()
	return nil
}

// ForgetClientRegistration clears both active and backed-up client registration data.
// ForgetClientRegistration removes both the active client configuration and
// any backed-up client identity/TLS material before resetting client mode.
func (localDeviceRegistry *DeviceRegistry) ForgetClientRegistration() error {
	localDeviceRegistry.registryStateMutex.Lock()
	nextDeviceSettings := localDeviceRegistry.currentDeviceSettings
	nextDeviceSettings.SavedClientProfile = nil
	_ = localDeviceRegistry.saveSettingsLocked(nextDeviceSettings)
	localDeviceRegistry.currentDeviceSettings = nextDeviceSettings
	localDeviceRegistry.clearSavedClientTLSMaterial()
	localDeviceRegistry.registryStateMutex.Unlock()
	return localDeviceRegistry.ConfigureDeviceRegistryRole(false, "", "")
}

// StopCoordinatorRegistry ends the active coordinator session and returns the node to an unstarted state.
// StopCoordinatorRegistry ends coordinator mode, clears temporary pairing state, and
// returns the registry to an unconfigured state without changing unrelated settings.
func (localDeviceRegistry *DeviceRegistry) StopCoordinatorRegistry() error {
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return fmt.Errorf("coordinator mode is not currently active")
	}

	nextDeviceSettings := localDeviceRegistry.currentDeviceSettings
	nextDeviceSettings.IsCoordinatorDevice = false
	nextDeviceSettings.ConfiguredCoordinatorAddress = ""
	if currentOperationError := localDeviceRegistry.saveSettingsLocked(nextDeviceSettings); currentOperationError != nil {
		return currentOperationError
	}

	localDeviceRegistry.currentDeviceSettings = nextDeviceSettings
	localDeviceRegistry.activePairingCode = ""
	localDeviceRegistry.activePairingUntil = time.Time{}
	localDeviceRegistry.pairingAttemptsByAddress = make(map[string]pairingAttempt)
	localDeviceRegistry.pendingPairingCode = ""
	localDeviceRegistry.pairingRetryPaused = false
	localDeviceRegistry.isDeviceRegistered = false
	localDeviceRegistry.currentRegistrationState = RegistrationNotConfigured
	localDeviceRegistry.lastRegistrationError = "Coordinator session ended"
	localDeviceRegistry.settingsRevisionNumber++
	select {
	case localDeviceRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	return nil
}

// This public registry status snapshot was implemented by Rabindra Neupane.
// GetDeviceRegistrationState reports a thread-safe public snapshot without exposing the private registration key.
func (localDeviceRegistry *DeviceRegistry) GetDeviceRegistrationState() RegistrationStatus {
	// Lock settings while creating a consistent public snapshot.
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	targetCoordinatorAddress := localDeviceRegistry.currentDeviceSettings.ConfiguredCoordinatorAddress

	// Show this device's address when it is acting as coordinator.
	if localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		targetCoordinatorAddress = localDeviceRegistry.localDeviceAddress
	}

	// Return a public copy without the private registration key.
	retryInSeconds := 0
	if localDeviceRegistry.nextRegistrationAttempt.After(time.Now()) {
		retryInSeconds = int(time.Until(localDeviceRegistry.nextRegistrationAttempt).Round(time.Second) / time.Second)
		if retryInSeconds < 1 {
			retryInSeconds = 1
		}
	}

	pairingBlockedUntil := ""
	if localDeviceRegistry.pairingBlockedUntil.After(time.Now()) {
		pairingBlockedUntil = localDeviceRegistry.pairingBlockedUntil.UTC().Format(time.RFC3339)
	}

	pairingWindowMinutes := localDeviceRegistry.currentDeviceSettings.PairingWindowMinutes
	if pairingWindowMinutes != 1 && pairingWindowMinutes != 2 && pairingWindowMinutes != 5 {
		pairingWindowMinutes = 2
	}

	return RegistrationStatus{LocalDeviceID: localDeviceRegistry.currentDeviceSettings.InstallationDeviceID, LocalDeviceName: localDeviceRegistry.localDeviceName, LocalDeviceAddress: localDeviceRegistry.localDeviceAddress, IsCoordinatorDevice: localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice, ConfiguredCoordinatorAddress: targetCoordinatorAddress, IsRegistrationConfigured: localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice || targetCoordinatorAddress != "", IsDeviceRegistered: localDeviceRegistry.isDeviceRegistered, CurrentRegistrationState: string(localDeviceRegistry.currentRegistrationState), RetryInSeconds: retryInSeconds, PairingAttemptsRemaining: localDeviceRegistry.pairingAttemptsRemaining, PairingBlockedUntil: pairingBlockedUntil, LastRegistrationError: localDeviceRegistry.lastRegistrationError, IsCoordinatorDiscoverable: !localDeviceRegistry.currentDeviceSettings.HiddenFromDiscovery, PairingWindowMinutes: pairingWindowMinutes}
}

// SetCoordinatorOptions refreshes custom device name, LAN discovery visibility, and pairing code
// timer. SetCoordinatorOptions updates the coordinator's public display name, LAN discovery
// visibility, and pairing-window duration, then persists the changes.
func (localDeviceRegistry *DeviceRegistry) SetCoordinatorOptions(customDeviceName string, isCoordinatorDiscoverable bool, pairingWindowMinutes int) error {
	trimmedDeviceName := strings.TrimSpace(customDeviceName)
	if len(trimmedDeviceName) > 255 {
		return fmt.Errorf("coordinator name must be 255 characters or fewer")
	}

	if pairingWindowMinutes != 1 && pairingWindowMinutes != 2 && pairingWindowMinutes != 5 {
		pairingWindowMinutes = 2
	}

	resolvedFileName := trimmedDeviceName
	if resolvedFileName == "" {
		localHostName, currentOperationError := os.Hostname()
		if currentOperationError != nil {
			return currentOperationError
		}
		resolvedFileName = localHostName
	}

	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	nextDeviceSettings := localDeviceRegistry.currentDeviceSettings
	nextDeviceSettings.CustomDeviceName = trimmedDeviceName
	nextDeviceSettings.HiddenFromDiscovery = !isCoordinatorDiscoverable
	nextDeviceSettings.PairingWindowMinutes = pairingWindowMinutes
	if currentOperationError := localDeviceRegistry.saveSettingsLocked(nextDeviceSettings); currentOperationError != nil {
		return currentOperationError
	}

	localDeviceRegistry.currentDeviceSettings = nextDeviceSettings
	localDeviceRegistry.localDeviceName = resolvedFileName
	if nextDeviceSettings.IsCoordinatorDevice && nextDeviceSettings.InstallationDeviceID != "" && localDeviceRegistry.coordinatorMetadataDatabase != nil {
		_, _ = localDeviceRegistry.coordinatorMetadataDatabase.Exec("UPDATE device_registry SET name = ? WHERE device_id = ?", resolvedFileName, nextDeviceSettings.InstallationDeviceID)
	}

	return nil
}

// DeviceRegistry shutdown handling was implemented by Rabindra Neupane.
// CloseDeviceRegistryService stops the heartbeat service and waits for its goroutine to finish.
func (localDeviceRegistry *DeviceRegistry) CloseDeviceRegistryService() {
	// Stop the service and wait for its completion signal.
	localDeviceRegistry.cancelRegistryService()
	<-localDeviceRegistry.registryCompletionSignal
}

// Coordinator HTTP route registration was implemented by Rabindra Neupane.
// BuildRegistryHTTPHandler groups the coordinator's registration, heartbeat, and device-list routes.
func (localDeviceRegistry *DeviceRegistry) BuildRegistryHTTPHandler() http.Handler {
	// Set up one router for registration, heartbeat, and device-list requests.
	deviceRouteHandler := http.NewServeMux()

	// Route initial registrations through the shared registration handler.
	deviceRouteHandler.HandleFunc("/devices/register", func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		localDeviceRegistry.handleDeviceRegistrationRequest(httpResponseWriter, incomingHTTPRequest, false)
	})

	// Route heartbeat updates through the same handler with heartbeat checks enabled.
	deviceRouteHandler.HandleFunc("/devices/heartbeat", func(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
		localDeviceRegistry.handleDeviceRegistrationRequest(httpResponseWriter, incomingHTTPRequest, true)
	})

	// Route device-list reads to the coordinator device handler.
	deviceRouteHandler.HandleFunc("/devices", localDeviceRegistry.handleRegisteredDeviceList)

	// Route immediate coordinator revocation pushes to registered peers.
	deviceRouteHandler.HandleFunc("/devices/revocations", localDeviceRegistry.handlePeerRevocationNotice)

	// Return the completed device registry router.
	return deviceRouteHandler
}

// Coordinator registration and heartbeat request handling were implemented by Rabindra Neupane.
// handleDeviceRegistrationRequest checks a coordinator request and derives the peer IP from the connection
// instead of trusting an address supplied in JSON.
func (localDeviceRegistry *DeviceRegistry) handleDeviceRegistrationRequest(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request, isHeartbeatRequest bool) {
	// Check that registration updates use POST.
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", "POST")
		http.Error(httpResponseWriter, "Only POST requests are allowed", 405)
		return
	}

	if isHeartbeatRequest {
		if _, hasPeerCert := VerifiedPeerDeviceID(incomingHTTPRequest); !hasPeerCert {
			writeCoordinatorError(httpResponseWriter, &coordinatorError{
				CoordinatorErrorCode:    coordinatorErrorAuthentication,
				CoordinatorErrorMessage: "valid mutual TLS client certificate is required",
				ResponseStatusCode:      http.StatusUnauthorized,
			})
			return
		}
	}

	// Read and preserve the exact body covered by the request signature.
	encodedRequestBody, requestBodyReadingError := readAuthenticationBody(httpResponseWriter, incomingHTTPRequest)
	if requestBodyReadingError != nil {
		http.Error(httpResponseWriter, "Invalid registration request", http.StatusBadRequest)
		return
	}

	// Decode one strict registration request from the device.
	var incomingRegistrationData registrationRequest
	if registrationRequestReadingError := readTransferJSON(httpResponseWriter, incomingHTTPRequest, &incomingRegistrationData); registrationRequestReadingError != nil {
		http.Error(httpResponseWriter, "Invalid registration request", 400)
		return
	}

	// Check the common device identity, name, and port fields.
	if incomingRegistrationData.RequestingDeviceName == "" || len(incomingRegistrationData.RequestingDeviceName) > 255 || incomingRegistrationData.RequestingServerPort < 1 || incomingRegistrationData.RequestingServerPort > 65535 {
		http.Error(httpResponseWriter, "Invalid device registration fields", 400)
		return
	}

	// Authenticate heartbeats with the secret already assigned to this device.
	if isHeartbeatRequest {
		if _, heartbeatAuthenticationError := localDeviceRegistry.authenticateRegisteredRequest(incomingHTTPRequest, encodedRequestBody, incomingRegistrationData.RequestingDeviceID); heartbeatAuthenticationError != nil {
			var classifiedCoordinatorError *coordinatorError
			if errors.As(heartbeatAuthenticationError, &classifiedCoordinatorError) {
				writeCoordinatorError(httpResponseWriter, classifiedCoordinatorError)
			} else {
				writeCoordinatorError(httpResponseWriter, &coordinatorError{CoordinatorErrorCode: coordinatorErrorAuthentication, CoordinatorErrorMessage: heartbeatAuthenticationError.Error(), ResponseStatusCode: http.StatusUnauthorized})
			}
			return
		}
	} else {
		// Check the installation secret included only during registration.
		peerRegistrationKey, registrationKeyDecodingError := hex.DecodeString(incomingRegistrationData.DeviceRegistrationKey)
		if registrationKeyDecodingError != nil || len(peerRegistrationKey) != 16 {
			http.Error(httpResponseWriter, "Invalid device registration fields", http.StatusBadRequest)
			return
		}

		// Require the header identity and body identity to describe the same device.
		if incomingHTTPRequest.Header.Get(deviceIDHeader) != incomingRegistrationData.RequestingDeviceID {
			http.Error(httpResponseWriter, "Registration identity does not match the signed request", http.StatusUnauthorized)
			return
		}

		if registrationSignatureError := verifyRequestSignature(incomingHTTPRequest, encodedRequestBody, incomingRegistrationData.DeviceRegistrationKey); registrationSignatureError != nil {
			http.Error(httpResponseWriter, registrationSignatureError.Error(), http.StatusUnauthorized)
			return
		}

		authenticatedRegistrationPrincipal := incomingRegistrationData.RequestingDeviceID
		if authenticatedRegistrationPrincipal == "" {
			authenticatedRegistrationPrincipal = incomingRegistrationData.DeviceRegistrationKey
		}

		if nonceRecordingError := localDeviceRegistry.rememberRequestNonce(authenticatedRegistrationPrincipal, incomingHTTPRequest.Header.Get(coordinatorRequestNonceHeader)); nonceRecordingError != nil {
			http.Error(httpResponseWriter, nonceRecordingError.Error(), http.StatusUnauthorized)
			return
		}
	}

	// Read the peer IP from the network connection instead of trusting JSON.
	registeredDeviceIP, _, remoteAddressParsingError := net.SplitHostPort(incomingHTTPRequest.RemoteAddr)
	if remoteAddressParsingError != nil {
		http.Error(httpResponseWriter, "Cannot determine peer IP", 400)
		return
	}

	// Set up or refresh the registered device in coordinator storage.
	currentRegisteredDevice, deviceRegistrationError := localDeviceRegistry.acceptPeerDeviceRegistration(incomingHTTPRequest.Context(), incomingRegistrationData, registeredDeviceIP, isHeartbeatRequest)
	if deviceRegistrationError != nil {
		var classifiedCoordinatorError *coordinatorError
		if errors.As(deviceRegistrationError, &classifiedCoordinatorError) {
			writeCoordinatorError(httpResponseWriter, classifiedCoordinatorError)
		} else {
			writeCoordinatorError(httpResponseWriter, &coordinatorError{CoordinatorErrorCode: coordinatorErrorUnavailable, CoordinatorErrorMessage: deviceRegistrationError.Error(), ResponseStatusCode: http.StatusServiceUnavailable})
		}
		return
	}

	// Respond with the stable identity and signed peer certificate.
	writeTransferJSON(httpResponseWriter, currentRegisteredDevice)
}

// Authorization-snapshot loading was implemented by Rabindra Neupane.
// loadAuthorizationSnapshotLocked loads all active and revoked device IDs so peers stay synced.
func (localDeviceRegistry *DeviceRegistry) loadAuthorizationSnapshotLocked() ([]string, []string) {
	// Prepare independent lists for authorized and revoked IDs.
	authorizedDeviceIDs := make([]string, 0)
	revokedPeerIDs := make([]string, 0)
	if localDeviceRegistry.coordinatorMetadataDatabase == nil {
		return authorizedDeviceIDs, revokedPeerIDs
	}

	if registeredDeviceRows, databaseQueryError := localDeviceRegistry.coordinatorMetadataDatabase.Query("SELECT device_id FROM device_registry ORDER BY device_id"); databaseQueryError == nil {
		for registeredDeviceRows.Next() {
			var registeredDeviceID string
			if registeredDeviceRows.Scan(&registeredDeviceID) == nil {
				authorizedDeviceIDs = append(authorizedDeviceIDs, registeredDeviceID)
			}
		}
		if registeredDeviceRows.Err() != nil {
			authorizedDeviceIDs = authorizedDeviceIDs[:0]
		}
		registeredDeviceRows.Close()
	}

	if revokedDeviceRows, databaseQueryError := localDeviceRegistry.coordinatorMetadataDatabase.Query("SELECT device_id FROM revoked_devices ORDER BY device_id"); databaseQueryError == nil {
		for revokedDeviceRows.Next() {
			var registeredDeviceID string
			if revokedDeviceRows.Scan(&registeredDeviceID) == nil {
				revokedPeerIDs = append(revokedPeerIDs, registeredDeviceID)
			}
		}
		if revokedDeviceRows.Err() != nil {
			revokedPeerIDs = revokedPeerIDs[:0]
		}
		revokedDeviceRows.Close()
	}

	return authorizedDeviceIDs, revokedPeerIDs
}

// Authorization-snapshot application was implemented by Rabindra Neupane.
// applyAuthorizationSnapshot refreshes this peer's local allowed and revoked device lists.
func (localDeviceRegistry *DeviceRegistry) applyAuthorizationSnapshot(authorizedIDs, revokedIDs []string) {
	// Replace the authorization snapshot under the registry lock.
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	if authorizedIDs != nil {
		newlyAuthorizedDevices := make(map[string]bool, len(authorizedIDs))
		for _, registeredDeviceID := range authorizedIDs {
			newlyAuthorizedDevices[registeredDeviceID] = true
		}
		localDeviceRegistry.authorizedPeerDevices = newlyAuthorizedDevices
	}

	if revokedIDs != nil {
		newlyRevokedDevices := make(map[string]bool, len(revokedIDs))
		for _, registeredDeviceID := range revokedIDs {
			newlyRevokedDevices[registeredDeviceID] = true
			delete(localDeviceRegistry.authorizedPeerDevices, registeredDeviceID)
		}
		localDeviceRegistry.revokedPeerDevices = newlyRevokedDevices
	}
}

// onlinePeerTargetsLocked gathers reachable sync targets while the registry lock is held.
// onlinePeerTargetsLocked returns currently reachable peers from this coordinator
// while excluding itself and devices whose heartbeat is too old.
func (localDeviceRegistry *DeviceRegistry) onlinePeerTargetsLocked() []Device {
	// Begin with an empty destination list before querying for online peers.
	onlineRegisteredPeers := make([]Device, 0)
	if localDeviceRegistry.coordinatorMetadataDatabase == nil || !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return onlineRegisteredPeers
	}

	offlinePeerCutoff := time.Now().Add(-30 * time.Second).UnixNano()
	registeredDeviceRows, databaseQueryError := localDeviceRegistry.coordinatorMetadataDatabase.Query("SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY device_id")
	if databaseQueryError != nil {
		return onlineRegisteredPeers
	}

	defer registeredDeviceRows.Close()
	for registeredDeviceRows.Next() {
		var candidatePeerDevice Device
		var lastPeerContactTime int64
		if registeredDeviceRows.Scan(&candidatePeerDevice.PeerDeviceID, &candidatePeerDevice.PeerDeviceName, &candidatePeerDevice.PeerDeviceIP, &candidatePeerDevice.PeerDevicePort, &lastPeerContactTime) != nil {
			continue
		}

		if candidatePeerDevice.PeerDeviceID != localDeviceRegistry.currentDeviceSettings.InstallationDeviceID && lastPeerContactTime >= offlinePeerCutoff && lastPeerContactTime >= localDeviceRegistry.isRegistryServiceStarted {
			onlineRegisteredPeers = append(onlineRegisteredPeers, candidatePeerDevice)
		}
	}

	if registeredDeviceRows.Err() != nil {
		return nil
	}

	return onlineRegisteredPeers
}

// Immediate revocation broadcasting was implemented by Rabindra Neupane.
// pushRevocationToPeers notifies online peers right away when a device is revoked.
func (localDeviceRegistry *DeviceRegistry) pushRevocationToPeers(availablePeerDevices []Device, authorizedIDs, revokedIDs []string) {
	// Skip sending a revocation notice when there are no peers to receive it.
	if len(availablePeerDevices) == 0 {
		return
	}

	revocationNoticePayload, jsonEncodingError := json.Marshal(revocationNotice{
		AuthorizedDeviceIDs: authorizedIDs,
		RevokedDeviceIDs:    revokedIDs,
	})
	if jsonEncodingError != nil {
		return
	}

	parentOperationContext := localDeviceRegistry.registryServiceContext
	if parentOperationContext == nil {
		parentOperationContext = context.Background()
	}

	// Bound the time spent on one revocation delivery so an unreachable peer cannot hold up the
	// broadcast.
	peerRequestContext, cancelRevocationBroadcast := context.WithTimeout(parentOperationContext, 500*time.Millisecond)
	defer cancelRevocationBroadcast()
	coordinatorRequestClient := localDeviceRegistry.CoordinatorHTTPClient()

	var broadcastWaitGroup sync.WaitGroup
	for _, remotePeerDevice := range availablePeerDevices {
		if remotePeerDevice.PeerDeviceIP == "" || remotePeerDevice.PeerDevicePort < 1 {
			continue
		}

		broadcastWaitGroup.Add(1)
		go func(targetPeerDevice Device) {
			defer broadcastWaitGroup.Done()
			peerRevocationURL := "https://" + net.JoinHostPort(targetPeerDevice.PeerDeviceIP, strconv.Itoa(targetPeerDevice.PeerDevicePort)) + "/devices/revocations"
			peerRevocationRequest, requestBuildError := http.NewRequestWithContext(peerRequestContext, http.MethodPost, peerRevocationURL, bytes.NewReader(revocationNoticePayload))
			if requestBuildError != nil {
				return
			}
			peerRevocationRequest.Header.Set("Content-Type", "application/json")
			peerRevocationResponse, requestSendError := coordinatorRequestClient.Do(peerRevocationRequest)
			if requestSendError == nil {
				peerRevocationResponse.Body.Close()
			}
		}(remotePeerDevice)
	}

	broadcastWaitGroup.Wait()
}

// Peer revocation update handling was implemented by Rabindra Neupane.
// handlePeerRevocationNotice saves revocation updates pushed directly by our pinned coordinator.
func (localDeviceRegistry *DeviceRegistry) handlePeerRevocationNotice(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
	// Accept only POST requests for revocation updates.
	if incomingHTTPRequest.Method != http.MethodPost {
		httpResponseWriter.Header().Set("Allow", http.MethodPost)
		http.Error(httpResponseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}

	certificateDeviceID, hasPeerCert := VerifiedPeerDeviceID(incomingHTTPRequest)
	if !hasPeerCert {
		http.Error(httpResponseWriter, "Valid mutual TLS client certificate required", http.StatusUnauthorized)
		return
	}

	localDeviceRegistry.registryStateMutex.Lock()
	expectedCoordinatorID := localDeviceRegistry.currentDeviceSettings.RegisteredCoordinatorID
	localDeviceRegistry.registryStateMutex.Unlock()
	if expectedCoordinatorID == "" || certificateDeviceID != expectedCoordinatorID {
		http.Error(httpResponseWriter, "Only the pinned coordinator may push revocations", http.StatusUnauthorized)
		return
	}

	var parsedRevocationNotice revocationNotice
	if jsonDecodingError := readTransferJSON(httpResponseWriter, incomingHTTPRequest, &parsedRevocationNotice); jsonDecodingError != nil {
		http.Error(httpResponseWriter, "Invalid revocation notice", http.StatusBadRequest)
		return
	}

	localDeviceRegistry.applyAuthorizationSnapshot(parsedRevocationNotice.AuthorizedDeviceIDs, parsedRevocationNotice.RevokedDeviceIDs)
	writeTransferJSON(httpResponseWriter, struct {
		WasRegistryUpdated bool `json:"updated"`
	}{true})
}

// Coordinator-side device registration was implemented by Rabindra Neupane.
// acceptPeerDeviceRegistration sets up a stable device ID for a new device or refreshes its info and
// certificate.
func (localDeviceRegistry *DeviceRegistry) acceptPeerDeviceRegistration(peerRequestContext context.Context, incomingRegistrationData registrationRequest, registeredDeviceIP string, isHeartbeatRequest bool) (registrationResponse, error) {
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()
	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorUnavailable, CoordinatorErrorMessage: "this device is not the coordinator", ResponseStatusCode: http.StatusServiceUnavailable}
	}

	if coordinatorPKIError := localDeviceRegistry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
		return registrationResponse{}, coordinatorPKIError
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	coordinatorRootCertificate := localDeviceRegistry.coordinatorCACertificate
	caPrivateKey := localDeviceRegistry.coordinatorCAPrivateKey
	caCertPEM := localDeviceRegistry.caCertPEM
	coordinatorCAFingerprint := localDeviceRegistry.coordinatorCAFingerprint
	localDeviceRegistry.registryTLSMutex.RUnlock()

	// Look up an existing device by its private registration key or assigned ID.
	var registeredDeviceID string
	var registrationLookupError error
	if isHeartbeatRequest {
		var revokedDeviceCount int
		if revokedQueryError := localDeviceRegistry.coordinatorMetadataDatabase.QueryRowContext(peerRequestContext, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", incomingRegistrationData.RequestingDeviceID).Scan(&revokedDeviceCount); revokedQueryError == nil && revokedDeviceCount > 0 {
			return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorDeviceRevoked, CoordinatorErrorMessage: "device registration was removed; pair again", ResponseStatusCode: http.StatusUnauthorized}
		}
		registrationLookupError = localDeviceRegistry.coordinatorMetadataDatabase.QueryRowContext(peerRequestContext, "SELECT device_id FROM device_registry WHERE device_id=?", incomingRegistrationData.RequestingDeviceID).Scan(&registeredDeviceID)
	} else {
		registrationLookupError = localDeviceRegistry.coordinatorMetadataDatabase.QueryRowContext(peerRequestContext, "SELECT device_id FROM device_registry WHERE registration_key=?", incomingRegistrationData.DeviceRegistrationKey).Scan(&registeredDeviceID)
	}

	if isHeartbeatRequest && (registrationLookupError == sql.ErrNoRows || (registrationLookupError == nil && registeredDeviceID != incomingRegistrationData.RequestingDeviceID)) {
		return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorDeviceRevoked, CoordinatorErrorMessage: "device registration was removed; pair again", ResponseStatusCode: http.StatusUnauthorized}
	}

	if registrationLookupError != nil && registrationLookupError != sql.ErrNoRows {
		return registrationResponse{}, registrationLookupError
	}

	isLocalCoordinator := incomingRegistrationData.DeviceRegistrationKey == localDeviceRegistry.currentDeviceSettings.DeviceRegistrationKey
	newRemoteRegistration := false
	if registrationLookupError == sql.ErrNoRows {
		isPairingWindowActive := localDeviceRegistry.activePairingUntil.After(time.Now())
		if !isLocalCoordinator {
			if pairingBlockUntil := localDeviceRegistry.pairingBlockUntilLocked(registeredDeviceIP); pairingBlockUntil.After(time.Now()) {
				return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorPairingBlocked, CoordinatorErrorMessage: "too many incorrect pairing attempts", RemainingPairingAttempts: 0, NextPairingTime: pairingBlockUntil.UTC().Format(time.RFC3339), ResponseStatusCode: http.StatusTooManyRequests}
			}
			if !isPairingWindowActive {
				return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorPairingRequired, CoordinatorErrorMessage: "coordinator pairing is closed or expired", ResponseStatusCode: http.StatusForbidden}
			}
			if !pairingCodeMatches(incomingRegistrationData.SubmittedPairingCode, localDeviceRegistry.activePairingCode) {
				remainingPairingAttempts, pairingBlockUntil := localDeviceRegistry.recordPairingFailureLocked(registeredDeviceIP)
				if pairingBlockUntil.After(time.Now()) {
					return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorPairingBlocked, CoordinatorErrorMessage: "too many incorrect pairing attempts", RemainingPairingAttempts: 0, NextPairingTime: pairingBlockUntil.UTC().Format(time.RFC3339), ResponseStatusCode: http.StatusTooManyRequests}
				}
				return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorPairingInvalid, CoordinatorErrorMessage: "pairing code is incorrect", RemainingPairingAttempts: remainingPairingAttempts, ResponseStatusCode: http.StatusForbidden}
			}
		}

		var tokenGenerationError error
		registeredDeviceID, tokenGenerationError = newDeviceToken()
		if tokenGenerationError != nil {
			return registrationResponse{}, tokenGenerationError
		}
		newRemoteRegistration = !isLocalCoordinator
	} else if !isHeartbeatRequest && incomingRegistrationData.RequestingDeviceID != "" {
		var revokedDeviceCount int
		if revokedQueryError := localDeviceRegistry.coordinatorMetadataDatabase.QueryRowContext(peerRequestContext, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", registeredDeviceID).Scan(&revokedDeviceCount); revokedQueryError == nil && revokedDeviceCount > 0 {
			return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorDeviceRevoked, CoordinatorErrorMessage: "device registration was removed; pair again", ResponseStatusCode: http.StatusUnauthorized}
		}
	}

	var peerCertPEM string
	if !isLocalCoordinator && !isHeartbeatRequest && strings.TrimSpace(incomingRegistrationData.PeerCertificateRequestPEM) == "" {
		return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorAuthentication, CoordinatorErrorMessage: "device certificate signing request is required", ResponseStatusCode: http.StatusBadRequest}
	}

	if strings.TrimSpace(incomingRegistrationData.PeerCertificateRequestPEM) != "" {
		signedCertPEM, _, csrSignError := signPeerCSR(coordinatorRootCertificate, caPrivateKey, []byte(incomingRegistrationData.PeerCertificateRequestPEM), registeredDeviceID, registeredDeviceIP, incomingRegistrationData.RequestingDeviceName)
		if csrSignError != nil {
			return registrationResponse{}, &coordinatorError{CoordinatorErrorCode: coordinatorErrorAuthentication, CoordinatorErrorMessage: csrSignError.Error(), ResponseStatusCode: http.StatusBadRequest}
		}
		peerCertPEM = signedCertPEM
	}

	lastSeenTime := time.Now().UnixNano()
	var registrationSavingError error
	if isHeartbeatRequest {
		_, registrationSavingError = localDeviceRegistry.coordinatorMetadataDatabase.ExecContext(peerRequestContext, "UPDATE device_registry SET name=?,ip=?,port=?,last_seen=? WHERE device_id=?", incomingRegistrationData.RequestingDeviceName, registeredDeviceIP, incomingRegistrationData.RequestingServerPort, lastSeenTime, registeredDeviceID)
	} else {
		_, registrationSavingError = localDeviceRegistry.coordinatorMetadataDatabase.ExecContext(peerRequestContext, `INSERT INTO device_registry (registration_key,device_id,name,ip,port,last_seen)
			VALUES (?,?,?,?,?,?) ON CONFLICT(registration_key) DO UPDATE SET name=excluded.name,
			ip=excluded.ip,port=excluded.port,last_seen=excluded.last_seen`, incomingRegistrationData.DeviceRegistrationKey, registeredDeviceID, incomingRegistrationData.RequestingDeviceName, registeredDeviceIP, incomingRegistrationData.RequestingServerPort, lastSeenTime)
	}

	if registrationSavingError != nil {
		return registrationResponse{}, registrationSavingError
	}

	if newRemoteRegistration {
		delete(localDeviceRegistry.pairingAttemptsByAddress, registeredDeviceIP)
		_, _ = localDeviceRegistry.coordinatorMetadataDatabase.ExecContext(peerRequestContext, "DELETE FROM revoked_devices WHERE device_id=?", registeredDeviceID)
		delete(localDeviceRegistry.revokedPeerDevices, registeredDeviceID)
	}

	if localDeviceRegistry.authorizedPeerDevices == nil {
		localDeviceRegistry.authorizedPeerDevices = make(map[string]bool)
	}

	localDeviceRegistry.authorizedPeerDevices[registeredDeviceID] = true
	authorizedIDs, revokedIDs := localDeviceRegistry.loadAuthorizationSnapshotLocked()

	registeredCoordinatorID := localDeviceRegistry.currentDeviceSettings.InstallationDeviceID
	if registeredCoordinatorID == "" && isLocalCoordinator {
		registeredCoordinatorID = registeredDeviceID
	}

	currentRegisteredDevice := Device{
		PeerDeviceID:             registeredDeviceID,
		PeerCoordinatorID:        registeredCoordinatorID,
		CoordinatorCAFingerprint: coordinatorCAFingerprint,
		PeerDeviceName:           incomingRegistrationData.RequestingDeviceName,
		PeerDeviceIP:             registeredDeviceIP,
		PeerDevicePort:           incomingRegistrationData.RequestingServerPort,
		IsPeerOnline:             true,
		LastPeerContactTime:      time.Unix(0, lastSeenTime).UTC().Format(time.RFC3339),
	}

	return registrationResponse{
		Device:                   currentRegisteredDevice,
		CACertPEM:                caCertPEM,
		CoordinatorCAFingerprint: coordinatorCAFingerprint,
		PeerCertPEM:              peerCertPEM,
		AuthorizedDeviceIDs:      authorizedIDs,
		RevokedDeviceIDs:         revokedIDs,
	}, nil
}

// Coordinator device-list request handling was implemented by Rabindra Neupane.
// handleRegisteredDeviceList reports the coordinator's current registered-device view.
func (localDeviceRegistry *DeviceRegistry) handleRegisteredDeviceList(httpResponseWriter http.ResponseWriter, incomingHTTPRequest *http.Request) {
	// Check that device-list requests use GET.
	if incomingHTTPRequest.Method != http.MethodGet {
		httpResponseWriter.Header().Set("Allow", "GET")
		http.Error(httpResponseWriter, "Only GET requests are allowed", 405)
		return
	}

	// Require a signed request before exposing the registered-device list.
	if _, deviceListAuthenticationError := localDeviceRegistry.authenticateRegisteredRequest(incomingHTTPRequest, nil, ""); deviceListAuthenticationError != nil {
		http.Error(httpResponseWriter, deviceListAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Read the latest registered-device list from coordinator storage.
	coordinatorRegisteredDevices, deviceRegistryReadingError := localDeviceRegistry.readDeviceRegistryRows(incomingHTTPRequest.Context())
	if deviceRegistryReadingError != nil {
		http.Error(httpResponseWriter, deviceRegistryReadingError.Error(), 503)
		return
	}

	// Respond with the current device list.
	writeTransferJSON(httpResponseWriter, coordinatorRegisteredDevices)
}

// Registered-device availability calculation was implemented by Rabindra Neupane.
// readDeviceRegistryRows assembles the device list and calculates availability from recent heartbeats.
// Entries from a previous coordinator run remain visible but offline.
func (localDeviceRegistry *DeviceRegistry) readDeviceRegistryRows(peerRequestContext context.Context) ([]Device, error) {
	// Lock coordinator state while reading and classifying registrations.
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	// Refuse local registry reads when this device is not coordinator.
	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return nil, fmt.Errorf("this device is not the coordinator")
	}

	// Query all saved devices in a stable display order.
	registeredDeviceRows, deviceRegistryQueryError := localDeviceRegistry.coordinatorMetadataDatabase.QueryContext(peerRequestContext, "SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY name,device_id")
	if deviceRegistryQueryError != nil {
		return nil, deviceRegistryQueryError
	}

	// Close the database rows after the device list is built.
	defer registeredDeviceRows.Close()

	// Set up the result list and calculate the online cutoff.
	coordinatorRegisteredDevices := make([]Device, 0)

	// Compute the cutoff used to mark devices offline after missed heartbeats.
	offlinePeerCutoff := time.Now().Add(-30 * time.Second).UnixNano()

	// Read and classify every saved device record.
	for registeredDeviceRows.Next() {
		// Scan one database row into a public device record.
		var currentPeerDevice Device
		var lastSeenTime int64
		if deviceRowScanningError := registeredDeviceRows.Scan(&currentPeerDevice.PeerDeviceID, &currentPeerDevice.PeerDeviceName, &currentPeerDevice.PeerDeviceIP, &currentPeerDevice.PeerDevicePort, &lastSeenTime); deviceRowScanningError != nil {
			return nil, deviceRowScanningError
		}

		// Compute availability and coordinator role from saved timestamps and IDs.
		currentPeerDevice.IsPeerOnline = lastSeenTime >= offlinePeerCutoff && lastSeenTime >= localDeviceRegistry.isRegistryServiceStarted
		currentPeerDevice.LastPeerContactTime = time.Unix(0, lastSeenTime).UTC().Format(time.RFC3339)
		currentPeerDevice.IsCoordinatorDevice = currentPeerDevice.PeerDeviceID == localDeviceRegistry.currentDeviceSettings.InstallationDeviceID
		coordinatorRegisteredDevices = append(coordinatorRegisteredDevices, currentPeerDevice)
	}

	// Return the device list and any final database iteration error.
	return coordinatorRegisteredDevices, registeredDeviceRows.Err()
}

// Local/remote registered-device queries were implemented by Rabindra Neupane.
// ListRegistryPeerDevices loads locally when this installation is the coordinator; otherwise it asks the
// configured coordinator for the same device list.
func (localDeviceRegistry *DeviceRegistry) ListRegistryPeerDevices() ([]Device, error) {
	// Read the current role and coordinator address.
	currentRegistrationStatus := localDeviceRegistry.GetDeviceRegistrationState()

	// Cap the local or remote device-list request.
	peerRequestContext, cancelRequestContext := context.WithTimeout(localDeviceRegistry.registryServiceContext, 5*time.Second)
	defer cancelRequestContext()

	// Read directly from storage when this device is coordinator.
	if currentRegistrationStatus.IsCoordinatorDevice {
		return localDeviceRegistry.readDeviceRegistryRows(peerRequestContext)
	}

	// Require a coordinator selection before making a remote request.
	if !currentRegistrationStatus.IsRegistrationConfigured {
		return nil, fmt.Errorf("select a coordinator first")
	}

	// Ask the selected coordinator for its registered-device list.
	var coordinatorRegisteredDevices []Device
	deviceListRequestError := localDeviceRegistry.sendDeviceRegistryRequest(peerRequestContext, currentRegistrationStatus.ConfiguredCoordinatorAddress, "/devices", nil, &coordinatorRegisteredDevices)
	if deviceListRequestError != nil {
		return nil, deviceListRequestError
	}

	// Return an empty list instead of a nil value when no devices exist.
	if coordinatorRegisteredDevices == nil {
		coordinatorRegisteredDevices = make([]Device, 0)
	}

	// Return the coordinator's validated device list.
	return coordinatorRegisteredDevices, nil
}
