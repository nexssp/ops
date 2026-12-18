package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRedactOperationLogTextRemovesConnectionDetails(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		mustHide    []string
		mustContain string
	}{
		{
			name:        "URI connection string",
			input:       "psql postgres://alice:uri-secret@10.2.3.4:5432/ledger?sslmode=require failed",
			mustHide:    []string{"alice", "uri-secret", "10.2.3.4", "ledger"},
			mustContain: "[connection URI redacted]",
		},
		{
			name:        "keyword connection string",
			input:       "psql host=db.internal port=5432 dbname=ledger user=alice password='keyword secret' failed",
			mustHide:    []string{"db.internal", "5432", "ledger", "alice", "keyword secret"},
			mustContain: "[redacted]",
		},
		{
			name:        "prefixed endpoint assignments",
			input:       "PGHOST=db.internal PGPORT=5433 APP_DB_HOST=app-db.example.test APP_DATABASE_URL=postgres://db-user:db-password@db.example.test/ledger",
			mustHide:    []string{"db.internal", "5433", "app-db.example.test", "postgres://", "db-user", "db-password", "db.example.test", "ledger"},
			mustContain: "[redacted]",
		},
		{
			name:        "health endpoint URL",
			input:       "curl https://private-service.example.test/health returned 503",
			mustHide:    []string{"https://private-service.example.test/health", "private-service.example.test"},
			mustContain: "[connection URI redacted]",
		},
		{
			name:        "private address and fingerprint",
			input:       "connect to 192.168.4.5 SHA256:abcDEF0123456789+/=",
			mustHide:    []string{"192.168.4.5", "abcDEF0123456789+/="},
			mustContain: "[private address]",
		},
		{
			name:        "private IPv6 addresses",
			input:       "connect to fd12:3456:789a::2%eth0 and ::1",
			mustHide:    []string{"fd12:3456:789a::2", "eth0", "::1"},
			mustContain: "[private address]",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := redactOperationLogText(test.input, nil)
			for _, value := range test.mustHide {
				if strings.Contains(got, value) {
					t.Errorf("redacted text contains private value %q: %s", value, got)
				}
			}
			if !strings.Contains(got, test.mustContain) {
				t.Errorf("redacted text = %q, want marker %q", got, test.mustContain)
			}
		})
	}
}

func TestOperationLogRedactsConfiguredConnectionParts(t *testing.T) {
	configuredURI := "postgres://uri-user:uri-password@db.prod.example.test:5433/appdb"
	configuredDSN := "host=keyword-db.internal port=6432 dbname=keyworddb user=keyword-user password='keyword-password'"
	configuredEnvironment := "PGHOST=prefixed-db.internal"
	redactions := appendConnectionParts(nil, configuredURI)
	redactions = appendConnectionParts(redactions, configuredDSN)
	redactions = appendConnectionParts(redactions, configuredEnvironment)
	got := redactOperationLogText(
		"URI host=db.prod.example.test port=5433 user=uri-user; keyword host=keyword-db.internal port=6432 dbname=keyworddb user=keyword-user password=keyword-password; PGHOST=prefixed-db.internal prefixed-db.internal",
		redactions,
	)
	for _, value := range []string{"db.prod.example.test", "5433", "uri-user", "keyword-db.internal", "6432", "keyworddb", "keyword-user", "keyword-password", "prefixed-db.internal"} {
		if strings.Contains(got, value) {
			t.Errorf("sanitized output contains configured connection value %q: %s", value, got)
		}
	}
}

func TestDiagnosticCaptureBufferKeepsOutputTail(t *testing.T) {
	var buffer diagnosticCaptureBuffer
	buffer.limit = 8
	if _, err := buffer.Write([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if _, err := buffer.Write([]byte("67890")); err != nil {
		t.Fatal(err)
	}
	if got := string(buffer.data); got != "34567890" {
		t.Fatalf("captured tail = %q, want %q", got, "34567890")
	}
	if !buffer.truncated {
		t.Fatal("buffer.truncated = false, want true after dropping earlier output")
	}

	buffer = diagnosticCaptureBuffer{limit: 4}
	_, _ = buffer.Write([]byte("123456"))
	if got := string(buffer.data); got != "3456" {
		t.Fatalf("single-write tail = %q, want %q", got, "3456")
	}
}

func TestOperationLogStoreRecordsBoundedPrivateFilesAndSelectableEntries(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "logs")
	store, err := NewOperationLogStore(directory)
	if err != nil {
		t.Fatal(err)
	}

	if logs, err := store.List(); err != nil || len(logs) != 0 {
		t.Fatalf("List() on an absent store = (%v, %v), want empty list", logs, err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("List() created the store directory: stat error = %v", err)
	}

	entry := OperationLogEntry{
		Time:      time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC),
		Operation: "PostgreSQL pre-activation backup",
		Command:   "PGDATABASE=postgres://user:command-secret@db.internal/app " + strings.Repeat("c", maxOperationLogCommandBytes),
		Error:     "remote failure: password=error-secret " + strings.Repeat("e", maxOperationLogErrorBytes),
		Stdout:    "initial output\n" + strings.Repeat("o", maxOperationLogOutputBytes+128),
		Stderr:    "diagnostic output\n" + strings.Repeat("é", maxOperationLogOutputBytes),
	}
	id, err := store.record(entry, []string{"command-secret", "error-secret", "db.internal"})
	if err != nil {
		t.Fatalf("record() error = %v", err)
	}

	if runtime.GOOS != "windows" {
		directoryInfo, err := os.Stat(directory)
		if err != nil {
			t.Fatal(err)
		}
		if got := directoryInfo.Mode().Perm(); got != operationLogDirectoryPerm {
			t.Errorf("directory permissions = %04o, want %04o", got, operationLogDirectoryPerm)
		}
		fileInfo, err := os.Stat(filepath.Join(directory, id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := fileInfo.Mode().Perm(); got != operationLogFilePerm {
			t.Errorf("file permissions = %04o, want %04o", got, operationLogFilePerm)
		}
	}

	logs, err := store.List()
	if err != nil || len(logs) != 1 || logs[0].ID != id {
		t.Fatalf("List() = (%+v, %v), want the recorded entry", logs, err)
	}
	latest, err := store.Latest()
	if err != nil || latest.ID != id {
		t.Fatalf("Latest() = (%+v, %v), want ID %q", latest, err, id)
	}
	selected, err := store.Read(id)
	if err != nil || selected.ID != id {
		t.Fatalf("Read(%q) = (%+v, %v), want selected entry", id, selected, err)
	}
	if !selected.Truncated {
		t.Error("entry.Truncated = false, want a truncation marker for oversized fields")
	}
	if len(selected.Command) > maxOperationLogCommandBytes || len(selected.Error) > maxOperationLogErrorBytes || len(selected.Stdout) > maxOperationLogOutputBytes || len(selected.Stderr) > maxOperationLogOutputBytes {
		t.Errorf("stored fields exceeded configured bounds: command=%d error=%d stdout=%d stderr=%d", len(selected.Command), len(selected.Error), len(selected.Stdout), len(selected.Stderr))
	}
	if !utf8.ValidString(selected.Command) || !utf8.ValidString(selected.Error) || !utf8.ValidString(selected.Stdout) || !utf8.ValidString(selected.Stderr) {
		t.Error("stored diagnostic text is not valid UTF-8")
	}
	for _, secret := range []string{"command-secret", "error-secret", "db.internal"} {
		if strings.Contains(selected.Command+selected.Error+selected.Stdout+selected.Stderr, secret) {
			t.Errorf("stored log exposed configured value %q", secret)
		}
	}
	if selected.Stdout == "" || selected.Stderr == "" {
		t.Error("bounded stdout/stderr should remain available for diagnosis")
	}
}

func TestOperationLogStoreRetainsNewestEntriesAndRejectsUnsafePermissions(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "logs")
	store, err := NewOperationLogStore(directory)
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
	var newestID string
	for index := 0; index < maxOperationLogEntries+5; index++ {
		entry := OperationLogEntry{
			Time:      base.Add(time.Duration(index) * time.Second),
			Operation: "test failure",
			Command:   "test-command",
			Error:     "test error",
		}
		newestID, err = store.record(entry, nil)
		if err != nil {
			t.Fatalf("record entry %d: %v", index, err)
		}
	}

	logs, err := store.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(logs) != maxOperationLogEntries {
		t.Fatalf("retained %d entries, want %d", len(logs), maxOperationLogEntries)
	}
	latest, err := store.Latest()
	if err != nil || latest.ID != newestID {
		t.Fatalf("Latest() = (%+v, %v), want newest ID %q", latest, err, newestID)
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission checks are unavailable on Windows")
	}
	if err := os.Chmod(filepath.Join(directory, newestID+".json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(newestID); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("Read() with a group-readable log error = %v, want a permission rejection", err)
	}
}

func TestOperationLogStoreRejectsRelativeAndSymlinkDirectories(t *testing.T) {
	if _, err := NewOperationLogStore("relative/logs"); err == nil {
		t.Fatal("NewOperationLogStore() accepted a relative directory")
	}
	if runtime.GOOS == "windows" {
		t.Skip("symlink permission behavior is platform-specific")
	}
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "logs")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	store, err := NewOperationLogStore(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("List() through a symlink directory error = %v, want a symlink rejection", err)
	}
}

func TestOperationLogFailuresKeepFilesystemAndInitializationCauses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystem error code assertion is Unix-specific")
	}
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewOperationLogStore(filepath.Join(parent, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ensureDirectory(); err == nil || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("ensureDirectory() error = %v, want wrapped not-a-directory cause", err)
	}

	commandFailure := errors.New("remote command failed")
	configFailure := errors.New("configuration directory unavailable")
	driver := &VPSReleaseDriver{operationLogInitErr: configFailure}
	wrapped := driver.persistOperationFailure(context.Background(), commandFailure, OperationLogEntry{Operation: "test", Command: "test"}, nil)
	if !errors.Is(wrapped, commandFailure) || !errors.Is(wrapped, configFailure) || !strings.Contains(wrapped.Error(), "Local diagnostic log unavailable") {
		t.Fatalf("persistOperationFailure() error = %v, want both command and log initialization causes", wrapped)
	}
}

func TestRemoteCommandOutputIsSanitizedAndKeepsFailureCause(t *testing.T) {
	cause := errors.New("remote hook exited unsuccessfully")
	output := []byte("password=hook-secret uri=postgres://user:uri-secret@10.2.3.4/ledger private-address 10.2.3.5 configured-secret\x1b[31m failed")
	wrapped := includeRemoteCommandOutput(cause, output, map[string]string{"APP_TOKEN": "configured-secret"})
	if !errors.Is(wrapped, cause) {
		t.Fatalf("includeRemoteCommandOutput() error = %v, want original cause", wrapped)
	}
	for _, secret := range []string{"hook-secret", "uri-secret", "10.2.3.4", "10.2.3.5", "ledger", "configured-secret", "\x1b[31m"} {
		if strings.Contains(wrapped.Error(), secret) {
			t.Errorf("surfaced remote output contains sensitive value %q: %v", secret, wrapped)
		}
	}
	for _, marker := range []string{"[redacted]", "[connection URI redacted]", "[private address]"} {
		if !strings.Contains(wrapped.Error(), marker) {
			t.Errorf("surfaced remote output lacks sanitization marker %q: %v", marker, wrapped)
		}
	}
}
