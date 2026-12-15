package project

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDPAPIFileBackendPersistsOnlyCiphertextAndSeparatesNamespaces(t *testing.T) {
	directory := t.TempDir()
	backend := newTestDPAPIFileBackend(t, directory)
	secret := "test-secret-not-written-to-disk"
	if err := backend.Set("service-one", "API_TOKEN", secret); err != nil {
		t.Fatalf("Set() error = %v", err)
	}

	path := backend.filePath("service-one", "API_TOKEN")
	if filepath.Base(path) == "service-one-API_TOKEN.dpapi" || bytes.Contains([]byte(path), []byte("API_TOKEN")) {
		t.Fatalf("secret namespace is exposed in file path %q", path)
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte(secret)) {
		t.Fatal("persisted file contains the plaintext secret")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("ciphertext file mode = %04o, want 0600", got)
		}
	}

	// A fresh backend instance must read the same protected value.
	reopened := newTestDPAPIFileBackend(t, directory)
	got, err := reopened.Get("service-one", "API_TOKEN")
	if err != nil || got != secret {
		t.Fatalf("Get() = (%q, %v), want stored value", got, err)
	}
	if _, err := reopened.Get("service-two", "API_TOKEN"); !errors.Is(err, errSecretNotFound) {
		t.Fatalf("different service namespace Get() error = %v, want not found", err)
	}
	if _, err := reopened.Get("service-one", "OTHER_TOKEN"); !errors.Is(err, errSecretNotFound) {
		t.Fatalf("different key namespace Get() error = %v, want not found", err)
	}
}

func TestDPAPIFileBackendRejectsTamperedCiphertextAndNamespaceSwap(t *testing.T) {
	directory := t.TempDir()
	backend := newTestDPAPIFileBackend(t, directory)
	if err := backend.Set("service-one", "API_TOKEN", "tamper-detection-value"); err != nil {
		t.Fatal(err)
	}

	path := backend.filePath("service-one", "API_TOKEN")
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext[len(ciphertext)-1] ^= 0x80
	if err := os.WriteFile(path, ciphertext, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Get("service-one", "API_TOKEN"); err == nil {
		t.Fatal("Get() error = nil, want tampered ciphertext rejected")
	}

	if err := backend.Set("service-one", "API_TOKEN", "namespace-bound-value"); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	swappedPath := backend.filePath("service-two", "API_TOKEN")
	if err := os.WriteFile(swappedPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Get("service-two", "API_TOKEN"); err == nil {
		t.Fatal("Get() error = nil, want namespace-swapped record rejected")
	}
}

func TestDPAPIFileBackendRejectsOversizedFileBeforeDecryption(t *testing.T) {
	directory := t.TempDir()
	decryptionCalled := false
	backend, err := newDPAPIFileBackend(directory,
		func([]byte) ([]byte, error) { return nil, nil },
		func([]byte) ([]byte, error) {
			decryptionCalled = true
			return nil, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(backend.filePath("service", "key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxDPAPIFileSize + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Get("service", "key"); err == nil {
		t.Fatal("Get() error = nil, want oversized file rejected")
	}
	if decryptionCalled {
		t.Fatal("Get() called unprotect for an oversized file")
	}
}

func TestDPAPIFileBackendEmptyValueAndDeleteSemantics(t *testing.T) {
	backend := newTestDPAPIFileBackend(t, t.TempDir())
	if err := backend.Set("service", "EMPTY_VALUE", ""); err != nil {
		t.Fatalf("Set(empty) error = %v", err)
	}
	if value, err := backend.Get("service", "EMPTY_VALUE"); err != nil || value != "" {
		t.Fatalf("Get(empty) = (%q, %v)", value, err)
	}
	if err := backend.Delete("service", "EMPTY_VALUE"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if err := backend.Delete("service", "EMPTY_VALUE"); !errors.Is(err, errSecretNotFound) {
		t.Fatalf("Delete(missing) error = %v, want not found", err)
	}
}

func newTestDPAPIFileBackend(t *testing.T, directory string) *dpapiFileBackend {
	t.Helper()
	block, err := aes.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	protect := func(plaintext []byte) ([]byte, error) {
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return nil, err
		}
		return aead.Seal(nonce, nonce, plaintext, nil), nil
	}
	unprotect := func(ciphertext []byte) ([]byte, error) {
		if len(ciphertext) < aead.NonceSize() {
			return nil, errors.New("short test ciphertext")
		}
		nonce := ciphertext[:aead.NonceSize()]
		return aead.Open(nil, nonce, ciphertext[aead.NonceSize():], nil)
	}
	backend, err := newDPAPIFileBackend(directory, protect, unprotect)
	if err != nil {
		t.Fatal(err)
	}
	return backend
}
