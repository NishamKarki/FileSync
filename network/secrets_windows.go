//go:build windows

// Author: Rabindra Neupane
package network

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Mark Windows-encrypted secrets so old plaintext files can still be read.
const dpapiPrefix = "DPAPIv1:"

// This Windows credential-protection helper was implemented by Rabindra Neupane.
//
// protectLocalSecret encrypts a local credential with Windows DPAPI using the
// current user's profile, then stores the encrypted bytes as base64 text with
// a recognizable prefix.
func protectLocalSecret(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}

	// Wrap the plaintext bytes in a Windows DATA_BLOB for DPAPI.
	inBlob := windows.DataBlob{Size: uint32(len(plaintext)), Data: &plaintext[0]}
	var outBlob windows.DataBlob

	// Encrypt without displaying any Windows UI prompts.
	if err := windows.CryptProtectData(&inBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return nil, fmt.Errorf("DPAPI protect failed: %w", err)
	}

	// DPAPI allocates the returned buffer, so release it after copying/encoding.
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))

	sealed := unsafe.Slice(outBlob.Data, outBlob.Size)

	// Prefix the base64 value so encrypted settings can be distinguished from legacy plaintext.
	return []byte(dpapiPrefix + base64.StdEncoding.EncodeToString(sealed)), nil
}

// This Windows credential-restore helper was implemented by Rabindra Neupane.
//
// unprotectLocalSecret decrypts a DPAPI-protected credential. Older settings
// that do not contain the DPAPI prefix are treated as legacy plaintext and
// returned as an independent copy for backward compatibility.
func unprotectLocalSecret(storedBytes []byte) ([]byte, error) {
	if len(storedBytes) == 0 {
		return nil, nil
	}

	// Preserve compatibility with settings created before DPAPI protection was added.
	if !bytes.HasPrefix(storedBytes, []byte(dpapiPrefix)) {
		dup := make([]byte, len(storedBytes))
		copy(dup, storedBytes)
		return dup, nil
	}

	// Remove the marker and decode the stored DPAPI ciphertext.
	raw, err := base64.StdEncoding.DecodeString(string(storedBytes[len(dpapiPrefix):]))
	if err != nil {
		return nil, fmt.Errorf("decode DPAPI secret: %w", err)
	}

	if len(raw) == 0 {
		return nil, nil
	}

	inBlob := windows.DataBlob{
		Size: uint32(len(raw)),
		Data: &raw[0],
	}
	var outBlob windows.DataBlob

	// Decrypt using the same Windows user profile that protected the secret.
	if err := windows.CryptUnprotectData(&inBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", err)
	}

	// Release the Windows-allocated plaintext buffer after making a Go-owned copy.
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))

	plainSlice := unsafe.Slice(outBlob.Data, outBlob.Size)
	plain := make([]byte, len(plainSlice))
	copy(plain, plainSlice)

	return plain, nil
}
