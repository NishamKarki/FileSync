// Author: Rabindra Neupane
//
// A client establishes registration with a coordinator, stores the returned identity, and
// maintains that relationship with heartbeat requests and certificate updates.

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

// Share the connection pool across registry and heartbeat requests.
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
// runDeviceRegistryService retains this device registered while FileSync is running by sending an immediate heartbeat
// and then waiting for the next timer, settings update, or application shutdown.
func (localDeviceRegistry *DeviceRegistry) runDeviceRegistryService() {
	// Signal service completion when the heartbeat loop returns.
	defer close(localDeviceRegistry.registryCompletionSignal)

	// Send a heartbeat every five seconds.
	coordinatorHeartbeatTimer := time.NewTicker(5 * time.Second)
	defer coordinatorHeartbeatTimer.Stop()

	// Proceed until the application cancels the registry service.
	for {
		// Send immediately, then wait for a timer, settings change, or shutdown.
		localDeviceRegistry.sendCoordinatorHeartbeat()

		// Suspend for shutdown, the next heartbeat, or a settings change.
		select {
		case <-localDeviceRegistry.registryServiceContext.Done():
			return
		case <-coordinatorHeartbeatTimer.C:
		case <-localDeviceRegistry.registryWakeSignal:
		}
	}
}

// This registration and heartbeat logic was implemented by Rabindra Neupane.
//
// sendCoordinatorHeartbeat either registers the device with its coordinator or updates
// an existing registration. It also handles certificate renewal, pairing,
// coordinator identity validation, retry scheduling, and authorization lists.
func (localDeviceRegistry *DeviceRegistry) sendCoordinatorHeartbeat() {
	/*
		Read a consistent copy of the mutable registry state before beginning
		network work. The mutex is released immediately so a slow coordinator
		request does not block settings changes or other registry operations.
	*/
	localDeviceRegistry.registryStateMutex.Lock()
	persistedDeviceSettings := localDeviceRegistry.currentDeviceSettings
	pendingPairingCode := localDeviceRegistry.pendingPairingCode
	pairingRetryPaused := localDeviceRegistry.pairingRetryPaused
	nextRetryAttempt := localDeviceRegistry.nextRegistrationAttempt
	currentSettingsGeneration := localDeviceRegistry.settingsRevisionNumber
	localDeviceRegistry.registryStateMutex.Unlock()

	// End when a client has no coordinator configured yet.
	if !persistedDeviceSettings.IsCoordinatorDevice && persistedDeviceSettings.ConfiguredCoordinatorAddress == "" {
		return
	}

	// Suspend rejected pairing attempts until the user submits a new code.
	if !persistedDeviceSettings.IsCoordinatorDevice && pairingRetryPaused {
		return
	}

	// Suspend for the active retry/backoff period before another network attempt.
	if nextRetryAttempt.After(time.Now()) {
		return
	}

	/*
		Give each registration or heartbeat request a short deadline so
		the registry loop can continue when the coordinator is unreachable.
	*/
	peerRequestContext, cancelRequestContext := context.WithTimeout(
		localDeviceRegistry.registryServiceContext,
		5*time.Second,
	)
	defer cancelRequestContext()

	// Resolve the address to advertise to the coordinator so other registered devices can contact
	// this peer.
	localDeviceIP, deviceRegistrationError := GetLocalIP()
	var currentRegisteredDevice registrationResponse
	var handshakeRootCertificate *x509.Certificate

	// Proceed registration only when the local network address is available.
	if deviceRegistrationError == nil {
		// Build the identity message sent to the coordinator.
		incomingRegistrationData := registrationRequest{
			DeviceRegistrationKey: persistedDeviceSettings.DeviceRegistrationKey,
			RequestingDeviceID:    persistedDeviceSettings.InstallationDeviceID,
			RequestingDeviceName:  localDeviceRegistry.localDeviceName,
			RequestingServerPort:  localDeviceRegistry.localServerPort,
			SubmittedPairingCode:  pendingPairingCode,
		}

		/*
			Coordinator-mode devices register directly through their local
			database. Normal clients contact the configured remote coordinator.
		*/
		if persistedDeviceSettings.IsCoordinatorDevice {
			currentRegisteredDevice, deviceRegistrationError = localDeviceRegistry.acceptPeerDeviceRegistration(
				peerRequestContext,
				incomingRegistrationData,
				localDeviceIP,
				false,
			)
		} else {
			/*
				A device without a completed trusted registration uses the
				pairing endpoint. An already registered device with a valid mTLS
				certificate normally uses the lighter heartbeat endpoint.
			*/
			requestEndpointPath := "/devices/register"

			if incomingRegistrationData.RequestingDeviceID != "" &&
				pendingPairingCode == "" &&
				localDeviceRegistry.hasValidMTLSClientCert() {
				requestEndpointPath = "/devices/heartbeat"
				incomingRegistrationData.DeviceRegistrationKey = ""
				incomingRegistrationData.SubmittedPairingCode = ""
			}

			/*
				Initial registration and certificate renewal require a CSR so
				the coordinator can issue or replace this device's peer certificate.
			*/
			if requestEndpointPath == "/devices/register" ||
				localDeviceRegistry.needsPeerCertRenewal() {

				csrPEMText, csrBuildError :=
					localDeviceRegistry.buildPeerCertificateRequest(
						incomingRegistrationData.RequestingDeviceID,
						localDeviceIP,
					)

				if csrBuildError != nil {
					deviceRegistrationError = csrBuildError
				} else {
					incomingRegistrationData.PeerCertificateRequestPEM = csrPEMText
				}
			}

			if deviceRegistrationError == nil {
				if requestEndpointPath == "/devices/register" {
					/*
						During normal re-registration the saved coordinator CA
						fingerprint is pinned. A fresh pairing code intentionally
						allows establishing a new trust relationship.
					*/
					pinnedCAFingerprint := ""

					if pendingPairingCode == "" {
						pinnedCAFingerprint =
							persistedDeviceSettings.CoordinatorCAFingerprint
					}

					deviceRegistrationError =
						localDeviceRegistry.bootstrapRegistryRequest(
							peerRequestContext,
							persistedDeviceSettings.ConfiguredCoordinatorAddress,
							"/devices/register",
							incomingRegistrationData,
							pinnedCAFingerprint,
							&handshakeRootCertificate,
							&currentRegisteredDevice,
						)
				} else {
					deviceRegistrationError =
						localDeviceRegistry.sendDeviceRegistryRequest(
							peerRequestContext,
							persistedDeviceSettings.ConfiguredCoordinatorAddress,
							requestEndpointPath,
							incomingRegistrationData,
							&currentRegisteredDevice,
						)

					/*
						If an mTLS heartbeat fails while a new pairing code is
						available, fall back to the full pairing workflow.
					*/
					if deviceRegistrationError != nil &&
						pendingPairingCode != "" {

						incomingRegistrationData.DeviceRegistrationKey =
							persistedDeviceSettings.DeviceRegistrationKey

						incomingRegistrationData.SubmittedPairingCode =
							pendingPairingCode

						if csrPEMText, csrBuildError :=
							localDeviceRegistry.buildPeerCertificateRequest(
								incomingRegistrationData.RequestingDeviceID,
								localDeviceIP,
							); csrBuildError == nil {
							incomingRegistrationData.PeerCertificateRequestPEM = csrPEMText
						}

						deviceRegistrationError =
							localDeviceRegistry.bootstrapRegistryRequest(
								peerRequestContext,
								persistedDeviceSettings.ConfiguredCoordinatorAddress,
								"/devices/register",
								incomingRegistrationData,
								"",
								&handshakeRootCertificate,
								&currentRegisteredDevice,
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
	localDeviceRegistry.registryStateMutex.Lock()
	defer localDeviceRegistry.registryStateMutex.Unlock()

	/*
		If settings changed while the request was in progress, discard the old
		response instead of applying it to a newer configuration.
	*/
	if currentSettingsGeneration != localDeviceRegistry.settingsRevisionNumber {
		return
	}

	// Refresh the listener address when lookup succeeds, even if registration fails.
	if localDeviceIP != "" {
		localDeviceRegistry.localDeviceAddress = net.JoinHostPort(
			localDeviceIP,
			strconv.Itoa(localDeviceRegistry.localServerPort),
		)
	}

	// Validate that successful registration returned a stable device ID.
	if deviceRegistrationError == nil &&
		currentRegisteredDevice.PeerDeviceID == "" {
		deviceRegistrationError =
			fmt.Errorf(
				"coordinator returned an empty device ID",
			)
	}

	/*
		For a remote coordinator, check the response against the coordinator
		identity and CA fingerprint that the client already trusts.
	*/
	if deviceRegistrationError == nil &&
		!persistedDeviceSettings.IsCoordinatorDevice {

		if currentRegisteredDevice.PeerCoordinatorID == "" {
			deviceRegistrationError = &coordinatorError{
				CoordinatorErrorCode:    coordinatorErrorIdentityChanged,
				CoordinatorErrorMessage: "coordinator did not provide a trusted identity",
				ResponseStatusCode:      http.StatusUnauthorized,
			}

		} else if persistedDeviceSettings.RegisteredCoordinatorID != "" &&
			currentRegisteredDevice.PeerCoordinatorID != persistedDeviceSettings.RegisteredCoordinatorID &&
			pendingPairingCode == "" {

			deviceRegistrationError = &coordinatorError{
				CoordinatorErrorCode:    coordinatorErrorIdentityChanged,
				CoordinatorErrorMessage: "coordinator identity changed; enter a new pairing code to trust it",
				ResponseStatusCode:      http.StatusUnauthorized,
			}

		} else if persistedDeviceSettings.CoordinatorCAFingerprint != "" &&
			currentRegisteredDevice.CoordinatorCAFingerprint != "" &&
			currentRegisteredDevice.CoordinatorCAFingerprint != persistedDeviceSettings.CoordinatorCAFingerprint &&
			pendingPairingCode == "" {

			deviceRegistrationError = &coordinatorError{
				CoordinatorErrorCode:    coordinatorErrorIdentityChanged,
				CoordinatorErrorMessage: "coordinator CA fingerprint changed; enter a new pairing code to trust it",
				ResponseStatusCode:      http.StatusUnauthorized,
			}
		}
	}

	/*
		When registration used the bootstrap TLS path, independently compare
		the CA observed during the handshake with the fingerprint reported by
		the coordinator.
	*/
	if deviceRegistrationError == nil &&
		!persistedDeviceSettings.IsCoordinatorDevice &&
		handshakeRootCertificate != nil {

		handshakeCAFingerprint :=
			certFingerprintSHA256(handshakeRootCertificate)

		if currentRegisteredDevice.CoordinatorCAFingerprint != "" &&
			handshakeCAFingerprint != currentRegisteredDevice.CoordinatorCAFingerprint {

			deviceRegistrationError = &coordinatorError{
				CoordinatorErrorCode:    coordinatorErrorIdentityChanged,
				CoordinatorErrorMessage: "coordinator CA fingerprint does not match TLS handshake",
				ResponseStatusCode:      http.StatusUnauthorized,
			}
		}
	}

	/*
		A successful registration may return a newly issued peer certificate.
		Apply it only after determining which coordinator CA fingerprint should
		be trusted for validation.
	*/
	if deviceRegistrationError == nil &&
		!persistedDeviceSettings.IsCoordinatorDevice &&
		currentRegisteredDevice.PeerCertPEM != "" {

		expectedCAFingerprint :=
			currentRegisteredDevice.CoordinatorCAFingerprint

		if expectedCAFingerprint == "" &&
			handshakeRootCertificate != nil {
			expectedCAFingerprint =
				certFingerprintSHA256(handshakeRootCertificate)
		}

		if certificateApplyError :=
			localDeviceRegistry.applyClientCertificates(
				currentRegisteredDevice.CACertPEM,
				expectedCAFingerprint,
				currentRegisteredDevice.PeerCertPEM,
				currentRegisteredDevice.PeerDeviceID,
			); certificateApplyError != nil {

			deviceRegistrationError =
				certificateApplyError
		}
	}

	/*
		Refresh authorization and revocation information returned by the
		coordinator. Revoked devices are also removed from the allowed set.
	*/
	if deviceRegistrationError == nil {
		if currentRegisteredDevice.AuthorizedDeviceIDs != nil {
			newlyAuthorizedDevices :=
				make(
					map[string]bool,
					len(currentRegisteredDevice.AuthorizedDeviceIDs),
				)

			for _, registeredDeviceID := range currentRegisteredDevice.AuthorizedDeviceIDs {
				newlyAuthorizedDevices[registeredDeviceID] = true
			}

			localDeviceRegistry.authorizedPeerDevices =
				newlyAuthorizedDevices
		}

		if currentRegisteredDevice.RevokedDeviceIDs != nil {
			newlyRevokedDevices :=
				make(
					map[string]bool,
					len(currentRegisteredDevice.RevokedDeviceIDs),
				)

			for _, registeredDeviceID := range currentRegisteredDevice.RevokedDeviceIDs {

				newlyRevokedDevices[registeredDeviceID] = true

				delete(
					localDeviceRegistry.authorizedPeerDevices,
					registeredDeviceID,
				)
			}

			localDeviceRegistry.revokedPeerDevices =
				newlyRevokedDevices
		}
	}

	/*
		Save newly assigned device/coordinator identity information so the same trusted
		relationship survives future application restarts.
	*/
	if deviceRegistrationError == nil &&
		(currentRegisteredDevice.PeerDeviceID != localDeviceRegistry.currentDeviceSettings.InstallationDeviceID ||
			(currentRegisteredDevice.PeerCoordinatorID != "" &&
				currentRegisteredDevice.PeerCoordinatorID != localDeviceRegistry.currentDeviceSettings.RegisteredCoordinatorID) ||
			(currentRegisteredDevice.CoordinatorCAFingerprint != "" &&
				currentRegisteredDevice.CoordinatorCAFingerprint != localDeviceRegistry.currentDeviceSettings.CoordinatorCAFingerprint)) {

		nextDeviceSettings := localDeviceRegistry.currentDeviceSettings

		nextDeviceSettings.InstallationDeviceID =
			currentRegisteredDevice.PeerDeviceID

		if currentRegisteredDevice.PeerCoordinatorID != "" {
			nextDeviceSettings.RegisteredCoordinatorID =
				currentRegisteredDevice.PeerCoordinatorID
		}

		if currentRegisteredDevice.CoordinatorCAFingerprint != "" {
			nextDeviceSettings.CoordinatorCAFingerprint =
				currentRegisteredDevice.CoordinatorCAFingerprint
		}

		// Save the new identity before updating shared memory.
		settingsSavingError :=
			localDeviceRegistry.saveSettingsLocked(
				nextDeviceSettings,
			)

		// Preserve the in-memory identity if the settings write fails.
		if settingsSavingError != nil {
			deviceRegistrationError =
				settingsSavingError
		} else {
			localDeviceRegistry.currentDeviceSettings =
				nextDeviceSettings
		}
	}

	/*
		Coordinator-mode devices maintain the local PKI required to issue peer
		certificates to registered clients.
	*/
	if deviceRegistrationError == nil &&
		persistedDeviceSettings.IsCoordinatorDevice {

		if coordinatorPKIError :=
			localDeviceRegistry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {

			deviceRegistrationError =
				coordinatorPKIError
		}
	}

	/*
		A successful heartbeat resets retry state, clears any consumed pairing
		code, and marks the device as fully registered.
	*/
	if deviceRegistrationError == nil {
		localDeviceRegistry.pendingPairingCode = ""
		localDeviceRegistry.pairingRetryPaused = false
		localDeviceRegistry.consecutiveReconnectFailures = 0
		localDeviceRegistry.isDeviceRegistered = true
		localDeviceRegistry.currentRegistrationState =
			DeviceRegistrationConfirmed
		localDeviceRegistry.lastRegistrationError = ""
		localDeviceRegistry.pairingAttemptsRemaining = 5
		localDeviceRegistry.pairingBlockedUntil =
			time.Time{}
		localDeviceRegistry.registrationRetryDelay =
			5 * time.Second
		localDeviceRegistry.nextRegistrationAttempt =
			time.Now().Add(5 * time.Second)

		return
	}

	/*
		Registration failed. Preserve the saved device identity, classify the
		failure, and decide whether FileSync should pause for user input or retry.
	*/
	localDeviceRegistry.isDeviceRegistered = false

	operationErrorCode :=
		coordinatorErrorCode(
			deviceRegistrationError,
		)

	var classifiedCoordinatorError *coordinatorError

	if errors.As(
		deviceRegistrationError,
		&classifiedCoordinatorError,
	) {
		// Update attempt details only when the coordinator evaluated a submitted code.
		if classifiedCoordinatorError.CoordinatorErrorCode ==
			coordinatorErrorPairingInvalid ||
			classifiedCoordinatorError.CoordinatorErrorCode ==
				coordinatorErrorPairingBlocked {

			localDeviceRegistry.pairingAttemptsRemaining =
				classifiedCoordinatorError.RemainingPairingAttempts

			if classifiedCoordinatorError.NextPairingTime != "" {
				localDeviceRegistry.pairingBlockedUntil, _ =
					time.Parse(
						time.RFC3339,
						classifiedCoordinatorError.NextPairingTime,
					)
			}
		}
	}

	/*
		Authentication/trust failures require user intervention. Temporary
		connectivity failures instead use automatic retry with backoff.
	*/
	switch operationErrorCode {
	case coordinatorErrorPairingRequired,
		coordinatorErrorPairingInvalid,
		coordinatorErrorPairingBlocked:

		localDeviceRegistry.pendingPairingCode = ""
		localDeviceRegistry.pairingRetryPaused = true
		localDeviceRegistry.currentRegistrationState =
			RegistrationPairingNeeded
		localDeviceRegistry.nextRegistrationAttempt =
			time.Time{}

	case coordinatorErrorDeviceRevoked:
		localDeviceRegistry.pendingPairingCode = ""
		localDeviceRegistry.pairingRetryPaused = true
		localDeviceRegistry.currentRegistrationState =
			DeviceRegistrationRevoked
		localDeviceRegistry.nextRegistrationAttempt =
			time.Time{}

	case coordinatorErrorIdentityChanged:
		localDeviceRegistry.pendingPairingCode = ""
		localDeviceRegistry.pairingRetryPaused = true
		localDeviceRegistry.currentRegistrationState =
			RegistrationPairingNeeded
		localDeviceRegistry.nextRegistrationAttempt =
			time.Time{}

	default:
		/*
			Retry temporary reconnect failures up to three times while retaining
			the saved device identity.
		*/
		if persistedDeviceSettings.InstallationDeviceID != "" {
			localDeviceRegistry.consecutiveReconnectFailures++

			if localDeviceRegistry.consecutiveReconnectFailures >= 3 {
				localDeviceRegistry.pairingRetryPaused = true
				localDeviceRegistry.currentRegistrationState =
					RegistrationReconnectFailed
				localDeviceRegistry.nextRegistrationAttempt =
					time.Time{}
				localDeviceRegistry.lastRegistrationError =
					"Reconnecting failed — coordinator could not be reached"

				fmt.Println(
					"Device registration:",
					deviceRegistrationError,
				)
				return
			}

			localDeviceRegistry.currentRegistrationState =
				DeviceRegistrationReconnecting
		} else {
			localDeviceRegistry.currentRegistrationState =
				DeviceRegistrationInProgress
		}

		localDeviceRegistry.scheduleRetryLocked()
	}

	// Save and log the latest registration error for the frontend.
	localDeviceRegistry.lastRegistrationError =
		deviceRegistrationError.Error()

	fmt.Println(
		"Device registration:",
		deviceRegistrationError,
	)
}

// This coordinator error-classification helper was implemented by Rabindra Neupane.
//
// coordinatorErrorCode reports a stable recovery code from a typed coordinator error independent
// of the human-readable message text.
func coordinatorErrorCode(
	coordinatorHTTPError error,
) string {
	var classifiedCoordinatorError *coordinatorError

	if errors.As(
		coordinatorHTTPError,
		&classifiedCoordinatorError,
	) {
		return classifiedCoordinatorError.CoordinatorErrorCode
	}

	return ""
}

// This retry scheduler was implemented by Rabindra Neupane.
//
// scheduleRetryLocked applies exponential reconnect backoff with a small random
// jitter, beginning at five seconds and capping the delay at thirty seconds.
//
// The registry mutex is expected to already be held by the caller.
func (localDeviceRegistry *DeviceRegistry) scheduleRetryLocked() {
	// Begin retries at a minimum delay of five seconds.
	if localDeviceRegistry.registrationRetryDelay < 5*time.Second {
		localDeviceRegistry.registrationRetryDelay =
			5 * time.Second
	}

	/*
		Include up to two seconds of random jitter so several clients that lose the coordinator
		simultaneously do not all reconnect at exactly the same time.
	*/
	registrationRetryJitter :=
		time.Duration(0)

	if randomRetryDelay, randomDelayError :=
		cryptorand.Int(
			cryptorand.Reader,
			big.NewInt(2001),
		); randomDelayError == nil {

		registrationRetryJitter =
			time.Duration(
				randomRetryDelay.Int64(),
			) * time.Millisecond
	}

	localDeviceRegistry.nextRegistrationAttempt =
		time.Now().Add(
			localDeviceRegistry.registrationRetryDelay +
				registrationRetryJitter,
		)

	// Double the next retry delay while enforcing a thirty-second maximum.
	localDeviceRegistry.registrationRetryDelay *= 2

	if localDeviceRegistry.registrationRetryDelay >
		30*time.Second {
		localDeviceRegistry.registrationRetryDelay =
			30 * time.Second
	}
}

// This bootstrap registration request helper was implemented by Rabindra Neupane.
//
// bootstrapRegistryRequest sends the pairing request through a bootstrap TLS
// client configured with the expected coordinator CA fingerprint when available.
func (localDeviceRegistry *DeviceRegistry) bootstrapRegistryRequest(
	operationRequestContext context.Context,
	configuredCoordinatorAddress string,
	targetEndpointURL string,
	requestPayloadBytes interface{},
	trustedCAFingerprint string,
	pinnedCertOut **x509.Certificate,
	registryResponseTarget interface{},
) error {
	bootstrapHTTPClient :=
		bootstrapTLSHTTPClient(
			trustedCAFingerprint,
			5*time.Second,
			pinnedCertOut,
		)

	defer bootstrapHTTPClient.CloseIdleConnections()

	return localDeviceRegistry.executeCoordinatorRequest(
		operationRequestContext,
		bootstrapHTTPClient,
		configuredCoordinatorAddress,
		targetEndpointURL,
		requestPayloadBytes,
		registryResponseTarget,
	)
}

// This authenticated coordinator request helper was implemented by Rabindra Neupane.
//
// sendDeviceRegistryRequest transmits a request using the registry's normal mTLS-authenticated coordinator
// HTTP client after trust has already been established.
func (localDeviceRegistry *DeviceRegistry) sendDeviceRegistryRequest(
	operationRequestContext context.Context,
	configuredCoordinatorAddress string,
	targetEndpointURL string,
	requestPayloadBytes interface{},
	bootstrapResponseTarget interface{},
) error {
	return localDeviceRegistry.executeCoordinatorRequest(
		operationRequestContext,
		localDeviceRegistry.CoordinatorHTTPClient(),
		configuredCoordinatorAddress,
		targetEndpointURL,
		requestPayloadBytes,
		bootstrapResponseTarget,
	)
}

// This coordinator request implementation was written by Rabindra Neupane.
//
// executeCoordinatorRequest signs the request and decodes a size-limited JSON
// response from the selected coordinator.
func (localDeviceRegistry *DeviceRegistry) executeCoordinatorRequest(
	operationRequestContext context.Context,
	activeHTTPClient *http.Client,
	configuredCoordinatorAddress string,
	targetEndpointURL string,
	requestPayloadBytes interface{},
	coordinatorResponseTarget interface{},
) error {
	requestHTTPMethod := http.MethodGet
	var requestBodyReader io.Reader
	var encodedRequestBody []byte

	/*
		Choose GET for an empty payload. Encode a supplied payload as
		JSON and changes the request to POST.
	*/
	if requestPayloadBytes != nil {
		rawInputBytes, jsonEncodingError := json.Marshal(requestPayloadBytes)
		if jsonEncodingError != nil {
			return jsonEncodingError
		}

		encodedRequestBody = rawInputBytes
		requestBodyReader =
			bytes.NewReader(
				encodedRequestBody,
			)

		requestHTTPMethod = http.MethodPost
	}

	outgoingHTTPRequest, currentOperationError :=
		http.NewRequestWithContext(
			operationRequestContext,
			requestHTTPMethod,
			"https://"+
				configuredCoordinatorAddress+
				targetEndpointURL,
			requestBodyReader,
		)

	if currentOperationError != nil {
		return currentOperationError
	}

	outgoingHTTPRequest.Header.Set(
		"Content-Type",
		"application/json",
	)

	/*
		Read the current device identity and registration key, then sign the
		request before it is transmitted to the coordinator.
	*/
	localDeviceRegistry.registryStateMutex.Lock()
	localDeviceIdentifier := localDeviceRegistry.currentDeviceSettings.InstallationDeviceID
	deviceRegistrationKey := localDeviceRegistry.currentDeviceSettings.DeviceRegistrationKey
	localDeviceRegistry.registryStateMutex.Unlock()

	if currentOperationError := signCoordinatorRequest(
		outgoingHTTPRequest,
		encodedRequestBody,
		localDeviceIdentifier,
		deviceRegistrationKey,
	); currentOperationError != nil {
		return currentOperationError
	}

	receivedHTTPResponse, currentOperationError := activeHTTPClient.Do(outgoingHTTPRequest)
	if currentOperationError != nil {
		/*
			Preserve coordinatorError values created by the transport/TLS layer.
			Other transport errors are reported as coordinator availability
			failures.
		*/
		var coordinatorRequestError *coordinatorError

		if errors.As(
			currentOperationError,
			&coordinatorRequestError,
		) {
			return coordinatorRequestError
		}

		return fmt.Errorf(
			"coordinator unavailable: %w",
			currentOperationError,
		)
	}

	defer receivedHTTPResponse.Body.Close()

	/*
		Error responses are bounded to 4 KiB. Structured coordinator errors
		retain their machine-readable recovery code when possible.
	*/
	if receivedHTTPResponse.StatusCode != http.StatusOK {
		responseErrorBytes, _ :=
			io.ReadAll(
				io.LimitReader(
					receivedHTTPResponse.Body,
					4096,
				),
			)

		var coordinatorRequestError coordinatorError

		if json.Unmarshal(
			responseErrorBytes,
			&coordinatorRequestError,
		) == nil &&
			coordinatorRequestError.CoordinatorErrorCode != "" {

			coordinatorRequestError.ResponseStatusCode =
				receivedHTTPResponse.StatusCode

			return &coordinatorRequestError
		}

		return fmt.Errorf(
			"coordinator returned %s: %s",
			receivedHTTPResponse.Status,
			strings.TrimSpace(
				string(responseErrorBytes),
			),
		)
	}

	/*
		Cap a successful response at 1 MiB before JSON decoding so
		a malformed or unexpected response cannot grow memory usage without bound.
	*/
	peerResponseBytes, currentOperationError :=
		io.ReadAll(
			io.LimitReader(
				receivedHTTPResponse.Body,
				(1<<20)+1,
			),
		)

	if currentOperationError != nil {
		return currentOperationError
	}

	if len(peerResponseBytes) > 1<<20 {
		return fmt.Errorf(
			"coordinator response is too large",
		)
	}

	return json.Unmarshal(
		peerResponseBytes,
		coordinatorResponseTarget,
	)
}
