//go:build !windows

package project

import (
	"errors"

	"github.com/zalando/go-keyring"
)

type systemKeyring struct{}

func newSystemKeyring() keyringBackend { return systemKeyring{} }

func (systemKeyring) Get(service, user string) (string, error) {
	value, err := keyring.Get(service, user)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", errSecretNotFound
	}
	return value, err
}

func (systemKeyring) Set(service, user, password string) error {
	return keyring.Set(service, user, password)
}

func (systemKeyring) Delete(service, user string) error {
	err := keyring.Delete(service, user)
	if errors.Is(err, keyring.ErrNotFound) {
		return errSecretNotFound
	}
	return err
}
