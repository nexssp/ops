package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxPostgresBackupBytes          int64 = 16 << 30
	maxPostgresBackupInventoryBytes       = 4 << 20
)

var (
	backupIDPattern     = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-z0-9]{8}$`)
	backupDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// PostgresBackupRecord describes one complete, checksum-verified OPS snapshot.
type PostgresBackupRecord struct {
	ID              string
	Time            time.Time
	Size            int64
	SHA256          string
	PostgreSQLMajor int
}

// PostgresBackupManagementClient exposes only declared generic PostgreSQL backup operations.
type PostgresBackupManagementClient interface {
	ListPostgresBackups(context.Context, ProjectContext) ([]PostgresBackupRecord, error)
	DownloadPostgresBackup(context.Context, ProjectContext, string, string) (string, error)
}

type PostgresBackupDestinationResolver interface {
	ResolvePostgresBackupDestination(context.Context, ProjectContext, string) (string, error)
}

func validateGenericBackupProject(project ProjectContext) error {
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil || project.Manifest.OPS.Deployment.PostgresBackup == nil {
		return fmt.Errorf("generic backup management requires ops.deployment.postgres_backup")
	}
	return nil
}

func (client VPSAdapterClient) ListPostgresBackups(ctx context.Context, project ProjectContext) ([]PostgresBackupRecord, error) {
	if err := validateGenericBackupProject(project); err != nil {
		return nil, err
	}
	_, profile, binding, err := client.sharedAdapter().target(project)
	if err != nil {
		return nil, err
	}
	if err := ValidateTargetProfiles(TargetProfilesFile{Version: TargetProfilesVersion, Profiles: map[string]VPSProfile{profile.profileName: profile}}); err != nil {
		return nil, fmt.Errorf("private target profile is invalid: %w", err)
	}
	if binding.BackupRoot == "" {
		return nil, fmt.Errorf("private PostgreSQL backup root is not configured")
	}
	return client.releaseDriver().ListPostgresBackups(ctx, profile.SSH, binding.BackupRoot)
}

func (client VPSAdapterClient) DownloadPostgresBackup(ctx context.Context, project ProjectContext, id, destination string) (string, error) {
	if err := validateGenericBackupProject(project); err != nil {
		return "", err
	}
	_, profile, binding, err := client.sharedAdapter().target(project)
	if err != nil {
		return "", err
	}
	if err := ValidateTargetProfiles(TargetProfilesFile{Version: TargetProfilesVersion, Profiles: map[string]VPSProfile{profile.profileName: profile}}); err != nil {
		return "", fmt.Errorf("private target profile is invalid: %w", err)
	}
	if binding.BackupRoot == "" {
		return "", fmt.Errorf("private PostgreSQL backup root is not configured")
	}
	destination, err = client.ResolvePostgresBackupDestination(ctx, project, destination)
	if err != nil {
		return "", err
	}
	return client.releaseDriver().DownloadPostgresBackup(ctx, profile.SSH, binding.BackupRoot, id, destination)
}

func (client VPSAdapterClient) ResolvePostgresBackupDestination(ctx context.Context, project ProjectContext, requested string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateGenericBackupProject(project); err != nil {
		return "", err
	}
	_, _, binding, err := client.sharedAdapter().target(project)
	if err != nil {
		return "", err
	}
	if requested == "" {
		requested = binding.LocalBackupDirectory
	}
	if requested == "" {
		return "", fmt.Errorf("local PostgreSQL backup destination is not configured; run nexssops target")
	}
	requested, err = filepath.Abs(requested)
	if err != nil {
		return "", fmt.Errorf("resolve local PostgreSQL backup destination")
	}
	if err := ensureTargetProfilesPathOutsideProject(requested, project.Dir); err != nil {
		return "", fmt.Errorf("local PostgreSQL backup destination: %w", err)
	}
	return requested, nil
}

func (driver *VPSReleaseDriver) ListPostgresBackups(ctx context.Context, sshConfig VPSSSHConfig, root string) ([]PostgresBackupRecord, error) {
	if !path.IsAbs(root) || len(root) > 4096 {
		return nil, fmt.Errorf("invalid remote backup root")
	}
	program := postgresBackupInventoryScript(root)
	out, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return nil, fmt.Errorf("read or verify remote PostgreSQL backup inventory over strict-host SSH (check target reachability, host-key trust, and backup-root access): %w", err)
	}
	if len(out) > maxPostgresBackupInventoryBytes {
		return nil, fmt.Errorf("remote backup inventory exceeds limit")
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(out) == 0 || len(lines) == 1 && lines[0] == "" {
		return []PostgresBackupRecord{}, nil
	}
	records := make([]PostgresBackupRecord, 0, len(lines))
	seen := map[string]bool{}
	for _, line := range lines {
		fields := strings.Split(line, "\t")
		if len(fields) != 5 || !backupIDPattern.MatchString(fields[0]) || seen[fields[0]] || !backupDigestPattern.MatchString(fields[3]) {
			return nil, fmt.Errorf("malformed PostgreSQL backup inventory record")
		}
		stamp, err := time.Parse("20060102T150405Z", fields[0][:16])
		if err != nil {
			return nil, fmt.Errorf("malformed PostgreSQL backup timestamp")
		}
		size, e1 := strconv.ParseInt(fields[2], 10, 64)
		major, e2 := strconv.Atoi(fields[4])
		if e1 != nil || size < 1 || size > maxPostgresBackupBytes || e2 != nil || major < 9 || major > 99 {
			return nil, fmt.Errorf("malformed PostgreSQL backup metadata")
		}
		seen[fields[0]] = true
		records = append(records, PostgresBackupRecord{ID: fields[0], Time: stamp, Size: size, SHA256: fields[3], PostgreSQLMajor: major})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Time.Equal(records[j].Time) {
			return records[i].ID > records[j].ID
		}
		return records[i].Time.After(records[j].Time)
	})
	return records, nil
}

func postgresBackupInventoryScript(root string) string {
	base := shellQuote(root)
	return "set -eu; root=" + base + "; [ ! -L \"$root\" ] && [ -d \"$root\" ] || exit 2; " +
		"for d in \"$root\"/*; do [ -e \"$d\" ] || [ -L \"$d\" ] || continue; [ -d \"$d\" ] && [ ! -L \"$d\" ] || continue; id=${d##*/}; case \"$id\" in ????????T??????Z-????????) ;; *) continue ;; esac; " +
		"case \"$id\" in *[!A-Za-z0-9._-]*|'') exit 2 ;; esac; dump=\"$d/database.dump\"; sums=\"$d/SHA256SUMS\"; meta=\"$d/metadata.txt\"; " +
		"[ -e \"$dump\" ] && [ -e \"$sums\" ] && [ -e \"$meta\" ] || continue; [ ! -L \"$dump\" ] && [ -f \"$dump\" ] && [ ! -L \"$sums\" ] && [ -f \"$sums\" ] && [ ! -L \"$meta\" ] && [ -f \"$meta\" ] || exit 2; " +
		"[ \"$(find \"$d\" -mindepth 1 -maxdepth 1 -type f | wc -l)\" -eq 3 ] && [ \"$(find \"$d\" -mindepth 1 -maxdepth 1 ! -type f | wc -l)\" -eq 0 ] || exit 2; " +
		"[ \"$(wc -c < \"$sums\")\" -le 256 ] && [ \"$(wc -c < \"$meta\")\" -le 128 ] || exit 2; " +
		"(cd -- \"$d\" && [ \"$(cat SHA256SUMS)\" = \"$(sha256sum database.dump)\" ] && sha256sum -c SHA256SUMS >/dev/null) || exit 2; " +
		"sum=$(cut -d' ' -f1 \"$sums\"); bytes=$(stat -c %s \"$dump\"); major=$(sed -n 's/^postgres_server_major=//p' \"$meta\"); [ \"$(wc -l < \"$meta\")\" -eq 1 ]; " +
		"case \"$sum:$bytes:$major\" in *[!0-9a-f:]*) exit 2 ;; esac; [ ${#sum} -eq 64 ] && [ \"$bytes\" -gt 0 ] && [ \"$bytes\" -le 17179869184 ] && [ \"$major\" -ge 9 ] && [ \"$major\" -le 99 ] || exit 2; " +
		"printf '%s\\t%s\\t%s\\t%s\\t%s\\n' \"$id\" \"${id%-????????}\" \"$bytes\" \"$sum\" \"$major\"; done"
}

func (driver *VPSReleaseDriver) DownloadPostgresBackup(ctx context.Context, sshConfig VPSSSHConfig, root, id, destination string) (string, error) {
	if !backupIDPattern.MatchString(id) || !path.IsAbs(root) || strings.TrimSpace(destination) == "" {
		return "", fmt.Errorf("invalid backup download request")
	}
	records, err := driver.ListPostgresBackups(ctx, sshConfig, root)
	if err != nil {
		return "", err
	}
	var selected *PostgresBackupRecord
	for i := range records {
		if records[i].ID == id {
			selected = &records[i]
			break
		}
	}
	if selected == nil {
		return "", fmt.Errorf("selected PostgreSQL backup is not present in the verified inventory")
	}
	if err := os.MkdirAll(destination, 0o700); err != nil {
		return "", fmt.Errorf("create private download destination")
	}
	destination, err = filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(destination)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		return "", fmt.Errorf("download destination must be a private non-symlink directory (mode 0700)")
	}
	final := filepath.Join(destination, id)
	if _, err := os.Lstat(final); err == nil {
		return "", fmt.Errorf("refusing to overwrite an existing backup download")
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect download destination")
	}
	tmpDir, err := os.MkdirTemp(destination, "."+id+"-*.part")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return "", fmt.Errorf("secure temporary backup bundle")
	}
	dumpPath := filepath.Join(tmpDir, "database.dump")
	dump, err := os.OpenFile(dumpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create private snapshot dump")
	}
	program := "set -eu; root=" + shellQuote(root) + "; d=\"$root/" + id + "\"; [ ! -L \"$root\" ] && [ -d \"$root\" ] && [ ! -L \"$d\" ] && [ -d \"$d\" ] && [ ! -L \"$d/database.dump\" ] && [ -f \"$d/database.dump\" ] && [ ! -L \"$d/SHA256SUMS\" ] && [ ! -L \"$d/metadata.txt\" ] || exit 2; " +
		"[ \"$(cat -- \"$d/SHA256SUMS\")\" = " + shellQuote(selected.SHA256+"  database.dump") + " ] && [ \"$(cat -- \"$d/metadata.txt\")\" = " + shellQuote(fmt.Sprintf("postgres_server_major=%d", selected.PostgreSQLMajor)) + " ] && [ \"$(stat -c %s -- \"$d/database.dump\")\" = " + shellQuote(strconv.FormatInt(selected.Size, 10)) + " ] || exit 2; (cd -- \"$d\" && sha256sum -c SHA256SUMS >/dev/null); cat -- \"$d/database.dump\""
	hash := sha256.New()
	writer := io.MultiWriter(dump, hash)
	if err = driver.sshToWriter(ctx, sshConfig, program, writer, maxPostgresBackupBytes); err != nil {
		dump.Close()
		return "", fmt.Errorf("stream PostgreSQL backup download over strict-host SSH: %w", err)
	}
	info, err = dump.Stat()
	if err != nil || info.Size() != selected.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), selected.SHA256) {
		dump.Close()
		return "", fmt.Errorf("downloaded PostgreSQL backup checksum does not match selected record")
	}
	if err = dump.Sync(); err != nil {
		dump.Close()
		return "", err
	}
	if err = dump.Close(); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "SHA256SUMS"), []byte(selected.SHA256+"  database.dump\n"), 0o600); err != nil {
		return "", fmt.Errorf("write verified snapshot checksum file")
	}
	metadata := []byte(fmt.Sprintf("postgres_server_major=%d\n", selected.PostgreSQLMajor))
	if err := os.WriteFile(filepath.Join(tmpDir, "metadata.txt"), metadata, 0o600); err != nil {
		return "", fmt.Errorf("write verified snapshot metadata")
	}
	if err := os.Mkdir(final, 0o700); err != nil {
		return "", fmt.Errorf("reserve backup bundle destination without overwriting")
	}
	installed := false
	defer func() {
		if !installed {
			_ = os.RemoveAll(final)
		}
	}()
	for _, name := range []string{"database.dump", "SHA256SUMS", "metadata.txt"} {
		if err := os.Link(filepath.Join(tmpDir, name), filepath.Join(final, name)); err != nil {
			return "", fmt.Errorf("install complete backup bundle without overwriting destination")
		}
	}
	installed = true
	return final, nil
}

// sshToWriter streams stdout with a hard byte ceiling and strict host-key settings.
func (driver *VPSReleaseDriver) sshToWriter(ctx context.Context, sshConfig VPSSSHConfig, program string, destination io.Writer, limit int64) error {
	sshPath := driver.SSHPath
	if sshPath == "" {
		sshPath = "ssh"
	}
	if err := verifyOpenSSHConfigPin(ctx, sshConfig, sshPath); err != nil {
		return err
	}
	identityFile := sshConfig.IdentityFile
	if sshConfig.HostAlias != "" && len(sshConfig.IdentityFiles) > 0 {
		identityFile = sshConfig.IdentityFiles[0]
	}
	identityFileState := inspectSSHIdentityFile(identityFile)
	args := []string{"-v", "-T"}
	if sshConfig.HostAlias == "" {
		args = append(args, "-p", strconv.Itoa(sshConfig.Port))
	} else {
		pinnedConfigPath, err := writePinnedOpenSSHConfig(sshConfig)
		if err != nil {
			return err
		}
		defer os.Remove(pinnedConfigPath)
		args = append(args, "-F", pinnedConfigPath)
	}
	args = append(args, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "GlobalKnownHostsFile=none", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=2")
	if sshConfig.HostAlias == "" && sshConfig.IdentityFile != "" {
		args = append(args, "-i", sshConfig.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	known, err := effectiveKnownHostsPath(sshConfig)
	if err != nil {
		return err
	}
	knownOption, err := openSSHConfigValue(known)
	if err != nil {
		return err
	}
	args = append(args, "-o", "UserKnownHostsFile="+knownOption)
	sshDestination := sshConfig.HostAlias
	if sshDestination == "" {
		host := sshConfig.Host
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		sshDestination = sshConfig.User + "@" + host
	}
	args = append(args, sshDestination, "sh -c "+shellQuote(remoteEnvironmentBootstrap)+" sh sh -c "+shellQuote(program))
	timeout := driver.SSHCommandTimeout
	if timeout <= 0 {
		timeout = defaultSSHCommandTimeout
	}
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(commandCtx, sshPath, args...)
	cmd.Stdin = strings.NewReader("\n")
	var stderr sshDiagnosticBuffer
	stderr.limit = maxSSHDiagnosticBytes
	defer clear(stderr.data)
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return &safeSSHCommandError{message: "strict-host SSH command failed before a remote exit status was available", cause: err}
	}
	limited := &io.LimitedReader{R: stdout, N: limit + 1}
	if err = cmd.Start(); err != nil {
		return &safeSSHCommandError{message: "strict-host SSH command failed before a remote exit status was available", cause: err}
	}
	n, copyErr := io.Copy(destination, limited)
	if copyErr != nil || n > limit {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if commandCtx.Err() != nil {
		return commandCtx.Err()
	}
	if copyErr != nil {
		return &safeSSHCommandError{message: "failed to stream remote backup data into the private local destination", cause: copyErr}
	}
	if n > limit {
		return fmt.Errorf("remote backup exceeds download size limit")
	}
	if waitErr != nil {
		return classifySSHCommandFailure(waitErr, stderr.data, stderr.truncated, identityFileState)
	}
	return nil
}

// RunPostgresBackupList prints only checksum-verified generic PostgreSQL snapshots.
func RunPostgresBackupList(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateGenericBackupProject(project); err != nil {
		return err
	}
	manager, ok := client.(PostgresBackupManagementClient)
	if !ok {
		return fmt.Errorf("selected adapter does not support PostgreSQL backup management")
	}
	records, err := manager.ListPostgresBackups(ctx, project)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		ui.Info("No verified OPS PostgreSQL backups were found.")
		return nil
	}
	for _, r := range records {
		ui.Info(fmt.Sprintf("%s — %s — %d bytes — SHA256 %s — PostgreSQL %d", r.ID, r.Time.UTC().Format(time.RFC3339), r.Size, r.SHA256, r.PostgreSQLMajor))
	}
	return nil
}

// RunPostgresBackupDownload requires affirmative confirmation and selects an ID interactively when omitted.
func RunPostgresBackupDownload(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI, id, destination string) error {
	if err := validateGenericBackupProject(project); err != nil {
		return err
	}
	manager, ok := client.(PostgresBackupManagementClient)
	if !ok {
		return fmt.Errorf("selected adapter does not support PostgreSQL backup management")
	}
	records, err := manager.ListPostgresBackups(ctx, project)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		ui.Info("No verified OPS PostgreSQL backups were found.")
		return nil
	}
	if id == "" {
		if !ui.Interactive() {
			return fmt.Errorf("an interactive terminal or explicit backup ID is required")
		}
		options := make([]string, len(records))
		for i, r := range records {
			options[i] = fmt.Sprintf("%s — %s — %d bytes", r.ID, r.Time.UTC().Format(time.RFC3339), r.Size)
		}
		choice, e := ui.Select("Choose a verified PostgreSQL backup", options)
		if errors.Is(e, io.EOF) {
			return nil
		}
		if e != nil {
			return e
		}
		if choice < 1 || choice > len(records) {
			return fmt.Errorf("invalid PostgreSQL backup selection")
		}
		id = records[choice-1].ID
	}
	var selected *PostgresBackupRecord
	for i := range records {
		if records[i].ID == id {
			selected = &records[i]
			break
		}
	}
	if selected == nil {
		return fmt.Errorf("backup ID is not in the verified inventory")
	}
	resolver, ok := client.(PostgresBackupDestinationResolver)
	if !ok {
		return fmt.Errorf("selected adapter does not resolve a private PostgreSQL backup destination")
	}
	destination, err = resolver.ResolvePostgresBackupDestination(ctx, project, destination)
	if err != nil {
		return err
	}
	ui.Warn(fmt.Sprintf("Selected backup %s (%d bytes, SHA256 %s). Complete snapshot bundle destination: %s", id, selected.Size, selected.SHA256, destination))
	confirmed, e := ui.Confirm("Download this verified PostgreSQL dump to the private local destination? No restore will be performed.")
	if errors.Is(e, io.EOF) || !confirmed && e == nil {
		return nil
	}
	if e != nil {
		return e
	}
	if !confirmed {
		return nil
	}
	file, err := manager.DownloadPostgresBackup(ctx, project, id, destination)
	if err != nil {
		return err
	}
	ui.Success("Verified PostgreSQL backup downloaded to " + file)
	return nil
}
