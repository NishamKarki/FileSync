//go:build !windows

// Author: Rabindra Neupane
//
// POSIX credential storage adapter that clones secret buffers for isolation
// while relying on owner-only filesystem permissions for protection at rest.

package network

// cloneSecretBytes allocates an independent copy of rawSecretSlice, returning
// nil when the input slice is empty.
func cloneSecretBytes(rawSecretSlice []byte) []byte {
	if len(rawSecretSlice) == 0 {
		return nil
	}
	copiedSecretBuf := make([]byte, len(rawSecretSlice))
	copy(copiedSecretBuf, rawSecretSlice)
	return copiedSecretBuf
}

// protectLocalSecret returns an isolated copy of plainSecretBytes on non-Windows
// platforms where file mode restrictions guard the stored credential file.
func protectLocalSecret(plainSecretBytes []byte) ([]byte, error) {
	return cloneSecretBytes(plainSecretBytes), nil
}

// unprotectLocalSecret returns an independent copy of storedSecretBytes on POSIX.
func unprotectLocalSecret(storedSecretBytes []byte) ([]byte, error) {
	return cloneSecretBytes(storedSecretBytes), nil
}
