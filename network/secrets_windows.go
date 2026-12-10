//go:build windows

// Author: Rabindra Neupane

// The Windows adapter protects private credential bytes with DPAPI.
// The stored format identifies protected values so older files can be read as expected.

package network

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Mark Windows-encrypted secrets so old plaintext files can still be read.
const activeDpapiPrefix = "DPAPIv1:"

// This Windows credential-protection helper was implemented by Rabindra Neupane.
//
// protectLocalSecret encrypts a local credential with Windows DPAPI using the
// current user's profile, then stores the encrypted bytes as base64 text with
// a recognizable prefix.
func protectLocalSecret(localSecretPlaintext []byte) ([]byte, error) {
	if len(localSecretPlaintext) == 0 {
		return nil, nil
	}

	// Wrap the plaintext bytes in a Windows DATA_BLOB for DPAPI.
	activeInBlob := windows.DataBlob{Size: uint32(len(localSecretPlaintext)), Data: &localSecretPlaintext[0]}
	var activeOutBlob windows.DataBlob

	// Encrypt without displaying any Windows UI prompts.
	if cryptProtectError := windows.CryptProtectData(&activeInBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &activeOutBlob); cryptProtectError != nil {
		return nil, fmt.Errorf("DPAPI protect failed: %w", cryptProtectError)
	}

	// DPAPI allocates the returned buffer, so release it after copying/encoding.
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(activeOutBlob.Data)))

	localSecretSealed := unsafe.Slice(activeOutBlob.Data, activeOutBlob.Size)

	// Prefix the base64 value so encrypted settings can be distinguished from legacy plaintext.
	return []byte(activeDpapiPrefix + base64.StdEncoding.EncodeToString(localSecretSealed)), nil
}

// This Windows credential-restore helper was implemented by Rabindra Neupane.
//
// unprotectLocalSecret decrypts a DPAPI-protected credential. Older settings
// that do not contain the DPAPI prefix are treated as legacy plaintext and
// returned as an independent copy for backward compatibility.
func unprotectLocalSecret(activeStoredBytes []byte) ([]byte, error) {
	if len(activeStoredBytes) == 0 {
		return nil, nil
	}

	// Preserve compatibility with settings created before DPAPI protection was added.
	if !bytes.HasPrefix(activeStoredBytes, []byte(activeDpapiPrefix)) {
		localSecretDup := make([]byte, len(activeStoredBytes))
		copy(localSecretDup, activeStoredBytes)
		return localSecretDup, nil
	}

	// Remove the marker and decode the stored DPAPI ciphertext.
	rawInputBytes, decodeStringError := base64.StdEncoding.DecodeString(string(activeStoredBytes[len(activeDpapiPrefix):]))
	if decodeStringError != nil {
		return nil, fmt.Errorf("decode DPAPI secret: %w", decodeStringError)
	}

	if len(rawInputBytes) == 0 {
		return nil, nil
	}

	activeInBlob := windows.DataBlob{
		Size: uint32(len(rawInputBytes)),
		Data: &rawInputBytes[0],
	}
	var activeOutBlob windows.DataBlob

	// Decrypt using the same Windows user profile that protected the secret.
	if cryptUnprotectError := windows.CryptUnprotectData(&activeInBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &activeOutBlob); cryptUnprotectError != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", cryptUnprotectError)
	}

	// Release the Windows-allocated plaintext buffer after making a Go-owned copy.
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(activeOutBlob.Data)))

	activePlainSlice := unsafe.Slice(activeOutBlob.Data, activeOutBlob.Size)
	localSecretPlain := make([]byte, len(activePlainSlice))
	copy(localSecretPlain, activePlainSlice)

	return localSecretPlain, nil
}
