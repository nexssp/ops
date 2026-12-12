package project

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zalando/go-keyring"
)

const keyringProbeKey = "__ops_health_check__"

// keyringBackend allows tests to exercise storage semantics without relying on
// an interactive OS keyring session.
type keyringBackend interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
	Delete(service, user string) error
}

type systemKeyring struct{}

func (systemKeyring) Get(service, user string) (string, error) {
	return keyring.Get(service, user)
}

func (systemKeyring) Set(service, user, password string) error {
	return keyring.Set(service, user, password)
}

func (systemKeyring) Delete(service, user string) error {
	return keyring.Delete(service, user)
}

// KeyringSecretStore stores secrets in the host's native credential facility.
// It deliberately has no file-based or plaintext fallback.
type KeyringSecretStore struct {
	service string
	backend keyringBackend
}

// NewNativeSecretStore constructs a namespaced store and verifies that the
// platform keyring is available before collecting or applying setup values.
func NewNativeSecretStore(project ProjectContext) (SecretStore, error) {
	return newNativeSecretStoreWithBackend(project, systemKeyring{})
}

// NewTargetSecretStore constructs a native keyring namespace shared by projects
// that use the same private VPS target profile. It has no file-based fallback.
func NewTargetSecretStore(profile string) (SecretStore, error) {
	return newTargetSecretStoreWithBackend(profile, systemKeyring{})
}

func newTargetSecretStoreWithBackend(profile string, backend keyringBackend) (SecretStore, error) {
	if !deploymentNamePattern.MatchString(profile) {
		return nil, fmt.Errorf("target profile name is invalid")
	}
	service := "nexssp/vps-target/" + profile
	store, err := newKeyringSecretStore(service, backend)
	if err != nil {
		return nil, err
	}
	if _, err := store.backend.Get(service, keyringProbeKey); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return nil, fmt.Errorf("native OS keyring is unavailable; unlock it or enable the platform credential service: %w", err)
	}
	return store, nil
}

func newNativeSecretStoreWithBackend(project ProjectContext, backend keyringBackend) (SecretStore, error) {
	if err := project.Validate(); err != nil {
		return nil, err
	}
	service := keyringServiceName(project)
	store, err := newKeyringSecretStore(service, backend)
	if err != nil {
		return nil, fmt.Errorf("native OS keyring is unavailable; unlock it or enable the platform credential service: %w", err)
	}
	if _, err := store.backend.Get(service, keyringProbeKey); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return nil, fmt.Errorf("native OS keyring is unavailable; unlock it or enable the platform credential service: %w", err)
	}
	return store, nil
}

func newKeyringSecretStore(service string, backend keyringBackend) (*KeyringSecretStore, error) {
	if strings.TrimSpace(service) == "" {
		return nil, fmt.Errorf("keyring service name is empty")
	}
	if backend == nil {
		return nil, fmt.Errorf("keyring backend is nil")
	}
	return &KeyringSecretStore{service: service, backend: backend}, nil
}

func (store *KeyringSecretStore) Get(ctx context.Context, key string) (string, bool, error) {
	if err := validateSecretKey(key); err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	value, err := store.backend.Get(store.service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read native secret key %q: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (store *KeyringSecretStore) Set(ctx context.Context, key, value string) error {
	if err := validateSecretKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.backend.Set(store.service, key, value); err != nil {
		return fmt.Errorf("write native secret key %q: %w", key, err)
	}
	return nil
}

func (store *KeyringSecretStore) Delete(ctx context.Context, key string) error {
	if err := validateSecretKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.backend.Delete(store.service, key); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("delete native secret key %q: %w", key, err)
	}
	return nil
}

func validateSecretKey(key string) error {
	if !checkIDPattern.MatchString(key) {
		return fmt.Errorf("secret key must be a letter followed by letters, numbers, underscores, or hyphens")
	}
	return nil
}

var projectSlugPattern = regexp.MustCompile(`[^a-z0-9-]+`)

func keyringServiceName(project ProjectContext) string {
	if namespace := project.Manifest.Project.SecretNamespace; namespace != "" {
		return fmt.Sprintf("nexssp/%s/shared/%s", project.Manifest.OPS.Adapter, namespace)
	}
	cleanDir := filepath.Clean(project.Dir)
	digest := sha256.Sum256([]byte(cleanDir))
	slug := strings.ToLower(strings.TrimSpace(project.Manifest.Project.Name))
	slug = projectSlugPattern.ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "project"
	}
	if len(slug) > 32 {
		slug = slug[:32]
	}
	return fmt.Sprintf("nexssp/%s/%s-%x", project.Manifest.OPS.Adapter, slug, digest[:6])
}
