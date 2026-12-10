// Author: Rabindra Neupane
//
// Coordinator HMAC-SHA256 request signing, nonce replay protection, six-digit
// pairing window management, rate limiting, and peer revocation enforcement.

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
	deviceIDHeader         = "X-FileSync-Device-ID"
	pairingTimestampHeader = "X-FileSync-Timestamp"
	pairingNonceHeader     = "X-FileSync-Nonce"
	pairingSignatureHeader = "X-FileSync-Signature"

	requestTimeSkew       = 30 * time.Second
	pairingNonceLifetime  = 2 * time.Minute
	pairingWindowDuration = 2 * time.Minute
	pairingFailureWindow  = 5 * time.Minute
	pairingBlockDuration  = 5 * time.Minute
)

// PairingStatus reports whether the coordinator's temporary enrollment window
// is currently open and when its six-digit code expires.
type PairingStatus struct {
	Active    bool   `json:"active"`
	Code      string `json:"code,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

type pairingAttemptState struct {
	Failures     int
	WindowStart  time.Time
	BlockedUntil time.Time
}

// pairingCodeMatches checks that both codes are six bytes long and equal in
// constant time.
func pairingCodeMatches(submittedCodeStr, activeCodeStr string) bool {
	if len(submittedCodeStr) != 6 || len(activeCodeStr) != 6 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(submittedCodeStr), []byte(activeCodeStr)) == 1
}

// newPairingCode generates an unbiased cryptographically random six-digit code.
func newPairingCode() (string, error) {
	var randBytesBuf [4]byte
	for {
		if _, randErr := rand.Read(randBytesBuf[:]); randErr != nil {
			return "", randErr
		}
		rawUint32Val := uint32(randBytesBuf[0])<<24 |
			uint32(randBytesBuf[1])<<16 |
			uint32(randBytesBuf[2])<<8 |
			uint32(randBytesBuf[3])
		if rawUint32Val < 4294000000 {
			return fmt.Sprintf("%06d", rawUint32Val%1000000), nil
		}
	}
}

// readAuthenticationBody buffers up to 8 MiB of inboundHttpReq.Body for HMAC
// verification and restores it so downstream JSON decoders can read it again.
func readAuthenticationBody(respWriter http.ResponseWriter, inboundHttpReq *http.Request) ([]byte, error) {
	inboundHttpReq.Body = http.MaxBytesReader(respWriter, inboundHttpReq.Body, 8<<20)
	rawBodyBytes, bodyReadErr := io.ReadAll(inboundHttpReq.Body)
	if bodyReadErr != nil {
		return nil, bodyReadErr
	}
	inboundHttpReq.Body = io.NopCloser(bytes.NewReader(rawBodyBytes))
	return rawBodyBytes, nil
}

// requestSignaturePayload constructs the canonical newline-delimited string
// signed by coordinator HMAC-SHA256 headers.
func requestSignaturePayload(httpMethodStr, requestUriStr, unixTsStr, nonceHexStr string, bodyBytes []byte) []byte {
	bodyShaDigest := sha256.Sum256(bodyBytes)
	return []byte(httpMethodStr + "\n" + requestUriStr + "\n" + unixTsStr + "\n" + nonceHexStr + "\n" + hex.EncodeToString(bodyShaDigest[:]))
}

// signCoordinatorRequest attaches device ID, Unix timestamp, random nonce, and
// HMAC-SHA256 signature headers to outboundHttpReq.
func signCoordinatorRequest(outboundHttpReq *http.Request, reqBodyBytes []byte, localDeviceID, regSecretHex string) error {
	secretKeyBytes, hexErr := hex.DecodeString(regSecretHex)
	if hexErr != nil || len(secretKeyBytes) != 16 {
		return fmt.Errorf("invalid local registration secret")
	}

	unixTsStr := strconv.FormatInt(time.Now().Unix(), 10)
	nonceHexStr, tokenErr := newDeviceToken()
	if tokenErr != nil {
		return tokenErr
	}

	macSigner := hmac.New(sha256.New, secretKeyBytes)
	macSigner.Write(requestSignaturePayload(outboundHttpReq.Method, outboundHttpReq.URL.RequestURI(), unixTsStr, nonceHexStr, reqBodyBytes))

	outboundHttpReq.Header.Set(deviceIDHeader, localDeviceID)
	outboundHttpReq.Header.Set(pairingTimestampHeader, unixTsStr)
	outboundHttpReq.Header.Set(pairingNonceHeader, nonceHexStr)
	outboundHttpReq.Header.Set(pairingSignatureHeader, hex.EncodeToString(macSigner.Sum(nil)))
	return nil
}

// verifyRequestSignature validates timestamp skew, nonce/signature format, and
// constant-time HMAC-SHA256 equality on inboundHttpReq.
func verifyRequestSignature(inboundHttpReq *http.Request, reqBodyBytes []byte, regSecretHex string) error {
	unixTsStr := inboundHttpReq.Header.Get(pairingTimestampHeader)
	parsedTsUnix, intParseErr := strconv.ParseInt(unixTsStr, 10, 64)
	if intParseErr != nil {
		return fmt.Errorf("missing or invalid authentication timestamp")
	}

	issuedTimeStamp := time.Unix(parsedTsUnix, 0)
	if time.Since(issuedTimeStamp) > requestTimeSkew || time.Until(issuedTimeStamp) > requestTimeSkew {
		return fmt.Errorf("authentication timestamp is outside the allowed window")
	}

	nonceHexStr := inboundHttpReq.Header.Get(pairingNonceHeader)
	submittedMacBytes, sigHexErr := hex.DecodeString(inboundHttpReq.Header.Get(pairingSignatureHeader))
	if len(nonceHexStr) != 32 || sigHexErr != nil || len(submittedMacBytes) != sha256.Size {
		return fmt.Errorf("missing or invalid authentication signature")
	}

	secretKeyBytes, keyHexErr := hex.DecodeString(regSecretHex)
	if keyHexErr != nil || len(secretKeyBytes) != 16 {
		return fmt.Errorf("invalid registered device secret")
	}

	expectedMac := hmac.New(sha256.New, secretKeyBytes)
	expectedMac.Write(requestSignaturePayload(inboundHttpReq.Method, inboundHttpReq.URL.RequestURI(), unixTsStr, nonceHexStr, reqBodyBytes))
	if !hmac.Equal(submittedMacBytes, expectedMac.Sum(nil)) {
		return fmt.Errorf("request authentication failed")
	}
	return nil
}

// rememberRequestNonce purges expired nonces and rejects replayed nonces for
// principalDeviceID within pairingNonceLifetime.
func (registryRef *DeviceRegistry) rememberRequestNonce(principalDeviceID, nonceHexStr string) error {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	currentStamp := time.Now()
	for cachedKey, expiryStamp := range registryRef.seenRequestNonces {
		if !expiryStamp.After(currentStamp) {
			delete(registryRef.seenRequestNonces, cachedKey)
		}
	}

	compositeNonceKey := principalDeviceID + ":" + nonceHexStr
	if _, alreadySeen := registryRef.seenRequestNonces[compositeNonceKey]; alreadySeen {
		return fmt.Errorf("authentication nonce was already used")
	}
	registryRef.seenRequestNonces[compositeNonceKey] = currentStamp.Add(pairingNonceLifetime)
	return nil
}

// authenticateRegisteredRequest verifies mTLS device identity, non-revocation,
// SQLite registration key, HMAC signature, and nonce uniqueness.
func (registryRef *DeviceRegistry) authenticateRegisteredRequest(inboundHttpReq *http.Request, reqBodyBytes []byte, expectedDevID string) (string, error) {
	claimedDeviceID := inboundHttpReq.Header.Get(deviceIDHeader)
	if claimedDeviceID == "" || (expectedDevID != "" && claimedDeviceID != expectedDevID) {
		return "", fmt.Errorf("registered device identity does not match the request")
	}

	if certDeviceID, hasCert := VerifiedPeerDeviceID(inboundHttpReq); !hasCert || certDeviceID != claimedDeviceID {
		return "", &coordinatorRequestError{
			Code:       coordinatorErrorAuthentication,
			Message:    "valid mutual TLS client certificate matching deviceId is required",
			StatusCode: http.StatusUnauthorized,
		}
	}

	var revokedRowCount int
	if revQueryErr := registryRef.registryDatabaseValue.QueryRowContext(
		inboundHttpReq.Context(),
		"SELECT COUNT(*) FROM revoked_devices WHERE device_id=?",
		claimedDeviceID,
	).Scan(&revokedRowCount); revQueryErr == nil && revokedRowCount > 0 {
		return "", &coordinatorRequestError{
			Code:       coordinatorDeviceRevoked,
			Message:    "device registration was removed; pair again",
			StatusCode: http.StatusUnauthorized,
		}
	}

	var regSecretHex string
	keyLookupErr := registryRef.registryDatabaseValue.QueryRowContext(
		inboundHttpReq.Context(),
		"SELECT registration_key FROM device_registry WHERE device_id=?",
		claimedDeviceID,
	).Scan(&regSecretHex)
	switch {
	case keyLookupErr == sql.ErrNoRows:
		return "", &coordinatorRequestError{
			Code:       coordinatorDeviceRevoked,
			Message:    "device registration was removed; pair again",
			StatusCode: http.StatusUnauthorized,
		}
	case keyLookupErr != nil:
		return "", &coordinatorRequestError{
			Code:       coordinatorErrorUnavailable,
			Message:    "coordinator could not read device registration",
			StatusCode: http.StatusServiceUnavailable,
		}
	}

	if sigErr := verifyRequestSignature(inboundHttpReq, reqBodyBytes, regSecretHex); sigErr != nil {
		return "", &coordinatorRequestError{
			Code:       coordinatorErrorAuthentication,
			Message:    sigErr.Error(),
			StatusCode: http.StatusUnauthorized,
		}
	}
	if nonceErr := registryRef.rememberRequestNonce(claimedDeviceID, inboundHttpReq.Header.Get(pairingNonceHeader)); nonceErr != nil {
		return "", &coordinatorRequestError{
			Code:       coordinatorErrorAuthentication,
			Message:    nonceErr.Error(),
			StatusCode: http.StatusUnauthorized,
		}
	}
	return claimedDeviceID, nil
}

// pairingDeadlineLocked returns any active rate-limit block deadline for
// remoteIpAddr and prunes expired attempt windows; caller holds registryMutexValue.
func (registryRef *DeviceRegistry) pairingDeadlineLocked(remoteIpAddr string) time.Time {
	attemptRecord, hasRecord := registryRef.pairingAttemptHistory[remoteIpAddr]
	if !hasRecord {
		return time.Time{}
	}
	currentStamp := time.Now()
	if attemptRecord.BlockedUntil.After(currentStamp) {
		return attemptRecord.BlockedUntil
	}
	if currentStamp.Sub(attemptRecord.WindowStart) > pairingFailureWindow {
		delete(registryRef.pairingAttemptHistory, remoteIpAddr)
	}
	return time.Time{}
}

// recordFailureLocked increments failed pairing attempts for remoteIpAddr,
// blocking for 5 minutes after 5 failures; caller holds registryMutexValue.
func (registryRef *DeviceRegistry) recordFailureLocked(remoteIpAddr string) (int, time.Time) {
	currentStamp := time.Now()
	attemptRecord := registryRef.pairingAttemptHistory[remoteIpAddr]
	if attemptRecord.WindowStart.IsZero() || currentStamp.Sub(attemptRecord.WindowStart) > pairingFailureWindow {
		attemptRecord = pairingAttemptState{WindowStart: currentStamp}
	}

	attemptRecord.Failures++
	if attemptRecord.Failures >= 5 {
		attemptRecord.BlockedUntil = currentStamp.Add(pairingBlockDuration)
	}
	registryRef.pairingAttemptHistory[remoteIpAddr] = attemptRecord

	remainingTries := 5 - attemptRecord.Failures
	if remainingTries < 0 {
		remainingTries = 0
	}
	return remainingTries, attemptRecord.BlockedUntil
}

// StartPairing opens a two-minute coordinator enrollment window with a fresh code.
func (registryRef *DeviceRegistry) StartPairing() (PairingStatus, error) {
	generatedCode, codeGenErr := newPairingCode()
	if codeGenErr != nil {
		return PairingStatus{}, codeGenErr
	}

	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if !registryRef.currentDeviceSettings.Coordinator {
		return PairingStatus{}, fmt.Errorf("only the coordinator can allow a new device")
	}
	registryRef.activePairingCode = generatedCode
	registryRef.pairingCodeExpiry = time.Now().Add(pairingWindowDuration)

	return PairingStatus{
		Active:    true,
		Code:      generatedCode,
		ExpiresAt: registryRef.pairingCodeExpiry.UTC().Format(time.RFC3339),
	}, nil
}

// StopPairing closes any active coordinator pairing window immediately.
func (registryRef *DeviceRegistry) StopPairing() (PairingStatus, error) {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if !registryRef.currentDeviceSettings.Coordinator {
		return PairingStatus{}, fmt.Errorf("only the coordinator can stop pairing")
	}
	registryRef.activePairingCode = ""
	registryRef.pairingCodeExpiry = time.Time{}
	return PairingStatus{}, nil
}

// GetPairingStatus returns current pairing window state, clearing expired codes.
func (registryRef *DeviceRegistry) GetPairingStatus() PairingStatus {
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if registryRef.activePairingCode == "" || !registryRef.pairingCodeExpiry.After(time.Now()) {
		registryRef.activePairingCode = ""
		registryRef.pairingCodeExpiry = time.Time{}
		return PairingStatus{}
	}
	return PairingStatus{
		Active:    true,
		Code:      registryRef.activePairingCode,
		ExpiresAt: registryRef.pairingCodeExpiry.UTC().Format(time.RFC3339),
	}
}

// RevokeDevice removes targetDeviceID from device_registry and chunk_locations,
// records revocation in SQLite, updates caches, and notifies online peers.
func (registryRef *DeviceRegistry) RevokeDevice(targetDeviceID string) error {
	registryRef.registryMutexValue.Lock()
	if !registryRef.currentDeviceSettings.Coordinator {
		registryRef.registryMutexValue.Unlock()
		return fmt.Errorf("only the coordinator can remove registered devices")
	}
	if targetDeviceID == "" || targetDeviceID == registryRef.currentDeviceSettings.DeviceID {
		registryRef.registryMutexValue.Unlock()
		return fmt.Errorf("select a client device to remove")
	}

	sqliteTxHandle, txBeginErr := registryRef.registryDatabaseValue.Begin()
	if txBeginErr != nil {
		registryRef.registryMutexValue.Unlock()
		return txBeginErr
	}

	if _, chunkDelErr := sqliteTxHandle.Exec("DELETE FROM chunk_locations WHERE device_id=?", targetDeviceID); chunkDelErr != nil {
		sqliteTxHandle.Rollback()
		registryRef.registryMutexValue.Unlock()
		return chunkDelErr
	}
	delExecRes, devDelErr := sqliteTxHandle.Exec("DELETE FROM device_registry WHERE device_id=?", targetDeviceID)
	if devDelErr != nil {
		sqliteTxHandle.Rollback()
		registryRef.registryMutexValue.Unlock()
		return devDelErr
	}
	deletedRows, rowsErr := delExecRes.RowsAffected()
	if rowsErr != nil {
		sqliteTxHandle.Rollback()
		registryRef.registryMutexValue.Unlock()
		return rowsErr
	}
	if deletedRows == 0 {
		sqliteTxHandle.Rollback()
		registryRef.registryMutexValue.Unlock()
		return fmt.Errorf("registered device was not found")
	}
	if _, revInsErr := sqliteTxHandle.Exec("INSERT OR REPLACE INTO revoked_devices (device_id, revoked_at) VALUES (?, ?)", targetDeviceID, time.Now().UnixNano()); revInsErr != nil {
		sqliteTxHandle.Rollback()
		registryRef.registryMutexValue.Unlock()
		return revInsErr
	}
	if txCommitErr := sqliteTxHandle.Commit(); txCommitErr != nil {
		registryRef.registryMutexValue.Unlock()
		return txCommitErr
	}

	if registryRef.revokedPeerDs == nil {
		registryRef.revokedPeerDs = make(map[string]bool)
	}
	registryRef.revokedPeerDs[targetDeviceID] = true
	delete(registryRef.authorizedPeerDs, targetDeviceID)

	authorizedList, revokedList := registryRef.loadAuthorizationLocked()
	notifyPeerList := registryRef.snapshotPeersLocked()
	registryRef.registryMutexValue.Unlock()

	registryRef.notifyPeersRevocation(notifyPeerList, authorizedList, revokedList)
	return nil
}

// IsDeviceAuthorized returns true when targetDeviceID is enrolled and unrevoked.
func (registryRef *DeviceRegistry) IsDeviceAuthorized(targetDeviceID string) bool {
	if registryRef == nil || !isHexToken(targetDeviceID, 16) {
		return false
	}

	registryRef.registryMutexValue.Lock()
	isCoordRole := registryRef.currentDeviceSettings.Coordinator
	clientRegistered := registryRef.hasCoordinatorRegistration
	locallyRevoked := registryRef.revokedPeerDs[targetDeviceID]
	locallyAuthorized := registryRef.authorizedPeerDs[targetDeviceID]
	registryRef.registryMutexValue.Unlock()

	if locallyRevoked {
		return false
	}
	if isCoordRole {
		var revCount int
		if revErr := registryRef.registryDatabaseValue.QueryRow("SELECT COUNT(*) FROM revoked_devices WHERE device_id=?", targetDeviceID).Scan(&revCount); revErr == nil && revCount > 0 {
			return false
		}
		var activeCount int
		if actErr := registryRef.registryDatabaseValue.QueryRow("SELECT COUNT(*) FROM device_registry WHERE device_id=?", targetDeviceID).Scan(&activeCount); actErr != nil {
			return false
		}
		return activeCount > 0
	}

	if !clientRegistered {
		return false
	}
	if locallyAuthorized {
		return true
	}

	enrolledPeers, listErr := registryRef.Devices()
	if listErr != nil {
		return false
	}

	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()
	if registryRef.revokedPeerDs[targetDeviceID] {
		return false
	}
	if registryRef.authorizedPeerDs == nil {
		registryRef.authorizedPeerDs = make(map[string]bool)
	}
	for _, peerRecord := range enrolledPeers {
		if peerRecord.DeviceID != "" && !registryRef.revokedPeerDs[peerRecord.DeviceID] {
			registryRef.authorizedPeerDs[peerRecord.DeviceID] = true
		}
	}
	return registryRef.authorizedPeerDs[targetDeviceID]
}
