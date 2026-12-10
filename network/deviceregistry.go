// Author: Rabindra Neupane
//
// Device registry, coordinator configuration, pairing, and authorization state.
// This file manages persistent device identity, coordinator/client role changes,
// mTLS-related registry state, registration routes, revocation updates, and
// registered-device discovery for FileSync.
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
	Code              string `json:"code"`
	Message           string `json:"message"`
	AttemptsRemaining int    `json:"attemptsRemaining,omitempty"`
	RetryAt           string `json:"retryAt,omitempty"`
	StatusCode        int    `json:"-"`
}

// This coordinator error helper was implemented by Rabindra Neupane.
// Error returns the readable coordinator failure message.
func (failure *coordinatorError) Error() string {
	// Return the user-facing explanation for the coordinator error.
	return failure.Message
}

// This coordinator error response helper was implemented by Rabindra Neupane.
// writeCoordinatorError sends a bounded JSON error that clients can classify safely.
func writeCoordinatorError(responseWriter http.ResponseWriter, failure *coordinatorError) {
	// Send the coordinator error details as JSON with the matching HTTP status.
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(failure.StatusCode)
	_ = json.NewEncoder(responseWriter).Encode(failure)
}

// The private coordinator registration request model was implemented by Rabindra Neupane.
// registrationRequest is the private registration message exchanged with the
// coordinator. The registration key identifies one FileSync installation.
type registrationRequest struct {
	RegistrationKey string `json:"registrationKey,omitempty"`
	DeviceID        string `json:"deviceId"`
	Name            string `json:"name"`
	Port            int    `json:"port"`
	PairingCode     string `json:"pairingCode,omitempty"`
	CSRPEM          string `json:"csrPem,omitempty"`
}

// registrationResponse returns the assigned device identity together with
// coordinator CA information, an optional signed peer certificate, and the
// latest authorization/revocation snapshot.
type registrationResponse struct {
	Device
	CACertPEM           string   `json:"caCertPem,omitempty"`
	CAFingerprint       string   `json:"caFingerprint,omitempty"`
	PeerCertPEM         string   `json:"peerCertPem,omitempty"`
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds,omitempty"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds,omitempty"`
}

// revocationNotice carries the coordinator's latest authorization state to
// already connected peers after a device is revoked.
type revocationNotice struct {
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds"`
}

// DeviceRegistry and its coordinator/device state management were implemented by Rabindra Neupane.
// DeviceRegistry owns persistent identity, coordinator settings, heartbeat
// state, registered-device queries, mTLS credentials, and chunk-location tracking.
type DeviceRegistry struct {
	chunkLocations           ChunkLocationStore
	chunkIndex               *ChunkFileIndex
	mutex                    sync.Mutex
	tlsMutex                 sync.RWMutex
	database                 *sql.DB
	settings                 DeviceSettings
	configDir                string
	settingsPath             string
	name                     string
	port                     int
	localAddress             string
	registered               bool
	registrationState        RegistrationState
	lastError                string
	retryDelay               time.Duration
	nextAttempt              time.Time
	generation               uint64
	started                  int64
	serviceContext           context.Context
	cancelService            context.CancelFunc
	wakeSignal               chan struct{}
	doneSignal               chan struct{}
	pendingPairingCode       string
	pairingRetryPaused       bool
	reconnectFailures        int
	pairingAttemptsRemaining int
	pairingBlockedUntil      time.Time
	activePairingCode        string
	activePairingUntil       time.Time
	usedNonces               map[string]time.Time
	pairingAttempts          map[string]pairingAttempt
	authorizedDevices        map[string]bool
	revokedDevices           map[string]bool
	caCert                   *x509.Certificate
	caKey                    *ecdsa.PrivateKey
	caCertPEM                string
	caFingerprint            string
	caPool                   *x509.CertPool
	peerKey                  *ecdsa.PrivateKey
	peerCert                 *x509.Certificate
	peerTLSCert              tls.Certificate
	bootstrapCert            tls.Certificate
	transferClient           *http.Client
	coordClient              *http.Client
	chunkClient              *http.Client
}

// This secure device-token generator was implemented by Rabindra Neupane.
// newDeviceToken creates a random lowercase identifier used for registration
// keys and coordinator-assigned device IDs.
func newDeviceToken() (string, error) {
	// Read secure random bytes for a registration key or device ID.
	var token [16]byte
	if _, tokenGenerationError := rand.Read(token[:]); tokenGenerationError != nil {
		return "", tokenGenerationError
	}
	return hex.EncodeToString(token[:]), nil
}

// Device registry startup and configuration loading were implemented by Rabindra Neupane.
// OpenDeviceRegistry keeps keys and certificates in the user's private OS config directory and starts registration.
func OpenDeviceRegistry(applicationContext context.Context, database *sql.DB, _ string, serverPort int) (*DeviceRegistry, error) {
	// Resolve the standard configuration directory before opening the registry.
	configDirectory, configDirectoryError := defaultSecurityConfigDir()
	if configDirectoryError != nil {
		return nil, configDirectoryError
	}
	return OpenDeviceRegistryWithConfigDir(applicationContext, database, configDirectory, serverPort)
}

// This configurable registry initialization path was implemented by Rabindra Neupane.
// OpenDeviceRegistryWithConfigDir initializes DeviceRegistry with credentials stored inside configDirectory.
func OpenDeviceRegistryWithConfigDir(applicationContext context.Context, database *sql.DB, configDirectory string, serverPort int) (*DeviceRegistry, error) {
	if directoryCreationError := os.MkdirAll(configDirectory, 0700); directoryCreationError != nil {
		return nil, fmt.Errorf("create config directory: %w", directoryCreationError)
	}
	_ = os.Chmod(configDirectory, 0700)

	// Load any saved identity and decrypt the local registration key.
	settingsPath := filepath.Join(configDirectory, deviceSettingsFileName)
	deviceSettings := DeviceSettings{}
	settingsData, settingsReadingError := os.ReadFile(settingsPath)
	if settingsReadingError == nil {
		// Read the saved device identity and role before starting the registry.
		if settingsDecodingError := json.Unmarshal(settingsData, &deviceSettings); settingsDecodingError != nil {
			return nil, fmt.Errorf("read device settings: %w", settingsDecodingError)
		}
		if deviceSettings.RegistrationKey != "" {
			plainKey, decryptError := unprotectLocalSecret([]byte(deviceSettings.RegistrationKey))
			if decryptError != nil {
				return nil, fmt.Errorf("unprotect registration key in %s: %w", settingsPath, decryptError)
			}
			deviceSettings.RegistrationKey = string(plainKey)
		}
	} else if !os.IsNotExist(settingsReadingError) {
		return nil, settingsReadingError
	}

	// Create a registration key for a new FileSync installation.
	if deviceSettings.RegistrationKey == "" {
		var tokenGenerationError error
		deviceSettings.RegistrationKey, tokenGenerationError = newDeviceToken()
		if tokenGenerationError != nil {
			return nil, tokenGenerationError
		}
	}

	// Decode and validate the saved registration key.
	decodedKey, registrationKeyDecodingError := hex.DecodeString(deviceSettings.RegistrationKey)
	if registrationKeyDecodingError != nil || len(decodedKey) != 16 {
		return nil, fmt.Errorf("invalid device registration key in %s", settingsPath)
	}

	// Validate a saved remote coordinator address before using it.
	if deviceSettings.CoordinatorAddress != "" {
		if addressValidationError := validateCoordinatorAddress(deviceSettings.CoordinatorAddress); addressValidationError != nil {
			return nil, addressValidationError
		}
	}

	// Read the computer name shown to other registered devices.
	deviceName, deviceHostnameReadingError := os.Hostname()
	if deviceHostnameReadingError != nil {
		return nil, deviceHostnameReadingError
	}

	if customName := strings.TrimSpace(deviceSettings.CustomName); customName != "" {
		deviceName = customName
	}

	// Create a cancellable context for the background registration service.
	serviceContext, cancelService := context.WithCancel(applicationContext)

	// Create the registry with its saved identity and runtime channels.
	initialState := RegistrationNotConfigured
	if deviceSettings.Coordinator || deviceSettings.CoordinatorAddress != "" {
		initialState = RegistrationRegistering
	}

	if !deviceSettings.Coordinator && deviceSettings.CoordinatorAddress != "" && deviceSettings.DeviceID == "" {
		initialState = RegistrationPairingNeeded
	}

	// Open persistent chunk-location storage and revocation table before accepting registry requests.
	chunkLocationStore, chunkLocationStoreOpeningError := newSQLiteChunkLocationStore(database)
	if chunkLocationStoreOpeningError != nil {
		cancelService()
		return nil, chunkLocationStoreOpeningError
	}

	if _, revokedTableError := database.Exec(`CREATE TABLE IF NOT EXISTS revoked_devices (
		device_id TEXT PRIMARY KEY,
		revoked_at INTEGER NOT NULL
	)`); revokedTableError != nil {
		cancelService()
		return nil, fmt.Errorf("create revoked devices table: %w", revokedTableError)
	}

	registry := &DeviceRegistry{
		chunkLocations:           chunkLocationStore,
		database:                 database,
		settings:                 deviceSettings,
		configDir:                configDirectory,
		settingsPath:             settingsPath,
		name:                     deviceName,
		port:                     serverPort,
		started:                  time.Now().UnixNano(),
		serviceContext:           serviceContext,
		cancelService:            cancelService,
		wakeSignal:               make(chan struct{}, 1),
		doneSignal:               make(chan struct{}),
		usedNonces:               make(map[string]time.Time),
		pairingAttempts:          make(map[string]pairingAttempt),
		authorizedDevices:        make(map[string]bool),
		revokedDevices:           make(map[string]bool),
		registrationState:        initialState,
		retryDelay:               5 * time.Second,
		pairingRetryPaused:       initialState == RegistrationPairingNeeded,
		pairingAttemptsRemaining: 5,
	}

	if tlsInitError := registry.initTLSState(); tlsInitError != nil {
		cancelService()
		return nil, fmt.Errorf("initialize mTLS credentials: %w", tlsInitError)
	}

	// Save the complete settings so a new key survives future restarts.
	if settingsSavingError := registry.saveSettingsLocked(deviceSettings); settingsSavingError != nil {
		cancelService()
		return nil, settingsSavingError
	}

	// Start registration and heartbeat work in the background.
	go registry.run()

	// Return the ready registry to the application.
	return registry, nil
}

// SetChunkFileIndex associates the registry with the application's accepted chunk index.
func (registry *DeviceRegistry) SetChunkFileIndex(index *ChunkFileIndex) {
	// Check that the registry exists before replacing its chunk index.
	if registry == nil {
		return
	}

	registry.mutex.Lock()
	registry.chunkIndex = index
	registry.mutex.Unlock()
}

// ChunkFileIndex returns the configured chunk file index, if any.
func (registry *DeviceRegistry) ChunkFileIndex() *ChunkFileIndex {
	// Return no chunk index when the registry is unavailable.
	if registry == nil {
		return nil
	}

	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	return registry.chunkIndex
}

// Persistent device-settings storage was implemented by Rabindra Neupane.
// saveSettingsLocked protects the local registration key, writes the settings
// through a temporary file, and atomically replaces the persistent settings file.
func (registry *DeviceRegistry) saveSettingsLocked(settings DeviceSettings) error {
	persisted := settings
	if persisted.RegistrationKey != "" {
		sealed, err := protectLocalSecret([]byte(persisted.RegistrationKey))
		if err != nil {
			return fmt.Errorf("protect registration key: %w", err)
		}
		persisted.RegistrationKey = string(sealed)
	}

	encoded, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(registry.settingsPath), 0700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(registry.settingsPath), ".filesync-device-*.tmp")
	if err != nil {
		return err
	}

	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}

	_, writeErr := tmp.Write(encoded)
	closeErr := tmp.Close()
	if writeErr != nil {
		return writeErr
	}

	if closeErr != nil {
		return closeErr
	}

	if err := os.Rename(tmp.Name(), registry.settingsPath); err != nil {
		return err
	}

	_ = os.Chmod(registry.settingsPath, 0600)
	return nil
}

// Coordinator-address validation was implemented by Rabindra Neupane.
// validateCoordinatorAddress ensures the coordinator endpoint is a valid host:port string.
func validateCoordinatorAddress(addr string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || host == "" || strings.ContainsAny(host, "/\\?#@ \t\r\n") {
		return fmt.Errorf("enter a coordinator address as IP:port, for example 192.168.1.10:8080")
	}

	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid coordinator port")
	}

	return nil
}

// Coordinator/client role configuration was implemented by Rabindra Neupane.
// Configure transitions the node between coordinator and client modes or updates its coordinator address.
func (registry *DeviceRegistry) Configure(isCoordinator bool, coordinatorAddress string, pairingCode string) error {
	coordinatorAddress = strings.TrimSpace(coordinatorAddress)
	pairingCode = strings.TrimSpace(pairingCode)

	if isCoordinator {
		coordinatorAddress = ""
	} else if coordinatorAddress != "" {
		if err := validateCoordinatorAddress(coordinatorAddress); err != nil {
			return err
		}
	}

	if !isCoordinator && pairingCode != "" {
		if coordinatorAddress == "" {
			return fmt.Errorf("enter a coordinator address before using a pairing code")
		}
		if len(pairingCode) != 6 || strings.Trim(pairingCode, "0123456789") != "" {
			return fmt.Errorf("pairing code must contain six digits")
		}
	}

	// Lock the registry while changing and saving its configuration.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if isCoordinator && !registry.settings.Coordinator && (registry.registered || registry.registrationState == RegistrationRegistered) {
		return fmt.Errorf("disconnect or forget the current coordinator before switching to Coordinator mode")
	}

	if !isCoordinator && registry.settings.Coordinator {
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	// Copy the current settings before applying the requested changes.
	updatedSettings := registry.settings
	roleOrCoordinatorChanged := isCoordinator != updatedSettings.Coordinator || coordinatorAddress != updatedSettings.CoordinatorAddress

	// Preserve paired client credentials when switching to Coordinator so returning to Client doesn't require re-pairing.
	if isCoordinator && !updatedSettings.Coordinator && updatedSettings.CoordinatorAddress != "" && updatedSettings.DeviceID != "" {
		updatedSettings.SavedClient = &SavedClientProfile{
			DeviceID:           updatedSettings.DeviceID,
			CoordinatorID:      updatedSettings.CoordinatorID,
			CAFingerprint:      updatedSettings.CAFingerprint,
			CoordinatorAddress: updatedSettings.CoordinatorAddress,
		}
		registry.backupClientTLSMaterial()
	}

	// Clear the assigned ID when switching to a different coordinator.
	if roleOrCoordinatorChanged {
		updatedSettings.DeviceID = ""
		updatedSettings.CoordinatorID = ""
		updatedSettings.CAFingerprint = ""
		registry.clearPeerTLSMaterial()
		registry.authorizedDevices = make(map[string]bool)
		registry.revokedDevices = make(map[string]bool)
	}

	// Store the selected role and coordinator address in the copied settings.
	updatedSettings.Coordinator, updatedSettings.CoordinatorAddress = isCoordinator, coordinatorAddress

	// Close every coordinator-only pairing window immediately when changing to Client.
	if !isCoordinator {
		registry.activePairingCode = ""
		registry.activePairingUntil = time.Time{}
		registry.pairingAttempts = make(map[string]pairingAttempt)
	}

	// Save the updated settings before exposing them to the running service.
	if settingsSavingError := registry.saveSettingsLocked(updatedSettings); settingsSavingError != nil {
		return settingsSavingError
	}

	// Reset registration state so the background service registers again.
	previousRegistrationState := registry.registrationState
	registry.settings = updatedSettings

	// Load or create the credentials needed to serve as coordinator.
	if isCoordinator {
		if coordinatorPKIError := registry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
			return coordinatorPKIError
		}
	}

	registry.pendingPairingCode = pairingCode
	registry.pairingRetryPaused = false
	registry.pairingAttemptsRemaining = 5
	registry.pairingBlockedUntil = time.Time{}
	registry.generation++
	registry.registered = false
	registry.registrationState = RegistrationRegistering
	registry.lastError = "Registering..."

	// Leave an address-less client inactive until the user selects a coordinator.
	if !isCoordinator && coordinatorAddress == "" {
		registry.registrationState = RegistrationNotConfigured
		registry.pairingRetryPaused = false
		registry.lastError = "Choose a coordinator to connect"
	} else if !isCoordinator && pairingCode == "" && (updatedSettings.DeviceID == "" || previousRegistrationState == RegistrationRevoked) {
		registry.registrationState = RegistrationPairingNeeded
		registry.pairingRetryPaused = true
		registry.lastError = "A pairing code is required"
	}

	registry.retryDelay = 5 * time.Second
	registry.nextAttempt = time.Time{}
	registry.reconnectFailures = 0

	// Wake the background service without blocking if it is already awake.
	select {
	case registry.wakeSignal <- struct{}{}:
	default:
	}

	// Return after the new configuration is saved and queued.
	return nil
}

// Disconnect pauses client registration and heartbeats without erasing saved certificates or DeviceID.
// Disconnect pauses coordinator communication for a client while preserving
// its saved identity and certificates so it can reconnect without re-pairing.
func (registry *DeviceRegistry) Disconnect() error {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if registry.settings.Coordinator {
		return fmt.Errorf("disconnect is only available in client mode")
	}

	if registry.settings.CoordinatorAddress == "" && registry.settings.DeviceID == "" {
		return fmt.Errorf("not connected to a coordinator")
	}

	registry.pairingRetryPaused = true
	registry.registered = false
	registry.registrationState = RegistrationDisconnected
	registry.lastError = "Disconnected from coordinator"
	registry.generation++
	select {
	case registry.wakeSignal <- struct{}{}:
	default:
	}

	return nil
}

// RestoreClientOrReset switches back to Client mode and restores any saved Client pairing
// credentials as Disconnected so the user can reconnect without re-entering a pairing code.
// RestoreClientOrReset restores a previously saved client identity when valid
// TLS material is still available; otherwise it falls back to a clean client state.
func (registry *DeviceRegistry) RestoreClientOrReset() error {
	registry.mutex.Lock()
	if registry.settings.Coordinator {
		registry.mutex.Unlock()
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	if !registry.settings.Coordinator && registry.settings.CoordinatorAddress != "" && registry.settings.DeviceID != "" {
		registry.mutex.Unlock()
		return nil
	}

	saved := registry.settings.SavedClient
	if saved == nil || saved.CoordinatorAddress == "" || saved.DeviceID == "" {
		registry.mutex.Unlock()
		return registry.Configure(false, "", "")
	}

	if !registry.restoreClientTLSMaterial(saved.DeviceID, saved.CAFingerprint) {
		updatedSettings := registry.settings
		updatedSettings.SavedClient = nil
		_ = registry.saveSettingsLocked(updatedSettings)
		registry.settings = updatedSettings
		registry.clearSavedClientTLSMaterial()
		registry.mutex.Unlock()
		return registry.Configure(false, "", "")
	}

	updatedSettings := registry.settings
	updatedSettings.Coordinator = false
	updatedSettings.CoordinatorAddress = saved.CoordinatorAddress
	updatedSettings.DeviceID = saved.DeviceID
	updatedSettings.CoordinatorID = saved.CoordinatorID
	updatedSettings.CAFingerprint = saved.CAFingerprint
	registry.activePairingCode = ""
	registry.activePairingUntil = time.Time{}
	registry.pairingAttempts = make(map[string]pairingAttempt)
	if err := registry.saveSettingsLocked(updatedSettings); err != nil {
		registry.mutex.Unlock()
		return err
	}

	registry.settings = updatedSettings
	registry.pendingPairingCode = ""
	registry.pairingRetryPaused = true
	registry.reconnectFailures = 0
	registry.registered = false
	registry.registrationState = RegistrationDisconnected
	registry.lastError = "Disconnected from coordinator"
	registry.generation++
	select {
	case registry.wakeSignal <- struct{}{}:
	default:
	}

	registry.mutex.Unlock()
	return nil
}

// ForgetClientRegistration clears both active and backed-up client registration data.
// ForgetClientRegistration removes both the active client configuration and
// any backed-up client identity/TLS material before resetting client mode.
func (registry *DeviceRegistry) ForgetClientRegistration() error {
	registry.mutex.Lock()
	updatedSettings := registry.settings
	updatedSettings.SavedClient = nil
	_ = registry.saveSettingsLocked(updatedSettings)
	registry.settings = updatedSettings
	registry.clearSavedClientTLSMaterial()
	registry.mutex.Unlock()
	return registry.Configure(false, "", "")
}

// StopCoordinator ends the active coordinator session and returns the node to an unstarted state.
// StopCoordinator ends coordinator mode, clears temporary pairing state, and
// returns the registry to an unconfigured state without changing unrelated settings.
func (registry *DeviceRegistry) StopCoordinator() error {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if !registry.settings.Coordinator {
		return fmt.Errorf("coordinator mode is not currently active")
	}

	updatedSettings := registry.settings
	updatedSettings.Coordinator = false
	updatedSettings.CoordinatorAddress = ""
	if err := registry.saveSettingsLocked(updatedSettings); err != nil {
		return err
	}

	registry.settings = updatedSettings
	registry.activePairingCode = ""
	registry.activePairingUntil = time.Time{}
	registry.pairingAttempts = make(map[string]pairingAttempt)
	registry.pendingPairingCode = ""
	registry.pairingRetryPaused = false
	registry.registered = false
	registry.registrationState = RegistrationNotConfigured
	registry.lastError = "Coordinator session ended"
	registry.generation++
	select {
	case registry.wakeSignal <- struct{}{}:
	default:
	}

	return nil
}

// This public registry status snapshot was implemented by Rabindra Neupane.
// Status returns a thread-safe public snapshot without exposing the private
// registration key.
func (registry *DeviceRegistry) Status() RegistrationStatus {
	// Lock settings while creating a consistent public snapshot.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	coordinatorAddress := registry.settings.CoordinatorAddress

	// Show this device's address when it is acting as coordinator.
	if registry.settings.Coordinator {
		coordinatorAddress = registry.localAddress
	}

	// Return a public copy without the private registration key.
	retryInSeconds := 0
	if registry.nextAttempt.After(time.Now()) {
		retryInSeconds = int(time.Until(registry.nextAttempt).Round(time.Second) / time.Second)
		if retryInSeconds < 1 {
			retryInSeconds = 1
		}
	}

	pairingBlockedUntil := ""
	if registry.pairingBlockedUntil.After(time.Now()) {
		pairingBlockedUntil = registry.pairingBlockedUntil.UTC().Format(time.RFC3339)
	}

	pairingMinutes := registry.settings.PairingMinutes
	if pairingMinutes != 1 && pairingMinutes != 2 && pairingMinutes != 5 {
		pairingMinutes = 2
	}

	return RegistrationStatus{DeviceID: registry.settings.DeviceID, DeviceName: registry.name, LocalAddress: registry.localAddress, Coordinator: registry.settings.Coordinator, CoordinatorAddress: coordinatorAddress, Configured: registry.settings.Coordinator || coordinatorAddress != "", Registered: registry.registered, State: string(registry.registrationState), RetryInSeconds: retryInSeconds, PairingAttemptsRemaining: registry.pairingAttemptsRemaining, PairingBlockedUntil: pairingBlockedUntil, LastError: registry.lastError, Discoverable: !registry.settings.HiddenFromDiscovery, PairingMinutes: pairingMinutes}
}

// SetCoordinatorOptions updates custom device name, LAN discovery visibility, and pairing code timer.
// SetCoordinatorOptions updates the coordinator's public display name, LAN
// discovery visibility, and pairing-window duration, then persists the changes.
func (registry *DeviceRegistry) SetCoordinatorOptions(customName string, discoverable bool, pairingMinutes int) error {
	trimmedName := strings.TrimSpace(customName)
	if len(trimmedName) > 255 {
		return fmt.Errorf("coordinator name must be 255 characters or fewer")
	}

	if pairingMinutes != 1 && pairingMinutes != 2 && pairingMinutes != 5 {
		pairingMinutes = 2
	}

	resolvedName := trimmedName
	if resolvedName == "" {
		hostName, err := os.Hostname()
		if err != nil {
			return err
		}
		resolvedName = hostName
	}

	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	updatedSettings := registry.settings
	updatedSettings.CustomName = trimmedName
	updatedSettings.HiddenFromDiscovery = !discoverable
	updatedSettings.PairingMinutes = pairingMinutes
	if err := registry.saveSettingsLocked(updatedSettings); err != nil {
		return err
	}

	registry.settings = updatedSettings
	registry.name = resolvedName
	if updatedSettings.Coordinator && updatedSettings.DeviceID != "" && registry.database != nil {
		_, _ = registry.database.Exec("UPDATE device_registry SET name = ? WHERE device_id = ?", resolvedName, updatedSettings.DeviceID)
	}

	return nil
}

// DeviceRegistry shutdown handling was implemented by Rabindra Neupane.
// Close stops the heartbeat service and waits for its goroutine to finish.
func (registry *DeviceRegistry) Close() {
	// Stop the service and wait for its completion signal.
	registry.cancelService()
	<-registry.doneSignal
}

// Coordinator HTTP route registration was implemented by Rabindra Neupane.
// Handler groups the coordinator's registration, heartbeat, and device-list routes.
func (registry *DeviceRegistry) Handler() http.Handler {
	// Create one router for registration, heartbeat, and device-list requests.
	deviceRoutes := http.NewServeMux()

	// Route initial registrations through the shared registration handler.
	deviceRoutes.HandleFunc("/devices/register", func(responseWriter http.ResponseWriter, httpRequest *http.Request) {
		registry.registrationHandler(responseWriter, httpRequest, false)
	})

	// Route heartbeat updates through the same handler with heartbeat checks enabled.
	deviceRoutes.HandleFunc("/devices/heartbeat", func(responseWriter http.ResponseWriter, httpRequest *http.Request) {
		registry.registrationHandler(responseWriter, httpRequest, true)
	})

	// Route device-list reads to the coordinator device handler.
	deviceRoutes.HandleFunc("/devices", registry.devicesHandler)

	// Route immediate coordinator revocation pushes to registered peers.
	deviceRoutes.HandleFunc("/devices/revocations", registry.revocationsHandler)

	// Return the completed device registry router.
	return deviceRoutes
}

// Coordinator registration and heartbeat request handling were implemented by Rabindra Neupane.
// registrationHandler validates a coordinator request and derives the peer IP
// from the connection instead of trusting an address supplied in JSON.
func (registry *DeviceRegistry) registrationHandler(responseWriter http.ResponseWriter, httpRequest *http.Request, heartbeat bool) {
	// Validate that registration updates use POST.
	if httpRequest.Method != http.MethodPost {
		responseWriter.Header().Set("Allow", "POST")
		http.Error(responseWriter, "Only POST requests are allowed", 405)
		return
	}

	if heartbeat {
		if _, hasPeerCert := VerifiedPeerDeviceID(httpRequest); !hasPeerCert {
			writeCoordinatorError(responseWriter, &coordinatorError{
				Code:       coordinatorErrorAuthentication,
				Message:    "valid mutual TLS client certificate is required",
				StatusCode: http.StatusUnauthorized,
			})
			return
		}
	}

	// Read and preserve the exact body covered by the request signature.
	requestBody, requestBodyReadingError := readAuthenticationBody(responseWriter, httpRequest)
	if requestBodyReadingError != nil {
		http.Error(responseWriter, "Invalid registration request", http.StatusBadRequest)
		return
	}

	// Decode one strict registration request from the device.
	var registration registrationRequest
	if registrationRequestReadingError := readTransferJSON(responseWriter, httpRequest, &registration); registrationRequestReadingError != nil {
		http.Error(responseWriter, "Invalid registration request", 400)
		return
	}

	// Validate the common device identity, name, and port fields.
	if registration.Name == "" || len(registration.Name) > 255 || registration.Port < 1 || registration.Port > 65535 {
		http.Error(responseWriter, "Invalid device registration fields", 400)
		return
	}

	// Authenticate heartbeats with the secret already assigned to this device.
	if heartbeat {
		if _, heartbeatAuthenticationError := registry.authenticateRegisteredRequest(httpRequest, requestBody, registration.DeviceID); heartbeatAuthenticationError != nil {
			var classifiedError *coordinatorError
			if errors.As(heartbeatAuthenticationError, &classifiedError) {
				writeCoordinatorError(responseWriter, classifiedError)
			} else {
				writeCoordinatorError(responseWriter, &coordinatorError{Code: coordinatorErrorAuthentication, Message: heartbeatAuthenticationError.Error(), StatusCode: http.StatusUnauthorized})
			}
			return
		}
	} else {
		// Validate the installation secret included only during registration.
		registrationKey, registrationKeyDecodingError := hex.DecodeString(registration.RegistrationKey)
		if registrationKeyDecodingError != nil || len(registrationKey) != 16 {
			http.Error(responseWriter, "Invalid device registration fields", http.StatusBadRequest)
			return
		}

		// Require the header identity and body identity to describe the same device.
		if httpRequest.Header.Get(deviceIDHeader) != registration.DeviceID {
			http.Error(responseWriter, "Registration identity does not match the signed request", http.StatusUnauthorized)
			return
		}

		if registrationSignatureError := verifyRequestSignature(httpRequest, requestBody, registration.RegistrationKey); registrationSignatureError != nil {
			http.Error(responseWriter, registrationSignatureError.Error(), http.StatusUnauthorized)
			return
		}

		registrationPrincipal := registration.DeviceID
		if registrationPrincipal == "" {
			registrationPrincipal = registration.RegistrationKey
		}

		if nonceRecordingError := registry.rememberRequestNonce(registrationPrincipal, httpRequest.Header.Get(nonceHeader)); nonceRecordingError != nil {
			http.Error(responseWriter, nonceRecordingError.Error(), http.StatusUnauthorized)
			return
		}
	}

	// Read the peer IP from the network connection instead of trusting JSON.
	deviceIP, _, remoteAddressParsingError := net.SplitHostPort(httpRequest.RemoteAddr)
	if remoteAddressParsingError != nil {
		http.Error(responseWriter, "Cannot determine peer IP", 400)
		return
	}

	// Create or refresh the registered device in coordinator storage.
	registeredDevice, deviceRegistrationError := registry.acceptRegistration(httpRequest.Context(), registration, deviceIP, heartbeat)
	if deviceRegistrationError != nil {
		var classifiedError *coordinatorError
		if errors.As(deviceRegistrationError, &classifiedError) {
			writeCoordinatorError(responseWriter, classifiedError)
		} else {
			writeCoordinatorError(responseWriter, &coordinatorError{Code: coordinatorErrorUnavailable, Message: deviceRegistrationError.Error(), StatusCode: http.StatusServiceUnavailable})
		}
		return
	}

	// Respond with the stable identity and signed peer certificate.
	writeTransferJSON(responseWriter, registeredDevice)
}

// Authorization-snapshot loading was implemented by Rabindra Neupane.
// loadAuthorizationSnapshotLocked reads all active and revoked device IDs so peers stay synced.
func (registry *DeviceRegistry) loadAuthorizationSnapshotLocked() ([]string, []string) {
	// Prepare independent lists for authorized and revoked IDs.
	authorizedList := make([]string, 0)
	revokedList := make([]string, 0)
	if registry.database == nil {
		return authorizedList, revokedList
	}

	if deviceRows, queryError := registry.database.Query("SELECT device_id FROM device_registry ORDER BY device_id"); queryError == nil {
		for deviceRows.Next() {
			var deviceID string
			if deviceRows.Scan(&deviceID) == nil {
				authorizedList = append(authorizedList, deviceID)
			}
		}
		if deviceRows.Err() != nil {
			authorizedList = authorizedList[:0]
		}
		deviceRows.Close()
	}

	if revokedRows, queryError := registry.database.Query("SELECT device_id FROM revoked_devices ORDER BY device_id"); queryError == nil {
		for revokedRows.Next() {
			var deviceID string
			if revokedRows.Scan(&deviceID) == nil {
				revokedList = append(revokedList, deviceID)
			}
		}
		if revokedRows.Err() != nil {
			revokedList = revokedList[:0]
		}
		revokedRows.Close()
	}

	return authorizedList, revokedList
}

// Authorization-snapshot application was implemented by Rabindra Neupane.
// applyAuthorizationSnapshot updates this peer's local allowed and revoked device lists.
func (registry *DeviceRegistry) applyAuthorizationSnapshot(authorizedIDs, revokedIDs []string) {
	// Replace the authorization snapshot under the registry lock.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if authorizedIDs != nil {
		nextAuthorized := make(map[string]bool, len(authorizedIDs))
		for _, deviceID := range authorizedIDs {
			nextAuthorized[deviceID] = true
		}
		registry.authorizedDevices = nextAuthorized
	}

	if revokedIDs != nil {
		nextRevoked := make(map[string]bool, len(revokedIDs))
		for _, deviceID := range revokedIDs {
			nextRevoked[deviceID] = true
			delete(registry.authorizedDevices, deviceID)
		}
		registry.revokedDevices = nextRevoked
	}
}

// onlinePeerTargetsLocked gathers reachable sync targets while the registry lock is held.
// onlinePeerTargetsLocked returns currently reachable peers from this coordinator
// while excluding itself and devices whose heartbeat is too old.
func (registry *DeviceRegistry) onlinePeerTargetsLocked() []Device {
	// Start with an empty destination list before querying for online peers.
	onlinePeers := make([]Device, 0)
	if registry.database == nil || !registry.settings.Coordinator {
		return onlinePeers
	}

	offlineCutoff := time.Now().Add(-30 * time.Second).UnixNano()
	deviceRows, queryError := registry.database.Query("SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY device_id")
	if queryError != nil {
		return onlinePeers
	}

	defer deviceRows.Close()
	for deviceRows.Next() {
		var peerDevice Device
		var lastSeen int64
		if deviceRows.Scan(&peerDevice.DeviceID, &peerDevice.DeviceName, &peerDevice.DeviceIP, &peerDevice.DevicePort, &lastSeen) != nil {
			continue
		}

		if peerDevice.DeviceID != registry.settings.DeviceID && lastSeen >= offlineCutoff && lastSeen >= registry.started {
			onlinePeers = append(onlinePeers, peerDevice)
		}
	}

	if deviceRows.Err() != nil {
		return nil
	}

	return onlinePeers
}

// Immediate revocation broadcasting was implemented by Rabindra Neupane.
// pushRevocationToPeers notifies online peers right away when a device is revoked.
func (registry *DeviceRegistry) pushRevocationToPeers(peers []Device, authorizedIDs, revokedIDs []string) {
	// Skip sending a revocation notice when there are no peers to receive it.
	if len(peers) == 0 {
		return
	}

	noticePayload, encodingError := json.Marshal(revocationNotice{
		AuthorizedDeviceIDs: authorizedIDs,
		RevokedDeviceIDs:    revokedIDs,
	})
	if encodingError != nil {
		return
	}

	parentContext := registry.serviceContext
	if parentContext == nil {
		parentContext = context.Background()
	}

	requestContext, cancelBroadcast := context.WithTimeout(parentContext, 500*time.Millisecond)
	defer cancelBroadcast()
	coordinatorClient := registry.CoordinatorHTTPClient()

	var broadcastWaitGroup sync.WaitGroup
	for _, peer := range peers {
		if peer.DeviceIP == "" || peer.DevicePort < 1 {
			continue
		}

		broadcastWaitGroup.Add(1)
		go func(targetDevice Device) {
			defer broadcastWaitGroup.Done()
			revocationURL := "https://" + net.JoinHostPort(targetDevice.DeviceIP, strconv.Itoa(targetDevice.DevicePort)) + "/devices/revocations"
			revocationRequest, requestBuildError := http.NewRequestWithContext(requestContext, http.MethodPost, revocationURL, bytes.NewReader(noticePayload))
			if requestBuildError != nil {
				return
			}
			revocationRequest.Header.Set("Content-Type", "application/json")
			revocationResponse, requestSendError := coordinatorClient.Do(revocationRequest)
			if requestSendError == nil {
				revocationResponse.Body.Close()
			}
		}(peer)
	}

	broadcastWaitGroup.Wait()
}

// Peer revocation update handling was implemented by Rabindra Neupane.
// revocationsHandler saves revocation updates pushed directly by our pinned coordinator.
func (registry *DeviceRegistry) revocationsHandler(responseWriter http.ResponseWriter, httpRequest *http.Request) {
	// Accept only POST requests for revocation updates.
	if httpRequest.Method != http.MethodPost {
		responseWriter.Header().Set("Allow", http.MethodPost)
		http.Error(responseWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}

	certificateDeviceID, hasPeerCert := VerifiedPeerDeviceID(httpRequest)
	if !hasPeerCert {
		http.Error(responseWriter, "Valid mutual TLS client certificate required", http.StatusUnauthorized)
		return
	}

	registry.mutex.Lock()
	expectedCoordinatorID := registry.settings.CoordinatorID
	registry.mutex.Unlock()
	if expectedCoordinatorID == "" || certificateDeviceID != expectedCoordinatorID {
		http.Error(responseWriter, "Only the pinned coordinator may push revocations", http.StatusUnauthorized)
		return
	}

	var notice revocationNotice
	if decodeError := readTransferJSON(responseWriter, httpRequest, &notice); decodeError != nil {
		http.Error(responseWriter, "Invalid revocation notice", http.StatusBadRequest)
		return
	}

	registry.applyAuthorizationSnapshot(notice.AuthorizedDeviceIDs, notice.RevokedDeviceIDs)
	writeTransferJSON(responseWriter, struct {
		Updated bool `json:"updated"`
	}{true})
}

// Coordinator-side device registration was implemented by Rabindra Neupane.
// acceptRegistration creates a stable device ID for a new device or refreshes its info and certificate.
func (registry *DeviceRegistry) acceptRegistration(requestContext context.Context, registration registrationRequest, deviceIP string, heartbeat bool) (registrationResponse, error) {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if !registry.settings.Coordinator {
		return registrationResponse{}, &coordinatorError{Code: coordinatorErrorUnavailable, Message: "this device is not the coordinator", StatusCode: http.StatusServiceUnavailable}
	}

	if coordinatorPKIError := registry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
		return registrationResponse{}, coordinatorPKIError
	}

	registry.tlsMutex.RLock()
	caCertificate := registry.caCert
	caPrivateKey := registry.caKey
	caCertPEM := registry.caCertPEM
	caFingerprint := registry.caFingerprint
	registry.tlsMutex.RUnlock()

	// Look up an existing device by its private registration key or assigned ID.
	var deviceID string
	var registrationLookupError error
	if heartbeat {
		var revokedCount int
		if revokedQueryError := registry.database.QueryRowContext(requestContext, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", registration.DeviceID).Scan(&revokedCount); revokedQueryError == nil && revokedCount > 0 {
			return registrationResponse{}, &coordinatorError{Code: coordinatorErrorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
		}
		registrationLookupError = registry.database.QueryRowContext(requestContext, "SELECT device_id FROM device_registry WHERE device_id=?", registration.DeviceID).Scan(&deviceID)
	} else {
		registrationLookupError = registry.database.QueryRowContext(requestContext, "SELECT device_id FROM device_registry WHERE registration_key=?", registration.RegistrationKey).Scan(&deviceID)
	}

	if heartbeat && (registrationLookupError == sql.ErrNoRows || (registrationLookupError == nil && deviceID != registration.DeviceID)) {
		return registrationResponse{}, &coordinatorError{Code: coordinatorErrorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
	}

	if registrationLookupError != nil && registrationLookupError != sql.ErrNoRows {
		return registrationResponse{}, registrationLookupError
	}

	localCoordinator := registration.RegistrationKey == registry.settings.RegistrationKey
	newRemoteRegistration := false
	if registrationLookupError == sql.ErrNoRows {
		pairingActive := registry.activePairingUntil.After(time.Now())
		if !localCoordinator {
			if pairingBlockUntil := registry.pairingBlockUntilLocked(deviceIP); pairingBlockUntil.After(time.Now()) {
				return registrationResponse{}, &coordinatorError{Code: coordinatorErrorPairingBlocked, Message: "too many incorrect pairing attempts", AttemptsRemaining: 0, RetryAt: pairingBlockUntil.UTC().Format(time.RFC3339), StatusCode: http.StatusTooManyRequests}
			}
			if !pairingActive {
				return registrationResponse{}, &coordinatorError{Code: coordinatorErrorPairingRequired, Message: "coordinator pairing is closed or expired", StatusCode: http.StatusForbidden}
			}
			if !pairingCodeMatches(registration.PairingCode, registry.activePairingCode) {
				attemptsRemaining, pairingBlockUntil := registry.recordPairingFailureLocked(deviceIP)
				if pairingBlockUntil.After(time.Now()) {
					return registrationResponse{}, &coordinatorError{Code: coordinatorErrorPairingBlocked, Message: "too many incorrect pairing attempts", AttemptsRemaining: 0, RetryAt: pairingBlockUntil.UTC().Format(time.RFC3339), StatusCode: http.StatusTooManyRequests}
				}
				return registrationResponse{}, &coordinatorError{Code: coordinatorErrorPairingInvalid, Message: "pairing code is incorrect", AttemptsRemaining: attemptsRemaining, StatusCode: http.StatusForbidden}
			}
		}

		var tokenGenerationError error
		deviceID, tokenGenerationError = newDeviceToken()
		if tokenGenerationError != nil {
			return registrationResponse{}, tokenGenerationError
		}
		newRemoteRegistration = !localCoordinator
	} else if !heartbeat && registration.DeviceID != "" {
		var revokedCount int
		if revokedQueryError := registry.database.QueryRowContext(requestContext, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", deviceID).Scan(&revokedCount); revokedQueryError == nil && revokedCount > 0 {
			return registrationResponse{}, &coordinatorError{Code: coordinatorErrorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
		}
	}

	var peerCertPEM string
	if !localCoordinator && !heartbeat && strings.TrimSpace(registration.CSRPEM) == "" {
		return registrationResponse{}, &coordinatorError{Code: coordinatorErrorAuthentication, Message: "device certificate signing request is required", StatusCode: http.StatusBadRequest}
	}

	if strings.TrimSpace(registration.CSRPEM) != "" {
		signedCertPEM, _, csrSignError := signPeerCSR(caCertificate, caPrivateKey, []byte(registration.CSRPEM), deviceID, deviceIP, registration.Name)
		if csrSignError != nil {
			return registrationResponse{}, &coordinatorError{Code: coordinatorErrorAuthentication, Message: csrSignError.Error(), StatusCode: http.StatusBadRequest}
		}
		peerCertPEM = signedCertPEM
	}

	lastSeenTime := time.Now().UnixNano()
	var registrationSavingError error
	if heartbeat {
		_, registrationSavingError = registry.database.ExecContext(requestContext, "UPDATE device_registry SET name=?,ip=?,port=?,last_seen=? WHERE device_id=?", registration.Name, deviceIP, registration.Port, lastSeenTime, deviceID)
	} else {
		_, registrationSavingError = registry.database.ExecContext(requestContext, `INSERT INTO device_registry (registration_key,device_id,name,ip,port,last_seen)
			VALUES (?,?,?,?,?,?) ON CONFLICT(registration_key) DO UPDATE SET name=excluded.name,
			ip=excluded.ip,port=excluded.port,last_seen=excluded.last_seen`, registration.RegistrationKey, deviceID, registration.Name, deviceIP, registration.Port, lastSeenTime)
	}

	if registrationSavingError != nil {
		return registrationResponse{}, registrationSavingError
	}

	if newRemoteRegistration {
		delete(registry.pairingAttempts, deviceIP)
		_, _ = registry.database.ExecContext(requestContext, "DELETE FROM revoked_devices WHERE device_id=?", deviceID)
		delete(registry.revokedDevices, deviceID)
	}

	if registry.authorizedDevices == nil {
		registry.authorizedDevices = make(map[string]bool)
	}

	registry.authorizedDevices[deviceID] = true
	authorizedIDs, revokedIDs := registry.loadAuthorizationSnapshotLocked()

	coordinatorID := registry.settings.DeviceID
	if coordinatorID == "" && localCoordinator {
		coordinatorID = deviceID
	}

	registeredDevice := Device{
		DeviceID:      deviceID,
		CoordinatorID: coordinatorID,
		CAFingerprint: caFingerprint,
		DeviceName:    registration.Name,
		DeviceIP:      deviceIP,
		DevicePort:    registration.Port,
		DeviceOnline:  true,
		LastSeen:      time.Unix(0, lastSeenTime).UTC().Format(time.RFC3339),
	}

	return registrationResponse{
		Device:              registeredDevice,
		CACertPEM:           caCertPEM,
		CAFingerprint:       caFingerprint,
		PeerCertPEM:         peerCertPEM,
		AuthorizedDeviceIDs: authorizedIDs,
		RevokedDeviceIDs:    revokedIDs,
	}, nil
}

// Coordinator device-list request handling was implemented by Rabindra Neupane.
// devicesHandler returns the coordinator's current registered-device view.
func (registry *DeviceRegistry) devicesHandler(responseWriter http.ResponseWriter, httpRequest *http.Request) {
	// Validate that device-list requests use GET.
	if httpRequest.Method != http.MethodGet {
		responseWriter.Header().Set("Allow", "GET")
		http.Error(responseWriter, "Only GET requests are allowed", 405)
		return
	}

	// Require a signed request before exposing the registered-device list.
	if _, deviceListAuthenticationError := registry.authenticateRegisteredRequest(httpRequest, nil, ""); deviceListAuthenticationError != nil {
		http.Error(responseWriter, deviceListAuthenticationError.Error(), http.StatusUnauthorized)
		return
	}

	// Read the latest registered-device list from coordinator storage.
	registeredDevices, deviceRegistryReadingError := registry.readRegistry(httpRequest.Context())
	if deviceRegistryReadingError != nil {
		http.Error(responseWriter, deviceRegistryReadingError.Error(), 503)
		return
	}

	// Respond with the current device list.
	writeTransferJSON(responseWriter, registeredDevices)
}

// Registered-device availability calculation was implemented by Rabindra Neupane.
// readRegistry builds the device list and calculates availability from recent
// heartbeats. Entries from a previous coordinator run remain visible but offline.
func (registry *DeviceRegistry) readRegistry(requestContext context.Context) ([]Device, error) {
	// Lock coordinator state while reading and classifying registrations.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	// Reject local registry reads when this device is not coordinator.
	if !registry.settings.Coordinator {
		return nil, fmt.Errorf("this device is not the coordinator")
	}

	// Query all saved devices in a stable display order.
	deviceRows, deviceRegistryQueryError := registry.database.QueryContext(requestContext, "SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY name,device_id")
	if deviceRegistryQueryError != nil {
		return nil, deviceRegistryQueryError
	}

	// Close the database rows after the device list is built.
	defer deviceRows.Close()

	// Create the result list and calculate the online cutoff.
	registeredDevices := make([]Device, 0)

	// Calculate the cutoff used to mark devices offline after missed heartbeats.
	offlineCutoff := time.Now().Add(-30 * time.Second).UnixNano()

	// Read and classify every saved device record.
	for deviceRows.Next() {
		// Scan one database row into a public device record.
		var device Device
		var lastSeenTime int64
		if deviceRowScanningError := deviceRows.Scan(&device.DeviceID, &device.DeviceName, &device.DeviceIP, &device.DevicePort, &lastSeenTime); deviceRowScanningError != nil {
			return nil, deviceRowScanningError
		}

		// Calculate availability and coordinator role from saved timestamps and IDs.
		device.DeviceOnline = lastSeenTime >= offlineCutoff && lastSeenTime >= registry.started
		device.LastSeen = time.Unix(0, lastSeenTime).UTC().Format(time.RFC3339)
		device.Coordinator = device.DeviceID == registry.settings.DeviceID
		registeredDevices = append(registeredDevices, device)
	}

	// Return the device list and any final database iteration error.
	return registeredDevices, deviceRows.Err()
}

// Local/remote registered-device queries were implemented by Rabindra Neupane.
// Devices reads locally when this installation is the coordinator; otherwise it
// asks the configured coordinator for the same device list.
func (registry *DeviceRegistry) Devices() ([]Device, error) {
	// Read the current role and coordinator address.
	registrationStatus := registry.Status()

	// Limit the local or remote device-list request.
	requestContext, cancelRequest := context.WithTimeout(registry.serviceContext, 5*time.Second)
	defer cancelRequest()

	// Read directly from storage when this device is coordinator.
	if registrationStatus.Coordinator {
		return registry.readRegistry(requestContext)
	}

	// Require a coordinator selection before making a remote request.
	if !registrationStatus.Configured {
		return nil, fmt.Errorf("select a coordinator first")
	}

	// Ask the selected coordinator for its registered-device list.
	var registeredDevices []Device
	deviceListRequestError := registry.registryRequest(requestContext, registrationStatus.CoordinatorAddress, "/devices", nil, &registeredDevices)
	if deviceListRequestError != nil {
		return nil, deviceListRequestError
	}

	// Return an empty list instead of a nil value when no devices exist.
	if registeredDevices == nil {
		registeredDevices = make([]Device, 0)
	}

	// Return the coordinator's validated device list.
	return registeredDevices, nil
}
