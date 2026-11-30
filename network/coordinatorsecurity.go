// Author: Rabindra Neupane
package network

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	// Identify the device claiming to have signed a request.
	deviceIDHeader       = "X-FileSync-Device-ID"
	// Carry the request time used to check freshness.
	timestampHeader      = "X-FileSync-Timestamp"
	// Carry the unique value used to reject repeated requests.
	nonceHeader          = "X-FileSync-Nonce"
	// Carry the proof that a device signed the request.
	signatureHeader      = "X-FileSync-Signature"
	// Allow a small difference between the devices' clocks.
	requestTimeSkew      = 30 * time.Second
	// Keep used nonce values until they can no longer be reused.
	nonceLifetime        = 2 * time.Minute
	// Limit how long a coordinator pairing code stays active.
	pairingLifetime      = 2 * time.Minute
	// Count failures within five minutes of the first attempt.
	pairingFailureWindow = 5 * time.Minute
	// Block further pairing attempts for five minutes after too many failures.
	pairingBlockDuration = 5 * time.Minute
)

// Rabindra Neupane
// PairingStatus describes whether the coordinator is accepting one new device.
type PairingStatus struct {
	Active    bool   `json:"active"`
	Code      string `json:"code,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// Rabindra Neupane
// pairingAttempt tracks failed codes from one network address.
type pairingAttempt struct {
	Failures     int
	WindowStart  time.Time
	BlockedUntil time.Time
}

// Rabindra Neupane
// readAuthenticationBody reads a bounded body and restores it for normal JSON decoding.
func readAuthenticationBody(responseWriter http.ResponseWriter, request *http.Request) ([]byte, error) {
	// Limit authentication requests before reading them into memory.
	request.Body = http.MaxBytesReader(responseWriter, request.Body, 8<<20)
	body, bodyReadingError := io.ReadAll(request.Body)
	if bodyReadingError != nil {
		return nil, bodyReadingError
	}
	// Restore the same bytes so the endpoint can decode the request normally.
	request.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

// Rabindra Neupane
// newPairingCode creates a random six-digit code for a short pairing window.
func newPairingCode() (string, error) {
	// Read random bytes until a value can be converted without modulo bias.
	var randomValue [4]byte
	for {
		if _, randomReadingError := rand.Read(randomValue[:]); randomReadingError != nil {
			return "", randomReadingError
		}
		value := uint32(randomValue[0])<<24 | uint32(randomValue[1])<<16 | uint32(randomValue[2])<<8 | uint32(randomValue[3])
		if value < 4294000000 {
			return fmt.Sprintf("%06d", value%1000000), nil
		}
	}
}

// Rabindra Neupane
// requestSignaturePayload builds the exact data covered by an HMAC signature.
func requestSignaturePayload(method string, requestURI string, timestamp string, nonce string, body []byte) []byte {
	// Hash the body so large JSON requests do not need to be copied into the signature text.
	bodyHash := sha256.Sum256(body)
	return []byte(method + "\n" + requestURI + "\n" + timestamp + "\n" + nonce + "\n" + hex.EncodeToString(bodyHash[:]))
}

// Rabindra Neupane
// signCoordinatorRequest proves that a request came from a device holding its secret.
func signCoordinatorRequest(request *http.Request, body []byte, deviceID string, registrationKey string) error {
	// Decode the saved secret before using it as the HMAC key.
	secret, secretDecodingError := hex.DecodeString(registrationKey)
	if secretDecodingError != nil || len(secret) != 16 {
		return fmt.Errorf("invalid local registration secret")
	}
	// Create a fresh timestamp and nonce for replay protection.
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, nonceGenerationError := newDeviceToken()
	if nonceGenerationError != nil {
		return nonceGenerationError
	}
	// Sign the request method, path, time, nonce, and body hash.
	signature := hmac.New(sha256.New, secret)
	signature.Write(requestSignaturePayload(request.Method, request.URL.RequestURI(), timestamp, nonce, body))
	request.Header.Set(deviceIDHeader, deviceID)
	request.Header.Set(timestampHeader, timestamp)
	request.Header.Set(nonceHeader, nonce)
	request.Header.Set(signatureHeader, hex.EncodeToString(signature.Sum(nil)))
	return nil
}

// Rabindra Neupane
// verifyRequestSignature validates the HMAC and rejects stale request timestamps.
func verifyRequestSignature(request *http.Request, body []byte, registrationKey string) error {
	// Read and validate the timestamp supplied by the sender.
	timestampText := request.Header.Get(timestampHeader)
	timestampValue, timestampParsingError := strconv.ParseInt(timestampText, 10, 64)
	if timestampParsingError != nil {
		return fmt.Errorf("missing or invalid authentication timestamp")
	}
	requestTime := time.Unix(timestampValue, 0)
	if time.Since(requestTime) > requestTimeSkew || time.Until(requestTime) > requestTimeSkew {
		return fmt.Errorf("authentication timestamp is outside the allowed window")
	}
	// Validate the random nonce and supplied signature format.
	nonce := request.Header.Get(nonceHeader)
	providedSignature, signatureDecodingError := hex.DecodeString(request.Header.Get(signatureHeader))
	if len(nonce) != 32 || signatureDecodingError != nil || len(providedSignature) != sha256.Size {
		return fmt.Errorf("missing or invalid authentication signature")
	}
	// Decode the device secret and calculate the expected signature.
	secret, secretDecodingError := hex.DecodeString(registrationKey)
	if secretDecodingError != nil || len(secret) != 16 {
		return fmt.Errorf("invalid registered device secret")
	}
	expectedSignature := hmac.New(sha256.New, secret)
	expectedSignature.Write(requestSignaturePayload(request.Method, request.URL.RequestURI(), timestampText, nonce, body))
	// Compare signatures in constant time to avoid leaking partial matches.
	if !hmac.Equal(providedSignature, expectedSignature.Sum(nil)) {
		return fmt.Errorf("request authentication failed")
	}
	return nil
}

// Rabindra Neupane
// rememberRequestNonce rejects a valid signed request when its nonce was already used.
func (registry *DeviceRegistry) rememberRequestNonce(principal string, nonce string) error {
	// Lock the replay cache while pruning and adding entries.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	now := time.Now()
	// Drop expired nonces before testing whether the current one was used.
	for nonceKey, expiry := range registry.usedNonces {
		if !expiry.After(now) {
			delete(registry.usedNonces, nonceKey)
		}
	}
	// Reject an exact device-and-nonce pair that is still active.
	nonceKey := principal + ":" + nonce
	if _, alreadyUsed := registry.usedNonces[nonceKey]; alreadyUsed {
		return fmt.Errorf("authentication nonce was already used")
	}
	registry.usedNonces[nonceKey] = now.Add(nonceLifetime)
	return nil
}

// Rabindra Neupane
// authenticateRegisteredRequest verifies a signed request from an existing device
// and requires a matching, authorized mTLS client certificate when served over TLS.
func (registry *DeviceRegistry) authenticateRegisteredRequest(request *http.Request, body []byte, expectedDeviceID string) (string, error) {
	// Require the authenticated header identity to match body data when supplied.
	deviceID := request.Header.Get(deviceIDHeader)
	if deviceID == "" || (expectedDeviceID != "" && deviceID != expectedDeviceID) {
		return "", fmt.Errorf("registered device identity does not match the request")
	}
	// Bind the request to the matching client certificate when served over TLS.
	if certificateDeviceID, certificateValid := VerifiedPeerDeviceID(request); !certificateValid || certificateDeviceID != deviceID {
		return "", &coordinatorError{Code: coordinatorErrorAuthentication, Message: "valid mutual TLS client certificate matching deviceId is required", StatusCode: http.StatusUnauthorized}
	}
	// Reject explicitly revoked devices right away.
	var revokedCount int
	if revokedCheckError := registry.database.QueryRowContext(request.Context(), "SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", deviceID).Scan(&revokedCount); revokedCheckError == nil && revokedCount > 0 {
		return "", &coordinatorError{Code: coordinatorErrorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
	}
	// Find the secret assigned to this registered device.
	var registrationKey string
	registrationLookupError := registry.database.QueryRowContext(request.Context(), "SELECT registration_key FROM device_registry WHERE device_id=?", deviceID).Scan(&registrationKey)
	if registrationLookupError == sql.ErrNoRows {
		return "", &coordinatorError{Code: coordinatorErrorDeviceRevoked, Message: "device registration was removed; pair again", StatusCode: http.StatusUnauthorized}
	}
	if registrationLookupError != nil {
		return "", &coordinatorError{Code: coordinatorErrorUnavailable, Message: "coordinator could not read device registration", StatusCode: http.StatusServiceUnavailable}
	}
	// Verify the signature before recording the nonce.
	if signatureVerificationError := verifyRequestSignature(request, body, registrationKey); signatureVerificationError != nil {
		return "", &coordinatorError{Code: coordinatorErrorAuthentication, Message: signatureVerificationError.Error(), StatusCode: http.StatusUnauthorized}
	}
	if nonceRecordingError := registry.rememberRequestNonce(deviceID, request.Header.Get(nonceHeader)); nonceRecordingError != nil {
		return "", &coordinatorError{Code: coordinatorErrorAuthentication, Message: nonceRecordingError.Error(), StatusCode: http.StatusUnauthorized}
	}
	return deviceID, nil
}

// Rabindra Neupane
// pairingCodeMatches compares a submitted pairing code without timing shortcuts.
func pairingCodeMatches(submittedCode string, activeCode string) bool {
	// Require six digits before comparing both values in constant time.
	if len(submittedCode) != 6 || len(activeCode) != 6 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(submittedCode), []byte(activeCode)) == 1
}

// Rabindra Neupane
// pairingBlockUntilLocked returns an active block and clears an expired attempt record.
func (registry *DeviceRegistry) pairingBlockUntilLocked(deviceIP string) time.Time {
	// Remove an expired attempt record before checking the current address.
	attempt, exists := registry.pairingAttempts[deviceIP]
	if !exists {
		return time.Time{}
	}
	now := time.Now()
	if attempt.BlockedUntil.After(now) {
		return attempt.BlockedUntil
	}
	if now.Sub(attempt.WindowStart) > pairingFailureWindow {
		delete(registry.pairingAttempts, deviceIP)
	}
	return time.Time{}
}

// Rabindra Neupane
// recordPairingFailureLocked counts bad codes and returns the remaining attempts and block time.
func (registry *DeviceRegistry) recordPairingFailureLocked(deviceIP string) (int, time.Time) {
	// Start a new failure window when no recent attempts exist.
	now := time.Now()
	attempt := registry.pairingAttempts[deviceIP]
	if attempt.WindowStart.IsZero() || now.Sub(attempt.WindowStart) > pairingFailureWindow {
		attempt = pairingAttempt{WindowStart: now}
	}
	attempt.Failures++
	// Block this address after five incorrect codes.
	if attempt.Failures >= 5 {
		attempt.BlockedUntil = now.Add(pairingBlockDuration)
	}
	registry.pairingAttempts[deviceIP] = attempt
	attemptsRemaining := 5 - attempt.Failures
	if attemptsRemaining < 0 {
		attemptsRemaining = 0
	}
	return attemptsRemaining, attempt.BlockedUntil
}

// Rabindra Neupane
// StartPairing opens a short registration window on the coordinator so one or
// more clients can join with the generated code before it expires.
func (registry *DeviceRegistry) StartPairing() (PairingStatus, error) {
	// Create the code before locking shared coordinator state.
	pairingCode, pairingCodeGenerationError := newPairingCode()
	if pairingCodeGenerationError != nil {
		return PairingStatus{}, pairingCodeGenerationError
	}
	// Save the temporary code only when this device is the coordinator.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if !registry.settings.Coordinator {
		return PairingStatus{}, fmt.Errorf("only the coordinator can allow a new device")
	}
	registry.activePairingCode = pairingCode
	registry.activePairingUntil = time.Now().Add(pairingLifetime)
	return PairingStatus{Active: true, Code: pairingCode, ExpiresAt: registry.activePairingUntil.UTC().Format(time.RFC3339)}, nil
}

// Rabindra Neupane
// GetPairingStatus returns the current local coordinator pairing window.
func (registry *DeviceRegistry) GetPairingStatus() PairingStatus {
	// Lock pairing state while checking whether the code has expired.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if registry.activePairingCode == "" || !registry.activePairingUntil.After(time.Now()) {
		registry.activePairingCode = ""
		registry.activePairingUntil = time.Time{}
		return PairingStatus{}
	}
	return PairingStatus{Active: true, Code: registry.activePairingCode, ExpiresAt: registry.activePairingUntil.UTC().Format(time.RFC3339)}
}

// Rabindra Neupane
// RevokeDevice removes a registered client so its secret and mTLS certificate
// can no longer authenticate with the coordinator or registered peers.
func (registry *DeviceRegistry) RevokeDevice(deviceID string) error {
	// Lock coordinator state while validating and deleting the registration.
	registry.mutex.Lock()
	if !registry.settings.Coordinator {
		registry.mutex.Unlock()
		return fmt.Errorf("only the coordinator can remove registered devices")
	}
	if deviceID == "" || deviceID == registry.settings.DeviceID {
		registry.mutex.Unlock()
		return fmt.Errorf("select a client device to remove")
	}
	// Delete registration, remove chunk locations, and record revocation together.
	databaseTransaction, transactionStartError := registry.database.Begin()
	if transactionStartError != nil {
		registry.mutex.Unlock()
		return transactionStartError
	}
	if _, chunkLocationDeletionError := databaseTransaction.Exec("DELETE FROM chunk_locations WHERE device_id=?", deviceID); chunkLocationDeletionError != nil {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return chunkLocationDeletionError
	}
	deletionResult, deviceDeletionError := databaseTransaction.Exec("DELETE FROM device_registry WHERE device_id=?", deviceID)
	if deviceDeletionError != nil {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return deviceDeletionError
	}
	deletedRows, deletedRowReadingError := deletionResult.RowsAffected()
	if deletedRowReadingError != nil {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return deletedRowReadingError
	}
	if deletedRows == 0 {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return fmt.Errorf("registered device was not found")
	}
	if _, revocationInsertError := databaseTransaction.Exec("INSERT OR REPLACE INTO revoked_devices (device_id, revoked_at) VALUES (?, ?)", deviceID, time.Now().UnixNano()); revocationInsertError != nil {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return revocationInsertError
	}
	if commitError := databaseTransaction.Commit(); commitError != nil {
		registry.mutex.Unlock()
		return commitError
	}
	if registry.revokedDevices == nil {
		registry.revokedDevices = make(map[string]bool)
	}
	registry.revokedDevices[deviceID] = true
	delete(registry.authorizedDevices, deviceID)
	authorizedIDs, revokedIDs := registry.loadAuthorizationSnapshotLocked()
	peersToNotify := registry.onlinePeerTargetsLocked()
	registry.mutex.Unlock()

	registry.pushRevocationToPeers(peersToNotify, authorizedIDs, revokedIDs)
	return nil
}

// Rabindra Neupane
// IsDeviceAuthorized checks whether a device is currently registered and has not been revoked.
func (registry *DeviceRegistry) IsDeviceAuthorized(deviceID string) bool {
	if registry == nil || !isHexToken(deviceID, 16) {
		return false
	}
	registry.mutex.Lock()
	isCoordinator := registry.settings.Coordinator
	registered := registry.registered
	revoked := registry.revokedDevices[deviceID]
	authorized := registry.authorizedDevices[deviceID]
	registry.mutex.Unlock()

	if revoked {
		return false
	}
	if isCoordinator {
		var revokedCount int
		if revokedQueryError := registry.database.QueryRow("SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", deviceID).Scan(&revokedCount); revokedQueryError == nil && revokedCount > 0 {
			return false
		}
		var activeCount int
		if activeQueryError := registry.database.QueryRow("SELECT COUNT(*) FROM device_registry WHERE device_id=?", deviceID).Scan(&activeCount); activeQueryError != nil {
			return false
		}
		return activeCount > 0
	}
	if !registered {
		return false
	}
	if authorized {
		return true
	}
	// Check the coordinator once in case a peer paired after our last heartbeat.
	registeredDevices, deviceListError := registry.Devices()
	if deviceListError != nil {
		return false
	}
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if registry.revokedDevices[deviceID] {
		return false
	}
	if registry.authorizedDevices == nil {
		registry.authorizedDevices = make(map[string]bool)
	}
	for _, registeredDevice := range registeredDevices {
		if registeredDevice.DeviceID != "" && !registry.revokedDevices[registeredDevice.DeviceID] {
			registry.authorizedDevices[registeredDevice.DeviceID] = true
		}
	}
	return registry.authorizedDevices[deviceID]
}
