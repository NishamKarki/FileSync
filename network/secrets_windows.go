//go:build windows

// Author: Rabindra Neupane
//
// The Windows secret storage adapter wraps DPAPI so the application can store protected bytes and
// recover them under the corresponding Windows account.

package network

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Prefix protected settings to distinguish them from credentials saved by older builds.
const dpapiSecretVersionPrefix = "DPAPIv1:"

// This Windows credential-protection helper was implemented by Rabindra Neupane.
//
// protectLocalSecret delegates encryption to Windows DPAPI under the
// current account, then encodes the result as base64 with
// a recognizable prefix.
func protectLocalSecret(inputPlaintextBytes []byte) ([]byte, error) {
	if len(inputPlaintextBytes) == 0 {
		return nil, nil
	}

	// Wrap the plaintext bytes in a Windows DATA_BLOB for DPAPI.
	inputDataBlob := windows.DataBlob{Size: uint32(len(inputPlaintextBytes)), Data: &inputPlaintextBytes[0]}
	var outputDataBlob windows.DataBlob

	// Encrypt without displaying any Windows UI prompts.
	if currentOperationError := windows.CryptProtectData(&inputDataBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outputDataBlob); currentOperationError != nil {
		return nil, fmt.Errorf("DPAPI protect failed: %w", currentOperationError)
	}

	// Arrange to release the Windows allocation after base64 encoding has consumed the encrypted
	// bytes.
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outputDataBlob.Data)))

	// View the DPAPI output as bytes so it can be copied into Go-owned storage before Windows
	// frees the buffer.
	encryptedSecretBytes := unsafe.Slice(outputDataBlob.Data, outputDataBlob.Size)

	// Prefix the base64 value so encrypted settings can be distinguished from legacy plaintext.
	return []byte(dpapiSecretVersionPrefix + base64.StdEncoding.EncodeToString(encryptedSecretBytes)), nil
}

// This Windows credential-restore helper was implemented by Rabindra Neupane.
//
// unprotectLocalSecret decrypts a DPAPI-protected credential. Older settings
// that do not contain the DPAPI prefix are treated as legacy plaintext and
// returned as an independent copy for backward compatibility.
func unprotectLocalSecret(storedSecretBytes []byte) ([]byte, error) {
	if len(storedSecretBytes) == 0 {
		return nil, nil
	}

	// An unprefixed value is treated as a legacy secret and returned in an independent buffer.
	if !bytes.HasPrefix(storedSecretBytes, []byte(dpapiSecretVersionPrefix)) {
		copiedSecretBytes := make([]byte, len(storedSecretBytes))
		copy(copiedSecretBytes, storedSecretBytes)
		return copiedSecretBytes, nil
	}

	// Remove the marker and decode the stored DPAPI ciphertext.
	rawInputBytes, currentOperationError := base64.StdEncoding.DecodeString(string(storedSecretBytes[len(dpapiSecretVersionPrefix):]))
	if currentOperationError != nil {
		return nil, fmt.Errorf("decode DPAPI secret: %w", currentOperationError)
	}

	if len(rawInputBytes) == 0 {
		return nil, nil
	}

	inputDataBlob := windows.DataBlob{
		Size: uint32(len(rawInputBytes)),
		Data: &rawInputBytes[0],
	}
	var outputDataBlob windows.DataBlob

	// Decrypt using the same Windows user profile that protected the secret.
	if currentOperationError := windows.CryptUnprotectData(&inputDataBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outputDataBlob); currentOperationError != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", currentOperationError)
	}

	// Release the DPAPI buffer after copying the recovered
	// bytes into the returned Go slice.
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outputDataBlob.Data)))

	// Copy the recovered bytes out of DPAPI's allocation before returning them to the caller.
	decodedPlaintextSlice := unsafe.Slice(outputDataBlob.Data, outputDataBlob.Size)
	returnedPlaintextBytes := make([]byte, len(decodedPlaintextSlice))
	copy(returnedPlaintextBytes, decodedPlaintextSlice)

	return returnedPlaintextBytes, nil
}
