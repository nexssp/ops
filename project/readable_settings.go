package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const maxReadableSettingsSize = 1 << 20

// ReadableSettingsStore persists non-secret setup values as reviewable JSON
// outside the project repository. Secret values belong in SecretStore instead.
type ReadableSettingsStore struct {
	filePath string
}

// DefaultReadableSettingsPath returns the per-project user configuration path
// used for ordinary, non-secret settings.
func DefaultReadableSettingsPath(project ProjectContext) (string, error) {
	return defaultReadableSettingsPath(project, "")
}

func DefaultReadableSettingsPathForProfile(project ProjectContext, profile string) (string, error) {
	if err := validateVPSProfileNamespace(project, profile); err != nil {
		return "", err
	}
	return defaultReadableSettingsPath(project, profile)
}

func defaultReadableSettingsPath(project ProjectContext, profile string) (string, error) {
	if err := project.Validate(); err != nil {
		return "", err
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	identity := filepath.Clean(project.Dir)
	if namespace := project.Manifest.Project.SecretNamespace; namespace != "" {
		identity = "shared:" + project.Manifest.OPS.Adapter + ":" + namespace
	}
	digest := sha256.Sum256([]byte(identity))
	if profile != "" {
		digest = sha256.Sum256([]byte(identity + "\x00profile:" + profile))
	}
	slug := strings.ToLower(strings.TrimSpace(project.Manifest.Project.Name))
	slug = projectSlugPattern.ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "project"
	}
	if len(slug) > 32 {
		slug = slug[:32]
	}
	name := slug + "-" + hex.EncodeToString(digest[:8]) + ".json"
	return filepath.Join(configDir, "nexss", "ops", "settings", name), nil
}

// NewReadableSettingsStore constructs a reviewable store at an explicit path.
// The containing file stores ordinary values only and is never used as a secret
// fallback.
func NewReadableSettingsStore(filePath string) (*ReadableSettingsStore, error) {
	if !filepath.IsAbs(filePath) {
		return nil, fmt.Errorf("readable settings path must be absolute")
	}
	return &ReadableSettingsStore{filePath: filepath.Clean(filePath)}, nil
}

func (store *ReadableSettingsStore) Get(ctx context.Context, key string) (string, bool, error) {
	if err := validateSecretKey(key); err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	values, err := store.load()
	if err != nil {
		return "", false, err
	}
	value, found := values[key]
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return value, found, nil
}

func (store *ReadableSettingsStore) Set(ctx context.Context, key, value string) error {
	if err := validateSecretKey(key); err != nil {
		return err
	}
	if hasControlCharacters(value) {
		return fmt.Errorf("readable setting values must be single-line")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	values, err := store.load()
	if err != nil {
		return err
	}
	values[key] = value
	if err := store.write(values); err != nil {
		return err
	}
	return ctx.Err()
}

func (store *ReadableSettingsStore) Delete(ctx context.Context, key string) error {
	if err := validateSecretKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	values, err := store.load()
	if err != nil {
		return err
	}
	delete(values, key)
	if len(values) == 0 {
		if err := os.Remove(store.filePath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove readable settings file")
		}
		return ctx.Err()
	}
	if err := store.write(values); err != nil {
		return err
	}
	return ctx.Err()
}

func (store *ReadableSettingsStore) load() (map[string]string, error) {
	info, err := os.Lstat(store.filePath)
	if os.IsNotExist(err) {
		return make(map[string]string), nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect readable settings file")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("readable settings file must be a regular non-symlink file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("readable settings file permissions must be 0600 or stricter")
	}
	if info.Size() > maxReadableSettingsSize {
		return nil, fmt.Errorf("readable settings file exceeds the size limit")
	}
	file, err := os.Open(store.filePath)
	if err != nil {
		return nil, fmt.Errorf("open readable settings file")
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, fmt.Errorf("readable settings file changed while opening")
	}
	if runtime.GOOS != "windows" && openedInfo.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("readable settings file permissions must be 0600 or stricter")
	}
	if openedInfo.Size() > maxReadableSettingsSize {
		return nil, fmt.Errorf("readable settings file exceeds the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxReadableSettingsSize+1))
	if err != nil || len(data) > maxReadableSettingsSize {
		clear(data)
		return nil, fmt.Errorf("read readable settings file")
	}
	defer clear(data)
	values := make(map[string]string)
	if err := json.Unmarshal(data, &values); err != nil {
		return nil, fmt.Errorf("parse readable settings file")
	}
	for key, value := range values {
		if validateSecretKey(key) != nil || hasControlCharacters(value) {
			return nil, fmt.Errorf("readable settings file contains an invalid setting")
		}
	}
	return values, nil
}

func (store *ReadableSettingsStore) write(values map[string]string) error {
	data, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		return fmt.Errorf("encode readable settings file")
	}
	data = append(data, '\n')
	defer clear(data)
	if len(data) > maxReadableSettingsSize {
		return fmt.Errorf("readable settings file exceeds the size limit")
	}
	parent := filepath.Dir(store.filePath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create readable settings directory")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(parent, 0o700); err != nil {
			return fmt.Errorf("protect readable settings directory")
		}
	}
	file, err := os.CreateTemp(parent, ".settings-*.tmp")
	if err != nil {
		return fmt.Errorf("stage readable settings file")
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("protect staged readable settings file")
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write staged readable settings file")
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync staged readable settings file")
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close staged readable settings file")
	}
	if err := os.Rename(temporary, store.filePath); err != nil {
		return fmt.Errorf("replace readable settings file")
	}
	return nil
}

type manifestSettingsStore struct {
	secrets  SecretStore
	readable SecretStore
	settings map[string]Setting
}

func newManifestSettingsStore(settings []Setting, secrets, readable SecretStore) (SecretStore, error) {
	if readable == nil {
		return nil, fmt.Errorf("project settings stores are incomplete")
	}
	byID := make(map[string]Setting, len(settings))
	for _, setting := range settings {
		if setting.Secret && secrets == nil {
			return nil, fmt.Errorf("native OS keyring is required for secret settings")
		}
		byID[setting.ID] = setting
	}
	return &manifestSettingsStore{secrets: secrets, readable: readable, settings: byID}, nil
}

func (store *manifestSettingsStore) Get(ctx context.Context, key string) (string, bool, error) {
	setting, known := store.settings[key]
	if !known {
		if store.secrets == nil {
			return "", false, fmt.Errorf("project setting %q is not declared", key)
		}
		return store.secrets.Get(ctx, key)
	}
	if setting.Secret {
		if store.secrets == nil {
			return "", false, fmt.Errorf("native OS keyring is unavailable for secret setting %q", key)
		}
		if err := store.readable.Delete(ctx, key); err != nil {
			return "", false, fmt.Errorf("remove secret setting from readable storage")
		}
		return store.secrets.Get(ctx, key)
	}
	value, found, err := store.readable.Get(ctx, key)
	if err != nil || found {
		return value, found, err
	}
	if store.secrets == nil {
		return "", false, nil
	}
	// Earlier OPS versions placed all setup values in the keyring. Move a
	// legacy ordinary value to the readable store on first access.
	legacy, found, err := store.secrets.Get(ctx, key)
	if err != nil || !found {
		return legacy, found, err
	}
	if err := store.readable.Set(ctx, key, legacy); err != nil {
		return "", false, fmt.Errorf("migrate ordinary setting to readable storage")
	}
	if err := store.secrets.Delete(ctx, key); err != nil {
		_ = store.readable.Delete(context.Background(), key)
		return "", false, fmt.Errorf("remove migrated ordinary setting from native credential storage")
	}
	return legacy, true, nil
}

func (store *manifestSettingsStore) Set(ctx context.Context, key, value string) error {
	setting, known := store.settings[key]
	if !known {
		if store.secrets == nil {
			return fmt.Errorf("project setting %q is not declared", key)
		}
		return store.secrets.Set(ctx, key, value)
	}
	if setting.Secret {
		if store.secrets == nil {
			return fmt.Errorf("native OS keyring is unavailable for secret setting %q", key)
		}
		if err := store.readable.Delete(ctx, key); err != nil {
			return fmt.Errorf("remove secret setting from readable storage")
		}
		return store.secrets.Set(ctx, key, value)
	}
	oldReadable, hadReadable, err := store.readable.Get(ctx, key)
	if err != nil {
		return err
	}
	if err := store.readable.Set(ctx, key, value); err != nil {
		return err
	}
	if store.secrets != nil {
		if err := store.secrets.Delete(ctx, key); err != nil {
			if hadReadable {
				_ = store.readable.Set(context.Background(), key, oldReadable)
			} else {
				_ = store.readable.Delete(context.Background(), key)
			}
			return fmt.Errorf("remove ordinary setting from native credential storage")
		}
	}
	return nil
}

func (store *manifestSettingsStore) Delete(ctx context.Context, key string) error {
	setting, known := store.settings[key]
	if !known {
		if store.secrets == nil {
			return fmt.Errorf("project setting %q is not declared", key)
		}
		return store.secrets.Delete(ctx, key)
	}
	if setting.Secret {
		if store.secrets == nil {
			return fmt.Errorf("native OS keyring is unavailable for secret setting %q", key)
		}
		if err := store.readable.Delete(ctx, key); err != nil {
			return fmt.Errorf("remove secret setting from readable storage")
		}
		return store.secrets.Delete(ctx, key)
	}
	oldReadable, hadReadable, err := store.readable.Get(ctx, key)
	if err != nil {
		return err
	}
	if err := store.readable.Delete(ctx, key); err != nil {
		return err
	}
	if store.secrets != nil {
		if err := store.secrets.Delete(ctx, key); err != nil {
			if hadReadable {
				_ = store.readable.Set(context.Background(), key, oldReadable)
			}
			return fmt.Errorf("remove ordinary setting from native credential storage")
		}
	}
	return nil
}
