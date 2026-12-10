// Author: Rabindra Neupane
//
// FileSync TLS, certificate, and mutual-authentication support.
//
// This file manages the coordinator certificate authority, peer key pairs,
// certificate signing requests, short-lived peer certificates, mTLS server
// and client configurations, bootstrap trust, certificate persistence,
// certificate renewal, and certificate-backed device authentication.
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
	// Set the lifetime for the coordinator's certificate authority.
	coordinatorCertLifetime = 5 * 365 * 24 * time.Hour
	// Keep peer certificates short-lived so they renew regularly.
	peerCertLifetime = 24 * time.Hour
	// Renew the peer certificate before its expiration can interrupt a connection.
	peerCertRenewBefore = 12 * time.Hour
	// Store the coordinator's public certificate under a stable filename.
	caCertFileName = "ca-cert.pem"
	// Store the coordinator's private signing key separately from its certificate.
	caKeyFileName = "ca-key.pem"
	// Store the issued certificate alongside the peer's local configuration.
	peerCertFileName = "peer-cert.pem"
	// Store the peer's private key separately from its certificate.
	peerKeyFileName = "peer-key.pem"
	// Backup filenames so switching to Coordinator does not overwrite saved Client mTLS credentials.
	savedClientCACertFile   = "client-ca-cert.pem"
	savedClientPeerCertFile = "client-peer-cert.pem"
	// Keep the saved device settings filename consistent across restarts.
	deviceSettingsFileName = ".filesync-device.json"
)

// Rabindra Neupane
// defaultSecurityConfigDir returns the private FileSync folder inside the user's OS config directory.
func defaultSecurityConfigDir() (string, error) {
	// Find the per-user directory before resolving FileSync's configuration path.
	baseConfigDirectory, userConfigError := os.UserConfigDir()
	if userConfigError != nil {
		return "", fmt.Errorf("resolve user config directory: %w", userConfigError)
	}

	configDirectory := filepath.Join(baseConfigDirectory, "FileSync")
	if folderCreationError := os.MkdirAll(configDirectory, 0700); folderCreationError != nil {
		return "", fmt.Errorf("create FileSync config directory: %w", folderCreationError)
	}

	_ = os.Chmod(configDirectory, 0700)
	return configDirectory, nil
}

// Rabindra Neupane
// writeProtectedFile writes a key or certificate safely using a temporary file and 0600 permissions.
func writeProtectedFile(filePath string, data []byte, encrypt bool) error {
	// Create the private configuration folder before staging the file.
	parentDirectory := filepath.Dir(filePath)
	if folderCreationError := os.MkdirAll(parentDirectory, 0700); folderCreationError != nil {
		return folderCreationError
	}

	_ = os.Chmod(parentDirectory, 0700)

	// Private key material can additionally be protected by the operating system.
	filePayload := data
	if encrypt {
		var secretProtectError error
		filePayload, secretProtectError = protectLocalSecret(data)
		if secretProtectError != nil {
			return secretProtectError
		}
	}

	/*
		Write through a temporary file so an interrupted write does not leave a
		partially written credential file at the final path.
	*/
	temporaryFile, temporaryCreationError := os.CreateTemp(parentDirectory, ".filesync-sec-*.tmp")
	if temporaryCreationError != nil {
		return temporaryCreationError
	}

	defer os.Remove(temporaryFile.Name())

	if permissionError := temporaryFile.Chmod(0600); permissionError != nil {
		temporaryFile.Close()
		return permissionError
	}

	if _, fileWriteError := temporaryFile.Write(filePayload); fileWriteError != nil {
		temporaryFile.Close()
		return fileWriteError
	}

	if fileCloseError := temporaryFile.Close(); fileCloseError != nil {
		return fileCloseError
	}

	// Replace the final credential only after the temporary file was completed successfully.
	if fileRenameError := os.Rename(temporaryFile.Name(), filePath); fileRenameError != nil {
		return fileRenameError
	}

	_ = os.Chmod(filePath, 0600)
	return nil
}

// Rabindra Neupane
// readProtectedFile reads a key or certificate file and decrypts it when encrypted at rest.
func readProtectedFile(filePath string, decrypt bool) ([]byte, error) {
	// Load the stored bytes before deciding whether they need decryption.
	storedBytes, fileReadError := os.ReadFile(filePath)
	if fileReadError != nil {
		return nil, fileReadError
	}

	if !decrypt {
		return storedBytes, nil
	}

	return unprotectLocalSecret(storedBytes)
}

// randomCertSerial generates a random serial number for a certificate.
func randomCertSerial() (*big.Int, error) {
	// Set the upper bound for a randomly generated 128-bit serial number.
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serialNumber, randomGenerationError := rand.Int(rand.Reader, serialLimit)
	if randomGenerationError != nil {
		return nil, randomGenerationError
	}

	// X.509 serial numbers must be positive.
	if serialNumber.Sign() <= 0 {
		serialNumber.SetInt64(1)
	}

	return serialNumber, nil
}

// certFingerprintSHA256 identifies a certificate by the SHA-256 hash of its encoded bytes.
func certFingerprintSHA256(certificate *x509.Certificate) string {
	// Return an empty fingerprint when there is no certificate.
	if certificate == nil {
		return ""
	}

	certificateHash := sha256.Sum256(certificate.Raw)
	return hex.EncodeToString(certificateHash[:])
}

// encodeECPrivateKeyPEM converts an ECDSA private key into the PEM representation
// used by FileSync's protected credential files.
func encodeECPrivateKeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// decodeECPrivateKeyPEM parses a stored EC private key and requires the P-256
// curve used by FileSync's certificate infrastructure.
func decodeECPrivateKeyPEM(raw []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "EC PRIVATE KEY" {
		return nil, fmt.Errorf("invalid EC private key PEM")
	}

	key, err := x509.ParseECPrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}

	if key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("expected ECDSA P-256 private key")
	}

	return key, nil
}

// encodeCertPEM converts DER-encoded certificate bytes into PEM format.
func encodeCertPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// decodeCertPEM parses one PEM-encoded X.509 certificate.
func decodeCertPEM(raw []byte) (*x509.Certificate, error) {
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("invalid certificate PEM")
	}

	return x509.ParseCertificate(blk.Bytes)
}

// Rabindra Neupane
// ensureCoordinatorCA loads a valid Coordinator Root CA from disk or generates a new ECDSA P-256 CA.
func ensureCoordinatorCA(configDir string) (*x509.Certificate, *ecdsa.PrivateKey, string, string, error) {
	certFile := filepath.Join(configDir, caCertFileName)
	keyFile := filepath.Join(configDir, caKeyFileName)

	/*
		Reuse the existing coordinator CA when both certificate and private key
		can be loaded and the CA still has sufficient remaining lifetime.
	*/
	certPEM, certErr := readProtectedFile(certFile, false)
	keyPEM, keyErr := readProtectedFile(keyFile, true)
	if certErr == nil && keyErr == nil {
		caCert, parseCertErr := decodeCertPEM(certPEM)
		caKey, parseKeyErr := decodeECPrivateKeyPEM(keyPEM)
		if parseCertErr == nil && parseKeyErr == nil && caCert.IsCA &&
			time.Now().Add(30*24*time.Hour).Before(caCert.NotAfter) {
			return caCert, caKey, string(certPEM), certFingerprintSHA256(caCert), nil
		}
	}

	// No suitable saved CA exists, so generate a new coordinator signing key.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, "", "", fmt.Errorf("generate coordinator CA key: %w", err)
	}

	serial, err := randomCertSerial()
	if err != nil {
		return nil, nil, "", "", err
	}

	// Build a self-signed root CA restricted to signing FileSync peer certificates.
	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "FileSync Coordinator Root CA",
			Organization: []string{"FileSync"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(coordinatorCertLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, "", "", fmt.Errorf("create coordinator CA certificate: %w", err)
	}

	caCert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, "", "", err
	}

	encodedKey, err := encodeECPrivateKeyPEM(caKey)
	if err != nil {
		return nil, nil, "", "", err
	}

	/*
		Persist the private key using OS-backed protection where available while
		the public CA certificate can remain readable as normal certificate data.
	*/
	encodedCert := encodeCertPEM(der)
	if err := writeProtectedFile(keyFile, encodedKey, true); err != nil {
		return nil, nil, "", "", err
	}

	if err := writeProtectedFile(certFile, encodedCert, false); err != nil {
		return nil, nil, "", "", err
	}

	return caCert, caKey, string(encodedCert), certFingerprintSHA256(caCert), nil
}

// Rabindra Neupane
// ensurePeerKeyPair loads this device's ECDSA P-256 private key or creates a fresh one.
func ensurePeerKeyPair(configDirectory string) (*ecdsa.PrivateKey, error) {
	// Look for an existing peer key before creating a replacement.
	peerKeyPath := filepath.Join(configDirectory, peerKeyFileName)
	if storedKeyBytes, keyReadError := readProtectedFile(peerKeyPath, true); keyReadError == nil {
		if existingKey, keyParseError := decodeECPrivateKeyPEM(storedKeyBytes); keyParseError == nil {
			return existingKey, nil
		}
	}

	// Generate a new key only when no valid existing peer key can be restored.
	privateKey, keyGenerationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenerationError != nil {
		return nil, fmt.Errorf("generate peer private key: %w", keyGenerationError)
	}

	keyPEM, keyEncodeError := encodeECPrivateKeyPEM(privateKey)
	if keyEncodeError != nil {
		return nil, keyEncodeError
	}

	if keyWriteError := writeProtectedFile(peerKeyPath, keyPEM, true); keyWriteError != nil {
		return nil, keyWriteError
	}

	return privateKey, nil
}

// appendUniqueIP adds an IP address only when it is valid and new to the list.
func appendUniqueIP(ipAddresses []net.IP, candidateIP net.IP) []net.IP {
	// Skip empty addresses and keep each IP only once.
	if candidateIP == nil {
		return ipAddresses
	}

	for _, existingIP := range ipAddresses {
		if existingIP.Equal(candidateIP) {
			return ipAddresses
		}
	}

	return append(ipAddresses, candidateIP)
}

// Rabindra Neupane
// createPeerCSR builds a certificate signing request carrying this device's ID and local IP.
func createPeerCSR(privateKey *ecdsa.PrivateKey, deviceID, deviceName, localIP string) ([]byte, error) {
	// Use the assigned device ID when it is available.
	commonName := deviceID
	if commonName == "" {
		commonName = "pending-device"
	}

	// Include the current LAN address together with loopback addresses.
	var ipAddresses []net.IP
	if parsedIP := net.ParseIP(strings.TrimSpace(localIP)); parsedIP != nil {
		ipAddresses = appendUniqueIP(ipAddresses, parsedIP)
	}

	ipAddresses = appendUniqueIP(ipAddresses, net.ParseIP("127.0.0.1"))
	ipAddresses = appendUniqueIP(ipAddresses, net.ParseIP("::1"))

	// Add a safe device name as a DNS SAN when one is available.
	dnsNames := []string{"localhost"}
	if trimmedName := strings.TrimSpace(deviceName); trimmedName != "" && !strings.ContainsAny(trimmedName, " \t\r\n/\\") {
		dnsNames = append(dnsNames, trimmedName)
	}

	/*
		Once the coordinator has assigned a device ID, embed that identity in a
		dedicated URI SAN as well as the certificate common name.
	*/
	var deviceURIs []*url.URL
	if deviceID != "" {
		if parsedURI, uriParseError := url.Parse(deviceURIPrefix + deviceID); uriParseError == nil {
			deviceURIs = []*url.URL{parsedURI}
		}
	}

	csrTemplate := x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"FileSync Peer"},
		},
		DNSNames:    dnsNames,
		IPAddresses: ipAddresses,
		URIs:        deviceURIs,
	}

	csrDER, csrCreationError := x509.CreateCertificateRequest(rand.Reader, &csrTemplate, privateKey)
	if csrCreationError != nil {
		return nil, csrCreationError
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}), nil
}

// Rabindra Neupane
// signPeerCSR checks a peer's CSR and signs a short-lived peer certificate for its assigned ID.
func signPeerCSR(caCertificate *x509.Certificate, caPrivateKey *ecdsa.PrivateKey, csrPEM []byte, assignedDeviceID, peerIP, peerName string) (string, *x509.Certificate, error) {
	// Check for the signing credentials before issuing a peer certificate.
	if caCertificate == nil || caPrivateKey == nil {
		return "", nil, fmt.Errorf("coordinator CA is unavailable")
	}

	if !isHexToken(assignedDeviceID, 16) {
		return "", nil, fmt.Errorf("invalid assigned device ID for peer certificate")
	}

	// Parse the submitted CSR and verify that the requester actually signed it.
	csrBlock, _ := pem.Decode(csrPEM)
	if csrBlock == nil || csrBlock.Type != "CERTIFICATE REQUEST" {
		return "", nil, fmt.Errorf("invalid certificate signing request")
	}

	csr, csrParseError := x509.ParseCertificateRequest(csrBlock.Bytes)
	if csrParseError != nil {
		return "", nil, fmt.Errorf("parse CSR: %w", csrParseError)
	}

	if signatureError := csr.CheckSignature(); signatureError != nil {
		return "", nil, fmt.Errorf("invalid CSR signature: %w", signatureError)
	}

	// FileSync peer certificates require ECDSA P-256 keys.
	publicKey, isECDSA := csr.PublicKey.(*ecdsa.PublicKey)
	if !isECDSA || publicKey.Curve != elliptic.P256() {
		return "", nil, fmt.Errorf("CSR must use an ECDSA P-256 key")
	}

	serialNumber, serialError := randomCertSerial()
	if serialError != nil {
		return "", nil, serialError
	}

	// Bind the issued certificate to the peer's known address and localhost.
	var ipAddresses []net.IP
	if parsedPeerIP := net.ParseIP(strings.TrimSpace(peerIP)); parsedPeerIP != nil {
		ipAddresses = appendUniqueIP(ipAddresses, parsedPeerIP)
	}

	ipAddresses = appendUniqueIP(ipAddresses, net.ParseIP("127.0.0.1"))
	ipAddresses = appendUniqueIP(ipAddresses, net.ParseIP("::1"))

	dnsNames := []string{"localhost"}
	if trimmedName := strings.TrimSpace(peerName); trimmedName != "" && !strings.ContainsAny(trimmedName, " \t\r\n/\\") {
		dnsNames = append(dnsNames, trimmedName)
	}

	// The URI SAN provides the stable FileSync device identity used during mTLS authentication.
	deviceURI, uriParseError := url.Parse(deviceURIPrefix + assignedDeviceID)
	if uriParseError != nil {
		return "", nil, uriParseError
	}

	/*
		Peer certificates are deliberately short-lived and can act as both TLS
		server and client certificates because FileSync peers communicate in both
		directions.
	*/
	currentTime := time.Now()
	peerTemplate := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			CommonName:   assignedDeviceID,
			Organization: []string{"FileSync Peer"},
		},
		NotBefore:             currentTime.Add(-5 * time.Minute),
		NotAfter:              currentTime.Add(peerCertLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddresses,
		URIs:                  []*url.URL{deviceURI},
	}

	certificateDER, signingError := x509.CreateCertificate(rand.Reader, &peerTemplate, caCertificate, publicKey, caPrivateKey)
	if signingError != nil {
		return "", nil, fmt.Errorf("sign peer certificate: %w", signingError)
	}

	leafCertificate, certParseError := x509.ParseCertificate(certificateDER)
	if certParseError != nil {
		return "", nil, certParseError
	}

	return string(encodeCertPEM(certificateDER)), leafCertificate, nil
}

// isHexToken checks the length and lowercase hexadecimal format of a token.
func isHexToken(value string, expectedBytes int) bool {
	// Decode the token and check its length and lowercase form.
	decodedBytes, decodeError := hex.DecodeString(value)
	return decodeError == nil && len(decodedBytes) == expectedBytes && value == strings.ToLower(value)
}

// deviceIDFromPeerCert reads the device ID when the certificate names agree.
func deviceIDFromPeerCert(certificate *x509.Certificate) (string, bool) {
	// Return no device ID when there is no peer certificate.
	if certificate == nil {
		return "", false
	}

	/*
		Require both the certificate common name and FileSync URI SAN to identify
		the same valid device ID before accepting the certificate identity.
	*/
	commonName := certificate.Subject.CommonName
	if !isHexToken(commonName, 16) {
		return "", false
	}

	expectedURI := deviceURIPrefix + commonName
	for _, certificateURI := range certificate.URIs {
		if certificateURI != nil && certificateURI.String() == expectedURI {
			return commonName, true
		}
	}

	return "", false
}

// Rabindra Neupane
// VerifiedPeerDeviceID reads the device ID from a verified mTLS client certificate.
func VerifiedPeerDeviceID(request *http.Request) (string, bool) {
	// Read the device ID only from a certificate already verified by TLS.
	if request == nil || request.TLS == nil || len(request.TLS.VerifiedChains) == 0 || len(request.TLS.VerifiedChains[0]) == 0 {
		return "", false
	}

	return deviceIDFromPeerCert(request.TLS.VerifiedChains[0][0])
}

// generateBootstrapTLSCert creates the temporary certificate used during pairing.
func generateBootstrapTLSCert() (tls.Certificate, error) {
	// Generate a new ECDSA key for the temporary pairing certificate.
	privateKey, keyGenerationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenerationError != nil {
		return tls.Certificate{}, keyGenerationError
	}

	serialNumber, serialError := randomCertSerial()
	if serialError != nil {
		return tls.Certificate{}, serialError
	}

	// Make the temporary certificate usable on localhost and the current LAN address.
	ipAddresses := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if localIP, ipLookupError := GetLocalIP(); ipLookupError == nil {
		ipAddresses = appendUniqueIP(ipAddresses, net.ParseIP(localIP))
	}

	/*
		The bootstrap certificate exists only to establish initial TLS during
		pairing. It is not the long-term peer identity certificate.
	*/
	currentTime := time.Now()
	bootstrapTemplate := x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               pkix.Name{CommonName: "FileSync Unpaired Bootstrap"},
		NotBefore:             currentTime.Add(-5 * time.Minute),
		NotAfter:              currentTime.Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           ipAddresses,
	}

	certificateDER, certCreationError := x509.CreateCertificate(rand.Reader, &bootstrapTemplate, &bootstrapTemplate, &privateKey.PublicKey, privateKey)
	if certCreationError != nil {
		return tls.Certificate{}, certCreationError
	}

	leafCertificate, certParseError := x509.ParseCertificate(certificateDER)
	if certParseError != nil {
		return tls.Certificate{}, certParseError
	}

	return tls.Certificate{
		Certificate: [][]byte{certificateDER},
		PrivateKey:  privateKey,
		Leaf:        leafCertificate,
	}, nil
}

// buildPeerTLSCert assembles the issued peer certificate and its private key.
func buildPeerTLSCert(certificatePEM string, caCertificate *x509.Certificate, privateKey *ecdsa.PrivateKey) (tls.Certificate, *x509.Certificate, error) {
	// Parse the issued certificate before building the TLS key pair.
	leafCertificate, certParseError := decodeCertPEM([]byte(certificatePEM))
	if certParseError != nil {
		return tls.Certificate{}, nil, certParseError
	}

	if privateKey == nil {
		return tls.Certificate{}, nil, fmt.Errorf("peer private key is unavailable")
	}

	// Refuse a certificate that was issued for a different private key.
	publicKey, isECDSA := leafCertificate.PublicKey.(*ecdsa.PublicKey)
	if !isECDSA || !publicKey.Equal(&privateKey.PublicKey) {
		return tls.Certificate{}, nil, fmt.Errorf("peer certificate does not match local private key")
	}

	// Include the coordinator CA after the leaf certificate when available.
	certificateChain := [][]byte{leafCertificate.Raw}
	if caCertificate != nil {
		certificateChain = append(certificateChain, caCertificate.Raw)
	}

	return tls.Certificate{
		Certificate: certificateChain,
		PrivateKey:  privateKey,
		Leaf:        leafCertificate,
	}, leafCertificate, nil
}

// verifyLeafMatchesCA checks the peer certificate against the known CA and time.
func verifyLeafMatchesCA(leafCertificate, caCertificate *x509.Certificate, checkTime time.Time) error {
	// Require both certificates before checking the peer against the coordinator CA.
	if leafCertificate == nil || caCertificate == nil {
		return errors.New("missing certificate or CA")
	}

	// Build a one-CA trust pool and let x509 verify the signature and validity period.
	caPool := x509.NewCertPool()
	caPool.AddCert(caCertificate)
	_, verificationError := leafCertificate.Verify(x509.VerifyOptions{
		Roots:       caPool,
		CurrentTime: checkTime,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})

	return verificationError
}

// parseCertPoolFromCert builds a trust pool from the coordinator certificate.
func parseCertPoolFromCert(certificate *x509.Certificate) *x509.CertPool {
	// Return no trust pool when the coordinator certificate is unavailable.
	if certificate == nil {
		return nil
	}

	certificatePool := x509.NewCertPool()
	certificatePool.AddCert(certificate)
	return certificatePool
}

// Rabindra Neupane
// ServerTLSConfig requires verified mTLS certificates by default, while allowing bootstrap handshakes for /ping and pairing.
func (registry *DeviceRegistry) ServerTLSConfig() *tls.Config {
	// Require client certificates by default and select the final TLS configuration per connection.
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		GetConfigForClient: func(clientHello *tls.ClientHelloInfo) (*tls.Config, error) {
			return registry.tlsConfigForClient(clientHello), nil
		},
	}
}

// tlsConfigForClient selects the TLS settings for the incoming connection.
func (registry *DeviceRegistry) tlsConfigForClient(clientHello *tls.ClientHelloInfo) *tls.Config {
	// Use the requested server name to recognize a pairing connection.
	wantsBootstrap := clientHello != nil && clientHello.ServerName == bootstrapServerName

	/*
		Without a registry, the server can still expose a bootstrap certificate,
		but normal connections continue requiring verified client certificates.
	*/
	if registry == nil {
		bootstrapCertificate, bootstrapError := generateBootstrapTLSCert()
		if bootstrapError != nil {
			return &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert}
		}

		if wantsBootstrap {
			return &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{bootstrapCertificate},
				ClientAuth:   tls.NoClientCert,
			}
		}

		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{bootstrapCertificate},
			ClientAuth:   tls.RequireAndVerifyClientCert,
		}
	}

	// Snapshot the active trust pool and certificates under the TLS lock.
	registry.tlsMutex.RLock()
	caPool := registry.caPool
	activeCert := registry.peerTLSCert
	hasPeerCert := len(activeCert.Certificate) > 0
	bootstrapCertificate := registry.bootstrapCert
	registry.tlsMutex.RUnlock()

	// Use the temporary certificate until a signed peer certificate exists.
	if !hasPeerCert {
		activeCert = bootstrapCertificate
	}

	/*
		Bootstrap connections deliberately do not require a client certificate,
		because an unpaired device does not have one yet.
	*/
	if wantsBootstrap {
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{activeCert},
			ClientAuth:   tls.NoClientCert,
		}
	}

	// Normal peer traffic requires a certificate signed by the trusted FileSync CA.
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{activeCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caPool,
	}
}

// Rabindra Neupane
// initTLSState loads saved keys and certificates from configDir and builds pooled mTLS clients.
func (registry *DeviceRegistry) initTLSState() error {
	// Load or generate this installation's persistent peer private key.
	peerPrivateKey, peerKeyError := ensurePeerKeyPair(registry.configDir)
	if peerKeyError != nil {
		return peerKeyError
	}

	// Create the temporary certificate used before a signed peer certificate is available.
	bootstrapCertificate, bootstrapError := generateBootstrapTLSCert()
	if bootstrapError != nil {
		return bootstrapError
	}

	registry.tlsMutex.Lock()
	registry.peerKey = peerPrivateKey
	registry.bootstrapCert = bootstrapCertificate
	registry.tlsMutex.Unlock()

	// Load the saved Coordinator CA certificate if it matches our pinned fingerprint.
	if caBytes, caReadError := readProtectedFile(filepath.Join(registry.configDir, caCertFileName), false); caReadError == nil {
		if caCertificate, caParseError := decodeCertPEM(caBytes); caParseError == nil && caCertificate.IsCA {
			caFingerprint := certFingerprintSHA256(caCertificate)
			if registry.settings.CAFingerprint == "" || caFingerprint == registry.settings.CAFingerprint {
				registry.tlsMutex.Lock()
				registry.caCert = caCertificate
				registry.caCertPEM = string(caBytes)
				registry.caFingerprint = caFingerprint
				registry.caPool = parseCertPoolFromCert(caCertificate)
				registry.tlsMutex.Unlock()
			}
		}
	}

	/*
		Coordinator mode needs signing credentials. Client mode instead restores
		a previously issued peer certificate only when the CA, private key, and
		device identity still agree.
	*/
	if registry.settings.Coordinator {
		if coordinatorPKIError := registry.ensureCoordinatorPKILocked(); coordinatorPKIError != nil {
			return coordinatorPKIError
		}
	} else {
		// Load our saved peer certificate if it still matches our key and CA.
		registry.tlsMutex.RLock()
		caCertificate := registry.caCert
		registry.tlsMutex.RUnlock()
		if caCertificate != nil {
			if peerBytes, peerReadError := readProtectedFile(filepath.Join(registry.configDir, peerCertFileName), false); peerReadError == nil {
				if peerTLSCert, leafCertificate, buildError := buildPeerTLSCert(string(peerBytes), caCertificate, peerPrivateKey); buildError == nil {
					if verifyLeafMatchesCA(leafCertificate, caCertificate, time.Now()) == nil {
						if certDeviceID, hasDeviceID := deviceIDFromPeerCert(leafCertificate); hasDeviceID && (registry.settings.DeviceID == "" || certDeviceID == registry.settings.DeviceID) {
							registry.tlsMutex.Lock()
							registry.peerCert = leafCertificate
							registry.peerTLSCert = peerTLSCert
							registry.tlsMutex.Unlock()
						}
					}
				}
			}
		}
	}

	// Build reusable HTTP clients from the credentials that were successfully restored.
	registry.rebuildHTTPClients()
	return nil
}

// ensureCoordinatorPKILocked loads or creates coordinator credentials under the registry lock.
func (registry *DeviceRegistry) ensureCoordinatorPKILocked() error {
	// Load the coordinator credentials before updating the registry's TLS state.
	caCertificate, caPrivateKey, caPEM, caFingerprint, caLoadError := ensureCoordinatorCA(registry.configDir)
	if caLoadError != nil {
		return caLoadError
	}

	registry.tlsMutex.Lock()
	registry.caCert = caCertificate
	registry.caKey = caPrivateKey
	registry.caCertPEM = caPEM
	registry.caFingerprint = caFingerprint
	registry.caPool = parseCertPoolFromCert(caCertificate)
	peerPrivateKey := registry.peerKey
	existingPeerCert := registry.peerCert
	registry.tlsMutex.Unlock()

	/*
		The coordinator also participates as a normal FileSync peer, so once it
		has a device ID it needs its own CA-signed peer certificate.
	*/
	deviceID := registry.settings.DeviceID
	localIP, _ := GetLocalIP()
	if deviceID != "" && peerPrivateKey != nil {
		needsIssue := existingPeerCert == nil || time.Now().Add(peerCertRenewBefore).After(existingPeerCert.NotAfter)
		if !needsIssue {
			if certDeviceID, hasDeviceID := deviceIDFromPeerCert(existingPeerCert); !hasDeviceID || certDeviceID != deviceID {
				needsIssue = true
			}
		}

		// Issue or renew the coordinator's peer certificate when necessary.
		if needsIssue {
			csrPEM, csrCreateError := createPeerCSR(peerPrivateKey, deviceID, registry.name, localIP)
			if csrCreateError != nil {
				return csrCreateError
			}

			peerCertPEM, leafCertificate, csrSignError := signPeerCSR(caCertificate, caPrivateKey, csrPEM, deviceID, localIP, registry.name)
			if csrSignError != nil {
				return csrSignError
			}

			if certWriteError := writeProtectedFile(filepath.Join(registry.configDir, peerCertFileName), []byte(peerCertPEM), false); certWriteError != nil {
				return certWriteError
			}

			peerTLSCert, _, certBuildError := buildPeerTLSCert(peerCertPEM, caCertificate, peerPrivateKey)
			if certBuildError != nil {
				return certBuildError
			}

			registry.tlsMutex.Lock()
			registry.peerCert = leafCertificate
			registry.peerTLSCert = peerTLSCert
			registry.tlsMutex.Unlock()
		}
	}

	// Any credential change requires fresh HTTP transports using the new TLS state.
	registry.rebuildHTTPClients()
	return nil
}

// clearPeerTLSMaterial removes cached peer credentials when trust is cleared.
func (registry *DeviceRegistry) clearPeerTLSMaterial() {
	// Remove the stored certificates before clearing their in-memory copies.
	_ = os.Remove(filepath.Join(registry.configDir, caCertFileName))
	_ = os.Remove(filepath.Join(registry.configDir, peerCertFileName))
	registry.tlsMutex.Lock()
	registry.caCert = nil
	registry.caKey = nil
	registry.caCertPEM = ""
	registry.caFingerprint = ""
	registry.caPool = nil
	registry.peerCert = nil
	registry.peerTLSCert = tls.Certificate{}
	registry.tlsMutex.Unlock()

	// Rebuild clients so future connections no longer use the cleared credentials.
	registry.rebuildHTTPClients()
}

// backupClientTLSMaterial copies active client mTLS certificates to separate backup files
// before Coordinator mode overwrites ca-cert.pem and peer-cert.pem.
func (registry *DeviceRegistry) backupClientTLSMaterial() {
	if caBytes, err := readProtectedFile(filepath.Join(registry.configDir, caCertFileName), false); err == nil && len(caBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(registry.configDir, savedClientCACertFile), caBytes, false)
	}

	if peerBytes, err := readProtectedFile(filepath.Join(registry.configDir, peerCertFileName), false); err == nil && len(peerBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(registry.configDir, savedClientPeerCertFile), peerBytes, false)
	}
}

// restoreClientTLSMaterial restores backed-up client mTLS certificates into memory and active files.
func (registry *DeviceRegistry) restoreClientTLSMaterial(expectedDeviceID, expectedFingerprint string) bool {
	caBytes, caErr := readProtectedFile(filepath.Join(registry.configDir, savedClientCACertFile), false)
	peerBytes, peerErr := readProtectedFile(filepath.Join(registry.configDir, savedClientPeerCertFile), false)
	if caErr != nil || peerErr != nil {
		return false
	}

	// Reuse the normal certificate validation path before trusting the backup.
	if err := registry.applyClientCertificates(string(caBytes), expectedFingerprint, string(peerBytes), expectedDeviceID); err != nil {
		return false
	}

	return true
}

// clearSavedClientTLSMaterial deletes backed-up client mTLS certificates when the user forgets registration.
func (registry *DeviceRegistry) clearSavedClientTLSMaterial() {
	_ = os.Remove(filepath.Join(registry.configDir, savedClientCACertFile))
	_ = os.Remove(filepath.Join(registry.configDir, savedClientPeerCertFile))
}

// Rabindra Neupane
// applyClientCertificates verifies and saves a CA and signed peer certificate received from the coordinator.
func (registry *DeviceRegistry) applyClientCertificates(caCertPEM, expectedFingerprint, peerCertPEM, assignedDeviceID string) error {
	// Check the received CA certificate before trusting it.
	caCertificate, caParseError := decodeCertPEM([]byte(caCertPEM))
	if caParseError != nil || !caCertificate.IsCA {
		return fmt.Errorf("invalid coordinator CA certificate")
	}

	// A pinned fingerprint prevents silently replacing the trusted coordinator CA.
	actualFingerprint := certFingerprintSHA256(caCertificate)
	if expectedFingerprint != "" && actualFingerprint != expectedFingerprint {
		return fmt.Errorf("coordinator CA fingerprint mismatch")
	}

	// The issued certificate must correspond to this installation's existing private key.
	registry.tlsMutex.RLock()
	peerPrivateKey := registry.peerKey
	registry.tlsMutex.RUnlock()
	if peerPrivateKey == nil {
		return fmt.Errorf("local peer private key unavailable")
	}

	peerTLSCert, leafCertificate, certBuildError := buildPeerTLSCert(peerCertPEM, caCertificate, peerPrivateKey)
	if certBuildError != nil {
		return certBuildError
	}

	// Verify that the certificate was signed by the coordinator CA and is currently valid.
	if caVerifyError := verifyLeafMatchesCA(leafCertificate, caCertificate, time.Now()); caVerifyError != nil {
		return fmt.Errorf("peer certificate does not verify against coordinator CA: %w", caVerifyError)
	}

	// The certificate identity must match the DeviceID assigned during registration.
	certDeviceID, hasDeviceID := deviceIDFromPeerCert(leafCertificate)
	if !hasDeviceID || certDeviceID != assignedDeviceID {
		return fmt.Errorf("peer certificate device identity mismatch")
	}

	// Persist only certificates that passed all trust, key, and identity checks.
	if caWriteError := writeProtectedFile(filepath.Join(registry.configDir, caCertFileName), []byte(caCertPEM), false); caWriteError != nil {
		return caWriteError
	}

	if peerWriteError := writeProtectedFile(filepath.Join(registry.configDir, peerCertFileName), []byte(peerCertPEM), false); peerWriteError != nil {
		return peerWriteError
	}

	registry.tlsMutex.Lock()
	registry.caCert = caCertificate
	registry.caCertPEM = caCertPEM
	registry.caFingerprint = actualFingerprint
	registry.caPool = parseCertPoolFromCert(caCertificate)
	registry.peerCert = leafCertificate
	registry.peerTLSCert = peerTLSCert
	registry.tlsMutex.Unlock()

	// Refresh pooled clients so new connections immediately use the accepted certificate.
	registry.rebuildHTTPClients()
	return nil
}

// needsPeerCertRenewal checks whether the current peer certificate is close to expiration.
func (registry *DeviceRegistry) needsPeerCertRenewal() bool {
	// Skip renewal checks when no device registry is active.
	if registry == nil {
		return false
	}

	registry.tlsMutex.RLock()
	leafCertificate := registry.peerCert
	caCertificate := registry.caCert
	registry.tlsMutex.RUnlock()
	if leafCertificate == nil || caCertificate == nil {
		return true
	}

	return time.Now().Add(peerCertRenewBefore).After(leafCertificate.NotAfter)
}

// hasValidMTLSClientCert checks whether the client can present a current peer certificate.
func (registry *DeviceRegistry) hasValidMTLSClientCert() bool {
	// Skip certificate checks when there is no registry.
	if registry == nil {
		return false
	}

	registry.tlsMutex.RLock()
	leafCertificate := registry.peerCert
	caCertificate := registry.caCert
	hasTLSCert := len(registry.peerTLSCert.Certificate) > 0
	registry.tlsMutex.RUnlock()
	if !hasTLSCert || leafCertificate == nil || caCertificate == nil {
		return false
	}

	// Verify the current leaf against the trusted coordinator CA before reporting it usable.
	return verifyLeafMatchesCA(leafCertificate, caCertificate, time.Now()) == nil
}

// buildCSR creates the certificate request for this device.
func (registry *DeviceRegistry) buildCSR(deviceID, localIP string) (string, error) {
	// Read the peer key under the TLS lock before signing the request.
	registry.tlsMutex.RLock()
	peerPrivateKey := registry.peerKey
	registry.tlsMutex.RUnlock()
	if peerPrivateKey == nil {
		return "", fmt.Errorf("peer private key is unavailable")
	}

	csrPEM, csrCreationError := createPeerCSR(peerPrivateKey, deviceID, registry.name, localIP)
	if csrCreationError != nil {
		return "", csrCreationError
	}

	return string(csrPEM), nil
}

// Rabindra Neupane
// ClientTLSConfig builds the client TLS configuration using our peer certificate and Coordinator Root CA.
func (registry *DeviceRegistry) ClientTLSConfig() *tls.Config {
	// Use the basic TLS settings when there are no shared credentials.
	if registry == nil {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}

	registry.tlsMutex.RLock()
	caPool := registry.caPool
	activeCert := registry.peerTLSCert
	registry.tlsMutex.RUnlock()

	// Present the issued peer certificate only when one is currently available.
	var clientCertificates []tls.Certificate
	if len(activeCert.Certificate) > 0 {
		clientCertificates = []tls.Certificate{activeCert}
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      caPool,
		Certificates: clientCertificates,
	}
}

// newMTLSHTTPClient prepares a reusable client for authenticated peer requests.
func (registry *DeviceRegistry) newMTLSHTTPClient(timeout time.Duration, maxIdlePerHost int) *http.Client {
	// Keep authenticated connections available for reuse between requests.
	transport := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: maxIdlePerHost,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     registry.ClientTLSConfig(),
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// rebuildHTTPClients refreshes the shared HTTP clients after credentials change.
func (registry *DeviceRegistry) rebuildHTTPClients() {
	// Skip rebuilding clients when there is no registry to own them.
	if registry == nil {
		return
	}

	// Use separate timeout and pooling settings for transfer, coordinator, and chunk traffic.
	transferClient := registry.newMTLSHTTPClient(2*time.Minute, 16)
	coordinatorClient := registry.newMTLSHTTPClient(5*time.Second, 8)
	chunkClient := registry.newMTLSHTTPClient(10*time.Second, 8)

	// Swap the clients under the TLS lock before closing old idle connections.
	registry.tlsMutex.Lock()
	previousTransferClient := registry.transferClient
	previousCoordClient := registry.coordClient
	previousChunkClient := registry.chunkClient
	registry.transferClient = transferClient
	registry.coordClient = coordinatorClient
	registry.chunkClient = chunkClient
	registry.tlsMutex.Unlock()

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
// TransferHTTPClient returns the pooled mTLS HTTP client for file and chunk transfers.
func (registry *DeviceRegistry) TransferHTTPClient() *http.Client {
	// Fall back to the default client when no registry is active.
	if registry == nil {
		return transferHTTPClient
	}

	registry.tlsMutex.RLock()
	client := registry.transferClient
	registry.tlsMutex.RUnlock()
	if client == nil {
		return transferHTTPClient
	}

	return client
}

// Rabindra Neupane
// ChunkRetrievalHTTPClient returns the pooled mTLS HTTP client for peer chunk downloads.
func (registry *DeviceRegistry) ChunkRetrievalHTTPClient() *http.Client {
	// Use the default chunk client when no registry is active.
	if registry == nil {
		return chunkRetrievalHTTPClient
	}

	registry.tlsMutex.RLock()
	client := registry.chunkClient
	registry.tlsMutex.RUnlock()
	if client == nil {
		return chunkRetrievalHTTPClient
	}

	return client
}

// Rabindra Neupane
// CoordinatorHTTPClient returns the pooled mTLS HTTP client for coordinator calls.
func (registry *DeviceRegistry) CoordinatorHTTPClient() *http.Client {
	// Use the default coordinator client when no registry is active.
	if registry == nil {
		return coordinatorHTTPClient
	}

	registry.tlsMutex.RLock()
	client := registry.coordClient
	registry.tlsMutex.RUnlock()
	if client == nil {
		return coordinatorHTTPClient
	}

	return client
}

// Rabindra Neupane
// bootstrapTLSHTTPClient builds a short-lived TLS client for pairing and ping checks while pinning the CA fingerprint.
func bootstrapTLSHTTPClient(expectedFingerprint string, timeout time.Duration, pinnedCertificateOut **x509.Certificate) *http.Client {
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
				InsecureSkipVerify: true, // Pin the coordinator CA fingerprint below during the pairing handshake.
				VerifyPeerCertificate: func(rawCertificates [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCertificates) == 0 {
						return fmt.Errorf("peer presented no TLS certificate")
					}

					// Parse every certificate supplied by the bootstrap server.
					parsedCertificates := make([]*x509.Certificate, 0, len(rawCertificates))
					for _, rawBytes := range rawCertificates {
						parsedCertificate, parseError := x509.ParseCertificate(rawBytes)
						if parseError != nil {
							return fmt.Errorf("parse peer certificate: %w", parseError)
						}
						parsedCertificates = append(parsedCertificates, parsedCertificate)
					}

					// Reject an expired or not-yet-valid bootstrap leaf certificate.
					leafCertificate := parsedCertificates[0]
					currentTime := time.Now()
					if currentTime.Before(leafCertificate.NotBefore) || currentTime.After(leafCertificate.NotAfter) {
						return fmt.Errorf("peer certificate is outside validity period")
					}

					/*
						Find the CA included in the presented chain. During the earliest
						bootstrap case the leaf may itself be the self-signed certificate.
					*/
					var rootCA *x509.Certificate
					for _, candidateCertificate := range parsedCertificates {
						if candidateCertificate.IsCA {
							rootCA = candidateCertificate
							break
						}
					}

					if rootCA == nil && leafCertificate.IsCA {
						rootCA = leafCertificate
					}

					/*
						A pinned coordinator must present a CA certificate so its
						fingerprint can be compared. An unpinned first pairing can
						continue without a CA only because the user-supplied pairing
						code is establishing the initial trust relationship.
					*/
					if rootCA == nil {
						if expectedFingerprint != "" {
							return fmt.Errorf("coordinator did not present CA certificate for fingerprint verification")
						}
						return nil
					}

					// Verify that the leaf actually chains to the presented CA.
					if chainVerifyError := verifyLeafMatchesCA(leafCertificate, rootCA, currentTime); chainVerifyError != nil {
						return fmt.Errorf("coordinator certificate chain invalid: %w", chainVerifyError)
					}

					// Refuse a changed CA unless the user explicitly re-pairs the device.
					actualFingerprint := certFingerprintSHA256(rootCA)
					if expectedFingerprint != "" && actualFingerprint != expectedFingerprint {
						return &coordinatorError{
							Code:       coordinatorErrorIdentityChanged,
							Message:    "coordinator CA fingerprint changed; enter a new pairing code to trust it",
							StatusCode: http.StatusUnauthorized,
						}
					}

					// Return the observed CA so registration can compare it with coordinator metadata.
					if pinnedCertificateOut != nil {
						*pinnedCertificateOut = rootCA
					}

					return nil
				},
			},
		},
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Rabindra Neupane
// authenticatePeerMTLS verifies the client certificate and checks that the device has not been revoked.
func authenticatePeerMTLS(registry *DeviceRegistry, request *http.Request, expectedDeviceID string) (string, error) {
	// Refuse peer authentication when the registry cannot check the device.
	if registry == nil {
		return "", fmt.Errorf("device registry unavailable")
	}

	// Extract the device identity only from the certificate chain already verified by TLS.
	certificateDeviceID, certificateValid := VerifiedPeerDeviceID(request)
	if !certificateValid {
		return "", fmt.Errorf("valid mutual TLS client certificate required")
	}

	// Some transfer operations additionally require one specific expected sender identity.
	if expectedDeviceID != "" && certificateDeviceID != expectedDeviceID {
		return "", fmt.Errorf("sender device identity does not match authenticated mTLS certificate")
	}

	// mTLS proves certificate identity; registry authorization determines whether that identity is still trusted.
	if !registry.IsDeviceAuthorized(certificateDeviceID) {
		return "", fmt.Errorf("device %s is not authorized or has been revoked", certificateDeviceID)
	}

	return certificateDeviceID, nil
}

// Rabindra Neupane
// CAFingerprint returns the SHA-256 fingerprint of the trusted Coordinator Root CA.
func (registry *DeviceRegistry) CAFingerprint() string {
	// Return an empty fingerprint when no registry is active.
	if registry == nil {
		return ""
	}

	registry.tlsMutex.RLock()
	caFingerprint := registry.caFingerprint
	registry.tlsMutex.RUnlock()
	return caFingerprint
}
