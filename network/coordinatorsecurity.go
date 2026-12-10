// Author: Rabindra Neupane
//
// Coordinator authentication, pairing, revocation, and authorization security.
//
// This file protects coordinator requests with HMAC-SHA256 signatures,
// verifies mTLS device identity, prevents request replay with single-use
// nonces, manages temporary pairing codes, rate-limits failed pairing
// attempts, and removes authorization when devices are revoked.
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
	deviceIDHeader = "X-FileSync-Device-ID"

	// Carry the request time used to check freshness.
	timestampHeader = "X-FileSync-Timestamp"

	// Carry the unique value used to reject repeated requests.
	nonceHeader = "X-FileSync-Nonce"

	// Carry the proof that a device signed the request.
	signatureHeader = "X-FileSync-Signature"

	// Allow a small difference between the devices' clocks.
	requestTimeSkew = 30 * time.Second

	// Keep used nonce values until they can no longer be reused.
	nonceLifetime = 2 * time.Minute

	// Limit how long a coordinator pairing code stays active.
	pairingLifetime = 2 * time.Minute

	// Count failures within five minutes of the first attempt.
	pairingFailureWindow = 5 * time.Minute

	// Block further pairing attempts for five minutes after too many failures.
	pairingBlockDuration = 5 * time.Minute
)

// This pairing-status model was implemented by Rabindra Neupane.
//
// PairingStatus describes whether the coordinator currently has an active
// temporary pairing window and, when active, when its code expires.
type PairingStatus struct {
	Active    bool   `json:"active"`
	Code      string `json:"code,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// This failed-pairing tracker was implemented by Rabindra Neupane.
//
// pairingAttempt records invalid pairing attempts made from one network
// address and tracks any temporary block applied to that address.
type pairingAttempt struct {
	Failures     int
	WindowStart  time.Time
	BlockedUntil time.Time
}

// This authentication-body helper was implemented by Rabindra Neupane.
//
// readAuthenticationBody reads a bounded request body for signature
// verification and restores the same bytes so the endpoint can decode them
// normally afterward.
func readAuthenticationBody(
	responseWriter http.ResponseWriter,
	request *http.Request,
) ([]byte, error) {
	// Limit authentication requests before reading them into memory.
	request.Body = http.MaxBytesReader(
		responseWriter,
		request.Body,
		8<<20,
	)

	body, bodyReadingError := io.ReadAll(request.Body)
	if bodyReadingError != nil {
		return nil, bodyReadingError
	}

	// Restore the same bytes so the endpoint can decode the request normally.
	request.Body = io.NopCloser(
		bytes.NewReader(body),
	)

	return body, nil
}

// This pairing-code generator was implemented by Rabindra Neupane.
//
// newPairingCode creates a cryptographically random six-digit code for a
// short-lived coordinator pairing window.
func newPairingCode() (string, error) {
	/*
		Read random values until one falls inside the unbiased range.
		This avoids modulo bias when reducing a 32-bit value to six digits.
	*/
	var randomValue [4]byte

	for {
		if _, randomReadingError := rand.Read(randomValue[:]); randomReadingError != nil {
			return "", randomReadingError
		}

		value :=
			uint32(randomValue[0])<<24 |
				uint32(randomValue[1])<<16 |
				uint32(randomValue[2])<<8 |
				uint32(randomValue[3])

		if value < 4294000000 {
			return fmt.Sprintf(
				"%06d",
				value%1000000,
			), nil
		}
	}
}

// This request-signature payload builder was implemented by Rabindra Neupane.
//
// requestSignaturePayload constructs the exact byte sequence covered by a
// coordinator HMAC signature.
func requestSignaturePayload(
	method string,
	requestURI string,
	timestamp string,
	nonce string,
	body []byte,
) []byte {
	// Hash the body so large JSON requests do not need to be copied into the signature text.
	bodyHash := sha256.Sum256(body)

	return []byte(
		method + "\n" +
			requestURI + "\n" +
			timestamp + "\n" +
			nonce + "\n" +
			hex.EncodeToString(bodyHash[:]),
	)
}

// This coordinator-request signing logic was implemented by Rabindra Neupane.
//
// signCoordinatorRequest authenticates a coordinator request by attaching the
// device ID, timestamp, nonce, and HMAC-SHA256 signature headers.
func signCoordinatorRequest(
	req *http.Request,
	body []byte,
	deviceID string,
	regKey string,
) error {
	// Registration secrets are stored as 16-byte values encoded in hexadecimal.
	secretBytes, err := hex.DecodeString(regKey)
	if err != nil || len(secretBytes) != 16 {
		return fmt.Errorf(
			"invalid local registration secret",
		)
	}

	ts := strconv.FormatInt(
		time.Now().Unix(),
		10,
	)

	// Generate a unique nonce so the signed request cannot be replayed later.
	nonce, err := newDeviceToken()
	if err != nil {
		return err
	}

	mac := hmac.New(
		sha256.New,
		secretBytes,
	)

	mac.Write(
		requestSignaturePayload(
			req.Method,
			req.URL.RequestURI(),
			ts,
			nonce,
			body,
		),
	)

	req.Header.Set(
		deviceIDHeader,
		deviceID,
	)
	req.Header.Set(
		timestampHeader,
		ts,
	)
	req.Header.Set(
		nonceHeader,
		nonce,
	)
	req.Header.Set(
		signatureHeader,
		hex.EncodeToString(mac.Sum(nil)),
	)

	return nil
}

// This request-signature verification logic was implemented by Rabindra Neupane.
//
// verifyRequestSignature checks request freshness, validates the nonce and
// signature formats, and compares the expected HMAC in constant time.
func verifyRequestSignature(
	req *http.Request,
	body []byte,
	regKey string,
) error {
	tsStr := req.Header.Get(timestampHeader)

	tsUnix, err := strconv.ParseInt(
		tsStr,
		10,
		64,
	)

	if err != nil {
		return fmt.Errorf(
			"missing or invalid authentication timestamp",
		)
	}

	/*
		Reject requests outside the allowed time window whether they are too old
		or suspiciously far in the future.
	*/
	issuedAt := time.Unix(tsUnix, 0)

	if time.Since(issuedAt) > requestTimeSkew ||
		time.Until(issuedAt) > requestTimeSkew {

		return fmt.Errorf(
			"authentication timestamp is outside the allowed window",
		)
	}

	nonce := req.Header.Get(nonceHeader)

	sigBytes, sigErr := hex.DecodeString(
		req.Header.Get(signatureHeader),
	)

	if len(nonce) != 32 ||
		sigErr != nil ||
		len(sigBytes) != sha256.Size {

		return fmt.Errorf(
			"missing or invalid authentication signature",
		)
	}

	secretBytes, keyErr :=
		hex.DecodeString(regKey)

	if keyErr != nil ||
		len(secretBytes) != 16 {

		return fmt.Errorf(
			"invalid registered device secret",
		)
	}

	// Reconstruct the expected signature from the received request.
	expected := hmac.New(
		sha256.New,
		secretBytes,
	)

	expected.Write(
		requestSignaturePayload(
			req.Method,
			req.URL.RequestURI(),
			tsStr,
			nonce,
			body,
		),
	)

	// hmac.Equal avoids timing differences during signature comparison.
	if !hmac.Equal(
		sigBytes,
		expected.Sum(nil),
	) {
		return fmt.Errorf(
			"request authentication failed",
		)
	}

	return nil
}

// This nonce-replay protection was implemented by Rabindra Neupane.
//
// rememberRequestNonce stores a nonce for a short period and rejects another
// authenticated request from the same device that attempts to reuse it.
func (registry *DeviceRegistry) rememberRequestNonce(
	principal string,
	nonce string,
) error {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	now := time.Now()

	// Remove expired nonce records before checking the new request.
	for k, exp := range registry.usedNonces {
		if !exp.After(now) {
			delete(
				registry.usedNonces,
				k,
			)
		}
	}

	cacheKey :=
		principal + ":" + nonce

	if _, seen :=
		registry.usedNonces[cacheKey]; seen {

		return fmt.Errorf(
			"authentication nonce was already used",
		)
	}

	registry.usedNonces[cacheKey] =
		now.Add(nonceLifetime)

	return nil
}

// This registered-request authentication flow was implemented by Rabindra Neupane.
//
// authenticateRegisteredRequest requires the request identity to agree across
// the signed device header, verified mTLS certificate, coordinator database,
// HMAC signature, revocation state, and single-use nonce.
func (registry *DeviceRegistry) authenticateRegisteredRequest(
	req *http.Request,
	body []byte,
	expectedDeviceID string,
) (string, error) {
	devID := req.Header.Get(deviceIDHeader)

	if devID == "" ||
		(expectedDeviceID != "" &&
			devID != expectedDeviceID) {

		return "", fmt.Errorf(
			"registered device identity does not match the request",
		)
	}

	/*
		The device ID claimed by the signed request must also be the identity
		proven by the client's verified mTLS certificate.
	*/
	if certDevID, ok :=
		VerifiedPeerDeviceID(req); !ok || certDevID != devID {

		return "", &coordinatorError{
			Code:       coordinatorErrorAuthentication,
			Message:    "valid mutual TLS client certificate matching deviceId is required",
			StatusCode: http.StatusUnauthorized,
		}
	}

	// Reject devices explicitly recorded as revoked by the coordinator.
	var revoked int

	if err :=
		registry.database.QueryRowContext(
			req.Context(),
			"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
			devID,
		).Scan(&revoked); err == nil && revoked > 0 {

		return "", &coordinatorError{
			Code:       coordinatorErrorDeviceRevoked,
			Message:    "device registration was removed; pair again",
			StatusCode: http.StatusUnauthorized,
		}
	}

	/*
		Load the device-specific registration secret. A missing registration is
		treated as revoked rather than allowing an unknown identity to continue.
	*/
	var regKey string

	lookupErr :=
		registry.database.QueryRowContext(
			req.Context(),
			"SELECT registration_key FROM device_registry WHERE device_id=?",
			devID,
		).Scan(&regKey)

	switch {
	case lookupErr == sql.ErrNoRows:
		return "", &coordinatorError{
			Code:       coordinatorErrorDeviceRevoked,
			Message:    "device registration was removed; pair again",
			StatusCode: http.StatusUnauthorized,
		}

	case lookupErr != nil:
		return "", &coordinatorError{
			Code:       coordinatorErrorUnavailable,
			Message:    "coordinator could not read device registration",
			StatusCode: http.StatusServiceUnavailable,
		}
	}

	// Verify the HMAC after the device and certificate identity checks pass.
	if err := verifyRequestSignature(
		req,
		body,
		regKey,
	); err != nil {

		return "", &coordinatorError{
			Code:       coordinatorErrorAuthentication,
			Message:    err.Error(),
			StatusCode: http.StatusUnauthorized,
		}
	}

	// Finally reject replayed requests by recording the signed nonce.
	if err := registry.rememberRequestNonce(
		devID,
		req.Header.Get(nonceHeader),
	); err != nil {

		return "", &coordinatorError{
			Code:       coordinatorErrorAuthentication,
			Message:    err.Error(),
			StatusCode: http.StatusUnauthorized,
		}
	}

	return devID, nil
}

// This pairing-code comparison helper was implemented by Rabindra Neupane.
//
// pairingCodeMatches requires exactly six digits and compares the two code
// strings without data-dependent timing shortcuts.
func pairingCodeMatches(
	submittedCode string,
	activeCode string,
) bool {
	// Require six digits before comparing both values in constant time.
	if len(submittedCode) != 6 ||
		len(activeCode) != 6 {

		return false
	}

	return subtle.ConstantTimeCompare(
		[]byte(submittedCode),
		[]byte(activeCode),
	) == 1
}

// This pairing-block lookup was implemented by Rabindra Neupane.
//
// pairingBlockUntilLocked returns an active pairing block for an address and
// removes stale attempt records once their failure window has expired.
//
// The registry mutex is expected to already be held by the caller.
func (registry *DeviceRegistry) pairingBlockUntilLocked(
	deviceIP string,
) time.Time {
	attempt, exists :=
		registry.pairingAttempts[deviceIP]

	if !exists {
		return time.Time{}
	}

	now := time.Now()

	if attempt.BlockedUntil.After(now) {
		return attempt.BlockedUntil
	}

	// Forget old failure history after the tracking window expires.
	if now.Sub(attempt.WindowStart) >
		pairingFailureWindow {

		delete(
			registry.pairingAttempts,
			deviceIP,
		)
	}

	return time.Time{}
}

// This pairing-rate-limit logic was implemented by Rabindra Neupane.
//
// recordPairingFailureLocked records an incorrect pairing code and returns the
// number of attempts remaining together with any temporary block expiry.
//
// The registry mutex is expected to already be held by the caller.
func (registry *DeviceRegistry) recordPairingFailureLocked(
	deviceIP string,
) (int, time.Time) {
	now := time.Now()

	attempt :=
		registry.pairingAttempts[deviceIP]

	// Start a new failure window when no recent attempts exist.
	if attempt.WindowStart.IsZero() ||
		now.Sub(attempt.WindowStart) >
			pairingFailureWindow {

		attempt =
			pairingAttempt{
				WindowStart: now,
			}
	}

	attempt.Failures++

	// Block this address after five incorrect codes.
	if attempt.Failures >= 5 {
		attempt.BlockedUntil =
			now.Add(
				pairingBlockDuration,
			)
	}

	registry.pairingAttempts[deviceIP] =
		attempt

	attemptsRemaining :=
		5 - attempt.Failures

	if attemptsRemaining < 0 {
		attemptsRemaining = 0
	}

	return attemptsRemaining,
		attempt.BlockedUntil
}

// This pairing-window setup was implemented by Rabindra Neupane.
//
// StartPairing opens a short registration window on a coordinator and returns
// the generated code and its expiration time.
func (registry *DeviceRegistry) StartPairing() (
	PairingStatus,
	error,
) {
	// Create the code before locking shared coordinator state.
	pairingCode,
		pairingCodeGenerationError :=
		newPairingCode()

	if pairingCodeGenerationError != nil {
		return PairingStatus{},
			pairingCodeGenerationError
	}

	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	// Only a coordinator is allowed to issue pairing codes.
	if !registry.settings.Coordinator {
		return PairingStatus{},
			fmt.Errorf(
				"only the coordinator can allow a new device",
			)
	}

	registry.activePairingCode =
		pairingCode

	registry.activePairingUntil =
		time.Now().Add(
			pairingLifetime,
		)

	return PairingStatus{
		Active: true,
		Code:   pairingCode,
		ExpiresAt: registry.
			activePairingUntil.
			UTC().
			Format(time.RFC3339),
	}, nil
}

// StopPairing immediately closes the active coordinator pairing window and
// invalidates the temporary code before its normal expiration.
func (registry *DeviceRegistry) StopPairing() (
	PairingStatus,
	error,
) {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	if !registry.settings.Coordinator {
		return PairingStatus{},
			fmt.Errorf(
				"only the coordinator can stop pairing",
			)
	}

	registry.activePairingCode = ""
	registry.activePairingUntil =
		time.Time{}

	return PairingStatus{}, nil
}

// This pairing-status reader was implemented by Rabindra Neupane.
//
// GetPairingStatus returns the current coordinator pairing window and clears
// it automatically when the active code has expired.
func (registry *DeviceRegistry) GetPairingStatus() PairingStatus {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	if registry.activePairingCode == "" ||
		!registry.activePairingUntil.
			After(time.Now()) {

		registry.activePairingCode = ""
		registry.activePairingUntil =
			time.Time{}

		return PairingStatus{}
	}

	return PairingStatus{
		Active: true,
		Code:   registry.activePairingCode,
		ExpiresAt: registry.
			activePairingUntil.
			UTC().
			Format(time.RFC3339),
	}
}

// This device-revocation workflow was implemented by Rabindra Neupane.
//
// RevokeDevice removes a registered client, deletes its recorded chunk
// locations, records the revocation, updates authorization state, and informs
// other online peers of the new authorization snapshot.
func (registry *DeviceRegistry) RevokeDevice(
	deviceID string,
) error {
	/*
		Keep coordinator registration state locked while the database transaction
		and in-memory authorization changes are prepared.
	*/
	registry.mutex.Lock()

	if !registry.settings.Coordinator {
		registry.mutex.Unlock()

		return fmt.Errorf(
			"only the coordinator can remove registered devices",
		)
	}

	// The coordinator cannot revoke itself through this client-removal path.
	if deviceID == "" ||
		deviceID == registry.settings.DeviceID {

		registry.mutex.Unlock()

		return fmt.Errorf(
			"select a client device to remove",
		)
	}

	/*
		Delete the registration, associated chunk locations, and insert the
		revocation record in one database transaction.
	*/
	databaseTransaction,
		transactionStartError :=
		registry.database.Begin()

	if transactionStartError != nil {
		registry.mutex.Unlock()
		return transactionStartError
	}

	if _, chunkLocationDeletionError :=
		databaseTransaction.Exec(
			"DELETE FROM chunk_locations WHERE device_id=?",
			deviceID,
		); chunkLocationDeletionError != nil {

		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return chunkLocationDeletionError
	}

	deletionResult,
		deviceDeletionError :=
		databaseTransaction.Exec(
			"DELETE FROM device_registry WHERE device_id=?",
			deviceID,
		)

	if deviceDeletionError != nil {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return deviceDeletionError
	}

	deletedRows,
		deletedRowReadingError :=
		deletionResult.RowsAffected()

	if deletedRowReadingError != nil {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return deletedRowReadingError
	}

	if deletedRows == 0 {
		databaseTransaction.Rollback()
		registry.mutex.Unlock()

		return fmt.Errorf(
			"registered device was not found",
		)
	}

	if _, revocationInsertError :=
		databaseTransaction.Exec(
			"INSERT OR REPLACE INTO revoked_devices (device_id, revoked_at) VALUES (?, ?)",
			deviceID,
			time.Now().UnixNano(),
		); revocationInsertError != nil {

		databaseTransaction.Rollback()
		registry.mutex.Unlock()
		return revocationInsertError
	}

	if commitError :=
		databaseTransaction.Commit(); commitError != nil {

		registry.mutex.Unlock()
		return commitError
	}

	// Mirror the committed database state in the registry's in-memory sets.
	if registry.revokedDevices == nil {
		registry.revokedDevices =
			make(map[string]bool)
	}

	registry.revokedDevices[deviceID] =
		true

	delete(
		registry.authorizedDevices,
		deviceID,
	)

	/*
		Capture authorization data and peer targets while locked, then release
		the mutex before performing network notifications.
	*/
	authorizedIDs,
		revokedIDs :=
		registry.loadAuthorizationSnapshotLocked()

	peersToNotify :=
		registry.onlinePeerTargetsLocked()

	registry.mutex.Unlock()

	registry.pushRevocationToPeers(
		peersToNotify,
		authorizedIDs,
		revokedIDs,
	)

	return nil
}

// This authorization check was implemented by Rabindra Neupane.
//
// IsDeviceAuthorized determines whether a device is currently trusted,
// considering local revocation state, coordinator database state, registration
// status, and the latest coordinator authorization snapshot.
func (registry *DeviceRegistry) IsDeviceAuthorized(
	deviceID string,
) bool {
	if registry == nil ||
		!isHexToken(deviceID, 16) {

		return false
	}

	// Read the current authorization state without holding the lock afterward.
	registry.mutex.Lock()

	isCoordinator :=
		registry.settings.Coordinator

	registered :=
		registry.registered

	revoked :=
		registry.revokedDevices[deviceID]

	authorized :=
		registry.authorizedDevices[deviceID]

	registry.mutex.Unlock()

	// Revocation always takes precedence over an authorization entry.
	if revoked {
		return false
	}

	/*
		The coordinator checks its database directly because it is the
		authoritative source for device registration and revocation.
	*/
	if isCoordinator {
		var revokedCount int

		if revokedQueryError :=
			registry.database.QueryRow(
				"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
				deviceID,
			).Scan(&revokedCount); revokedQueryError == nil &&
			revokedCount > 0 {

			return false
		}

		var activeCount int

		if activeQueryError :=
			registry.database.QueryRow(
				"SELECT COUNT(*) FROM device_registry WHERE device_id=?",
				deviceID,
			).Scan(&activeCount); activeQueryError != nil {

			return false
		}

		return activeCount > 0
	}

	// A normal client cannot authorize peers while disconnected from its coordinator.
	if !registered {
		return false
	}

	// Use the current authorization snapshot when it already contains the device.
	if authorized {
		return true
	}

	/*
		If the device is not present locally, query the coordinator once in case
		it paired after this client's most recent heartbeat.
	*/
	registeredDevices,
		deviceListError :=
		registry.Devices()

	if deviceListError != nil {
		return false
	}

	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	// A revocation learned while the device query was running still wins.
	if registry.revokedDevices[deviceID] {
		return false
	}

	if registry.authorizedDevices == nil {
		registry.authorizedDevices =
			make(map[string]bool)
	}

	// Refresh the local authorization cache from the coordinator response.
	for _, registeredDevice := range registeredDevices {
		if registeredDevice.DeviceID != "" && !registry.revokedDevices[registeredDevice.DeviceID] {
			registry.authorizedDevices[registeredDevice.DeviceID] = true
		}
	}

	return registry.authorizedDevices[deviceID]
}
