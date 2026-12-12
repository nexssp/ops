//go:build windows

package project

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsSystemKeyringUsesDPAPICurrentUserStore(t *testing.T) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	keyring, ok := newSystemKeyring().(systemKeyring)
	if !ok {
		t.Fatalf("newSystemKeyring() type = %T, want systemKeyring", newSystemKeyring())
	}
	backend, ok := keyring.backend.(*dpapiFileBackend)
	if !ok {
		t.Fatalf("system backend type = %T, want *dpapiFileBackend", keyring.backend)
	}
	wantDir := filepath.Join(configDir, "nexss", "ops", "secrets")
	if backend.directory != wantDir {
		t.Fatalf("DPAPI store directory = %q, want %q", backend.directory, wantDir)
	}
}

func TestWindowsDPAPICurrentUserProtectRoundTripAndRejectTampering(t *testing.T) {
	secret := []byte("DPAPI CurrentUser test secret")
	ciphertext, err := dpapiProtectCurrentUser(secret)
	if err != nil {
		t.Fatalf("dpapiProtectCurrentUser() error = %v", err)
	}
	if bytes.Contains(ciphertext, secret) {
		t.Fatal("DPAPI ciphertext contains the plaintext test secret")
	}
	plaintext, err := dpapiUnprotectCurrentUser(ciphertext)
	if err != nil || !bytes.Equal(plaintext, secret) {
		t.Fatalf("dpapiUnprotectCurrentUser() = (%q, %v), want original secret", plaintext, err)
	}

	ciphertext[len(ciphertext)/2] ^= 0x80
	if _, err := dpapiUnprotectCurrentUser(ciphertext); err == nil {
		t.Fatal("dpapiUnprotectCurrentUser() error = nil, want tampered data rejected")
	}
}
