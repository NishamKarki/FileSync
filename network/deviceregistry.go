// Author: Rabindra Neupane
//
// Persistent device identity, coordinator/client role transitions, settings
// storage, membership HTTP routes, revocation broadcasts, and online status.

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

// SavedClientProfile retains paired client credentials while temporarily
// operating in Coordinator mode.
type SavedClientProfile struct {
	DeviceID           string `json:"deviceId"`
	CoordinatorID      string `json:"coordinatorId,omitempty"`
	CAFingerprint      string `json:"caFingerprint,omitempty"`
	CoordinatorAddress string `json:"coordinatorAddress"`
}

// DeviceSettings stores persistent installation identity, coordinator role,
// display preferences, and optional saved client profile.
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

// RegistrationStatus exposes safe public coordinator/client connection state.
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

// RegistrationState enumerates the connection lifecycle states shown in the UI.
type RegistrationState string

const (
	RegistrationNotConfigured   RegistrationState = "not-configured"
	RegistrationPairingNeeded   RegistrationState = "pairing-required"
	RegistrationRegistering     RegistrationState = "registering"
	RegistrationRegistered      RegistrationState = "registered"
	RegistrationReconnecting    RegistrationState = "reconnecting"
	RegistrationRevoked         RegistrationState = "revoked"
	RegistrationDisconnected    RegistrationState = "disconnected"
	RegistrationReconnectFailed RegistrationState = "reconnect-failed"
)

const (
	coordinatorPairingRequired     = "PAIRING_REQUIRED"
	coordinatorPairingInvalid      = "PAIRING_INVALID"
	coordinatorPairingBlocked      = "PAIRING_BLOCKED"
	coordinatorDeviceRevoked       = "DEVICE_REVOKED"
	coordinatorErrorAuthentication = "AUTHENTICATION_FAILED"
	coordinatorErrorUnavailable    = "COORDINATOR_UNAVAILABLE"
	coordinatorIdentityChanged     = "COORDINATOR_IDENTITY_CHANGED"
)

type coordinatorRequestError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	AttemptsRemaining int    `json:"attemptsRemaining,omitempty"`
	RetryAt           string `json:"retryAt,omitempty"`
	StatusCode        int    `json:"-"`
}

// Error returns the human-readable coordinator failure message.
func (coordErrPtr *coordinatorRequestError) Error() string {
	return coordErrPtr.Message
}

// writeCoordinatorError serializes coordErrPtr as JSON with its HTTP status.
func writeCoordinatorError(respWriter http.ResponseWriter, coordErrPtr *coordinatorRequestError) {
	respWriter.Header().Set("Content-Type", "application/json")
	respWriter.WriteHeader(coordErrPtr.StatusCode)
	_ = json.NewEncoder(respWriter).Encode(coordErrPtr)
}

type deviceRegistrationRequest struct {
	RegistrationKey string `json:"registrationKey,omitempty"`
	DeviceID        string `json:"deviceId"`
	Name            string `json:"name"`
	Port            int    `json:"port"`
	PairingCode     string `json:"pairingCode,omitempty"`
	CSRPEM          string `json:"csrPem,omitempty"`
}

type deviceRegistrationResponse struct {
	Device
	CACertPEM           string   `json:"caCertPem,omitempty"`
	CAFingerprint       string   `json:"caFingerprint,omitempty"`
	PeerCertPEM         string   `json:"peerCertPem,omitempty"`
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds,omitempty"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds,omitempty"`
}

type deviceRevocationNotice struct {
	AuthorizedDeviceIDs []string `json:"authorizedDeviceIds"`
	RevokedDeviceIDs    []string `json:"revokedDeviceIds"`
}

// DeviceRegistry manages device credentials, coordinator state, peer queries,
// mTLS transports, and chunk-location storage.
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

// newDeviceToken returns 16 cryptographically random bytes encoded in lowercase hex.
func newDeviceToken() (string, error) {
	var rawTokenBytes [16]byte
	if _, randErr := rand.Read(rawTokenBytes[:]); randErr != nil {
		return "", randErr
	}
	return hex.EncodeToString(rawTokenBytes[:]), nil
}

// validateCoordinatorAddress checks that coordAddrStr is a valid host:port endpoint.
func validateCoordinatorAddress(coordAddrStr string) error {
	coordHostPart, coordPortStr, splitErr := net.SplitHostPort(coordAddrStr)
	if splitErr != nil || coordHostPart == "" || strings.ContainsAny(coordHostPart, "/\\?#@ \t\r\n") {
		return fmt.Errorf("enter a coordinator address as IP:port, for example 192.168.1.10:8080")
	}
	coordPortNum, portParseErr := strconv.Atoi(coordPortStr)
	if portParseErr != nil || coordPortNum < 1 || coordPortNum > 65535 {
		return fmt.Errorf("invalid coordinator port")
	}
	return nil
}

// OpenDeviceRegistry initializes a DeviceRegistry storing keys and settings in
// the user's private OS config directory.
func OpenDeviceRegistry(appCtx context.Context, sqliteDbConn *sql.DB, _ string, listenPortNum int) (*DeviceRegistry, error) {
	secFolderDir, dirLookupErr := defaultSecurityDirectory()
	if dirLookupErr != nil {
		return nil, dirLookupErr
	}
	return OpenDeviceRegistryWithConfigDir(appCtx, sqliteDbConn, secFolderDir, listenPortNum)
}

// OpenDeviceRegistryWithConfigDir loads or initializes settings and mTLS state
// inside secFolderDir and starts the background coordinator heartbeat loop.
func OpenDeviceRegistryWithConfigDir(appCtx context.Context, sqliteDbConn *sql.DB, secFolderDir string, listenPortNum int) (*DeviceRegistry, error) {
	if mkdirErr := os.MkdirAll(secFolderDir, 0700); mkdirErr != nil {
		return nil, fmt.Errorf("create config directory: %w", mkdirErr)
	}
	_ = os.Chmod(secFolderDir, 0700)

	settingsFilePath := filepath.Join(secFolderDir, deviceFileName)
	loadedSettings := DeviceSettings{}
	settingsBytes, settingsReadErr := os.ReadFile(settingsFilePath)
	if settingsReadErr == nil {
		if unmarshalErr := json.Unmarshal(settingsBytes, &loadedSettings); unmarshalErr != nil {
			return nil, fmt.Errorf("read device settings: %w", unmarshalErr)
		}
		if loadedSettings.RegistrationKey != "" {
			plainSecret, unprotectErr := unprotectLocalSecret([]byte(loadedSettings.RegistrationKey))
			if unprotectErr != nil {
				return nil, fmt.Errorf("unprotect registration key in %s: %w", settingsFilePath, unprotectErr)
			}
			loadedSettings.RegistrationKey = string(plainSecret)
		}
	} else if !os.IsNotExist(settingsReadErr) {
		return nil, settingsReadErr
	}

	if loadedSettings.RegistrationKey == "" {
		var tokenErr error
		loadedSettings.RegistrationKey, tokenErr = newDeviceToken()
		if tokenErr != nil {
			return nil, tokenErr
		}
	}

	decodedRegKey, keyHexErr := hex.DecodeString(loadedSettings.RegistrationKey)
	if keyHexErr != nil || len(decodedRegKey) != 16 {
		return nil, fmt.Errorf("invalid device registration key in %s", settingsFilePath)
	}
	if loadedSettings.CoordinatorAddress != "" {
		if addrErr := validateCoordinatorAddress(loadedSettings.CoordinatorAddress); addrErr != nil {
			return nil, addrErr
		}
	}

	resolvedNodeName, hostnameErr := os.Hostname()
	if hostnameErr != nil {
		return nil, hostnameErr
	}
	if customName := strings.TrimSpace(loadedSettings.CustomName); customName != "" {
		resolvedNodeName = customName
	}

	serviceCtx, cancelServiceFn := context.WithCancel(appCtx)
	initialRegState := RegistrationNotConfigured
	if loadedSettings.Coordinator || loadedSettings.CoordinatorAddress != "" {
		initialRegState = RegistrationRegistering
	}
	if !loadedSettings.Coordinator && loadedSettings.CoordinatorAddress != "" && loadedSettings.DeviceID == "" {
		initialRegState = RegistrationPairingNeeded
	}

	chunkInvStore, invInitErr := newLiteInventory(sqliteDbConn)
	if invInitErr != nil {
		cancelServiceFn()
		return nil, invInitErr
	}
	if _, revTableErr := sqliteDbConn.Exec(`CREATE TABLE IF NOT EXISTS revoked_devices (
		device_id TEXT PRIMARY KEY,
		revoked_at INTEGER NOT NULL
	)`); revTableErr != nil {
		cancelServiceFn()
		return nil, fmt.Errorf("create revoked devices table: %w", revTableErr)
	}

	registryRef := &DeviceRegistry{
		peerInventoryStore:        chunkInvStore,
		registryDatabaseValue:     sqliteDbConn,
		currentDeviceSettings:     loadedSettings,
		securityConfigDirectory:   secFolderDir,
		deviceSettingsPath:        settingsFilePath,
		currentDisplayName:        resolvedNodeName,
		registryPortCount:         listenPortNum,
		registryStartedCount:      time.Now().UnixNano(),
		registryServiceContext:    serviceCtx,
		registryCancelService:     cancelServiceFn,
		registryWakeSignal:        make(chan struct{}, 1),
		registryDoneSignal:        make(chan struct{}),
		seenRequestNonces:         make(map[string]time.Time),
		pairingAttemptHistory:     make(map[string]pairingAttemptState),
		authorizedPeerDs:          make(map[string]bool),
		revokedPeerDs:             make(map[string]bool),
		registryRegistrationState: initialRegState,
		registrationRetryDelay:    5 * time.Second,
		pairingRetryPaused:        initialRegState == RegistrationPairingNeeded,
		pairingAttemptsRemaining:  5,
	}

	if tlsInitErr := registryRef.initTLSState(); tlsInitErr != nil {
		cancelServiceFn()
		return nil, fmt.Errorf("initialize mTLS credentials: %w", tlsInitErr)
	}
	if saveErr := registryRef.saveSettingsLocked(loadedSettings); saveErr != nil {
		cancelServiceFn()
		return nil, saveErr
	}

	go registryRef.runRegistryHeartbeat()
	return registryRef, nil
}

// SetChunkFileIndex attaches chunkIndexRef for serving /chunks/data lookups.
func (registryRef *DeviceRegistry) SetChunkFileIndex(chunkIndexRef *ChunkFileIndex) {
	if registryRef == nil {
		return
	}
	registryRef.registryMutexValue.Lock()
	registryRef.cachedChunkIndex = chunkIndexRef
	registryRef.registryMutexValue.Unlock()
}

// ChunkFileIndex returns the attached ChunkFileIndex or nil.
func (registryRef *DeviceRegistry) ChunkFileIndex() *ChunkFileIndex {
	if registryRef == nil {
		return nil
	}
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()
	return registryRef.cachedChunkIndex
}

// saveSettingsLocked seals RegistrationKey and atomically writes settingsObj
// to deviceSettingsPath; caller holds registryMutexValue.
func (registryRef *DeviceRegistry) saveSettingsLocked(settingsObj DeviceSettings) error {
	persistedCopy := settingsObj
	if persistedCopy.RegistrationKey != "" {
		sealedBytes, protectErr := protectLocalSecret([]byte(persistedCopy.RegistrationKey))
		if protectErr != nil {
			return fmt.Errorf("protect registration key: %w", protectErr)
		}
		persistedCopy.RegistrationKey = string(sealedBytes)
	}

	encodedJson, marshalErr := json.MarshalIndent(persistedCopy, "", "  ")
	if marshalErr != nil {
		return marshalErr
	}
	if mkdirErr := os.MkdirAll(filepath.Dir(registryRef.deviceSettingsPath), 0700); mkdirErr != nil {
		return mkdirErr
	}

	stagedTempFile, tempCreateErr := os.CreateTemp(filepath.Dir(registryRef.deviceSettingsPath), ".filesync-device-*.tmp")
	if tempCreateErr != nil {
		return tempCreateErr
	}
	defer os.Remove(stagedTempFile.Name())

	if chmodErr := stagedTempFile.Chmod(0600); chmodErr != nil {
		stagedTempFile.Close()
		return chmodErr
	}
	_, writeErr := stagedTempFile.Write(encodedJson)
	closeErr := stagedTempFile.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if renameErr := os.Rename(stagedTempFile.Name(), registryRef.deviceSettingsPath); renameErr != nil {
		return renameErr
	}
	_ = os.Chmod(registryRef.deviceSettingsPath, 0600)
	return nil
}

// Configure updates coordinator/client role, address, and optional pairing code,
// saving credentials and waking the background heartbeat worker.
func (registryRef *DeviceRegistry) Configure(enableCoordRole bool, coordAddrStr string, pairingCodeStr string) error {
	coordAddrStr = strings.TrimSpace(coordAddrStr)
	pairingCodeStr = strings.TrimSpace(pairingCodeStr)

	if enableCoordRole {
		coordAddrStr = ""
	} else if coordAddrStr != "" {
		if addrErr := validateCoordinatorAddress(coordAddrStr); addrErr != nil {
			return addrErr
		}
	}

	if !enableCoordRole && pairingCodeStr != "" {
		if coordAddrStr == "" {
			return fmt.Errorf("enter a coordinator address before using a pairing code")
		}
		if len(pairingCodeStr) != 6 || strings.Trim(pairingCodeStr, "0123456789") != "" {
			return fmt.Errorf("pairing code must contain six digits")
		}
	}

	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if enableCoordRole && !registryRef.currentDeviceSettings.Coordinator && (registryRef.hasCoordinatorRegistration || registryRef.registryRegistrationState == RegistrationRegistered) {
		return fmt.Errorf("disconnect or forget the current coordinator before switching to Coordinator mode")
	}
	if !enableCoordRole && registryRef.currentDeviceSettings.Coordinator {
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}

	updatedSettings := registryRef.currentDeviceSettings
	roleOrTargetChanged := enableCoordRole != updatedSettings.Coordinator || coordAddrStr != updatedSettings.CoordinatorAddress

	// Back up paired client identity and certs before entering Coordinator mode.
	if enableCoordRole && !updatedSettings.Coordinator && updatedSettings.CoordinatorAddress != "" && updatedSettings.DeviceID != "" {
		updatedSettings.SavedClient = &SavedClientProfile{
			DeviceID:           updatedSettings.DeviceID,
			CoordinatorID:      updatedSettings.CoordinatorID,
			CAFingerprint:      updatedSettings.CAFingerprint,
			CoordinatorAddress: updatedSettings.CoordinatorAddress,
		}
		registryRef.backupClientCredentials()
	}

	if roleOrTargetChanged {
		updatedSettings.DeviceID = ""
		updatedSettings.CoordinatorID = ""
		updatedSettings.CAFingerprint = ""
		registryRef.clearPeerCredentials()
		registryRef.authorizedPeerDs = make(map[string]bool)
		registryRef.revokedPeerDs = make(map[string]bool)
	}

	updatedSettings.Coordinator, updatedSettings.CoordinatorAddress = enableCoordRole, coordAddrStr
	if !enableCoordRole {
		registryRef.activePairingCode = ""
		registryRef.pairingCodeExpiry = time.Time{}
		registryRef.pairingAttemptHistory = make(map[string]pairingAttemptState)
	}
	if saveErr := registryRef.saveSettingsLocked(updatedSettings); saveErr != nil {
		return saveErr
	}

	priorState := registryRef.registryRegistrationState
	registryRef.currentDeviceSettings = updatedSettings
	if enableCoordRole {
		if pkiErr := registryRef.ensurePKILocked(); pkiErr != nil {
			return pkiErr
		}
	}

	registryRef.pendingPairingCode = pairingCodeStr
	registryRef.pairingRetryPaused = false
	registryRef.pairingAttemptsRemaining = 5
	registryRef.pairingLockoutExpiry = time.Time{}
	registryRef.registryGenerationValue++
	registryRef.hasCoordinatorRegistration = false
	registryRef.registryRegistrationState = RegistrationRegistering
	registryRef.registryLastError = "Registering..."

	if !enableCoordRole && coordAddrStr == "" {
		registryRef.registryRegistrationState = RegistrationNotConfigured
		registryRef.pairingRetryPaused = false
		registryRef.registryLastError = "Choose a coordinator to connect"
	} else if !enableCoordRole && pairingCodeStr == "" && (updatedSettings.DeviceID == "" || priorState == RegistrationRevoked) {
		registryRef.registryRegistrationState = RegistrationPairingNeeded
		registryRef.pairingRetryPaused = true
		registryRef.registryLastError = "A pairing code is required"
	}

	registryRef.registrationRetryDelay = 5 * time.Second
	registryRef.nextRegistrationAttempt = time.Time{}
	registryRef.failedReconnectCount = 0

	select {
	case registryRef.registryWakeSignal <- struct{}{}:
	default:
	}
	return nil
}

// Disconnect pauses client heartbeats while keeping saved identity and certs.
func (registryRef *DeviceRegistry) Disconnect() error {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if registryRef.currentDeviceSettings.Coordinator {
		return fmt.Errorf("disconnect is only available in client mode")
	}
	if registryRef.currentDeviceSettings.CoordinatorAddress == "" && registryRef.currentDeviceSettings.DeviceID == "" {
		return fmt.Errorf("not connected to a coordinator")
	}

	registryRef.pairingRetryPaused = true
	registryRef.hasCoordinatorRegistration = false
	registryRef.registryRegistrationState = RegistrationDisconnected
	registryRef.registryLastError = "Disconnected from coordinator"
	registryRef.registryGenerationValue++

	select {
	case registryRef.registryWakeSignal <- struct{}{}:
	default:
	}
	return nil
}

// RestoreClientOrReset restores a backed-up client profile in Disconnected
// state if its certificates remain valid, or resets to an unconfigured client.
func (registryRef *DeviceRegistry) RestoreClientOrReset() error {
	registryRef.registryMutexValue.Lock()
	if registryRef.currentDeviceSettings.Coordinator {
		registryRef.registryMutexValue.Unlock()
		return fmt.Errorf("end the active coordinator session before switching to Client mode")
	}
	if !registryRef.currentDeviceSettings.Coordinator && registryRef.currentDeviceSettings.CoordinatorAddress != "" && registryRef.currentDeviceSettings.DeviceID != "" {
		registryRef.registryMutexValue.Unlock()
		return nil
	}

	savedProfile := registryRef.currentDeviceSettings.SavedClient
	if savedProfile == nil || savedProfile.CoordinatorAddress == "" || savedProfile.DeviceID == "" {
		registryRef.registryMutexValue.Unlock()
		return registryRef.Configure(false, "", "")
	}
	if !registryRef.restoreClientCredentials(savedProfile.DeviceID, savedProfile.CAFingerprint) {
		clearedSettings := registryRef.currentDeviceSettings
		clearedSettings.SavedClient = nil
		_ = registryRef.saveSettingsLocked(clearedSettings)
		registryRef.currentDeviceSettings = clearedSettings
		registryRef.clearSavedCredentials()
		registryRef.registryMutexValue.Unlock()
		return registryRef.Configure(false, "", "")
	}

	restoredSettings := registryRef.currentDeviceSettings
	restoredSettings.Coordinator = false
	restoredSettings.CoordinatorAddress = savedProfile.CoordinatorAddress
	restoredSettings.DeviceID = savedProfile.DeviceID
	restoredSettings.CoordinatorID = savedProfile.CoordinatorID
	restoredSettings.CAFingerprint = savedProfile.CAFingerprint
	registryRef.activePairingCode = ""
	registryRef.pairingCodeExpiry = time.Time{}
	registryRef.pairingAttemptHistory = make(map[string]pairingAttemptState)
	if saveErr := registryRef.saveSettingsLocked(restoredSettings); saveErr != nil {
		registryRef.registryMutexValue.Unlock()
		return saveErr
	}

	registryRef.currentDeviceSettings = restoredSettings
	registryRef.pendingPairingCode = ""
	registryRef.pairingRetryPaused = true
	registryRef.failedReconnectCount = 0
	registryRef.hasCoordinatorRegistration = false
	registryRef.registryRegistrationState = RegistrationDisconnected
	registryRef.registryLastError = "Disconnected from coordinator"
	registryRef.registryGenerationValue++

	select {
	case registryRef.registryWakeSignal <- struct{}{}:
	default:
	}
	registryRef.registryMutexValue.Unlock()
	return nil
}

// ForgetClientRegistration clears active and backed-up client registration data.
func (registryRef *DeviceRegistry) ForgetClientRegistration() error {
	registryRef.registryMutexValue.Lock()
	clearedSettings := registryRef.currentDeviceSettings
	clearedSettings.SavedClient = nil
	_ = registryRef.saveSettingsLocked(clearedSettings)
	registryRef.currentDeviceSettings = clearedSettings
	registryRef.clearSavedCredentials()
	registryRef.registryMutexValue.Unlock()
	return registryRef.Configure(false, "", "")
}

// StopCoordinator exits coordinator mode and resets pairing state.
func (registryRef *DeviceRegistry) StopCoordinator() error {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if !registryRef.currentDeviceSettings.Coordinator {
		return fmt.Errorf("coordinator mode is not currently active")
	}

	updatedSettings := registryRef.currentDeviceSettings
	updatedSettings.Coordinator = false
	updatedSettings.CoordinatorAddress = ""
	if saveErr := registryRef.saveSettingsLocked(updatedSettings); saveErr != nil {
		return saveErr
	}

	registryRef.currentDeviceSettings = updatedSettings
	registryRef.activePairingCode = ""
	registryRef.pairingCodeExpiry = time.Time{}
	registryRef.pairingAttemptHistory = make(map[string]pairingAttemptState)
	registryRef.pendingPairingCode = ""
	registryRef.pairingRetryPaused = false
	registryRef.hasCoordinatorRegistration = false
	registryRef.registryRegistrationState = RegistrationNotConfigured
	registryRef.registryLastError = "Coordinator session ended"
	registryRef.registryGenerationValue++

	select {
	case registryRef.registryWakeSignal <- struct{}{}:
	default:
	}
	return nil
}

// Status returns a thread-safe public RegistrationStatus snapshot.
func (registryRef *DeviceRegistry) Status() RegistrationStatus {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	coordAddrStr := registryRef.currentDeviceSettings.CoordinatorAddress
	if registryRef.currentDeviceSettings.Coordinator {
		coordAddrStr = registryRef.localBindAddress
	}

	retrySecs := 0
	if registryRef.nextRegistrationAttempt.After(time.Now()) {
		retrySecs = int(time.Until(registryRef.nextRegistrationAttempt).Round(time.Second) / time.Second)
		if retrySecs < 1 {
			retrySecs = 1
		}
	}

	blockedUntilStr := ""
	if registryRef.pairingLockoutExpiry.After(time.Now()) {
		blockedUntilStr = registryRef.pairingLockoutExpiry.UTC().Format(time.RFC3339)
	}

	pairingWindowMins := registryRef.currentDeviceSettings.PairingMinutes
	if pairingWindowMins != 1 && pairingWindowMins != 2 && pairingWindowMins != 5 {
		pairingWindowMins = 2
	}

	return RegistrationStatus{
		DeviceID:                 registryRef.currentDeviceSettings.DeviceID,
		DeviceName:               registryRef.currentDisplayName,
		LocalAddress:             registryRef.localBindAddress,
		Coordinator:              registryRef.currentDeviceSettings.Coordinator,
		CoordinatorAddress:       coordAddrStr,
		Configured:               registryRef.currentDeviceSettings.Coordinator || coordAddrStr != "",
		Registered:               registryRef.hasCoordinatorRegistration,
		State:                    string(registryRef.registryRegistrationState),
		RetryInSeconds:           retrySecs,
		PairingAttemptsRemaining: registryRef.pairingAttemptsRemaining,
		PairingBlockedUntil:      blockedUntilStr,
		LastError:                registryRef.registryLastError,
		Discoverable:             !registryRef.currentDeviceSettings.HiddenFromDiscovery,
		PairingMinutes:           pairingWindowMins,
	}
}

// SetCoordinatorOptions saves custom display name, LAN discoverability, and
// pairing duration, updating the local coordinator database row if active.
func (registryRef *DeviceRegistry) SetCoordinatorOptions(customNodeTitle string, allowLanBeacon bool, pairingWindowMins int) error {
	trimmedTitle := strings.TrimSpace(customNodeTitle)
	if len(trimmedTitle) > 255 {
		return fmt.Errorf("coordinator name must be 255 characters or fewer")
	}
	if pairingWindowMins != 1 && pairingWindowMins != 2 && pairingWindowMins != 5 {
		pairingWindowMins = 2
	}

	resolvedTitle := trimmedTitle
	if resolvedTitle == "" {
		osHostName, hostErr := os.Hostname()
		if hostErr != nil {
			return hostErr
		}
		resolvedTitle = osHostName
	}

	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	updatedSettings := registryRef.currentDeviceSettings
	updatedSettings.CustomName = trimmedTitle
	updatedSettings.HiddenFromDiscovery = !allowLanBeacon
	updatedSettings.PairingMinutes = pairingWindowMins
	if saveErr := registryRef.saveSettingsLocked(updatedSettings); saveErr != nil {
		return saveErr
	}

	registryRef.currentDeviceSettings = updatedSettings
	registryRef.currentDisplayName = resolvedTitle
	if updatedSettings.Coordinator && updatedSettings.DeviceID != "" && registryRef.registryDatabaseValue != nil {
		_, _ = registryRef.registryDatabaseValue.Exec("UPDATE device_registry SET name = ? WHERE device_id = ?", resolvedTitle, updatedSettings.DeviceID)
	}
	return nil
}

// Close stops the background heartbeat goroutine and waits for exit.
func (registryRef *DeviceRegistry) Close() {
	registryRef.registryCancelService()
	<-registryRef.registryDoneSignal
}

// Handler returns the HTTP ServeMux for /devices/* coordinator routes.
func (registryRef *DeviceRegistry) Handler() http.Handler {
	deviceMux := http.NewServeMux()
	deviceMux.HandleFunc("/devices/register", func(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
		registryRef.handleDeviceRegistration(respWriter, inboundHttpReq, false)
	})
	deviceMux.HandleFunc("/devices/heartbeat", func(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
		registryRef.handleDeviceRegistration(respWriter, inboundHttpReq, true)
	})
	deviceMux.HandleFunc("/devices", registryRef.handleDeviceList)
	deviceMux.HandleFunc("/devices/revocations", registryRef.handlePeerRevocations)
	return deviceMux
}

// handleDeviceRegistration authenticates /devices/register or /devices/heartbeat
// requests and delegates enrollment/refresh to acceptDeviceRegistration.
func (registryRef *DeviceRegistry) handleDeviceRegistration(respWriter http.ResponseWriter, inboundHttpReq *http.Request, isHeartbeatCall bool) {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", "POST")
		http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	if isHeartbeatCall {
		if _, hasCert := VerifiedPeerDeviceID(inboundHttpReq); !hasCert {
			writeCoordinatorError(respWriter, &coordinatorRequestError{
				Code: coordinatorErrorAuthentication, Message: "valid mutual TLS client certificate is required", StatusCode: http.StatusUnauthorized,
			})
			return
		}
	}

	rawBodyBytes, bodyReadErr := readAuthenticationBody(respWriter, inboundHttpReq)
	if bodyReadErr != nil {
		http.Error(respWriter, "Invalid registration request", http.StatusBadRequest)
		return
	}

	var parsedRegReq deviceRegistrationRequest
	if jsonErr := readTransferJSON(respWriter, inboundHttpReq, &parsedRegReq); jsonErr != nil {
		http.Error(respWriter, "Invalid registration request", http.StatusBadRequest)
		return
	}
	if parsedRegReq.Name == "" || len(parsedRegReq.Name) > 255 || parsedRegReq.Port < 1 || parsedRegReq.Port > 65535 {
		http.Error(respWriter, "Invalid device registration fields", http.StatusBadRequest)
		return
	}

	if isHeartbeatCall {
		if _, authErr := registryRef.authenticateRegisteredRequest(inboundHttpReq, rawBodyBytes, parsedRegReq.DeviceID); authErr != nil {
			var coordErrPtr *coordinatorRequestError
			if errors.As(authErr, &coordErrPtr) {
				writeCoordinatorError(respWriter, coordErrPtr)
			} else {
				writeCoordinatorError(respWriter, &coordinatorRequestError{Code: coordinatorErrorAuthentication, Message: authErr.Error(), StatusCode: http.StatusUnauthorized})
			}
			return
		}
	} else {
		decodedKey, keyHexErr := hex.DecodeString(parsedRegReq.RegistrationKey)
		if keyHexErr != nil || len(decodedKey) != 16 {
			http.Error(respWriter, "Invalid device registration fields", http.StatusBadRequest)
			return
		}
		if inboundHttpReq.Header.Get(deviceIDHeader) != parsedRegReq.DeviceID {
			http.Error(respWriter, "Registration identity does not match the signed request", http.StatusUnauthorized)
			return
		}
		if sigErr := verifyRequestSignature(inboundHttpReq, rawBodyBytes, parsedRegReq.RegistrationKey); sigErr != nil {
			http.Error(respWriter, sigErr.Error(), http.StatusUnauthorized)
			return
		}
		noncePrincipal := parsedRegReq.DeviceID
		if noncePrincipal == "" {
			noncePrincipal = parsedRegReq.RegistrationKey
		}
		if nonceErr := registryRef.rememberRequestNonce(noncePrincipal, inboundHttpReq.Header.Get(pairingNonceHeader)); nonceErr != nil {
			http.Error(respWriter, nonceErr.Error(), http.StatusUnauthorized)
			return
		}
	}

	remotePeerIp, _, splitErr := net.SplitHostPort(inboundHttpReq.RemoteAddr)
	if splitErr != nil {
		http.Error(respWriter, "Cannot determine peer IP", http.StatusBadRequest)
		return
	}

	regReplyObj, acceptErr := registryRef.acceptDeviceRegistration(inboundHttpReq.Context(), parsedRegReq, remotePeerIp, isHeartbeatCall)
	if acceptErr != nil {
		var coordErrPtr *coordinatorRequestError
		if errors.As(acceptErr, &coordErrPtr) {
			writeCoordinatorError(respWriter, coordErrPtr)
		} else {
			writeCoordinatorError(respWriter, &coordinatorRequestError{Code: coordinatorErrorUnavailable, Message: acceptErr.Error(), StatusCode: http.StatusServiceUnavailable})
		}
		return
	}
	writeTransferJSON(respWriter, regReplyObj)
}

// loadAuthorizationLocked reads active and revoked device IDs from SQLite;
// caller holds registryMutexValue.
func (registryRef *DeviceRegistry) loadAuthorizationLocked() ([]string, []string) {
	authorizedList := make([]string, 0)
	revokedList := make([]string, 0)
	if registryRef.registryDatabaseValue == nil {
		return authorizedList, revokedList
	}

	if activeRows, queryErr := registryRef.registryDatabaseValue.Query("SELECT device_id FROM device_registry ORDER BY device_id"); queryErr == nil {
		for activeRows.Next() {
			var devID string
			if activeRows.Scan(&devID) == nil {
				authorizedList = append(authorizedList, devID)
			}
		}
		if activeRows.Err() != nil {
			authorizedList = authorizedList[:0]
		}
		activeRows.Close()
	}

	if revRows, queryErr := registryRef.registryDatabaseValue.Query("SELECT device_id FROM revoked_devices ORDER BY device_id"); queryErr == nil {
		for revRows.Next() {
			var devID string
			if revRows.Scan(&devID) == nil {
				revokedList = append(revokedList, devID)
			}
		}
		if revRows.Err() != nil {
			revokedList = revokedList[:0]
		}
		revRows.Close()
	}
	return authorizedList, revokedList
}

// applyAuthorizationSnapshot updates in-memory allowed and revoked peer sets.
func (registryRef *DeviceRegistry) applyAuthorizationSnapshot(authorizedList, revokedList []string) {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if authorizedList != nil {
		nextAuthMap := make(map[string]bool, len(authorizedList))
		for _, devID := range authorizedList {
			nextAuthMap[devID] = true
		}
		registryRef.authorizedPeerDs = nextAuthMap
	}
	if revokedList != nil {
		nextRevMap := make(map[string]bool, len(revokedList))
		for _, devID := range revokedList {
			nextRevMap[devID] = true
			delete(registryRef.authorizedPeerDs, devID)
		}
		registryRef.revokedPeerDs = nextRevMap
	}
}

// snapshotPeersLocked lists currently online client peers from SQLite while
// holding registryMutexValue.
func (registryRef *DeviceRegistry) snapshotPeersLocked() []Device {
	onlinePeerList := make([]Device, 0)
	if registryRef.registryDatabaseValue == nil || !registryRef.currentDeviceSettings.Coordinator {
		return onlinePeerList
	}

	offlineCutoff := time.Now().Add(-30 * time.Second).UnixNano()
	peerRows, queryErr := registryRef.registryDatabaseValue.Query("SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY device_id")
	if queryErr != nil {
		return onlinePeerList
	}
	defer peerRows.Close()

	for peerRows.Next() {
		var peerItem Device
		var lastSeenNs int64
		if peerRows.Scan(&peerItem.DeviceID, &peerItem.DeviceName, &peerItem.DeviceIP, &peerItem.DevicePort, &lastSeenNs) != nil {
			continue
		}
		if peerItem.DeviceID != registryRef.currentDeviceSettings.DeviceID && lastSeenNs >= offlineCutoff && lastSeenNs >= registryRef.registryStartedCount {
			onlinePeerList = append(onlinePeerList, peerItem)
		}
	}
	if peerRows.Err() != nil {
		return nil
	}
	return onlinePeerList
}

// notifyPeersRevocation pushes updated authorization lists to online peers.
func (registryRef *DeviceRegistry) notifyPeersRevocation(targetPeers []Device, authorizedList, revokedList []string) {
	if len(targetPeers) == 0 {
		return
	}
	noticeJsonBytes, marshalErr := json.Marshal(deviceRevocationNotice{
		AuthorizedDeviceIDs: authorizedList,
		RevokedDeviceIDs:    revokedList,
	})
	if marshalErr != nil {
		return
	}

	baseCtx := registryRef.registryServiceContext
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	broadcastCtx, cancelCastFn := context.WithTimeout(baseCtx, 500*time.Millisecond)
	defer cancelCastFn()

	coordHttpClient := registryRef.CoordinatorHTTPClient()
	var castWaitGroup sync.WaitGroup
	for _, peerItem := range targetPeers {
		if peerItem.DeviceIP == "" || peerItem.DevicePort < 1 {
			continue
		}
		castWaitGroup.Add(1)
		go func(targetPeer Device) {
			defer castWaitGroup.Done()
			postUrl := "https://" + net.JoinHostPort(targetPeer.DeviceIP, strconv.Itoa(targetPeer.DevicePort)) + "/devices/revocations"
			outboundReq, reqBuildErr := http.NewRequestWithContext(broadcastCtx, http.MethodPost, postUrl, bytes.NewReader(noticeJsonBytes))
			if reqBuildErr != nil {
				return
			}
			outboundReq.Header.Set("Content-Type", "application/json")
			if peerResp, reqErr := coordHttpClient.Do(outboundReq); reqErr == nil {
				peerResp.Body.Close()
			}
		}(peerItem)
	}
	castWaitGroup.Wait()
}

// handlePeerRevocations accepts revocation pushes from the pinned coordinator.
func (registryRef *DeviceRegistry) handlePeerRevocations(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodPost {
		respWriter.Header().Set("Allow", http.MethodPost)
		http.Error(respWriter, "Only POST requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	certDevID, hasCert := VerifiedPeerDeviceID(inboundHttpReq)
	if !hasCert {
		http.Error(respWriter, "Valid mutual TLS client certificate required", http.StatusUnauthorized)
		return
	}

	registryRef.registryMutexValue.Lock()
	pinnedCoordID := registryRef.currentDeviceSettings.CoordinatorID
	registryRef.registryMutexValue.Unlock()
	if pinnedCoordID == "" || certDevID != pinnedCoordID {
		http.Error(respWriter, "Only the pinned coordinator may push revocations", http.StatusUnauthorized)
		return
	}

	var noticePayload deviceRevocationNotice
	if jsonErr := readTransferJSON(respWriter, inboundHttpReq, &noticePayload); jsonErr != nil {
		http.Error(respWriter, "Invalid revocation notice", http.StatusBadRequest)
		return
	}
	registryRef.applyAuthorizationSnapshot(noticePayload.AuthorizedDeviceIDs, noticePayload.RevokedDeviceIDs)
	writeTransferJSON(respWriter, struct {
		Updated bool `json:"updated"`
	}{true})
}

// acceptDeviceRegistration enrolls new paired devices, signs peer CSRs,
// refreshes heartbeat timestamps, and returns the updated authorization snapshot.
func (registryRef *DeviceRegistry) acceptDeviceRegistration(callerCancelCtx context.Context, regReqObj deviceRegistrationRequest, remotePeerIp string, isHeartbeatCall bool) (deviceRegistrationResponse, error) {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if !registryRef.currentDeviceSettings.Coordinator {
		return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorErrorUnavailable, Message: "this device is not the coordinator", StatusCode: http.StatusServiceUnavailable}
	}
	if pkiErr := registryRef.ensurePKILocked(); pkiErr != nil {
		return deviceRegistrationResponse{}, pkiErr
	}

	registryRef.peerTLSMutex.RLock()
	caCertPtr := registryRef.coordinatorRootCert
	caPrivateKey := registryRef.coordinatorSigningKey
	caPemStr := registryRef.coordinatorCertificatePEM
	caFingerprintHex := registryRef.registryCAFingerprint
	registryRef.peerTLSMutex.RUnlock()

	var assignedDevID string
	var lookupErr error
	if isHeartbeatCall {
		var revCount int
		if revErr := registryRef.registryDatabaseValue.QueryRowContext(callerCancelCtx, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", regReqObj.DeviceID).Scan(&revCount); revErr == nil && revCount > 0 {
			return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
		}
		lookupErr = registryRef.registryDatabaseValue.QueryRowContext(callerCancelCtx, "SELECT device_id FROM device_registry WHERE device_id=?", regReqObj.DeviceID).Scan(&assignedDevID)
	} else {
		lookupErr = registryRef.registryDatabaseValue.QueryRowContext(callerCancelCtx, "SELECT device_id FROM device_registry WHERE registration_key=?", regReqObj.RegistrationKey).Scan(&assignedDevID)
	}

	if isHeartbeatCall && (lookupErr == sql.ErrNoRows || (lookupErr == nil && assignedDevID != regReqObj.DeviceID)) {
		return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
	}
	if lookupErr != nil && lookupErr != sql.ErrNoRows {
		return deviceRegistrationResponse{}, lookupErr
	}

	isSelfCoordinator := regReqObj.RegistrationKey == registryRef.currentDeviceSettings.RegistrationKey
	isNewRemotePeer := false
	if lookupErr == sql.ErrNoRows {
		pairingWindowOpen := registryRef.pairingCodeExpiry.After(time.Now())
		if !isSelfCoordinator {
			if blockDeadline := registryRef.pairingDeadlineLocked(remotePeerIp); blockDeadline.After(time.Now()) {
				return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingBlocked, Message: "too many incorrect pairing attempts", AttemptsRemaining: 0, RetryAt: blockDeadline.UTC().Format(time.RFC3339), StatusCode: http.StatusTooManyRequests}
			}
			if !pairingWindowOpen {
				return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingRequired, Message: "coordinator pairing is closed or expired", StatusCode: http.StatusForbidden}
			}
			if !pairingCodeMatches(regReqObj.PairingCode, registryRef.activePairingCode) {
				triesLeft, blockDeadline := registryRef.recordFailureLocked(remotePeerIp)
				if blockDeadline.After(time.Now()) {
					return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingBlocked, Message: "too many incorrect pairing attempts", AttemptsRemaining: 0, RetryAt: blockDeadline.UTC().Format(time.RFC3339), StatusCode: http.StatusTooManyRequests}
				}
				return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorPairingInvalid, Message: "pairing code is incorrect", AttemptsRemaining: triesLeft, StatusCode: http.StatusForbidden}
			}
		}

		var tokenErr error
		assignedDevID, tokenErr = newDeviceToken()
		if tokenErr != nil {
			return deviceRegistrationResponse{}, tokenErr
		}
		isNewRemotePeer = !isSelfCoordinator
	} else if !isHeartbeatCall && regReqObj.DeviceID != "" {
		var revCount int
		if revErr := registryRef.registryDatabaseValue.QueryRowContext(callerCancelCtx, "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", assignedDevID).Scan(&revCount); revErr == nil && revCount > 0 {
			return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
		}
	}

	var issuedPeerPem string
	if !isSelfCoordinator && !isHeartbeatCall && strings.TrimSpace(regReqObj.CSRPEM) == "" {
		return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorErrorAuthentication, Message: "device certificate signing request is required", StatusCode: http.StatusBadRequest}
	}
	if strings.TrimSpace(regReqObj.CSRPEM) != "" {
		signedPemStr, _, signErr := signPeerCSR(caCertPtr, caPrivateKey, []byte(regReqObj.CSRPEM), assignedDevID, remotePeerIp, regReqObj.Name)
		if signErr != nil {
			return deviceRegistrationResponse{}, &coordinatorRequestError{Code: coordinatorErrorAuthentication, Message: signErr.Error(), StatusCode: http.StatusBadRequest}
		}
		issuedPeerPem = signedPemStr
	}

	lastSeenNs := time.Now().UnixNano()
	var persistErr error
	if isHeartbeatCall {
		_, persistErr = registryRef.registryDatabaseValue.ExecContext(callerCancelCtx, "UPDATE device_registry SET name=?,ip=?,port=?,last_seen=? WHERE device_id=?", regReqObj.Name, remotePeerIp, regReqObj.Port, lastSeenNs, assignedDevID)
	} else {
		_, persistErr = registryRef.registryDatabaseValue.ExecContext(callerCancelCtx, `INSERT INTO device_registry (registration_key,device_id,name,ip,port,last_seen)
			VALUES (?,?,?,?,?,?) ON CONFLICT(registration_key) DO UPDATE SET name=excluded.name,
			ip=excluded.ip,port=excluded.port,last_seen=excluded.last_seen`, regReqObj.RegistrationKey, assignedDevID, regReqObj.Name, remotePeerIp, regReqObj.Port, lastSeenNs)
	}
	if persistErr != nil {
		return deviceRegistrationResponse{}, persistErr
	}

	if isNewRemotePeer {
		delete(registryRef.pairingAttemptHistory, remotePeerIp)
		_, _ = registryRef.registryDatabaseValue.ExecContext(callerCancelCtx, "DELETE FROM revoked_devices WHERE device_id=?", assignedDevID)
		delete(registryRef.revokedPeerDs, assignedDevID)
	}
	if registryRef.authorizedPeerDs == nil {
		registryRef.authorizedPeerDs = make(map[string]bool)
	}
	registryRef.authorizedPeerDs[assignedDevID] = true
	authorizedList, revokedList := registryRef.loadAuthorizationLocked()

	coordDevID := registryRef.currentDeviceSettings.DeviceID
	if coordDevID == "" && isSelfCoordinator {
		coordDevID = assignedDevID
	}

	peerDeviceObj := Device{
		DeviceID:      assignedDevID,
		CoordinatorID: coordDevID,
		CAFingerprint: caFingerprintHex,
		DeviceName:    regReqObj.Name,
		DeviceIP:      remotePeerIp,
		DevicePort:    regReqObj.Port,
		DeviceOnline:  true,
		LastSeen:      time.Unix(0, lastSeenNs).UTC().Format(time.RFC3339),
	}
	return deviceRegistrationResponse{
		Device:              peerDeviceObj,
		CACertPEM:           caPemStr,
		CAFingerprint:       caFingerprintHex,
		PeerCertPEM:         issuedPeerPem,
		AuthorizedDeviceIDs: authorizedList,
		RevokedDeviceIDs:    revokedList,
	}, nil
}

// handleDeviceList serves GET /devices for authenticated registered peers.
func (registryRef *DeviceRegistry) handleDeviceList(respWriter http.ResponseWriter, inboundHttpReq *http.Request) {
	if inboundHttpReq.Method != http.MethodGet {
		respWriter.Header().Set("Allow", "GET")
		http.Error(respWriter, "Only GET requests are allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, authErr := registryRef.authenticateRegisteredRequest(inboundHttpReq, nil, ""); authErr != nil {
		http.Error(respWriter, authErr.Error(), http.StatusUnauthorized)
		return
	}

	enrolledPeers, readErr := registryRef.readRegisteredDevices(inboundHttpReq.Context())
	if readErr != nil {
		http.Error(respWriter, readErr.Error(), http.StatusServiceUnavailable)
		return
	}
	writeTransferJSON(respWriter, enrolledPeers)
}

// readRegisteredDevices queries SQLite for all enrolled peers and computes
// online status against a 30-second heartbeat window.
func (registryRef *DeviceRegistry) readRegisteredDevices(callerCancelCtx context.Context) ([]Device, error) {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if !registryRef.currentDeviceSettings.Coordinator {
		return nil, fmt.Errorf("this device is not the coordinator")
	}

	peerRows, queryErr := registryRef.registryDatabaseValue.QueryContext(callerCancelCtx, "SELECT device_id,name,ip,port,last_seen FROM device_registry ORDER BY name,device_id")
	if queryErr != nil {
		return nil, queryErr
	}
	defer peerRows.Close()

	enrolledPeers := make([]Device, 0)
	offlineCutoff := time.Now().Add(-30 * time.Second).UnixNano()
	for peerRows.Next() {
		var peerItem Device
		var lastSeenNs int64
		if scanErr := peerRows.Scan(&peerItem.DeviceID, &peerItem.DeviceName, &peerItem.DeviceIP, &peerItem.DevicePort, &lastSeenNs); scanErr != nil {
			return nil, scanErr
		}
		peerItem.DeviceOnline = lastSeenNs >= offlineCutoff && lastSeenNs >= registryRef.registryStartedCount
		peerItem.LastSeen = time.Unix(0, lastSeenNs).UTC().Format(time.RFC3339)
		peerItem.Coordinator = peerItem.DeviceID == registryRef.currentDeviceSettings.DeviceID
		enrolledPeers = append(enrolledPeers, peerItem)
	}
	return enrolledPeers, peerRows.Err()
}

// Devices returns enrolled peers from local SQLite when coordinator, or via
// coordinator RPC when running as a client.
func (registryRef *DeviceRegistry) Devices() ([]Device, error) {
	regStatusSnap := registryRef.Status()
	callTimedCtx, cancelCallFn := context.WithTimeout(registryRef.registryServiceContext, 5*time.Second)
	defer cancelCallFn()

	if regStatusSnap.Coordinator {
		return registryRef.readRegisteredDevices(callTimedCtx)
	}
	if !regStatusSnap.Configured {
		return nil, fmt.Errorf("select a coordinator first")
	}

	var enrolledPeers []Device
	if rpcErr := registryRef.sendRegistryRequest(callTimedCtx, regStatusSnap.CoordinatorAddress, "/devices", nil, &enrolledPeers); rpcErr != nil {
		return nil, rpcErr
	}
	if enrolledPeers == nil {
		enrolledPeers = make([]Device, 0)
	}
	return enrolledPeers, nil
}
