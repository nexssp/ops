package project

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestKeyringSecretStoreSetGetDelete(t *testing.T) {
	backend := newFakeKeyring()
	store, err := newKeyringSecretStore("nexssp/sample", backend)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Set(context.Background(), "API_TOKEN", "value-not-for-output"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	value, found, err := store.Get(context.Background(), "API_TOKEN")
	if err != nil || !found || value != "value-not-for-output" {
		t.Fatalf("Get() = (%q, %t, %v)", value, found, err)
	}
	if err := store.Delete(context.Background(), "API_TOKEN"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, found, err := store.Get(context.Background(), "API_TOKEN"); err != nil || found {
		t.Fatalf("Get() after Delete = found %t, error %v", found, err)
	}
}

func TestKeyringSecretStoreMissingIsNotAnErrorAndDeleteIsIdempotent(t *testing.T) {
	store, err := newKeyringSecretStore("nexssp/sample", newFakeKeyring())
	if err != nil {
		t.Fatal(err)
	}
	value, found, err := store.Get(context.Background(), "MISSING")
	if err != nil || found || value != "" {
		t.Fatalf("Get() missing = (%q, %t, %v)", value, found, err)
	}
	if err := store.Delete(context.Background(), "MISSING"); err != nil {
		t.Fatalf("Delete() missing error = %v", err)
	}
}

func TestKeyringSecretStoreRejectsInvalidKeysBeforeBackendCall(t *testing.T) {
	backend := newFakeKeyring()
	store, err := newKeyringSecretStore("nexssp/sample", backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), "../bad", "secret"); err == nil {
		t.Fatal("Set() error = nil, want invalid key error")
	}
	if len(backend.values) != 0 {
		t.Fatal("backend was called for invalid key")
	}
}

func TestNativeSecretStoreFailsClosedWhenKeyringUnavailable(t *testing.T) {
	project := testProjectContext(t, validManifest())
	backend := newFakeKeyring()
	backend.getErr = errors.New("service unavailable")
	if _, err := newNativeSecretStoreWithBackend(project, backend); err == nil || !strings.Contains(err.Error(), "native OS keyring is unavailable") {
		t.Fatalf("newNativeSecretStoreWithBackend() error = %v, want unavailable error", err)
	}
}

func TestNativeSecretStoreAcceptsAvailableKeyringWithoutPlaintextFallback(t *testing.T) {
	project := testProjectContext(t, validManifest())
	backend := newFakeKeyring()
	store, err := newNativeSecretStoreWithBackend(project, backend)
	if err != nil {
		t.Fatalf("newNativeSecretStoreWithBackend() error = %v", err)
	}
	if _, _, err := store.Get(context.Background(), "DATABASE_URL"); err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if len(backend.values) != 0 {
		t.Fatal("native store wrote plaintext or probe data to the keyring")
	}
}

func TestKeyringServiceIsProjectScoped(t *testing.T) {
	manifest := validManifest()
	first := ProjectContext{Dir: "/tmp/project-a", Manifest: manifest}
	second := ProjectContext{Dir: "/tmp/project-b", Manifest: manifest}
	if keyringServiceName(first) == keyringServiceName(second) {
		t.Fatal("different project directories share a keyring service name")
	}
	if keyringServiceName(first) == "" {
		t.Fatal("keyring service name is empty")
	}
}

func TestExplicitSecretNamespaceSharesComponentsAcrossDirectories(t *testing.T) {
	manifest := validManifest()
	manifest.Project.SecretNamespace = "nflow_backend_demo"
	first := ProjectContext{Dir: t.TempDir(), Manifest: manifest}
	secondManifest := manifest
	secondManifest.Project.Name = "nflow-ui"
	second := ProjectContext{Dir: t.TempDir(), Manifest: secondManifest}
	if keyringServiceName(first) != keyringServiceName(second) {
		t.Fatal("component manifests with the same explicit secret namespace must share a keyring service")
	}
	backend := newFakeKeyring()
	firstStore, err := newNativeSecretStoreWithBackend(first, backend)
	if err != nil {
		t.Fatal(err)
	}
	secondStore, err := newNativeSecretStoreWithBackend(second, backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := firstStore.Set(context.Background(), "AUTH_TURNSTILE_ENABLED", "false"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := secondStore.Get(context.Background(), "AUTH_TURNSTILE_ENABLED"); err != nil || !found || value != "false" {
		t.Fatalf("shared toggle = (%q, %t, %v), want false from the API component", value, found, err)
	}
}

type fakeKeyring struct {
	values map[string]string
	getErr error
}

func newFakeKeyring() *fakeKeyring {
	return &fakeKeyring{values: make(map[string]string)}
}

func (backend *fakeKeyring) Get(service, user string) (string, error) {
	if backend.getErr != nil {
		return "", backend.getErr
	}
	value, exists := backend.values[service+"\x00"+user]
	if !exists {
		return "", keyring.ErrNotFound
	}
	return value, nil
}

func (backend *fakeKeyring) Set(service, user, password string) error {
	if backend.values == nil {
		backend.values = make(map[string]string)
	}
	backend.values[service+"\x00"+user] = password
	return nil
}

func (backend *fakeKeyring) Delete(service, user string) error {
	key := service + "\x00" + user
	if _, exists := backend.values[key]; !exists {
		return keyring.ErrNotFound
	}
	delete(backend.values, key)
	return nil
}
