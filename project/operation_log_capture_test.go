package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBuildFailureRecordsSanitizedCommandAndOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("build failure test uses POSIX sh")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable")
	}

	store, err := NewOperationLogStore(filepath.Join(t.TempDir(), "logs"))
	if err != nil {
		t.Fatal(err)
	}
	project := testProjectContext(t, deploymentTestManifest())
	secret := "build-password-marker"
	environment := map[string]string{"APP_PASSWORD": secret}
	command := []string{sh, "-c", "printf 'connecting to db.internal with %s\\n' \"$APP_PASSWORD\"; printf 'compiler diagnostic preserved\\n' >&2; exit 7"}
	var stdout, stderr strings.Builder
	driver := &VPSReleaseDriver{operationLogs: store}
	err = driver.runBuildWithOutput(context.Background(), project, []CommandSpec{{Run: command}}, environment, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "build step 1/1 (sh) failed") {
		t.Fatalf("runBuildWithOutput() error = %v, want the failed build step", err)
	}
	entry, err := store.Latest()
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if !strings.Contains(entry.Command, "printf") || !strings.Contains(entry.Error, "exit status 7") {
		t.Errorf("log lacks failed command or exit status: %+v", entry)
	}
	if !strings.Contains(entry.Stdout, "connecting to") || !strings.Contains(entry.Stdout, "[private host]") {
		t.Errorf("captured stdout = %q, want bounded sanitized command output", entry.Stdout)
	}
	if !strings.Contains(entry.Stderr, "compiler diagnostic preserved") {
		t.Errorf("captured stderr = %q, want compiler diagnostic", entry.Stderr)
	}
	if strings.Contains(entry.Command+entry.Error+entry.Stdout+entry.Stderr, secret) {
		t.Fatal("local failure log exposed a configured secret")
	}
}

func TestSSHFailureRecordsCommandAndSanitizedOutputAndOmitsPrivateStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH executable requires a POSIX shell")
	}
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	script := "#!/bin/sh\nprintf 'backup command started\\n'\nprintf 'connection to 10.8.0.4 db.internal failed; password=remote-secret-marker\\n' >&2\nexit 2\n"
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewOperationLogStore(filepath.Join(workDir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath, operationLogs: store}
	config := VPSSSHConfig{
		Host:           "private-host-marker",
		User:           "private-user-marker",
		Port:           22,
		KnownHostsFile: filepath.Join(workDir, "known-hosts-private-marker"),
	}
	program := "export PGPASSWORD=command-secret-marker; pg_dump --host=db.internal --file=/tmp/backup.dump"
	environment := map[string]string{
		"NEXSS_OPS_DATABASE_URL": "postgres://db-user:database-secret-marker@db.internal:5432/ledger",
	}

	_, err = driver.ssh(context.Background(), config, program, environment, nil, true)
	if err == nil || !strings.Contains(err.Error(), "remote command failed with exit status 2") {
		t.Fatalf("ssh() error = %v, want remote exit status", err)
	}
	failure := err
	entry, err := store.Latest()
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if !strings.Contains(entry.Command, "pg_dump") || !strings.Contains(entry.Stdout, "backup command started") || !strings.Contains(entry.Stderr, "connection to") {
		t.Errorf("SSH log missing command or useful output: %+v", entry)
	}
	for _, private := range []string{"private-host-marker", "private-user-marker", "db.internal", "10.8.0.4", "remote-secret-marker", "command-secret-marker", "database-secret-marker", "db-user"} {
		if strings.Contains(entry.Command+entry.Error+entry.Stdout+entry.Stderr, private) {
			t.Errorf("SSH log exposed private value %q", private)
		}
	}
	if !strings.Contains(failure.Error(), "nexssops log "+entry.ID) {
		t.Errorf("failure message does not point to persisted log %q: %v", entry.ID, failure)
	}

	privateInput := []byte("private backup payload that must not be logged")
	_, err = driver.ssh(context.Background(), config, "pg_dump --file=/tmp/backup.dump", environment, privateInput, true)
	if err == nil {
		t.Fatal("ssh() with fake failing SSH returned nil error")
	}
	entry, err = store.Latest()
	if err != nil {
		t.Fatalf("Latest() after private-input failure: %v", err)
	}
	if entry.OutputOmittedReason == "" || entry.Stdout != "" || entry.Stderr != "" {
		t.Errorf("private stdin failure log retained output: %+v", entry)
	}
	if strings.Contains(entry.Command+entry.Error, string(privateInput)) {
		t.Fatal("private stdin payload appeared in the diagnostic log")
	}
}
