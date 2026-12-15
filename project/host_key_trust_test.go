package project

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestHostKeyFingerprint(t *testing.T) {
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(key.Marshal())
	want := "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
	parsed := parseHostKeyScan([]byte("[host.example]:2222 "+key.Type()+" "+base64.StdEncoding.EncodeToString(key.Marshal())+"\n"), "[host.example]:2222")
	if len(parsed) != 1 || parsed[0].fingerprint != want {
		t.Fatalf("fingerprint = %#v, want %q", parsed, want)
	}
}

func TestRunTrustHostKeyWrongFingerprintLeavesFileUnchanged(t *testing.T) {
	old := "existing.example ssh-ed25519 AAAAexisting\n"
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	keyLine := makeKeyscanLine(t, "[vps.example]:2222")
	scanner := writeScanner(t, keyLine)
	ui := &trustHostUI{interactive: true, prompt: "SHA256:not-the-fingerprint"}
	err := RunTrustHostKey(context.Background(), VPSSSHConfig{Host: "vps.example", Port: 2222, KnownHostsFile: path}, scanner, ui)
	if err == nil {
		t.Fatal("expected fingerprint mismatch")
	}
	contents, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(contents) != old {
		t.Fatalf("known_hosts changed on mismatch: %q", contents)
	}
}

func TestRunTrustHostKeyWritesSelectedKeyAndPreservesEntries(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "known_hosts")
	old := "existing.example ssh-ed25519 AAAAexisting\n"
	if err := os.WriteFile(path, []byte(old), 0o640); err != nil {
		t.Fatal(err)
	}
	first := makeKeyscanLine(t, "[vps.example]:2222")
	second := makeKeyscanLine(t, "[vps.example]:2222")
	candidate := parseHostKeyScan([]byte(first+second), "[vps.example]:2222")
	if len(candidate) != 2 {
		t.Fatal("test expected two distinct candidate keys")
	}
	selected := candidate[1]
	scanner := writeScanner(t, first+second)
	ui := &trustHostUI{interactive: true, prompt: selected.fingerprint, accepted: true}
	if err := RunTrustHostKey(context.Background(), VPSSSHConfig{Host: "vps.example", Port: 2222, KnownHostsFile: path}, scanner, ui); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := old + "[vps.example]:2222 " + selected.keyType + " " + selected.keyBase64 + "\n"
	if string(contents) != want {
		t.Fatalf("known_hosts = %q, want %q", contents, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("known_hosts mode = %o, want 600", info.Mode().Perm())
	}
}

func TestRunTrustHostKeyMatchingFingerprintStillRequiresAcceptance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	keyLine := makeKeyscanLine(t, "vps.example")
	selected := parseHostKeyScan([]byte(keyLine), "vps.example")[0]
	ui := &trustHostUI{interactive: true, prompt: selected.fingerprint, accepted: false}
	err := RunTrustHostKey(context.Background(), VPSSSHConfig{Host: "vps.example", Port: 22, KnownHostsFile: path}, writeScanner(t, keyLine), ui)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("known_hosts exists after declined acceptance: %v", err)
	}
}

func makeKeyscanLine(t *testing.T, token string) string {
	t.Helper()
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s %s %s\n", token, key.Type(), base64.StdEncoding.EncodeToString(key.Marshal()))
}

func writeScanner(t *testing.T, output string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh-keyscan")
	script := "#!/bin/sh\nprintf '%s' " + shellQuote(output)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

type trustHostUI struct {
	interactive bool
	prompt      string
	accepted    bool
	messages    []string
}

func (ui *trustHostUI) Interactive() bool      { return ui.interactive }
func (ui *trustHostUI) Info(message string)    { ui.messages = append(ui.messages, message) }
func (ui *trustHostUI) Success(message string) { ui.messages = append(ui.messages, message) }
func (ui *trustHostUI) Warn(message string)    { ui.messages = append(ui.messages, message) }
func (ui *trustHostUI) Error(message string)   { ui.messages = append(ui.messages, message) }
func (ui *trustHostUI) Select(string, []string) (int, error) {
	return 0, fmt.Errorf("unexpected selection")
}
func (ui *trustHostUI) Prompt(Setting) (string, error) { return ui.prompt, nil }
func (ui *trustHostUI) Confirm(string) (bool, error)   { return ui.accepted, nil }

func TestRunProjectHostKeyTrustLoadsSelectedProfileAndUsesExplicitFingerprint(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(directory, "known_hosts")
	profiles := testTargetProfiles()
	profile := profiles.Profiles["production"]
	profile.SSH.KnownHostsFile = knownHosts
	profiles.Profiles["production"] = profile
	profilesPath := filepath.Join(directory, "targets.yml")
	if err := SaveTargetProfiles(profilesPath, profiles); err != nil {
		t.Fatal(err)
	}
	line := makeKeyscanLine(t, "ops.example.invalid")
	key := parseHostKeyScan([]byte(line), "ops.example.invalid")[0]
	scanner := writeScanner(t, line)
	t.Setenv("PATH", filepath.Dir(scanner)+string(os.PathListSeparator)+os.Getenv("PATH"))
	ui := &trustHostUI{interactive: true, prompt: key.fingerprint, accepted: true}
	if err := RunProjectHostKeyTrust(context.Background(), ProjectContext{Manifest: deploymentTestManifest()}, profilesPath, ui); err != nil {
		t.Fatalf("RunProjectHostKeyTrust() error = %v", err)
	}
	contents, err := os.ReadFile(knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "ops.example.invalid "+key.keyType+" "+key.keyBase64+"\n" {
		t.Fatalf("saved host key = %q", contents)
	}
}
