// Author: Rabindra Neupane
//
// Coordinator authorization manages pairing and the device registry decisions that govern peer
// access. Shared security state lets peers enforce revocations.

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
	// Determine the device claiming to have signed a request.
	deviceIDHeader = "X-FileSync-Device-ID"

	// Preserve the request time used to check freshness.
	coordinatorRequestTimestampHeader = "X-FileSync-Timestamp"

	// Preserve the unique value used to reject repeated requests.
	coordinatorRequestNonceHeader = "X-FileSync-Nonce"

	// Preserve the proof that a device signed the request.
	coordinatorRequestSignatureHeader = "X-FileSync-Signature"

	// Let a small difference between the devices' clocks.
	requestTimeSkew = 30 * time.Second

	// Remember seen nonces for their replay protection window.
	coordinatorRequestNonceLifetime = 2 * time.Minute

	// Limit how long a coordinator pairing code stays active.
	defaultDevicePairingLifetime = 2 * time.Minute

	// Count unsuccessful attempts during the five-minute pairing interval.
	pairingFailureWindow = 5 * time.Minute

	// Pause pairing for five minutes once failures reach the limit.
	pairingBlockDuration = 5 * time.Minute
)

// This pairing-status model was implemented by Rabindra Neupane.
//
// PairingStatus represents whether the coordinator currently has an active temporary pairing
// window and, when active, when its code expires.
type PairingStatus struct {
	IsPairingActive   bool   `json:"active"`
	DevicePairingCode string `json:"code,omitempty"`
	PairingExpiryTime string `json:"expiresAt,omitempty"`
}

// This failed-pairing tracker was implemented by Rabindra Neupane.
//
// pairingAttempt stores invalid pairing attempts made from one network address and tracks any
// temporary block applied to that address.
type pairingAttempt struct {
	PairingFailureCount  int       `json:"Failures"`
	PairingWindowStart   time.Time `json:"WindowStart"`
	PairingBlockDeadline time.Time `json:"BlockedUntil"`
}

// This authentication-body helper was implemented by Rabindra Neupane.
//
// readAuthenticationBody reads a bounded request payload for signature verification and restores the
// original payload bytes so the route can still decode the body.
func readAuthenticationBody(
	httpResponseWriter http.ResponseWriter,
	incomingHTTPRequest *http.Request,
) ([]byte, error) {
	// Limit authentication requests before reading them into memory.
	incomingHTTPRequest.Body = http.MaxBytesReader(
		httpResponseWriter,
		incomingHTTPRequest.Body,
		8<<20,
	)

	// Read the bounded request body into memory before decoding its JSON.
	requestBodyBytes, bodyReadingError := io.ReadAll(incomingHTTPRequest.Body)
	if bodyReadingError != nil {
		return nil, bodyReadingError
	}

	// Recover the same bytes so the endpoint can decode the request normally.
	incomingHTTPRequest.Body = io.NopCloser(
		bytes.NewReader(requestBodyBytes),
	)

	return requestBodyBytes, nil
}

// This pairing-code generator was implemented by Rabindra Neupane.
//
// newPairingCode initializes a cryptographically random six-digit code for a short-lived coordinator
// pairing session.
func newPairingCode() (string, error) {
	/*
		Load random values until one falls inside the unbiased range.
		This avoids modulo bias when reducing a 32-bit value to six digits.
	*/
	var randomSamplingValue [4]byte

	for {
		if _, randomReadingError := rand.Read(randomSamplingValue[:]); randomReadingError != nil {
			return "", randomReadingError
		}

		currentInputValue :=
			uint32(randomSamplingValue[0])<<24 |
				uint32(randomSamplingValue[1])<<16 |
				uint32(randomSamplingValue[2])<<8 |
				uint32(randomSamplingValue[3])

		if currentInputValue < 4294000000 {
			return fmt.Sprintf(
				"%06d",
				currentInputValue%1000000,
			), nil
		}
	}
}

// This request-signature payload builder was implemented by Rabindra Neupane.
//
// requestSignaturePayload assembles the canonical request data covered by the
// HMAC used to authenticate coordinator requests.
func requestSignaturePayload(
	requestHTTPMethod string,
	targetRequestURI string,
	requestTimestampText string,
	uniqueRequestNonce string,
	requestBodyBytes []byte,
) []byte {
	// Represent the JSON body in the signed data by its digest.
	requestBodyDigest := sha256.Sum256(requestBodyBytes)

	return []byte(
		requestHTTPMethod + "\n" +
			targetRequestURI + "\n" +
			requestTimestampText + "\n" +
			uniqueRequestNonce + "\n" +
			hex.EncodeToString(requestBodyDigest[:]),
	)
}

// This coordinator-request signing logic was implemented by Rabindra Neupane.
//
// signCoordinatorRequest authenticates a coordinator request by attaching the
// device ID, timestamp, nonce, and HMAC-SHA256 signature headers.
func signCoordinatorRequest(
	outgoingHTTPRequest *http.Request,
	requestBodyBytes []byte,
	registeredDeviceID string,
	deviceRegistrationKey string,
) error {
	// Registration secrets are stored as 16-byte values encoded in hexadecimal.
	localSecretBytes, currentOperationError := hex.DecodeString(deviceRegistrationKey)
	if currentOperationError != nil || len(localSecretBytes) != 16 {
		return fmt.Errorf(
			"invalid local registration secret",
		)
	}

	requestTimestampValue := strconv.FormatInt(
		time.Now().Unix(),
		10,
	)

	// Prepare a unique nonce so the signed request cannot be replayed later.
	uniqueRequestNonce, currentOperationError := newDeviceToken()
	if currentOperationError != nil {
		return currentOperationError
	}

	requestHMACDigest := hmac.New(
		sha256.New,
		localSecretBytes,
	)

	requestHMACDigest.Write(
		requestSignaturePayload(
			outgoingHTTPRequest.Method,
			outgoingHTTPRequest.URL.RequestURI(),
			requestTimestampValue,
			uniqueRequestNonce,
			requestBodyBytes,
		),
	)

	outgoingHTTPRequest.Header.Set(
		deviceIDHeader,
		registeredDeviceID,
	)
	outgoingHTTPRequest.Header.Set(
		coordinatorRequestTimestampHeader,
		requestTimestampValue,
	)
	outgoingHTTPRequest.Header.Set(
		coordinatorRequestNonceHeader,
		uniqueRequestNonce,
	)
	outgoingHTTPRequest.Header.Set(
		coordinatorRequestSignatureHeader,
		hex.EncodeToString(requestHMACDigest.Sum(nil)),
	)

	return nil
}

// This request-signature verification logic was implemented by Rabindra Neupane.
//
// verifyRequestSignature examines request freshness, validates the nonce and signature formats,
// and compares the expected HMAC in constant time.
func verifyRequestSignature(
	outgoingHTTPRequest *http.Request,
	requestBodyBytes []byte,
	deviceRegistrationKey string,
) error {
	requestTimestampText := outgoingHTTPRequest.Header.Get(coordinatorRequestTimestampHeader)

	requestUnixTimestamp, currentOperationError := strconv.ParseInt(
		requestTimestampText,
		10,
		64,
	)

	if currentOperationError != nil {
		return fmt.Errorf(
			"missing or invalid authentication timestamp",
		)
	}

	/*
		Refuse requests outside the allowed time window whether they are too old or suspiciously
		far in the future.
	*/
	requestIssueTime := time.Unix(requestUnixTimestamp, 0)

	if time.Since(requestIssueTime) > requestTimeSkew ||
		time.Until(requestIssueTime) > requestTimeSkew {

		return fmt.Errorf(
			"authentication timestamp is outside the allowed window",
		)
	}

	uniqueRequestNonce := outgoingHTTPRequest.Header.Get(coordinatorRequestNonceHeader)

	requestSignatureBytes, requestSignatureError := hex.DecodeString(
		outgoingHTTPRequest.Header.Get(coordinatorRequestSignatureHeader),
	)

	if len(uniqueRequestNonce) != 32 ||
		requestSignatureError != nil ||
		len(requestSignatureBytes) != sha256.Size {

		return fmt.Errorf(
			"missing or invalid authentication signature",
		)
	}

	localSecretBytes, privateKeyError :=
		hex.DecodeString(deviceRegistrationKey)

	if privateKeyError != nil ||
		len(localSecretBytes) != 16 {

		return fmt.Errorf(
			"invalid registered device secret",
		)
	}

	// Calculate the HMAC independently from the received request fields.
	expectedRevisionValue := hmac.New(
		sha256.New,
		localSecretBytes,
	)

	expectedRevisionValue.Write(
		requestSignaturePayload(
			outgoingHTTPRequest.Method,
			outgoingHTTPRequest.URL.RequestURI(),
			requestTimestampText,
			uniqueRequestNonce,
			requestBodyBytes,
		),
	)

	// hmac.Equal avoids timing differences during signature comparison.
	if !hmac.Equal(
		requestSignatureBytes,
		expectedRevisionValue.Sum(nil),
	) {
		return fmt.Errorf(
			"request authentication failed",
		)
	}

	return nil
}

// This nonce-replay protection was implemented by Rabindra Neupane.
//
// rememberRequestNonce records a nonce for a short period and rejects another authenticated
// request from the same device that attempts to reuse it.
func (localDeviceRegistry *DeviceRegistry) rememberRequestNonce(
	authenticatedRequestPrincipal string,
	uniqueRequestNonce string,
) error {
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	currentReferenceTime := time.Now()

	// Remove expired nonce records before checking the new request.
	for currentMapKey, expectedChunkDetails := range localDeviceRegistry.usedRequestNonces {
		if !expectedChunkDetails.After(currentReferenceTime) {
			delete(
				localDeviceRegistry.usedRequestNonces,
				currentMapKey,
			)
		}
	}

	chunkCacheKey :=
		authenticatedRequestPrincipal + ":" + uniqueRequestNonce

	if _, seenEntryKeys :=
		localDeviceRegistry.usedRequestNonces[chunkCacheKey]; seenEntryKeys {

		return fmt.Errorf(
			"authentication nonce was already used",
		)
	}

	localDeviceRegistry.usedRequestNonces[chunkCacheKey] =
		currentReferenceTime.Add(coordinatorRequestNonceLifetime)

	return nil
}

// This registered-request authentication flow was implemented by Rabindra Neupane.
//
// authenticateRegisteredRequest requires the request identity to agree across
// the signed device header, verified mTLS certificate, coordinator database,
// HMAC signature, revocation state, and single-use nonce.
func (localDeviceRegistry *DeviceRegistry) authenticateRegisteredRequest(
	outgoingHTTPRequest *http.Request,
	requestBodyBytes []byte,
	expectedDeviceID string,
) (string, error) {
	localDeviceIdentifier := outgoingHTTPRequest.Header.Get(deviceIDHeader)

	if localDeviceIdentifier == "" ||
		(expectedDeviceID != "" &&
			localDeviceIdentifier != expectedDeviceID) {

		return "", fmt.Errorf(
			"registered device identity does not match the request",
		)
	}

	/*
		The device ID claimed by the signed request must also be the identity
		proven by the client's verified mTLS certificate.
	*/
	if certDevID, wasOperationSuccessful :=
		VerifiedPeerDeviceID(outgoingHTTPRequest); !wasOperationSuccessful || certDevID != localDeviceIdentifier {

		return "", &coordinatorError{
			CoordinatorErrorCode:    coordinatorErrorAuthentication,
			CoordinatorErrorMessage: "valid mutual TLS client certificate matching deviceId is required",
			ResponseStatusCode:      http.StatusUnauthorized,
		}
	}

	// Reject devices explicitly recorded as revoked by the coordinator.
	var isDeviceRevoked int

	if currentOperationError :=
		localDeviceRegistry.coordinatorMetadataDatabase.QueryRowContext(
			outgoingHTTPRequest.Context(),
			"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
			localDeviceIdentifier,
		).Scan(&isDeviceRevoked); currentOperationError == nil && isDeviceRevoked > 0 {

		return "", &coordinatorError{
			CoordinatorErrorCode:    coordinatorErrorDeviceRevoked,
			CoordinatorErrorMessage: "device registration was removed; pair again",
			ResponseStatusCode:      http.StatusUnauthorized,
		}
	}

	/*
		Read the device-specific registration secret. A missing registration is
		treated as revoked rather than allowing an unknown identity to continue.
	*/
	var deviceRegistrationKey string

	metadataLookupError :=
		localDeviceRegistry.coordinatorMetadataDatabase.QueryRowContext(
			outgoingHTTPRequest.Context(),
			"SELECT registration_key FROM device_registry WHERE device_id=?",
			localDeviceIdentifier,
		).Scan(&deviceRegistrationKey)

	switch {
	case metadataLookupError == sql.ErrNoRows:
		return "", &coordinatorError{
			CoordinatorErrorCode:    coordinatorErrorDeviceRevoked,
			CoordinatorErrorMessage: "device registration was removed; pair again",
			ResponseStatusCode:      http.StatusUnauthorized,
		}

	case metadataLookupError != nil:
		return "", &coordinatorError{
			CoordinatorErrorCode:    coordinatorErrorUnavailable,
			CoordinatorErrorMessage: "coordinator could not read device registration",
			ResponseStatusCode:      http.StatusServiceUnavailable,
		}
	}

	// Verify the HMAC after the device and certificate identity checks pass.
	if currentOperationError := verifyRequestSignature(
		outgoingHTTPRequest,
		requestBodyBytes,
		deviceRegistrationKey,
	); currentOperationError != nil {

		return "", &coordinatorError{
			CoordinatorErrorCode:    coordinatorErrorAuthentication,
			CoordinatorErrorMessage: currentOperationError.Error(),
			ResponseStatusCode:      http.StatusUnauthorized,
		}
	}

	// Finally reject replayed requests by recording the signed nonce.
	if currentOperationError := localDeviceRegistry.rememberRequestNonce(
		localDeviceIdentifier,
		outgoingHTTPRequest.Header.Get(coordinatorRequestNonceHeader),
	); currentOperationError != nil {

		return "", &coordinatorError{
			CoordinatorErrorCode:    coordinatorErrorAuthentication,
			CoordinatorErrorMessage: currentOperationError.Error(),
			ResponseStatusCode:      http.StatusUnauthorized,
		}
	}

	return localDeviceIdentifier, nil
}

// This pairing-code comparison helper was implemented by Rabindra Neupane.
//
// pairingCodeMatches requires exactly six digits and compares the two code
// strings using a constant-time comparison.
func pairingCodeMatches(
	submittedPairingCode string,
	activePairingCode string,
) bool {
	// Expect six digits before comparing both values in constant time.
	if len(submittedPairingCode) != 6 ||
		len(activePairingCode) != 6 {

		return false
	}

	return subtle.ConstantTimeCompare(
		[]byte(submittedPairingCode),
		[]byte(activePairingCode),
	) == 1
}

// This pairing-block lookup was implemented by Rabindra Neupane.
//
// pairingBlockUntilLocked reports an active pairing block for an address and removes stale attempt
// records once their failure window has expired.
//
// The registry mutex is expected to already be held by the caller.
func (localDeviceRegistry *DeviceRegistry) pairingBlockUntilLocked(
	registeredDeviceIP string,
) time.Time {
	currentAttemptNumber, doesRecordExist :=
		localDeviceRegistry.pairingAttemptsByAddress[registeredDeviceIP]

	if !doesRecordExist {
		return time.Time{}
	}

	currentReferenceTime := time.Now()

	if currentAttemptNumber.PairingBlockDeadline.After(currentReferenceTime) {
		return currentAttemptNumber.PairingBlockDeadline
	}

	// Forget old failure history after the tracking window expires.
	if currentReferenceTime.Sub(currentAttemptNumber.PairingWindowStart) >
		pairingFailureWindow {

		delete(
			localDeviceRegistry.pairingAttemptsByAddress,
			registeredDeviceIP,
		)
	}

	return time.Time{}
}

// This pairing-rate-limit logic was implemented by Rabindra Neupane.
//
// recordPairingFailureLocked stores an incorrect pairing code and returns the number of attempts
// remaining together with any temporary block expiry.
//
// The registry mutex is expected to already be held by the caller.
func (localDeviceRegistry *DeviceRegistry) recordPairingFailureLocked(
	registeredDeviceIP string,
) (int, time.Time) {
	currentReferenceTime := time.Now()

	currentAttemptNumber :=
		localDeviceRegistry.pairingAttemptsByAddress[registeredDeviceIP]

	// Begin a new failure window when no recent attempts exist.
	if currentAttemptNumber.PairingWindowStart.IsZero() ||
		currentReferenceTime.Sub(currentAttemptNumber.PairingWindowStart) >
			pairingFailureWindow {

		currentAttemptNumber =
			pairingAttempt{
				PairingWindowStart: currentReferenceTime,
			}
	}

	currentAttemptNumber.PairingFailureCount++

	// Block this address after five incorrect codes.
	if currentAttemptNumber.PairingFailureCount >= 5 {
		currentAttemptNumber.PairingBlockDeadline =
			currentReferenceTime.Add(
				pairingBlockDuration,
			)
	}

	localDeviceRegistry.pairingAttemptsByAddress[registeredDeviceIP] =
		currentAttemptNumber

	remainingPairingAttempts :=
		5 - currentAttemptNumber.PairingFailureCount

	if remainingPairingAttempts < 0 {
		remainingPairingAttempts = 0
	}

	return remainingPairingAttempts,
		currentAttemptNumber.PairingBlockDeadline
}

// This pairing-window setup was implemented by Rabindra Neupane.
//
// StartDevicePairingWindow opens a short registration window on a coordinator and returns
// the generated code and its expiration time.
func (localDeviceRegistry *DeviceRegistry) StartDevicePairingWindow() (
	PairingStatus,
	error,
) {
	// Assign up the code before locking shared coordinator state.
	devicePairingCode,
		pairingCodeGenerationError :=
		newPairingCode()

	if pairingCodeGenerationError != nil {
		return PairingStatus{},
			pairingCodeGenerationError
	}

	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	// Only a coordinator is allowed to issue pairing codes.
	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return PairingStatus{},
			fmt.Errorf(
				"only the coordinator can allow a new device",
			)
	}

	localDeviceRegistry.activePairingCode =
		devicePairingCode

	localDeviceRegistry.activePairingUntil =
		time.Now().Add(
			defaultDevicePairingLifetime,
		)

	return PairingStatus{
		IsPairingActive:   true,
		DevicePairingCode: devicePairingCode,
		PairingExpiryTime: localDeviceRegistry.
			activePairingUntil.
			UTC().
			Format(time.RFC3339),
	}, nil
}

// StopDevicePairingWindow immediately closes the active coordinator pairing window and
// invalidates the temporary code before its normal expiration.
func (localDeviceRegistry *DeviceRegistry) StopDevicePairingWindow() (
	PairingStatus,
	error,
) {
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		return PairingStatus{},
			fmt.Errorf(
				"only the coordinator can stop pairing",
			)
	}

	localDeviceRegistry.activePairingCode = ""
	localDeviceRegistry.activePairingUntil =
		time.Time{}

	return PairingStatus{}, nil
}

// This pairing-status reader was implemented by Rabindra Neupane.
//
// GetPairingStatus reports the current coordinator pairing window and clears it automatically when
// the active code has expired.
func (localDeviceRegistry *DeviceRegistry) GetPairingStatus() PairingStatus {
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	if localDeviceRegistry.activePairingCode == "" ||
		!localDeviceRegistry.activePairingUntil.
			After(time.Now()) {

		localDeviceRegistry.activePairingCode = ""
		localDeviceRegistry.activePairingUntil =
			time.Time{}

		return PairingStatus{}
	}

	return PairingStatus{
		IsPairingActive:   true,
		DevicePairingCode: localDeviceRegistry.activePairingCode,
		PairingExpiryTime: localDeviceRegistry.
			activePairingUntil.
			UTC().
			Format(time.RFC3339),
	}
}

// This device-revocation workflow was implemented by Rabindra Neupane.
//
// RevokeRegisteredPeerDevice removes a registered client, deletes its recorded chunk
// locations, records the revocation, updates authorization state, and informs
// other online peers of the new authorization snapshot.
func (localDeviceRegistry *DeviceRegistry) RevokeRegisteredPeerDevice(
	registeredDeviceID string,
) error {
	/*
		Keep coordinator registration state locked while the database transaction
		and in-memory authorization changes are prepared.
	*/
	localDeviceRegistry.registryStateMutex.Lock()

	if !localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		localDeviceRegistry.registryStateMutex.Unlock()

		return fmt.Errorf(
			"only the coordinator can remove registered devices",
		)
	}

	// The coordinator cannot revoke itself through this client-removal path.
	if registeredDeviceID == "" ||
		registeredDeviceID == localDeviceRegistry.currentDeviceSettings.InstallationDeviceID {

		localDeviceRegistry.registryStateMutex.Unlock()

		return fmt.Errorf(
			"select a client device to remove",
		)
	}

	/*
		Remove the registration, associated chunk locations, and insert the
		revocation row within the same transaction.
	*/
	chunkInventoryTransaction,
		transactionStartError :=
		localDeviceRegistry.coordinatorMetadataDatabase.Begin()

	if transactionStartError != nil {
		localDeviceRegistry.registryStateMutex.Unlock()
		return transactionStartError
	}

	if _, chunkLocationDeletionError :=
		chunkInventoryTransaction.Exec(
			"DELETE FROM chunk_locations WHERE device_id=?",
			registeredDeviceID,
		); chunkLocationDeletionError != nil {

		chunkInventoryTransaction.Rollback()
		localDeviceRegistry.registryStateMutex.Unlock()
		return chunkLocationDeletionError
	}

	databaseDeletionResult,
		deviceDeletionError :=
		chunkInventoryTransaction.Exec(
			"DELETE FROM device_registry WHERE device_id=?",
			registeredDeviceID,
		)

	if deviceDeletionError != nil {
		chunkInventoryTransaction.Rollback()
		localDeviceRegistry.registryStateMutex.Unlock()
		return deviceDeletionError
	}

	deletedDatabaseRows,
		deletedRowReadingError :=
		databaseDeletionResult.RowsAffected()

	if deletedRowReadingError != nil {
		chunkInventoryTransaction.Rollback()
		localDeviceRegistry.registryStateMutex.Unlock()
		return deletedRowReadingError
	}

	if deletedDatabaseRows == 0 {
		chunkInventoryTransaction.Rollback()
		localDeviceRegistry.registryStateMutex.Unlock()

		return fmt.Errorf(
			"registered device was not found",
		)
	}

	if _, revocationInsertError :=
		chunkInventoryTransaction.Exec(
			"INSERT OR REPLACE INTO revoked_devices (device_id, revoked_at) VALUES (?, ?)",
			registeredDeviceID,
			time.Now().UnixNano(),
		); revocationInsertError != nil {

		chunkInventoryTransaction.Rollback()
		localDeviceRegistry.registryStateMutex.Unlock()
		return revocationInsertError
	}

	if databaseCommitError :=
		chunkInventoryTransaction.Commit(); databaseCommitError != nil {

		localDeviceRegistry.registryStateMutex.Unlock()
		return databaseCommitError
	}

	// Mirror the committed database state in the registry's in-memory sets.
	if localDeviceRegistry.revokedPeerDevices == nil {
		localDeviceRegistry.revokedPeerDevices =
			make(map[string]bool)
	}

	localDeviceRegistry.revokedPeerDevices[registeredDeviceID] =
		true

	delete(
		localDeviceRegistry.authorizedPeerDevices,
		registeredDeviceID,
	)

	/*
		Capture authorization data and peer targets while locked, then release
		the mutex before performing network notifications.
	*/
	authorizedIDs,
		revokedIDs :=
		localDeviceRegistry.loadAuthorizationSnapshotLocked()

	peersToNotify :=
		localDeviceRegistry.onlinePeerTargetsLocked()

	localDeviceRegistry.registryStateMutex.Unlock()

	localDeviceRegistry.pushRevocationToPeers(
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
func (localDeviceRegistry *DeviceRegistry) IsDeviceAuthorized(
	registeredDeviceID string,
) bool {
	if localDeviceRegistry == nil ||
		!isHexToken(registeredDeviceID, 16) {

		return false
	}

	// Read the current authorization state without holding the lock afterward.
	localDeviceRegistry.registryStateMutex.Lock()

	isCoordinatorRole :=
		localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice

	isRegistrationConfirmed :=
		localDeviceRegistry.isDeviceRegistered

	isDeviceRevoked :=
		localDeviceRegistry.revokedPeerDevices[registeredDeviceID]

	isDeviceAuthorized :=
		localDeviceRegistry.authorizedPeerDevices[registeredDeviceID]

	localDeviceRegistry.registryStateMutex.Unlock()

	// Revocation always takes precedence over an authorization entry.
	if isDeviceRevoked {
		return false
	}

	/*
		The coordinator checks its database directly because it is the
		authoritative source for device registration and revocation.
	*/
	if isCoordinatorRole {
		var revokedDeviceCount int

		if revokedQueryError :=
			localDeviceRegistry.coordinatorMetadataDatabase.QueryRow(
				"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
				registeredDeviceID,
			).Scan(&revokedDeviceCount); revokedQueryError == nil &&
			revokedDeviceCount > 0 {

			return false
		}

		var activeSessionCount int

		if activeQueryError :=
			localDeviceRegistry.coordinatorMetadataDatabase.QueryRow(
				"SELECT COUNT(*) FROM device_registry WHERE device_id=?",
				registeredDeviceID,
			).Scan(&activeSessionCount); activeQueryError != nil {

			return false
		}

		return activeSessionCount > 0
	}

	// A normal client cannot authorize peers while disconnected from its coordinator.
	if !isRegistrationConfirmed {
		return false
	}

	// Use the current authorization snapshot when it already contains the device.
	if isDeviceAuthorized {
		return true
	}

	/*
		If the device is not present locally, query the coordinator once in case
		it paired after this client's most recent heartbeat.
	*/
	coordinatorRegisteredDevices,
		deviceListError :=
		localDeviceRegistry.ListRegistryPeerDevices()

	if deviceListError != nil {
		return false
	}

	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	// A revocation learned while the device query was running still wins.
	if localDeviceRegistry.revokedPeerDevices[registeredDeviceID] {
		return false
	}

	if localDeviceRegistry.authorizedPeerDevices == nil {
		localDeviceRegistry.authorizedPeerDevices =
			make(map[string]bool)
	}

	// Refresh the local authorization cache from the coordinator response.
	for _, currentRegisteredDevice := range coordinatorRegisteredDevices {
		if currentRegisteredDevice.PeerDeviceID != "" && !localDeviceRegistry.revokedPeerDevices[currentRegisteredDevice.PeerDeviceID] {
			localDeviceRegistry.authorizedPeerDevices[currentRegisteredDevice.PeerDeviceID] = true
		}
	}

	return localDeviceRegistry.authorizedPeerDevices[registeredDeviceID]
}
