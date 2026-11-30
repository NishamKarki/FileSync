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

// Rabindra Neupane
// protectLocalSecret encrypts a local key with Windows DPAPI for the signed-in user.
func protectLocalSecret(plaintext []byte) ([]byte, error) {
	// Skip the Windows encryption call when the secret is empty.
	if len(plaintext) == 0 {
		return nil, nil
	}
	inputBlob := windows.DataBlob{
		Size: uint32(len(plaintext)),
		Data: &plaintext[0],
	}
	var outputBlob windows.DataBlob
	if encryptionError := windows.CryptProtectData(&inputBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outputBlob); encryptionError != nil {
		return nil, fmt.Errorf("DPAPI protect failed: %w", encryptionError)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outputBlob.Data)))

	protectedBytes := unsafe.Slice(outputBlob.Data, outputBlob.Size)
	encodedSecret := base64.StdEncoding.EncodeToString(protectedBytes)
	return []byte(dpapiPrefix + encodedSecret), nil
}

// Rabindra Neupane
// unprotectLocalSecret decrypts Windows DPAPI key bytes and falls back cleanly for legacy plaintext keys.
func unprotectLocalSecret(storedBytes []byte) ([]byte, error) {
	if len(storedBytes) == 0 {
		return nil, nil
	}
	// Read older keys as plaintext when they have no DPAPI marker.
	if !bytes.HasPrefix(storedBytes, []byte(dpapiPrefix)) {
		copiedSecret := make([]byte, len(storedBytes))
		copy(copiedSecret, storedBytes)
		return copiedSecret, nil
	}
	encodedSecret := string(storedBytes[len(dpapiPrefix):])
	cipherBytes, decodeError := base64.StdEncoding.DecodeString(encodedSecret)
	if decodeError != nil {
		return nil, fmt.Errorf("decode DPAPI secret: %w", decodeError)
	}
	if len(cipherBytes) == 0 {
		return nil, nil
	}
	inputBlob := windows.DataBlob{
		Size: uint32(len(cipherBytes)),
		Data: &cipherBytes[0],
	}
	var outputBlob windows.DataBlob
	if decryptionError := windows.CryptUnprotectData(&inputBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outputBlob); decryptionError != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", decryptionError)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outputBlob.Data)))

	// Copy the bytes into Go memory before freeing the Windows buffer.
	decryptedSlice := unsafe.Slice(outputBlob.Data, outputBlob.Size)
	decryptedSecret := make([]byte, len(decryptedSlice))
	copy(decryptedSecret, decryptedSlice)
	return decryptedSecret, nil
}
