//go:build windows

// Author: Rabindra Neupane
//
// Windows DPAPI credential protector that encrypts local secrets under the
// active user profile and preserves compatibility with legacy plaintext files.

package network

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

const dpapiFormatTag = "DPAPIv1:"

// protectLocalSecret encrypts plainSecretBytes using Windows DPAPI without UI
// prompts and encodes the sealed payload as prefixed base64 text.
func protectLocalSecret(plainSecretBytes []byte) ([]byte, error) {
	if len(plainSecretBytes) == 0 {
		return nil, nil
	}

	inputDataBlob := windows.DataBlob{Size: uint32(len(plainSecretBytes)), Data: &plainSecretBytes[0]}
	var sealedDataBlob windows.DataBlob
	if protectErr := windows.CryptProtectData(&inputDataBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &sealedDataBlob); protectErr != nil {
		return nil, fmt.Errorf("DPAPI protect failed: %w", protectErr)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(sealedDataBlob.Data)))

	sealedByteSlice := unsafe.Slice(sealedDataBlob.Data, sealedDataBlob.Size)
	return []byte(dpapiFormatTag + base64.StdEncoding.EncodeToString(sealedByteSlice)), nil
}

// unprotectLocalSecret decodes and decrypts a DPAPI-sealed credential, or
// clones legacy unprefixed plaintext bytes unchanged.
func unprotectLocalSecret(storedSecretBytes []byte) ([]byte, error) {
	if len(storedSecretBytes) == 0 {
		return nil, nil
	}

	// Support legacy plaintext secrets written before DPAPI sealing was enabled.
	if !bytes.HasPrefix(storedSecretBytes, []byte(dpapiFormatTag)) {
		legacyPlainCopy := make([]byte, len(storedSecretBytes))
		copy(legacyPlainCopy, storedSecretBytes)
		return legacyPlainCopy, nil
	}

	decodedCipherBuf, base64Err := base64.StdEncoding.DecodeString(string(storedSecretBytes[len(dpapiFormatTag):]))
	if base64Err != nil {
		return nil, fmt.Errorf("decode DPAPI secret: %w", base64Err)
	}
	if len(decodedCipherBuf) == 0 {
		return nil, nil
	}

	cipherDataBlob := windows.DataBlob{Size: uint32(len(decodedCipherBuf)), Data: &decodedCipherBuf[0]}
	var plainDataBlob windows.DataBlob
	if unprotectErr := windows.CryptUnprotectData(&cipherDataBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &plainDataBlob); unprotectErr != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", unprotectErr)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(plainDataBlob.Data)))

	// Copy plaintext into Go-managed memory before freeing the Windows allocation.
	plainWinSlice := unsafe.Slice(plainDataBlob.Data, plainDataBlob.Size)
	goPlainSecret := make([]byte, len(plainWinSlice))
	copy(goPlainSecret, plainWinSlice)
	return goPlainSecret, nil
}
