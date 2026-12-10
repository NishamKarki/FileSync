// Author: Rabindra Neupane

// The coordinator manages pairing windows, request authentication, and revocation.
// Only current pairing state and registered credentials authorize the corresponding operations.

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
	pairingTimestampHeader = "X-FileSync-Timestamp"

	// Carry the unique value used to reject repeated requests.
	pairingNonceHeader = "X-FileSync-Nonce"

	// Carry the proof that a device signed the request.
	pairingSignatureHeader = "X-FileSync-Signature"

	// Allow a small difference between the devices' clocks.
	requestTimeSkew = 30 * time.Second

	// Keep used nonce values until they can no longer be reused.
	pairingNonceLifetime = 2 * time.Minute

	// Limit how long a coordinator pairing code stays active.
	pairingWindowDuration = 2 * time.Minute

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
// pairingAttemptState records invalid pairing attempts made from one network
// address and tracks any temporary block applied to that address.
type pairingAttemptState struct {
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
	pairingResponseWriter http.ResponseWriter,
	authenticationBodyRequest *http.Request,
) ([]byte, error) {
	// Limit authentication requests before reading them into memory.
	authenticationBodyRequest.Body = http.MaxBytesReader(
		pairingResponseWriter,
		authenticationBodyRequest.Body,
		8<<20,
	)

	readAllBody, bodyReadingError := io.ReadAll(authenticationBodyRequest.Body)
	if bodyReadingError != nil {
		return nil, bodyReadingError
	}

	// Restore the same bytes so the endpoint can decode the request normally.
	authenticationBodyRequest.Body = io.NopCloser(
		bytes.NewReader(readAllBody),
	)

	return readAllBody, nil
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
	var pairingRandomValue [4]byte

	for {
		if _, randomReadingError := rand.Read(pairingRandomValue[:]); randomReadingError != nil {
			return "", randomReadingError
		}

		currentFieldValue :=
			uint32(pairingRandomValue[0])<<24 |
				uint32(pairingRandomValue[1])<<16 |
				uint32(pairingRandomValue[2])<<8 |
				uint32(pairingRandomValue[3])

		if currentFieldValue < 4294000000 {
			return fmt.Sprintf(
				"%06d",
				currentFieldValue%1000000,
			), nil
		}
	}
}

// This request-signature payload builder was implemented by Rabindra Neupane.
//
// requestSignaturePayload constructs the exact byte sequence covered by a
// coordinator HMAC signature.
func requestSignaturePayload(
	signaturePayloadMethod string,
	pairingRequestURI string,
	signaturePayloadTimestamp string,
	signaturePayloadNonce string,
	signaturePayloadBody []byte,
) []byte {
	// Hash the body so large JSON requests do not need to be copied into the signature text.
	pairingBodyHash := sha256.Sum256(signaturePayloadBody)

	return []byte(
		signaturePayloadMethod + "\n" +
			pairingRequestURI + "\n" +
			signaturePayloadTimestamp + "\n" +
			signaturePayloadNonce + "\n" +
			hex.EncodeToString(pairingBodyHash[:]),
	)
}

// This coordinator-request signing logic was implemented by Rabindra Neupane.
//
// signCoordinatorRequest authenticates a coordinator request by attaching the
// device ID, timestamp, nonce, and HMAC-SHA256 signature headers.
func signCoordinatorRequest(
	outboundHTTPRequest *http.Request,
	coordinatorRequestBody []byte,
	pairingDeviceID string,
	pairingRegKey string,
) error {
	// Registration secrets are stored as 16-byte values encoded in hexadecimal.
	pairingSecretBytes, decodeStringError := hex.DecodeString(pairingRegKey)
	if decodeStringError != nil || len(pairingSecretBytes) != 16 {
		return fmt.Errorf(
			"invalid local registration secret",
		)
	}

	formatIntTs := strconv.FormatInt(
		time.Now().Unix(),
		10,
	)

	// Generate a unique nonce so the signed request cannot be replayed later.
	deviceTokenNonce, decodeStringError := newDeviceToken()
	if decodeStringError != nil {
		return decodeStringError
	}

	coordinatorRequestMac := hmac.New(
		sha256.New,
		pairingSecretBytes,
	)

	coordinatorRequestMac.Write(
		requestSignaturePayload(
			outboundHTTPRequest.Method,
			outboundHTTPRequest.URL.RequestURI(),
			formatIntTs,
			deviceTokenNonce,
			coordinatorRequestBody,
		),
	)

	outboundHTTPRequest.Header.Set(
		deviceIDHeader,
		pairingDeviceID,
	)
	outboundHTTPRequest.Header.Set(
		pairingTimestampHeader,
		formatIntTs,
	)
	outboundHTTPRequest.Header.Set(
		pairingNonceHeader,
		deviceTokenNonce,
	)
	outboundHTTPRequest.Header.Set(
		pairingSignatureHeader,
		hex.EncodeToString(coordinatorRequestMac.Sum(nil)),
	)

	return nil
}

// This request-signature verification logic was implemented by Rabindra Neupane.
//
// verifyRequestSignature checks request freshness, validates the nonce and
// signature formats, and compares the expected HMAC in constant time.
func verifyRequestSignature(
	outboundHTTPRequest *http.Request,
	requestSignatureBody []byte,
	pairingRegKey string,
) error {
	pairingTsStr := outboundHTTPRequest.Header.Get(pairingTimestampHeader)

	pairingTsUnix, integerParseError := strconv.ParseInt(
		pairingTsStr,
		10,
		64,
	)

	if integerParseError != nil {
		return fmt.Errorf(
			"missing or invalid authentication timestamp",
		)
	}

	/*
		Reject requests outside the allowed time window whether they are too old
		or suspiciously far in the future.
	*/
	pairingIssuedAt := time.Unix(pairingTsUnix, 0)

	if time.Since(pairingIssuedAt) > requestTimeSkew ||
		time.Until(pairingIssuedAt) > requestTimeSkew {

		return fmt.Errorf(
			"authentication timestamp is outside the allowed window",
		)
	}

	requestSignatureNonce := outboundHTTPRequest.Header.Get(pairingNonceHeader)

	pairingSigBytes, decodeStringError := hex.DecodeString(
		outboundHTTPRequest.Header.Get(pairingSignatureHeader),
	)

	if len(requestSignatureNonce) != 32 ||
		decodeStringError != nil ||
		len(pairingSigBytes) != sha256.Size {

		return fmt.Errorf(
			"missing or invalid authentication signature",
		)
	}

	pairingSecretBytes, pairingKeyErr :=
		hex.DecodeString(pairingRegKey)

	if pairingKeyErr != nil ||
		len(pairingSecretBytes) != 16 {

		return fmt.Errorf(
			"invalid registered device secret",
		)
	}

	// Reconstruct the expected signature from the received request.
	requestSignatureExpected := hmac.New(
		sha256.New,
		pairingSecretBytes,
	)

	requestSignatureExpected.Write(
		requestSignaturePayload(
			outboundHTTPRequest.Method,
			outboundHTTPRequest.URL.RequestURI(),
			pairingTsStr,
			requestSignatureNonce,
			requestSignatureBody,
		),
	)

	// hmac.Equal avoids timing differences during signature comparison.
	if !hmac.Equal(
		pairingSigBytes,
		requestSignatureExpected.Sum(nil),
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
func (requestNonceRegistry *DeviceRegistry) rememberRequestNonce(
	requestNoncePrincipal string,
	requestNonceNonce string,
) error {
	requestNonceRegistry.registryMutexValue.Lock()
	defer requestNonceRegistry.registryMutexValue.Unlock()

	requestNonceNow := time.Now()

	// Remove expired nonce records before checking the new request.
	for rangeIndexK, rangeValueExp := range requestNonceRegistry.seenRequestNonces {
		if !rangeValueExp.After(requestNonceNow) {
			delete(
				requestNonceRegistry.seenRequestNonces,
				rangeIndexK,
			)
		}
	}

	pairingCacheKey :=
		requestNoncePrincipal + ":" + requestNonceNonce

	if _, requestNoncesSeen :=
		requestNonceRegistry.seenRequestNonces[pairingCacheKey]; requestNoncesSeen {

		return fmt.Errorf(
			"authentication nonce was already used",
		)
	}

	requestNonceRegistry.seenRequestNonces[pairingCacheKey] =
		requestNonceNow.Add(pairingNonceLifetime)

	return nil
}

// This registered-request authentication flow was implemented by Rabindra Neupane.
//
// authenticateRegisteredRequest requires the request identity to agree across
// the signed device header, verified mTLS certificate, coordinator database,
// HMAC signature, revocation state, and single-use nonce.
func (registeredRequestRegistry *DeviceRegistry) authenticateRegisteredRequest(
	outboundHTTPRequest *http.Request,
	registeredRequestBody []byte,
	expectedDeviceID string,
) (string, error) {
	pairingDevID := outboundHTTPRequest.Header.Get(deviceIDHeader)

	if pairingDevID == "" ||
		(expectedDeviceID != "" &&
			pairingDevID != expectedDeviceID) {

		return "", fmt.Errorf(
			"registered device identity does not match the request",
		)
	}

	/*
		The device ID claimed by the signed request must also be the identity
		proven by the client's verified mTLS certificate.
	*/
	if certDevID, hasMatchingValue :=
		VerifiedPeerDeviceID(outboundHTTPRequest); !hasMatchingValue || certDevID != pairingDevID {

		return "", &coordinatorRequestError{
			Code:       coordinatorErrorAuthentication,
			Message:    "valid mutual TLS client certificate matching deviceId is required",
			StatusCode: http.StatusUnauthorized,
		}
	}

	// Reject devices explicitly recorded as revoked by the coordinator.
	var registeredRequestRevoked int

	if databaseScanError :=
		registeredRequestRegistry.registryDatabaseValue.QueryRowContext(
			outboundHTTPRequest.Context(),
			"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
			pairingDevID,
		).Scan(&registeredRequestRevoked); databaseScanError == nil && registeredRequestRevoked > 0 {

		return "", &coordinatorRequestError{
			Code:       coordinatorDeviceRevoked,
			Message:    "device registration was removed; pair again",
			StatusCode: http.StatusUnauthorized,
		}
	}

	/*
		Load the device-specific registration secret. A missing registration is
		treated as revoked rather than allowing an unknown identity to continue.
	*/
	var pairingRegKey string

	operationScanError :=
		registeredRequestRegistry.registryDatabaseValue.QueryRowContext(
			outboundHTTPRequest.Context(),
			"SELECT registration_key FROM device_registry WHERE device_id=?",
			pairingDevID,
		).Scan(&pairingRegKey)

	switch {
	case operationScanError == sql.ErrNoRows:
		return "", &coordinatorRequestError{
			Code:       coordinatorDeviceRevoked,
			Message:    "device registration was removed; pair again",
			StatusCode: http.StatusUnauthorized,
		}

	case operationScanError != nil:
		return "", &coordinatorRequestError{
			Code:       coordinatorErrorUnavailable,
			Message:    "coordinator could not read device registration",
			StatusCode: http.StatusServiceUnavailable,
		}
	}

	// Verify the HMAC after the device and certificate identity checks pass.
	if verifyRequestError := verifyRequestSignature(
		outboundHTTPRequest,
		registeredRequestBody,
		pairingRegKey,
	); verifyRequestError != nil {

		return "", &coordinatorRequestError{
			Code:       coordinatorErrorAuthentication,
			Message:    verifyRequestError.Error(),
			StatusCode: http.StatusUnauthorized,
		}
	}

	// Finally reject replayed requests by recording the signed nonce.
	if rememberRequestError := registeredRequestRegistry.rememberRequestNonce(
		pairingDevID,
		outboundHTTPRequest.Header.Get(pairingNonceHeader),
	); rememberRequestError != nil {

		return "", &coordinatorRequestError{
			Code:       coordinatorErrorAuthentication,
			Message:    rememberRequestError.Error(),
			StatusCode: http.StatusUnauthorized,
		}
	}

	return pairingDevID, nil
}

// This pairing-code comparison helper was implemented by Rabindra Neupane.
//
// pairingCodeMatches requires exactly six digits and compares the two code
// strings without data-dependent timing shortcuts.
func pairingCodeMatches(
	pairingSubmittedCode string,
	pairingActiveCode string,
) bool {
	// Require six digits before comparing both values in constant time.
	if len(pairingSubmittedCode) != 6 ||
		len(pairingActiveCode) != 6 {

		return false
	}

	return subtle.ConstantTimeCompare(
		[]byte(pairingSubmittedCode),
		[]byte(pairingActiveCode),
	) == 1
}

// This pairing-block lookup was implemented by Rabindra Neupane.
//
// pairingDeadlineLocked returns an active pairing block for an address and
// removes stale attempt records once their failure window has expired.
//
// The registry mutex is expected to already be held by the caller.
func (deadlineLockedRegistry *DeviceRegistry) pairingDeadlineLocked(
	pairingDeviceIP string,
) time.Time {
	currentPairingAttempt, hasExistingRecord :=
		deadlineLockedRegistry.pairingAttemptHistory[pairingDeviceIP]

	if !hasExistingRecord {
		return time.Time{}
	}

	deadlineLockedNow := time.Now()

	if currentPairingAttempt.BlockedUntil.After(deadlineLockedNow) {
		return currentPairingAttempt.BlockedUntil
	}

	// Forget old failure history after the tracking window expires.
	if deadlineLockedNow.Sub(currentPairingAttempt.WindowStart) >
		pairingFailureWindow {

		delete(
			deadlineLockedRegistry.pairingAttemptHistory,
			pairingDeviceIP,
		)
	}

	return time.Time{}
}

// This pairing-rate-limit logic was implemented by Rabindra Neupane.
//
// recordFailureLocked records an incorrect pairing code and returns the
// number of attempts remaining together with any temporary block expiry.
//
// The registry mutex is expected to already be held by the caller.
func (failureLockedRegistry *DeviceRegistry) recordFailureLocked(
	pairingDeviceIP string,
) (int, time.Time) {
	failureLockedNow := time.Now()

	currentPairingAttempt :=
		failureLockedRegistry.pairingAttemptHistory[pairingDeviceIP]

	// Start a new failure window when no recent attempts exist.
	if currentPairingAttempt.WindowStart.IsZero() ||
		failureLockedNow.Sub(currentPairingAttempt.WindowStart) >
			pairingFailureWindow {

		currentPairingAttempt =
			pairingAttemptState{
				WindowStart: failureLockedNow,
			}
	}

	currentPairingAttempt.Failures++

	// Block this address after five incorrect codes.
	if currentPairingAttempt.Failures >= 5 {
		currentPairingAttempt.BlockedUntil =
			failureLockedNow.Add(
				pairingBlockDuration,
			)
	}

	failureLockedRegistry.pairingAttemptHistory[pairingDeviceIP] =
		currentPairingAttempt

	coordinatorAttemptsRemaining :=
		5 - currentPairingAttempt.Failures

	if coordinatorAttemptsRemaining < 0 {
		coordinatorAttemptsRemaining = 0
	}

	return coordinatorAttemptsRemaining,
		currentPairingAttempt.BlockedUntil
}

// This pairing-window setup was implemented by Rabindra Neupane.
//
// StartPairing opens a short registration window on a coordinator and returns
// the generated code and its expiration time.
func (startPairingRegistry *DeviceRegistry) StartPairing() (
	PairingStatus,
	error,
) {
	// Create the code before locking shared coordinator state.
	submittedPairingCode,
		codeGenerationError :=
		newPairingCode()

	if codeGenerationError != nil {
		return PairingStatus{},
			codeGenerationError
	}

	startPairingRegistry.registryMutexValue.Lock()
	defer startPairingRegistry.registryMutexValue.Unlock()

	// Only a coordinator is allowed to issue pairing codes.
	if !startPairingRegistry.currentDeviceSettings.Coordinator {
		return PairingStatus{},
			fmt.Errorf(
				"only the coordinator can allow a new device",
			)
	}

	startPairingRegistry.activePairingCode =
		submittedPairingCode

	startPairingRegistry.pairingCodeExpiry =
		time.Now().Add(
			pairingWindowDuration,
		)

	return PairingStatus{
		Active: true,
		Code:   submittedPairingCode,
		ExpiresAt: startPairingRegistry.
			pairingCodeExpiry.
			UTC().
			Format(time.RFC3339),
	}, nil
}

// StopPairing immediately closes the active coordinator pairing window and
// invalidates the temporary code before its normal expiration.
func (stopPairingRegistry *DeviceRegistry) StopPairing() (
	PairingStatus,
	error,
) {
	stopPairingRegistry.registryMutexValue.Lock()
	defer stopPairingRegistry.registryMutexValue.Unlock()

	if !stopPairingRegistry.currentDeviceSettings.Coordinator {
		return PairingStatus{},
			fmt.Errorf(
				"only the coordinator can stop pairing",
			)
	}

	stopPairingRegistry.activePairingCode = ""
	stopPairingRegistry.pairingCodeExpiry =
		time.Time{}

	return PairingStatus{}, nil
}

// This pairing-status reader was implemented by Rabindra Neupane.
//
// GetPairingStatus returns the current coordinator pairing window and clears
// it automatically when the active code has expired.
func (pairingStatusRegistry *DeviceRegistry) GetPairingStatus() PairingStatus {
	pairingStatusRegistry.registryMutexValue.Lock()
	defer pairingStatusRegistry.registryMutexValue.Unlock()

	if pairingStatusRegistry.activePairingCode == "" ||
		!pairingStatusRegistry.pairingCodeExpiry.
			After(time.Now()) {

		pairingStatusRegistry.activePairingCode = ""
		pairingStatusRegistry.pairingCodeExpiry =
			time.Time{}

		return PairingStatus{}
	}

	return PairingStatus{
		Active: true,
		Code:   pairingStatusRegistry.activePairingCode,
		ExpiresAt: pairingStatusRegistry.
			pairingCodeExpiry.
			UTC().
			Format(time.RFC3339),
	}
}

// This device-revocation workflow was implemented by Rabindra Neupane.
//
// RevokeDevice removes a registered client, deletes its recorded chunk
// locations, records the revocation, updates authorization state, and informs
// other online peers of the new authorization snapshot.
func (revokeDeviceRegistry *DeviceRegistry) RevokeDevice(
	pairingDeviceID string,
) error {
	/*
		Keep coordinator registration state locked while the database transaction
		and in-memory authorization changes are prepared.
	*/
	revokeDeviceRegistry.registryMutexValue.Lock()

	if !revokeDeviceRegistry.currentDeviceSettings.Coordinator {
		revokeDeviceRegistry.registryMutexValue.Unlock()

		return fmt.Errorf(
			"only the coordinator can remove registered devices",
		)
	}

	// The coordinator cannot revoke itself through this client-removal path.
	if pairingDeviceID == "" ||
		pairingDeviceID == revokeDeviceRegistry.currentDeviceSettings.DeviceID {

		revokeDeviceRegistry.registryMutexValue.Unlock()

		return fmt.Errorf(
			"select a client device to remove",
		)
	}

	/*
		Delete the registration, associated chunk locations, and insert the
		revocation record in one database transaction.
	*/
	pairingDatabaseTransaction,
		transactionStartError :=
		revokeDeviceRegistry.registryDatabaseValue.Begin()

	if transactionStartError != nil {
		revokeDeviceRegistry.registryMutexValue.Unlock()
		return transactionStartError
	}

	if _, locationDeletionError :=
		pairingDatabaseTransaction.Exec(
			"DELETE FROM chunk_locations WHERE device_id=?",
			pairingDeviceID,
		); locationDeletionError != nil {

		pairingDatabaseTransaction.Rollback()
		revokeDeviceRegistry.registryMutexValue.Unlock()
		return locationDeletionError
	}

	pairingDeletionResult,
		deviceDeletionError :=
		pairingDatabaseTransaction.Exec(
			"DELETE FROM device_registry WHERE device_id=?",
			pairingDeviceID,
		)

	if deviceDeletionError != nil {
		pairingDatabaseTransaction.Rollback()
		revokeDeviceRegistry.registryMutexValue.Unlock()
		return deviceDeletionError
	}

	pairingDeletedRows,
		rowReadingError :=
		pairingDeletionResult.RowsAffected()

	if rowReadingError != nil {
		pairingDatabaseTransaction.Rollback()
		revokeDeviceRegistry.registryMutexValue.Unlock()
		return rowReadingError
	}

	if pairingDeletedRows == 0 {
		pairingDatabaseTransaction.Rollback()
		revokeDeviceRegistry.registryMutexValue.Unlock()

		return fmt.Errorf(
			"registered device was not found",
		)
	}

	if _, revocationInsertError :=
		pairingDatabaseTransaction.Exec(
			"INSERT OR REPLACE INTO revoked_devices (device_id, revoked_at) VALUES (?, ?)",
			pairingDeviceID,
			time.Now().UnixNano(),
		); revocationInsertError != nil {

		pairingDatabaseTransaction.Rollback()
		revokeDeviceRegistry.registryMutexValue.Unlock()
		return revocationInsertError
	}

	if transactionCommitError :=
		pairingDatabaseTransaction.Commit(); transactionCommitError != nil {

		revokeDeviceRegistry.registryMutexValue.Unlock()
		return transactionCommitError
	}

	// Mirror the committed database state in the registry's in-memory sets.
	if revokeDeviceRegistry.revokedPeerDs == nil {
		revokeDeviceRegistry.revokedPeerDs =
			make(map[string]bool)
	}

	revokeDeviceRegistry.revokedPeerDs[pairingDeviceID] =
		true

	delete(
		revokeDeviceRegistry.authorizedPeerDs,
		pairingDeviceID,
	)

	/*
		Capture authorization data and peer targets while locked, then release
		the mutex before performing network notifications.
	*/
	authorizedIDs,
		revokedIDs :=
		revokeDeviceRegistry.loadAuthorizationLocked()

	peersToNotify :=
		revokeDeviceRegistry.snapshotPeersLocked()

	revokeDeviceRegistry.registryMutexValue.Unlock()

	revokeDeviceRegistry.notifyPeersRevocation(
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
func (deviceAuthorizedRegistry *DeviceRegistry) IsDeviceAuthorized(
	pairingDeviceID string,
) bool {
	if deviceAuthorizedRegistry == nil ||
		!isHexToken(pairingDeviceID, 16) {

		return false
	}

	// Read the current authorization state without holding the lock afterward.
	deviceAuthorizedRegistry.registryMutexValue.Lock()

	pairingIsCoordinator :=
		deviceAuthorizedRegistry.currentDeviceSettings.Coordinator

	coordinatorRegistrationRegistered :=
		deviceAuthorizedRegistry.hasCoordinatorRegistration

	iDsRevoked :=
		deviceAuthorizedRegistry.revokedPeerDs[pairingDeviceID]

	iDsAuthorized :=
		deviceAuthorizedRegistry.authorizedPeerDs[pairingDeviceID]

	deviceAuthorizedRegistry.registryMutexValue.Unlock()

	// Revocation always takes precedence over an authorization entry.
	if iDsRevoked {
		return false
	}

	/*
		The coordinator checks its database directly because it is the
		authoritative source for device registration and revocation.
	*/
	if pairingIsCoordinator {
		var pairingRevokedCount int

		if revokedQueryError :=
			deviceAuthorizedRegistry.registryDatabaseValue.QueryRow(
				"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
				pairingDeviceID,
			).Scan(&pairingRevokedCount); revokedQueryError == nil &&
			pairingRevokedCount > 0 {

			return false
		}

		var pairingActiveCount int

		if activeQueryError :=
			deviceAuthorizedRegistry.registryDatabaseValue.QueryRow(
				"SELECT COUNT(*) FROM device_registry WHERE device_id=?",
				pairingDeviceID,
			).Scan(&pairingActiveCount); activeQueryError != nil {

			return false
		}

		return pairingActiveCount > 0
	}

	// A normal client cannot authorize peers while disconnected from its coordinator.
	if !coordinatorRegistrationRegistered {
		return false
	}

	// Use the current authorization snapshot when it already contains the device.
	if iDsAuthorized {
		return true
	}

	/*
		If the device is not present locally, query the coordinator once in case
		it paired after this client's most recent heartbeat.
	*/
	pairingRegisteredDevices,
		deviceListError :=
		deviceAuthorizedRegistry.Devices()

	if deviceListError != nil {
		return false
	}

	deviceAuthorizedRegistry.registryMutexValue.Lock()
	defer deviceAuthorizedRegistry.registryMutexValue.Unlock()

	// A revocation learned while the device query was running still wins.
	if deviceAuthorizedRegistry.revokedPeerDs[pairingDeviceID] {
		return false
	}

	if deviceAuthorizedRegistry.authorizedPeerDs == nil {
		deviceAuthorizedRegistry.authorizedPeerDs =
			make(map[string]bool)
	}

	// Refresh the local authorization cache from the coordinator response.
	for _, pairingRegisteredDevice := range pairingRegisteredDevices {
		if pairingRegisteredDevice.DeviceID != "" && !deviceAuthorizedRegistry.revokedPeerDs[pairingRegisteredDevice.DeviceID] {
			deviceAuthorizedRegistry.authorizedPeerDs[pairingRegisteredDevice.DeviceID] = true
		}
	}

	return deviceAuthorizedRegistry.authorizedPeerDs[pairingDeviceID]
}
