// Author: Rabindra Neupane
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

// Rabindra Neupane
// run keeps this device registered while FileSync is running.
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

// Rabindra Neupane
// sendHeartbeat registers this device or updates its online status.
func (registry *DeviceRegistry) sendHeartbeat() {
	// Read a consistent settings snapshot without holding the lock during network work.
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
	// Wait for the current backoff period before another network attempt.
	if nextAttempt.After(time.Now()) {
		return
	}

	// Limit registration work so an offline coordinator cannot block the service.
	requestContext, cancelRequest := context.WithTimeout(registry.serviceContext, 5*time.Second)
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

		// Register locally in coordinator mode or contact the remote coordinator.
		if deviceSettings.Coordinator {
			// Register the coordinator directly in its local database.
			registeredDevice, registrationError = registry.acceptRegistration(
				requestContext,
				registration,
				localIP,
				false,
			)
		} else {
			// Choose registration for a new client or an explicit re-pairing attempt.
			requestPath := "/devices/register"
			if registration.DeviceID != "" && pendingPairingCode == "" && registry.hasValidMTLSClientCert() {
				requestPath = "/devices/heartbeat"
				registration.RegistrationKey = ""
				registration.PairingCode = ""
			}
			if requestPath == "/devices/register" || registry.needsPeerCertRenewal() {
				csrPEMText, csrBuildError := registry.buildCSR(registration.DeviceID, localIP)
				if csrBuildError != nil {
					registrationError = csrBuildError
				} else {
					registration.CSRPEM = csrPEMText
				}
			}

			if registrationError == nil {
				if requestPath == "/devices/register" {
					pinnedFingerprint := ""
					if pendingPairingCode == "" {
						pinnedFingerprint = deviceSettings.CAFingerprint
					}
					registrationError = registry.bootstrapRegistryRequest(
						requestContext,
						deviceSettings.CoordinatorAddress,
						"/devices/register",
						registration,
						pinnedFingerprint,
						&handshakeCA,
						&registeredDevice,
					)
				} else {
					registrationError = registry.registryRequest(
						requestContext,
						deviceSettings.CoordinatorAddress,
						requestPath,
						registration,
						&registeredDevice,
					)
					// Fall back to full pairing registration if the client holds a fresh pairing code.
					if registrationError != nil && pendingPairingCode != "" {
						registration.RegistrationKey = deviceSettings.RegistrationKey
						registration.PairingCode = pendingPairingCode
						if csrPEMText, csrBuildError := registry.buildCSR(registration.DeviceID, localIP); csrBuildError == nil {
							registration.CSRPEM = csrPEMText
						}
						registrationError = registry.bootstrapRegistryRequest(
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

	// Lock before applying the response to shared registry state.
	registry.mutex.Lock()
	defer registry.mutex.Unlock()

	// Ignore an old response if the user changed the settings meanwhile.
	if settingsGeneration != registry.generation {
		return
	}

	// Save the public local address even when registration fails.
	registry.localAddress = net.JoinHostPort(localIP, strconv.Itoa(registry.port))
	// Validate that successful registration returned a stable device ID.
	if registrationError == nil && registeredDevice.DeviceID == "" {
		registrationError = fmt.Errorf("coordinator returned an empty device ID")
	}
	// Require a stable coordinator identity and CA fingerprint on every remote response.
	if registrationError == nil && !deviceSettings.Coordinator {
		if registeredDevice.CoordinatorID == "" {
			registrationError = &coordinatorError{Code: coordinatorErrorIdentityChanged, Message: "coordinator did not provide a trusted identity", StatusCode: http.StatusUnauthorized}
		} else if deviceSettings.CoordinatorID != "" && registeredDevice.CoordinatorID != deviceSettings.CoordinatorID && pendingPairingCode == "" {
			registrationError = &coordinatorError{Code: coordinatorErrorIdentityChanged, Message: "coordinator identity changed; enter a new pairing code to trust it", StatusCode: http.StatusUnauthorized}
		} else if deviceSettings.CAFingerprint != "" && registeredDevice.CAFingerprint != "" && registeredDevice.CAFingerprint != deviceSettings.CAFingerprint && pendingPairingCode == "" {
			registrationError = &coordinatorError{Code: coordinatorErrorIdentityChanged, Message: "coordinator CA fingerprint changed; enter a new pairing code to trust it", StatusCode: http.StatusUnauthorized}
		}
	}
	if registrationError == nil && !deviceSettings.Coordinator && handshakeCA != nil {
		handshakeFingerprint := certFingerprintSHA256(handshakeCA)
		if registeredDevice.CAFingerprint != "" && handshakeFingerprint != registeredDevice.CAFingerprint {
			registrationError = &coordinatorError{Code: coordinatorErrorIdentityChanged, Message: "coordinator CA fingerprint does not match TLS handshake", StatusCode: http.StatusUnauthorized}
		}
	}
	if registrationError == nil && !deviceSettings.Coordinator && registeredDevice.PeerCertPEM != "" {
		expectedFingerprint := registeredDevice.CAFingerprint
		if expectedFingerprint == "" && handshakeCA != nil {
			expectedFingerprint = certFingerprintSHA256(handshakeCA)
		}
		if certificateApplyError := registry.applyClientCertificates(registeredDevice.CACertPEM, expectedFingerprint, registeredDevice.PeerCertPEM, registeredDevice.DeviceID); certificateApplyError != nil {
			registrationError = certificateApplyError
		}
	}
	if registrationError == nil {
		if registeredDevice.AuthorizedDeviceIDs != nil {
			nextAuthorized := make(map[string]bool, len(registeredDevice.AuthorizedDeviceIDs))
			// Build a fresh authorization set from the latest heartbeat response.
			for _, deviceID := range registeredDevice.AuthorizedDeviceIDs {
				nextAuthorized[deviceID] = true
			}
			registry.authorizedDevices = nextAuthorized
		}
		if registeredDevice.RevokedDeviceIDs != nil {
			nextRevoked := make(map[string]bool, len(registeredDevice.RevokedDeviceIDs))
			// Update the revoked set and remove those peers from the authorization set.
			for _, deviceID := range registeredDevice.RevokedDeviceIDs {
				nextRevoked[deviceID] = true
				delete(registry.authorizedDevices, deviceID)
			}
			registry.revokedDevices = nextRevoked
		}
	}

	// Save newly assigned device and coordinator identities across application restarts.
	if registrationError == nil && (registeredDevice.DeviceID != registry.settings.DeviceID ||
		(registeredDevice.CoordinatorID != "" && registeredDevice.CoordinatorID != registry.settings.CoordinatorID) ||
		(registeredDevice.CAFingerprint != "" && registeredDevice.CAFingerprint != registry.settings.CAFingerprint)) {
		// Copy the current settings before changing the persistent ID.
		updatedSettings := registry.settings
		updatedSettings.DeviceID = registeredDevice.DeviceID
		if registeredDevice.CoordinatorID != "" {
			updatedSettings.CoordinatorID = registeredDevice.CoordinatorID
		}
		if registeredDevice.CAFingerprint != "" {
			updatedSettings.CAFingerprint = registeredDevice.CAFingerprint
		}

		// Save the new identity before updating shared memory.
		settingsSavingError := registry.saveSettingsLocked(updatedSettings)
		// Keep the old identity when saving fails.
		if settingsSavingError != nil {
			registrationError = settingsSavingError
		} else {
			registry.settings = updatedSettings
		}
	}
	if registrationError == nil && deviceSettings.Coordinator {
		if coordinatorPKIError := registry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
			registrationError = coordinatorPKIError
		}
	}
	// Clear a submitted pairing code after the coordinator accepts registration.
	if registrationError == nil {
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = false
		registry.registered = true
		registry.registrationState = RegistrationRegistered
		registry.lastError = ""
		registry.pairingAttemptsRemaining = 5
		registry.pairingBlockedUntil = time.Time{}
		registry.retryDelay = 5 * time.Second
		registry.nextAttempt = time.Now().Add(5 * time.Second)
		return
	}

	// Mark this connection unavailable while preserving its saved identity for retries.
	registry.registered = false
	// Stop authentication failures until the user supplies a new pairing code.
	errorCode := coordinatorErrorCode(registrationError)
	var classifiedError *coordinatorError
	if errors.As(registrationError, &classifiedError) {
		// Update attempt details only when the coordinator evaluated a submitted code.
		if classifiedError.Code == coordinatorErrorPairingInvalid || classifiedError.Code == coordinatorErrorPairingBlocked {
			registry.pairingAttemptsRemaining = classifiedError.AttemptsRemaining
			if classifiedError.RetryAt != "" {
				registry.pairingBlockedUntil, _ = time.Parse(time.RFC3339, classifiedError.RetryAt)
			}
		}
	}
	// Keep automatic retries from resubmitting a rejected pairing code.
	switch errorCode {
	case coordinatorErrorPairingRequired, coordinatorErrorPairingInvalid, coordinatorErrorPairingBlocked:
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = true
		registry.registrationState = RegistrationPairingNeeded
		registry.nextAttempt = time.Time{}
	case coordinatorErrorDeviceRevoked:
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = true
		registry.registrationState = RegistrationRevoked
		registry.nextAttempt = time.Time{}
	case coordinatorErrorIdentityChanged:
		registry.pendingPairingCode = ""
		registry.pairingRetryPaused = true
		registry.registrationState = RegistrationPairingNeeded
		registry.nextAttempt = time.Time{}
	default:
		// Retry temporary failures while the persistent identity remains saved.
		if deviceSettings.DeviceID != "" {
			registry.registrationState = RegistrationReconnecting
		} else {
			registry.registrationState = RegistrationRegistering
		}
		registry.scheduleRetryLocked()
	}
	// Save and log the latest registration error for the frontend.
	registry.lastError = registrationError.Error()
	fmt.Println("Device registration:", registrationError)
}

// Rabindra Neupane
// coordinatorErrorCode returns a stable coordinator recovery code when available.
func coordinatorErrorCode(requestError error) string {
	// Read typed coordinator failures without depending on their displayed message.
	var classifiedError *coordinatorError
	if errors.As(requestError, &classifiedError) {
		return classifiedError.Code
	}
	return ""
}

// Rabindra Neupane
// scheduleRetryLocked increases temporary retry delays up to thirty seconds.
func (registry *DeviceRegistry) scheduleRetryLocked() {
	// Start at five seconds and add small jitter so clients do not retry together.
	if registry.retryDelay < 5*time.Second {
		registry.retryDelay = 5 * time.Second
	}
	retryJitter := time.Duration(0)
	if randomDelay, randomDelayError := cryptorand.Int(cryptorand.Reader, big.NewInt(2001)); randomDelayError == nil {
		retryJitter = time.Duration(randomDelay.Int64()) * time.Millisecond
	}
	registry.nextAttempt = time.Now().Add(registry.retryDelay + retryJitter)
	registry.retryDelay *= 2
	if registry.retryDelay > 30*time.Second {
		registry.retryDelay = 30 * time.Second
	}
}

// Rabindra Neupane
// bootstrapRegistryRequest sends a first-time pairing request while pinning the coordinator certificate.
func (registry *DeviceRegistry) bootstrapRegistryRequest(
	requestContext context.Context,
	coordinatorAddress string,
	requestPath string,
	requestData interface{},
	expectedFingerprint string,
	pinnedCertificateOut **x509.Certificate,
	result interface{},
) error {
	// Use a short-lived bootstrap TLS client before the peer receives its own certificate.
	bootstrapClient := bootstrapTLSHTTPClient(expectedFingerprint, 5*time.Second, pinnedCertificateOut)
	defer bootstrapClient.CloseIdleConnections()
	return registry.executeCoordinatorRequest(requestContext, bootstrapClient, coordinatorAddress, requestPath, requestData, result)
}

// Rabindra Neupane
// registryRequest sends a mutually authenticated HTTPS request to the coordinator.
func (registry *DeviceRegistry) registryRequest(
	requestContext context.Context,
	coordinatorAddress string,
	requestPath string,
	requestData interface{},
	result interface{},
) error {
	// Use the shared coordinator client when sending an authenticated request.
	return registry.executeCoordinatorRequest(requestContext, registry.CoordinatorHTTPClient(), coordinatorAddress, requestPath, requestData, result)
}

// Rabindra Neupane
// executeCoordinatorRequest signs, sends, and decodes one request to the coordinator.
func (registry *DeviceRegistry) executeCoordinatorRequest(
	requestContext context.Context,
	httpClient *http.Client,
	coordinatorAddress string,
	requestPath string,
	requestData interface{},
	result interface{},
) error {
	// Use GET for reads and switch to POST when request data is provided.
	requestMethod := http.MethodGet
	var requestBody io.Reader
	var encodedRequest []byte

	if requestData != nil {
		var requestEncodingError error
		encodedRequest, requestEncodingError = json.Marshal(requestData)
		if requestEncodingError != nil {
			return requestEncodingError
		}
		requestBody = bytes.NewReader(encodedRequest)
		requestMethod = http.MethodPost
	}

	httpRequest, coordinatorRequestCreationError := http.NewRequestWithContext(
		requestContext,
		requestMethod,
		"https://"+coordinatorAddress+requestPath,
		requestBody,
	)
	if coordinatorRequestCreationError != nil {
		return coordinatorRequestCreationError
	}
	httpRequest.Header.Set("Content-Type", "application/json")

	// Read our identity briefly without holding the lock across the network call.
	registry.mutex.Lock()
	deviceID := registry.settings.DeviceID
	registrationKey := registry.settings.RegistrationKey
	registry.mutex.Unlock()
	if requestSigningError := signCoordinatorRequest(httpRequest, encodedRequest, deviceID, registrationKey); requestSigningError != nil {
		return requestSigningError
	}

	httpResponse, coordinatorRequestError := httpClient.Do(httpRequest)
	if coordinatorRequestError != nil {
		var classifiedError *coordinatorError
		if errors.As(coordinatorRequestError, &classifiedError) {
			return classifiedError
		}
		return fmt.Errorf("coordinator unavailable: %w", coordinatorRequestError)
	}
	defer httpResponse.Body.Close()

	// Return a structured coordinator error when the request is rejected.
	if httpResponse.StatusCode != http.StatusOK {
		responseDetails, _ := io.ReadAll(io.LimitReader(httpResponse.Body, 4096))
		var classifiedError coordinatorError
		if json.Unmarshal(responseDetails, &classifiedError) == nil && classifiedError.Code != "" {
			classifiedError.StatusCode = httpResponse.StatusCode
			return &classifiedError
		}
		return fmt.Errorf(
			"coordinator returned %s: %s",
			httpResponse.Status,
			strings.TrimSpace(string(responseDetails)),
		)
	}

	// Keep coordinator replies bounded to 1 MiB.
	responseData, coordinatorResponseReadingError := io.ReadAll(io.LimitReader(httpResponse.Body, (1<<20)+1))
	if coordinatorResponseReadingError != nil {
		return coordinatorResponseReadingError
	}
	if len(responseData) > 1<<20 {
		return fmt.Errorf("coordinator response is too large")
	}

	return json.Unmarshal(responseData, result)
}
