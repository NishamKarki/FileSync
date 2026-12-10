//go:build !windows

// Author: Rabindra Neupane
package network

// This non-Windows secret handling was implemented by Rabindra Neupane.
//
// protectLocalSecret duplicates the secret bytes unchanged on POSIX systems,
// where access is instead restricted through the protected 0600 settings file.
func protectLocalSecret(plaintext []byte) ([]byte, error) {
	return cloneSecretBytes(plaintext), nil
}

// This non-Windows secret restore helper was implemented by Rabindra Neupane.
//
// unprotectLocalSecret returns an isolated copy of the stored secret bytes so
// callers do not directly reuse the underlying byte slice.
func unprotectLocalSecret(storedBytes []byte) ([]byte, error) {
	return cloneSecretBytes(storedBytes), nil
}

// cloneSecretBytes creates an independent copy of secret data so the returned
// slice does not share backing memory with the original input.
func cloneSecretBytes(src []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	dup := make([]byte, len(src))
	copy(dup, src)
	return dup
}
