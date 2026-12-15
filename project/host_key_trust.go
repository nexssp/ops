package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	hostKeyScanTimeout   = 10 * time.Second
	hostKeyScanMaxOutput = 1 << 20
)

var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

// RunTrustHostKey scans a VPS SSH endpoint and records one host key only after
// the operator confirms its fingerprint against the provider's console.
// It never opens an SSH session or executes a remote command.
func RunTrustHostKey(ctx context.Context, config VPSSSHConfig, scannerPath string, ui SetupUI) error {
	if ctx == nil {
		return fmt.Errorf("host-key trust requires a context")
	}
	if ui == nil || !ui.Interactive() {
		return fmt.Errorf("host-key trust requires an interactive terminal")
	}
	if err := verifyOpenSSHConfigPin(ctx, config, ""); err != nil {
		return err
	}
	token, err := hostKeyToken(config)
	if err != nil {
		return err
	}
	if strings.TrimSpace(scannerPath) == "" {
		scannerPath = "ssh-keyscan"
	}
	scanCtx, cancel := context.WithTimeout(ctx, hostKeyScanTimeout)
	defer cancel()
	cmd := exec.CommandContext(scanCtx, scannerPath, "-T", strconv.Itoa(int(hostKeyScanTimeout/time.Second)), "-p", strconv.Itoa(config.Port), config.Host)
	var output hostKeyScanBuffer
	output.limit = hostKeyScanMaxOutput
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ssh-keyscan failed: %w", err)
	}
	if output.exceeded {
		return fmt.Errorf("ssh-keyscan output exceeded the safety limit")
	}
	keys := parseHostKeyScan(output.Bytes(), token)
	if len(keys) == 0 {
		return fmt.Errorf("ssh-keyscan returned no usable host keys for %s", token)
	}
	options := make([]string, len(keys))
	for i, candidate := range keys {
		options[i] = fmt.Sprintf("%s  %s", candidate.algorithm, candidate.fingerprint)
		ui.Info("Scanned host key: " + options[i])
	}
	ui.Info("Compare a fingerprint independently with the VPS provider console. Type the exact matching fingerprint to trust that key.")
	fingerprint, err := ui.Prompt(Setting{ID: "host_key_fingerprint", Label: "Verified host-key SHA256 fingerprint", Description: "Type the exact fingerprint you independently verified in the VPS provider console.", Type: SettingString, Required: true})
	if err != nil {
		return err
	}
	fingerprint = strings.TrimSpace(fingerprint)
	var selected *scannedHostKey
	for i := range keys {
		if fingerprint != "" && fingerprint == keys[i].fingerprint {
			selected = &keys[i]
			break
		}
	}
	if selected == nil {
		return fmt.Errorf("fingerprint did not exactly match a scanned host key; known_hosts was not changed")
	}
	ui.Info("Selected SHA-256 fingerprint: " + selected.fingerprint)
	confirmed, err := ui.Confirm("After comparing this exact fingerprint with the VPS provider console, accept and save this SSH host key?")
	if err != nil {
		return fmt.Errorf("read explicit host-key acceptance: %w", err)
	}
	if !confirmed {
		ui.Info("Host-key trust cancelled; known_hosts was not changed.")
		return nil
	}
	path, err := effectiveKnownHostsPath(config)
	if err != nil {
		return err
	}
	if err := appendTrustedHostKey(path, token, *selected); err != nil {
		return err
	}
	ui.Success("Verified SSH host key added to the configured known-hosts file.")
	return nil
}

type scannedHostKey struct {
	algorithm   string
	keyType     string
	keyBase64   string
	fingerprint string
}

func hostKeyToken(config VPSSSHConfig) (string, error) {
	host := strings.TrimSpace(config.Host)
	if host == "" || !hostNamePattern.MatchString(host) || strings.ContainsAny(host, "[]%") || config.Port < 1 || config.Port > 65535 {
		return "", fmt.Errorf("invalid SSH host or port")
	}
	if config.Port == 22 {
		return strings.Trim(host, "[]"), nil
	}
	return fmt.Sprintf("[%s]:%d", strings.Trim(host, "[]"), config.Port), nil
}

func parseHostKeyScan(data []byte, token string) []scannedHostKey {
	var result []scannedHostKey
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != token {
			continue
		}
		parsed, err := ssh.ParsePublicKey(decodeKey(fields[2]))
		if err != nil || parsed.Type() != fields[1] {
			continue
		}
		digest := sha256.Sum256(parsed.Marshal())
		fingerprint := "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
		if seen[fingerprint] {
			continue
		}
		seen[fingerprint] = true
		result = append(result, scannedHostKey{algorithm: parsed.Type(), keyType: fields[1], keyBase64: fields[2], fingerprint: fingerprint})
	}
	return result
}

func decodeKey(encoded string) []byte {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		decoded, _ = base64.RawStdEncoding.DecodeString(encoded)
	}
	return decoded
}

type hostKeyScanBuffer struct {
	bytes.Buffer
	limit    int
	exceeded bool
}

func (buffer *hostKeyScanBuffer) Write(data []byte) (int, error) {
	if buffer.Len()+len(data) > buffer.limit {
		buffer.exceeded = true
		remaining := buffer.limit - buffer.Len()
		if remaining > 0 {
			_, _ = buffer.Buffer.Write(data[:remaining])
		}
		return len(data), nil
	}
	return buffer.Buffer.Write(data)
}

func appendTrustedHostKey(path, token string, key scannedHostKey) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create private known-hosts directory: %w", err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || (runtime.GOOS != "windows" && dirInfo.Mode().Perm()&0o077 != 0) {
		return fmt.Errorf("known-hosts parent must be a private non-symlink directory")
	}
	var existing []byte
	var original os.FileInfo
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxKnownHostsFileSize {
			return fmt.Errorf("known-hosts file is unsafe or exceeds the size limit")
		}
		original = info
		file, openErr := os.Open(path)
		if openErr != nil {
			return fmt.Errorf("open known-hosts file: %w", openErr)
		}
		openedInfo, statErr := file.Stat()
		if statErr != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
			_ = file.Close()
			return fmt.Errorf("known-hosts file changed while opening")
		}
		existing, err = io.ReadAll(io.LimitReader(file, maxKnownHostsFileSize+1))
		closeErr := file.Close()
		if err != nil || closeErr != nil || len(existing) > maxKnownHostsFileSize {
			return fmt.Errorf("read known-hosts file safely")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect known-hosts file: %w", err)
	}
	line := []byte(token + " " + key.keyType + " " + key.keyBase64 + "\n")
	if len(existing)+len(line) > maxKnownHostsFileSize {
		return fmt.Errorf("known-hosts file would exceed the size limit")
	}
	contents := append(append([]byte(nil), existing...), line...)
	temp, err := os.CreateTemp(dir, ".known_hosts-*")
	if err != nil {
		return fmt.Errorf("create private known-hosts temporary file: %w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(contents); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	current, statErr := os.Lstat(path)
	if original == nil {
		if statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("known-hosts file changed during trust operation")
		}
	} else if statErr != nil || !current.Mode().IsRegular() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(original, current) {
		return fmt.Errorf("known-hosts file changed during trust operation")
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("atomically update known-hosts file: %w", err)
	}
	return nil
}

// RunProjectHostKeyTrust loads the selected private VPS profile and asks the
// operator to compare and explicitly accept one scanned SHA-256 fingerprint.
func RunProjectHostKeyTrust(ctx context.Context, project ProjectContext, profilesPath string, ui SetupUI) error {
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil {
		return fmt.Errorf("host-key trust requires a project using ops.adapter: vps")
	}
	if strings.TrimSpace(profilesPath) == "" {
		var err error
		profilesPath, err = DefaultTargetProfilesPath()
		if err != nil {
			return err
		}
	}
	config, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		return err
	}
	profileName := config.ActiveProfiles[project.Manifest.Project.Name]
	if profileName == "" {
		profileName = project.Manifest.OPS.Deployment.Profile
	}
	profile, exists := config.Profiles[profileName]
	if !exists {
		return fmt.Errorf("private VPS target profile %q is not configured; run nexssops target first", profileName)
	}
	return RunTrustHostKey(ctx, profile.SSH, "", ui)
}
