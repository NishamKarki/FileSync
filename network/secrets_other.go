//go:build !windows

// Author: Rabindra Neupane
package network

// Rabindra Neupane
// protectLocalSecret copies secret bytes unchanged on macOS/Linux where 0600 permissions protect the file.
func protectLocalSecret(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}
	copiedSecret := make([]byte, len(plaintext))
	copy(copiedSecret, plaintext)
	return copiedSecret, nil
}

// Rabindra Neupane
// unprotectLocalSecret returns the secret bytes read from local protected storage.
func unprotectLocalSecret(storedBytes []byte) ([]byte, error) {
	if len(storedBytes) == 0 {
		return nil, nil
	}
	copiedSecret := make([]byte, len(storedBytes))
	copy(copiedSecret, storedBytes)
	return copiedSecret, nil
}
