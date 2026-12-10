// Author: Rabindra Neupane
//
// The transport layer manages coordinator trust, peer certificates, and HTTPS clients. Pairing
// establishes the trust needed by subsequent mutually authenticated requests.

package network

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// Identify connections that are still establishing their initial trust.
	bootstrapServerName = "filesync-bootstrap.internal"
	// Give each device certificate a URI namespace for its identity.
	deviceURIPrefix = "urn:filesync:device:"
	// Assign the lifetime for the coordinator's certificate authority.
	coordinatorCertLifetime = 5 * 365 * 24 * time.Hour
	// Keep peer certificates short-lived so they renew regularly.
	peerCertLifetime = 24 * time.Hour
	// Renew the peer certificate before its expiration can interrupt a connection.
	peerCertRenewBefore = 12 * time.Hour
	// Record the coordinator's public certificate under a stable filename.
	caCertFileName = "ca-cert.pem"
	// Record the coordinator's private signing key separately from its certificate.
	caKeyFileName = "ca-key.pem"
	// Record the issued certificate alongside the peer's local configuration.
	peerCertFileName = "peer-cert.pem"
	// Record the peer's private key separately from its certificate.
	peerKeyFileName = "peer-key.pem"
	// Backup filenames so switching to Coordinator does not overwrite saved Client mTLS credentials.
	savedClientCACertFile   = "client-ca-cert.pem"
	savedClientPeerCertFile = "client-peer-cert.pem"
	// Keep the saved device settings filename consistent across restarts.
	deviceSettingsFileName = ".filesync-device.json"
)

// Rabindra Neupane
// defaultSecurityConfigDir reports the private FileSync folder inside the user's OS config
// directory.
func defaultSecurityConfigDir() (string, error) {
	// Locate the per-user directory before resolving FileSync's configuration path.
	baseConfigDirectory, userConfigError := os.UserConfigDir()
	if userConfigError != nil {
		return "", fmt.Errorf("resolve user config directory: %w", userConfigError)
	}

	applicationConfigDirectory := filepath.Join(baseConfigDirectory, "FileSync")
	if folderCreationError := os.MkdirAll(applicationConfigDirectory, 0700); folderCreationError != nil {
		return "", fmt.Errorf("create FileSync config directory: %w", folderCreationError)
	}

	_ = os.Chmod(applicationConfigDirectory, 0700)
	return applicationConfigDirectory, nil
}

// Rabindra Neupane
// writeProtectedFile saves a key or certificate safely using a temporary file and 0600
// permissions.
func writeProtectedFile(targetFilePath string, fileContentBytes []byte, encryptStoredSecret bool) error {
	// Set up the private configuration folder before staging the file.
	workspaceParentDirectory := filepath.Dir(targetFilePath)
	if folderCreationError := os.MkdirAll(workspaceParentDirectory, 0700); folderCreationError != nil {
		return folderCreationError
	}

	_ = os.Chmod(workspaceParentDirectory, 0700)

	// Private key material can additionally be protected by the operating system.
	completeFilePayload := fileContentBytes
	if encryptStoredSecret {
		var secretProtectError error
		completeFilePayload, secretProtectError = protectLocalSecret(fileContentBytes)
		if secretProtectError != nil {
			return secretProtectError
		}
	}

	/*
		Write through a temporary file so an interrupted write does not leave a
		partially written credential file at the final path.
	*/
	temporaryOutputFile, temporaryCreationError := os.CreateTemp(workspaceParentDirectory, ".filesync-sec-*.tmp")
	if temporaryCreationError != nil {
		return temporaryCreationError
	}

	// Register cleanup for the staging path so an early return discards the temporary output.
	defer os.Remove(temporaryOutputFile.Name())

	if filePermissionError := temporaryOutputFile.Chmod(0600); filePermissionError != nil {
		temporaryOutputFile.Close()
		return filePermissionError
	}

	// Surface a write failure before the caller treats this output as complete.
	if _, fileWriteError := temporaryOutputFile.Write(completeFilePayload); fileWriteError != nil {
		temporaryOutputFile.Close()
		return fileWriteError
	}

	// Check for a close error here because it can surface a failure completing the output.
	if fileCloseError := temporaryOutputFile.Close(); fileCloseError != nil {
		return fileCloseError
	}

	// Replace the final credential only after the temporary file was completed successfully.
	if fileRenameError := os.Rename(temporaryOutputFile.Name(), targetFilePath); fileRenameError != nil {
		return fileRenameError
	}

	_ = os.Chmod(targetFilePath, 0600)
	return nil
}

// Rabindra Neupane
// readProtectedFile loads a key or certificate file and decrypts it when encrypted at rest.
func readProtectedFile(targetFilePath string, decryptStoredSecret bool) ([]byte, error) {
	// Load the stored bytes before deciding whether they need decryption.
	storedSecretBytes, fileReadError := os.ReadFile(targetFilePath)
	if fileReadError != nil {
		return nil, fileReadError
	}

	if !decryptStoredSecret {
		return storedSecretBytes, nil
	}

	return unprotectLocalSecret(storedSecretBytes)
}

// randomCertSerial generates a random serial number for a certificate.
func randomCertSerial() (*big.Int, error) {
	// Assign the upper bound for a randomly generated 128-bit serial number.
	certificateSerialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	peerCertificateSerial, randomGenerationError := rand.Int(rand.Reader, certificateSerialLimit)
	if randomGenerationError != nil {
		return nil, randomGenerationError
	}

	// X.509 serial numbers must be positive.
	if peerCertificateSerial.Sign() <= 0 {
		peerCertificateSerial.SetInt64(1)
	}

	return peerCertificateSerial, nil
}

// certFingerprintSHA256 determines a certificate by the SHA-256 hash of its encoded bytes.
func certFingerprintSHA256(parsedX509Certificate *x509.Certificate) string {
	// Return an empty fingerprint when there is no certificate.
	if parsedX509Certificate == nil {
		return ""
	}

	certificateSHA256Digest := sha256.Sum256(parsedX509Certificate.Raw)
	return hex.EncodeToString(certificateSHA256Digest[:])
}

// encodeECPrivateKeyPEM translates an ECDSA private key into the PEM representation used by
// FileSync's protected credential files.
func encodeECPrivateKeyPEM(currentLookupKey *ecdsa.PrivateKey) ([]byte, error) {
	encodedCertificateDER, currentOperationError := x509.MarshalECPrivateKey(currentLookupKey)
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodedCertificateDER}), nil
}

// decodeECPrivateKeyPEM parses a stored EC private key and requires the P-256
// curve used by FileSync's certificate infrastructure.
func decodeECPrivateKeyPEM(rawInputBytes []byte) (*ecdsa.PrivateKey, error) {
	currentFileChunk, _ := pem.Decode(rawInputBytes)
	if currentFileChunk == nil || currentFileChunk.Type != "EC PRIVATE KEY" {
		return nil, fmt.Errorf("invalid EC private key PEM")
	}

	currentLookupKey, currentOperationError := x509.ParseECPrivateKey(currentFileChunk.Bytes)
	if currentOperationError != nil {
		return nil, currentOperationError
	}

	if currentLookupKey.Curve != elliptic.P256() {
		return nil, fmt.Errorf("expected ECDSA P-256 private key")
	}

	return currentLookupKey, nil
}

// encodeCertPEM translates DER-encoded certificate bytes into PEM format.
func encodeCertPEM(encodedCertificateDER []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: encodedCertificateDER})
}

// decodeCertPEM parses one PEM-encoded X.509 certificate.
func decodeCertPEM(rawInputBytes []byte) (*x509.Certificate, error) {
	currentFileChunk, _ := pem.Decode(rawInputBytes)
	if currentFileChunk == nil || currentFileChunk.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("invalid certificate PEM")
	}

	return x509.ParseCertificate(currentFileChunk.Bytes)
}

// Rabindra Neupane
// ensureCoordinatorCA reads a valid Coordinator Root CA from disk or generates a new ECDSA P-256
// CA.
func ensureCoordinatorCA(securityConfigDirectory string) (*x509.Certificate, *ecdsa.PrivateKey, string, string, error) {
	certificateFilePath := filepath.Join(securityConfigDirectory, caCertFileName)
	privateKeyPath := filepath.Join(securityConfigDirectory, caKeyFileName)

	/*
		Reuse the existing coordinator CA when both certificate and private key
		can be loaded and the CA still has sufficient remaining lifetime.
	*/
	encodedCertificatePEM, certificateLoadError := readProtectedFile(certificateFilePath, false)
	encodedPrivateKeyPEM, privateKeyError := readProtectedFile(privateKeyPath, true)
	if certificateLoadError == nil && privateKeyError == nil {
		coordinatorCACertificate, parseCertErr := decodeCertPEM(encodedCertificatePEM)
		coordinatorCAPrivateKey, parseKeyErr := decodeECPrivateKeyPEM(encodedPrivateKeyPEM)
		if parseCertErr == nil && parseKeyErr == nil && coordinatorCACertificate.IsCA &&
			time.Now().Add(30*24*time.Hour).Before(coordinatorCACertificate.NotAfter) {
			return coordinatorCACertificate, coordinatorCAPrivateKey, string(encodedCertificatePEM), certFingerprintSHA256(coordinatorCACertificate), nil
		}
	}

	// No suitable saved CA exists, so generate a new coordinator signing key.
	coordinatorCAPrivateKey, currentOperationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if currentOperationError != nil {
		return nil, nil, "", "", fmt.Errorf("generate coordinator CA key: %w", currentOperationError)
	}

	certificateSerialNumber, currentOperationError := randomCertSerial()
	if currentOperationError != nil {
		return nil, nil, "", "", currentOperationError
	}

	// Assemble a self-signed root CA restricted to signing FileSync peer certificates.
	currentReferenceTime := time.Now()
	tlsCertificateTemplate := x509.Certificate{
		SerialNumber: certificateSerialNumber,
		Subject: pkix.Name{
			CommonName:   "FileSync Coordinator Root CA",
			Organization: []string{"FileSync"},
		},
		NotBefore:             currentReferenceTime.Add(-5 * time.Minute),
		NotAfter:              currentReferenceTime.Add(coordinatorCertLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}

	encodedCertificateDER, currentOperationError := x509.CreateCertificate(rand.Reader, &tlsCertificateTemplate, &tlsCertificateTemplate, &coordinatorCAPrivateKey.PublicKey, coordinatorCAPrivateKey)
	if currentOperationError != nil {
		return nil, nil, "", "", fmt.Errorf("create coordinator CA certificate: %w", currentOperationError)
	}

	coordinatorCACertificate, currentOperationError := x509.ParseCertificate(encodedCertificateDER)
	if currentOperationError != nil {
		return nil, nil, "", "", currentOperationError
	}

	encodedPrivateKey, currentOperationError := encodeECPrivateKeyPEM(coordinatorCAPrivateKey)
	if currentOperationError != nil {
		return nil, nil, "", "", currentOperationError
	}

	/*
		Save the private key using OS-backed protection where available while the public CA
		certificate can remain readable as normal certificate data.
	*/
	encodedPeerCertificate := encodeCertPEM(encodedCertificateDER)
	if currentOperationError := writeProtectedFile(privateKeyPath, encodedPrivateKey, true); currentOperationError != nil {
		return nil, nil, "", "", currentOperationError
	}

	if currentOperationError := writeProtectedFile(certificateFilePath, encodedPeerCertificate, false); currentOperationError != nil {
		return nil, nil, "", "", currentOperationError
	}

	return coordinatorCACertificate, coordinatorCAPrivateKey, string(encodedPeerCertificate), certFingerprintSHA256(coordinatorCACertificate), nil
}

// Rabindra Neupane
// ensurePeerKeyPair reads this device's ECDSA P-256 private key or creates a fresh one.
func ensurePeerKeyPair(applicationConfigDirectory string) (*ecdsa.PrivateKey, error) {
	// Look for an existing peer key before creating a replacement.
	peerKeyPath := filepath.Join(applicationConfigDirectory, peerKeyFileName)
	if storedKeyBytes, keyReadError := readProtectedFile(peerKeyPath, true); keyReadError == nil {
		if existingRegistrationKey, keyParseError := decodeECPrivateKeyPEM(storedKeyBytes); keyParseError == nil {
			return existingRegistrationKey, nil
		}
	}

	// Create a new key only when no valid existing peer key can be restored.
	peerPrivateKey, keyGenerationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenerationError != nil {
		return nil, fmt.Errorf("generate peer private key: %w", keyGenerationError)
	}

	encodedPrivateKeyPEM, keyEncodeError := encodeECPrivateKeyPEM(peerPrivateKey)
	if keyEncodeError != nil {
		return nil, keyEncodeError
	}

	if keyWriteError := writeProtectedFile(peerKeyPath, encodedPrivateKeyPEM, true); keyWriteError != nil {
		return nil, keyWriteError
	}

	return peerPrivateKey, nil
}

// appendUniqueIP adds an IP address only when it is valid and new to the list.
func appendUniqueIP(certificateIPAddresses []net.IP, candidatePeerIP net.IP) []net.IP {
	// Skip empty addresses and keep each IP only once.
	if candidatePeerIP == nil {
		return certificateIPAddresses
	}

	for _, existingPeerIP := range certificateIPAddresses {
		if existingPeerIP.Equal(candidatePeerIP) {
			return certificateIPAddresses
		}
	}

	return append(certificateIPAddresses, candidatePeerIP)
}

// Rabindra Neupane
// createPeerCSR assembles a certificate signing request carrying this device's ID and local IP.
func createPeerCSR(peerPrivateKey *ecdsa.PrivateKey, registeredDeviceID, registeredDeviceName, localDeviceIP string) ([]byte, error) {
	// Use the assigned device ID when it is available.
	certificateCommonName := registeredDeviceID
	if certificateCommonName == "" {
		certificateCommonName = "pending-device"
	}

	// Include the current LAN address together with loopback addresses.
	var certificateIPAddresses []net.IP
	if parsedPeerIP := net.ParseIP(strings.TrimSpace(localDeviceIP)); parsedPeerIP != nil {
		certificateIPAddresses = appendUniqueIP(certificateIPAddresses, parsedPeerIP)
	}

	certificateIPAddresses = appendUniqueIP(certificateIPAddresses, net.ParseIP("127.0.0.1"))
	certificateIPAddresses = appendUniqueIP(certificateIPAddresses, net.ParseIP("::1"))

	// Include a safe device name as a DNS SAN when one is available.
	certificateDNSNames := []string{"localhost"}
	if trimmedDeviceName := strings.TrimSpace(registeredDeviceName); trimmedDeviceName != "" && !strings.ContainsAny(trimmedDeviceName, " \t\r\n/\\") {
		certificateDNSNames = append(certificateDNSNames, trimmedDeviceName)
	}

	/*
		Once the coordinator has assigned a device ID, embed that identity in a
		dedicated URI SAN as well as the certificate common name.
	*/
	var deviceURIs []*url.URL
	if registeredDeviceID != "" {
		if parsedDeviceURI, uriParseError := url.Parse(deviceURIPrefix + registeredDeviceID); uriParseError == nil {
			deviceURIs = []*url.URL{parsedDeviceURI}
		}
	}

	certificateRequestTemplate := x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   certificateCommonName,
			Organization: []string{"FileSync Peer"},
		},
		DNSNames:    certificateDNSNames,
		IPAddresses: certificateIPAddresses,
		URIs:        deviceURIs,
	}

	certificateRequestDER, csrCreationError := x509.CreateCertificateRequest(rand.Reader, &certificateRequestTemplate, peerPrivateKey)
	if csrCreationError != nil {
		return nil, csrCreationError
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: certificateRequestDER}), nil
}

// Rabindra Neupane
// signPeerCSR examines a peer's CSR and signs a short-lived peer certificate for its assigned ID.
func signPeerCSR(coordinatorRootCertificate *x509.Certificate, caPrivateKey *ecdsa.PrivateKey, certificateRequestPEM []byte, assignedDeviceID, remotePeerIP, remotePeerName string) (string, *x509.Certificate, error) {
	// Inspect for the signing credentials before issuing a peer certificate.
	if coordinatorRootCertificate == nil || caPrivateKey == nil {
		return "", nil, fmt.Errorf("coordinator CA is unavailable")
	}

	if !isHexToken(assignedDeviceID, 16) {
		return "", nil, fmt.Errorf("invalid assigned device ID for peer certificate")
	}

	// Decode the submitted CSR and verify that the requester actually signed it.
	certificateRequestBlock, _ := pem.Decode(certificateRequestPEM)
	if certificateRequestBlock == nil || certificateRequestBlock.Type != "CERTIFICATE REQUEST" {
		return "", nil, fmt.Errorf("invalid certificate signing request")
	}

	peerCertificateRequest, csrParseError := x509.ParseCertificateRequest(certificateRequestBlock.Bytes)
	if csrParseError != nil {
		return "", nil, fmt.Errorf("parse CSR: %w", csrParseError)
	}

	if invalidSignatureError := peerCertificateRequest.CheckSignature(); invalidSignatureError != nil {
		return "", nil, fmt.Errorf("invalid CSR signature: %w", invalidSignatureError)
	}

	// FileSync peer certificates require ECDSA P-256 keys.
	peerPublicKey, isECDSAPrivateKey := peerCertificateRequest.PublicKey.(*ecdsa.PublicKey)
	if !isECDSAPrivateKey || peerPublicKey.Curve != elliptic.P256() {
		return "", nil, fmt.Errorf("CSR must use an ECDSA P-256 key")
	}

	peerCertificateSerial, certificateSerialError := randomCertSerial()
	if certificateSerialError != nil {
		return "", nil, certificateSerialError
	}

	// Bind the issued certificate to the peer's known address and localhost.
	var certificateIPAddresses []net.IP
	if parsedPeerIP := net.ParseIP(strings.TrimSpace(remotePeerIP)); parsedPeerIP != nil {
		certificateIPAddresses = appendUniqueIP(certificateIPAddresses, parsedPeerIP)
	}

	certificateIPAddresses = appendUniqueIP(certificateIPAddresses, net.ParseIP("127.0.0.1"))
	certificateIPAddresses = appendUniqueIP(certificateIPAddresses, net.ParseIP("::1"))

	certificateDNSNames := []string{"localhost"}
	if trimmedDeviceName := strings.TrimSpace(remotePeerName); trimmedDeviceName != "" && !strings.ContainsAny(trimmedDeviceName, " \t\r\n/\\") {
		certificateDNSNames = append(certificateDNSNames, trimmedDeviceName)
	}

	// The URI SAN provides the stable FileSync device identity used during mTLS authentication.
	deviceCertificateURI, uriParseError := url.Parse(deviceURIPrefix + assignedDeviceID)
	if uriParseError != nil {
		return "", nil, uriParseError
	}

	/*
		Peer certificates are deliberately short-lived and can act as both TLS
		server and client certificates because FileSync peers communicate in both
		directions.
	*/
	currentClockTime := time.Now()
	peerCertificateTemplate := x509.Certificate{
		SerialNumber: peerCertificateSerial,
		Subject: pkix.Name{
			CommonName:   assignedDeviceID,
			Organization: []string{"FileSync Peer"},
		},
		NotBefore:             currentClockTime.Add(-5 * time.Minute),
		NotAfter:              currentClockTime.Add(peerCertLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              certificateDNSNames,
		IPAddresses:           certificateIPAddresses,
		URIs:                  []*url.URL{deviceCertificateURI},
	}

	// Sign the peer public key with the coordinator CA so other devices can verify its certificate
	// against the trusted issuer.
	encodedCertificateDER, certificateSigningError := x509.CreateCertificate(rand.Reader, &peerCertificateTemplate, coordinatorRootCertificate, peerPublicKey, caPrivateKey)
	if certificateSigningError != nil {
		return "", nil, fmt.Errorf("sign peer certificate: %w", certificateSigningError)
	}

	peerLeafCertificate, certParseError := x509.ParseCertificate(encodedCertificateDER)
	if certParseError != nil {
		return "", nil, certParseError
	}

	return string(encodeCertPEM(encodedCertificateDER)), peerLeafCertificate, nil
}

// isHexToken examines the length and lowercase hexadecimal format of a token.
func isHexToken(currentInputValue string, expectedChunkBytes int) bool {
	// Decode the token and check its length and lowercase form.
	decodedPayloadBytes, jsonDecodingError := hex.DecodeString(currentInputValue)
	return jsonDecodingError == nil && len(decodedPayloadBytes) == expectedChunkBytes && currentInputValue == strings.ToLower(currentInputValue)
}

// deviceIDFromPeerCert loads the device ID when the certificate names agree.
func deviceIDFromPeerCert(parsedX509Certificate *x509.Certificate) (string, bool) {
	// Return no device ID when there is no peer certificate.
	if parsedX509Certificate == nil {
		return "", false
	}

	/*
		Require both the certificate common name and FileSync URI SAN to identify
		the same valid device ID before accepting the certificate identity.
	*/
	certificateCommonName := parsedX509Certificate.Subject.CommonName
	if !isHexToken(certificateCommonName, 16) {
		return "", false
	}

	expectedCertificateURI := deviceURIPrefix + certificateCommonName
	for _, peerCertificateURI := range parsedX509Certificate.URIs {
		if peerCertificateURI != nil && peerCertificateURI.String() == expectedCertificateURI {
			return certificateCommonName, true
		}
	}

	return "", false
}

// Rabindra Neupane
// VerifiedPeerDeviceID loads the device ID from a verified mTLS client certificate.
func VerifiedPeerDeviceID(incomingHTTPRequest *http.Request) (string, bool) {
	// Read the device ID only from a certificate already verified by TLS.
	if incomingHTTPRequest == nil || incomingHTTPRequest.TLS == nil || len(incomingHTTPRequest.TLS.VerifiedChains) == 0 || len(incomingHTTPRequest.TLS.VerifiedChains[0]) == 0 {
		return "", false
	}

	return deviceIDFromPeerCert(incomingHTTPRequest.TLS.VerifiedChains[0][0])
}

// generateBootstrapTLSCert sets up the temporary certificate used during pairing.
func generateBootstrapTLSCert() (tls.Certificate, error) {
	// Create a new ECDSA key for the temporary pairing certificate.
	peerPrivateKey, keyGenerationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenerationError != nil {
		return tls.Certificate{}, keyGenerationError
	}

	peerCertificateSerial, certificateSerialError := randomCertSerial()
	if certificateSerialError != nil {
		return tls.Certificate{}, certificateSerialError
	}

	// Make the temporary certificate usable on localhost and the current LAN address.
	certificateIPAddresses := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if localDeviceIP, ipLookupError := GetLocalIP(); ipLookupError == nil {
		certificateIPAddresses = appendUniqueIP(certificateIPAddresses, net.ParseIP(localDeviceIP))
	}

	/*
		The bootstrap certificate exists only to establish initial TLS during
		pairing. It is not the long-term peer identity certificate.
	*/
	currentClockTime := time.Now()
	bootstrapCertificateTemplate := x509.Certificate{
		SerialNumber:          peerCertificateSerial,
		Subject:               pkix.Name{CommonName: "FileSync Unpaired Bootstrap"},
		NotBefore:             currentClockTime.Add(-5 * time.Minute),
		NotAfter:              currentClockTime.Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           certificateIPAddresses,
	}

	encodedCertificateDER, certCreationError := x509.CreateCertificate(rand.Reader, &bootstrapCertificateTemplate, &bootstrapCertificateTemplate, &peerPrivateKey.PublicKey, peerPrivateKey)
	if certCreationError != nil {
		return tls.Certificate{}, certCreationError
	}

	peerLeafCertificate, certParseError := x509.ParseCertificate(encodedCertificateDER)
	if certParseError != nil {
		return tls.Certificate{}, certParseError
	}

	return tls.Certificate{
		Certificate: [][]byte{encodedCertificateDER},
		PrivateKey:  peerPrivateKey,
		Leaf:        peerLeafCertificate,
	}, nil
}

// buildPeerTLSCert assembles the issued peer certificate and its private key.
func buildPeerTLSCert(encodedCertificatePEM string, coordinatorRootCertificate *x509.Certificate, peerPrivateKey *ecdsa.PrivateKey) (tls.Certificate, *x509.Certificate, error) {
	// Decode the issued certificate before building the TLS key pair.
	peerLeafCertificate, certParseError := decodeCertPEM([]byte(encodedCertificatePEM))
	if certParseError != nil {
		return tls.Certificate{}, nil, certParseError
	}

	if peerPrivateKey == nil {
		return tls.Certificate{}, nil, fmt.Errorf("peer private key is unavailable")
	}

	// Refuse a certificate that was issued for a different private key.
	peerPublicKey, isECDSAPrivateKey := peerLeafCertificate.PublicKey.(*ecdsa.PublicKey)
	if !isECDSAPrivateKey || !peerPublicKey.Equal(&peerPrivateKey.PublicKey) {
		return tls.Certificate{}, nil, fmt.Errorf("peer certificate does not match local private key")
	}

	// Include the coordinator CA after the leaf certificate when available.
	peerCertificateChain := [][]byte{peerLeafCertificate.Raw}
	if coordinatorRootCertificate != nil {
		peerCertificateChain = append(peerCertificateChain, coordinatorRootCertificate.Raw)
	}

	return tls.Certificate{
		Certificate: peerCertificateChain,
		PrivateKey:  peerPrivateKey,
		Leaf:        peerLeafCertificate,
	}, peerLeafCertificate, nil
}

// verifyLeafMatchesCA examines the peer certificate against the known CA and time.
func verifyLeafMatchesCA(peerLeafCertificate, coordinatorRootCertificate *x509.Certificate, certificateCheckTime time.Time) error {
	// Require both certificates before checking the peer against the coordinator CA.
	if peerLeafCertificate == nil || coordinatorRootCertificate == nil {
		return errors.New("missing certificate or CA")
	}

	// Assemble a one-CA trust pool and let x509 verify the signature and validity period.
	coordinatorTrustPool := x509.NewCertPool()
	coordinatorTrustPool.AddCert(coordinatorRootCertificate)
	_, integrityVerificationError := peerLeafCertificate.Verify(x509.VerifyOptions{
		Roots:       coordinatorTrustPool,
		CurrentTime: certificateCheckTime,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})

	return integrityVerificationError
}

// parseCertPoolFromCert assembles a trust pool from the coordinator certificate.
func parseCertPoolFromCert(parsedX509Certificate *x509.Certificate) *x509.CertPool {
	// Return no trust pool when the coordinator certificate is unavailable.
	if parsedX509Certificate == nil {
		return nil
	}

	trustedCertificatePool := x509.NewCertPool()
	trustedCertificatePool.AddCert(parsedX509Certificate)
	return trustedCertificatePool
}

// Rabindra Neupane
// ServerTLSConfig requires verified mTLS certificates by default, while allowing bootstrap handshakes for /ping and pairing.
func (localDeviceRegistry *DeviceRegistry) ServerTLSConfig() *tls.Config {
	// Require client certificates by default and select the final TLS configuration per connection.
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		GetConfigForClient: func(tlsClientHello *tls.ClientHelloInfo) (*tls.Config, error) {
			return localDeviceRegistry.tlsConfigForClient(tlsClientHello), nil
		},
	}
}

// tlsConfigForClient chooses the TLS settings for the incoming connection.
func (localDeviceRegistry *DeviceRegistry) tlsConfigForClient(tlsClientHello *tls.ClientHelloInfo) *tls.Config {
	// Use the requested server name to recognize a pairing connection.
	requestsBootstrapTLS := tlsClientHello != nil && tlsClientHello.ServerName == bootstrapServerName

	/*
		Without a registry, the server can still expose a bootstrap certificate,
		but normal connections continue requiring verified client certificates.
	*/
	if localDeviceRegistry == nil {
		bootstrapTLSCertificate, bootstrapCertificateError := generateBootstrapTLSCert()
		if bootstrapCertificateError != nil {
			return &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert}
		}

		if requestsBootstrapTLS {
			return &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{bootstrapTLSCertificate},
				ClientAuth:   tls.NoClientCert,
			}
		}

		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{bootstrapTLSCertificate},
			ClientAuth:   tls.RequireAndVerifyClientCert,
		}
	}

	// Snapshot the active trust pool and certificates under the TLS lock.
	localDeviceRegistry.registryTLSMutex.RLock()
	coordinatorTrustPool := localDeviceRegistry.coordinatorTrustPool
	activeTLSCertificate := localDeviceRegistry.peerTLSCert
	hasPeerCert := len(activeTLSCertificate.Certificate) > 0
	bootstrapTLSCertificate := localDeviceRegistry.bootstrapTLSCertificate
	localDeviceRegistry.registryTLSMutex.RUnlock()

	// Use the temporary certificate until a signed peer certificate exists.
	if !hasPeerCert {
		activeTLSCertificate = bootstrapTLSCertificate
	}

	/*
		Bootstrap connections deliberately do not require a client certificate,
		because an unpaired device does not have one yet.
	*/
	if requestsBootstrapTLS {
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{activeTLSCertificate},
			ClientAuth:   tls.NoClientCert,
		}
	}

	// Normal peer traffic requires a certificate signed by the trusted FileSync CA.
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{activeTLSCertificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    coordinatorTrustPool,
	}
}

// Rabindra Neupane
// initTLSState reads saved keys and certificates from configDir and builds pooled mTLS clients.
func (localDeviceRegistry *DeviceRegistry) initTLSState() error {
	// Load or generate this installation's persistent peer private key.
	peerPrivateKey, peerKeyError := ensurePeerKeyPair(localDeviceRegistry.securityConfigDirectory)
	if peerKeyError != nil {
		return peerKeyError
	}

	// Set up the temporary certificate used before a signed peer certificate is available.
	bootstrapTLSCertificate, bootstrapCertificateError := generateBootstrapTLSCert()
	if bootstrapCertificateError != nil {
		return bootstrapCertificateError
	}

	localDeviceRegistry.registryTLSMutex.Lock()
	localDeviceRegistry.localPeerPrivateKey = peerPrivateKey
	localDeviceRegistry.bootstrapTLSCertificate = bootstrapTLSCertificate
	localDeviceRegistry.registryTLSMutex.Unlock()

	// Load the saved Coordinator CA certificate if it matches our pinned fingerprint.
	if coordinatorCertificateBytes, caReadError := readProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, caCertFileName), false); caReadError == nil {
		if coordinatorRootCertificate, caParseError := decodeCertPEM(coordinatorCertificateBytes); caParseError == nil && coordinatorRootCertificate.IsCA {
			coordinatorCAFingerprint := certFingerprintSHA256(coordinatorRootCertificate)
			if localDeviceRegistry.currentDeviceSettings.CoordinatorCAFingerprint == "" || coordinatorCAFingerprint == localDeviceRegistry.currentDeviceSettings.CoordinatorCAFingerprint {
				localDeviceRegistry.registryTLSMutex.Lock()
				localDeviceRegistry.coordinatorCACertificate = coordinatorRootCertificate
				localDeviceRegistry.caCertPEM = string(coordinatorCertificateBytes)
				localDeviceRegistry.coordinatorCAFingerprint = coordinatorCAFingerprint
				localDeviceRegistry.coordinatorTrustPool = parseCertPoolFromCert(coordinatorRootCertificate)
				localDeviceRegistry.registryTLSMutex.Unlock()
			}
		}
	}

	/*
		Coordinator mode needs signing credentials. Client mode instead restores
		a previously issued peer certificate only when the CA, private key, and
		device identity still agree.
	*/
	if localDeviceRegistry.currentDeviceSettings.IsCoordinatorDevice {
		if coordinatorPKIError := localDeviceRegistry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
			return coordinatorPKIError
		}
	} else {
		// Load our saved peer certificate if it still matches our key and CA.
		localDeviceRegistry.registryTLSMutex.RLock()
		coordinatorRootCertificate := localDeviceRegistry.coordinatorCACertificate
		localDeviceRegistry.registryTLSMutex.RUnlock()
		if coordinatorRootCertificate != nil {
			if receivedPeerBytes, peerReadError := readProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, peerCertFileName), false); peerReadError == nil {
				if peerTLSCert, peerLeafCertificate, metadataBuildError := buildPeerTLSCert(string(receivedPeerBytes), coordinatorRootCertificate, peerPrivateKey); metadataBuildError == nil {
					if verifyLeafMatchesCA(peerLeafCertificate, coordinatorRootCertificate, time.Now()) == nil {
						if certDeviceID, hasDeviceID := deviceIDFromPeerCert(peerLeafCertificate); hasDeviceID && (localDeviceRegistry.currentDeviceSettings.InstallationDeviceID == "" || certDeviceID == localDeviceRegistry.currentDeviceSettings.InstallationDeviceID) {
							localDeviceRegistry.registryTLSMutex.Lock()
							localDeviceRegistry.localPeerTLSCertificate = peerLeafCertificate
							localDeviceRegistry.peerTLSCert = peerTLSCert
							localDeviceRegistry.registryTLSMutex.Unlock()
						}
					}
				}
			}
		}
	}

	// Assemble reusable HTTP clients from the credentials that were successfully restored.
	localDeviceRegistry.rebuildHTTPClients()
	return nil
}

// ensureCoordinatorPKILocked reads or creates coordinator credentials under the registry lock.
func (localDeviceRegistry *DeviceRegistry) ensureCoordinatorPKILocked() error {
	// Load the coordinator credentials before updating the registry's TLS state.
	coordinatorRootCertificate, caPrivateKey, coordinatorCertificatePEM, coordinatorCAFingerprint, caLoadError := ensureCoordinatorCA(localDeviceRegistry.securityConfigDirectory)
	if caLoadError != nil {
		return caLoadError
	}

	localDeviceRegistry.registryTLSMutex.Lock()
	localDeviceRegistry.coordinatorCACertificate = coordinatorRootCertificate
	localDeviceRegistry.coordinatorCAPrivateKey = caPrivateKey
	localDeviceRegistry.caCertPEM = coordinatorCertificatePEM
	localDeviceRegistry.coordinatorCAFingerprint = coordinatorCAFingerprint
	localDeviceRegistry.coordinatorTrustPool = parseCertPoolFromCert(coordinatorRootCertificate)
	peerPrivateKey := localDeviceRegistry.localPeerPrivateKey
	existingPeerCert := localDeviceRegistry.localPeerTLSCertificate
	localDeviceRegistry.registryTLSMutex.Unlock()

	/*
		The coordinator also participates as a normal FileSync peer, so once it
		has a device ID it needs its own CA-signed peer certificate.
	*/
	registeredDeviceID := localDeviceRegistry.currentDeviceSettings.InstallationDeviceID
	localDeviceIP, _ := GetLocalIP()
	if registeredDeviceID != "" && peerPrivateKey != nil {
		needsCertificateIssue := existingPeerCert == nil || time.Now().Add(peerCertRenewBefore).After(existingPeerCert.NotAfter)
		if !needsCertificateIssue {
			if certDeviceID, hasDeviceID := deviceIDFromPeerCert(existingPeerCert); !hasDeviceID || certDeviceID != registeredDeviceID {
				needsCertificateIssue = true
			}
		}

		// Issue or renew the coordinator's peer certificate when necessary.
		if needsCertificateIssue {
			certificateRequestPEM, csrCreateError := createPeerCSR(peerPrivateKey, registeredDeviceID, localDeviceRegistry.localDeviceName, localDeviceIP)
			if csrCreateError != nil {
				return csrCreateError
			}

			peerCertPEM, peerLeafCertificate, csrSignError := signPeerCSR(coordinatorRootCertificate, caPrivateKey, certificateRequestPEM, registeredDeviceID, localDeviceIP, localDeviceRegistry.localDeviceName)
			if csrSignError != nil {
				return csrSignError
			}

			if certWriteError := writeProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, peerCertFileName), []byte(peerCertPEM), false); certWriteError != nil {
				return certWriteError
			}

			peerTLSCert, _, certBuildError := buildPeerTLSCert(peerCertPEM, coordinatorRootCertificate, peerPrivateKey)
			if certBuildError != nil {
				return certBuildError
			}

			localDeviceRegistry.registryTLSMutex.Lock()
			localDeviceRegistry.localPeerTLSCertificate = peerLeafCertificate
			localDeviceRegistry.peerTLSCert = peerTLSCert
			localDeviceRegistry.registryTLSMutex.Unlock()
		}
	}

	// Any credential change requires fresh HTTP transports using the new TLS state.
	localDeviceRegistry.rebuildHTTPClients()
	return nil
}

// clearPeerTLSMaterial removes cached peer credentials when trust is cleared.
func (localDeviceRegistry *DeviceRegistry) clearPeerTLSMaterial() {
	// Remove the stored certificates before clearing their in-memory copies.
	_ = os.Remove(filepath.Join(localDeviceRegistry.securityConfigDirectory, caCertFileName))
	_ = os.Remove(filepath.Join(localDeviceRegistry.securityConfigDirectory, peerCertFileName))
	localDeviceRegistry.registryTLSMutex.Lock()
	localDeviceRegistry.coordinatorCACertificate = nil
	localDeviceRegistry.coordinatorCAPrivateKey = nil
	localDeviceRegistry.caCertPEM = ""
	localDeviceRegistry.coordinatorCAFingerprint = ""
	localDeviceRegistry.coordinatorTrustPool = nil
	localDeviceRegistry.localPeerTLSCertificate = nil
	localDeviceRegistry.peerTLSCert = tls.Certificate{}
	localDeviceRegistry.registryTLSMutex.Unlock()

	// Reconstruct clients so future connections no longer use the cleared credentials.
	localDeviceRegistry.rebuildHTTPClients()
}

// backupClientTLSMaterial copies active client mTLS certificates to separate backup files
// before Coordinator mode overwrites ca-cert.pem and peer-cert.pem.
func (localDeviceRegistry *DeviceRegistry) backupClientTLSMaterial() {
	if coordinatorCertificateBytes, currentOperationError := readProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, caCertFileName), false); currentOperationError == nil && len(coordinatorCertificateBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, savedClientCACertFile), coordinatorCertificateBytes, false)
	}

	if receivedPeerBytes, currentOperationError := readProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, peerCertFileName), false); currentOperationError == nil && len(receivedPeerBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, savedClientPeerCertFile), receivedPeerBytes, false)
	}
}

// restoreClientTLSMaterial restores backed-up client mTLS certificates into memory and active files.
func (localDeviceRegistry *DeviceRegistry) restoreClientTLSMaterial(expectedDeviceID, expectedCAFingerprint string) bool {
	coordinatorCertificateBytes, coordinatorCAError := readProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, savedClientCACertFile), false)
	receivedPeerBytes, peerRequestError := readProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, savedClientPeerCertFile), false)
	if coordinatorCAError != nil || peerRequestError != nil {
		return false
	}

	// Reuse the normal certificate validation path before trusting the backup.
	if currentOperationError := localDeviceRegistry.applyClientCertificates(string(coordinatorCertificateBytes), expectedCAFingerprint, string(receivedPeerBytes), expectedDeviceID); currentOperationError != nil {
		return false
	}

	return true
}

// clearSavedClientTLSMaterial deletes backed-up client mTLS certificates when the user forgets registration.
func (localDeviceRegistry *DeviceRegistry) clearSavedClientTLSMaterial() {
	_ = os.Remove(filepath.Join(localDeviceRegistry.securityConfigDirectory, savedClientCACertFile))
	_ = os.Remove(filepath.Join(localDeviceRegistry.securityConfigDirectory, savedClientPeerCertFile))
}

// Rabindra Neupane
// applyClientCertificates confirms and saves a CA and signed peer certificate received from the
// coordinator.
func (localDeviceRegistry *DeviceRegistry) applyClientCertificates(caCertPEM, expectedCAFingerprint, peerCertPEM, assignedDeviceID string) error {
	// Inspect the received CA certificate before trusting it.
	coordinatorRootCertificate, caParseError := decodeCertPEM([]byte(caCertPEM))
	if caParseError != nil || !coordinatorRootCertificate.IsCA {
		return fmt.Errorf("invalid coordinator CA certificate")
	}

	// A pinned fingerprint prevents silently replacing the trusted coordinator CA.
	actualCAFingerprint := certFingerprintSHA256(coordinatorRootCertificate)
	if expectedCAFingerprint != "" && actualCAFingerprint != expectedCAFingerprint {
		return fmt.Errorf("coordinator CA fingerprint mismatch")
	}

	// The issued certificate must correspond to this installation's existing private key.
	localDeviceRegistry.registryTLSMutex.RLock()
	peerPrivateKey := localDeviceRegistry.localPeerPrivateKey
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if peerPrivateKey == nil {
		return fmt.Errorf("local peer private key unavailable")
	}

	peerTLSCert, peerLeafCertificate, certBuildError := buildPeerTLSCert(peerCertPEM, coordinatorRootCertificate, peerPrivateKey)
	if certBuildError != nil {
		return certBuildError
	}

	// Verify that the certificate was signed by the coordinator CA and is currently valid.
	if caVerifyError := verifyLeafMatchesCA(peerLeafCertificate, coordinatorRootCertificate, time.Now()); caVerifyError != nil {
		return fmt.Errorf("peer certificate does not verify against coordinator CA: %w", caVerifyError)
	}

	// The certificate identity must match the device ID assigned during registration.
	certDeviceID, hasDeviceID := deviceIDFromPeerCert(peerLeafCertificate)
	if !hasDeviceID || certDeviceID != assignedDeviceID {
		return fmt.Errorf("peer certificate device identity mismatch")
	}

	// Save only certificates that passed all trust, key, and identity checks.
	if caWriteError := writeProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, caCertFileName), []byte(caCertPEM), false); caWriteError != nil {
		return caWriteError
	}

	if peerWriteError := writeProtectedFile(filepath.Join(localDeviceRegistry.securityConfigDirectory, peerCertFileName), []byte(peerCertPEM), false); peerWriteError != nil {
		return peerWriteError
	}

	localDeviceRegistry.registryTLSMutex.Lock()
	localDeviceRegistry.coordinatorCACertificate = coordinatorRootCertificate
	localDeviceRegistry.caCertPEM = caCertPEM
	localDeviceRegistry.coordinatorCAFingerprint = actualCAFingerprint
	localDeviceRegistry.coordinatorTrustPool = parseCertPoolFromCert(coordinatorRootCertificate)
	localDeviceRegistry.localPeerTLSCertificate = peerLeafCertificate
	localDeviceRegistry.peerTLSCert = peerTLSCert
	localDeviceRegistry.registryTLSMutex.Unlock()

	// Refresh pooled clients so new connections immediately use the accepted certificate.
	localDeviceRegistry.rebuildHTTPClients()
	return nil
}

// needsPeerCertRenewal examines whether the current peer certificate is close to expiration.
func (localDeviceRegistry *DeviceRegistry) needsPeerCertRenewal() bool {
	// Skip renewal checks when no device registry is active.
	if localDeviceRegistry == nil {
		return false
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	peerLeafCertificate := localDeviceRegistry.localPeerTLSCertificate
	coordinatorRootCertificate := localDeviceRegistry.coordinatorCACertificate
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if peerLeafCertificate == nil || coordinatorRootCertificate == nil {
		return true
	}

	return time.Now().Add(peerCertRenewBefore).After(peerLeafCertificate.NotAfter)
}

// hasValidMTLSClientCert examines whether the client can present a current peer certificate.
func (localDeviceRegistry *DeviceRegistry) hasValidMTLSClientCert() bool {
	// Skip certificate checks when there is no registry.
	if localDeviceRegistry == nil {
		return false
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	peerLeafCertificate := localDeviceRegistry.localPeerTLSCertificate
	coordinatorRootCertificate := localDeviceRegistry.coordinatorCACertificate
	hasTLSCert := len(localDeviceRegistry.peerTLSCert.Certificate) > 0
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if !hasTLSCert || peerLeafCertificate == nil || coordinatorRootCertificate == nil {
		return false
	}

	// Verify the current leaf against the trusted coordinator CA before reporting it usable.
	return verifyLeafMatchesCA(peerLeafCertificate, coordinatorRootCertificate, time.Now()) == nil
}

// buildPeerCertificateRequest sets up the certificate request for this device.
func (localDeviceRegistry *DeviceRegistry) buildPeerCertificateRequest(registeredDeviceID, localDeviceIP string) (string, error) {
	// Read the peer key under the TLS lock before signing the request.
	localDeviceRegistry.registryTLSMutex.RLock()
	peerPrivateKey := localDeviceRegistry.localPeerPrivateKey
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if peerPrivateKey == nil {
		return "", fmt.Errorf("peer private key is unavailable")
	}

	certificateRequestPEM, csrCreationError := createPeerCSR(peerPrivateKey, registeredDeviceID, localDeviceRegistry.localDeviceName, localDeviceIP)
	if csrCreationError != nil {
		return "", csrCreationError
	}

	return string(certificateRequestPEM), nil
}

// Rabindra Neupane
// ClientTLSConfig assembles the client TLS configuration using our peer certificate and
// Coordinator Root CA.
func (localDeviceRegistry *DeviceRegistry) ClientTLSConfig() *tls.Config {
	// Use the basic TLS settings when there are no shared credentials.
	if localDeviceRegistry == nil {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	coordinatorTrustPool := localDeviceRegistry.coordinatorTrustPool
	activeTLSCertificate := localDeviceRegistry.peerTLSCert
	localDeviceRegistry.registryTLSMutex.RUnlock()

	// Present the issued peer certificate only when one is currently available.
	var clientTLSCertificates []tls.Certificate
	if len(activeTLSCertificate.Certificate) > 0 {
		clientTLSCertificates = []tls.Certificate{activeTLSCertificate}
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      coordinatorTrustPool,
		Certificates: clientTLSCertificates,
	}
}

// newMTLSHTTPClient prepares a reusable client for authenticated peer requests.
func (localDeviceRegistry *DeviceRegistry) newMTLSHTTPClient(requestTimeoutDuration time.Duration, maxIdlePerHost int) *http.Client {
	// Keep authenticated connections available for reuse between requests.
	peerHTTPTransport := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: maxIdlePerHost,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     localDeviceRegistry.ClientTLSConfig(),
	}

	return &http.Client{
		Transport: peerHTTPTransport,
		Timeout:   requestTimeoutDuration,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// rebuildHTTPClients refreshes the shared HTTP clients after credentials change.
func (localDeviceRegistry *DeviceRegistry) rebuildHTTPClients() {
	// Skip rebuilding clients when there is no registry to own them.
	if localDeviceRegistry == nil {
		return
	}

	// Use separate timeout and pooling settings for transfer, coordinator, and chunk traffic.
	peerTransferClient := localDeviceRegistry.newMTLSHTTPClient(2*time.Minute, 16)
	coordinatorRequestClient := localDeviceRegistry.newMTLSHTTPClient(5*time.Second, 8)
	chunkRetrievalClient := localDeviceRegistry.newMTLSHTTPClient(10*time.Second, 8)

	// Swap the clients under the TLS lock before closing old idle connections.
	localDeviceRegistry.registryTLSMutex.Lock()
	previousTransferClient := localDeviceRegistry.peerTransferHTTPClient
	previousCoordClient := localDeviceRegistry.coordinatorRequestClient
	previousChunkClient := localDeviceRegistry.chunkRetrievalClient
	localDeviceRegistry.peerTransferHTTPClient = peerTransferClient
	localDeviceRegistry.coordinatorRequestClient = coordinatorRequestClient
	localDeviceRegistry.chunkRetrievalClient = chunkRetrievalClient
	localDeviceRegistry.registryTLSMutex.Unlock()

	if previousTransferClient != nil {
		previousTransferClient.CloseIdleConnections()
	}

	if previousCoordClient != nil {
		previousCoordClient.CloseIdleConnections()
	}

	if previousChunkClient != nil {
		previousChunkClient.CloseIdleConnections()
	}
}

// Rabindra Neupane
// TransferHTTPClient reports the pooled mTLS HTTP client for file and chunk transfers.
func (localDeviceRegistry *DeviceRegistry) TransferHTTPClient() *http.Client {
	// Fall back to the default client when no registry is active.
	if localDeviceRegistry == nil {
		return transferHTTPClient
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	activeHTTPClient := localDeviceRegistry.peerTransferHTTPClient
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if activeHTTPClient == nil {
		return transferHTTPClient
	}

	return activeHTTPClient
}

// Rabindra Neupane
// ChunkRetrievalHTTPClient reports the pooled mTLS HTTP client for peer chunk downloads.
func (localDeviceRegistry *DeviceRegistry) ChunkRetrievalHTTPClient() *http.Client {
	// Use the default chunk client when no registry is active.
	if localDeviceRegistry == nil {
		return chunkRetrievalHTTPClient
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	activeHTTPClient := localDeviceRegistry.chunkRetrievalClient
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if activeHTTPClient == nil {
		return chunkRetrievalHTTPClient
	}

	return activeHTTPClient
}

// Rabindra Neupane
// CoordinatorHTTPClient reports the pooled mTLS HTTP client for coordinator calls.
func (localDeviceRegistry *DeviceRegistry) CoordinatorHTTPClient() *http.Client {
	// Use the default coordinator client when no registry is active.
	if localDeviceRegistry == nil {
		return coordinatorHTTPClient
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	activeHTTPClient := localDeviceRegistry.coordinatorRequestClient
	localDeviceRegistry.registryTLSMutex.RUnlock()
	if activeHTTPClient == nil {
		return coordinatorHTTPClient
	}

	return activeHTTPClient
}

// Rabindra Neupane
// bootstrapTLSHTTPClient assembles a short-lived TLS client for pairing and ping checks while
// pinning the CA fingerprint.
func bootstrapTLSHTTPClient(expectedCAFingerprint string, requestTimeoutDuration time.Duration, pinnedCertificateOut **x509.Certificate) *http.Client {
	/*
		Bootstrap TLS cannot use the normal CA trust pool yet because pairing is
		the process that establishes that trust. Instead, the handshake is
		verified manually and can be pinned to a previously known CA fingerprint.
	*/
	// Set the temporary TLS options used while pairing establishes trust.
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS12,
				ServerName:         bootstrapServerName,
				InsecureSkipVerify: true, // Bind the coordinator CA fingerprint below during the pairing handshake.
				VerifyPeerCertificate: func(rawCertificateChain [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCertificateChain) == 0 {
						return fmt.Errorf("peer presented no TLS certificate")
					}

					// Decode every certificate supplied by the bootstrap server.
					decodedCertificateChain := make([]*x509.Certificate, 0, len(rawCertificateChain))
					for _, rawPayloadBytes := range rawCertificateChain {
						decodedX509Certificate, valueParsingError := x509.ParseCertificate(rawPayloadBytes)
						if valueParsingError != nil {
							return fmt.Errorf("parse peer certificate: %w", valueParsingError)
						}
						decodedCertificateChain = append(decodedCertificateChain, decodedX509Certificate)
					}

					// Refuse an expired or not-yet-valid bootstrap leaf certificate.
					peerLeafCertificate := decodedCertificateChain[0]
					currentClockTime := time.Now()
					if currentClockTime.Before(peerLeafCertificate.NotBefore) || currentClockTime.After(peerLeafCertificate.NotAfter) {
						return fmt.Errorf("peer certificate is outside validity period")
					}

					/*
						Locate the CA included in the presented chain. During the earliest
						bootstrap case the leaf may itself be the self-signed certificate.
					*/
					var trustedRootCA *x509.Certificate
					for _, candidateRootCertificate := range decodedCertificateChain {
						if candidateRootCertificate.IsCA {
							trustedRootCA = candidateRootCertificate
							break
						}
					}

					if trustedRootCA == nil && peerLeafCertificate.IsCA {
						trustedRootCA = peerLeafCertificate
					}

					/*
						A pinned coordinator must present a CA certificate so its
						fingerprint can be compared. An unpinned first pairing can
						continue without a CA only because the user-supplied pairing
						code is establishing the initial trust relationship.
					*/
					if trustedRootCA == nil {
						if expectedCAFingerprint != "" {
							return fmt.Errorf("coordinator did not present CA certificate for fingerprint verification")
						}
						return nil
					}

					// Verify that the leaf actually chains to the presented CA.
					if chainVerifyError := verifyLeafMatchesCA(peerLeafCertificate, trustedRootCA, currentClockTime); chainVerifyError != nil {
						return fmt.Errorf("coordinator certificate chain invalid: %w", chainVerifyError)
					}

					// Refuse a changed CA unless the user explicitly re-pairs the device.
					actualCAFingerprint := certFingerprintSHA256(trustedRootCA)
					if expectedCAFingerprint != "" && actualCAFingerprint != expectedCAFingerprint {
						return &coordinatorError{
							CoordinatorErrorCode:    coordinatorErrorIdentityChanged,
							CoordinatorErrorMessage: "coordinator CA fingerprint changed; enter a new pairing code to trust it",
							ResponseStatusCode:      http.StatusUnauthorized,
						}
					}

					// Return the observed CA so registration can compare it with coordinator metadata.
					if pinnedCertificateOut != nil {
						*pinnedCertificateOut = trustedRootCA
					}

					return nil
				},
			},
		},
		Timeout: requestTimeoutDuration,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Rabindra Neupane
// authenticatePeerMTLS confirms the client certificate and checks that the device has not been
// revoked.
func authenticatePeerMTLS(localDeviceRegistry *DeviceRegistry, incomingHTTPRequest *http.Request, expectedDeviceID string) (string, error) {
	// Refuse peer authentication when the registry cannot check the device.
	if localDeviceRegistry == nil {
		return "", fmt.Errorf("device registry unavailable")
	}

	// Pull out the device identity only from the certificate chain already verified by TLS.
	certificateDeviceID, isCertificateValid := VerifiedPeerDeviceID(incomingHTTPRequest)
	if !isCertificateValid {
		return "", fmt.Errorf("valid mutual TLS client certificate required")
	}

	// Some transfer operations additionally require one specific expected sender identity.
	if expectedDeviceID != "" && certificateDeviceID != expectedDeviceID {
		return "", fmt.Errorf("sender device identity does not match authenticated mTLS certificate")
	}

	// mTLS proves certificate identity; registry authorization determines whether that identity is still trusted.
	if !localDeviceRegistry.IsDeviceAuthorized(certificateDeviceID) {
		return "", fmt.Errorf("device %s is not authorized or has been revoked", certificateDeviceID)
	}

	return certificateDeviceID, nil
}

// Rabindra Neupane
// CoordinatorRootCAFingerprint reports the SHA-256 fingerprint of the trusted Coordinator Root CA.
func (localDeviceRegistry *DeviceRegistry) CoordinatorRootCAFingerprint() string {
	// Return an empty fingerprint when no registry is active.
	if localDeviceRegistry == nil {
		return ""
	}

	localDeviceRegistry.registryTLSMutex.RLock()
	coordinatorCAFingerprint := localDeviceRegistry.coordinatorCAFingerprint
	localDeviceRegistry.registryTLSMutex.RUnlock()
	return coordinatorCAFingerprint
}
