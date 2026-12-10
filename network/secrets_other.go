//go:build !windows

// Author: Rabindra Neupane
//
// On non-Windows builds, the secret storage adapter makes independent copies of its byte buffers
// for the caller and the stored representation.

package network

// This non-Windows secret handling was implemented by Rabindra Neupane.
//
// protectLocalSecret duplicates the secret bytes unchanged on POSIX systems,
// where access is instead restricted through the protected 0600 settings file.
func protectLocalSecret(inputPlaintextBytes []byte) ([]byte, error) {
	return cloneSecretBytes(inputPlaintextBytes), nil
}

// This non-Windows secret restore helper was implemented by Rabindra Neupane.
//
// unprotectLocalSecret reports an isolated copy of the stored secret bytes so callers do not
// directly reuse the underlying byte slice.
func unprotectLocalSecret(storedSecretBytes []byte) ([]byte, error) {
	return cloneSecretBytes(storedSecretBytes), nil
}

// cloneSecretBytes sets up an independent copy of secret data so the returned slice does not share
// backing memory with the original input.
func cloneSecretBytes(sourceInputFile []byte) []byte {
	if len(sourceInputFile) == 0 {
		return nil
	}
	copiedSecretBytes := make([]byte, len(sourceInputFile))
	copy(copiedSecretBytes, sourceInputFile)
	return copiedSecretBytes
}
