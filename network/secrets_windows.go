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
// protectLocalSecret seals a local credential using Windows DPAPI for the current user profile.
func protectLocalSecret(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}
	inBlob := windows.DataBlob{Size: uint32(len(plaintext)), Data: &plaintext[0]}
	var outBlob windows.DataBlob
	if err := windows.CryptProtectData(&inBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return nil, fmt.Errorf("DPAPI protect failed: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))

	sealed := unsafe.Slice(outBlob.Data, outBlob.Size)
	return []byte(dpapiPrefix + base64.StdEncoding.EncodeToString(sealed)), nil
}

// Rabindra Neupane
// unprotectLocalSecret unseals a DPAPI-protected credential or passes through legacy plaintext keys.
func unprotectLocalSecret(storedBytes []byte) ([]byte, error) {
	if len(storedBytes) == 0 {
		return nil, nil
	}
	if !bytes.HasPrefix(storedBytes, []byte(dpapiPrefix)) {
		dup := make([]byte, len(storedBytes))
		copy(dup, storedBytes)
		return dup, nil
	}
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
	if err := windows.CryptUnprotectData(&inBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))

	plainSlice := unsafe.Slice(outBlob.Data, outBlob.Size)
	plain := make([]byte, len(plainSlice))
	copy(plain, plainSlice)
	return plain, nil
}
