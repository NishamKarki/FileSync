// Author: Rabindra Neupane

// The client maintains its registration and refreshes credentials and device state.
// Heartbeat and retry work follows the active coordinator settings.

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

// Reuse coordinator connections for registration, heartbeats, and device queries.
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

// This coordinator registration loop was implemented by Rabindra Neupane.
//
// runRegistryHeartbeat keeps this device registered while FileSync is running by sending an
// immediate heartbeat and then waiting for the next timer, settings update,
// or application shutdown.
func (registryHeartbeatRegistry *DeviceRegistry) runRegistryHeartbeat() {
	// Close the completion signal when the heartbeat loop stops.
	defer close(registryHeartbeatRegistry.registryDoneSignal)

	// Send a heartbeat every five seconds.
	coordinatorHeartbeatTimer := time.NewTicker(5 * time.Second)
	defer coordinatorHeartbeatTimer.Stop()

	// Continue until the application cancels the registry service.
	for {
		// Send immediately, then wait for a timer, settings change, or shutdown.
		registryHeartbeatRegistry.sendRegistryHeartbeat()

		// Wait for shutdown, the next heartbeat, or a settings change.
		select {
		case <-registryHeartbeatRegistry.registryServiceContext.Done():
			return
		case <-coordinatorHeartbeatTimer.C:
		case <-registryHeartbeatRegistry.registryWakeSignal:
		}
	}
}

// This registration and heartbeat logic was implemented by Rabindra Neupane.
//
// sendRegistryHeartbeat either registers the device with its coordinator or updates
// an existing registration. It also handles certificate renewal, pairing,
// coordinator identity validation, retry scheduling, and authorization lists.
func (registryHeartbeatRegistry *DeviceRegistry) sendRegistryHeartbeat() {
	/*
		Read a consistent copy of the mutable registry state before beginning
		network work. The mutex is released immediately so a slow coordinator
		request does not block settings changes or other registry operations.
	*/
	registryHeartbeatRegistry.registryMutexValue.Lock()
	coordinatorDeviceSettings := registryHeartbeatRegistry.currentDeviceSettings
	pendingPairingCode := registryHeartbeatRegistry.pendingPairingCode
	pairingRetryPaused := registryHeartbeatRegistry.pairingRetryPaused
	coordinatorNextAttempt := registryHeartbeatRegistry.nextRegistrationAttempt
	coordinatorSettingsGeneration := registryHeartbeatRegistry.registryGenerationValue
	registryHeartbeatRegistry.registryMutexValue.Unlock()

	// Stop when a client has no coordinator configured yet.
	if !coordinatorDeviceSettings.Coordinator && coordinatorDeviceSettings.CoordinatorAddress == "" {
		return
	}

	// Pause rejected pairing attempts until the user submits a new code.
	if !coordinatorDeviceSettings.Coordinator && pairingRetryPaused {
		return
	}

	// Wait for the current retry/backoff period before another network attempt.
	if coordinatorNextAttempt.After(time.Now()) {
		return
	}

	/*
		Registration and heartbeat requests receive their own short timeout so
		an unavailable coordinator cannot block the background registry service.
	*/
	coordinatorRequestContext, coordinatorCancelRequest := context.WithTimeout(
		registryHeartbeatRegistry.registryServiceContext,
		5*time.Second,
	)
	defer coordinatorCancelRequest()

	coordinatorLocalIP, getLocalError := GetLocalIP()
	var coordinatorRegisteredDevice deviceRegistrationResponse
	var coordinatorHandshakeCA *x509.Certificate

	// Continue registration only when the local network address is available.
	if getLocalError == nil {
		// Build the identity message sent to the coordinator.
		registrationRequestRegistration := deviceRegistrationRequest{
			RegistrationKey: coordinatorDeviceSettings.RegistrationKey,
			DeviceID:        coordinatorDeviceSettings.DeviceID,
			Name:            registryHeartbeatRegistry.currentDisplayName,
			Port:            registryHeartbeatRegistry.registryPortCount,
			PairingCode:     pendingPairingCode,
		}

		/*
			Coordinator-mode devices register directly through their local
			database. Normal clients contact the configured remote coordinator.
		*/
		if coordinatorDeviceSettings.Coordinator {
			coordinatorRegisteredDevice, getLocalError = registryHeartbeatRegistry.acceptDeviceRegistration(
				coordinatorRequestContext,
				registrationRequestRegistration,
				coordinatorLocalIP,
				false,
			)
		} else {
			/*
				A device without a completed trusted registration uses the
				pairing endpoint. An already registered device with a valid mTLS
				certificate normally uses the lighter heartbeat endpoint.
			*/
			coordinatorRequestPath := "/devices/register"

			if registrationRequestRegistration.DeviceID != "" &&
				pendingPairingCode == "" &&
				registryHeartbeatRegistry.hasClientCertificate() {
				coordinatorRequestPath = "/devices/heartbeat"
				registrationRequestRegistration.RegistrationKey = ""
				registrationRequestRegistration.PairingCode = ""
			}

			/*
				Initial registration and certificate renewal require a CSR so
				the coordinator can issue or replace this device's peer certificate.
			*/
			if coordinatorRequestPath == "/devices/register" ||
				registryHeartbeatRegistry.needsCertificateRenewal() {

				csrPEMText, csrBuildError :=
					registryHeartbeatRegistry.buildCertificateRequest(
						registrationRequestRegistration.DeviceID,
						coordinatorLocalIP,
					)

				if csrBuildError != nil {
					getLocalError = csrBuildError
				} else {
					registrationRequestRegistration.CSRPEM = csrPEMText
				}
			}

			if getLocalError == nil {
				if coordinatorRequestPath == "/devices/register" {
					/*
						During normal re-registration the saved coordinator CA
						fingerprint is pinned. A fresh pairing code intentionally
						allows establishing a new trust relationship.
					*/
					coordinatorPinnedFingerprint := ""

					if pendingPairingCode == "" {
						coordinatorPinnedFingerprint =
							coordinatorDeviceSettings.CAFingerprint
					}

					getLocalError =
						registryHeartbeatRegistry.bootstrapRegistryRequest(
							coordinatorRequestContext,
							coordinatorDeviceSettings.CoordinatorAddress,
							"/devices/register",
							registrationRequestRegistration,
							coordinatorPinnedFingerprint,
							&coordinatorHandshakeCA,
							&coordinatorRegisteredDevice,
						)
				} else {
					getLocalError =
						registryHeartbeatRegistry.sendRegistryRequest(
							coordinatorRequestContext,
							coordinatorDeviceSettings.CoordinatorAddress,
							coordinatorRequestPath,
							registrationRequestRegistration,
							&coordinatorRegisteredDevice,
						)

					/*
						If an mTLS heartbeat fails while a new pairing code is
						available, fall back to the full pairing workflow.
					*/
					if getLocalError != nil &&
						pendingPairingCode != "" {

						registrationRequestRegistration.RegistrationKey =
							coordinatorDeviceSettings.RegistrationKey

						registrationRequestRegistration.PairingCode =
							pendingPairingCode

						if csrPEMText, csrBuildError :=
							registryHeartbeatRegistry.buildCertificateRequest(
								registrationRequestRegistration.DeviceID,
								coordinatorLocalIP,
							); csrBuildError == nil {
							registrationRequestRegistration.CSRPEM = csrPEMText
						}

						getLocalError =
							registryHeartbeatRegistry.bootstrapRegistryRequest(
								coordinatorRequestContext,
								coordinatorDeviceSettings.CoordinatorAddress,
								"/devices/register",
								registrationRequestRegistration,
								"",
								&coordinatorHandshakeCA,
								&coordinatorRegisteredDevice,
							)
					}
				}
			}
		}
	}

	/*
		Network work is complete. Lock again before applying the result to the
		shared registry state.
	*/
	registryHeartbeatRegistry.registryMutexValue.Lock()
	defer registryHeartbeatRegistry.registryMutexValue.Unlock()

	/*
		If settings changed while the request was in progress, discard the old
		response instead of applying it to a newer configuration.
	*/
	if coordinatorSettingsGeneration != registryHeartbeatRegistry.registryGenerationValue {
		return
	}

	// Save the public local address even when registration fails.
	registryHeartbeatRegistry.localBindAddress = net.JoinHostPort(
		coordinatorLocalIP,
		strconv.Itoa(registryHeartbeatRegistry.registryPortCount),
	)

	// Validate that successful registration returned a stable device ID.
	if getLocalError == nil &&
		coordinatorRegisteredDevice.DeviceID == "" {
		getLocalError =
			fmt.Errorf(
				"coordinator returned an empty device ID",
			)
	}

	/*
		For remote coordinators, require the response to match the coordinator
		identity and CA fingerprint that the client already trusts.
	*/
	if getLocalError == nil &&
		!coordinatorDeviceSettings.Coordinator {

		if coordinatorRegisteredDevice.CoordinatorID == "" {
			getLocalError = &coordinatorRequestError{
				Code:       coordinatorIdentityChanged,
				Message:    "coordinator did not provide a trusted identity",
				StatusCode: http.StatusUnauthorized,
			}

		} else if coordinatorDeviceSettings.CoordinatorID != "" &&
			coordinatorRegisteredDevice.CoordinatorID != coordinatorDeviceSettings.CoordinatorID &&
			pendingPairingCode == "" {

			getLocalError = &coordinatorRequestError{
				Code:       coordinatorIdentityChanged,
				Message:    "coordinator identity changed; enter a new pairing code to trust it",
				StatusCode: http.StatusUnauthorized,
			}

		} else if coordinatorDeviceSettings.CAFingerprint != "" &&
			coordinatorRegisteredDevice.CAFingerprint != "" &&
			coordinatorRegisteredDevice.CAFingerprint != coordinatorDeviceSettings.CAFingerprint &&
			pendingPairingCode == "" {

			getLocalError = &coordinatorRequestError{
				Code:       coordinatorIdentityChanged,
				Message:    "coordinator CA fingerprint changed; enter a new pairing code to trust it",
				StatusCode: http.StatusUnauthorized,
			}
		}
	}

	/*
		When registration used the bootstrap TLS path, independently compare
		the CA observed during the handshake with the fingerprint reported by
		the coordinator.
	*/
	if getLocalError == nil &&
		!coordinatorDeviceSettings.Coordinator &&
		coordinatorHandshakeCA != nil {

		coordinatorHandshakeFingerprint :=
			certFingerprintSHA256(coordinatorHandshakeCA)

		if coordinatorRegisteredDevice.CAFingerprint != "" &&
			coordinatorHandshakeFingerprint != coordinatorRegisteredDevice.CAFingerprint {

			getLocalError = &coordinatorRequestError{
				Code:       coordinatorIdentityChanged,
				Message:    "coordinator CA fingerprint does not match TLS handshake",
				StatusCode: http.StatusUnauthorized,
			}
		}
	}

	/*
		A successful registration may return a newly issued peer certificate.
		Apply it only after determining which coordinator CA fingerprint should
		be trusted for validation.
	*/
	if getLocalError == nil &&
		!coordinatorDeviceSettings.Coordinator &&
		coordinatorRegisteredDevice.PeerCertPEM != "" {

		coordinatorExpectedFingerprint :=
			coordinatorRegisteredDevice.CAFingerprint

		if coordinatorExpectedFingerprint == "" &&
			coordinatorHandshakeCA != nil {
			coordinatorExpectedFingerprint =
				certFingerprintSHA256(coordinatorHandshakeCA)
		}

		if certificateApplyError :=
			registryHeartbeatRegistry.applyClientCertificates(
				coordinatorRegisteredDevice.CACertPEM,
				coordinatorExpectedFingerprint,
				coordinatorRegisteredDevice.PeerCertPEM,
				coordinatorRegisteredDevice.DeviceID,
			); certificateApplyError != nil {

			getLocalError =
				certificateApplyError
		}
	}

	/*
		Refresh authorization and revocation information returned by the
		coordinator. Revoked devices are also removed from the allowed set.
	*/
	if getLocalError == nil {
		if coordinatorRegisteredDevice.AuthorizedDeviceIDs != nil {
			coordinatorNextAuthorized :=
				make(
					map[string]bool,
					len(coordinatorRegisteredDevice.AuthorizedDeviceIDs),
				)

			for _, coordinatorDeviceID := range coordinatorRegisteredDevice.AuthorizedDeviceIDs {
				coordinatorNextAuthorized[coordinatorDeviceID] = true
			}

			registryHeartbeatRegistry.authorizedPeerDs =
				coordinatorNextAuthorized
		}

		if coordinatorRegisteredDevice.RevokedDeviceIDs != nil {
			coordinatorNextRevoked :=
				make(
					map[string]bool,
					len(coordinatorRegisteredDevice.RevokedDeviceIDs),
				)

			for _, registryDeviceID := range coordinatorRegisteredDevice.RevokedDeviceIDs {

				coordinatorNextRevoked[registryDeviceID] = true

				delete(
					registryHeartbeatRegistry.authorizedPeerDs,
					registryDeviceID,
				)
			}

			registryHeartbeatRegistry.revokedPeerDs =
				coordinatorNextRevoked
		}
	}

	/*
		Persist newly assigned device/coordinator identity information so the
		same trusted relationship survives future application restarts.
	*/
	if getLocalError == nil &&
		(coordinatorRegisteredDevice.DeviceID != registryHeartbeatRegistry.currentDeviceSettings.DeviceID ||
			(coordinatorRegisteredDevice.CoordinatorID != "" &&
				coordinatorRegisteredDevice.CoordinatorID != registryHeartbeatRegistry.currentDeviceSettings.CoordinatorID) ||
			(coordinatorRegisteredDevice.CAFingerprint != "" &&
				coordinatorRegisteredDevice.CAFingerprint != registryHeartbeatRegistry.currentDeviceSettings.CAFingerprint)) {

		coordinatorUpdatedSettings := registryHeartbeatRegistry.currentDeviceSettings

		coordinatorUpdatedSettings.DeviceID =
			coordinatorRegisteredDevice.DeviceID

		if coordinatorRegisteredDevice.CoordinatorID != "" {
			coordinatorUpdatedSettings.CoordinatorID =
				coordinatorRegisteredDevice.CoordinatorID
		}

		if coordinatorRegisteredDevice.CAFingerprint != "" {
			coordinatorUpdatedSettings.CAFingerprint =
				coordinatorRegisteredDevice.CAFingerprint
		}

		// Save the new identity before updating shared memory.
		settingsSavingError :=
			registryHeartbeatRegistry.saveSettingsLocked(
				coordinatorUpdatedSettings,
			)

		// Keep the old identity when saving fails.
		if settingsSavingError != nil {
			getLocalError =
				settingsSavingError
		} else {
			registryHeartbeatRegistry.currentDeviceSettings =
				coordinatorUpdatedSettings
		}
	}

	/*
		Coordinator-mode devices maintain the local PKI required to issue peer
		certificates to registered clients.
	*/
	if getLocalError == nil &&
		coordinatorDeviceSettings.Coordinator {

		if coordinatorPKIError :=
			registryHeartbeatRegistry.ensurePKILocked(); coordinatorPKIError != nil {

			getLocalError =
				coordinatorPKIError
		}
	}

	/*
		A successful heartbeat resets retry state, clears any consumed pairing
		code, and marks the device as fully registered.
	*/
	if getLocalError == nil {
		registryHeartbeatRegistry.pendingPairingCode = ""
		registryHeartbeatRegistry.pairingRetryPaused = false
		registryHeartbeatRegistry.failedReconnectCount = 0
		registryHeartbeatRegistry.hasCoordinatorRegistration = true
		registryHeartbeatRegistry.registryRegistrationState =
			RegistrationRegistered
		registryHeartbeatRegistry.registryLastError = ""
		registryHeartbeatRegistry.pairingAttemptsRemaining = 5
		registryHeartbeatRegistry.pairingLockoutExpiry =
			time.Time{}
		registryHeartbeatRegistry.registrationRetryDelay =
			5 * time.Second
		registryHeartbeatRegistry.nextRegistrationAttempt =
			time.Now().Add(5 * time.Second)

		return
	}

	/*
		Registration failed. Preserve the saved device identity, classify the
		failure, and decide whether FileSync should pause for user input or retry.
	*/
	registryHeartbeatRegistry.hasCoordinatorRegistration = false

	registryErrorCode :=
		coordinatorErrorCode(
			getLocalError,
		)

	var coordinatorClassifiedError *coordinatorRequestError

	if errors.As(
		getLocalError,
		&coordinatorClassifiedError,
	) {
		// Update attempt details only when the coordinator evaluated a submitted code.
		if coordinatorClassifiedError.Code ==
			coordinatorPairingInvalid ||
			coordinatorClassifiedError.Code ==
				coordinatorPairingBlocked {

			registryHeartbeatRegistry.pairingAttemptsRemaining =
				coordinatorClassifiedError.AttemptsRemaining

			if coordinatorClassifiedError.RetryAt != "" {
				registryHeartbeatRegistry.pairingLockoutExpiry, _ =
					time.Parse(
						time.RFC3339,
						coordinatorClassifiedError.RetryAt,
					)
			}
		}
	}

	/*
		Authentication/trust failures require user intervention. Temporary
		connectivity failures instead use automatic retry with backoff.
	*/
	switch registryErrorCode {
	case coordinatorPairingRequired,
		coordinatorPairingInvalid,
		coordinatorPairingBlocked:

		registryHeartbeatRegistry.pendingPairingCode = ""
		registryHeartbeatRegistry.pairingRetryPaused = true
		registryHeartbeatRegistry.registryRegistrationState =
			RegistrationPairingNeeded
		registryHeartbeatRegistry.nextRegistrationAttempt =
			time.Time{}

	case coordinatorDeviceRevoked:
		registryHeartbeatRegistry.pendingPairingCode = ""
		registryHeartbeatRegistry.pairingRetryPaused = true
		registryHeartbeatRegistry.registryRegistrationState =
			RegistrationRevoked
		registryHeartbeatRegistry.nextRegistrationAttempt =
			time.Time{}

	case coordinatorIdentityChanged:
		registryHeartbeatRegistry.pendingPairingCode = ""
		registryHeartbeatRegistry.pairingRetryPaused = true
		registryHeartbeatRegistry.registryRegistrationState =
			RegistrationPairingNeeded
		registryHeartbeatRegistry.nextRegistrationAttempt =
			time.Time{}

	default:
		/*
			Retry temporary reconnect failures up to three times while retaining
			the saved device identity.
		*/
		if coordinatorDeviceSettings.DeviceID != "" {
			registryHeartbeatRegistry.failedReconnectCount++

			if registryHeartbeatRegistry.failedReconnectCount >= 3 {
				registryHeartbeatRegistry.pairingRetryPaused = true
				registryHeartbeatRegistry.registryRegistrationState =
					RegistrationReconnectFailed
				registryHeartbeatRegistry.nextRegistrationAttempt =
					time.Time{}
				registryHeartbeatRegistry.registryLastError =
					"Reconnecting failed — coordinator could not be reached"

				fmt.Println(
					"Device registration:",
					getLocalError,
				)
				return
			}

			registryHeartbeatRegistry.registryRegistrationState =
				RegistrationReconnecting
		} else {
			registryHeartbeatRegistry.registryRegistrationState =
				RegistrationRegistering
		}

		registryHeartbeatRegistry.scheduleRetryLocked()
	}

	// Save and log the latest registration error for the frontend.
	registryHeartbeatRegistry.registryLastError =
		getLocalError.Error()

	fmt.Println(
		"Device registration:",
		getLocalError,
	)
}

// This coordinator error-classification helper was implemented by Rabindra Neupane.
//
// coordinatorErrorCode returns a stable recovery code from a typed coordinator
// error without relying on the human-readable message text.
func coordinatorErrorCode(
	registryRequestError error,
) string {
	var coordinatorClassifiedError *coordinatorRequestError

	if errors.As(
		registryRequestError,
		&coordinatorClassifiedError,
	) {
		return coordinatorClassifiedError.Code
	}

	return ""
}

// This retry scheduler was implemented by Rabindra Neupane.
//
// scheduleRetryLocked applies exponential reconnect backoff with a small random
// jitter, beginning at five seconds and capping the delay at thirty seconds.
//
// The registry mutex is expected to already be held by the caller.
func (retryLockedRegistry *DeviceRegistry) scheduleRetryLocked() {
	// Start retries at a minimum delay of five seconds.
	if retryLockedRegistry.registrationRetryDelay < 5*time.Second {
		retryLockedRegistry.registrationRetryDelay =
			5 * time.Second
	}

	/*
		Add up to two seconds of random jitter so several clients that lose the
		coordinator simultaneously do not all reconnect at exactly the same time.
	*/
	coordinatorRetryJitter :=
		time.Duration(0)

	if coordinatorRandomDelay, randomDelayError :=
		cryptorand.Int(
			cryptorand.Reader,
			big.NewInt(2001),
		); randomDelayError == nil {

		coordinatorRetryJitter =
			time.Duration(
				coordinatorRandomDelay.Int64(),
			) * time.Millisecond
	}

	retryLockedRegistry.nextRegistrationAttempt =
		time.Now().Add(
			retryLockedRegistry.registrationRetryDelay +
				coordinatorRetryJitter,
		)

	// Double the next retry delay while enforcing a thirty-second maximum.
	retryLockedRegistry.registrationRetryDelay *= 2

	if retryLockedRegistry.registrationRetryDelay >
		30*time.Second {
		retryLockedRegistry.registrationRetryDelay =
			30 * time.Second
	}
}

// This bootstrap registration request helper was implemented by Rabindra Neupane.
//
// bootstrapRegistryRequest sends an initial pairing/registration request using
// a bootstrap TLS client that can pin the expected coordinator CA fingerprint.
func (registryRequestRegistry *DeviceRegistry) bootstrapRegistryRequest(
	activeRequestContext context.Context,
	selectedCoordinatorAddress string,
	registryRequestEndpoint string,
	currentRequestPayload interface{},
	coordinatorWantFingerprint string,
	pinnedCertOut **x509.Certificate,
	decodedResponseResult interface{},
) error {
	coordinatorBootstrapHTTP :=
		bootstrapTLSHTTPClient(
			coordinatorWantFingerprint,
			5*time.Second,
			pinnedCertOut,
		)

	defer coordinatorBootstrapHTTP.CloseIdleConnections()

	return registryRequestRegistry.executeCoordinatorRequest(
		activeRequestContext,
		coordinatorBootstrapHTTP,
		selectedCoordinatorAddress,
		registryRequestEndpoint,
		currentRequestPayload,
		decodedResponseResult,
	)
}

// This authenticated coordinator request helper was implemented by Rabindra Neupane.
//
// sendRegistryRequest sends a request using the registry's normal mTLS-authenticated
// coordinator HTTP client after trust has already been established.
func (registryRequestRegistry *DeviceRegistry) sendRegistryRequest(
	activeRequestContext context.Context,
	selectedCoordinatorAddress string,
	registryRequestEndpoint string,
	currentRequestPayload interface{},
	decodedResponseResult interface{},
) error {
	return registryRequestRegistry.executeCoordinatorRequest(
		activeRequestContext,
		registryRequestRegistry.CoordinatorHTTPClient(),
		selectedCoordinatorAddress,
		registryRequestEndpoint,
		currentRequestPayload,
		decodedResponseResult,
	)
}

// This coordinator request implementation was written by Rabindra Neupane.
//
// executeCoordinatorRequest prepares, signs, sends, and decodes a bounded JSON
// request to the configured coordinator.
func (coordinatorRequestRegistry *DeviceRegistry) executeCoordinatorRequest(
	activeRequestContext context.Context,
	activePeerClient *http.Client,
	selectedCoordinatorAddress string,
	coordinatorRequestEndpoint string,
	currentRequestPayload interface{},
	decodedResponseResult interface{},
) error {
	methodGetMethod := http.MethodGet
	var coordinatorBodyReader io.Reader
	var coordinatorEncodedBody []byte

	/*
		Requests without a payload use GET. Supplying a payload serializes it as
		JSON and changes the request to POST.
	*/
	if currentRequestPayload != nil {
		rawInputBytes, jsonEncodingError := json.Marshal(currentRequestPayload)
		if jsonEncodingError != nil {
			return jsonEncodingError
		}

		coordinatorEncodedBody = rawInputBytes
		coordinatorBodyReader =
			bytes.NewReader(
				coordinatorEncodedBody,
			)

		methodGetMethod = http.MethodPost
	}

	outboundHTTPRequest, httpRequestError :=
		http.NewRequestWithContext(
			activeRequestContext,
			methodGetMethod,
			"https://"+
				selectedCoordinatorAddress+
				coordinatorRequestEndpoint,
			coordinatorBodyReader,
		)

	if httpRequestError != nil {
		return httpRequestError
	}

	outboundHTTPRequest.Header.Set(
		"Content-Type",
		"application/json",
	)

	/*
		Read the current device identity and registration key, then sign the
		request before it is transmitted to the coordinator.
	*/
	coordinatorRequestRegistry.registryMutexValue.Lock()
	coordinatorDevID := coordinatorRequestRegistry.currentDeviceSettings.DeviceID
	coordinatorRegKey := coordinatorRequestRegistry.currentDeviceSettings.RegistrationKey
	coordinatorRequestRegistry.registryMutexValue.Unlock()

	if signCoordinatorError := signCoordinatorRequest(
		outboundHTTPRequest,
		coordinatorEncodedBody,
		coordinatorDevID,
		coordinatorRegKey,
	); signCoordinatorError != nil {
		return signCoordinatorError
	}

	remoteHTTPResponse, httpRequestError := activePeerClient.Do(outboundHTTPRequest)
	if httpRequestError != nil {
		/*
			Keep the transport's structured TLS failure when available so callers
			can act on its code. Wrap generic connection failures with context.
		*/
		var coordinatorCoordErr *coordinatorRequestError

		if errors.As(
			httpRequestError,
			&coordinatorCoordErr,
		) {
			return coordinatorCoordErr
		}

		return fmt.Errorf(
			"coordinator unavailable: %w",
			httpRequestError,
		)
	}

	defer remoteHTTPResponse.Body.Close()

	/*
		Error responses are bounded to 4 KiB. Structured coordinator errors
		retain their machine-readable recovery code when possible.
	*/
	if remoteHTTPResponse.StatusCode != http.StatusOK {
		coordinatorErrBytes, _ :=
			io.ReadAll(
				io.LimitReader(
					remoteHTTPResponse.Body,
					4096,
				),
			)

		var registryCoordErr coordinatorRequestError

		if json.Unmarshal(
			coordinatorErrBytes,
			&registryCoordErr,
		) == nil &&
			registryCoordErr.Code != "" {

			registryCoordErr.StatusCode =
				remoteHTTPResponse.StatusCode

			return &registryCoordErr
		}

		return fmt.Errorf(
			"coordinator returned %s: %s",
			remoteHTTPResponse.Status,
			strings.TrimSpace(
				string(coordinatorErrBytes),
			),
		)
	}

	/*
		Coordinator success responses are limited to 1 MiB before decoding so
		a malformed or unexpected response cannot grow memory usage without bound.
	*/
	coordinatorReplyBytes, httpRequestError :=
		io.ReadAll(
			io.LimitReader(
				remoteHTTPResponse.Body,
				(1<<20)+1,
			),
		)

	if httpRequestError != nil {
		return httpRequestError
	}

	if len(coordinatorReplyBytes) > 1<<20 {
		return fmt.Errorf(
			"coordinator response is too large",
		)
	}

	return json.Unmarshal(
		coordinatorReplyBytes,
		decodedResponseResult,
	)
}
