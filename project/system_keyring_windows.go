//go:build windows

package project

import (
	"fmt"
	"os"
	"path/filepath"
)

type systemKeyring struct {
	backend keyringBackend
	err     error
}

func newSystemKeyring() keyringBackend {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return systemKeyring{err: fmt.Errorf("find current user's config directory: %w", err)}
	}
	backend, err := newDPAPIFileBackend(
		filepath.Join(configDir, "nexss", "ops", "secrets"),
		dpapiProtectCurrentUser,
		dpapiUnprotectCurrentUser,
	)
	return systemKeyring{backend: backend, err: err}
}

func (keyring systemKeyring) Get(service, user string) (string, error) {
	backend, err := keyring.readyBackend()
	if err != nil {
		return "", err
	}
	return backend.Get(service, user)
}

func (keyring systemKeyring) Set(service, user, password string) error {
	backend, err := keyring.readyBackend()
	if err != nil {
		return err
	}
	return backend.Set(service, user, password)
}

func (keyring systemKeyring) Delete(service, user string) error {
	backend, err := keyring.readyBackend()
	if err != nil {
		return err
	}
	return backend.Delete(service, user)
}

func (keyring systemKeyring) readyBackend() (keyringBackend, error) {
	if keyring.err != nil {
		return nil, keyring.err
	}
	if keyring.backend == nil {
		return nil, fmt.Errorf("DPAPI CurrentUser backend is not configured")
	}
	return keyring.backend, nil
}
