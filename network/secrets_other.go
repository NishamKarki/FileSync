//go:build !windows

// Author: Rabindra Neupane

// The non-Windows build keeps credential bytes in file-backed storage.
// Copies returned through this adapter can be handled independently by the caller.

package network

// Rabindra Neupane
// protectLocalSecret returns a new buffer for credential storage on POSIX.
// Access to the bytes is restricted by the owner-only file permissions.
func protectLocalSecret(unprotectedSecretBytes []byte) ([]byte, error) {
	return cloneSecretBytes(unprotectedSecretBytes), nil
}

// Rabindra Neupane
// unprotectLocalSecret copies the loaded credential before returning it.
// The caller can modify the result without changing the original file buffer.
func unprotectLocalSecret(storedSecretBytes []byte) ([]byte, error) {
	return cloneSecretBytes(storedSecretBytes), nil
}

// cloneSecretBytes allocates storage independent of the supplied slice.
// An empty input represents an absent credential and returns nil.
func cloneSecretBytes(sourceSecretBytes []byte) []byte {
	if len(sourceSecretBytes) == 0 {
		return nil
	}
	// Allocate an exact-length copy so subsequent writes cannot alias the input.
	isolatedSecretBytes := make([]byte, len(sourceSecretBytes))
	copy(isolatedSecretBytes, sourceSecretBytes)
	return isolatedSecretBytes
}
