//go:build !windows

// Author: Rabindra Neupane
package network

// Rabindra Neupane
// protectLocalSecret duplicates secret bytes unchanged on POSIX hosts protected by 0600 file modes.
func protectLocalSecret(plaintext []byte) ([]byte, error) {
	return cloneSecretBytes(plaintext), nil
}

// Rabindra Neupane
// unprotectLocalSecret returns an isolated copy of stored secret bytes on non-Windows platforms.
func unprotectLocalSecret(storedBytes []byte) ([]byte, error) {
	return cloneSecretBytes(storedBytes), nil
}

func cloneSecretBytes(src []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	dup := make([]byte, len(src))
	copy(dup, src)
	return dup
}
