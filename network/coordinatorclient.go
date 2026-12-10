// Author: Rabindra Neupane
//
// Coordinator client and registration lifecycle for FileSync.
// This file keeps devices registered with the coordinator, sends periodic
// heartbeats, manages pairing and reconnect attempts, verifies coordinator
// identity, and performs signed coordinator HTTP requests.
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
// run keeps this device registered while FileSync is running by sending an
// immediate heartbeat and then waiting for the next timer, settings update,
// or application shutdown.
func (registry *DeviceRegistry) run() {
	// Close the completion signal when the heartbeat loop stops.
	defer close(registry.doneSignal)

	// Send a heartbeat every five seconds.
	heartbeatTimer := time.NewTicker(5 * time.Second)
	defer heartbeatTimer.Stop()

	// Continue until the application cancels the registry service.
	for {
		// Send immediately, then wait for a timer, settings change, or shutdown.
		registry.sendHeartbeat()

		// Wait for shutdown, the next heartbeat, or a settings change.
		select {
		case <-registry.serviceContext.Done():
			return
		case <-heartbeatTimer.C:
		case <-registry.wakeSignal:
		}
	}
}

// This registration and heartbeat logic was implemented by Rabindra Neupane.
//
// sendHeartbeat either registers the device with its coordinator or updates
// an existing registration. It also handles certificate renewal, pairing,
// coordinator identity validation, retry scheduling, and authorization lists.
func (registry *DeviceRegistry) sendHeartbeat() {
	/*
		Read a consistent copy of the mutable registry state before beginning
		network work. The mutex is released immediately so a slow coordinator
		request does not block settings changes or other registry operations.
	*/
	registry.mutex.Lock()
	deviceSettings := registry.settings
	pendingPairingCode := registry.pendingPairingCode
	pairingRetryPaused := registry.pairingRetryPaused
	nextAttempt := registry.nextAttempt
	settingsGeneration := registry.generation
	registry.mutex.Unlock()

	// Stop when a client has no coordinator configured yet.
	if !deviceSettings.Coordinator && deviceSettings.CoordinatorAddress == "" {
		return
	}

	// Pause rejected pairing attempts until the user submits a new code.
	if !deviceSettings.Coordinator && pairingRetryPaused {
		return
	}

	// Wait for the current retry/backoff period before another network attempt.
	if nextAttempt.After(time.Now()) {
		return
	}

	/*
		Registration and heartbeat requests receive their own short timeout so
		an unavailable coordinator cannot block the background registry service.
	*/
	requestContext, cancelRequest := context.WithTimeout(
		registry.serviceContext,
		5*time.Second,
	)
	defer cancelRequest()

	localIP, registrationError := GetLocalIP()
	var registeredDevice registrationResponse
	var handshakeCA *x509.Certificate

	// Continue registration only when the local network address is available.
	if registrationError == nil {
		// Build the identity message sent to the coordinator.
		registration := registrationRequest{
			RegistrationKey: deviceSettings.RegistrationKey,
			DeviceID:        deviceSettings.DeviceID,
			Name:            registry.name,
			Port:            registry.port,
			PairingCode:     pendingPairingCode,
		}

		/*
			Coordinator-mode devices register directly through their local
			database. Normal clients contact the configured remote coordinator.
		*/
		if deviceSettings.Coordinator {
			registeredDevice, registrationError = registry.acceptRegistration(
				requestContext,
				registration,
				localIP,
				false,
			)
		} else {
			/*
				A device without a completed trusted registration uses the
				pairing endpoint. An already registered device with a valid mTLS
				certificate normally uses the lighter heartbeat endpoint.
			*/
			requestPath := "/devices/register"

			if registration.DeviceID != "" &&
				pendingPairingCode == "" &&
				registry.hasValidMTLSClientCert() {
				requestPath = "/devices/heartbeat"
				registration.RegistrationKey = ""
				registration.PairingCode = ""
			}

			/*
				Initial registration and certificate renewal require a CSR so
				the coordinator can issue or replace this device's peer certificate.
			*/
			if requestPath == "/devices/register" ||
				registry.needsPeerCertRenewal() {

				csrPEMText, csrBuildError :=
					registry.buildCSR(
						registration.DeviceID,
						localIP,
					)

				if csrBuildError != nil {
					registrationError = csrBuildError
				} else {
					registration.CSRPEM = csrPEMText
				}
			}

			if registrationError == nil {
				if requestPath == "/devices/register" {
					/*
						During normal re-registration the saved coordinator CA
						fingerprint is pinned. A fresh pairing code intentionally
						allows establishing a new trust relationship.
					*/
					pinnedFingerprint := ""

					if pendingPairingCode == "" {
						pinnedFingerprint =
							deviceSettings.CAFingerprint
					}

					registrationError =
						registry.bootstrapRegistryRequest(
							requestContext,
							deviceSettings.CoordinatorAddress,
							"/devices/register",
							registration,
							pinnedFingerprint,
							&handshakeCA,
							&registeredDevice,
						)
				} else {
					registrationError =
						registry.registryRequest(
							requestContext,
							deviceSettings.CoordinatorAddress,
							requestPath,
							registration,
							&registeredDevice,
						)

					/*
						If an mTLS heartbeat fails while a new pairing code is
						available, fall back to the full pairing workflow.
					*/
					if registrationError != nil &&
						pendingPairingCode != "" {

						registration.RegistrationKey =
							deviceSettings.RegistrationKey

						registration.PairingCode =
							pendingPairingCode

						if csrPEMText, csrBuildError :=
							registry.buildCSR(
								registration.DeviceID,
								localIP,
							); csrBuildError == nil {
							registration.CSRPEM = csrPEMText
						}

						registrationError =
							registry.bootstrapRegistryRequest(
								requestContext,
								deviceSettings.CoordinatorAddress,
								"/devices/register",
								registration,
								"",
								&handshakeCA,
								&registeredDevice,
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
	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	/*
		If settings changed while the request was in progress, discard the old
		response instead of applying it to a newer configuration.
	*/
	if settingsGeneration != registry.generation {
		return
	}

	// Save the public local address even when registration fails.
	registry.localAddress = net.JoinHostPort(
		localIP,
		strconv.Itoa(registry.port),
	)

	// Validate that successful registration returned a stable device ID.
	if registrationError == nil &&
		registeredDevice.DeviceID == "" {
		registrationError =
			fmt.Errorf(
				"coordinator returned an empty device ID",
			)
	}

	/*
		For remote coordinators, require the response to match the coordinator
		identity and CA fingerprint that the client already trusts.
	*/
	if registrationError == nil &&
		!deviceSettings.Coordinator {

		if registeredDevice.CoordinatorID == "" {
			registrationError = &coordinatorError{
				Code:       coordinatorErrorIdentityChanged,
				Message:    "coordinator did not provide a trusted identity",
				StatusCode: http.StatusUnauthorized,
			}

		} else if deviceSettings.CoordinatorID != "" &&
			registeredDevice.CoordinatorID != deviceSettings.CoordinatorID &&
			pendingPairingCode == "" {

			registrationError = &coordinatorError{
				Code:       coordinatorErrorIdentityChanged,
				Message:    "coordinator identity changed; enter a new pairing code to trust it",
				StatusCode: http.StatusUnauthorized,
			}

		} else if deviceSettings.CAFingerprint != "" &&
			registeredDevice.CAFingerprint != "" &&
			registeredDevice.CAFingerprint != deviceSettings.CAFingerprint &&
			pendingPairingCode == "" {

			registrationError = &coordinatorError{
				Code:       coordinatorErrorIdentityChanged,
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
	if registrationError == nil &&
		!deviceSettings.Coordinator &&
		handshakeCA != nil {

		handshakeFingerprint :=
			certFingerprintSHA256(handshakeCA)

		if registeredDevice.CAFingerprint != "" &&
			handshakeFingerprint != registeredDevice.CAFingerprint {

			registrationError = &coordinatorError{
				Code:       coordinatorErrorIdentityChanged,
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
	if registrationError == nil &&
		!deviceSettings.Coordinator &&
		registeredDevice.PeerCertPEM != "" {

		expectedFingerprint :=
			registeredDevice.CAFingerprint

		if expectedFingerprint == "" &&
			handshakeCA != nil {
			expectedFingerprint =
				certFingerprintSHA256(handshakeCA)
		}

		if certificateApplyError :=
			registry.applyClientCertificates(
				registeredDevice.CACertPEM,
				expectedFingerprint,
				registeredDevice.PeerCertPEM,
				registeredDevice.DeviceID,
			); certificateApplyError != nil {

			registrationError =
				certificateApplyError
		}
	}

	/*
		Refresh authorization and revocation information returned by the
		coordinator. Revoked devices are also removed from the allowed set.
	*/
	if registrationError == nil {
		if registeredDevice.AuthorizedDeviceIDs != nil {
			nextAuthorized :=
				make(
					map[string]bool,
					len(registeredDevice.AuthorizedDeviceIDs),
				)

			for _, deviceID := range registeredDevice.AuthorizedDeviceIDs {
				nextAuthorized[deviceID] = true
			}

			registry.authorizedDevices =
				nextAuthorized
		}

		if registeredDevice.RevokedDeviceIDs != nil {
			nextRevoked :=
				make(
					map[string]bool,
					len(registeredDevice.RevokedDeviceIDs),
				)

			for _, deviceID := range registeredDevice.RevokedDeviceIDs {

				nextRevoked[deviceID] = true

				delete(
					registry.authorizedDevices,
					deviceID,
				)
			}

			registry.revokedDevices =
				nextRevoked
		}
	}

	/*
		Persist newly assigned device/coordinator identity information so the
		same trusted relationship survives future application restarts.
	*/
	if registrationError == nil &&
		(registeredDevice.DeviceID != registry.settings.DeviceID ||
			(registeredDevice.CoordinatorID != "" &&
				registeredDevice.CoordinatorID != registry.settings.CoordinatorID) ||
			(registeredDevice.CAFingerprint != "" &&
				registeredDevice.CAFingerprint != registry.settings.CAFingerprint)) {

		updatedSettings := registry.settings

		updatedSettings.DeviceID =
			registeredDevice.DeviceID

		if registeredDevice.CoordinatorID != "" {
			updatedSettings.CoordinatorID =
				registeredDevice.CoordinatorID
		}

		if registeredDevice.CAFingerprint != "" {
			updatedSettings.CAFingerprint =
				registeredDevice.CAFingerprint
		}

		// Save the new identity before updating shared memory.
		settingsSavingError :=
			registry.saveSettingsLocked(
				updatedSettings,
			)

		// Keep the old identity when saving fails.
		if settingsSavingError != nil {
			registrationError =
				settingsSavingError
		} else {
			registry.settings =
				updatedSettings
		}
	}

	/*
		Coordinator-mode devices maintain the local PKI required to issue peer
		certificates to registered clients.
	*/
	if registrationError == nil &&
		deviceSettings.Coordinator {

		if coordinatorPKIError :=
			registry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {

			registrationError =
				coordinatorPKIError
		}
	}

	/*
		A successful heartbeat resets retry state, clears any consumed pairing
		code, and marks the device as fully registered.
	*/
	if registrationError == nil {
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = false
		registry.reconnectFailures = 0
		registry.registered = true
		registry.registrationState =
			RegistrationRegistered
		registry.lastError = ""
		registry.pairingAttemptsRemaining = 5
		registry.pairingBlockedUntil =
			time.Time{}
		registry.retryDelay =
			5 * time.Second
		registry.nextAttempt =
			time.Now().Add(5 * time.Second)

		return
	}

	/*
		Registration failed. Preserve the saved device identity, classify the
		failure, and decide whether FileSync should pause for user input or retry.
	*/
	registry.registered = false

	errorCode :=
		coordinatorErrorCode(
			registrationError,
		)

	var classifiedError *coordinatorError

	if errors.As(
		registrationError,
		&classifiedError,
	) {
		// Update attempt details only when the coordinator evaluated a submitted code.
		if classifiedError.Code ==
			coordinatorErrorPairingInvalid ||
			classifiedError.Code ==
				coordinatorErrorPairingBlocked {

			registry.pairingAttemptsRemaining =
				classifiedError.AttemptsRemaining

			if classifiedError.RetryAt != "" {
				registry.pairingBlockedUntil, _ =
					time.Parse(
						time.RFC3339,
						classifiedError.RetryAt,
					)
			}
		}
	}

	/*
		Authentication/trust failures require user intervention. Temporary
		connectivity failures instead use automatic retry with backoff.
	*/
	switch errorCode {
	case coordinatorErrorPairingRequired,
		coordinatorErrorPairingInvalid,
		coordinatorErrorPairingBlocked:

		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = true
		registry.registrationState =
			RegistrationPairingNeeded
		registry.nextAttempt =
			time.Time{}

	case coordinatorErrorDeviceRevoked:
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = true
		registry.registrationState =
			RegistrationRevoked
		registry.nextAttempt =
			time.Time{}

	case coordinatorErrorIdentityChanged:
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = true
		registry.registrationState =
			RegistrationPairingNeeded
		registry.nextAttempt =
			time.Time{}

	default:
		/*
			Retry temporary reconnect failures up to three times while retaining
			the saved device identity.
		*/
		if deviceSettings.DeviceID != "" {
			registry.reconnectFailures++

			if registry.reconnectFailures >= 3 {
				registry.pairingRetryPaused = true
				registry.registrationState =
					RegistrationReconnectFailed
				registry.nextAttempt =
					time.Time{}
				registry.lastError =
					"Reconnecting failed — coordinator could not be reached"

				fmt.Println(
					"Device registration:",
					registrationError,
				)
				return
			}

			registry.registrationState =
				RegistrationReconnecting
		} else {
			registry.registrationState =
				RegistrationRegistering
		}

		registry.scheduleRetryLocked()
	}

	// Save and log the latest registration error for the frontend.
	registry.lastError =
		registrationError.Error()

	fmt.Println(
		"Device registration:",
		registrationError,
	)
}

// This coordinator error-classification helper was implemented by Rabindra Neupane.
//
// coordinatorErrorCode returns a stable recovery code from a typed coordinator
// error without relying on the human-readable message text.
func coordinatorErrorCode(
	requestError error,
) string {
	var classifiedError *coordinatorError

	if errors.As(
		requestError,
		&classifiedError,
	) {
		return classifiedError.Code
	}

	return ""
}

// This retry scheduler was implemented by Rabindra Neupane.
//
// scheduleRetryLocked applies exponential reconnect backoff with a small random
// jitter, beginning at five seconds and capping the delay at thirty seconds.
//
// The registry mutex is expected to already be held by the caller.
func (registry *DeviceRegistry) scheduleRetryLocked() {
	// Start retries at a minimum delay of five seconds.
	if registry.retryDelay < 5*time.Second {
		registry.retryDelay =
			5 * time.Second
	}

	/*
		Add up to two seconds of random jitter so several clients that lose the
		coordinator simultaneously do not all reconnect at exactly the same time.
	*/
	retryJitter :=
		time.Duration(0)

	if randomDelay, randomDelayError :=
		cryptorand.Int(
			cryptorand.Reader,
			big.NewInt(2001),
		); randomDelayError == nil {

		retryJitter =
			time.Duration(
				randomDelay.Int64(),
			) * time.Millisecond
	}

	registry.nextAttempt =
		time.Now().Add(
			registry.retryDelay +
				retryJitter,
		)

	// Double the next retry delay while enforcing a thirty-second maximum.
	registry.retryDelay *= 2

	if registry.retryDelay >
		30*time.Second {
		registry.retryDelay =
			30 * time.Second
	}
}

// This bootstrap registration request helper was implemented by Rabindra Neupane.
//
// bootstrapRegistryRequest sends an initial pairing/registration request using
// a bootstrap TLS client that can pin the expected coordinator CA fingerprint.
func (registry *DeviceRegistry) bootstrapRegistryRequest(
	ctx context.Context,
	coordinatorAddr string,
	endpoint string,
	payload interface{},
	wantFingerprint string,
	pinnedCertOut **x509.Certificate,
	out interface{},
) error {
	bootstrapHTTP :=
		bootstrapTLSHTTPClient(
			wantFingerprint,
			5*time.Second,
			pinnedCertOut,
		)

	defer bootstrapHTTP.CloseIdleConnections()

	return registry.executeCoordinatorRequest(
		ctx,
		bootstrapHTTP,
		coordinatorAddr,
		endpoint,
		payload,
		out,
	)
}

// This authenticated coordinator request helper was implemented by Rabindra Neupane.
//
// registryRequest sends a request using the registry's normal mTLS-authenticated
// coordinator HTTP client after trust has already been established.
func (registry *DeviceRegistry) registryRequest(
	ctx context.Context,
	coordinatorAddr string,
	endpoint string,
	payload interface{},
	out interface{},
) error {
	return registry.executeCoordinatorRequest(
		ctx,
		registry.CoordinatorHTTPClient(),
		coordinatorAddr,
		endpoint,
		payload,
		out,
	)
}

// This coordinator request implementation was written by Rabindra Neupane.
//
// executeCoordinatorRequest prepares, signs, sends, and decodes a bounded JSON
// request to the configured coordinator.
func (registry *DeviceRegistry) executeCoordinatorRequest(
	ctx context.Context,
	client *http.Client,
	coordinatorAddr string,
	endpoint string,
	payload interface{},
	out interface{},
) error {
	method := http.MethodGet
	var bodyReader io.Reader
	var encodedBody []byte

	/*
		Requests without a payload use GET. Supplying a payload serializes it as
		JSON and changes the request to POST.
	*/
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}

		encodedBody = raw
		bodyReader =
			bytes.NewReader(
				encodedBody,
			)

		method = http.MethodPost
	}

	req, err :=
		http.NewRequestWithContext(
			ctx,
			method,
			"https://"+
				coordinatorAddr+
				endpoint,
			bodyReader,
		)

	if err != nil {
		return err
	}

	req.Header.Set(
		"Content-Type",
		"application/json",
	)

	/*
		Read the current device identity and registration key, then sign the
		request before it is transmitted to the coordinator.
	*/
	registry.mutex.Lock()
	devID := registry.settings.DeviceID
	regKey := registry.settings.RegistrationKey
	registry.mutex.Unlock()

	if err := signCoordinatorRequest(
		req,
		encodedBody,
		devID,
		regKey,
	); err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		/*
			Preserve coordinatorError values created by the transport/TLS layer.
			Other transport errors are reported as coordinator availability
			failures.
		*/
		var coordErr *coordinatorError

		if errors.As(
			err,
			&coordErr,
		) {
			return coordErr
		}

		return fmt.Errorf(
			"coordinator unavailable: %w",
			err,
		)
	}

	defer resp.Body.Close()

	/*
		Error responses are bounded to 4 KiB. Structured coordinator errors
		retain their machine-readable recovery code when possible.
	*/
	if resp.StatusCode != http.StatusOK {
		errBytes, _ :=
			io.ReadAll(
				io.LimitReader(
					resp.Body,
					4096,
				),
			)

		var coordErr coordinatorError

		if json.Unmarshal(
			errBytes,
			&coordErr,
		) == nil &&
			coordErr.Code != "" {

			coordErr.StatusCode =
				resp.StatusCode

			return &coordErr
		}

		return fmt.Errorf(
			"coordinator returned %s: %s",
			resp.Status,
			strings.TrimSpace(
				string(errBytes),
			),
		)
	}

	/*
		Coordinator success responses are limited to 1 MiB before decoding so
		a malformed or unexpected response cannot grow memory usage without bound.
	*/
	replyBytes, err :=
		io.ReadAll(
			io.LimitReader(
				resp.Body,
				(1<<20)+1,
			),
		)

	if err != nil {
		return err
	}

	if len(replyBytes) > 1<<20 {
		return fmt.Errorf(
			"coordinator response is too large",
		)
	}

	return json.Unmarshal(
		replyBytes,
		out,
	)
}
