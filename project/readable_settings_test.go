package project

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestManifestSettingsStoreMigratesLegacyOrdinaryValue(t *testing.T) {
	ctx := context.Background()
	backend := newFakeKeyring()
	keyringStore, err := newKeyringSecretStore("nexssp/sample", backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyringStore.Set(ctx, "BASE_URL", "https://service.example.test"); err != nil {
		t.Fatal(err)
	}
	if err := keyringStore.Set(ctx, "API_TOKEN", "secret-value"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	readable, err := NewReadableSettingsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newManifestSettingsStore([]Setting{
		{ID: "BASE_URL", Type: SettingURL},
		{ID: "API_TOKEN", Type: SettingString, Secret: true},
	}, keyringStore, readable)
	if err != nil {
		t.Fatal(err)
	}

	value, found, err := store.Get(ctx, "BASE_URL")
	if err != nil || !found || value != "https://service.example.test" {
		t.Fatalf("Get(BASE_URL) = (%q, %t, %v)", value, found, err)
	}
	if _, found, err := keyringStore.Get(ctx, "BASE_URL"); err != nil || found {
		t.Fatalf("legacy ordinary value remains in keyring: found=%t err=%v", found, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatalf("readable file is not JSON: %v", err)
	}
	if values["BASE_URL"] != "https://service.example.test" {
		t.Fatalf("readable values = %#v", values)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("readable file mode = %04o, want 0600", info.Mode().Perm())
	}

	value, found, err = store.Get(ctx, "API_TOKEN")
	if err != nil || !found || value != "secret-value" {
		t.Fatalf("Get(API_TOKEN) = (%q, %t, %v)", value, found, err)
	}
	if values["API_TOKEN"] != "" {
		t.Fatalf("secret value was written to readable store: %#v", values)
	}
	if got, found, err := keyringStore.Get(ctx, "API_TOKEN"); err != nil || !found || got != "secret-value" {
		t.Fatalf("secret value was not retained in keyring: (%q, %t, %v)", got, found, err)
	}
}

func TestManifestSettingsStoreRoutesWritesAndDeletesByManifest(t *testing.T) {
	ctx := context.Background()
	backend := newFakeKeyring()
	keyringStore, err := newKeyringSecretStore("nexssp/sample", backend)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	readable, err := NewReadableSettingsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newManifestSettingsStore([]Setting{
		{ID: "PUBLIC_URL", Type: SettingURL},
		{ID: "PAYMENT_KEY", Type: SettingString, Secret: true},
	}, keyringStore, readable)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "PUBLIC_URL", "https://service.example.test"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "PAYMENT_KEY", "secret-value"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := readable.Get(ctx, "PUBLIC_URL"); err != nil || !found || value != "https://service.example.test" {
		t.Fatalf("ordinary setting = (%q, %t, %v)", value, found, err)
	}
	if _, found, err := readable.Get(ctx, "PAYMENT_KEY"); err != nil || found {
		t.Fatalf("secret appeared in readable store: found=%t err=%v", found, err)
	}
	if value, found, err := keyringStore.Get(ctx, "PAYMENT_KEY"); err != nil || !found || value != "secret-value" {
		t.Fatalf("secret keyring value = (%q, %t, %v)", value, found, err)
	}
	if err := store.Delete(ctx, "PUBLIC_URL"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := readable.Get(ctx, "PUBLIC_URL"); err != nil || found {
		t.Fatalf("ordinary setting remained after delete: found=%t err=%v", found, err)
	}
	if err := store.Delete(ctx, "PAYMENT_KEY"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := keyringStore.Get(ctx, "PAYMENT_KEY"); err != nil || found {
		t.Fatalf("secret remained after delete: found=%t err=%v", found, err)
	}
}

func TestNativeSettingsStoreAllowsOrdinaryOnlyProjectWithoutKeyring(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog = nil
	manifest.OPS.Setup.Settings = []Setting{{ID: "BASE_URL", Label: "Service URL", Type: SettingURL}}
	project := testProjectContext(t, manifest)
	backend := &trackingUnavailableKeyring{}
	readablePath := filepath.Join(t.TempDir(), "settings.json")
	store, err := newNativeSettingsStoreWithBackend(project, backend, readablePath)
	if err != nil {
		t.Fatalf("newNativeSettingsStoreWithBackend() error = %v, want ordinary-only setup to work", err)
	}
	if backend.calls != 0 {
		t.Fatalf("ordinary-only setup probed the keyring %d times", backend.calls)
	}
	if err := store.Set(context.Background(), "BASE_URL", "https://service.example.test"); err != nil {
		t.Fatalf("Set(BASE_URL) error = %v", err)
	}
	if value, found, err := store.Get(context.Background(), "BASE_URL"); err != nil || !found || value != "https://service.example.test" {
		t.Fatalf("Get(BASE_URL) = (%q, %t, %v)", value, found, err)
	}
	if backend.calls != 0 {
		t.Fatalf("ordinary-only setting access used the keyring %d times", backend.calls)
	}
}

func TestNativeSettingsStoreRequiresKeyringForSecretSettings(t *testing.T) {
	project := testProjectContext(t, validManifest())
	backend := &trackingUnavailableKeyring{}
	readablePath := filepath.Join(t.TempDir(), "settings.json")
	if _, err := newNativeSettingsStoreWithBackend(project, backend, readablePath); err == nil {
		t.Fatal("newNativeSettingsStoreWithBackend() error = nil, want secret-bearing setup to require keyring")
	}
	if backend.calls == 0 {
		t.Fatal("secret-bearing setup did not probe the required keyring")
	}
}

func TestManifestSettingsStoreRemovesReclassifiedSecretFromReadableFile(t *testing.T) {
	ctx := context.Background()
	backend := newFakeKeyring()
	keyringStore, err := newKeyringSecretStore("nexssp/sample", backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyringStore.Set(ctx, "API_TOKEN", "secret-value"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	readable, err := NewReadableSettingsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := readable.Set(ctx, "API_TOKEN", "old-ordinary-value"); err != nil {
		t.Fatal(err)
	}
	store, err := newManifestSettingsStore([]Setting{{ID: "API_TOKEN", Type: SettingString, Secret: true}}, keyringStore, readable)
	if err != nil {
		t.Fatal(err)
	}
	if value, found, err := store.Get(ctx, "API_TOKEN"); err != nil || !found || value != "secret-value" {
		t.Fatalf("Get(API_TOKEN) = (%q, %t, %v)", value, found, err)
	}
	if _, found, err := readable.Get(ctx, "API_TOKEN"); err != nil || found {
		t.Fatalf("reclassified secret remains in readable storage: found=%t err=%v", found, err)
	}
}

func TestReadableSettingsStoreRejectsPermissiveExistingFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not express Windows ACLs")
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"BASE_URL":"https://service.example.test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := NewReadableSettingsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Get(context.Background(), "BASE_URL"); err == nil {
		t.Fatal("Get() error = nil, want permissive file rejected")
	}
}

type trackingUnavailableKeyring struct {
	calls int
}

func (backend *trackingUnavailableKeyring) Get(string, string) (string, error) {
	backend.calls++
	return "", errors.New("service unavailable")
}

func (backend *trackingUnavailableKeyring) Set(string, string, string) error {
	backend.calls++
	return errors.New("service unavailable")
}

func (backend *trackingUnavailableKeyring) Delete(string, string) error {
	backend.calls++
	return errors.New("service unavailable")
}
