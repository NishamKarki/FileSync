// Author: Rabindra Neupane

// The coordinator signs ECDSA peer certificates used in mutual TLS.
// Pairing and authenticated peer traffic use different TLS settings.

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
	peerRenewBefore = 12 * time.Hour
	// Store the coordinator's public certificate under a stable filename.
	caFileName = "ca-cert.pem"
	// Store the coordinator's private signing key separately from its certificate.
	caKeyName = "ca-key.pem"
	// Store the issued certificate alongside the peer's local configuration.
	peerFileName = "peer-cert.pem"
	// Store the peer's private key separately from its certificate.
	peerKeyName = "peer-key.pem"
	// Backup filenames so switching to Coordinator does not overwrite saved Client mTLS credentials.
	savedCertFile   = "client-ca-cert.pem"
	savedClientFile = "client-peer-cert.pem"
	// Keep the saved device settings filename consistent across restarts.
	deviceFileName = ".filesync-device.json"
)

// Rabindra Neupane
// defaultSecurityDirectory returns the private FileSync folder inside the user's OS config directory.
func defaultSecurityDirectory() (string, error) {
	// Find the per-user directory before resolving FileSync's configuration path.
	baseConfigDirectory, userConfigError := os.UserConfigDir()
	if userConfigError != nil {
		return "", fmt.Errorf("resolve user config directory: %w", userConfigError)
	}

	peerConfigDirectory := filepath.Join(baseConfigDirectory, "FileSync")
	if folderCreationError := os.MkdirAll(peerConfigDirectory, 0700); folderCreationError != nil {
		return "", fmt.Errorf("create FileSync config directory: %w", folderCreationError)
	}

	_ = os.Chmod(peerConfigDirectory, 0700)
	return peerConfigDirectory, nil
}

// Rabindra Neupane
// writeProtectedFile writes a key or certificate safely using a temporary file and 0600 permissions.
func writeProtectedFile(workspaceFilePath string, currentPayloadData []byte, protectedFileEncrypt bool) error {
	// Create the private configuration folder before staging the file.
	peerParentDirectory := filepath.Dir(workspaceFilePath)
	if folderCreationError := os.MkdirAll(peerParentDirectory, 0700); folderCreationError != nil {
		return folderCreationError
	}

	_ = os.Chmod(peerParentDirectory, 0700)

	// Private key material can additionally be protected by the operating system.
	peerFilePayload := currentPayloadData
	if protectedFileEncrypt {
		var secretProtectError error
		peerFilePayload, secretProtectError = protectLocalSecret(currentPayloadData)
		if secretProtectError != nil {
			return secretProtectError
		}
	}

	/*
		Write through a temporary file so an interrupted write does not leave a
		partially written credential file at the final path.
	*/
	peerTemporaryFile, temporaryCreationError := os.CreateTemp(peerParentDirectory, ".filesync-sec-*.tmp")
	if temporaryCreationError != nil {
		return temporaryCreationError
	}

	defer os.Remove(peerTemporaryFile.Name())

	if operationChmodError := peerTemporaryFile.Chmod(0600); operationChmodError != nil {
		peerTemporaryFile.Close()
		return operationChmodError
	}

	if _, fileWriteError := peerTemporaryFile.Write(peerFilePayload); fileWriteError != nil {
		peerTemporaryFile.Close()
		return fileWriteError
	}

	if fileCloseError := peerTemporaryFile.Close(); fileCloseError != nil {
		return fileCloseError
	}

	// Replace the final credential only after the temporary file was completed successfully.
	if fileRenameError := os.Rename(peerTemporaryFile.Name(), workspaceFilePath); fileRenameError != nil {
		return fileRenameError
	}

	_ = os.Chmod(workspaceFilePath, 0600)
	return nil
}

// Rabindra Neupane
// readProtectedFile reads a key or certificate file and decrypts it when encrypted at rest.
func readProtectedFile(workspaceFilePath string, protectedFileDecrypt bool) ([]byte, error) {
	// Load the stored bytes before deciding whether they need decryption.
	peerStoredBytes, fileReadError := os.ReadFile(workspaceFilePath)
	if fileReadError != nil {
		return nil, fileReadError
	}

	if !protectedFileDecrypt {
		return peerStoredBytes, nil
	}

	return unprotectLocalSecret(peerStoredBytes)
}

// randomCertSerial generates a random serial number for a certificate.
func randomCertSerial() (*big.Int, error) {
	// Set the upper bound for a randomly generated 128-bit serial number.
	peerSerialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	peerSerialNumber, randomGenerationError := rand.Int(rand.Reader, peerSerialLimit)
	if randomGenerationError != nil {
		return nil, randomGenerationError
	}

	// X.509 serial numbers must be positive.
	if peerSerialNumber.Sign() <= 0 {
		peerSerialNumber.SetInt64(1)
	}

	return peerSerialNumber, nil
}

// certFingerprintSHA256 identifies a certificate by the SHA-256 hash of its encoded bytes.
func certFingerprintSHA256(fingerprintSHA256Certificate *x509.Certificate) string {
	// Return an empty fingerprint when there is no certificate.
	if fingerprintSHA256Certificate == nil {
		return ""
	}

	peerCertificateHash := sha256.Sum256(fingerprintSHA256Certificate.Raw)
	return hex.EncodeToString(peerCertificateHash[:])
}

// encodePrivateKey converts an ECDSA private key into the PEM representation
// used by FileSync's protected credential files.
func encodePrivateKey(currentLookupKey *ecdsa.PrivateKey) ([]byte, error) {
	privateKeyDer, marshalEcError := x509.MarshalECPrivateKey(currentLookupKey)
	if marshalEcError != nil {
		return nil, marshalEcError
	}

	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privateKeyDer}), nil
}

// decodePrivateKey parses a stored EC private key and requires the P-256
// curve used by FileSync's certificate infrastructure.
func decodePrivateKey(rawInputBytes []byte) (*ecdsa.PrivateKey, error) {
	currentFileBlock, _ := pem.Decode(rawInputBytes)
	if currentFileBlock == nil || currentFileBlock.Type != "EC PRIVATE KEY" {
		return nil, fmt.Errorf("invalid EC private key PEM")
	}

	currentLookupKey, parseEcError := x509.ParseECPrivateKey(currentFileBlock.Bytes)
	if parseEcError != nil {
		return nil, parseEcError
	}

	if currentLookupKey.Curve != elliptic.P256() {
		return nil, fmt.Errorf("expected ECDSA P-256 private key")
	}

	return currentLookupKey, nil
}

// encodeCertPEM converts DER-encoded certificate bytes into PEM format.
// The result can be stored as text or sent as a certificate response.
func encodeCertPEM(certPEMDer []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certPEMDer})
}

// decodeCertPEM parses one PEM-encoded X.509 certificate.
// Malformed PEM or DER is reported before its certificate data is used.
func decodeCertPEM(rawInputBytes []byte) (*x509.Certificate, error) {
	currentFileBlock, _ := pem.Decode(rawInputBytes)
	if currentFileBlock == nil || currentFileBlock.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("invalid certificate PEM")
	}

	return x509.ParseCertificate(currentFileBlock.Bytes)
}

// Rabindra Neupane
// ensureCoordinatorCA loads a valid Coordinator Root CA from disk or generates a new ECDSA P-256 CA.
func ensureCoordinatorCA(peerConfigDir string) (*x509.Certificate, *ecdsa.PrivateKey, string, string, error) {
	peerCertFile := filepath.Join(peerConfigDir, caFileName)
	credentialKeyFile := filepath.Join(peerConfigDir, caKeyName)

	/*
		Reuse the existing coordinator CA when both certificate and private key
		can be loaded and the CA still has sufficient remaining lifetime.
	*/
	encodedPeerPEM, readProtectedError := readProtectedFile(peerCertFile, false)
	peerKeyPEM, protectedFileError := readProtectedFile(credentialKeyFile, true)
	if readProtectedError == nil && protectedFileError == nil {
		peerCACert, parseCertErr := decodeCertPEM(encodedPeerPEM)
		peerCAKey, parseKeyErr := decodePrivateKey(peerKeyPEM)
		if parseCertErr == nil && parseKeyErr == nil && peerCACert.IsCA &&
			time.Now().Add(30*24*time.Hour).Before(peerCACert.NotAfter) {
			return peerCACert, peerCAKey, string(encodedPeerPEM), certFingerprintSHA256(peerCACert), nil
		}
	}

	// No suitable saved CA exists, so generate a new coordinator signing key.
	tlsCAKey, generateKeyError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if generateKeyError != nil {
		return nil, nil, "", "", fmt.Errorf("generate coordinator CA key: %w", generateKeyError)
	}

	certSerialSerial, generateKeyError := randomCertSerial()
	if generateKeyError != nil {
		return nil, nil, "", "", generateKeyError
	}

	// Build a self-signed root CA restricted to signing FileSync peer certificates.
	coordinatorCANow := time.Now()
	coordinatorCATmpl := x509.Certificate{
		SerialNumber: certSerialSerial,
		Subject: pkix.Name{
			CommonName:   "FileSync Coordinator Root CA",
			Organization: []string{"FileSync"},
		},
		NotBefore:             coordinatorCANow.Add(-5 * time.Minute),
		NotAfter:              coordinatorCANow.Add(coordinatorCertLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}

	createCertificateDer, generateKeyError := x509.CreateCertificate(rand.Reader, &coordinatorCATmpl, &coordinatorCATmpl, &tlsCAKey.PublicKey, tlsCAKey)
	if generateKeyError != nil {
		return nil, nil, "", "", fmt.Errorf("create coordinator CA certificate: %w", generateKeyError)
	}

	tlsCACert, generateKeyError := x509.ParseCertificate(createCertificateDer)
	if generateKeyError != nil {
		return nil, nil, "", "", generateKeyError
	}

	peerEncodedKey, generateKeyError := encodePrivateKey(tlsCAKey)
	if generateKeyError != nil {
		return nil, nil, "", "", generateKeyError
	}

	/*
		Persist the private key using OS-backed protection where available while
		the public CA certificate can remain readable as normal certificate data.
	*/
	peerEncodedCert := encodeCertPEM(createCertificateDer)
	if writeProtectedError := writeProtectedFile(credentialKeyFile, peerEncodedKey, true); writeProtectedError != nil {
		return nil, nil, "", "", writeProtectedError
	}

	if currentOperationError := writeProtectedFile(peerCertFile, peerEncodedCert, false); currentOperationError != nil {
		return nil, nil, "", "", currentOperationError
	}

	return tlsCACert, tlsCAKey, string(peerEncodedCert), certFingerprintSHA256(tlsCACert), nil
}

// Rabindra Neupane
// ensurePeerKeys loads this device's ECDSA P-256 private key or creates a fresh one.
func ensurePeerKeys(peerConfigDirectory string) (*ecdsa.PrivateKey, error) {
	// Look for an existing peer key before creating a replacement.
	peerKeyPath := filepath.Join(peerConfigDirectory, peerKeyName)
	if storedKeyBytes, keyReadError := readProtectedFile(peerKeyPath, true); keyReadError == nil {
		if peerExistingKey, keyParseError := decodePrivateKey(storedKeyBytes); keyParseError == nil {
			return peerExistingKey, nil
		}
	}

	// Generate a new key only when no valid existing peer key can be restored.
	tlsPrivateKey, keyGenerationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenerationError != nil {
		return nil, fmt.Errorf("generate peer private key: %w", keyGenerationError)
	}

	peerKeyPEM, keyEncodeError := encodePrivateKey(tlsPrivateKey)
	if keyEncodeError != nil {
		return nil, keyEncodeError
	}

	if keyWriteError := writeProtectedFile(peerKeyPath, peerKeyPEM, true); keyWriteError != nil {
		return nil, keyWriteError
	}

	return tlsPrivateKey, nil
}

// appendUniqueIP adds an IP address only when it is valid and new to the list.
// Keeping one copy of each address avoids duplicate certificate SAN entries.
func appendUniqueIP(peerIPAddresses []net.IP, peerCandidateIP net.IP) []net.IP {
	// Skip empty addresses and keep each IP only once.
	if peerCandidateIP == nil {
		return peerIPAddresses
	}

	for _, peerExistingIP := range peerIPAddresses {
		if peerExistingIP.Equal(peerCandidateIP) {
			return peerIPAddresses
		}
	}

	return append(peerIPAddresses, peerCandidateIP)
}

// Rabindra Neupane
// createPeerCSR builds a certificate signing request carrying this device's ID and local IP.
func createPeerCSR(tlsPrivateKey *ecdsa.PrivateKey, peerDeviceID, peerDeviceName, peerLocalIP string) ([]byte, error) {
	// Use the assigned device ID when it is available.
	peerCommonName := peerDeviceID
	if peerCommonName == "" {
		peerCommonName = "pending-device"
	}

	// Include the current LAN address together with loopback addresses.
	var peerIPAddresses []net.IP
	if peerParsedIP := net.ParseIP(strings.TrimSpace(peerLocalIP)); peerParsedIP != nil {
		peerIPAddresses = appendUniqueIP(peerIPAddresses, peerParsedIP)
	}

	peerIPAddresses = appendUniqueIP(peerIPAddresses, net.ParseIP("127.0.0.1"))
	peerIPAddresses = appendUniqueIP(peerIPAddresses, net.ParseIP("::1"))

	// Add a safe device name as a DNS SAN when one is available.
	peerDnsNames := []string{"localhost"}
	if peerTrimmedName := strings.TrimSpace(peerDeviceName); peerTrimmedName != "" && !strings.ContainsAny(peerTrimmedName, " \t\r\n/\\") {
		peerDnsNames = append(peerDnsNames, peerTrimmedName)
	}

	/*
		Once the coordinator has assigned a device ID, embed that identity in a
		dedicated URI SAN as well as the certificate common name.
	*/
	var deviceURIs []*url.URL
	if peerDeviceID != "" {
		if peerParsedURI, uriParseError := url.Parse(deviceURIPrefix + peerDeviceID); uriParseError == nil {
			deviceURIs = []*url.URL{peerParsedURI}
		}
	}

	peerCSRTemplate := x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   peerCommonName,
			Organization: []string{"FileSync Peer"},
		},
		DNSNames:    peerDnsNames,
		IPAddresses: peerIPAddresses,
		URIs:        deviceURIs,
	}

	peerCSRDer, csrCreationError := x509.CreateCertificateRequest(rand.Reader, &peerCSRTemplate, tlsPrivateKey)
	if csrCreationError != nil {
		return nil, csrCreationError
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: peerCSRDer}), nil
}

// Rabindra Neupane
// signPeerCSR checks a peer's CSR and signs a short-lived peer certificate for its assigned ID.
func signPeerCSR(peerCACertificate *x509.Certificate, caPrivateKey *ecdsa.PrivateKey, peerCSRPEM []byte, assignedDeviceID, detectedPeerIP, registeredPeerName string) (string, *x509.Certificate, error) {
	// Check for the signing credentials before issuing a peer certificate.
	if peerCACertificate == nil || caPrivateKey == nil {
		return "", nil, fmt.Errorf("coordinator CA is unavailable")
	}

	if !isHexToken(assignedDeviceID, 16) {
		return "", nil, fmt.Errorf("invalid assigned device ID for peer certificate")
	}

	// Parse the submitted CSR and verify that the requester actually signed it.
	peerCSRBlock, _ := pem.Decode(peerCSRPEM)
	if peerCSRBlock == nil || peerCSRBlock.Type != "CERTIFICATE REQUEST" {
		return "", nil, fmt.Errorf("invalid certificate signing request")
	}

	certificateRequestCSR, csrParseError := x509.ParseCertificateRequest(peerCSRBlock.Bytes)
	if csrParseError != nil {
		return "", nil, fmt.Errorf("parse CSR: %w", csrParseError)
	}

	if certificateSignatureError := certificateRequestCSR.CheckSignature(); certificateSignatureError != nil {
		return "", nil, fmt.Errorf("invalid CSR signature: %w", certificateSignatureError)
	}

	// FileSync peer certificates require ECDSA P-256 keys.
	peerPublicKey, peerIsEcdsa := certificateRequestCSR.PublicKey.(*ecdsa.PublicKey)
	if !peerIsEcdsa || peerPublicKey.Curve != elliptic.P256() {
		return "", nil, fmt.Errorf("CSR must use an ECDSA P-256 key")
	}

	peerSerialNumber, randomCertError := randomCertSerial()
	if randomCertError != nil {
		return "", nil, randomCertError
	}

	// Bind the issued certificate to the peer's known address and localhost.
	var peerIPAddresses []net.IP
	if parsedPeerIP := net.ParseIP(strings.TrimSpace(detectedPeerIP)); parsedPeerIP != nil {
		peerIPAddresses = appendUniqueIP(peerIPAddresses, parsedPeerIP)
	}

	peerIPAddresses = appendUniqueIP(peerIPAddresses, net.ParseIP("127.0.0.1"))
	peerIPAddresses = appendUniqueIP(peerIPAddresses, net.ParseIP("::1"))

	peerDnsNames := []string{"localhost"}
	if peerTrimmedName := strings.TrimSpace(registeredPeerName); peerTrimmedName != "" && !strings.ContainsAny(peerTrimmedName, " \t\r\n/\\") {
		peerDnsNames = append(peerDnsNames, peerTrimmedName)
	}

	// The URI SAN provides the stable FileSync device identity used during mTLS authentication.
	peerDeviceURI, uriParseError := url.Parse(deviceURIPrefix + assignedDeviceID)
	if uriParseError != nil {
		return "", nil, uriParseError
	}

	/*
		Peer certificates are deliberately short-lived and can act as both TLS
		server and client certificates because FileSync peers communicate in both
		directions.
	*/
	peerCurrentTime := time.Now()
	issuedCertificateTemplate := x509.Certificate{
		SerialNumber: peerSerialNumber,
		Subject: pkix.Name{
			CommonName:   assignedDeviceID,
			Organization: []string{"FileSync Peer"},
		},
		NotBefore:             peerCurrentTime.Add(-5 * time.Minute),
		NotAfter:              peerCurrentTime.Add(peerCertLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              peerDnsNames,
		IPAddresses:           peerIPAddresses,
		URIs:                  []*url.URL{peerDeviceURI},
	}

	peerCertificateDer, createCertificateError := x509.CreateCertificate(rand.Reader, &issuedCertificateTemplate, peerCACertificate, peerPublicKey, caPrivateKey)
	if createCertificateError != nil {
		return "", nil, fmt.Errorf("sign peer certificate: %w", createCertificateError)
	}

	peerLeafCertificate, certParseError := x509.ParseCertificate(peerCertificateDer)
	if certParseError != nil {
		return "", nil, certParseError
	}

	return string(encodeCertPEM(peerCertificateDer)), peerLeafCertificate, nil
}

// isHexToken checks the length and lowercase hexadecimal format of a token.
// The byte length must match and the text must use the canonical lowercase form.
func isHexToken(currentFieldValue string, peerExpectedBytes int) bool {
	// Decode the token and check its length and lowercase form.
	peerDecodedBytes, decodeStringError := hex.DecodeString(currentFieldValue)
	return decodeStringError == nil && len(peerDecodedBytes) == peerExpectedBytes && currentFieldValue == strings.ToLower(currentFieldValue)
}

// readCertificateIdentity reads the device ID when the certificate names agree.
// The device ID is accepted only when the certificate identity fields agree.
func readCertificateIdentity(certificateIdentityCertificate *x509.Certificate) (string, bool) {
	// Return no device ID when there is no peer certificate.
	if certificateIdentityCertificate == nil {
		return "", false
	}

	/*
		Require both the certificate common name and FileSync URI SAN to identify
		the same valid device ID before accepting the certificate identity.
	*/
	peerCommonName := certificateIdentityCertificate.Subject.CommonName
	if !isHexToken(peerCommonName, 16) {
		return "", false
	}

	peerExpectedURI := deviceURIPrefix + peerCommonName
	for _, peerCertificateURI := range certificateIdentityCertificate.URIs {
		if peerCertificateURI != nil && peerCertificateURI.String() == peerExpectedURI {
			return peerCommonName, true
		}
	}

	return "", false
}

// Rabindra Neupane
// VerifiedPeerDeviceID reads the device ID from a verified mTLS client certificate.
func VerifiedPeerDeviceID(deviceIDRequest *http.Request) (string, bool) {
	// Read the device ID only from a certificate already verified by TLS.
	if deviceIDRequest == nil || deviceIDRequest.TLS == nil || len(deviceIDRequest.TLS.VerifiedChains) == 0 || len(deviceIDRequest.TLS.VerifiedChains[0]) == 0 {
		return "", false
	}

	return readCertificateIdentity(deviceIDRequest.TLS.VerifiedChains[0][0])
}

// generateBootstrapCertificate creates the temporary certificate used during pairing.
// It supplies TLS for enrollment until an issued peer certificate is available.
func generateBootstrapCertificate() (tls.Certificate, error) {
	// Generate a new ECDSA key for the temporary pairing certificate.
	tlsPrivateKey, keyGenerationError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenerationError != nil {
		return tls.Certificate{}, keyGenerationError
	}

	peerSerialNumber, randomCertError := randomCertSerial()
	if randomCertError != nil {
		return tls.Certificate{}, randomCertError
	}

	// Make the temporary certificate usable on localhost and the current LAN address.
	peerIPAddresses := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if peerLocalIP, ipLookupError := GetLocalIP(); ipLookupError == nil {
		peerIPAddresses = appendUniqueIP(peerIPAddresses, net.ParseIP(peerLocalIP))
	}

	/*
		The bootstrap certificate exists only to establish initial TLS during
		pairing. It is not the long-term peer identity certificate.
	*/
	peerCurrentTime := time.Now()
	peerBootstrapTemplate := x509.Certificate{
		SerialNumber:          peerSerialNumber,
		Subject:               pkix.Name{CommonName: "FileSync Unpaired Bootstrap"},
		NotBefore:             peerCurrentTime.Add(-5 * time.Minute),
		NotAfter:              peerCurrentTime.Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           peerIPAddresses,
	}

	peerCertificateDer, certCreationError := x509.CreateCertificate(rand.Reader, &peerBootstrapTemplate, &peerBootstrapTemplate, &tlsPrivateKey.PublicKey, tlsPrivateKey)
	if certCreationError != nil {
		return tls.Certificate{}, certCreationError
	}

	peerLeafCertificate, certParseError := x509.ParseCertificate(peerCertificateDer)
	if certParseError != nil {
		return tls.Certificate{}, certParseError
	}

	return tls.Certificate{
		Certificate: [][]byte{peerCertificateDer},
		PrivateKey:  tlsPrivateKey,
		Leaf:        peerLeafCertificate,
	}, nil
}

// buildPeerCertificate assembles the issued peer certificate and its private key.
// The returned certificate chain can be used by both the server and client for mutual TLS.
func buildPeerCertificate(peerCertificatePEM string, peerCACertificate *x509.Certificate, tlsPrivateKey *ecdsa.PrivateKey) (tls.Certificate, *x509.Certificate, error) {
	// Parse the issued certificate before building the TLS key pair.
	peerLeafCertificate, certParseError := decodeCertPEM([]byte(peerCertificatePEM))
	if certParseError != nil {
		return tls.Certificate{}, nil, certParseError
	}

	if tlsPrivateKey == nil {
		return tls.Certificate{}, nil, fmt.Errorf("peer private key is unavailable")
	}

	// Refuse a certificate that was issued for a different private key.
	peerPublicKey, peerIsEcdsa := peerLeafCertificate.PublicKey.(*ecdsa.PublicKey)
	if !peerIsEcdsa || !peerPublicKey.Equal(&tlsPrivateKey.PublicKey) {
		return tls.Certificate{}, nil, fmt.Errorf("peer certificate does not match local private key")
	}

	// Include the coordinator CA after the leaf certificate when available.
	peerCertificateChain := [][]byte{peerLeafCertificate.Raw}
	if peerCACertificate != nil {
		peerCertificateChain = append(peerCertificateChain, peerCACertificate.Raw)
	}

	return tls.Certificate{
		Certificate: peerCertificateChain,
		PrivateKey:  tlsPrivateKey,
		Leaf:        peerLeafCertificate,
	}, peerLeafCertificate, nil
}

// verifyPeerIssuer checks the peer certificate against the known CA and time.
func verifyPeerIssuer(peerLeafCertificate, peerCACertificate *x509.Certificate, peerCheckTime time.Time) error {
	// Require both certificates before checking the peer against the coordinator CA.
	if peerLeafCertificate == nil || peerCACertificate == nil {
		return errors.New("missing certificate or CA")
	}

	// Build a one-CA trust pool and let x509 verify the signature and validity period.
	peerCAPool := x509.NewCertPool()
	peerCAPool.AddCert(peerCACertificate)
	_, certificateVerificationError := peerLeafCertificate.Verify(x509.VerifyOptions{
		Roots:       peerCAPool,
		CurrentTime: peerCheckTime,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})

	return certificateVerificationError
}

// buildTrustPool builds a trust pool from the coordinator certificate.
// A missing coordinator certificate leaves the trust pool unavailable.
func buildTrustPool(trustPoolCertificate *x509.Certificate) *x509.CertPool {
	// Return no trust pool when the coordinator certificate is unavailable.
	if trustPoolCertificate == nil {
		return nil
	}

	peerCertificatePool := x509.NewCertPool()
	peerCertificatePool.AddCert(trustPoolCertificate)
	return peerCertificatePool
}

// Rabindra Neupane
// ServerTLSConfig requires verified mTLS certificates by default, while allowing bootstrap handshakes for /ping and pairing.
func (tlsConfigRegistry *DeviceRegistry) ServerTLSConfig() *tls.Config {
	// Require client certificates by default and select the final TLS configuration per connection.
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		GetConfigForClient: func(peerClientHello *tls.ClientHelloInfo) (*tls.Config, error) {
			return tlsConfigRegistry.buildClientTLS(peerClientHello), nil
		},
	}
}

// buildClientTLS selects the TLS settings for the incoming connection.
// It selects the pairing or peer authentication policy using the handshake’s requested server name.
func (clientTLSRegistry *DeviceRegistry) buildClientTLS(peerClientHello *tls.ClientHelloInfo) *tls.Config {
	// Use the requested server name to recognize a pairing connection.
	peerWantsBootstrap := peerClientHello != nil && peerClientHello.ServerName == bootstrapServerName

	/*
		Without a registry, the server can still expose a bootstrap certificate,
		but normal connections continue requiring verified client certificates.
	*/
	if clientTLSRegistry == nil {
		peerBootstrapCertificate, generateBootstrapError := generateBootstrapCertificate()
		if generateBootstrapError != nil {
			return &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert}
		}

		if peerWantsBootstrap {
			return &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{peerBootstrapCertificate},
				ClientAuth:   tls.NoClientCert,
			}
		}

		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{peerBootstrapCertificate},
			ClientAuth:   tls.RequireAndVerifyClientCert,
		}
	}

	// Snapshot the active trust pool and certificates under the TLS lock.
	clientTLSRegistry.peerTLSMutex.RLock()
	peerCAPool := clientTLSRegistry.coordinatorTrustPool
	peerActiveCert := clientTLSRegistry.localTLSCertificate
	hasPeerCert := len(peerActiveCert.Certificate) > 0
	tlsBootstrapCertificate := clientTLSRegistry.bootstrapTLSCertificate
	clientTLSRegistry.peerTLSMutex.RUnlock()

	// Use the temporary certificate until a signed peer certificate exists.
	if !hasPeerCert {
		peerActiveCert = tlsBootstrapCertificate
	}

	/*
		Bootstrap connections deliberately do not require a client certificate,
		because an unpaired device does not have one yet.
	*/
	if peerWantsBootstrap {
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{peerActiveCert},
			ClientAuth:   tls.NoClientCert,
		}
	}

	// Normal peer traffic requires a certificate signed by the trusted FileSync CA.
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{peerActiveCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    peerCAPool,
	}
}

// Rabindra Neupane
// initTLSState loads saved keys and certificates from peerConfigDir and builds pooled mTLS clients.
func (tlsStateRegistry *DeviceRegistry) initTLSState() error {
	// Load or generate this installation's persistent peer private key.
	peerPrivateKey, peerKeyError := ensurePeerKeys(tlsStateRegistry.securityConfigDirectory)
	if peerKeyError != nil {
		return peerKeyError
	}

	// Create the temporary certificate used before a signed peer certificate is available.
	peerBootstrapCertificate, generateBootstrapError := generateBootstrapCertificate()
	if generateBootstrapError != nil {
		return generateBootstrapError
	}

	tlsStateRegistry.peerTLSMutex.Lock()
	tlsStateRegistry.localPeerKey = peerPrivateKey
	tlsStateRegistry.bootstrapTLSCertificate = peerBootstrapCertificate
	tlsStateRegistry.peerTLSMutex.Unlock()

	// Load the saved Coordinator CA certificate if it matches our pinned fingerprint.
	if peerCABytes, caReadError := readProtectedFile(filepath.Join(tlsStateRegistry.securityConfigDirectory, caFileName), false); caReadError == nil {
		if peerCACertificate, caParseError := decodeCertPEM(peerCABytes); caParseError == nil && peerCACertificate.IsCA {
			peerCAFingerprint := certFingerprintSHA256(peerCACertificate)
			if tlsStateRegistry.currentDeviceSettings.CAFingerprint == "" || peerCAFingerprint == tlsStateRegistry.currentDeviceSettings.CAFingerprint {
				tlsStateRegistry.peerTLSMutex.Lock()
				tlsStateRegistry.coordinatorRootCert = peerCACertificate
				tlsStateRegistry.coordinatorCertificatePEM = string(peerCABytes)
				tlsStateRegistry.registryCAFingerprint = peerCAFingerprint
				tlsStateRegistry.coordinatorTrustPool = buildTrustPool(peerCACertificate)
				tlsStateRegistry.peerTLSMutex.Unlock()
			}
		}
	}

	/*
		Coordinator mode needs signing credentials. Client mode instead restores
		a previously issued peer certificate only when the CA, private key, and
		device identity still agree.
	*/
	if tlsStateRegistry.currentDeviceSettings.Coordinator {
		if coordinatorPKIError := tlsStateRegistry.ensurePKILocked(); coordinatorPKIError != nil {
			return coordinatorPKIError
		}
	} else {
		// Load our saved peer certificate if it still matches our key and CA.
		tlsStateRegistry.peerTLSMutex.RLock()
		tlsCACertificate := tlsStateRegistry.coordinatorRootCert
		tlsStateRegistry.peerTLSMutex.RUnlock()
		if tlsCACertificate != nil {
			if encodedPeerBytes, peerReadError := readProtectedFile(filepath.Join(tlsStateRegistry.securityConfigDirectory, peerFileName), false); peerReadError == nil {
				if peerTLSCert, peerLeafCertificate, buildPeerError := buildPeerCertificate(string(encodedPeerBytes), tlsCACertificate, peerPrivateKey); buildPeerError == nil {
					if verifyPeerIssuer(peerLeafCertificate, tlsCACertificate, time.Now()) == nil {
						if certDeviceID, hasDeviceID := readCertificateIdentity(peerLeafCertificate); hasDeviceID && (tlsStateRegistry.currentDeviceSettings.DeviceID == "" || certDeviceID == tlsStateRegistry.currentDeviceSettings.DeviceID) {
							tlsStateRegistry.peerTLSMutex.Lock()
							tlsStateRegistry.localPeerCertificate = peerLeafCertificate
							tlsStateRegistry.localTLSCertificate = peerTLSCert
							tlsStateRegistry.peerTLSMutex.Unlock()
						}
					}
				}
			}
		}
	}

	// Build reusable HTTP clients from the credentials that were successfully restored.
	tlsStateRegistry.rebuildHTTPClients()
	return nil
}

// ensurePKILocked loads or creates coordinator credentials under the registry lock.
// The caller holds the registry lock while the coordinator identity is prepared.
func (pkiLockedRegistry *DeviceRegistry) ensurePKILocked() error {
	// Load the coordinator credentials before updating the registry's TLS state.
	peerCACertificate, caPrivateKey, peerCAPEM, peerCAFingerprint, caLoadError := ensureCoordinatorCA(pkiLockedRegistry.securityConfigDirectory)
	if caLoadError != nil {
		return caLoadError
	}

	pkiLockedRegistry.peerTLSMutex.Lock()
	pkiLockedRegistry.coordinatorRootCert = peerCACertificate
	pkiLockedRegistry.coordinatorSigningKey = caPrivateKey
	pkiLockedRegistry.coordinatorCertificatePEM = peerCAPEM
	pkiLockedRegistry.registryCAFingerprint = peerCAFingerprint
	pkiLockedRegistry.coordinatorTrustPool = buildTrustPool(peerCACertificate)
	peerPrivateKey := pkiLockedRegistry.localPeerKey
	existingPeerCert := pkiLockedRegistry.localPeerCertificate
	pkiLockedRegistry.peerTLSMutex.Unlock()

	/*
		The coordinator also participates as a normal FileSync peer, so once it
		has a device ID it needs its own CA-signed peer certificate.
	*/
	peerDeviceID := pkiLockedRegistry.currentDeviceSettings.DeviceID
	peerLocalIP, _ := GetLocalIP()
	if peerDeviceID != "" && peerPrivateKey != nil {
		peerNeedsIssue := existingPeerCert == nil || time.Now().Add(peerRenewBefore).After(existingPeerCert.NotAfter)
		if !peerNeedsIssue {
			if certDeviceID, hasDeviceID := readCertificateIdentity(existingPeerCert); !hasDeviceID || certDeviceID != peerDeviceID {
				peerNeedsIssue = true
			}
		}

		// Issue or renew the coordinator's peer certificate when necessary.
		if peerNeedsIssue {
			peerCSRPEM, csrCreateError := createPeerCSR(peerPrivateKey, peerDeviceID, pkiLockedRegistry.currentDisplayName, peerLocalIP)
			if csrCreateError != nil {
				return csrCreateError
			}

			peerCertPEM, peerLeafCertificate, csrSignError := signPeerCSR(peerCACertificate, caPrivateKey, peerCSRPEM, peerDeviceID, peerLocalIP, pkiLockedRegistry.currentDisplayName)
			if csrSignError != nil {
				return csrSignError
			}

			if certWriteError := writeProtectedFile(filepath.Join(pkiLockedRegistry.securityConfigDirectory, peerFileName), []byte(peerCertPEM), false); certWriteError != nil {
				return certWriteError
			}

			peerTLSCert, _, certBuildError := buildPeerCertificate(peerCertPEM, peerCACertificate, peerPrivateKey)
			if certBuildError != nil {
				return certBuildError
			}

			pkiLockedRegistry.peerTLSMutex.Lock()
			pkiLockedRegistry.localPeerCertificate = peerLeafCertificate
			pkiLockedRegistry.localTLSCertificate = peerTLSCert
			pkiLockedRegistry.peerTLSMutex.Unlock()
		}
	}

	// Any credential change requires fresh HTTP transports using the new TLS state.
	pkiLockedRegistry.rebuildHTTPClients()
	return nil
}

// clearPeerCredentials removes cached peer credentials when trust is cleared.
// The next authenticated request must use newly loaded or issued peer credentials.
func (peerCredentialsRegistry *DeviceRegistry) clearPeerCredentials() {
	// Remove the stored certificates before clearing their in-memory copies.
	_ = os.Remove(filepath.Join(peerCredentialsRegistry.securityConfigDirectory, caFileName))
	_ = os.Remove(filepath.Join(peerCredentialsRegistry.securityConfigDirectory, peerFileName))
	peerCredentialsRegistry.peerTLSMutex.Lock()
	peerCredentialsRegistry.coordinatorRootCert = nil
	peerCredentialsRegistry.coordinatorSigningKey = nil
	peerCredentialsRegistry.coordinatorCertificatePEM = ""
	peerCredentialsRegistry.registryCAFingerprint = ""
	peerCredentialsRegistry.coordinatorTrustPool = nil
	peerCredentialsRegistry.localPeerCertificate = nil
	peerCredentialsRegistry.localTLSCertificate = tls.Certificate{}
	peerCredentialsRegistry.peerTLSMutex.Unlock()

	// Rebuild clients so future connections no longer use the cleared credentials.
	peerCredentialsRegistry.rebuildHTTPClients()
}

// backupClientCredentials copies active client mTLS certificates to separate backup files
// before Coordinator mode overwrites ca-cert.pem and peer-cert.pem.
func (clientCredentialsRegistry *DeviceRegistry) backupClientCredentials() {
	if peerCABytes, readProtectedError := readProtectedFile(filepath.Join(clientCredentialsRegistry.securityConfigDirectory, caFileName), false); readProtectedError == nil && len(peerCABytes) > 0 {
		_ = writeProtectedFile(filepath.Join(clientCredentialsRegistry.securityConfigDirectory, savedCertFile), peerCABytes, false)
	}

	if encodedPeerBytes, protectedFileError := readProtectedFile(filepath.Join(clientCredentialsRegistry.securityConfigDirectory, peerFileName), false); protectedFileError == nil && len(encodedPeerBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(clientCredentialsRegistry.securityConfigDirectory, savedClientFile), encodedPeerBytes, false)
	}
}

// restoreClientCredentials restores backed-up client mTLS certificates into memory and active files.
func (clientCredentialsRegistry *DeviceRegistry) restoreClientCredentials(expectedDeviceID, peerExpectedFingerprint string) bool {
	peerCABytes, readProtectedError := readProtectedFile(filepath.Join(clientCredentialsRegistry.securityConfigDirectory, savedCertFile), false)
	encodedPeerBytes, protectedFileError := readProtectedFile(filepath.Join(clientCredentialsRegistry.securityConfigDirectory, savedClientFile), false)
	if readProtectedError != nil || protectedFileError != nil {
		return false
	}

	// Reuse the normal certificate validation path before trusting the backup.
	if applyClientError := clientCredentialsRegistry.applyClientCertificates(string(peerCABytes), peerExpectedFingerprint, string(encodedPeerBytes), expectedDeviceID); applyClientError != nil {
		return false
	}

	return true
}

// clearSavedCredentials deletes backed-up client mTLS certificates when the user forgets registration.
func (savedCredentialsRegistry *DeviceRegistry) clearSavedCredentials() {
	_ = os.Remove(filepath.Join(savedCredentialsRegistry.securityConfigDirectory, savedCertFile))
	_ = os.Remove(filepath.Join(savedCredentialsRegistry.securityConfigDirectory, savedClientFile))
}

// Rabindra Neupane
// applyClientCertificates verifies and saves a CA and signed peer certificate received from the coordinator.
func (clientCertificatesRegistry *DeviceRegistry) applyClientCertificates(caCertPEM, peerExpectedFingerprint, peerCertPEM, assignedDeviceID string) error {
	// Check the received CA certificate before trusting it.
	peerCACertificate, caParseError := decodeCertPEM([]byte(caCertPEM))
	if caParseError != nil || !peerCACertificate.IsCA {
		return fmt.Errorf("invalid coordinator CA certificate")
	}

	// A pinned fingerprint prevents silently replacing the trusted coordinator CA.
	peerActualFingerprint := certFingerprintSHA256(peerCACertificate)
	if peerExpectedFingerprint != "" && peerActualFingerprint != peerExpectedFingerprint {
		return fmt.Errorf("coordinator CA fingerprint mismatch")
	}

	// The issued certificate must correspond to this installation's existing private key.
	clientCertificatesRegistry.peerTLSMutex.RLock()
	peerPrivateKey := clientCertificatesRegistry.localPeerKey
	clientCertificatesRegistry.peerTLSMutex.RUnlock()
	if peerPrivateKey == nil {
		return fmt.Errorf("local peer private key unavailable")
	}

	peerTLSCert, peerLeafCertificate, certBuildError := buildPeerCertificate(peerCertPEM, peerCACertificate, peerPrivateKey)
	if certBuildError != nil {
		return certBuildError
	}

	// Verify that the certificate was signed by the coordinator CA and is currently valid.
	if caVerifyError := verifyPeerIssuer(peerLeafCertificate, peerCACertificate, time.Now()); caVerifyError != nil {
		return fmt.Errorf("peer certificate does not verify against coordinator CA: %w", caVerifyError)
	}

	// The certificate identity must match the DeviceID assigned during registration.
	certDeviceID, hasDeviceID := readCertificateIdentity(peerLeafCertificate)
	if !hasDeviceID || certDeviceID != assignedDeviceID {
		return fmt.Errorf("peer certificate device identity mismatch")
	}

	// Persist only certificates that passed all trust, key, and identity checks.
	if caWriteError := writeProtectedFile(filepath.Join(clientCertificatesRegistry.securityConfigDirectory, caFileName), []byte(caCertPEM), false); caWriteError != nil {
		return caWriteError
	}

	if peerWriteError := writeProtectedFile(filepath.Join(clientCertificatesRegistry.securityConfigDirectory, peerFileName), []byte(peerCertPEM), false); peerWriteError != nil {
		return peerWriteError
	}

	clientCertificatesRegistry.peerTLSMutex.Lock()
	clientCertificatesRegistry.coordinatorRootCert = peerCACertificate
	clientCertificatesRegistry.coordinatorCertificatePEM = caCertPEM
	clientCertificatesRegistry.registryCAFingerprint = peerActualFingerprint
	clientCertificatesRegistry.coordinatorTrustPool = buildTrustPool(peerCACertificate)
	clientCertificatesRegistry.localPeerCertificate = peerLeafCertificate
	clientCertificatesRegistry.localTLSCertificate = peerTLSCert
	clientCertificatesRegistry.peerTLSMutex.Unlock()

	// Refresh pooled clients so new connections immediately use the accepted certificate.
	clientCertificatesRegistry.rebuildHTTPClients()
	return nil
}

// needsCertificateRenewal checks whether the current peer certificate is close to expiration.
// This check runs before the client requests renewed coordinator-signed credentials.
func (certificateRenewalRegistry *DeviceRegistry) needsCertificateRenewal() bool {
	// Skip renewal checks when no device registry is active.
	if certificateRenewalRegistry == nil {
		return false
	}

	certificateRenewalRegistry.peerTLSMutex.RLock()
	peerLeafCertificate := certificateRenewalRegistry.localPeerCertificate
	peerCACertificate := certificateRenewalRegistry.coordinatorRootCert
	certificateRenewalRegistry.peerTLSMutex.RUnlock()
	if peerLeafCertificate == nil || peerCACertificate == nil {
		return true
	}

	return time.Now().Add(peerRenewBefore).After(peerLeafCertificate.NotAfter)
}

// hasClientCertificate checks whether the client can present a current peer certificate.
// The current credentials are inspected under the TLS state lock.
func (clientCertificateRegistry *DeviceRegistry) hasClientCertificate() bool {
	// Skip certificate checks when there is no registry.
	if clientCertificateRegistry == nil {
		return false
	}

	clientCertificateRegistry.peerTLSMutex.RLock()
	peerLeafCertificate := clientCertificateRegistry.localPeerCertificate
	peerCACertificate := clientCertificateRegistry.coordinatorRootCert
	hasTLSCert := len(clientCertificateRegistry.localTLSCertificate.Certificate) > 0
	clientCertificateRegistry.peerTLSMutex.RUnlock()
	if !hasTLSCert || peerLeafCertificate == nil || peerCACertificate == nil {
		return false
	}

	// Verify the current leaf against the trusted coordinator CA before reporting it usable.
	return verifyPeerIssuer(peerLeafCertificate, peerCACertificate, time.Now()) == nil
}

// buildCertificateRequest creates the certificate request for this device.
// It returns the encoded CSR or an error when the local signing key cannot be used.
func (certificateRequestRegistry *DeviceRegistry) buildCertificateRequest(peerDeviceID, peerLocalIP string) (string, error) {
	// Read the peer key under the TLS lock before signing the request.
	certificateRequestRegistry.peerTLSMutex.RLock()
	peerPrivateKey := certificateRequestRegistry.localPeerKey
	certificateRequestRegistry.peerTLSMutex.RUnlock()
	if peerPrivateKey == nil {
		return "", fmt.Errorf("peer private key is unavailable")
	}

	peerCSRPEM, csrCreationError := createPeerCSR(peerPrivateKey, peerDeviceID, certificateRequestRegistry.currentDisplayName, peerLocalIP)
	if csrCreationError != nil {
		return "", csrCreationError
	}

	return string(peerCSRPEM), nil
}

// Rabindra Neupane
// ClientTLSConfig builds the client TLS configuration using our peer certificate and Coordinator Root CA.
func (tlsConfigRegistry *DeviceRegistry) ClientTLSConfig() *tls.Config {
	// Use the basic TLS settings when there are no shared credentials.
	if tlsConfigRegistry == nil {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}

	tlsConfigRegistry.peerTLSMutex.RLock()
	peerCAPool := tlsConfigRegistry.coordinatorTrustPool
	peerActiveCert := tlsConfigRegistry.localTLSCertificate
	tlsConfigRegistry.peerTLSMutex.RUnlock()

	// Present the issued peer certificate only when one is currently available.
	var peerClientCertificates []tls.Certificate
	if len(peerActiveCert.Certificate) > 0 {
		peerClientCertificates = []tls.Certificate{peerActiveCert}
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      peerCAPool,
		Certificates: peerClientCertificates,
	}
}

// newMTLSHTTPClient prepares a reusable client for authenticated peer requests.
// The transport reuses connections and follows the limits supplied by the caller.
func (mtlshttpClientRegistry *DeviceRegistry) newMTLSHTTPClient(requestTimeoutDuration time.Duration, maxPerHost int) *http.Client {
	// Keep authenticated connections available for reuse between requests.
	mtlshttpClientTransport := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: maxPerHost,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     mtlshttpClientRegistry.ClientTLSConfig(),
	}

	return &http.Client{
		Transport: mtlshttpClientTransport,
		Timeout:   requestTimeoutDuration,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// rebuildHTTPClients refreshes the shared HTTP clients after credentials change.
// Future requests use clients built from the updated trust state.
func (httpClientsRegistry *DeviceRegistry) rebuildHTTPClients() {
	// Skip rebuilding clients when there is no registry to own them.
	if httpClientsRegistry == nil {
		return
	}

	// Use separate timeout and pooling settings for transfer, coordinator, and chunk traffic.
	peerTransferClient := httpClientsRegistry.newMTLSHTTPClient(2*time.Minute, 16)
	peerCoordinatorClient := httpClientsRegistry.newMTLSHTTPClient(5*time.Second, 8)
	peerChunkClient := httpClientsRegistry.newMTLSHTTPClient(10*time.Second, 8)

	// Swap the clients under the TLS lock before closing old idle connections.
	httpClientsRegistry.peerTLSMutex.Lock()
	previousTransferClient := httpClientsRegistry.pooledTransferClient
	previousCoordClient := httpClientsRegistry.pooledCoordinatorClient
	previousChunkClient := httpClientsRegistry.chunkHTTPClient
	httpClientsRegistry.pooledTransferClient = peerTransferClient
	httpClientsRegistry.pooledCoordinatorClient = peerCoordinatorClient
	httpClientsRegistry.chunkHTTPClient = peerChunkClient
	httpClientsRegistry.peerTLSMutex.Unlock()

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
func (httpClientRegistry *DeviceRegistry) TransferHTTPClient() *http.Client {
	// Fall back to the default client when no registry is active.
	if httpClientRegistry == nil {
		return transferHTTPClient
	}

	httpClientRegistry.peerTLSMutex.RLock()
	activePeerClient := httpClientRegistry.pooledTransferClient
	httpClientRegistry.peerTLSMutex.RUnlock()
	if activePeerClient == nil {
		return transferHTTPClient
	}

	return activePeerClient
}

// Rabindra Neupane
// ChunkRetrievalHTTPClient returns the pooled mTLS HTTP client for peer chunk downloads.
func (httpClientRegistry *DeviceRegistry) ChunkRetrievalHTTPClient() *http.Client {
	// Use the default chunk client when no registry is active.
	if httpClientRegistry == nil {
		return chunkRetrievalClient
	}

	httpClientRegistry.peerTLSMutex.RLock()
	activePeerClient := httpClientRegistry.chunkHTTPClient
	httpClientRegistry.peerTLSMutex.RUnlock()
	if activePeerClient == nil {
		return chunkRetrievalClient
	}

	return activePeerClient
}

// Rabindra Neupane
// CoordinatorHTTPClient returns the pooled mTLS HTTP client for coordinator calls.
func (httpClientRegistry *DeviceRegistry) CoordinatorHTTPClient() *http.Client {
	// Use the default coordinator client when no registry is active.
	if httpClientRegistry == nil {
		return coordinatorHTTPClient
	}

	httpClientRegistry.peerTLSMutex.RLock()
	activePeerClient := httpClientRegistry.pooledCoordinatorClient
	httpClientRegistry.peerTLSMutex.RUnlock()
	if activePeerClient == nil {
		return coordinatorHTTPClient
	}

	return activePeerClient
}

// Rabindra Neupane
// bootstrapTLSHTTPClient builds a short-lived TLS client for pairing and ping checks while pinning the CA fingerprint.
func bootstrapTLSHTTPClient(peerExpectedFingerprint string, requestTimeoutDuration time.Duration, pinnedCertificateOut **x509.Certificate) *http.Client {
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
				VerifyPeerCertificate: func(peerRawCertificates [][]byte, _ [][]*x509.Certificate) error {
					if len(peerRawCertificates) == 0 {
						return fmt.Errorf("peer presented no TLS certificate")
					}

					// Parse every certificate supplied by the bootstrap server.
					peerParsedCertificates := make([]*x509.Certificate, 0, len(peerRawCertificates))
					for _, peerRawBytes := range peerRawCertificates {
						peerParsedCertificate, certificateParseError := x509.ParseCertificate(peerRawBytes)
						if certificateParseError != nil {
							return fmt.Errorf("parse peer certificate: %w", certificateParseError)
						}
						peerParsedCertificates = append(peerParsedCertificates, peerParsedCertificate)
					}

					// Reject an expired or not-yet-valid bootstrap leaf certificate.
					peerLeafCertificate := peerParsedCertificates[0]
					peerCurrentTime := time.Now()
					if peerCurrentTime.Before(peerLeafCertificate.NotBefore) || peerCurrentTime.After(peerLeafCertificate.NotAfter) {
						return fmt.Errorf("peer certificate is outside validity period")
					}

					/*
						Find the CA included in the presented chain. During the earliest
						bootstrap case the leaf may itself be the self-signed certificate.
					*/
					var peerRootCA *x509.Certificate
					for _, peerCandidateCertificate := range peerParsedCertificates {
						if peerCandidateCertificate.IsCA {
							peerRootCA = peerCandidateCertificate
							break
						}
					}

					if peerRootCA == nil && peerLeafCertificate.IsCA {
						peerRootCA = peerLeafCertificate
					}

					/*
						A pinned coordinator must present a CA certificate so its
						fingerprint can be compared. An unpinned first pairing can
						continue without a CA only because the user-supplied pairing
						code is establishing the initial trust relationship.
					*/
					if peerRootCA == nil {
						if peerExpectedFingerprint != "" {
							return fmt.Errorf("coordinator did not present CA certificate for fingerprint verification")
						}
						return nil
					}

					// Verify that the leaf actually chains to the presented CA.
					if chainVerifyError := verifyPeerIssuer(peerLeafCertificate, peerRootCA, peerCurrentTime); chainVerifyError != nil {
						return fmt.Errorf("coordinator certificate chain invalid: %w", chainVerifyError)
					}

					// Refuse a changed CA unless the user explicitly re-pairs the device.
					peerActualFingerprint := certFingerprintSHA256(peerRootCA)
					if peerExpectedFingerprint != "" && peerActualFingerprint != peerExpectedFingerprint {
						return &coordinatorRequestError{
							Code:       coordinatorIdentityChanged,
							Message:    "coordinator CA fingerprint changed; enter a new pairing code to trust it",
							StatusCode: http.StatusUnauthorized,
						}
					}

					// Return the observed CA so registration can compare it with coordinator metadata.
					if pinnedCertificateOut != nil {
						*pinnedCertificateOut = peerRootCA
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
// authenticatePeerMTLS verifies the client certificate and checks that the device has not been revoked.
func authenticatePeerMTLS(peerMTLSRegistry *DeviceRegistry, peerMTLSRequest *http.Request, expectedDeviceID string) (string, error) {
	// Refuse peer authentication when the registry cannot check the device.
	if peerMTLSRegistry == nil {
		return "", fmt.Errorf("device registry unavailable")
	}

	// Extract the device identity only from the certificate chain already verified by TLS.
	certificateDeviceID, peerCertificateValid := VerifiedPeerDeviceID(peerMTLSRequest)
	if !peerCertificateValid {
		return "", fmt.Errorf("valid mutual TLS client certificate required")
	}

	// Some transfer operations additionally require one specific expected sender identity.
	if expectedDeviceID != "" && certificateDeviceID != expectedDeviceID {
		return "", fmt.Errorf("sender device identity does not match authenticated mTLS certificate")
	}

	// mTLS proves certificate identity; registry authorization determines whether that identity is still trusted.
	if !peerMTLSRegistry.IsDeviceAuthorized(certificateDeviceID) {
		return "", fmt.Errorf("device %s is not authorized or has been revoked", certificateDeviceID)
	}

	return certificateDeviceID, nil
}

// Rabindra Neupane
// CAFingerprint returns the SHA-256 fingerprint of the trusted Coordinator Root CA.
func (caFingerprintRegistry *DeviceRegistry) CAFingerprint() string {
	// Return an empty fingerprint when no registry is active.
	if caFingerprintRegistry == nil {
		return ""
	}

	caFingerprintRegistry.peerTLSMutex.RLock()
	peerCAFingerprint := caFingerprintRegistry.registryCAFingerprint
	caFingerprintRegistry.peerTLSMutex.RUnlock()
	return peerCAFingerprint
}
