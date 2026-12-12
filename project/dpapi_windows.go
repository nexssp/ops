//go:build windows

package project

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

const cryptProtectUIForbidden = 0x1

// dpapiProtectCurrentUser uses DPAPI's default CurrentUser scope. It does not
// set CRYPTPROTECT_LOCAL_MACHINE, so another Windows user cannot decrypt data.
func dpapiProtectCurrentUser(plaintext []byte) ([]byte, error) {
	input := windows.DataBlob{Size: uint32(len(plaintext))}
	if len(plaintext) > 0 {
		input.Data = &plaintext[0]
	}
	var output windows.DataBlob
	if err := windows.CryptProtectData(&input, nil, nil, 0, nil, cryptProtectUIForbidden, &output); err != nil {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	return copyDPAPIBlob(output)
}

func dpapiUnprotectCurrentUser(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, errors.New("DPAPI ciphertext is empty")
	}
	input := windows.DataBlob{Size: uint32(len(ciphertext)), Data: &ciphertext[0]}
	var output windows.DataBlob
	if err := windows.CryptUnprotectData(&input, nil, nil, 0, nil, cryptProtectUIForbidden, &output); err != nil {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	return copyDPAPIBlob(output)
}

func copyDPAPIBlob(blob windows.DataBlob) ([]byte, error) {
	defer func() {
		if blob.Data != nil {
			clear(unsafe.Slice(blob.Data, int(blob.Size)))
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(blob.Data)))
		}
	}()
	if blob.Size == 0 {
		return []byte{}, nil
	}
	if blob.Data == nil {
		return nil, errors.New("DPAPI returned a null data buffer")
	}
	return append([]byte(nil), unsafe.Slice(blob.Data, int(blob.Size))...), nil
}
