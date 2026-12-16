package project

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const keyringProbeKey = "__ops_health_check__"

var errSecretNotFound = errors.New("secret not found")

// keyringBackend allows tests to exercise storage semantics without relying on
// an interactive OS keyring session.
type keyringBackend interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
	Delete(service, user string) error
}

// KeyringSecretStore stores secrets in the platform's native secret facility:
// OS keyrings on non-Windows platforms and DPAPI CurrentUser on Windows. It
// deliberately has no plaintext fallback.
type KeyringSecretStore struct {
	service string
	backend keyringBackend
}

// NewNativeSecretStore constructs the project settings boundary: secrets use
// the platform-native secret store, and ordinary values use a separate readable file.
func NewNativeSecretStore(project ProjectContext) (SecretStore, error) {
	path, err := DefaultReadableSettingsPath(project)
	if err != nil {
		return nil, err
	}
	return newNativeSettingsStoreWithBackend(project, newSystemKeyring(), path)
}

func NewProfiledNativeSecretStore(project ProjectContext, profile string) (SecretStore, error) {
	path, err := DefaultReadableSettingsPathForProfile(project, profile)
	if err != nil {
		return nil, err
	}
	return newProfiledNativeSettingsStoreWithBackend(project, profile, newSystemKeyring(), path)
}

func newNativeSettingsStoreWithBackend(project ProjectContext, backend keyringBackend, readablePath string) (SecretStore, error) {
	if err := project.Validate(); err != nil {
		return nil, err
	}
	readable, err := NewReadableSettingsStore(readablePath)
	if err != nil {
		return nil, err
	}
	var secrets SecretStore
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, true) {
		secrets, err = newNativeSecretStoreWithBackend(project, backend)
		if err != nil {
			return nil, err
		}
	}
	return newManifestSettingsStore(project.Manifest.OPS.Setup.Settings, secrets, readable)
}

func newProfiledNativeSettingsStoreWithBackend(project ProjectContext, profile string, backend keyringBackend, readablePath string) (SecretStore, error) {
	if err := validateVPSProfileNamespace(project, profile); err != nil {
		return nil, err
	}
	if err := project.Validate(); err != nil {
		return nil, err
	}
	readable, err := NewReadableSettingsStore(readablePath)
	if err != nil {
		return nil, err
	}
	var secrets SecretStore
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, true) {
		secrets, err = newProfiledNativeSecretStoreWithBackend(project, profile, backend)
		if err != nil {
			return nil, err
		}
	}
	return newManifestSettingsStore(project.Manifest.OPS.Setup.Settings, secrets, readable)
}

// NewTargetSecretStore constructs a native secret namespace shared by projects
// that use the same private VPS target profile. It has no plaintext fallback.
func NewTargetSecretStore(profile string) (SecretStore, error) {
	return newTargetSecretStoreWithBackend(profile, newSystemKeyring())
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
	if _, err := store.backend.Get(service, keyringProbeKey); err != nil && !errors.Is(err, errSecretNotFound) {
		return nil, fmt.Errorf("native secret store is unavailable: %w", err)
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
		return nil, fmt.Errorf("native secret store is unavailable: %w", err)
	}
	if _, err := store.backend.Get(service, keyringProbeKey); err != nil && !errors.Is(err, errSecretNotFound) {
		return nil, fmt.Errorf("native secret store is unavailable: %w", err)
	}
	return store, nil
}

func newProfiledNativeSecretStoreWithBackend(project ProjectContext, profile string, backend keyringBackend) (SecretStore, error) {
	if err := validateVPSProfileNamespace(project, profile); err != nil {
		return nil, err
	}
	if err := project.Validate(); err != nil {
		return nil, err
	}
	service := keyringServiceName(project) + "/profile/" + profile
	store, err := newKeyringSecretStore(service, backend)
	if err != nil {
		return nil, fmt.Errorf("native secret store is unavailable: %w", err)
	}
	if _, err := store.backend.Get(service, keyringProbeKey); err != nil && !errors.Is(err, errSecretNotFound) {
		return nil, fmt.Errorf("native secret store is unavailable: %w", err)
	}
	return store, nil
}

func validateVPSProfileNamespace(project ProjectContext, profile string) error {
	if project.Manifest.OPS.Adapter != "vps" {
		return fmt.Errorf("profile-scoped settings require ops.adapter: vps")
	}
	if !deploymentNamePattern.MatchString(profile) {
		return fmt.Errorf("target profile name is invalid")
	}
	return nil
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
	if errors.Is(err, errSecretNotFound) {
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
	if err := store.backend.Delete(store.service, key); err != nil && !errors.Is(err, errSecretNotFound) {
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
