// Author: Rabindra Neupane
//
// ECDSA P-256 certificate authority management, peer CSR/certificate issuance,
// bootstrap TLS pinning, pooled mTLS HTTP clients, and peer identity validation.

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
	bootstrapServerName     = "filesync-bootstrap.internal"
	deviceURIPrefix         = "urn:filesync:device:"
	coordinatorCertLifetime = 5 * 365 * 24 * time.Hour
	peerCertLifetime        = 24 * time.Hour
	peerRenewBefore         = 12 * time.Hour
	caFileName              = "ca-cert.pem"
	caKeyName               = "ca-key.pem"
	peerFileName            = "peer-cert.pem"
	peerKeyName             = "peer-key.pem"
	savedCertFile           = "client-ca-cert.pem"
	savedClientFile         = "client-peer-cert.pem"
	deviceFileName          = ".filesync-device.json"
)

// defaultSecurityDirectory resolves and secures the per-user FileSync config dir.
func defaultSecurityDirectory() (string, error) {
	userCfgBase, cfgDirErr := os.UserConfigDir()
	if cfgDirErr != nil {
		return "", fmt.Errorf("resolve user config directory: %w", cfgDirErr)
	}
	secFolderDir := filepath.Join(userCfgBase, "FileSync")
	if mkdirErr := os.MkdirAll(secFolderDir, 0700); mkdirErr != nil {
		return "", fmt.Errorf("create FileSync config directory: %w", mkdirErr)
	}
	_ = os.Chmod(secFolderDir, 0700)
	return secFolderDir, nil
}

// writeProtectedFile atomically writes rawSecretBytes (optionally DPAPI-sealed)
// to destFilePath with 0600 permissions.
func writeProtectedFile(destFilePath string, rawSecretBytes []byte, encryptAtRest bool) error {
	parentSecDir := filepath.Dir(destFilePath)
	if mkdirErr := os.MkdirAll(parentSecDir, 0700); mkdirErr != nil {
		return mkdirErr
	}
	_ = os.Chmod(parentSecDir, 0700)

	bytesToPersist := rawSecretBytes
	if encryptAtRest {
		var protectErr error
		bytesToPersist, protectErr = protectLocalSecret(rawSecretBytes)
		if protectErr != nil {
			return protectErr
		}
	}

	stagedTempFile, tempCreateErr := os.CreateTemp(parentSecDir, ".filesync-sec-*.tmp")
	if tempCreateErr != nil {
		return tempCreateErr
	}
	defer os.Remove(stagedTempFile.Name())

	if chmodErr := stagedTempFile.Chmod(0600); chmodErr != nil {
		stagedTempFile.Close()
		return chmodErr
	}
	if _, writeErr := stagedTempFile.Write(bytesToPersist); writeErr != nil {
		stagedTempFile.Close()
		return writeErr
	}
	if closeErr := stagedTempFile.Close(); closeErr != nil {
		return closeErr
	}
	if renameErr := os.Rename(stagedTempFile.Name(), destFilePath); renameErr != nil {
		return renameErr
	}
	_ = os.Chmod(destFilePath, 0600)
	return nil
}

// readProtectedFile loads diskFilePath and decrypts it when decryptAtRest is true.
func readProtectedFile(diskFilePath string, decryptAtRest bool) ([]byte, error) {
	storedByteSlice, fileReadErr := os.ReadFile(diskFilePath)
	if fileReadErr != nil {
		return nil, fileReadErr
	}
	if !decryptAtRest {
		return storedByteSlice, nil
	}
	return unprotectLocalSecret(storedByteSlice)
}

// randomCertSerial generates a positive random 128-bit X.509 serial number.
func randomCertSerial() (*big.Int, error) {
	serialUpperBound := new(big.Int).Lsh(big.NewInt(1), 128)
	serialBigInt, randErr := rand.Int(rand.Reader, serialUpperBound)
	if randErr != nil {
		return nil, randErr
	}
	if serialBigInt.Sign() <= 0 {
		serialBigInt.SetInt64(1)
	}
	return serialBigInt, nil
}

// certFingerprintSHA256 returns the lowercase hex SHA-256 digest of x509CertPtr.
func certFingerprintSHA256(x509CertPtr *x509.Certificate) string {
	if x509CertPtr == nil {
		return ""
	}
	rawDigestArr := sha256.Sum256(x509CertPtr.Raw)
	return hex.EncodeToString(rawDigestArr[:])
}

// isHexToken checks that tokenStr is lowercase hex encoding expectedByteLen bytes.
func isHexToken(tokenStr string, expectedByteLen int) bool {
	decodedBytes, hexErr := hex.DecodeString(tokenStr)
	return hexErr == nil && len(decodedBytes) == expectedByteLen && tokenStr == strings.ToLower(tokenStr)
}

// encodePrivateKey marshals ecPrivateKey into an EC PRIVATE KEY PEM block.
func encodePrivateKey(ecPrivateKey *ecdsa.PrivateKey) ([]byte, error) {
	derKeyBytes, marshalErr := x509.MarshalECPrivateKey(ecPrivateKey)
	if marshalErr != nil {
		return nil, marshalErr
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: derKeyBytes}), nil
}

// decodePrivateKey parses a P-256 ECDSA private key from PEM bytes.
func decodePrivateKey(rawPemBytes []byte) (*ecdsa.PrivateKey, error) {
	pemBlockPtr, _ := pem.Decode(rawPemBytes)
	if pemBlockPtr == nil || pemBlockPtr.Type != "EC PRIVATE KEY" {
		return nil, fmt.Errorf("invalid EC private key PEM")
	}
	ecPrivateKey, parseErr := x509.ParseECPrivateKey(pemBlockPtr.Bytes)
	if parseErr != nil {
		return nil, parseErr
	}
	if ecPrivateKey.Curve != elliptic.P256() {
		return nil, fmt.Errorf("expected ECDSA P-256 private key")
	}
	return ecPrivateKey, nil
}

// encodeCertPEM wraps DER certificate bytes into a CERTIFICATE PEM block.
func encodeCertPEM(derCertBytes []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derCertBytes})
}

// decodeCertPEM parses a single X.509 certificate from PEM bytes.
func decodeCertPEM(rawPemBytes []byte) (*x509.Certificate, error) {
	pemBlockPtr, _ := pem.Decode(rawPemBytes)
	if pemBlockPtr == nil || pemBlockPtr.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("invalid certificate PEM")
	}
	return x509.ParseCertificate(pemBlockPtr.Bytes)
}

// appendUniqueIP appends candidateIp to ipList only if non-nil and not already present.
func appendUniqueIP(ipList []net.IP, candidateIp net.IP) []net.IP {
	if candidateIp == nil {
		return ipList
	}
	for _, existingIp := range ipList {
		if existingIp.Equal(candidateIp) {
			return ipList
		}
	}
	return append(ipList, candidateIp)
}

// buildTrustPool constructs a single-CA CertPool from rootCertPtr.
func buildTrustPool(rootCertPtr *x509.Certificate) *x509.CertPool {
	if rootCertPtr == nil {
		return nil
	}
	caTrustPool := x509.NewCertPool()
	caTrustPool.AddCert(rootCertPtr)
	return caTrustPool
}

// verifyPeerIssuer validates leafCertPtr against caCertPtr at checkTimeStamp.
func verifyPeerIssuer(leafCertPtr, caCertPtr *x509.Certificate, checkTimeStamp time.Time) error {
	if leafCertPtr == nil || caCertPtr == nil {
		return errors.New("missing certificate or CA")
	}
	caTrustPool := x509.NewCertPool()
	caTrustPool.AddCert(caCertPtr)
	_, verifyErr := leafCertPtr.Verify(x509.VerifyOptions{
		Roots:       caTrustPool,
		CurrentTime: checkTimeStamp,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	return verifyErr
}

// readCertificateIdentity extracts the 16-byte device ID only when both CN
// and URI SAN agree on the same valid FileSync device identifier.
func readCertificateIdentity(leafCertPtr *x509.Certificate) (string, bool) {
	if leafCertPtr == nil {
		return "", false
	}
	subjectCnStr := leafCertPtr.Subject.CommonName
	if !isHexToken(subjectCnStr, 16) {
		return "", false
	}
	expectedUriStr := deviceURIPrefix + subjectCnStr
	for _, sanUriPtr := range leafCertPtr.URIs {
		if sanUriPtr != nil && sanUriPtr.String() == expectedUriStr {
			return subjectCnStr, true
		}
	}
	return "", false
}

// VerifiedPeerDeviceID returns the authenticated device ID from inboundHttpReq's
// verified mTLS certificate chain.
func VerifiedPeerDeviceID(inboundHttpReq *http.Request) (string, bool) {
	if inboundHttpReq == nil || inboundHttpReq.TLS == nil || len(inboundHttpReq.TLS.VerifiedChains) == 0 || len(inboundHttpReq.TLS.VerifiedChains[0]) == 0 {
		return "", false
	}
	return readCertificateIdentity(inboundHttpReq.TLS.VerifiedChains[0][0])
}

// ensureCoordinatorCA loads a valid Coordinator Root CA from secFolderDir or
// generates and persists a fresh ECDSA P-256 Root CA.
func ensureCoordinatorCA(secFolderDir string) (*x509.Certificate, *ecdsa.PrivateKey, string, string, error) {
	caCertPath := filepath.Join(secFolderDir, caFileName)
	caKeyPath := filepath.Join(secFolderDir, caKeyName)

	loadedCertPem, certReadErr := readProtectedFile(caCertPath, false)
	loadedKeyPem, keyReadErr := readProtectedFile(caKeyPath, true)
	if certReadErr == nil && keyReadErr == nil {
		parsedCaCert, certParseErr := decodeCertPEM(loadedCertPem)
		parsedCaKey, keyParseErr := decodePrivateKey(loadedKeyPem)
		if certParseErr == nil && keyParseErr == nil && parsedCaCert.IsCA && time.Now().Add(30*24*time.Hour).Before(parsedCaCert.NotAfter) {
			return parsedCaCert, parsedCaKey, string(loadedCertPem), certFingerprintSHA256(parsedCaCert), nil
		}
	}

	caPrivateKey, keyGenErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenErr != nil {
		return nil, nil, "", "", fmt.Errorf("generate coordinator CA key: %w", keyGenErr)
	}
	serialBigInt, serialErr := randomCertSerial()
	if serialErr != nil {
		return nil, nil, "", "", serialErr
	}

	nowStamp := time.Now()
	caTemplate := x509.Certificate{
		SerialNumber: serialBigInt,
		Subject: pkix.Name{
			CommonName:   "FileSync Coordinator Root CA",
			Organization: []string{"FileSync"},
		},
		NotBefore:             nowStamp.Add(-5 * time.Minute),
		NotAfter:              nowStamp.Add(coordinatorCertLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}

	derCaBytes, createErr := x509.CreateCertificate(rand.Reader, &caTemplate, &caTemplate, &caPrivateKey.PublicKey, caPrivateKey)
	if createErr != nil {
		return nil, nil, "", "", fmt.Errorf("create coordinator CA certificate: %w", createErr)
	}
	parsedCaCert, parseErr := x509.ParseCertificate(derCaBytes)
	if parseErr != nil {
		return nil, nil, "", "", parseErr
	}
	encodedKeyPem, keyEncErr := encodePrivateKey(caPrivateKey)
	if keyEncErr != nil {
		return nil, nil, "", "", keyEncErr
	}

	encodedCertPem := encodeCertPEM(derCaBytes)
	if writeKeyErr := writeProtectedFile(caKeyPath, encodedKeyPem, true); writeKeyErr != nil {
		return nil, nil, "", "", writeKeyErr
	}
	if writeCertErr := writeProtectedFile(caCertPath, encodedCertPem, false); writeCertErr != nil {
		return nil, nil, "", "", writeCertErr
	}
	return parsedCaCert, caPrivateKey, string(encodedCertPem), certFingerprintSHA256(parsedCaCert), nil
}

// ensurePeerKeys loads the local P-256 peer private key or generates a new one.
func ensurePeerKeys(secFolderDir string) (*ecdsa.PrivateKey, error) {
	peerKeyPath := filepath.Join(secFolderDir, peerKeyName)
	if storedKeyBytes, readErr := readProtectedFile(peerKeyPath, true); readErr == nil {
		if parsedPeerKey, parseErr := decodePrivateKey(storedKeyBytes); parseErr == nil {
			return parsedPeerKey, nil
		}
	}

	newPeerKey, keyGenErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenErr != nil {
		return nil, fmt.Errorf("generate peer private key: %w", keyGenErr)
	}
	encodedKeyPem, encErr := encodePrivateKey(newPeerKey)
	if encErr != nil {
		return nil, encErr
	}
	if writeErr := writeProtectedFile(peerKeyPath, encodedKeyPem, true); writeErr != nil {
		return nil, writeErr
	}
	return newPeerKey, nil
}

// createPeerCSR builds a signed PEM certificate request containing peerDeviceID,
// peerDisplayName, and local IP SANs.
func createPeerCSR(peerPrivateKey *ecdsa.PrivateKey, peerDeviceID, peerDisplayName, peerLocalIp string) ([]byte, error) {
	subjectCnStr := peerDeviceID
	if subjectCnStr == "" {
		subjectCnStr = "pending-device"
	}

	var sanIpList []net.IP
	if parsedIp := net.ParseIP(strings.TrimSpace(peerLocalIp)); parsedIp != nil {
		sanIpList = appendUniqueIP(sanIpList, parsedIp)
	}
	sanIpList = appendUniqueIP(sanIpList, net.ParseIP("127.0.0.1"))
	sanIpList = appendUniqueIP(sanIpList, net.ParseIP("::1"))

	sanDnsList := []string{"localhost"}
	if cleanName := strings.TrimSpace(peerDisplayName); cleanName != "" && !strings.ContainsAny(cleanName, " \t\r\n/\\") {
		sanDnsList = append(sanDnsList, cleanName)
	}

	var sanUriList []*url.URL
	if peerDeviceID != "" {
		if parsedUri, uriErr := url.Parse(deviceURIPrefix + peerDeviceID); uriErr == nil {
			sanUriList = []*url.URL{parsedUri}
		}
	}

	csrTmpl := x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   subjectCnStr,
			Organization: []string{"FileSync Peer"},
		},
		DNSNames:    sanDnsList,
		IPAddresses: sanIpList,
		URIs:        sanUriList,
	}
	derCsrBytes, csrErr := x509.CreateCertificateRequest(rand.Reader, &csrTmpl, peerPrivateKey)
	if csrErr != nil {
		return nil, csrErr
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: derCsrBytes}), nil
}

// signPeerCSR validates csrPemBytes and issues a 24-hour dual-purpose peer
// certificate bound to assignedDeviceID.
func signPeerCSR(caCertPtr *x509.Certificate, caPrivateKey *ecdsa.PrivateKey, csrPemBytes []byte, assignedDeviceID, detectedIpStr, peerDisplayName string) (string, *x509.Certificate, error) {
	if caCertPtr == nil || caPrivateKey == nil {
		return "", nil, fmt.Errorf("coordinator CA is unavailable")
	}
	if !isHexToken(assignedDeviceID, 16) {
		return "", nil, fmt.Errorf("invalid assigned device ID for peer certificate")
	}

	csrBlockPtr, _ := pem.Decode(csrPemBytes)
	if csrBlockPtr == nil || csrBlockPtr.Type != "CERTIFICATE REQUEST" {
		return "", nil, fmt.Errorf("invalid certificate signing request")
	}
	parsedCsr, csrParseErr := x509.ParseCertificateRequest(csrBlockPtr.Bytes)
	if csrParseErr != nil {
		return "", nil, fmt.Errorf("parse CSR: %w", csrParseErr)
	}
	if sigErr := parsedCsr.CheckSignature(); sigErr != nil {
		return "", nil, fmt.Errorf("invalid CSR signature: %w", sigErr)
	}

	pubEcKey, isEcKey := parsedCsr.PublicKey.(*ecdsa.PublicKey)
	if !isEcKey || pubEcKey.Curve != elliptic.P256() {
		return "", nil, fmt.Errorf("CSR must use an ECDSA P-256 key")
	}
	serialBigInt, serialErr := randomCertSerial()
	if serialErr != nil {
		return "", nil, serialErr
	}

	var sanIpList []net.IP
	if parsedIp := net.ParseIP(strings.TrimSpace(detectedIpStr)); parsedIp != nil {
		sanIpList = appendUniqueIP(sanIpList, parsedIp)
	}
	sanIpList = appendUniqueIP(sanIpList, net.ParseIP("127.0.0.1"))
	sanIpList = appendUniqueIP(sanIpList, net.ParseIP("::1"))

	sanDnsList := []string{"localhost"}
	if cleanName := strings.TrimSpace(peerDisplayName); cleanName != "" && !strings.ContainsAny(cleanName, " \t\r\n/\\") {
		sanDnsList = append(sanDnsList, cleanName)
	}
	devUriPtr, uriErr := url.Parse(deviceURIPrefix + assignedDeviceID)
	if uriErr != nil {
		return "", nil, uriErr
	}

	nowStamp := time.Now()
	leafTmpl := x509.Certificate{
		SerialNumber: serialBigInt,
		Subject: pkix.Name{
			CommonName:   assignedDeviceID,
			Organization: []string{"FileSync Peer"},
		},
		NotBefore:             nowStamp.Add(-5 * time.Minute),
		NotAfter:              nowStamp.Add(peerCertLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              sanDnsList,
		IPAddresses:           sanIpList,
		URIs:                  []*url.URL{devUriPtr},
	}

	derLeafBytes, createErr := x509.CreateCertificate(rand.Reader, &leafTmpl, caCertPtr, pubEcKey, caPrivateKey)
	if createErr != nil {
		return "", nil, fmt.Errorf("sign peer certificate: %w", createErr)
	}
	parsedLeafCert, parseErr := x509.ParseCertificate(derLeafBytes)
	if parseErr != nil {
		return "", nil, parseErr
	}
	return string(encodeCertPEM(derLeafBytes)), parsedLeafCert, nil
}

// generateBootstrapCertificate creates an ephemeral self-signed certificate
// used only for /ping and initial pairing before CA enrollment.
func generateBootstrapCertificate() (tls.Certificate, error) {
	tempEcKey, keyGenErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyGenErr != nil {
		return tls.Certificate{}, keyGenErr
	}
	serialBigInt, serialErr := randomCertSerial()
	if serialErr != nil {
		return tls.Certificate{}, serialErr
	}

	sanIpList := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if localIpStr, ipErr := GetLocalIP(); ipErr == nil {
		sanIpList = appendUniqueIP(sanIpList, net.ParseIP(localIpStr))
	}

	nowStamp := time.Now()
	bootTmpl := x509.Certificate{
		SerialNumber:          serialBigInt,
		Subject:               pkix.Name{CommonName: "FileSync Unpaired Bootstrap"},
		NotBefore:             nowStamp.Add(-5 * time.Minute),
		NotAfter:              nowStamp.Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           sanIpList,
	}

	derBootBytes, createErr := x509.CreateCertificate(rand.Reader, &bootTmpl, &bootTmpl, &tempEcKey.PublicKey, tempEcKey)
	if createErr != nil {
		return tls.Certificate{}, createErr
	}
	parsedLeafCert, parseErr := x509.ParseCertificate(derBootBytes)
	if parseErr != nil {
		return tls.Certificate{}, parseErr
	}
	return tls.Certificate{
		Certificate: [][]byte{derBootBytes},
		PrivateKey:  tempEcKey,
		Leaf:        parsedLeafCert,
	}, nil
}

// buildPeerCertificate pairs peerCertPem with peerPrivateKey and appends caCertPtr.
func buildPeerCertificate(peerCertPem string, caCertPtr *x509.Certificate, peerPrivateKey *ecdsa.PrivateKey) (tls.Certificate, *x509.Certificate, error) {
	parsedLeafCert, parseErr := decodeCertPEM([]byte(peerCertPem))
	if parseErr != nil {
		return tls.Certificate{}, nil, parseErr
	}
	if peerPrivateKey == nil {
		return tls.Certificate{}, nil, fmt.Errorf("peer private key is unavailable")
	}

	pubEcKey, isEcKey := parsedLeafCert.PublicKey.(*ecdsa.PublicKey)
	if !isEcKey || !pubEcKey.Equal(&peerPrivateKey.PublicKey) {
		return tls.Certificate{}, nil, fmt.Errorf("peer certificate does not match local private key")
	}

	rawCertChain := [][]byte{parsedLeafCert.Raw}
	if caCertPtr != nil {
		rawCertChain = append(rawCertChain, caCertPtr.Raw)
	}
	return tls.Certificate{
		Certificate: rawCertChain,
		PrivateKey:  peerPrivateKey,
		Leaf:        parsedLeafCert,
	}, parsedLeafCert, nil
}

// ServerTLSConfig returns a TLS config that switches between bootstrap pairing
// and strict mTLS per handshake SNI.
func (registryRef *DeviceRegistry) ServerTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		GetConfigForClient: func(clientHelloPtr *tls.ClientHelloInfo) (*tls.Config, error) {
			return registryRef.buildClientTLS(clientHelloPtr), nil
		},
	}
}

// buildClientTLS chooses mTLS or bootstrap TLS settings based on clientHelloPtr.ServerName.
func (registryRef *DeviceRegistry) buildClientTLS(clientHelloPtr *tls.ClientHelloInfo) *tls.Config {
	wantsBootHandshake := clientHelloPtr != nil && clientHelloPtr.ServerName == bootstrapServerName
	if registryRef == nil {
		bootCert, bootErr := generateBootstrapCertificate()
		if bootErr != nil {
			return &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert}
		}
		if wantsBootHandshake {
			return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{bootCert}, ClientAuth: tls.NoClientCert}
		}
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{bootCert}, ClientAuth: tls.RequireAndVerifyClientCert}
	}

	registryRef.peerTLSMutex.RLock()
	caTrustPool := registryRef.coordinatorTrustPool
	activeTlsCert := registryRef.localTLSCertificate
	hasSignedCert := len(activeTlsCert.Certificate) > 0
	bootTlsCert := registryRef.bootstrapTLSCertificate
	registryRef.peerTLSMutex.RUnlock()

	if !hasSignedCert {
		activeTlsCert = bootTlsCert
	}
	if wantsBootHandshake {
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{activeTlsCert}, ClientAuth: tls.NoClientCert}
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{activeTlsCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caTrustPool,
	}
}

// initTLSState restores persistent keys and certificates from securityConfigDirectory.
func (registryRef *DeviceRegistry) initTLSState() error {
	peerPrivateKey, keyErr := ensurePeerKeys(registryRef.securityConfigDirectory)
	if keyErr != nil {
		return keyErr
	}
	bootTlsCert, bootErr := generateBootstrapCertificate()
	if bootErr != nil {
		return bootErr
	}

	registryRef.peerTLSMutex.Lock()
	registryRef.localPeerKey = peerPrivateKey
	registryRef.bootstrapTLSCertificate = bootTlsCert
	registryRef.peerTLSMutex.Unlock()

	if caPemBytes, caReadErr := readProtectedFile(filepath.Join(registryRef.securityConfigDirectory, caFileName), false); caReadErr == nil {
		if parsedCaCert, caParseErr := decodeCertPEM(caPemBytes); caParseErr == nil && parsedCaCert.IsCA {
			caFingerprintHex := certFingerprintSHA256(parsedCaCert)
			if registryRef.currentDeviceSettings.CAFingerprint == "" || caFingerprintHex == registryRef.currentDeviceSettings.CAFingerprint {
				registryRef.peerTLSMutex.Lock()
				registryRef.coordinatorRootCert = parsedCaCert
				registryRef.coordinatorCertificatePEM = string(caPemBytes)
				registryRef.registryCAFingerprint = caFingerprintHex
				registryRef.coordinatorTrustPool = buildTrustPool(parsedCaCert)
				registryRef.peerTLSMutex.Unlock()
			}
		}
	}

	if registryRef.currentDeviceSettings.Coordinator {
		if pkiErr := registryRef.ensurePKILocked(); pkiErr != nil {
			return pkiErr
		}
	} else {
		registryRef.peerTLSMutex.RLock()
		caCertPtr := registryRef.coordinatorRootCert
		registryRef.peerTLSMutex.RUnlock()
		if caCertPtr != nil {
			if peerPemBytes, peerReadErr := readProtectedFile(filepath.Join(registryRef.securityConfigDirectory, peerFileName), false); peerReadErr == nil {
				if tlsCertPair, leafCertPtr, buildErr := buildPeerCertificate(string(peerPemBytes), caCertPtr, peerPrivateKey); buildErr == nil {
					if verifyPeerIssuer(leafCertPtr, caCertPtr, time.Now()) == nil {
						if certDevID, hasDevID := readCertificateIdentity(leafCertPtr); hasDevID && (registryRef.currentDeviceSettings.DeviceID == "" || certDevID == registryRef.currentDeviceSettings.DeviceID) {
							registryRef.peerTLSMutex.Lock()
							registryRef.localPeerCertificate = leafCertPtr
							registryRef.localTLSCertificate = tlsCertPair
							registryRef.peerTLSMutex.Unlock()
						}
					}
				}
			}
		}
	}

	registryRef.rebuildHTTPClients()
	return nil
}

// ensurePKILocked prepares the coordinator CA and signs or renews the
// coordinator node's own peer certificate when needed.
func (registryRef *DeviceRegistry) ensurePKILocked() error {
	caCertPtr, caPrivateKey, caPemStr, caFingerprintHex, caLoadErr := ensureCoordinatorCA(registryRef.securityConfigDirectory)
	if caLoadErr != nil {
		return caLoadErr
	}

	registryRef.peerTLSMutex.Lock()
	registryRef.coordinatorRootCert = caCertPtr
	registryRef.coordinatorSigningKey = caPrivateKey
	registryRef.coordinatorCertificatePEM = caPemStr
	registryRef.registryCAFingerprint = caFingerprintHex
	registryRef.coordinatorTrustPool = buildTrustPool(caCertPtr)
	peerPrivateKey := registryRef.localPeerKey
	currentLeafCert := registryRef.localPeerCertificate
	registryRef.peerTLSMutex.Unlock()

	localDevID := registryRef.currentDeviceSettings.DeviceID
	localIpStr, _ := GetLocalIP()
	if localDevID != "" && peerPrivateKey != nil {
		needsRenewal := currentLeafCert == nil || time.Now().Add(peerRenewBefore).After(currentLeafCert.NotAfter)
		if !needsRenewal {
			if certDevID, hasDevID := readCertificateIdentity(currentLeafCert); !hasDevID || certDevID != localDevID {
				needsRenewal = true
			}
		}
		if needsRenewal {
			csrPemBytes, csrErr := createPeerCSR(peerPrivateKey, localDevID, registryRef.currentDisplayName, localIpStr)
			if csrErr != nil {
				return csrErr
			}
			leafPemStr, leafCertPtr, signErr := signPeerCSR(caCertPtr, caPrivateKey, csrPemBytes, localDevID, localIpStr, registryRef.currentDisplayName)
			if signErr != nil {
				return signErr
			}
			if writeErr := writeProtectedFile(filepath.Join(registryRef.securityConfigDirectory, peerFileName), []byte(leafPemStr), false); writeErr != nil {
				return writeErr
			}
			tlsCertPair, _, buildErr := buildPeerCertificate(leafPemStr, caCertPtr, peerPrivateKey)
			if buildErr != nil {
				return buildErr
			}
			registryRef.peerTLSMutex.Lock()
			registryRef.localPeerCertificate = leafCertPtr
			registryRef.localTLSCertificate = tlsCertPair
			registryRef.peerTLSMutex.Unlock()
		}
	}

	registryRef.rebuildHTTPClients()
	return nil
}

// clearPeerCredentials removes active CA/peer certs from disk and memory.
func (registryRef *DeviceRegistry) clearPeerCredentials() {
	_ = os.Remove(filepath.Join(registryRef.securityConfigDirectory, caFileName))
	_ = os.Remove(filepath.Join(registryRef.securityConfigDirectory, peerFileName))
	registryRef.peerTLSMutex.Lock()
	registryRef.coordinatorRootCert = nil
	registryRef.coordinatorSigningKey = nil
	registryRef.coordinatorCertificatePEM = ""
	registryRef.registryCAFingerprint = ""
	registryRef.coordinatorTrustPool = nil
	registryRef.localPeerCertificate = nil
	registryRef.localTLSCertificate = tls.Certificate{}
	registryRef.peerTLSMutex.Unlock()
	registryRef.rebuildHTTPClients()
}

// backupClientCredentials copies client mTLS certificates to backup filenames.
func (registryRef *DeviceRegistry) backupClientCredentials() {
	if caBytes, readErr := readProtectedFile(filepath.Join(registryRef.securityConfigDirectory, caFileName), false); readErr == nil && len(caBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(registryRef.securityConfigDirectory, savedCertFile), caBytes, false)
	}
	if peerBytes, readErr := readProtectedFile(filepath.Join(registryRef.securityConfigDirectory, peerFileName), false); readErr == nil && len(peerBytes) > 0 {
		_ = writeProtectedFile(filepath.Join(registryRef.securityConfigDirectory, savedClientFile), peerBytes, false)
	}
}

// restoreClientCredentials validates and restores backed-up client mTLS credentials.
func (registryRef *DeviceRegistry) restoreClientCredentials(expectedDevID, expectedCaHash string) bool {
	caBytes, caReadErr := readProtectedFile(filepath.Join(registryRef.securityConfigDirectory, savedCertFile), false)
	peerBytes, peerReadErr := readProtectedFile(filepath.Join(registryRef.securityConfigDirectory, savedClientFile), false)
	if caReadErr != nil || peerReadErr != nil {
		return false
	}
	return registryRef.applyClientCertificates(string(caBytes), expectedCaHash, string(peerBytes), expectedDevID) == nil
}

// clearSavedCredentials removes backed-up client mTLS certificate files.
func (registryRef *DeviceRegistry) clearSavedCredentials() {
	_ = os.Remove(filepath.Join(registryRef.securityConfigDirectory, savedCertFile))
	_ = os.Remove(filepath.Join(registryRef.securityConfigDirectory, savedClientFile))
}

// applyClientCertificates verifies caCertPem and peerCertPem against
// expectedCaHash, localPeerKey, and assignedDevID before persisting them.
func (registryRef *DeviceRegistry) applyClientCertificates(caCertPem, expectedCaHash, peerCertPem, assignedDevID string) error {
	caCertPtr, caParseErr := decodeCertPEM([]byte(caCertPem))
	if caParseErr != nil || !caCertPtr.IsCA {
		return fmt.Errorf("invalid coordinator CA certificate")
	}

	actualCaHash := certFingerprintSHA256(caCertPtr)
	if expectedCaHash != "" && actualCaHash != expectedCaHash {
		return fmt.Errorf("coordinator CA fingerprint mismatch")
	}

	registryRef.peerTLSMutex.RLock()
	peerPrivateKey := registryRef.localPeerKey
	registryRef.peerTLSMutex.RUnlock()
	if peerPrivateKey == nil {
		return fmt.Errorf("local peer private key unavailable")
	}

	tlsCertPair, leafCertPtr, buildErr := buildPeerCertificate(peerCertPem, caCertPtr, peerPrivateKey)
	if buildErr != nil {
		return buildErr
	}
	if issuerErr := verifyPeerIssuer(leafCertPtr, caCertPtr, time.Now()); issuerErr != nil {
		return fmt.Errorf("peer certificate does not verify against coordinator CA: %w", issuerErr)
	}
	certDevID, hasDevID := readCertificateIdentity(leafCertPtr)
	if !hasDevID || certDevID != assignedDevID {
		return fmt.Errorf("peer certificate device identity mismatch")
	}

	if writeCaErr := writeProtectedFile(filepath.Join(registryRef.securityConfigDirectory, caFileName), []byte(caCertPem), false); writeCaErr != nil {
		return writeCaErr
	}
	if writePeerErr := writeProtectedFile(filepath.Join(registryRef.securityConfigDirectory, peerFileName), []byte(peerCertPem), false); writePeerErr != nil {
		return writePeerErr
	}

	registryRef.peerTLSMutex.Lock()
	registryRef.coordinatorRootCert = caCertPtr
	registryRef.coordinatorCertificatePEM = caCertPem
	registryRef.registryCAFingerprint = actualCaHash
	registryRef.coordinatorTrustPool = buildTrustPool(caCertPtr)
	registryRef.localPeerCertificate = leafCertPtr
	registryRef.localTLSCertificate = tlsCertPair
	registryRef.peerTLSMutex.Unlock()
	registryRef.rebuildHTTPClients()
	return nil
}

// needsCertificateRenewal reports whether the current peer cert is absent or
// within peerRenewBefore of expiration.
func (registryRef *DeviceRegistry) needsCertificateRenewal() bool {
	if registryRef == nil {
		return false
	}
	registryRef.peerTLSMutex.RLock()
	leafCertPtr := registryRef.localPeerCertificate
	caCertPtr := registryRef.coordinatorRootCert
	registryRef.peerTLSMutex.RUnlock()
	if leafCertPtr == nil || caCertPtr == nil {
		return true
	}
	return time.Now().Add(peerRenewBefore).After(leafCertPtr.NotAfter)
}

// hasClientCertificate verifies that a valid CA-signed peer certificate is active.
func (registryRef *DeviceRegistry) hasClientCertificate() bool {
	if registryRef == nil {
		return false
	}
	registryRef.peerTLSMutex.RLock()
	leafCertPtr := registryRef.localPeerCertificate
	caCertPtr := registryRef.coordinatorRootCert
	hasCertBytes := len(registryRef.localTLSCertificate.Certificate) > 0
	registryRef.peerTLSMutex.RUnlock()
	if !hasCertBytes || leafCertPtr == nil || caCertPtr == nil {
		return false
	}
	return verifyPeerIssuer(leafCertPtr, caCertPtr, time.Now()) == nil
}

// buildCertificateRequest generates a PEM-encoded CSR for peerDeviceID and peerLocalIp.
func (registryRef *DeviceRegistry) buildCertificateRequest(peerDeviceID, peerLocalIp string) (string, error) {
	registryRef.peerTLSMutex.RLock()
	peerPrivateKey := registryRef.localPeerKey
	registryRef.peerTLSMutex.RUnlock()
	if peerPrivateKey == nil {
		return "", fmt.Errorf("peer private key is unavailable")
	}
	csrPemBytes, csrErr := createPeerCSR(peerPrivateKey, peerDeviceID, registryRef.currentDisplayName, peerLocalIp)
	if csrErr != nil {
		return "", csrErr
	}
	return string(csrPemBytes), nil
}

// ClientTLSConfig builds a client tls.Config using the active CA trust pool
// and local peer certificate.
func (registryRef *DeviceRegistry) ClientTLSConfig() *tls.Config {
	if registryRef == nil {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}
	registryRef.peerTLSMutex.RLock()
	caTrustPool := registryRef.coordinatorTrustPool
	activeTlsCert := registryRef.localTLSCertificate
	registryRef.peerTLSMutex.RUnlock()

	var certSlice []tls.Certificate
	if len(activeTlsCert.Certificate) > 0 {
		certSlice = []tls.Certificate{activeTlsCert}
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      caTrustPool,
		Certificates: certSlice,
	}
}

// newMTLSHTTPClient constructs a pooled HTTP client configured with ClientTLSConfig.
func (registryRef *DeviceRegistry) newMTLSHTTPClient(reqTimeoutSpan time.Duration, maxIdlePerHost int) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: maxIdlePerHost,
			IdleConnTimeout:     90 * time.Second,
			TLSClientConfig:     registryRef.ClientTLSConfig(),
		},
		Timeout: reqTimeoutSpan,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// rebuildHTTPClients swaps pooled transfer, coordinator, and chunk HTTP clients
// after certificate updates and closes idle connections on replaced clients.
func (registryRef *DeviceRegistry) rebuildHTTPClients() {
	if registryRef == nil {
		return
	}
	nextTransferClient := registryRef.newMTLSHTTPClient(2*time.Minute, 16)
	nextCoordClient := registryRef.newMTLSHTTPClient(5*time.Second, 8)
	nextChunkClient := registryRef.newMTLSHTTPClient(10*time.Second, 8)

	registryRef.peerTLSMutex.Lock()
	oldTransferClient := registryRef.pooledTransferClient
	oldCoordClient := registryRef.pooledCoordinatorClient
	oldChunkClient := registryRef.chunkHTTPClient
	registryRef.pooledTransferClient = nextTransferClient
	registryRef.pooledCoordinatorClient = nextCoordClient
	registryRef.chunkHTTPClient = nextChunkClient
	registryRef.peerTLSMutex.Unlock()

	if oldTransferClient != nil {
		oldTransferClient.CloseIdleConnections()
	}
	if oldCoordClient != nil {
		oldCoordClient.CloseIdleConnections()
	}
	if oldChunkClient != nil {
		oldChunkClient.CloseIdleConnections()
	}
}

// TransferHTTPClient returns the pooled mTLS client for file/chunk transfers.
func (registryRef *DeviceRegistry) TransferHTTPClient() *http.Client {
	if registryRef == nil {
		return transferHTTPClient
	}
	registryRef.peerTLSMutex.RLock()
	clientPtr := registryRef.pooledTransferClient
	registryRef.peerTLSMutex.RUnlock()
	if clientPtr == nil {
		return transferHTTPClient
	}
	return clientPtr
}

// ChunkRetrievalHTTPClient returns the pooled mTLS client for chunk pulls.
func (registryRef *DeviceRegistry) ChunkRetrievalHTTPClient() *http.Client {
	if registryRef == nil {
		return chunkRetrievalClient
	}
	registryRef.peerTLSMutex.RLock()
	clientPtr := registryRef.chunkHTTPClient
	registryRef.peerTLSMutex.RUnlock()
	if clientPtr == nil {
		return chunkRetrievalClient
	}
	return clientPtr
}

// CoordinatorHTTPClient returns the pooled mTLS client for coordinator RPCs.
func (registryRef *DeviceRegistry) CoordinatorHTTPClient() *http.Client {
	if registryRef == nil {
		return coordinatorHTTPClient
	}
	registryRef.peerTLSMutex.RLock()
	clientPtr := registryRef.pooledCoordinatorClient
	registryRef.peerTLSMutex.RUnlock()
	if clientPtr == nil {
		return coordinatorHTTPClient
	}
	return clientPtr
}

// CAFingerprint returns the active Coordinator Root CA SHA-256 fingerprint.
func (registryRef *DeviceRegistry) CAFingerprint() string {
	if registryRef == nil {
		return ""
	}
	registryRef.peerTLSMutex.RLock()
	caHashStr := registryRef.registryCAFingerprint
	registryRef.peerTLSMutex.RUnlock()
	return caHashStr
}

// bootstrapTLSHTTPClient builds a short-lived TLS client for initial pairing
// and /ping probes that pins expectedCaHash when provided.
func bootstrapTLSHTTPClient(expectedCaHash string, reqTimeoutSpan time.Duration, outCaCertPtr **x509.Certificate) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS12,
				ServerName:         bootstrapServerName,
				InsecureSkipVerify: true, // Verified manually via VerifyPeerCertificate below.
				VerifyPeerCertificate: func(rawCertChain [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCertChain) == 0 {
						return fmt.Errorf("peer presented no TLS certificate")
					}
					parsedChain := make([]*x509.Certificate, 0, len(rawCertChain))
					for _, rawCertBytes := range rawCertChain {
						parsedCert, parseErr := x509.ParseCertificate(rawCertBytes)
						if parseErr != nil {
							return fmt.Errorf("parse peer certificate: %w", parseErr)
						}
						parsedChain = append(parsedChain, parsedCert)
					}

					leafCertPtr := parsedChain[0]
					nowStamp := time.Now()
					if nowStamp.Before(leafCertPtr.NotBefore) || nowStamp.After(leafCertPtr.NotAfter) {
						return fmt.Errorf("peer certificate is outside validity period")
					}

					var rootCaCert *x509.Certificate
					for _, candidateCert := range parsedChain {
						if candidateCert.IsCA {
							rootCaCert = candidateCert
							break
						}
					}
					if rootCaCert == nil && leafCertPtr.IsCA {
						rootCaCert = leafCertPtr
					}
					if rootCaCert == nil {
						if expectedCaHash != "" {
							return fmt.Errorf("coordinator did not present CA certificate for fingerprint verification")
						}
						return nil
					}

					if chainErr := verifyPeerIssuer(leafCertPtr, rootCaCert, nowStamp); chainErr != nil {
						return fmt.Errorf("coordinator certificate chain invalid: %w", chainErr)
					}
					observedCaHash := certFingerprintSHA256(rootCaCert)
					if expectedCaHash != "" && observedCaHash != expectedCaHash {
						return &coordinatorRequestError{
							Code:       coordinatorIdentityChanged,
							Message:    "coordinator CA fingerprint changed; enter a new pairing code to trust it",
							StatusCode: http.StatusUnauthorized,
						}
					}
					if outCaCertPtr != nil {
						*outCaCertPtr = rootCaCert
					}
					return nil
				},
			},
		},
		Timeout: reqTimeoutSpan,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// authenticatePeerMTLS verifies inboundHttpReq's mTLS client certificate,
// optional expectedDevID, and current coordinator authorization status.
func authenticatePeerMTLS(registryRef *DeviceRegistry, inboundHttpReq *http.Request, expectedDevID string) (string, error) {
	if registryRef == nil {
		return "", fmt.Errorf("device registry unavailable")
	}
	certDevID, hasCert := VerifiedPeerDeviceID(inboundHttpReq)
	if !hasCert {
		return "", fmt.Errorf("valid mutual TLS client certificate required")
	}
	if expectedDevID != "" && certDevID != expectedDevID {
		return "", fmt.Errorf("sender device identity does not match authenticated mTLS certificate")
	}
	if !registryRef.IsDeviceAuthorized(certDevID) {
		return "", fmt.Errorf("device %s is not authorized or has been revoked", certDevID)
	}
	return certDevID, nil
}
