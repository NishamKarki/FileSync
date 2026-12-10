// Author: Rabindra Neupane

// Device registration ties persistent identity to the active coordinator or client role.
// The registry owns membership changes, peer visibility, and authorization state.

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
// DeviceSettings stores this installation's persistent identity and coordinator choice.
type SavedClientProfile struct {
	DeviceID           string `json:"deviceId"`
	CoordinatorID      string `json:"coordinatorId,omitempty"`
	CAFingerprint      string `json:"caFingerprint,omitempty"`
	CoordinatorAddress string `json:"coordinatorAddress"`
}

// DeviceSettings stores the complete persistent configuration for this
// FileSync installation, including its registration identity, role,
// coordinator trust information, display preferences, and saved client profile.
type DeviceSettings struct {
	RegistrationKey     string              `json:"registrationKey"`
	DeviceID            string              `json:"deviceId"`
	CoordinatorID       string              `json:"coordinatorId,omitempty"`
	CAFingerprint       string              `json:"caFingerprint,omitempty"`
	Coordinator         bool                `json:"coordinator"`
	CoordinatorAddress  string              `json:"coordinatorAddress"`
	CustomName          string              `json:"customName,omitempty"`
	HiddenFromDiscovery bool                `json:"hiddenFromDiscovery,omitempty"`
	PairingMinutes      int                 `json:"pairingMinutes,omitempty"`
	SavedClient         *SavedClientProfile `json:"savedClient,omitempty"`
}

// RegistrationStatus was implemented by Rabindra Neupane.
// RegistrationStatus exposes public registry state without the private key.
type RegistrationStatus struct {
	DeviceID                 string `json:"deviceId"`
	DeviceName               string `json:"deviceName"`
	LocalAddress             string `json:"localAddress"`
	Coordinator              bool   `json:"coordinator"`
	CoordinatorAddress       string `json:"coordinatorAddress"`
	Configured               bool   `json:"configured"`
	Registered               bool   `json:"registered"`
	State                    string `json:"state"`
	RetryInSeconds           int    `json:"retryInSeconds"`
	PairingAttemptsRemaining int    `json:"pairingAttemptsRemaining"`
	PairingBlockedUntil      string `json:"pairingBlockedUntil,omitempty"`
	LastError                string `json:"lastError"`
	Discoverable             bool   `json:"discoverable"`
	PairingMinutes           int    `json:"pairingMinutes"`
}

// RegistrationState was implemented by Rabindra Neupane.
// RegistrationState describes one clear step in the coordinator connection lifecycle.
type RegistrationState string

const (
	// Show that no coordinator has been configured on this device.
	RegistrationNotConfigured RegistrationState = "not-configured"
	// Ask the user for a pairing code before registration can proceed.
	RegistrationPairingNeeded RegistrationState = "pairing-required"
	// Show that registration is currently in progress.
	RegistrationRegistering RegistrationState = "registering"
	// Mark the device as registered after the coordinator accepts it.
	RegistrationRegistered RegistrationState = "registered"
	// Show that an existing registration is attempting to reconnect.
	RegistrationReconnecting RegistrationState = "reconnecting"
	// Show that the coordinator revoked this device's registration.
	RegistrationRevoked RegistrationState = "revoked"
	// Show that the client intentionally disconnected while keeping saved registration data.
	RegistrationDisconnected RegistrationState = "disconnected"
	// Show that automatic reconnection failed after max retries and awaits manual Reconnect.
	RegistrationReconnectFailed RegistrationState = "reconnect-failed"
)

// Coordinator error codes give the client stable machine-readable states for
// pairing, authentication, revocation, connectivity, and trust failures.
const (
	// Tell the client a pairing code is required.
	coordinatorPairingRequired = "PAIRING_REQUIRED"
	// Tell the client the submitted code was not accepted.
	coordinatorPairingInvalid = "PAIRING_INVALID"
	// Tell the client its pairing attempts are temporarily blocked.
	coordinatorPairingBlocked = "PAIRING_BLOCKED"
	// Tell the client the coordinator has revoked its registration.
	coordinatorDeviceRevoked = "DEVICE_REVOKED"
	// Report a request that failed device authentication.
	coordinatorErrorAuthentication = "AUTHENTICATION_FAILED"
	// Report an unreachable or unresponsive coordinator.
	coordinatorErrorUnavailable = "COORDINATOR_UNAVAILABLE"
	// Ask the user to review trust when the coordinator identity changes.
	coordinatorIdentityChanged = "COORDINATOR_IDENTITY_CHANGED"
)

// coordinatorRequestError and its recovery metadata were implemented by Rabindra Neupane.
// coordinatorRequestError gives clients a stable recovery code instead of fragile error text.
type coordinatorRequestError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	AttemptsRemaining int    `json:"attemptsRemaining,omitempty"`
	RetryAt           string `json:"retryAt,omitempty"`
	StatusCode        int    `json:"-"`
}

// This coordinator error helper was implemented by Rabindra Neupane.
// Error returns the readable coordinator failure message.
func (registryFailureValue *coordinatorRequestError) Error() string {
	// Return the user-facing explanation for the coordinator error.
	return registryFailureValue.Message
}

// This coordinator error response helper was implemented by Rabindra Neupane.
// writeCoordinatorError sends a bounded JSON error that clients can classify safely.
func writeCoordinatorError(registryResponseWriter http.ResponseWriter, coordinatorErrorFailure *coordinatorRequestError) {
	// Send the coordinator error details as JSON with the matching HTTP status.
	registryResponseWriter.Header().Set("Content-Type", "application/json")
	registryResponseWriter.WriteHeader(coordinatorErrorFailure.StatusCode)
	_ = json.NewEncoder(registryResponseWriter).Encode(coordinatorErrorFailure)
}

// The private coordinator registration request model was implemented by Rabindra Neupane.
// deviceRegistrationRequest is the private registration message exchanged with the
// coordinator. The registration key identifies one FileSync installation.
type deviceRegistrationRequest struct {
	RegistrationKey string `json:"registrationKey,omitempty"`
	DeviceID        string `json:"deviceId"`
	Name            string `json:"name"`
	Port            int    `json:"port"`
	PairingCode     string `json:"pairingCode,omitempty"`
	CSRPEM          string `json:"csrPem,omitempty"`
}

// deviceRegistrationResponse returns the assigned device identity together with
// coordinator CA information, an optional signed peer certificate, and the
// latest authorization/revocation snapshot.
type deviceRegistrationResponse struct {
	Device
	CACertPEM           string   `json:"caCertPem,omitempty"`
	CAFingerprint       string   `json:"caFingerprint,omitempty"`
	PeerCertPEM         string   `json:"peerCertPem,omitempty"`
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds,omitempty"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds,omitempty"`
}

// deviceRevocationNotice carries the coordinator's latest authorization state to
// already connected peers after a device is revoked.
type deviceRevocationNotice struct {
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds"`
}

// DeviceRegistry and its coordinator/device state management were implemented by Rabindra Neupane.
// DeviceRegistry owns persistent identity, coordinator settings, heartbeat
// state, registered-device queries, mTLS credentials, and chunk-location tracking.
type DeviceRegistry struct {
	peerInventoryStore         ChunkLocationStore
	cachedChunkIndex           *ChunkFileIndex
	registryMutexValue         sync.Mutex
	peerTLSMutex               sync.RWMutex
	registryDatabaseValue      *sql.DB
	currentDeviceSettings      DeviceSettings
	securityConfigDirectory    string
	deviceSettingsPath         string
	currentDisplayName         string
	registryPortCount          int
	localBindAddress           string
	hasCoordinatorRegistration bool
	registryRegistrationState  RegistrationState
	registryLastError          string
	registrationRetryDelay     time.Duration
	nextRegistrationAttempt    time.Time
	registryGenerationValue    uint64
	registryStartedCount       int64
	registryServiceContext     context.Context
	registryCancelService      context.CancelFunc
	registryWakeSignal         chan struct{}
	registryDoneSignal         chan struct{}
	pendingPairingCode         string
	pairingRetryPaused         bool
	failedReconnectCount       int
	pairingAttemptsRemaining   int
	pairingLockoutExpiry       time.Time
	activePairingCode          string
	pairingCodeExpiry          time.Time
	seenRequestNonces          map[string]time.Time
	pairingAttemptHistory      map[string]pairingAttemptState
	authorizedPeerDs           map[string]bool
	revokedPeerDs              map[string]bool
	coordinatorRootCert        *x509.Certificate
	coordinatorSigningKey      *ecdsa.PrivateKey
	coordinatorCertificatePEM  string
	registryCAFingerprint      string
	coordinatorTrustPool       *x509.CertPool
	localPeerKey               *ecdsa.PrivateKey
	localPeerCertificate       *x509.Certificate
	localTLSCertificate        tls.Certificate
	bootstrapTLSCertificate    tls.Certificate
	pooledTransferClient       *http.Client
	pooledCoordinatorClient    *http.Client
	chunkHTTPClient            *http.Client
}

// This secure device-token generator was implemented by Rabindra Neupane.
// newDeviceToken creates a random lowercase identifier used for registration
// keys and coordinator-assigned device IDs.
func newDeviceToken() (string, error) {
	// Read secure random bytes for a registration key or device ID.
	var deviceTokenToken [16]byte
	if _, tokenGenerationError := rand.Read(deviceTokenToken[:]); tokenGenerationError != nil {
		return "", tokenGenerationError
	}
	return hex.EncodeToString(deviceTokenToken[:]), nil
}

// Device registry startup and configuration loading were implemented by Rabindra Neupane.
// OpenDeviceRegistry keeps keys and certificates in the user's private OS config directory and starts registration.
func OpenDeviceRegistry(registryApplicationContext context.Context, deviceRegistryDatabase *sql.DB, _ string, registryServerPort int) (*DeviceRegistry, error) {
	// Resolve the standard configuration directory before opening the registry.
	registryConfigDirectory, configDirectoryError := defaultSecurityDirectory()
	if configDirectoryError != nil {
		return nil, configDirectoryError
	}
	return OpenDeviceRegistryWithConfigDir(registryApplicationContext, deviceRegistryDatabase, registryConfigDirectory, registryServerPort)
}

// This configurable registry initialization path was implemented by Rabindra Neupane.
// OpenDeviceRegistryWithConfigDir initializes DeviceRegistry with credentials stored inside registryConfigDirectory.
func OpenDeviceRegistryWithConfigDir(registryApplicationContext context.Context, configDirDatabase *sql.DB, registryConfigDirectory string, registryServerPort int) (*DeviceRegistry, error) {
	if directoryCreationError := os.MkdirAll(registryConfigDirectory, 0700); directoryCreationError != nil {
		return nil, fmt.Errorf("create config directory: %w", directoryCreationError)
	}
	_ = os.Chmod(registryConfigDirectory, 0700)

	// Load any saved identity and decrypt the local registration key.
	registrySettingsPath := filepath.Join(registryConfigDirectory, deviceFileName)
	registryDeviceSettings := DeviceSettings{}
	registrySettingsData, settingsReadingError := os.ReadFile(registrySettingsPath)
	if settingsReadingError == nil {
		// Read the saved device identity and role before starting the registry.
		if settingsDecodingError := json.Unmarshal(registrySettingsData, &registryDeviceSettings); settingsDecodingError != nil {
			return nil, fmt.Errorf("read device settings: %w", settingsDecodingError)
		}
		if registryDeviceSettings.RegistrationKey != "" {
			registryPlainKey, unprotectLocalError := unprotectLocalSecret([]byte(registryDeviceSettings.RegistrationKey))
			if unprotectLocalError != nil {
				return nil, fmt.Errorf("unprotect registration key in %s: %w", registrySettingsPath, unprotectLocalError)
			}
			registryDeviceSettings.RegistrationKey = string(registryPlainKey)
		}
	} else if !os.IsNotExist(settingsReadingError) {
		return nil, settingsReadingError
	}

	// Create a registration key for a new FileSync installation.
	if registryDeviceSettings.RegistrationKey == "" {
		var tokenGenerationError error
		registryDeviceSettings.RegistrationKey, tokenGenerationError = newDeviceToken()
		if tokenGenerationError != nil {
			return nil, tokenGenerationError
		}
	}

	// Decode and validate the saved registration key.
	registryDecodedKey, keyDecodingError := hex.DecodeString(registryDeviceSettings.RegistrationKey)
	if keyDecodingError != nil || len(registryDecodedKey) != 16 {
		return nil, fmt.Errorf("invalid device registration key in %s", registrySettingsPath)
	}

	// Validate a saved remote coordinator address before using it.
	if registryDeviceSettings.CoordinatorAddress != "" {
		if addressValidationError := validateCoordinatorAddress(registryDeviceSettings.CoordinatorAddress); addressValidationError != nil {
			return nil, addressValidationError
		}
	}

	// Read the computer name shown to other registered devices.
	registryDeviceName, hostnameReadingError := os.Hostname()
	if hostnameReadingError != nil {
		return nil, hostnameReadingError
	}

	if registryCustomName := strings.TrimSpace(registryDeviceSettings.CustomName); registryCustomName != "" {
		registryDeviceName = registryCustomName
	}

	// Create a cancellable context for the background registration service.
	registeredServiceContext, registeredCancelService := context.WithCancel(registryApplicationContext)

	// Create the registry with its saved identity and runtime channels.
	registryInitialState := RegistrationNotConfigured
	if registryDeviceSettings.Coordinator || registryDeviceSettings.CoordinatorAddress != "" {
		registryInitialState = RegistrationRegistering
	}

	if !registryDeviceSettings.Coordinator && registryDeviceSettings.CoordinatorAddress != "" && registryDeviceSettings.DeviceID == "" {
		registryInitialState = RegistrationPairingNeeded
	}

	// Open persistent chunk-location storage and revocation table before accepting registry requests.
	chunkLocationStore, storeOpeningError := newLiteInventory(configDirDatabase)
	if storeOpeningError != nil {
		registeredCancelService()
		return nil, storeOpeningError
	}

	if _, revokedTableError := configDirDatabase.Exec(`CREATE TABLE IF NOT EXISTS revoked_devices (
		device_id TEXT PRIMARY KEY,
		revoked_at INTEGER NOT NULL
	)`); revokedTableError != nil {
		registeredCancelService()
		return nil, fmt.Errorf("create revoked devices table: %w", revokedTableError)
	}

	deviceRegistryRegistry := &DeviceRegistry{
		peerInventoryStore:        chunkLocationStore,
		registryDatabaseValue:     configDirDatabase,
		currentDeviceSettings:     registryDeviceSettings,
		securityConfigDirectory:   registryConfigDirectory,
		deviceSettingsPath:        registrySettingsPath,
		currentDisplayName:        registryDeviceName,
		registryPortCount:         registryServerPort,
		registryStartedCount:      time.Now().UnixNano(),
		registryServiceContext:    registeredServiceContext,
		registryCancelService:     registeredCancelService,
		registryWakeSignal:        make(chan struct{}, 1),
		registryDoneSignal:        make(chan struct{}),
		seenRequestNonces:         make(map[string]time.Time),
		pairingAttemptHistory:     make(map[string]pairingAttemptState),
		authorizedPeerDs:          make(map[string]bool),
		revokedPeerDs:             make(map[string]bool),
		registryRegistrationState: registryInitialState,
		registrationRetryDelay:    5 * time.Second,
		pairingRetryPaused:        registryInitialState == RegistrationPairingNeeded,
		pairingAttemptsRemaining:  5,
	}

	if tlsInitError := deviceRegistryRegistry.initTLSState(); tlsInitError != nil {
		registeredCancelService()
		return nil, fmt.Errorf("initialize mTLS credentials: %w", tlsInitError)
	}

	// Save the complete settings so a new key survives future restarts.
	if settingsSavingError := deviceRegistryRegistry.saveSettingsLocked(registryDeviceSettings); settingsSavingError != nil {
		registeredCancelService()
		return nil, settingsSavingError
	}

	// Start registration and heartbeat work in the background.
	go deviceRegistryRegistry.runRegistryHeartbeat()

	// Return the ready registry to the application.
	return deviceRegistryRegistry, nil
}

// SetChunkFileIndex associates the registry with the application's accepted chunk index.
// The registry uses the shared index when responding to peer requests for chunks.
func (fileIndexRegistry *DeviceRegistry) SetChunkFileIndex(currentItemIndex *ChunkFileIndex) {
	// Check that the registry exists before replacing its chunk index.
	if fileIndexRegistry == nil {
		return
	}

	fileIndexRegistry.registryMutexValue.Lock()
	fileIndexRegistry.cachedChunkIndex = currentItemIndex
	fileIndexRegistry.registryMutexValue.Unlock()
}

// ChunkFileIndex returns the configured chunk file index, if any.
// A registry without an index can return nil.
func (fileIndexRegistry *DeviceRegistry) ChunkFileIndex() *ChunkFileIndex {
	// Return no chunk index when the registry is unavailable.
	if fileIndexRegistry == nil {
		return nil
	}

	fileIndexRegistry.registryMutexValue.Lock()
	defer fileIndexRegistry.registryMutexValue.Unlock()
	return fileIndexRegistry.cachedChunkIndex
}

// Persistent device-settings storage was implemented by Rabindra Neupane.
// saveSettingsLocked protects the local registration key, writes the settings
// through a temporary file, and atomically replaces the persistent settings file.
func (settingsLockedRegistry *DeviceRegistry) saveSettingsLocked(settingsLockedSettings DeviceSettings) error {
	settingsLockedPersisted := settingsLockedSettings
	if settingsLockedPersisted.RegistrationKey != "" {
		localSecretSealed, protectLocalError := protectLocalSecret([]byte(settingsLockedPersisted.RegistrationKey))
		if protectLocalError != nil {
			return fmt.Errorf("protect registration key: %w", protectLocalError)
		}
		settingsLockedPersisted.RegistrationKey = string(localSecretSealed)
	}

	marshalIndentEncoded, marshalIndentError := json.MarshalIndent(settingsLockedPersisted, "", "  ")
	if marshalIndentError != nil {
		return marshalIndentError
	}

	if mkdirAllError := os.MkdirAll(filepath.Dir(settingsLockedRegistry.deviceSettingsPath), 0700); mkdirAllError != nil {
		return mkdirAllError
	}

	createTempTmp, marshalIndentError := os.CreateTemp(filepath.Dir(settingsLockedRegistry.deviceSettingsPath), ".filesync-device-*.tmp")
	if marshalIndentError != nil {
		return marshalIndentError
	}

	defer os.Remove(createTempTmp.Name())
	if operationChmodError := createTempTmp.Chmod(0600); operationChmodError != nil {
		createTempTmp.Close()
		return operationChmodError
	}

	_, operationWriteError := createTempTmp.Write(marshalIndentEncoded)
	resourceCloseError := createTempTmp.Close()
	if operationWriteError != nil {
		return operationWriteError
	}

	if resourceCloseError != nil {
		return resourceCloseError
	}

	if operationRenameError := os.Rename(createTempTmp.Name(), settingsLockedRegistry.deviceSettingsPath); operationRenameError != nil {
		return operationRenameError
	}

	_ = os.Chmod(settingsLockedRegistry.deviceSettingsPath, 0600)
	return nil
}

// Coordinator-address validation was implemented by Rabindra Neupane.
// validateCoordinatorAddress ensures the coordinator endpoint is a valid host:port string.
func validateCoordinatorAddress(coordinatorAddressAddr string) error {
	coordinatorAddressHost, registryPortStr, splitHostError := net.SplitHostPort(coordinatorAddressAddr)
	if splitHostError != nil || coordinatorAddressHost == "" || strings.ContainsAny(coordinatorAddressHost, "/\\?#@ \t\r\n") {
		return fmt.Errorf("enter a coordinator address as IP:port, for example 192.168.1.10:8080")
	}

	coordinatorAddressPort, splitHostError := strconv.Atoi(registryPortStr)
	if splitHostError != nil || coordinatorAddressPort < 1 || coordinatorAddressPort > 65535 {
		return fmt.Errorf("invalid coordinator port")
	}

	return nil
}

// Coordinator/client role configuration was implemented by Rabindra Neupane.
// Configure transitions the node between coordinator and client modes or updates its coordinator address.
func (activePeerRegistry *DeviceRegistry) Configure(registryIsCoordinator bool, registryCoordinatorAddress string, registryPairingCode string) error {
	registryCoordinatorAddress = strings.TrimSpace(registryCoordinatorAddress)
	registryPairingCode = strings.TrimSpace(registryPairingCode)

	if registryIsCoordinator {
		registryCoordinatorAddress = ""
	} else if registryCoordinatorAddress != "" {
		if validateCoordinatorError := validateCoordinatorAddress(registryCoordinatorAddress); validateCoordinatorError != nil {
			return validateCoordinatorError
		}
	}

	if !registryIsCoordinator && registryPairingCode != "" {
		if registryCoordinatorAddress == "" {
			return fmt.Errorf("enter a coordinator address before using a pairing code")
		}
		if len(registryPairingCode) != 6 || strings.Trim(registryPairingCode, "0123456789") != "" {
			return fmt.Errorf("pairing code must contain six digits")
		}
	}

	// Lock the registry while changing and saving its configuration.
	activePeerRegistry.registryMutexValue.Lock()
	defer activePeerRegistry.registryMutexValue.Unlock()
	if registryIsCoordinator && !activePeerRegistry.currentDeviceSettings.Coordinator && (activePeerRegistry.hasCoordinatorRegistration || activePeerRegistry.registryRegistrationState == RegistrationRegistered) {
		return fmt.Errorf("disconnect or forget the current coordinator before switching to Coordinator mode")
	}

	if !registryIsCoordinator && activePeerRegistry.currentDeviceSettings.Coordinator {
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	// Copy the current settings before applying the requested changes.
	registryUpdatedSettings := activePeerRegistry.currentDeviceSettings
	roleCoordinatorChanged := registryIsCoordinator != registryUpdatedSettings.Coordinator || registryCoordinatorAddress != registryUpdatedSettings.CoordinatorAddress

	// Preserve paired client credentials when switching to Coordinator so returning to Client doesn't require re-pairing.
	if registryIsCoordinator && !registryUpdatedSettings.Coordinator && registryUpdatedSettings.CoordinatorAddress != "" && registryUpdatedSettings.DeviceID != "" {
		registryUpdatedSettings.SavedClient = &SavedClientProfile{
			DeviceID:           registryUpdatedSettings.DeviceID,
			CoordinatorID:      registryUpdatedSettings.CoordinatorID,
			CAFingerprint:      registryUpdatedSettings.CAFingerprint,
			CoordinatorAddress: registryUpdatedSettings.CoordinatorAddress,
		}
		activePeerRegistry.backupClientCredentials()
	}

	// Clear the assigned ID when switching to a different coordinator.
	if roleCoordinatorChanged {
		registryUpdatedSettings.DeviceID = ""
		registryUpdatedSettings.CoordinatorID = ""
		registryUpdatedSettings.CAFingerprint = ""
		activePeerRegistry.clearPeerCredentials()
		activePeerRegistry.authorizedPeerDs = make(map[string]bool)
		activePeerRegistry.revokedPeerDs = make(map[string]bool)
	}

	// Store the selected role and coordinator address in the copied settings.
	registryUpdatedSettings.Coordinator, registryUpdatedSettings.CoordinatorAddress = registryIsCoordinator, registryCoordinatorAddress

	// Close every coordinator-only pairing window immediately when changing to Client.
	if !registryIsCoordinator {
		activePeerRegistry.activePairingCode = ""
		activePeerRegistry.pairingCodeExpiry = time.Time{}
		activePeerRegistry.pairingAttemptHistory = make(map[string]pairingAttemptState)
	}

	// Save the updated settings before exposing them to the running service.
	if settingsSavingError := activePeerRegistry.saveSettingsLocked(registryUpdatedSettings); settingsSavingError != nil {
		return settingsSavingError
	}

	// Reset registration state so the background service registers again.
	previousRegistrationState := activePeerRegistry.registryRegistrationState
	activePeerRegistry.currentDeviceSettings = registryUpdatedSettings

	// Load or create the credentials needed to serve as coordinator.
	if registryIsCoordinator {
		if coordinatorPKIError := activePeerRegistry.ensurePKILocked(); coordinatorPKIError != nil {
			return coordinatorPKIError
		}
	}

	activePeerRegistry.pendingPairingCode = registryPairingCode
	activePeerRegistry.pairingRetryPaused = false
	activePeerRegistry.pairingAttemptsRemaining = 5
	activePeerRegistry.pairingLockoutExpiry = time.Time{}
	activePeerRegistry.registryGenerationValue++
	activePeerRegistry.hasCoordinatorRegistration = false
	activePeerRegistry.registryRegistrationState = RegistrationRegistering
	activePeerRegistry.registryLastError = "Registering..."

	// Leave an address-less client inactive until the user selects a coordinator.
	if !registryIsCoordinator && registryCoordinatorAddress == "" {
		activePeerRegistry.registryRegistrationState = RegistrationNotConfigured
		activePeerRegistry.pairingRetryPaused = false
		activePeerRegistry.registryLastError = "Choose a coordinator to connect"
	} else if !registryIsCoordinator && registryPairingCode == "" && (registryUpdatedSettings.DeviceID == "" || previousRegistrationState == RegistrationRevoked) {
		activePeerRegistry.registryRegistrationState = RegistrationPairingNeeded
		activePeerRegistry.pairingRetryPaused = true
		activePeerRegistry.registryLastError = "A pairing code is required"
	}

	activePeerRegistry.registrationRetryDelay = 5 * time.Second
	activePeerRegistry.nextRegistrationAttempt = time.Time{}
	activePeerRegistry.failedReconnectCount = 0

	// Wake the background service without blocking if it is already awake.
	select {
	case activePeerRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	// Return after the new configuration is saved and queued.
	return nil
}

// Disconnect pauses client registration and heartbeats without erasing saved certificates or DeviceID.
// Disconnect pauses coordinator communication for a client while preserving
// its saved identity and certificates so it can reconnect without re-pairing.
func (activePeerRegistry *DeviceRegistry) Disconnect() error {
	activePeerRegistry.registryMutexValue.Lock()
	defer activePeerRegistry.registryMutexValue.Unlock()
	if activePeerRegistry.currentDeviceSettings.Coordinator {
		return fmt.Errorf("disconnect is only available in client mode")
	}

	if activePeerRegistry.currentDeviceSettings.CoordinatorAddress == "" && activePeerRegistry.currentDeviceSettings.DeviceID == "" {
		return fmt.Errorf("not connected to a coordinator")
	}

	activePeerRegistry.pairingRetryPaused = true
	activePeerRegistry.hasCoordinatorRegistration = false
	activePeerRegistry.registryRegistrationState = RegistrationDisconnected
	activePeerRegistry.registryLastError = "Disconnected from coordinator"
	activePeerRegistry.registryGenerationValue++
	select {
	case activePeerRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	return nil
}

// RestoreClientOrReset switches back to Client mode and restores any saved Client pairing
// credentials as Disconnected so the user can reconnect without re-entering a pairing code.
// RestoreClientOrReset restores a previously saved client identity when valid
// TLS material is still available; otherwise it falls back to a clean client state.
func (orResetRegistry *DeviceRegistry) RestoreClientOrReset() error {
	orResetRegistry.registryMutexValue.Lock()
	if orResetRegistry.currentDeviceSettings.Coordinator {
		orResetRegistry.registryMutexValue.Unlock()
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	if !orResetRegistry.currentDeviceSettings.Coordinator && orResetRegistry.currentDeviceSettings.CoordinatorAddress != "" && orResetRegistry.currentDeviceSettings.DeviceID != "" {
		orResetRegistry.registryMutexValue.Unlock()
		return nil
	}

	savedClientSaved := orResetRegistry.currentDeviceSettings.SavedClient
	if savedClientSaved == nil || savedClientSaved.CoordinatorAddress == "" || savedClientSaved.DeviceID == "" {
		orResetRegistry.registryMutexValue.Unlock()
		return orResetRegistry.Configure(false, "", "")
	}

	if !orResetRegistry.restoreClientCredentials(savedClientSaved.DeviceID, savedClientSaved.CAFingerprint) {
		registryUpdatedSettings := orResetRegistry.currentDeviceSettings
		registryUpdatedSettings.SavedClient = nil
		_ = orResetRegistry.saveSettingsLocked(registryUpdatedSettings)
		orResetRegistry.currentDeviceSettings = registryUpdatedSettings
		orResetRegistry.clearSavedCredentials()
		orResetRegistry.registryMutexValue.Unlock()
		return orResetRegistry.Configure(false, "", "")
	}

	registeredUpdatedSettings := orResetRegistry.currentDeviceSettings
	registeredUpdatedSettings.Coordinator = false
	registeredUpdatedSettings.CoordinatorAddress = savedClientSaved.CoordinatorAddress
	registeredUpdatedSettings.DeviceID = savedClientSaved.DeviceID
	registeredUpdatedSettings.CoordinatorID = savedClientSaved.CoordinatorID
	registeredUpdatedSettings.CAFingerprint = savedClientSaved.CAFingerprint
	orResetRegistry.activePairingCode = ""
	orResetRegistry.pairingCodeExpiry = time.Time{}
	orResetRegistry.pairingAttemptHistory = make(map[string]pairingAttemptState)
	if saveSettingsError := orResetRegistry.saveSettingsLocked(registeredUpdatedSettings); saveSettingsError != nil {
		orResetRegistry.registryMutexValue.Unlock()
		return saveSettingsError
	}

	orResetRegistry.currentDeviceSettings = registeredUpdatedSettings
	orResetRegistry.pendingPairingCode = ""
	orResetRegistry.pairingRetryPaused = true
	orResetRegistry.failedReconnectCount = 0
	orResetRegistry.hasCoordinatorRegistration = false
	orResetRegistry.registryRegistrationState = RegistrationDisconnected
	orResetRegistry.registryLastError = "Disconnected from coordinator"
	orResetRegistry.registryGenerationValue++
	select {
	case orResetRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	orResetRegistry.registryMutexValue.Unlock()
	return nil
}

// ForgetClientRegistration clears both active and backed-up client registration data.
// ForgetClientRegistration removes both the active client configuration and
// any backed-up client identity/TLS material before resetting client mode.
func (clientRegistrationRegistry *DeviceRegistry) ForgetClientRegistration() error {
	clientRegistrationRegistry.registryMutexValue.Lock()
	registryUpdatedSettings := clientRegistrationRegistry.currentDeviceSettings
	registryUpdatedSettings.SavedClient = nil
	_ = clientRegistrationRegistry.saveSettingsLocked(registryUpdatedSettings)
	clientRegistrationRegistry.currentDeviceSettings = registryUpdatedSettings
	clientRegistrationRegistry.clearSavedCredentials()
	clientRegistrationRegistry.registryMutexValue.Unlock()
	return clientRegistrationRegistry.Configure(false, "", "")
}

// StopCoordinator ends the active coordinator session and returns the node to an unstarted state.
// StopCoordinator ends coordinator mode, clears temporary pairing state, and
// returns the registry to an unconfigured state without changing unrelated settings.
func (stopCoordinatorRegistry *DeviceRegistry) StopCoordinator() error {
	stopCoordinatorRegistry.registryMutexValue.Lock()
	defer stopCoordinatorRegistry.registryMutexValue.Unlock()
	if !stopCoordinatorRegistry.currentDeviceSettings.Coordinator {
		return fmt.Errorf("coordinator mode is not currently active")
	}

	registryUpdatedSettings := stopCoordinatorRegistry.currentDeviceSettings
	registryUpdatedSettings.Coordinator = false
	registryUpdatedSettings.CoordinatorAddress = ""
	if saveSettingsError := stopCoordinatorRegistry.saveSettingsLocked(registryUpdatedSettings); saveSettingsError != nil {
		return saveSettingsError
	}

	stopCoordinatorRegistry.currentDeviceSettings = registryUpdatedSettings
	stopCoordinatorRegistry.activePairingCode = ""
	stopCoordinatorRegistry.pairingCodeExpiry = time.Time{}
	stopCoordinatorRegistry.pairingAttemptHistory = make(map[string]pairingAttemptState)
	stopCoordinatorRegistry.pendingPairingCode = ""
	stopCoordinatorRegistry.pairingRetryPaused = false
	stopCoordinatorRegistry.hasCoordinatorRegistration = false
	stopCoordinatorRegistry.registryRegistrationState = RegistrationNotConfigured
	stopCoordinatorRegistry.registryLastError = "Coordinator session ended"
	stopCoordinatorRegistry.registryGenerationValue++
	select {
	case stopCoordinatorRegistry.registryWakeSignal <- struct{}{}:
	default:
	}

	return nil
}

// This public registry status snapshot was implemented by Rabindra Neupane.
// Status returns a thread-safe public snapshot without exposing the private
// registration key.
func (activePeerRegistry *DeviceRegistry) Status() RegistrationStatus {
	// Lock settings while creating a consistent public snapshot.
	activePeerRegistry.registryMutexValue.Lock()
	defer activePeerRegistry.registryMutexValue.Unlock()
	registryCoordinatorAddress := activePeerRegistry.currentDeviceSettings.CoordinatorAddress

	// Show this device's address when it is acting as coordinator.
	if activePeerRegistry.currentDeviceSettings.Coordinator {
		registryCoordinatorAddress = activePeerRegistry.localBindAddress
	}

	// Return a public copy without the private registration key.
	retryInSeconds := 0
	if activePeerRegistry.nextRegistrationAttempt.After(time.Now()) {
		retryInSeconds = int(time.Until(activePeerRegistry.nextRegistrationAttempt).Round(time.Second) / time.Second)
		if retryInSeconds < 1 {
			retryInSeconds = 1
		}
	}

	pairingBlockedUntil := ""
	if activePeerRegistry.pairingLockoutExpiry.After(time.Now()) {
		pairingBlockedUntil = activePeerRegistry.pairingLockoutExpiry.UTC().Format(time.RFC3339)
	}

	registryPairingMinutes := activePeerRegistry.currentDeviceSettings.PairingMinutes
	if registryPairingMinutes != 1 && registryPairingMinutes != 2 && registryPairingMinutes != 5 {
		registryPairingMinutes = 2
	}

	return RegistrationStatus{DeviceID: activePeerRegistry.currentDeviceSettings.DeviceID, DeviceName: activePeerRegistry.currentDisplayName, LocalAddress: activePeerRegistry.localBindAddress, Coordinator: activePeerRegistry.currentDeviceSettings.Coordinator, CoordinatorAddress: registryCoordinatorAddress, Configured: activePeerRegistry.currentDeviceSettings.Coordinator || registryCoordinatorAddress != "", Registered: activePeerRegistry.hasCoordinatorRegistration, State: string(activePeerRegistry.registryRegistrationState), RetryInSeconds: retryInSeconds, PairingAttemptsRemaining: activePeerRegistry.pairingAttemptsRemaining, PairingBlockedUntil: pairingBlockedUntil, LastError: activePeerRegistry.registryLastError, Discoverable: !activePeerRegistry.currentDeviceSettings.HiddenFromDiscovery, PairingMinutes: registryPairingMinutes}
}

// SetCoordinatorOptions updates custom device name, LAN discovery visibility, and pairing code timer.
// SetCoordinatorOptions updates the coordinator's public display name, LAN
// discovery visibility, and pairing-window duration, then persists the changes.
func (coordinatorOptionsRegistry *DeviceRegistry) SetCoordinatorOptions(registryCustomName string, coordinatorOptionsDiscoverable bool, registryPairingMinutes int) error {
	registryTrimmedName := strings.TrimSpace(registryCustomName)
	if len(registryTrimmedName) > 255 {
		return fmt.Errorf("coordinator name must be 255 characters or fewer")
	}

	if registryPairingMinutes != 1 && registryPairingMinutes != 2 && registryPairingMinutes != 5 {
		registryPairingMinutes = 2
	}

	registryResolvedName := registryTrimmedName
	if registryResolvedName == "" {
		registryHostName, operationHostnameError := os.Hostname()
		if operationHostnameError != nil {
			return operationHostnameError
		}
		registryResolvedName = registryHostName
	}

	coordinatorOptionsRegistry.registryMutexValue.Lock()
	defer coordinatorOptionsRegistry.registryMutexValue.Unlock()

	registryUpdatedSettings := coordinatorOptionsRegistry.currentDeviceSettings
	registryUpdatedSettings.CustomName = registryTrimmedName
	registryUpdatedSettings.HiddenFromDiscovery = !coordinatorOptionsDiscoverable
	registryUpdatedSettings.PairingMinutes = registryPairingMinutes
	if saveSettingsError := coordinatorOptionsRegistry.saveSettingsLocked(registryUpdatedSettings); saveSettingsError != nil {
		return saveSettingsError
	}

	coordinatorOptionsRegistry.currentDeviceSettings = registryUpdatedSettings
	coordinatorOptionsRegistry.currentDisplayName = registryResolvedName
	if registryUpdatedSettings.Coordinator && registryUpdatedSettings.DeviceID != "" && coordinatorOptionsRegistry.registryDatabaseValue != nil {
		_, _ = coordinatorOptionsRegistry.registryDatabaseValue.Exec("UPDATE device_registry SET name = ? WHERE device_id = ?", registryResolvedName, registryUpdatedSettings.DeviceID)
	}

	return nil
}

// DeviceRegistry shutdown handling was implemented by Rabindra Neupane.
// Close stops the heartbeat service and waits for its goroutine to finish.
func (activePeerRegistry *DeviceRegistry) Close() {
	// Stop the service and wait for its completion signal.
	activePeerRegistry.registryCancelService()
	<-activePeerRegistry.registryDoneSignal
}

// Coordinator HTTP route registration was implemented by Rabindra Neupane.
// Handler groups the coordinator's registration, heartbeat, and device-list routes.
func (activePeerRegistry *DeviceRegistry) Handler() http.Handler {
	// Create one router for registration, heartbeat, and device-list requests.
	registryDeviceRoutes := http.NewServeMux()

	// Route initial registrations through the shared registration handler.
	registryDeviceRoutes.HandleFunc("/devices/register", func(registryResponseWriter http.ResponseWriter, registryHTTPRequest *http.Request) {
		activePeerRegistry.handleDeviceRegistration(registryResponseWriter, registryHTTPRequest, false)
	})

	// Route heartbeat updates through the same handler with heartbeat checks enabled.
	registryDeviceRoutes.HandleFunc("/devices/heartbeat", func(registeredResponseWriter http.ResponseWriter, registeredHTTPRequest *http.Request) {
		activePeerRegistry.handleDeviceRegistration(registeredResponseWriter, registeredHTTPRequest, true)
	})

	// Route device-list reads to the coordinator device handler.
	registryDeviceRoutes.HandleFunc("/devices", activePeerRegistry.handleDeviceList)

	// Route immediate coordinator revocation pushes to registered peers.
	registryDeviceRoutes.HandleFunc("/devices/revocations", activePeerRegistry.handlePeerRevocations)

	// Return the completed device registry router.
	return registryDeviceRoutes
}

// Coordinator registration and heartbeat request handling were implemented by Rabindra Neupane.
// handleDeviceRegistration validates a coordinator request and derives the peer IP
// from the connection instead of trusting an address supplied in JSON.
func (deviceRegistrationRegistry *DeviceRegistry) handleDeviceRegistration(registryResponseWriter http.ResponseWriter, registryHTTPRequest *http.Request, deviceRegistrationHeartbeat bool) {
	// Validate that registration updates use POST.
	if registryHTTPRequest.Method != http.MethodPost {
		registryResponseWriter.Header().Set("Allow", "POST")
		http.Error(registryResponseWriter, "Only POST requests are allowed", 405)
		return
	}

	if deviceRegistrationHeartbeat {
		if _, hasPeerCert := VerifiedPeerDeviceID(registryHTTPRequest); !hasPeerCert {
			writeCoordinatorError(registryResponseWriter, &coordinatorRequestError{
				Code:       coordinatorErrorAuthentication,
				Message:    "valid mutual TLS client certificate is required",
				StatusCode: http.StatusUnauthorized,
			})
			return
		}
	}

	// Read and preserve the exact body covered by the request signature.
	registryRequestBody, readAuthenticationError := readAuthenticationBody(registryResponseWriter, registryHTTPRequest)
	if readAuthenticationError != nil {
		http.Error(registryResponseWriter, "Invalid registration request", http.StatusBadRequest)
		return
	}

	// Decode one strict registration request from the device.
	var deviceRegistrationRegistration deviceRegistrationRequest
	if requestReadingError := readTransferJSON(registryResponseWriter, registryHTTPRequest, &deviceRegistrationRegistration); requestReadingError != nil {
		http.Error(registryResponseWriter, "Invalid registration request", 400)
		return
	}

	// Validate the common device identity, name, and port fields.
	if deviceRegistrationRegistration.Name == "" || len(deviceRegistrationRegistration.Name) > 255 || deviceRegistrationRegistration.Port < 1 || deviceRegistrationRegistration.Port > 65535 {
		http.Error(registryResponseWriter, "Invalid device registration fields", 400)
		return
	}

	// Authenticate heartbeats with the secret already assigned to this device.
	if deviceRegistrationHeartbeat {
		if _, heartbeatAuthenticationError := deviceRegistrationRegistry.authenticateRegisteredRequest(registryHTTPRequest, registryRequestBody, deviceRegistrationRegistration.DeviceID); heartbeatAuthenticationError != nil {
			var registryClassifiedError *coordinatorRequestError
			if errors.As(heartbeatAuthenticationError, &registryClassifiedError) {
				writeCoordinatorError(registryResponseWriter, registryClassifiedError)
			} else {
				writeCoordinatorError(registryResponseWriter, &coordinatorRequestError{Code: coordinatorErrorAuthentication, Message: heartbeatAuthenticationError.Error(), StatusCode: http.StatusUnauthorized})
			}
			return
		}
	} else {
		// Validate the installation secret included only during registration.
		registryRegistrationKey, keyDecodingError := hex.DecodeString(deviceRegistrationRegistration.RegistrationKey)
		if keyDecodingError != nil || len(registryRegistrationKey) != 16 {
			http.Error(registryResponseWriter, "Invalid device registration fields", http.StatusBadRequest)
			return
		}

		// Require the header identity and body identity to describe the same device.
		if registryHTTPRequest.Header.Get(deviceIDHeader) != deviceRegistrationRegistration.DeviceID {
			http.Error(registryResponseWriter, "Registration identity does not match the signed request", http.StatusUnauthorized)
			return
		}

		if registrationSignatureError := verifyRequestSignature(registryHTTPRequest, registryRequestBody, deviceRegistrationRegistration.RegistrationKey); registrationSignatureError != nil {
			http.Error(registryResponseWriter, registrationSignatureError.Error(), http.StatusUnauthorized)
			return
		}

		registryRegistrationPrincipal := deviceRegistrationRegistration.DeviceID
		if registryRegistrationPrincipal == "" {
			registryRegistrationPrincipal = deviceRegistrationRegistration.RegistrationKey
		}

		if nonceRecordingError := deviceRegistrationRegistry.rememberRequestNonce(registryRegistrationPrincipal, registryHTTPRequest.Header.Get(pairingNonceHeader)); nonceRecordingError != nil {
			http.Error(registryResponseWriter, nonceRecordingError.Error(), http.StatusUnauthorized)
			return
		}
	}

	// Read the peer IP from the network connection instead of trusting JSON.
	registryDeviceIP, _, addressParsingError := net.SplitHostPort(registryHTTPRequest.RemoteAddr)
	if addressParsingError != nil {
		http.Error(registryResponseWriter, "Cannot determine peer IP", 400)
		return
	}

	// Create or refresh the registered device in coordinator storage.
	registryRegisteredDevice, deviceRegistrationError := deviceRegistrationRegistry.acceptDeviceRegistration(registryHTTPRequest.Context(), deviceRegistrationRegistration, registryDeviceIP, deviceRegistrationHeartbeat)
	if deviceRegistrationError != nil {
		var registeredClassifiedError *coordinatorRequestError
		if errors.As(deviceRegistrationError, &registeredClassifiedError) {
			writeCoordinatorError(registryResponseWriter, registeredClassifiedError)
		} else {
			writeCoordinatorError(registryResponseWriter, &coordinatorRequestError{Code: coordinatorErrorUnavailable, Message: deviceRegistrationError.Error(), StatusCode: http.StatusServiceUnavailable})
		}
		return
	}

	// Respond with the stable identity and signed peer certificate.
	writeTransferJSON(registryResponseWriter, registryRegisteredDevice)
}

// Authorization-snapshot loading was implemented by Rabindra Neupane.
// loadAuthorizationLocked reads all active and revoked device IDs so peers stay synced.
func (authorizationLockedRegistry *DeviceRegistry) loadAuthorizationLocked() ([]string, []string) {
	// Prepare independent lists for authorized and revoked IDs.
	registryAuthorizedList := make([]string, 0)
	registryRevokedList := make([]string, 0)
	if authorizationLockedRegistry.registryDatabaseValue == nil {
		return registryAuthorizedList, registryRevokedList
	}

	if registryDeviceRows, databaseQueryError := authorizationLockedRegistry.registryDatabaseValue.Query("SELECT device_id FROM device_registry ORDER BY device_id"); databaseQueryError == nil {
		for registryDeviceRows.Next() {
			var registryDeviceID string
			if registryDeviceRows.Scan(&registryDeviceID) == nil {
				registryAuthorizedList = append(registryAuthorizedList, registryDeviceID)
			}
		}
		if registryDeviceRows.Err() != nil {
			registryAuthorizedList = registryAuthorizedList[:0]
		}
		registryDeviceRows.Close()
	}

	if registryRevokedRows, operationQueryError := authorizationLockedRegistry.registryDatabaseValue.Query("SELECT device_id FROM revoked_devices ORDER BY device_id"); operationQueryError == nil {
		for registryRevokedRows.Next() {
			var peerDeviceID string
			if registryRevokedRows.Scan(&peerDeviceID) == nil {
				registryRevokedList = append(registryRevokedList, peerDeviceID)
			}
		}
		if registryRevokedRows.Err() != nil {
			registryRevokedList = registryRevokedList[:0]
		}
		registryRevokedRows.Close()
	}

	return registryAuthorizedList, registryRevokedList
}

// Authorization-snapshot application was implemented by Rabindra Neupane.
// applyAuthorizationSnapshot updates this peer's local allowed and revoked device lists.
func (authorizationSnapshotRegistry *DeviceRegistry) applyAuthorizationSnapshot(authorizedIDs, revokedIDs []string) {
	// Replace the authorization snapshot under the registry lock.
	authorizationSnapshotRegistry.registryMutexValue.Lock()
	defer authorizationSnapshotRegistry.registryMutexValue.Unlock()
	if authorizedIDs != nil {
		registryNextAuthorized := make(map[string]bool, len(authorizedIDs))
		for _, registryDeviceID := range authorizedIDs {
			registryNextAuthorized[registryDeviceID] = true
		}
		authorizationSnapshotRegistry.authorizedPeerDs = registryNextAuthorized
	}

	if revokedIDs != nil {
		registryNextRevoked := make(map[string]bool, len(revokedIDs))
		for _, peerDeviceID := range revokedIDs {
			registryNextRevoked[peerDeviceID] = true
			delete(authorizationSnapshotRegistry.authorizedPeerDs, peerDeviceID)
		}
		authorizationSnapshotRegistry.revokedPeerDs = registryNextRevoked
	}
}

// snapshotPeersLocked gathers reachable sync targets while the registry lock is held.
// snapshotPeersLocked returns currently reachable peers from this coordinator
// while excluding itself and devices whose heartbeat is too old.
func (peersLockedRegistry *DeviceRegistry) snapshotPeersLocked() []Device {
	// Start with an empty destination list before querying for online peers.
	registryOnlinePeers := make([]Device, 0)
	if peersLockedRegistry.registryDatabaseValue == nil || !peersLockedRegistry.currentDeviceSettings.Coordinator {
		return registryOnlinePeers
	}

	registryOfflineCutoff := time.Now().Add(-30 * time.Second).UnixNano()
	registryDeviceRows, databaseQueryError := peersLockedRegistry.registryDatabaseValue.Query("SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY device_id")
	if databaseQueryError != nil {
		return registryOnlinePeers
	}

	defer registryDeviceRows.Close()
	for registryDeviceRows.Next() {
		var registryPeerDevice Device
		var registryLastSeen int64
		if registryDeviceRows.Scan(&registryPeerDevice.DeviceID, &registryPeerDevice.DeviceName, &registryPeerDevice.DeviceIP, &registryPeerDevice.DevicePort, &registryLastSeen) != nil {
			continue
		}

		if registryPeerDevice.DeviceID != peersLockedRegistry.currentDeviceSettings.DeviceID && registryLastSeen >= registryOfflineCutoff && registryLastSeen >= peersLockedRegistry.registryStartedCount {
			registryOnlinePeers = append(registryOnlinePeers, registryPeerDevice)
		}
	}

	if registryDeviceRows.Err() != nil {
		return nil
	}

	return registryOnlinePeers
}

// Immediate revocation broadcasting was implemented by Rabindra Neupane.
// notifyPeersRevocation notifies online peers right away when a device is revoked.
func (peersRevocationRegistry *DeviceRegistry) notifyPeersRevocation(peersRevocationPeers []Device, authorizedIDs, revokedIDs []string) {
	// Skip sending a revocation notice when there are no peers to receive it.
	if len(peersRevocationPeers) == 0 {
		return
	}

	registryNoticePayload, jsonEncodingError := json.Marshal(deviceRevocationNotice{
		AuthorizedDeviceIDs: authorizedIDs,
		RevokedDeviceIDs:    revokedIDs,
	})
	if jsonEncodingError != nil {
		return
	}

	registryParentContext := peersRevocationRegistry.registryServiceContext
	if registryParentContext == nil {
		registryParentContext = context.Background()
	}

	registryRequestContext, registryCancelBroadcast := context.WithTimeout(registryParentContext, 500*time.Millisecond)
	defer registryCancelBroadcast()
	registryCoordinatorClient := peersRevocationRegistry.CoordinatorHTTPClient()

	var broadcastWaitGroup sync.WaitGroup
	for _, selectedRemotePeer := range peersRevocationPeers {
		if selectedRemotePeer.DeviceIP == "" || selectedRemotePeer.DevicePort < 1 {
			continue
		}

		broadcastWaitGroup.Add(1)
		go func(registryTargetDevice Device) {
			defer broadcastWaitGroup.Done()
			registryRevocationURL := "https://" + net.JoinHostPort(registryTargetDevice.DeviceIP, strconv.Itoa(registryTargetDevice.DevicePort)) + "/devices/revocations"
			registryRevocationRequest, requestBuildError := http.NewRequestWithContext(registryRequestContext, http.MethodPost, registryRevocationURL, bytes.NewReader(registryNoticePayload))
			if requestBuildError != nil {
				return
			}
			registryRevocationRequest.Header.Set("Content-Type", "application/json")
			registryRevocationResponse, requestSendError := registryCoordinatorClient.Do(registryRevocationRequest)
			if requestSendError == nil {
				registryRevocationResponse.Body.Close()
			}
		}(selectedRemotePeer)
	}

	broadcastWaitGroup.Wait()
}

// Peer revocation update handling was implemented by Rabindra Neupane.
// handlePeerRevocations saves revocation updates pushed directly by our pinned coordinator.
func (peerRevocationsRegistry *DeviceRegistry) handlePeerRevocations(registryResponseWriter http.ResponseWriter, registryHTTPRequest *http.Request) {
	// Accept only POST requests for revocation updates.
	if registryHTTPRequest.Method != http.MethodPost {
		registryResponseWriter.Header().Set("Allow", http.MethodPost)
		http.Error(registryResponseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}

	certificateDeviceID, hasPeerCert := VerifiedPeerDeviceID(registryHTTPRequest)
	if !hasPeerCert {
		http.Error(registryResponseWriter, "Valid mutual TLS client certificate required", http.StatusUnauthorized)
		return
	}

	peerRevocationsRegistry.registryMutexValue.Lock()
	expectedCoordinatorID := peerRevocationsRegistry.currentDeviceSettings.CoordinatorID
	peerRevocationsRegistry.registryMutexValue.Unlock()
	if expectedCoordinatorID == "" || certificateDeviceID != expectedCoordinatorID {
		http.Error(registryResponseWriter, "Only the pinned coordinator may push revocations", http.StatusUnauthorized)
		return
	}

	var peerUpdateNotice deviceRevocationNotice
	if readTransferError := readTransferJSON(registryResponseWriter, registryHTTPRequest, &peerUpdateNotice); readTransferError != nil {
		http.Error(registryResponseWriter, "Invalid revocation notice", http.StatusBadRequest)
		return
	}

	peerRevocationsRegistry.applyAuthorizationSnapshot(peerUpdateNotice.AuthorizedDeviceIDs, peerUpdateNotice.RevokedDeviceIDs)
	writeTransferJSON(registryResponseWriter, struct {
		Updated bool `json:"updated"`
	}{true})
}

// Coordinator-side device registration was implemented by Rabindra Neupane.
// acceptDeviceRegistration creates a stable device ID for a new device or refreshes its info and certificate.
func (deviceRegistrationRegistry *DeviceRegistry) acceptDeviceRegistration(registryRequestContext context.Context, deviceRegistrationRegistration deviceRegistrationRequest, registryDeviceIP string, deviceRegistrationHeartbeat bool) (deviceRegistrationResponse, error) {
	deviceRegistrationRegistry.registryMutexValue.Lock()
	defer deviceRegistrationRegistry.registryMutexValue.Unlock()
	if !deviceRegistrationRegistry.currentDeviceSettings.Coordinator {
		return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorErrorUnavailable, Message: "this device is not the coordinator", StatusCode: http.StatusServiceUnavailable}
	}

	if coordinatorPKIError := deviceRegistrationRegistry.ensurePKILocked(); coordinatorPKIError != nil {
		return deviceRegistrationResponse{}, coordinatorPKIError
	}

	deviceRegistrationRegistry.peerTLSMutex.RLock()
	registryCACertificate := deviceRegistrationRegistry.coordinatorRootCert
	caPrivateKey := deviceRegistrationRegistry.coordinatorSigningKey
	caCertPEM := deviceRegistrationRegistry.coordinatorCertificatePEM
	registeredCAFingerprint := deviceRegistrationRegistry.registryCAFingerprint
	deviceRegistrationRegistry.peerTLSMutex.RUnlock()

	// Look up an existing device by its private registration key or assigned ID.
	var registryDeviceID string
	var registrationLookupError error
	if deviceRegistrationHeartbeat {
		var registryRevokedCount int
		if revokedQueryError := deviceRegistrationRegistry.registryDatabaseValue.QueryRowContext(registryRequestContext, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", deviceRegistrationRegistration.DeviceID).Scan(&registryRevokedCount); revokedQueryError == nil && registryRevokedCount > 0 {
			return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
		}
		registrationLookupError = deviceRegistrationRegistry.registryDatabaseValue.QueryRowContext(registryRequestContext, "SELECT device_id FROM device_registry WHERE device_id=?", deviceRegistrationRegistration.DeviceID).Scan(&registryDeviceID)
	} else {
		registrationLookupError = deviceRegistrationRegistry.registryDatabaseValue.QueryRowContext(registryRequestContext, "SELECT device_id FROM device_registry WHERE registration_key=?", deviceRegistrationRegistration.RegistrationKey).Scan(&registryDeviceID)
	}

	if deviceRegistrationHeartbeat && (registrationLookupError == sql.ErrNoRows || (registrationLookupError == nil && registryDeviceID != deviceRegistrationRegistration.DeviceID)) {
		return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
	}

	if registrationLookupError != nil && registrationLookupError != sql.ErrNoRows {
		return deviceRegistrationResponse{}, registrationLookupError
	}

	registryLocalCoordinator := deviceRegistrationRegistration.RegistrationKey == deviceRegistrationRegistry.currentDeviceSettings.RegistrationKey
	newRemoteRegistration := false
	if registrationLookupError == sql.ErrNoRows {
		registryPairingActive := deviceRegistrationRegistry.pairingCodeExpiry.After(time.Now())
		if !registryLocalCoordinator {
			if pairingBlockUntil := deviceRegistrationRegistry.pairingDeadlineLocked(registryDeviceIP); pairingBlockUntil.After(time.Now()) {
				return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingBlocked, Message: "too many incorrect pairing attempts", AttemptsRemaining: 0, RetryAt: pairingBlockUntil.UTC().Format(time.RFC3339), StatusCode: http.StatusTooManyRequests}
			}
			if !registryPairingActive {
				return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingRequired, Message: "coordinator pairing is closed or expired", StatusCode: http.StatusForbidden}
			}
			if !pairingCodeMatches(deviceRegistrationRegistration.PairingCode, deviceRegistrationRegistry.activePairingCode) {
				registryAttemptsRemaining, pairingBlockUntil := deviceRegistrationRegistry.recordFailureLocked(registryDeviceIP)
				if pairingBlockUntil.After(time.Now()) {
					return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingBlocked, Message: "too many incorrect pairing attempts", AttemptsRemaining: 0, RetryAt: pairingBlockUntil.UTC().Format(time.RFC3339), StatusCode: http.StatusTooManyRequests}
				}
				return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingInvalid, Message: "pairing code is incorrect", AttemptsRemaining: registryAttemptsRemaining, StatusCode: http.StatusForbidden}
			}
		}

		var tokenGenerationError error
		registryDeviceID, tokenGenerationError = newDeviceToken()
		if tokenGenerationError != nil {
			return deviceRegistrationResponse{}, tokenGenerationError
		}
		newRemoteRegistration = !registryLocalCoordinator
	} else if !deviceRegistrationHeartbeat && deviceRegistrationRegistration.DeviceID != "" {
		var registeredRevokedCount int
		if revokedQueryError := deviceRegistrationRegistry.registryDatabaseValue.QueryRowContext(registryRequestContext, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", registryDeviceID).Scan(&registeredRevokedCount); revokedQueryError == nil && registeredRevokedCount > 0 {
			return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
		}
	}

	var peerCertPEM string
	if !registryLocalCoordinator && !deviceRegistrationHeartbeat && strings.TrimSpace(deviceRegistrationRegistration.CSRPEM) == "" {
		return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorErrorAuthentication, Message: "device certificate signing request is required", StatusCode: http.StatusBadRequest}
	}

	if strings.TrimSpace(deviceRegistrationRegistration.CSRPEM) != "" {
		signedCertPEM, _, csrSignError := signPeerCSR(registryCACertificate, caPrivateKey, []byte(deviceRegistrationRegistration.CSRPEM), registryDeviceID, registryDeviceIP, deviceRegistrationRegistration.Name)
		if csrSignError != nil {
			return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorErrorAuthentication, Message: csrSignError.Error(), StatusCode: http.StatusBadRequest}
		}
		peerCertPEM = signedCertPEM
	}

	lastSeenTime := time.Now().UnixNano()
	var registrationSavingError error
	if deviceRegistrationHeartbeat {
		_, registrationSavingError = deviceRegistrationRegistry.registryDatabaseValue.ExecContext(registryRequestContext, "UPDATE device_registry SET name=?,ip=?,port=?,last_seen=? WHERE device_id=?", deviceRegistrationRegistration.Name, registryDeviceIP, deviceRegistrationRegistration.Port, lastSeenTime, registryDeviceID)
	} else {
		_, registrationSavingError = deviceRegistrationRegistry.registryDatabaseValue.ExecContext(registryRequestContext, `INSERT INTO device_registry (registration_key,device_id,name,ip,port,last_seen)
			VALUES (?,?,?,?,?,?) ON CONFLICT(registration_key) DO UPDATE SET name=excluded.name,
			ip=excluded.ip,port=excluded.port,last_seen=excluded.last_seen`, deviceRegistrationRegistration.RegistrationKey, registryDeviceID, deviceRegistrationRegistration.Name, registryDeviceIP, deviceRegistrationRegistration.Port, lastSeenTime)
	}

	if registrationSavingError != nil {
		return deviceRegistrationResponse{}, registrationSavingError
	}

	if newRemoteRegistration {
		delete(deviceRegistrationRegistry.pairingAttemptHistory, registryDeviceIP)
		_, _ = deviceRegistrationRegistry.registryDatabaseValue.ExecContext(registryRequestContext, "DELETE FROM revoked_devices WHERE device_id=?", registryDeviceID)
		delete(deviceRegistrationRegistry.revokedPeerDs, registryDeviceID)
	}

	if deviceRegistrationRegistry.authorizedPeerDs == nil {
		deviceRegistrationRegistry.authorizedPeerDs = make(map[string]bool)
	}

	deviceRegistrationRegistry.authorizedPeerDs[registryDeviceID] = true
	authorizedIDs, revokedIDs := deviceRegistrationRegistry.loadAuthorizationLocked()

	registryCoordinatorID := deviceRegistrationRegistry.currentDeviceSettings.DeviceID
	if registryCoordinatorID == "" && registryLocalCoordinator {
		registryCoordinatorID = registryDeviceID
	}

	registryRegisteredDevice := Device{
		DeviceID:      registryDeviceID,
		CoordinatorID: registryCoordinatorID,
		CAFingerprint: registeredCAFingerprint,
		DeviceName:    deviceRegistrationRegistration.Name,
		DeviceIP:      registryDeviceIP,
		DevicePort:    deviceRegistrationRegistration.Port,
		DeviceOnline:  true,
		LastSeen:      time.Unix(0, lastSeenTime).UTC().Format(time.RFC3339),
	}

	return deviceRegistrationResponse{
		Device:              registryRegisteredDevice,
		CACertPEM:           caCertPEM,
		CAFingerprint:       registeredCAFingerprint,
		PeerCertPEM:         peerCertPEM,
		AuthorizedDeviceIDs: authorizedIDs,
		RevokedDeviceIDs:    revokedIDs,
	}, nil
}

// Coordinator device-list request handling was implemented by Rabindra Neupane.
// handleDeviceList returns the coordinator's current registered-device view.
func (deviceListRegistry *DeviceRegistry) handleDeviceList(registryResponseWriter http.ResponseWriter, registryHTTPRequest *http.Request) {
	// Validate that device-list requests use GET.
	if registryHTTPRequest.Method != http.MethodGet {
		registryResponseWriter.Header().Set("Allow", "GET")
		http.Error(registryResponseWriter, "Only GET requests are allowed", 405)
		return
	}

	// Require a signed request before exposing the registered-device list.
	if _, listAuthenticationError := deviceListRegistry.authenticateRegisteredRequest(registryHTTPRequest, nil, ""); listAuthenticationError != nil {
		http.Error(registryResponseWriter, listAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Read the latest registered-device list from coordinator storage.
	registryRegisteredDevices, registryReadingError := deviceListRegistry.readRegisteredDevices(registryHTTPRequest.Context())
	if registryReadingError != nil {
		http.Error(registryResponseWriter, registryReadingError.Error(), 503)
		return
	}

	// Respond with the current device list.
	writeTransferJSON(registryResponseWriter, registryRegisteredDevices)
}

// Registered-device availability calculation was implemented by Rabindra Neupane.
// readRegisteredDevices builds the device list and calculates availability from recent
// heartbeats. Entries from a previous coordinator run remain visible but offline.
func (registeredDevicesRegistry *DeviceRegistry) readRegisteredDevices(registryRequestContext context.Context) ([]Device, error) {
	// Lock coordinator state while reading and classifying registrations.
	registeredDevicesRegistry.registryMutexValue.Lock()
	defer registeredDevicesRegistry.registryMutexValue.Unlock()

	// Reject local registry reads when this device is not coordinator.
	if !registeredDevicesRegistry.currentDeviceSettings.Coordinator {
		return nil, fmt.Errorf("this device is not the coordinator")
	}

	// Query all saved devices in a stable display order.
	registryDeviceRows, registryQueryError := registeredDevicesRegistry.registryDatabaseValue.QueryContext(registryRequestContext, "SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY name,device_id")
	if registryQueryError != nil {
		return nil, registryQueryError
	}

	// Close the database rows after the device list is built.
	defer registryDeviceRows.Close()

	// Create the result list and calculate the online cutoff.
	registryRegisteredDevices := make([]Device, 0)

	// Calculate the cutoff used to mark devices offline after missed heartbeats.
	registryOfflineCutoff := time.Now().Add(-30 * time.Second).UnixNano()

	// Read and classify every saved device record.
	for registryDeviceRows.Next() {
		// Scan one database row into a public device record.
		var registeredPeerDevice Device
		var lastSeenTime int64
		if rowScanningError := registryDeviceRows.Scan(&registeredPeerDevice.DeviceID, &registeredPeerDevice.DeviceName, &registeredPeerDevice.DeviceIP, &registeredPeerDevice.DevicePort, &lastSeenTime); rowScanningError != nil {
			return nil, rowScanningError
		}

		// Calculate availability and coordinator role from saved timestamps and IDs.
		registeredPeerDevice.DeviceOnline = lastSeenTime >= registryOfflineCutoff && lastSeenTime >= registeredDevicesRegistry.registryStartedCount
		registeredPeerDevice.LastSeen = time.Unix(0, lastSeenTime).UTC().Format(time.RFC3339)
		registeredPeerDevice.Coordinator = registeredPeerDevice.DeviceID == registeredDevicesRegistry.currentDeviceSettings.DeviceID
		registryRegisteredDevices = append(registryRegisteredDevices, registeredPeerDevice)
	}

	// Return the device list and any final database iteration error.
	return registryRegisteredDevices, registryDeviceRows.Err()
}

// Local/remote registered-device queries were implemented by Rabindra Neupane.
// Devices reads locally when this installation is the coordinator; otherwise it
// asks the configured coordinator for the same device list.
func (activePeerRegistry *DeviceRegistry) Devices() ([]Device, error) {
	// Read the current role and coordinator address.
	registryRegistrationStatus := activePeerRegistry.Status()

	// Limit the local or remote device-list request.
	registryRequestContext, registryCancelRequest := context.WithTimeout(activePeerRegistry.registryServiceContext, 5*time.Second)
	defer registryCancelRequest()

	// Read directly from storage when this device is coordinator.
	if registryRegistrationStatus.Coordinator {
		return activePeerRegistry.readRegisteredDevices(registryRequestContext)
	}

	// Require a coordinator selection before making a remote request.
	if !registryRegistrationStatus.Configured {
		return nil, fmt.Errorf("select a coordinator first")
	}

	// Ask the selected coordinator for its registered-device list.
	var registryRegisteredDevices []Device
	listRequestError := activePeerRegistry.sendRegistryRequest(registryRequestContext, registryRegistrationStatus.CoordinatorAddress, "/devices", nil, &registryRegisteredDevices)
	if listRequestError != nil {
		return nil, listRequestError
	}

	// Return an empty list instead of a nil value when no devices exist.
	if registryRegisteredDevices == nil {
		registryRegisteredDevices = make([]Device, 0)
	}

	// Return the coordinator's validated device list.
	return registryRegisteredDevices, nil
}
