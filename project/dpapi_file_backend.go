package project

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	dpapiRecordMagic = "NEXSSOPS\x01"
	maxDPAPIFileSize = 16 << 20
)

// dpapiFileBackend persists only ciphertext. Encryption and decryption are
// supplied by the Windows DPAPI wrapper, while this boundary remains testable
// on other platforms.
type dpapiFileBackend struct {
	directory string
	protect   func([]byte) ([]byte, error)
	unprotect func([]byte) ([]byte, error)
}

func newDPAPIFileBackend(directory string, protect, unprotect func([]byte) ([]byte, error)) (*dpapiFileBackend, error) {
	if directory == "" {
		return nil, errors.New("DPAPI secret directory is empty")
	}
	if protect == nil || unprotect == nil {
		return nil, errors.New("DPAPI secret protector is incomplete")
	}
	return &dpapiFileBackend{directory: directory, protect: protect, unprotect: unprotect}, nil
}

func (backend *dpapiFileBackend) Get(service, user string) (string, error) {
	path := backend.filePath(service, user)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", errSecretNotFound
	}
	if err != nil {
		return "", fmt.Errorf("inspect DPAPI secret file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxDPAPIFileSize {
		return "", errors.New("DPAPI secret file has an invalid size")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open DPAPI secret file: %w", err)
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || openedInfo.Size() <= 0 || openedInfo.Size() > maxDPAPIFileSize {
		return "", errors.New("DPAPI secret file changed while opening")
	}
	ciphertext, err := io.ReadAll(io.LimitReader(file, maxDPAPIFileSize+1))
	if err != nil {
		return "", fmt.Errorf("read DPAPI secret file: %w", err)
	}
	if len(ciphertext) == 0 || len(ciphertext) > maxDPAPIFileSize {
		clear(ciphertext)
		return "", errors.New("DPAPI secret file has an invalid size")
	}
	defer clear(ciphertext)

	plaintext, err := backend.unprotect(ciphertext)
	if err != nil {
		return "", fmt.Errorf("unprotect DPAPI secret: %w", err)
	}
	defer clear(plaintext)

	secret, err := decodeDPAPIRecord(plaintext, service, user)
	if err != nil {
		return "", err
	}
	defer clear(secret)
	return string(secret), nil
}

func (backend *dpapiFileBackend) Set(service, user, password string) error {
	plaintext := encodeDPAPIRecord(service, user, []byte(password))
	defer clear(plaintext)

	ciphertext, err := backend.protect(plaintext)
	if err != nil {
		return fmt.Errorf("protect DPAPI secret: %w", err)
	}
	defer clear(ciphertext)
	if len(ciphertext) == 0 || len(ciphertext) > maxDPAPIFileSize {
		return errors.New("DPAPI protector returned an invalid ciphertext size")
	}
	return backend.writeAtomic(backend.filePath(service, user), ciphertext)
}

func (backend *dpapiFileBackend) Delete(service, user string) error {
	err := os.Remove(backend.filePath(service, user))
	if errors.Is(err, os.ErrNotExist) {
		return errSecretNotFound
	}
	if err != nil {
		return fmt.Errorf("remove DPAPI secret file: %w", err)
	}
	return nil
}

func (backend *dpapiFileBackend) filePath(service, user string) string {
	hash := sha256.New()
	var length [binary.MaxVarintLen64]byte
	for _, value := range []string{service, user} {
		n := binary.PutUvarint(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:n])
		_, _ = hash.Write([]byte(value))
	}
	return filepath.Join(backend.directory, hex.EncodeToString(hash.Sum(nil))+".dpapi")
}

func (backend *dpapiFileBackend) writeAtomic(path string, ciphertext []byte) error {
	if err := os.MkdirAll(backend.directory, 0o700); err != nil {
		return fmt.Errorf("create DPAPI secret directory: %w", err)
	}
	temporary, err := os.CreateTemp(backend.directory, ".nexss-ops-secret-*.tmp")
	if err != nil {
		return fmt.Errorf("create DPAPI secret staging file: %w", err)
	}
	temporaryPath := temporary.Name()
	promoted := false
	defer func() {
		_ = temporary.Close()
		if !promoted {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return fmt.Errorf("restrict DPAPI secret staging file: %w", err)
	}
	if _, err := temporary.Write(ciphertext); err != nil {
		return fmt.Errorf("write DPAPI secret ciphertext: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync DPAPI secret ciphertext: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close DPAPI secret ciphertext: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("promote DPAPI secret ciphertext: %w", err)
	}
	promoted = true
	return nil
}

func encodeDPAPIRecord(service, user string, secret []byte) []byte {
	record := make([]byte, 0, len(dpapiRecordMagic)+binary.MaxVarintLen64*2+len(service)+len(user)+len(secret))
	record = append(record, dpapiRecordMagic...)
	record = appendDPAPIField(record, []byte(service))
	record = appendDPAPIField(record, []byte(user))
	record = append(record, secret...)
	return record
}

func appendDPAPIField(record, value []byte) []byte {
	var encodedLength [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(encodedLength[:], uint64(len(value)))
	record = append(record, encodedLength[:n]...)
	return append(record, value...)
}

func decodeDPAPIRecord(record []byte, service, user string) ([]byte, error) {
	if len(record) < len(dpapiRecordMagic) || string(record[:len(dpapiRecordMagic)]) != dpapiRecordMagic {
		return nil, errors.New("DPAPI secret record has an invalid format")
	}
	record = record[len(dpapiRecordMagic):]
	storedService, record, ok := takeDPAPIField(record)
	if !ok || string(storedService) != service {
		return nil, errors.New("DPAPI secret record belongs to a different service namespace")
	}
	storedUser, secret, ok := takeDPAPIField(record)
	if !ok || string(storedUser) != user {
		return nil, errors.New("DPAPI secret record belongs to a different key namespace")
	}
	return append([]byte(nil), secret...), nil
}

func takeDPAPIField(record []byte) ([]byte, []byte, bool) {
	length, n := binary.Uvarint(record)
	if n <= 0 || length > uint64(len(record)-n) {
		return nil, nil, false
	}
	start := n
	end := start + int(length)
	return record[start:end], record[end:], true
}
