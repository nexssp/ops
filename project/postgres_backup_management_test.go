package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func backupFixture(t *testing.T, root, id, contents string, major int) string {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dump := []byte(contents)
	if err := os.WriteFile(filepath.Join(dir, "database.dump"), dump, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(dump)
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(fmt.Sprintf("%s  database.dump\n", hex.EncodeToString(digest[:]))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.txt"), []byte(fmt.Sprintf("postgres_server_major=%d\n", major)), 0o600); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(digest[:])
}

func fakeBackupSSH(t *testing.T) string {
	t.Helper()
	ssh := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return ssh
}

func TestRunConfiguredPostgresBackupPreservesSanitizedRemoteFailure(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "psql"), []byte("#!/bin/sh\nprintf 'permission denied at /srv/private; DATABASE_URL=secret-marker\\n' >&2\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	project := ProjectContext{Manifest: Manifest{OPS: OPSMetadata{Deployment: &DeploymentSpec{
		PostgresBackup: &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"},
	}}}}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{BackupRoot: filepath.Join(t.TempDir(), "backups")}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	err := driver.runConfiguredBackup(context.Background(), project, profile, binding, map[string]string{
		"DATABASE_URL": "postgres://user:password-marker@localhost/database",
	}, "activate", "20261218T114400Z-abcdefgh", "/srv/app/releases/20261218T114400Z-abcdefgh")
	if err == nil {
		t.Fatal("runConfiguredBackup() succeeded despite a failing psql command")
	}
	for _, want := range []string{
		"verified PostgreSQL backup failed",
		"remote command failed with exit status 7",
		"remote diagnostic (sanitized): permission denied",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("runConfiguredBackup() error = %v, want it to include %q", err, want)
		}
	}
	for _, unsafe := range []string{"/srv/private", "secret-marker", "password-marker", "localhost/database"} {
		if strings.Contains(err.Error(), unsafe) {
			t.Errorf("runConfiguredBackup() error exposed sensitive output %q: %v", unsafe, err)
		}
	}
	var sshFailure *safeSSHCommandError
	if !errors.As(err, &sshFailure) {
		t.Fatalf("runConfiguredBackup() error chain = %T, want preserved safe SSH failure", err)
	}
}

func TestListPostgresBackupsVerifiesAndSorts(t *testing.T) {
	root := t.TempDir()
	newID, oldID := "20261212T180000Z-abcdefgh", "20261211T180000Z-abcdefgh"
	backupFixture(t, root, oldID, "older dump", 15)
	backupFixture(t, root, newID, "newer dump", 16)
	// Incomplete snapshots and symlinked snapshots are not inventory entries.
	if err := os.Mkdir(filepath.Join(root, "20261210T180000Z-abcdefgh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, oldID), filepath.Join(root, "20261209T180000Z-abcdefgh")); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	got, err := driver.ListPostgresBackups(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != newID || got[1].ID != oldID || got[0].PostgreSQLMajor != 16 {
		t.Fatalf("unexpected inventory: %#v", got)
	}
	if err := os.WriteFile(filepath.Join(root, oldID, "database.dump"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.ListPostgresBackups(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root); err == nil || !strings.Contains(err.Error(), "inventory") {
		t.Fatalf("tampered snapshot list error = %v, want fail closed", err)
	}
}

func TestDownloadPostgresBackupStreamsVerifiedPrivateFile(t *testing.T) {
	root := t.TempDir()
	id := "20261212T180000Z-abcdefgh"
	contents := strings.Repeat("postgres backup bytes\n", 1000)
	backupFixture(t, root, id, contents, 16)
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	got, err := driver.DownloadPostgresBackup(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root, id, output)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(got, "database.dump"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != contents {
		t.Fatal("downloaded contents differ")
	}
	info, err := os.Stat(filepath.Join(got, "database.dump"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", info.Mode().Perm())
	}
	sums, err := os.ReadFile(filepath.Join(got, "SHA256SUMS"))
	if err != nil || !strings.Contains(string(sums), "  database.dump\n") {
		t.Fatalf("snapshot bundle checksum file = %q, err = %v", sums, err)
	}
	metadata, err := os.ReadFile(filepath.Join(got, "metadata.txt"))
	if err != nil || string(metadata) != "postgres_server_major=16\n" {
		t.Fatalf("snapshot bundle metadata = %q, err = %v", metadata, err)
	}
	if _, err := driver.DownloadPostgresBackup(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root, id, output); err == nil {
		t.Fatal("download overwrote existing snapshot bundle")
	}
}

func TestListStagedReleasesUsesVerifiedIncomingInventory(t *testing.T) {
	root := t.TempDir()
	ids := []string{"20261212T180000Z-abcdefgh", "v0.4.94"}
	archive := []byte("verified staged release archive")
	digest := sha256.Sum256(archive)
	digestText := hex.EncodeToString(digest[:])
	for _, id := range ids {
		incoming := filepath.Join(root, "incoming", id)
		if err := os.MkdirAll(incoming, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(incoming, "release.tar.gz"), archive, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(incoming, "release.tar.gz.sha256"), []byte(digestText+"  release.tar.gz\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	records, err := driver.ListStagedReleases(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != len(ids) {
		t.Fatalf("staged inventory = %#v, want both timestamp and version-tag releases", records)
	}
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		if record.Size != int64(len(archive)) || record.SHA256 != digestText {
			t.Fatalf("staged inventory record = %#v, want verified archive metadata", record)
		}
		seen[record.ID] = true
	}
	for _, id := range ids {
		if !seen[id] {
			t.Errorf("staged inventory omitted release %q", id)
		}
	}
}

type backupDownloadStub struct {
	records       []PostgresBackupRecord
	requestedPath string
	resolvedPath  string
	selectedID    string
	downloadPath  string
}

func (stub *backupDownloadStub) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (stub *backupDownloadStub) ListPostgresBackups(context.Context, ProjectContext) ([]PostgresBackupRecord, error) {
	return stub.records, nil
}

func (stub *backupDownloadStub) ResolvePostgresBackupDestination(_ context.Context, _ ProjectContext, requested string) (string, error) {
	stub.requestedPath = requested
	return stub.resolvedPath, nil
}

func (stub *backupDownloadStub) DownloadPostgresBackup(_ context.Context, _ ProjectContext, id, destination string) (string, error) {
	stub.selectedID = id
	stub.downloadPath = destination
	return filepath.Join(destination, id), nil
}

func TestRunPostgresBackupDownloadUsesOneBasedChoiceAndProfileDestination(t *testing.T) {
	project := ProjectContext{Dir: t.TempDir(), Manifest: Manifest{OPS: OPSMetadata{Adapter: "vps", Deployment: &DeploymentSpec{PostgresBackup: &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"}}}}}
	stub := &backupDownloadStub{
		records: []PostgresBackupRecord{
			{ID: "20261212T180000Z-abcdefgh", Size: 100, SHA256: strings.Repeat("a", 64)},
			{ID: "20261211T180000Z-abcdefgh", Size: 200, SHA256: strings.Repeat("b", 64)},
		},
		resolvedPath: filepath.Join(t.TempDir(), "profile-backups"),
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{1}, confirms: []bool{true}}
	if err := RunPostgresBackupDownload(context.Background(), project, stub, ui, "", ""); err != nil {
		t.Fatalf("RunPostgresBackupDownload() error = %v", err)
	}
	if stub.requestedPath != "" {
		t.Fatalf("destination resolver input = %q, want profile default", stub.requestedPath)
	}
	if stub.selectedID != stub.records[0].ID || stub.downloadPath != stub.resolvedPath {
		t.Fatalf("selected ID=%q destination=%q", stub.selectedID, stub.downloadPath)
	}
}
