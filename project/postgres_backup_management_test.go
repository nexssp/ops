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

func installSuccessfulFakePostgresClients(t *testing.T, binDir string) {
	t.Helper()
	scripts := map[string]string{
		"psql": `#!/bin/sh
printf '160000\n'
`,
		"pg_dump": `#!/bin/sh
set -eu
if [ "${1:-}" = "--version" ]; then
  printf 'pg_dump (PostgreSQL) 16.2\n'
  exit 0
fi
destination=
for argument do
  case "$argument" in --file=*) destination=${argument#--file=} ;; esac
done
[ -n "$destination" ]
count=1
if [ -n "${NEXSS_TEST_PG_DUMP_COUNTER:-}" ]; then
  count=0
  if [ -f "$NEXSS_TEST_PG_DUMP_COUNTER" ]; then count=$(cat -- "$NEXSS_TEST_PG_DUMP_COUNTER"); fi
  count=$((count + 1))
  printf '%s\n' "$count" > "$NEXSS_TEST_PG_DUMP_COUNTER"
fi
printf 'snapshot-%s\n' "$count" > "$destination"
`,
		"pg_restore": `#!/bin/sh
if [ "${1:-}" != "--list" ]; then exit 2; fi
exit 0
`,
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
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
		"remote diagnostic (sanitized): PostgreSQL backup failed during server version query; permission denied",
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

func TestRunConfiguredPostgresBackupLogsSanitizedOutputWithoutServiceFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH and PostgreSQL executables require POSIX sh")
	}

	const (
		databaseURL = "postgres://private-user-marker:private-password-marker@private-host-marker:55432/private-db-marker?application_name=private-application-marker"
	)
	serviceFile, err := postgresBackupServiceFile(databaseURL)
	if err != nil {
		t.Fatalf("postgresBackupServiceFile() error = %v", err)
	}
	defer clear(serviceFile)

	binDir := t.TempDir()
	psqlScript := "#!/bin/sh\nprintf 'psql stdout diagnostic marker\\n'\nprintf 'connection failed host=private-host-marker port=55432 dbname=private-db-marker user=private-user-marker password=private-password-marker application_name=private-application-marker\\n' >&2\nprintf 'DSN=postgres://private-user-marker:private-password-marker@private-host-marker:55432/private-db-marker?application_name=private-application-marker\\n' >&2\ncat \"$PGSERVICEFILE\" >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(binDir, "psql"), []byte(psqlScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	sshScript := "#!/bin/sh\nprintf 'remote SSH stdout diagnostic marker\\n'\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(sshPath, []byte(sshScript), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewOperationLogStore(filepath.Join(workDir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	project := ProjectContext{Manifest: Manifest{OPS: OPSMetadata{Deployment: &DeploymentSpec{
		PostgresBackup: &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"},
	}}}}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{BackupRoot: filepath.Join(t.TempDir(), "backups")}
	driver := &VPSReleaseDriver{SSHPath: sshPath, operationLogs: store}
	err = driver.runConfiguredBackup(context.Background(), project, profile, binding, map[string]string{
		"DATABASE_URL": databaseURL,
	}, "activate", "20261218T114400Z-abcdefgh", "/srv/app/releases/20261218T114400Z-abcdefgh")
	if err == nil {
		t.Fatal("runConfiguredBackup() succeeded despite a failing psql command")
	}
	entry, err := store.Latest()
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if entry.OutputOmittedReason != "" {
		t.Fatalf("service-file failure output was omitted: %q", entry.OutputOmittedReason)
	}
	if !strings.Contains(entry.Stdout, "remote SSH stdout diagnostic marker") {
		t.Errorf("captured stdout = %q, want remote diagnostic output", entry.Stdout)
	}
	for _, useful := range []string{"NEXSS_OPS_BACKUP_FAILURE: server_version_query", "connection failed"} {
		if !strings.Contains(entry.Stderr, useful) {
			t.Errorf("captured stderr = %q, want useful diagnostic %q", entry.Stderr, useful)
		}
	}
	if entry.Truncated {
		t.Error("small fixture output was unexpectedly truncated")
	}

	logData, err := os.ReadFile(filepath.Join(store.directory, entry.ID+".json"))
	if err != nil {
		t.Fatalf("read persisted log: %v", err)
	}
	logged := string(logData)
	for _, private := range []string{
		"private-password-marker", "private-host-marker", "private-user-marker", "private-db-marker", "55432",
		"private-application-marker", databaseURL, string(serviceFile),
	} {
		if strings.Contains(logged, private) {
			t.Errorf("persisted PostgreSQL failure log exposed private value %q", private)
		}
	}
}

func TestRunConfiguredPostgresBackupRetrySameActivationIDUsesUniqueNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH and PostgreSQL executables require POSIX sh")
	}
	binDir := t.TempDir()
	counter := filepath.Join(t.TempDir(), "pg-dump-counter")
	t.Setenv("NEXSS_TEST_PG_DUMP_COUNTER", counter)
	installSuccessfulFakePostgresClients(t, binDir)

	backupRoot := filepath.Join(t.TempDir(), "backups")
	releaseID := "20261218T141800Z-acde1234"
	legacyName := "pre-activate-" + releaseID
	legacyPath := filepath.Join(backupRoot, legacyName)
	if err := os.MkdirAll(legacyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyMarker := filepath.Join(legacyPath, "preserved.txt")
	if err := os.WriteFile(legacyMarker, []byte("previous attempt remains untouched"), 0o600); err != nil {
		t.Fatal(err)
	}

	project := ProjectContext{Manifest: Manifest{OPS: OPSMetadata{Deployment: &DeploymentSpec{
		PostgresBackup: &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL", ServerMajor: 16},
	}}}}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{BackupRoot: backupRoot}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	values := map[string]string{"DATABASE_URL": "postgres://backup-user:backup-password@localhost/database"}
	for attempt := 0; attempt < 2; attempt++ {
		if err := driver.runConfiguredBackup(context.Background(), project, profile, binding, values, "activate", releaseID, "/srv/app/releases/"+releaseID); err != nil {
			t.Fatalf("runConfiguredBackup() attempt %d error = %v", attempt+1, err)
		}
	}

	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", backupRoot, err)
	}
	if len(entries) != 3 {
		t.Fatalf("backup entries = %d (%v), want the legacy item plus two retry snapshots", len(entries), entries)
	}
	if data, err := os.ReadFile(legacyMarker); err != nil || string(data) != "previous attempt remains untouched" {
		t.Fatalf("legacy backup marker = %q, err = %v; previous item must remain unchanged", data, err)
	}

	var snapshotNames []string
	snapshots := make(map[string]string, 2)
	for _, entry := range entries {
		if entry.Name() == legacyName {
			continue
		}
		if !backupIDPattern.MatchString(entry.Name()) {
			t.Fatalf("retry backup item name %q is not a valid inventory ID", entry.Name())
		}
		snapshotNames = append(snapshotNames, entry.Name())
		data, err := os.ReadFile(filepath.Join(backupRoot, entry.Name(), "database.dump"))
		if err != nil {
			t.Fatalf("read snapshot %q: %v", entry.Name(), err)
		}
		snapshots[entry.Name()] = string(data)
	}
	if len(snapshotNames) != 2 || snapshotNames[0] == snapshotNames[1] {
		t.Fatalf("retry snapshot names = %v, want two distinct per-attempt names", snapshotNames)
	}
	if snapshots[snapshotNames[0]] == snapshots[snapshotNames[1]] {
		t.Fatalf("retry snapshots contain identical data %q; the earlier snapshot may have been overwritten", snapshots[snapshotNames[0]])
	}
	records, err := driver.ListPostgresBackups(context.Background(), profile.SSH, backupRoot)
	if err != nil {
		t.Fatalf("ListPostgresBackups() after retry: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("ListPostgresBackups() returned %d records, want both retry snapshots: %+v", len(records), records)
	}
	for _, record := range records {
		if _, ok := snapshots[record.ID]; !ok {
			t.Errorf("backup inventory returned unknown ID %q", record.ID)
		}
	}
}

func TestRunConfiguredPostgresBackupDestinationCollisionDoesNotOverwrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH and PostgreSQL executables require POSIX sh")
	}
	binDir := t.TempDir()
	installSuccessfulFakePostgresClients(t, binDir)

	workDir := t.TempDir()
	destinationFile := filepath.Join(workDir, "collision-destination")
	t.Setenv("NEXSS_TEST_COLLISION_DESTINATION_FILE", destinationFile)
	mvScript := `#!/bin/sh
set -eu
if [ "${1:-}" != "-Tn" ]; then exec /bin/mv "$@"; fi
shift
if [ "${1:-}" = "--" ]; then shift; fi
source=$1
destination=$2
printf '%s\n' "$destination" > "$NEXSS_TEST_COLLISION_DESTINATION_FILE"
mkdir -m 0700 -- "$destination"
printf 'preexisting snapshot marker' > "$destination/preserved.txt"
exec /bin/mv -Tn -- "$source" "$destination"
`
	if err := os.WriteFile(filepath.Join(binDir, "mv"), []byte(mvScript), 0o700); err != nil {
		t.Fatal(err)
	}
	backupRoot := filepath.Join(workDir, "backups")
	store, err := NewOperationLogStore(filepath.Join(workDir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	project := ProjectContext{Manifest: Manifest{OPS: OPSMetadata{Deployment: &DeploymentSpec{
		PostgresBackup: &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL", ServerMajor: 16},
	}}}}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t), operationLogs: store}
	releaseID := "20261218T141900Z-acde1234"
	backupErr := driver.runConfiguredBackup(context.Background(), project, profile, VPSProjectTarget{BackupRoot: backupRoot}, map[string]string{
		"DATABASE_URL": "postgres://backup-user:backup-password@localhost/database",
	}, "activate", releaseID, "/srv/app/releases/"+releaseID)
	if backupErr == nil {
		t.Fatal("runConfiguredBackup() succeeded after a publication race created the destination")
	}
	destinationData, err := os.ReadFile(destinationFile)
	if err != nil {
		t.Fatalf("read injected collision destination: %v", err)
	}
	destinationPath := strings.TrimSpace(string(destinationData))
	destinationName := filepath.Base(destinationPath)
	if !backupIDPattern.MatchString(destinationName) {
		t.Fatalf("collision destination name = %q, want inventory-compatible unique backup ID", destinationName)
	}
	marker, err := os.ReadFile(filepath.Join(destinationPath, "preserved.txt"))
	if err != nil || string(marker) != "preexisting snapshot marker" {
		t.Fatalf("preexisting destination marker = %q, err = %v; publication must not overwrite it", marker, err)
	}
	for _, want := range []string{
		postgresBackupDestinationCollisionSummary,
		"destination name: " + destinationName,
		"Next: Retry the same operation; each attempt receives a fresh backup name.",
		"nexssops backup list",
	} {
		if !strings.Contains(backupErr.Error(), want) {
			t.Errorf("runConfiguredBackup() error = %v, want %q", backupErr, want)
		}
	}
	if strings.Contains(backupErr.Error(), backupRoot) {
		t.Errorf("collision error exposed the configured remote backup root: %v", backupErr)
	}

	logEntry, err := store.Latest()
	if err != nil {
		t.Fatalf("read failure log: %v", err)
	}
	if !strings.Contains(logEntry.Command, "export NEXSS_OPS_BACKUP_NAME='"+destinationName+"'") || !strings.Contains(logEntry.Stderr, destinationName) {
		t.Errorf("failure log lacks the safe destination detail: command=%q stderr=%q", logEntry.Command, logEntry.Stderr)
	}
	if strings.Contains(logEntry.Command+logEntry.Error+logEntry.Stderr, backupRoot) {
		t.Errorf("failure log exposed the configured remote backup root: %+v", logEntry)
	}
}

func TestSafePostgresDiagnosticSummaryIncludesOnlyAllowlistedCause(t *testing.T) {
	stage := "NEXSS_OPS_BACKUP_FAILURE: server_version_query"
	tests := []struct {
		name       string
		stderr     string
		want       string
		mustNotSee []string
	}{
		{
			name:       "authentication rejected",
			stderr:     `psql: error: FATAL: password authentication failed for user "private-user-marker"`,
			want:       postgresServerVersionQueryFailureSummary + "; PostgreSQL authentication failed",
			mustNotSee: []string{"private-user-marker", "password authentication failed"},
		},
		{
			name:       "connection refused",
			stderr:     `psql: error: connection to server at "private-host-marker", port 5432 failed: Connection refused`,
			want:       postgresServerVersionQueryFailureSummary + "; PostgreSQL server refused the connection",
			mustNotSee: []string{"private-host-marker", "port 5432", "Connection refused"},
		},
		{
			name:       "unrecognized cause remains hidden",
			stderr:     `psql: FATAL: private server detail for private-user-marker`,
			want:       postgresServerVersionQueryFailureSummary,
			mustNotSee: []string{"private server detail", "private-user-marker"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := safeSSHDiagnosticSummary([]byte(stage + "\n" + test.stderr))
			if got != test.want {
				t.Fatalf("safeSSHDiagnosticSummary() = %q, want %q", got, test.want)
			}
			for _, privateValue := range test.mustNotSee {
				if strings.Contains(got, privateValue) {
					t.Errorf("safeSSHDiagnosticSummary() exposed %q in %q", privateValue, got)
				}
			}
		})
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
