// Author: Rabindra Neupane
//
// Background coordinator heartbeat loop, bootstrap/mTLS registration dispatch,
// certificate renewal triggers, CA pinning verification, and exponential backoff.

package network

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var coordinatorHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	},
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// coordinatorErrorCode extracts the structured machine error code from errVal.
func coordinatorErrorCode(errVal error) string {
	var coordErrPtr *coordinatorRequestError
	if errors.As(errVal, &coordErrPtr) {
		return coordErrPtr.Code
	}
	return ""
}

// scheduleRetryLocked computes the next exponential backoff timestamp (5s..30s)
// plus up to 2s random jitter; caller holds registryMutexValue.
func (registryRef *DeviceRegistry) scheduleRetryLocked() {
	if registryRef.registrationRetryDelay < 5*time.Second {
		registryRef.registrationRetryDelay = 5 * time.Second
	}

	jitterSpan := time.Duration(0)
	if randMillis, randErr := cryptorand.Int(cryptorand.Reader, big.NewInt(2001)); randErr == nil {
		jitterSpan = time.Duration(randMillis.Int64()) * time.Millisecond
	}

	registryRef.nextRegistrationAttempt = time.Now().Add(registryRef.registrationRetryDelay + jitterSpan)
	registryRef.registrationRetryDelay *= 2
	if registryRef.registrationRetryDelay > 30*time.Second {
		registryRef.registrationRetryDelay = 30 * time.Second
	}
}

// runRegistryHeartbeat drives periodic 5-second coordinator heartbeats and
// immediate wakeups until registryServiceContext is cancelled.
func (registryRef *DeviceRegistry) runRegistryHeartbeat() {
	defer close(registryRef.registryDoneSignal)

	beatTicker := time.NewTicker(5 * time.Second)
	defer beatTicker.Stop()

	for {
		registryRef.sendRegistryHeartbeat()
		select {
		case <-registryRef.registryServiceContext.Done():
			return
		case <-beatTicker.C:
		case <-registryRef.registryWakeSignal:
		}
	}
}

// bootstrapRegistryRequest issues an initial pairing/registration call over a
// bootstrap TLS client that optionally pins pinnedFingerprintStr.
func (registryRef *DeviceRegistry) bootstrapRegistryRequest(
	callerCancelCtx context.Context,
	coordAddrStr string,
	endpointPath string,
	reqPayloadObj interface{},
	pinnedFingerprintStr string,
	outCertPtr **x509.Certificate,
	outResultPtr interface{},
) error {
	bootClient := bootstrapTLSHTTPClient(pinnedFingerprintStr, 5*time.Second, outCertPtr)
	defer bootClient.CloseIdleConnections()
	return registryRef.executeCoordinatorRequest(callerCancelCtx, bootClient, coordAddrStr, endpointPath, reqPayloadObj, outResultPtr)
}

// sendRegistryRequest executes an mTLS-authenticated coordinator request.
func (registryRef *DeviceRegistry) sendRegistryRequest(
	callerCancelCtx context.Context,
	coordAddrStr string,
	endpointPath string,
	reqPayloadObj interface{},
	outResultPtr interface{},
) error {
	return registryRef.executeCoordinatorRequest(callerCancelCtx, registryRef.CoordinatorHTTPClient(), coordAddrStr, endpointPath, reqPayloadObj, outResultPtr)
}

// executeCoordinatorRequest serializes reqPayloadObj (using POST if non-nil,
// GET otherwise), attaches HMAC headers, and decodes a bounded 1 MiB JSON reply.
func (registryRef *DeviceRegistry) executeCoordinatorRequest(
	callerCancelCtx context.Context,
	httpClientInst *http.Client,
	coordAddrStr string,
	endpointPath string,
	reqPayloadObj interface{},
	outResultPtr interface{},
) error {
	httpMethodStr := http.MethodGet
	var bodyReader io.Reader
	var encodedBodyBytes []byte

	if reqPayloadObj != nil {
		rawJsonBytes, marshalErr := json.Marshal(reqPayloadObj)
		if marshalErr != nil {
			return marshalErr
		}
		encodedBodyBytes = rawJsonBytes
		bodyReader = bytes.NewReader(encodedBodyBytes)
		httpMethodStr = http.MethodPost
	}

	outboundReq, reqBuildErr := http.NewRequestWithContext(callerCancelCtx, httpMethodStr, "https://"+coordAddrStr+endpointPath, bodyReader)
	if reqBuildErr != nil {
		return reqBuildErr
	}
	outboundReq.Header.Set("Content-Type", "application/json")

	// Sign the request using the locally persisted device ID and registration secret.
	registryRef.registryMutexValue.Lock()
	localDevID := registryRef.currentDeviceSettings.DeviceID
	localRegSecret := registryRef.currentDeviceSettings.RegistrationKey
	registryRef.registryMutexValue.Unlock()

	if signErr := signCoordinatorRequest(outboundReq, encodedBodyBytes, localDevID, localRegSecret); signErr != nil {
		return signErr
	}

	peerResp, reqDoErr := httpClientInst.Do(outboundReq)
	if reqDoErr != nil {
		var coordErrPtr *coordinatorRequestError
		if errors.As(reqDoErr, &coordErrPtr) {
			return coordErrPtr
		}
		return fmt.Errorf("coordinator unavailable: %w", reqDoErr)
	}
	defer peerResp.Body.Close()

	if peerResp.StatusCode != http.StatusOK {
		errSnippetBytes, _ := io.ReadAll(io.LimitReader(peerResp.Body, 4096))
		var structuredErr coordinatorRequestError
		if json.Unmarshal(errSnippetBytes, &structuredErr) == nil && structuredErr.Code != "" {
			structuredErr.StatusCode = peerResp.StatusCode
			return &structuredErr
		}
		return fmt.Errorf("coordinator returned %s: %s", peerResp.Status, strings.TrimSpace(string(errSnippetBytes)))
	}

	replyBytes, bodyReadErr := io.ReadAll(io.LimitReader(peerResp.Body, (1<<20)+1))
	if bodyReadErr != nil {
		return bodyReadErr
	}
	if len(replyBytes) > 1<<20 {
		return fmt.Errorf("coordinator response is too large")
	}
	return json.Unmarshal(replyBytes, outResultPtr)
}

// sendRegistryHeartbeat performs one registration or heartbeat cycle, validates
// coordinator CA fingerprints, applies renewed peer certificates, and updates state.
func (registryRef *DeviceRegistry) sendRegistryHeartbeat() {
	registryRef.registryMutexValue.Lock()
	settingsCopy := registryRef.currentDeviceSettings
	pairingCodeCopy := registryRef.pendingPairingCode
	retryPausedFlag := registryRef.pairingRetryPaused
	nextTryStamp := registryRef.nextRegistrationAttempt
	stateGenNum := registryRef.registryGenerationValue
	registryRef.registryMutexValue.Unlock()

	if !settingsCopy.Coordinator && settingsCopy.CoordinatorAddress == "" {
		return
	}
	if !settingsCopy.Coordinator && retryPausedFlag {
		return
	}
	if nextTryStamp.After(time.Now()) {
		return
	}

	callTimedCtx, cancelCallFn := context.WithTimeout(registryRef.registryServiceContext, 5*time.Second)
	defer cancelCallFn()

	localHostIp, stepErr := GetLocalIP()
	var regReplyObj deviceRegistrationResponse
	var handshakeCaCert *x509.Certificate

	if stepErr == nil {
		regReqPayload := deviceRegistrationRequest{
			RegistrationKey: settingsCopy.RegistrationKey,
			DeviceID:        settingsCopy.DeviceID,
			Name:            registryRef.currentDisplayName,
			Port:            registryRef.registryPortCount,
			PairingCode:     pairingCodeCopy,
		}

		if settingsCopy.Coordinator {
			regReplyObj, stepErr = registryRef.acceptDeviceRegistration(callTimedCtx, regReqPayload, localHostIp, false)
		} else {
			targetRoutePath := "/devices/register"
			if regReqPayload.DeviceID != "" && pairingCodeCopy == "" && registryRef.hasClientCertificate() {
				targetRoutePath = "/devices/heartbeat"
				regReqPayload.RegistrationKey = ""
				regReqPayload.PairingCode = ""
			}

			if targetRoutePath == "/devices/register" || registryRef.needsCertificateRenewal() {
				csrPemText, csrBuildErr := registryRef.buildCertificateRequest(regReqPayload.DeviceID, localHostIp)
				if csrBuildErr != nil {
					stepErr = csrBuildErr
				} else {
					regReqPayload.CSRPEM = csrPemText
				}
			}

			if stepErr == nil {
				if targetRoutePath == "/devices/register" {
					pinnedCaHash := ""
					if pairingCodeCopy == "" {
						pinnedCaHash = settingsCopy.CAFingerprint
					}
					stepErr = registryRef.bootstrapRegistryRequest(callTimedCtx, settingsCopy.CoordinatorAddress, "/devices/register", regReqPayload, pinnedCaHash, &handshakeCaCert, &regReplyObj)
				} else {
					stepErr = registryRef.sendRegistryRequest(callTimedCtx, settingsCopy.CoordinatorAddress, targetRoutePath, regReqPayload, &regReplyObj)
					if stepErr != nil && pairingCodeCopy != "" {
						regReqPayload.RegistrationKey = settingsCopy.RegistrationKey
						regReqPayload.PairingCode = pairingCodeCopy
						if csrPemText, csrBuildErr := registryRef.buildCertificateRequest(regReqPayload.DeviceID, localHostIp); csrBuildErr == nil {
							regReqPayload.CSRPEM = csrPemText
						}
						stepErr = registryRef.bootstrapRegistryRequest(callTimedCtx, settingsCopy.CoordinatorAddress, "/devices/register", regReqPayload, "", &handshakeCaCert, &regReplyObj)
					}
				}
			}
		}
	}

	// Re-acquire mutex to apply validated results unless settings generation changed.
	registryRef.registryMutexValue.Lock()
	defer registryRef.registryMutexValue.Unlock()

	if stateGenNum != registryRef.registryGenerationValue {
		return
	}
	registryRef.localBindAddress = net.JoinHostPort(localHostIp, strconv.Itoa(registryRef.registryPortCount))

	if stepErr == nil && regReplyObj.DeviceID == "" {
		stepErr = fmt.Errorf("coordinator returned an empty device ID")
	}

	// Enforce coordinator identity and CA fingerprint pinning for client nodes.
	if stepErr == nil && !settingsCopy.Coordinator {
		switch {
		case regReplyObj.CoordinatorID == "":
			stepErr = &coordinatorRequestError{Code: coordinatorIdentityChanged, Message: "coordinator did not provide a trusted identity", StatusCode: http.StatusUnauthorized}
		case settingsCopy.CoordinatorID != "" && regReplyObj.CoordinatorID != settingsCopy.CoordinatorID && pairingCodeCopy == "":
			stepErr = &coordinatorRequestError{Code: coordinatorIdentityChanged, Message: "coordinator identity changed; enter a new pairing code to trust it", StatusCode: http.StatusUnauthorized}
		case settingsCopy.CAFingerprint != "" && regReplyObj.CAFingerprint != "" && regReplyObj.CAFingerprint != settingsCopy.CAFingerprint && pairingCodeCopy == "":
			stepErr = &coordinatorRequestError{Code: coordinatorIdentityChanged, Message: "coordinator CA fingerprint changed; enter a new pairing code to trust it", StatusCode: http.StatusUnauthorized}
		}
	}

	if stepErr == nil && !settingsCopy.Coordinator && handshakeCaCert != nil {
		observedCaHash := certFingerprintSHA256(handshakeCaCert)
		if regReplyObj.CAFingerprint != "" && observedCaHash != regReplyObj.CAFingerprint {
			stepErr = &coordinatorRequestError{Code: coordinatorIdentityChanged, Message: "coordinator CA fingerprint does not match TLS handshake", StatusCode: http.StatusUnauthorized}
		}
	}

	if stepErr == nil && !settingsCopy.Coordinator && regReplyObj.PeerCertPEM != "" {
		trustedCaHash := regReplyObj.CAFingerprint
		if trustedCaHash == "" && handshakeCaCert != nil {
			trustedCaHash = certFingerprintSHA256(handshakeCaCert)
		}
		if certApplyErr := registryRef.applyClientCertificates(regReplyObj.CACertPEM, trustedCaHash, regReplyObj.PeerCertPEM, regReplyObj.DeviceID); certApplyErr != nil {
			stepErr = certApplyErr
		}
	}

	// Update authorized and revoked device sets from coordinator response.
	if stepErr == nil {
		if regReplyObj.AuthorizedDeviceIDs != nil {
			nextAuthMap := make(map[string]bool, len(regReplyObj.AuthorizedDeviceIDs))
			for _, devID := range regReplyObj.AuthorizedDeviceIDs {
				nextAuthMap[devID] = true
			}
			registryRef.authorizedPeerDs = nextAuthMap
		}
		if regReplyObj.RevokedDeviceIDs != nil {
			nextRevMap := make(map[string]bool, len(regReplyObj.RevokedDeviceIDs))
			for _, devID := range regReplyObj.RevokedDeviceIDs {
				nextRevMap[devID] = true
				delete(registryRef.authorizedPeerDs, devID)
			}
			registryRef.revokedPeerDs = nextRevMap
		}
	}

	// Persist newly assigned identity fields to disk before marking registered.
	if stepErr == nil && (regReplyObj.DeviceID != registryRef.currentDeviceSettings.DeviceID ||
		(regReplyObj.CoordinatorID != "" && regReplyObj.CoordinatorID != registryRef.currentDeviceSettings.CoordinatorID) ||
		(regReplyObj.CAFingerprint != "" && regReplyObj.CAFingerprint != registryRef.currentDeviceSettings.CAFingerprint)) {
		updatedSettings := registryRef.currentDeviceSettings
		updatedSettings.DeviceID = regReplyObj.DeviceID
		if regReplyObj.CoordinatorID != "" {
			updatedSettings.CoordinatorID = regReplyObj.CoordinatorID
		}
		if regReplyObj.CAFingerprint != "" {
			updatedSettings.CAFingerprint = regReplyObj.CAFingerprint
		}
		if saveErr := registryRef.saveSettingsLocked(updatedSettings); saveErr != nil {
			stepErr = saveErr
		} else {
			registryRef.currentDeviceSettings = updatedSettings
		}
	}

	if stepErr == nil && settingsCopy.Coordinator {
		if pkiErr := registryRef.ensurePKILocked(); pkiErr != nil {
			stepErr = pkiErr
		}
	}

	if stepErr == nil {
		registryRef.pendingPairingCode = ""
		registryRef.pairingRetryPaused = false
		registryRef.failedReconnectCount = 0
		registryRef.hasCoordinatorRegistration = true
		registryRef.registryRegistrationState = RegistrationRegistered
		registryRef.registryLastError = ""
		registryRef.pairingAttemptsRemaining = 5
		registryRef.pairingLockoutExpiry = time.Time{}
		registryRef.registrationRetryDelay = 5 * time.Second
		registryRef.nextRegistrationAttempt = time.Now().Add(5 * time.Second)
		return
	}

	// Handle registration failure, pairing error feedback, and reconnect caps.
	registryRef.hasCoordinatorRegistration = false
	errCodeStr := coordinatorErrorCode(stepErr)
	var coordErrPtr *coordinatorRequestError
	if errors.As(stepErr, &coordErrPtr) {
		if coordErrPtr.Code == coordinatorPairingInvalid || coordErrPtr.Code == coordinatorPairingBlocked {
			registryRef.pairingAttemptsRemaining = coordErrPtr.AttemptsRemaining
			if coordErrPtr.RetryAt != "" {
				registryRef.pairingLockoutExpiry, _ = time.Parse(time.RFC3339, coordErrPtr.RetryAt)
			}
		}
	}

	switch errCodeStr {
	case coordinatorPairingRequired, coordinatorPairingInvalid, coordinatorPairingBlocked, coordinatorIdentityChanged:
		registryRef.pendingPairingCode = ""
		registryRef.pairingRetryPaused = true
		registryRef.registryRegistrationState = RegistrationPairingNeeded
		registryRef.nextRegistrationAttempt = time.Time{}
	case coordinatorDeviceRevoked:
		registryRef.pendingPairingCode = ""
		registryRef.pairingRetryPaused = true
		registryRef.registryRegistrationState = RegistrationRevoked
		registryRef.nextRegistrationAttempt = time.Time{}
	default:
		if settingsCopy.DeviceID != "" {
			registryRef.failedReconnectCount++
			if registryRef.failedReconnectCount >= 3 {
				registryRef.pairingRetryPaused = true
				registryRef.registryRegistrationState = RegistrationReconnectFailed
				registryRef.nextRegistrationAttempt = time.Time{}
				registryRef.registryLastError = "Reconnecting failed — coordinator could not be reached"
				fmt.Println("Device registration:", stepErr)
				return
			}
			registryRef.registryRegistrationState = RegistrationReconnecting
		} else {
			registryRef.registryRegistrationState = RegistrationRegistering
		}
		registryRef.scheduleRetryLocked()
	}

	registryRef.registryLastError = stepErr.Error()
	fmt.Println("Device registration:", stepErr)
}
