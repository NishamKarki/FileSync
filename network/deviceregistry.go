// Author: Rabindra Neupane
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

// Rabindra Neupane
// DeviceSettings stores this installation's persistent identity and coordinator choice.
type DeviceSettings struct {
	RegistrationKey    string `json:"registrationKey"`
	DeviceID           string `json:"deviceId"`
	DisplayName        string `json:"displayName,omitempty"`
	CoordinatorID      string `json:"coordinatorId,omitempty"`
	CAFingerprint      string `json:"caFingerprint,omitempty"`
	Coordinator        bool   `json:"coordinator"`
	CoordinatorAddress string `json:"coordinatorAddress"`
}

// Rabindra Neupane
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
}

// Rabindra Neupane
// RegistrationState describes one clear step in the coordinator connection lifecycle.
type RegistrationState string

const (
	RegistrationNotConfigured RegistrationState = "not-configured"
	RegistrationPairingNeeded RegistrationState = "pairing-required"
	RegistrationRegistering   RegistrationState = "registering"
	RegistrationRegistered    RegistrationState = "registered"
	RegistrationReconnecting  RegistrationState = "reconnecting"
	RegistrationRevoked       RegistrationState = "revoked"
)

const (
	coordinatorErrorPairingRequired = "PAIRING_REQUIRED"
	coordinatorErrorPairingInvalid  = "PAIRING_INVALID"
	coordinatorErrorPairingBlocked  = "PAIRING_BLOCKED"
	coordinatorErrorDeviceRevoked   = "DEVICE_REVOKED"
	coordinatorErrorAuthentication  = "AUTHENTICATION_FAILED"
	coordinatorErrorUnavailable     = "COORDINATOR_UNAVAILABLE"
	coordinatorErrorIdentityChanged = "COORDINATOR_IDENTITY_CHANGED"
)

// Rabindra Neupane
// coordinatorError gives clients a stable recovery code instead of fragile error text.
type coordinatorError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	AttemptsRemaining int    `json:"attemptsRemaining,omitempty"`
	RetryAt           string `json:"retryAt,omitempty"`
	StatusCode        int    `json:"-"`
}

// Rabindra Neupane
// Error returns the readable coordinator failure message.
func (failure *coordinatorError) Error() string {
	return failure.Message
}

// Rabindra Neupane
// writeCoordinatorError sends a bounded JSON error that clients can classify safely.
func writeCoordinatorError(responseWriter http.ResponseWriter, failure *coordinatorError) {
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(failure.StatusCode)
	_ = json.NewEncoder(responseWriter).Encode(failure)
}

// Rabindra Neupane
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

type registrationResponse struct {
	Device
	CACertPEM           string   `json:"caCertPem,omitempty"`
	CAFingerprint       string   `json:"caFingerprint,omitempty"`
	PeerCertPEM         string   `json:"peerCertPem,omitempty"`
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds,omitempty"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds,omitempty"`
}

type revocationNotice struct {
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds"`
}

// Rabindra Neupane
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

// Rabindra Neupane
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

// Rabindra Neupane
// OpenDeviceRegistry keeps keys and certificates in the user's private OS config directory and starts registration.
func OpenDeviceRegistry(applicationContext context.Context, database *sql.DB, _ string, serverPort int) (*DeviceRegistry, error) {
	configDirectory, configDirectoryError := defaultSecurityConfigDir()
	if configDirectoryError != nil {
		return nil, configDirectoryError
	}
	return OpenDeviceRegistryWithConfigDir(applicationContext, database, configDirectory, serverPort)
}

// Rabindra Neupane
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
	// Prefer an explicitly saved FileSync display name over the operating-system hostname.
	if strings.TrimSpace(deviceSettings.DisplayName) != "" {
		deviceName = strings.TrimSpace(deviceSettings.DisplayName)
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
	if registry == nil {
		return
	}
	registry.mutex.Lock()
	registry.chunkIndex = index
	registry.mutex.Unlock()
}

// ChunkFileIndex returns the configured chunk file index, if any.
func (registry *DeviceRegistry) ChunkFileIndex() *ChunkFileIndex {
	if registry == nil {
		return nil
	}
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	return registry.chunkIndex
}

// Rabindra Neupane
// saveSettingsLocked writes settings through a temporary file so partial writes never damage device identity.
func (registry *DeviceRegistry) saveSettingsLocked(settings DeviceSettings) error {
	diskSettings := settings
	if diskSettings.RegistrationKey != "" {
		protectedKey, protectError := protectLocalSecret([]byte(diskSettings.RegistrationKey))
		if protectError != nil {
			return fmt.Errorf("protect registration key: %w", protectError)
		}
		diskSettings.RegistrationKey = string(protectedKey)
	}
	settingsData, settingsEncodingError := json.MarshalIndent(diskSettings, "", "  ")
	if settingsEncodingError != nil {
		return settingsEncodingError
	}
	if folderCreationError := os.MkdirAll(filepath.Dir(registry.settingsPath), 0700); folderCreationError != nil {
		return folderCreationError
	}
	temporaryFile, settingsTemporaryFileCreationError := os.CreateTemp(filepath.Dir(registry.settingsPath), ".filesync-device-*.tmp")
	if settingsTemporaryFileCreationError != nil {
		return settingsTemporaryFileCreationError
	}
	defer os.Remove(temporaryFile.Name())
	if settingsPermissionError := temporaryFile.Chmod(0600); settingsPermissionError != nil {
		temporaryFile.Close()
		return settingsPermissionError
	}
	_, settingsWritingError := temporaryFile.Write(settingsData)
	temporaryFileClosingError := temporaryFile.Close()
	if settingsWritingError != nil {
		return settingsWritingError
	}
	if temporaryFileClosingError != nil {
		return temporaryFileClosingError
	}
	if renameError := os.Rename(temporaryFile.Name(), registry.settingsPath); renameError != nil {
		return renameError
	}
	_ = os.Chmod(registry.settingsPath, 0600)
	return nil
}

// Rabindra Neupane
// validateCoordinatorAddress accepts one host and TCP port and rejects paths,
// credentials, whitespace, and invalid port numbers.
func validateCoordinatorAddress(coordinatorAddress string) error {
	// Split the address and reject unsafe host text or missing values.
	hostName, portText, coordinatorAddressParsingError := net.SplitHostPort(coordinatorAddress)
	if coordinatorAddressParsingError != nil || hostName == "" || strings.ContainsAny(hostName, "/\\?#@ \t\r\n") {
		return fmt.Errorf("enter a coordinator address as IP:port, for example 192.168.1.10:8080")
	}
	// Convert the port text and check the valid TCP port range.
	portNumber, coordinatorPortParsingError := strconv.Atoi(portText)
	if coordinatorPortParsingError != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("invalid coordinator port")
	}
	// Return success after both host and port pass validation.
	return nil
}

// Rabindra Neupane
// Configure switches coordinator mode or selects a remote coordinator. Changing
// coordinators clears the old assigned ID so the new coordinator can register it.
func (registry *DeviceRegistry) Configure(isCoordinator bool, coordinatorAddress string, pairingCode string) error {
	// Normalize the value entered by the user.
	coordinatorAddress = strings.TrimSpace(coordinatorAddress)
	pairingCode = strings.TrimSpace(pairingCode)
	// Clear the address in coordinator mode and allow an unconfigured client to choose its coordinator later.
	if isCoordinator {
		coordinatorAddress = ""
	} else if coordinatorAddress != "" {
		if coordinatorAddressValidationError := validateCoordinatorAddress(coordinatorAddress); coordinatorAddressValidationError != nil {
			return coordinatorAddressValidationError
		}
	}
	// Validate the optional code before saving client configuration.
	if !isCoordinator && pairingCode != "" {
		if len(pairingCode) != 6 {
			return fmt.Errorf("pairing code must contain six digits")
		}
		for _, digit := range pairingCode {
			if digit < '0' || digit > '9' {
				return fmt.Errorf("pairing code must contain six digits")
			}
		}
	}
	// Lock the registry while changing and saving its configuration.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	// Copy the current settings before applying the requested changes.
	updatedSettings := registry.settings
	roleOrCoordinatorChanged := isCoordinator != updatedSettings.Coordinator || coordinatorAddress != updatedSettings.CoordinatorAddress
	wasCoordinator := updatedSettings.Coordinator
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
	// Stop coordinator-only state before exposing this device as a client.
	if wasCoordinator && !isCoordinator {
		registry.stopCoordinatorLocked()
	}
	// Save the updated settings before exposing them to the running service.
	if settingsSavingError := registry.saveSettingsLocked(updatedSettings); settingsSavingError != nil {
		return settingsSavingError
	}
	// Reset registration state so the background service registers again.
	previousRegistrationState := registry.registrationState
	registry.settings = updatedSettings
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
	if !isCoordinator && pairingCode == "" && (updatedSettings.DeviceID == "" || previousRegistrationState == RegistrationRevoked) {
		registry.registrationState = RegistrationPairingNeeded
		registry.pairingRetryPaused = true
		registry.lastError = "A pairing code is required"
	}
	registry.retryDelay = 5 * time.Second
	registry.nextAttempt = time.Time{}
	// Wake the background service without blocking if it is already awake.
	select {
	case registry.wakeSignal <- struct{}{}:
	default:
	}
	// Return after the new configuration is saved and queued.
	return nil
}

// SetDisplayName saves a short local name that peers see in device lists and activity messages.
func (registry *DeviceRegistry) SetDisplayName(displayName string) error {
	// Normalize and validate the public peer label before saving it to local settings.
	displayName = strings.TrimSpace(displayName)
	if displayName == "" || len(displayName) > 64 || strings.ContainsAny(displayName, "\r\n\t") {
		return fmt.Errorf("device name must contain 1 to 64 printable characters")
	}
	// Save the new label with registry state so later heartbeats advertise the same name.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	updatedSettings := registry.settings
	updatedSettings.DisplayName = displayName
	if settingsSaveError := registry.saveSettingsLocked(updatedSettings); settingsSaveError != nil {
		return settingsSaveError
	}
	registry.settings = updatedSettings
	registry.name = displayName
	if registry.settings.Coordinator && registry.settings.DeviceID != "" && registry.database != nil {
		_, _ = registry.database.Exec("UPDATE device_registry SET name=? WHERE device_id=?", displayName, registry.settings.DeviceID)
	}
	// Wake registration so a client advertises the new name without waiting for the next heartbeat.
	select {
	case registry.wakeSignal <- struct{}{}:
	default:
	}
	return nil
}

// ClearClientCredentials removes saved coordinator trust and returns this device to an unconfigured client state.
func (registry *DeviceRegistry) ClearClientCredentials() error {
	// Protect a coordinator from accidentally deleting its own authority; change roles first.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if registry.settings.Coordinator {
		return fmt.Errorf("switch this device to Client before clearing coordinator credentials")
	}
	// Keep the local installation key and display name while discarding remote coordinator identity and certificates.
	updatedSettings := registry.settings
	updatedSettings.DeviceID = ""
	updatedSettings.CoordinatorID = ""
	updatedSettings.CAFingerprint = ""
	updatedSettings.CoordinatorAddress = ""
	if settingsSaveError := registry.saveSettingsLocked(updatedSettings); settingsSaveError != nil {
		return settingsSaveError
	}
	registry.settings = updatedSettings
	registry.pendingPairingCode = ""
	registry.pairingRetryPaused = true
	registry.pairingAttemptsRemaining = 5
	registry.pairingBlockedUntil = time.Time{}
	registry.registered = false
	registry.registrationState = RegistrationNotConfigured
	registry.lastError = "No coordinator configured"
	registry.nextAttempt = time.Time{}
	registry.clearPeerTLSMaterial()
	return nil
}

// stopCoordinatorLocked clears coordinator credentials and pairing state while the registry mutex is held.
func (registry *DeviceRegistry) stopCoordinatorLocked() {
	// Close any open pairing window so this device cannot accept new registrations as the old coordinator.
	registry.activePairingCode = ""
	registry.activePairingUntil = time.Time{}
	registry.pairingAttempts = make(map[string]pairingAttempt)

	// Remove the local CA private key so a later client role cannot continue the former coordinator identity.
	_ = os.Remove(filepath.Join(registry.configDir, caKeyFileName))
	// Clear in-memory and on-disk certificates, then rebuild client connections for the new role.
	registry.clearPeerTLSMaterial()
}

// Rabindra Neupane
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
	return RegistrationStatus{DeviceID: registry.settings.DeviceID, DeviceName: registry.name, LocalAddress: registry.localAddress, Coordinator: registry.settings.Coordinator, CoordinatorAddress: coordinatorAddress, Configured: registry.settings.Coordinator || coordinatorAddress != "", Registered: registry.registered, State: string(registry.registrationState), RetryInSeconds: retryInSeconds, PairingAttemptsRemaining: registry.pairingAttemptsRemaining, PairingBlockedUntil: pairingBlockedUntil, LastError: registry.lastError}
}

// Rabindra Neupane
// Close stops the heartbeat service and waits for its goroutine to finish.
func (registry *DeviceRegistry) Close() {
	// Stop the service and wait for its completion signal.
	registry.cancelService()
	<-registry.doneSignal
}

// Rabindra Neupane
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

// Rabindra Neupane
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

// Rabindra Neupane
// loadAuthorizationSnapshotLocked reads all active and revoked device IDs so peers stay synced.
func (registry *DeviceRegistry) loadAuthorizationSnapshotLocked() ([]string, []string) {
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

// Rabindra Neupane
// applyAuthorizationSnapshot updates this peer's local allowed and revoked device lists.
func (registry *DeviceRegistry) applyAuthorizationSnapshot(authorizedIDs, revokedIDs []string) {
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

func (registry *DeviceRegistry) onlinePeerTargetsLocked() []Device {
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

// Rabindra Neupane
// pushRevocationToPeers notifies online peers right away when a device is revoked.
func (registry *DeviceRegistry) pushRevocationToPeers(peers []Device, authorizedIDs, revokedIDs []string) {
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

// Rabindra Neupane
// revocationsHandler saves revocation updates pushed directly by our pinned coordinator.
func (registry *DeviceRegistry) revocationsHandler(responseWriter http.ResponseWriter, httpRequest *http.Request) {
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

// Rabindra Neupane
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

// Rabindra Neupane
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

// Rabindra Neupane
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

// Rabindra Neupane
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
