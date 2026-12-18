package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSSHFailureClassificationAndRedaction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH executable requires a POSIX shell")
	}

	tests := []struct {
		name              string
		stderr            string
		exitCode          int
		identityFileState string
		wantPhrase        string
		wantRemoteCommand bool
	}{
		{
			name:              "missing host key",
			stderr:            "No ED25519 host key is known for private-host-marker and you have requested strict checking.\nSHA256:fingerprint-marker\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "SSH host key is missing from configured known_hosts",
		},
		{
			name:              "changed host key",
			stderr:            "WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!\nOffending ECDSA key in /private/known-hosts-marker:12\nSHA256:fingerprint-marker\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "SSH host key differs from the configured known_hosts entry",
		},
		{
			name:              "generic host-key rejection",
			stderr:            "Host key verification failed.\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "the configured known_hosts entry may be missing or changed",
		},
		{
			name:       "generic authentication output",
			stderr:     "private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:   255,
			wantPhrase: "the output does not show whether a public-key identity was offered",
		},
		{
			name:              "explicit identity missing locally",
			stderr:            "private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "explicitly configured identity file is missing locally",
		},
		{
			name:              "explicit identity unreadable",
			stderr:            "private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "directory",
			wantPhrase:        "explicitly configured identity file is not readable as a regular file",
		},
		{
			name: "no identity offered",
			stderr: "debug1: Authentications that can continue: publickey\n" +
				"debug1: Next authentication method: publickey\n" +
				"debug1: No more authentication methods to try.\n" +
				"private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:   255,
			wantPhrase: "the client offered no public-key identity",
		},
		{
			name: "server rejected offered identities",
			stderr: "debug1: Offering public key: {{identity}} ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
				"debug1: Authentications that can continue: publickey\n" +
				"debug1: No more authentication methods to try.\n" +
				"private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "readable",
			wantPhrase:        "the server rejected every public-key identity offered by the client",
		},
		{
			name: "server accepted key but authentication did not complete",
			stderr: "debug1: Offering public key: {{identity}} ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
				"debug1: Server accepts key: {{identity}} ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
				"debug1: sign_and_send_pubkey: signing failed: agent refused operation\n" +
				"debug1: No more authentication methods to try.\n" +
				"private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "readable",
			wantPhrase:        "after the server accepted an offered public-key identity",
		},
		{
			name:       "network",
			stderr:     "ssh: connect to host private-host-marker port 22: Connection refused\n",
			exitCode:   255,
			wantPhrase: "SSH network or transport connection failed",
		},
		{
			name:              "remote command",
			stderr:            "remote failure: Permission denied (publickey) at /private/remote-root; fingerprint-marker\n",
			exitCode:          17,
			wantPhrase:        "remote command failed with exit status 17",
			wantRemoteCommand: true,
		},
		{
			name:              "remote inspection failure keeps sanitized stderr",
			stderr:            "sh: line 2: /private/remote-root: Permission denied; SHA256:fingerprint-marker\n",
			exitCode:          1,
			wantPhrase:        "remote diagnostic (sanitized): permission denied",
			wantRemoteCommand: true,
		},
		{
			name:       "ambiguous status 255",
			stderr:     "unrecognized diagnostic at /private/remote-root; fingerprint-marker\n",
			exitCode:   255,
			wantPhrase: "transport, authentication, or a remote command exiting 255 cannot be distinguished",
		},
		{
			name:       "truncated authentication output",
			stderr:     strings.Repeat("x", maxSSHDiagnosticBytes+64) + "\ndebug1: Offering public key: /private/identity-key-marker ED25519 SHA256:fingerprint-marker\nPermission denied (publickey).\n",
			exitCode:   255,
			wantPhrase: "truncated diagnostics",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workDir := t.TempDir()
			stderrPath := filepath.Join(workDir, "diagnostic")

			identityFile := ""
			switch test.identityFileState {
			case "missing":
				identityFile = filepath.Join(workDir, "identity-key-marker-missing")
			case "directory":
				identityFile = filepath.Join(workDir, "identity-key-marker-directory")
				if err := os.Mkdir(identityFile, 0o700); err != nil {
					t.Fatal(err)
				}
			case "readable":
				identityFile = filepath.Join(workDir, "identity-key-marker-readable")
				if err := os.WriteFile(identityFile, []byte("fake key file for a fake SSH process"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			stderr := strings.ReplaceAll(test.stderr, "{{identity}}", identityFile)
			if err := os.WriteFile(stderrPath, []byte(stderr), 0o600); err != nil {
				t.Fatal(err)
			}
			sshPath := filepath.Join(workDir, "ssh")
			script := fmt.Sprintf("#!/bin/sh\nverbose=no\nstrict=no\nprevious=\nfor argument do\n  if [ \"$argument\" = \"-v\" ]; then verbose=yes; fi\n  if [ \"$previous\" = \"-o\" ] && [ \"$argument\" = \"StrictHostKeyChecking=yes\" ]; then strict=yes; fi\n  previous=$argument\ndone\nif [ \"$verbose\" != yes ] || [ \"$strict\" != yes ]; then printf 'required SSH safety/diagnostic options missing\\n' >&2; exit 255; fi\ncat -- %s >&2\nexit %d\n", shellQuote(stderrPath), test.exitCode)
			if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}

			config := VPSSSHConfig{
				Host:           "private-host-marker",
				User:           "private-user-marker",
				Port:           22,
				IdentityFile:   identityFile,
				KnownHostsFile: filepath.Join(workDir, "known-hosts-marker"),
			}
			driver := &VPSReleaseDriver{SSHPath: sshPath}
			_, err := driver.ssh(context.Background(), config, "inspect /private/remote-root", nil, nil, true)
			if err == nil {
				t.Fatal("ssh() error = nil, want failure")
			}
			if !strings.Contains(err.Error(), test.wantPhrase) {
				t.Fatalf("ssh() error = %q, want safe classification containing %q", err, test.wantPhrase)
			}
			if test.wantRemoteCommand && sshFailureKindOf(err) != sshFailureRemoteCommand {
				t.Fatalf("ssh() failure kind = %d, want remote command failure", sshFailureKindOf(err))
			}
			for _, privateValue := range []string{
				config.Host,
				config.User,
				config.IdentityFile,
				config.KnownHostsFile,
				"/private/",
				"fingerprint-marker",
				"key-comment-marker",
			} {
				if privateValue != "" && strings.Contains(err.Error(), privateValue) {
					t.Errorf("ssh() error exposed private diagnostic or connection value %q", privateValue)
				}
			}
			if strings.Contains(err.Error(), stderr) {
				t.Fatal("ssh() error exposed raw SSH stderr")
			}
			var exitError *exec.ExitError
			if !errors.As(err, &exitError) {
				t.Fatalf("ssh() error chain = %T, want underlying *exec.ExitError", err)
			}
		})
	}
}

func TestSSHRemoteCommandNextStepUsesSanitizedReason(t *testing.T) {
	tests := []struct {
		summary string
		want    string
	}{
		{summary: "permission denied", want: "Check the remote account's access to its home directory and configured paths."},
		{summary: "command not found", want: "Check that the remote shell provides the required inspection utilities, then retry."},
		{summary: postgresServerVersionQueryFailureSummary + "; PostgreSQL authentication failed", want: "Correct the PostgreSQL connection issue shown above from the activation host, then retry; if no cause is shown, collect psql stderr with credentials and endpoint details redacted."},
		{summary: postgresBackupDestinationCollisionSummary + "; destination name: 20261218T141900Z-deadbeef", want: "Retry the same operation; each attempt receives a fresh backup name. If the collision recurs, run `nexssops backup list` and inspect the destination name shown above under the configured remote backup root."},
		{summary: "", want: "Check the remote command's required inputs, access, and dependencies, then retry."},
	}
	for _, test := range tests {
		err := &safeSSHCommandError{kind: sshFailureRemoteCommand, remoteDiagnosticSummary: test.summary}
		if got := sshRemoteCommandNextStep(err); got != test.want {
			t.Errorf("sshRemoteCommandNextStep(%q) = %q, want %q", test.summary, got, test.want)
		}
	}
	if got := sshRemoteCommandNextStep(&safeSSHCommandError{kind: sshFailureOther}); got != "" {
		t.Fatalf("SSH connection/auth failure produced a remote-command next step: %q", got)
	}
}

func TestSafePostgresBackupCollisionDiagnosticIncludesOnlyGeneratedDestinationName(t *testing.T) {
	name := "20261218T141900Z-deadbeef"
	diagnostic := "NEXSS_OPS_BACKUP_FAILURE: backup_destination_collision\n" +
		"NEXSS_OPS_BACKUP_DESTINATION_COLLISION: name=" + name + "\n"
	got := safeSSHDiagnosticSummary([]byte(diagnostic))
	if !strings.Contains(got, postgresBackupDestinationCollisionSummary) || !strings.Contains(got, "destination name: "+name) {
		t.Fatalf("safeSSHDiagnosticSummary() = %q, want safe destination name %q", got, name)
	}

	unsafeName := "20261218T141900Z-private-password-marker"
	unsafeDiagnostic := strings.ReplaceAll(diagnostic, name, unsafeName)
	unsafeSummary := safeSSHDiagnosticSummary([]byte(unsafeDiagnostic))
	if strings.Contains(unsafeSummary, "private-password-marker") || strings.Contains(unsafeSummary, unsafeName) {
		t.Fatalf("safeSSHDiagnosticSummary() echoed an unvalidated destination name: %q", unsafeSummary)
	}
}

func TestClassifyOpenSSHDiagnosticHostKeyKinds(t *testing.T) {
	tests := []struct {
		name       string
		diagnostic string
		wantText   string
		wantKind   sshFailureKind
	}{
		{
			name:       "unknown key",
			diagnostic: "no ed25519 host key is known for host and you have requested strict checking.",
			wantText:   "SSH host key is missing from configured known_hosts",
			wantKind:   sshFailureUnknownHostKey,
		},
		{
			name:       "changed key",
			diagnostic: "warning: remote host identification has changed!",
			wantText:   "SSH host key differs from the configured known_hosts entry",
			wantKind:   sshFailureChangedHostKey,
		},
		{
			name:       "generic verification failure",
			diagnostic: "host key verification failed.",
			wantText:   "SSH host-key verification failed",
			wantKind:   sshFailureHostKeyVerification,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			message, kind := classifyOpenSSHDiagnostic(test.diagnostic, false, sshIdentityFileNotConfigured)
			if !strings.Contains(message, test.wantText) {
				t.Fatalf("classification message = %q, want substring %q", message, test.wantText)
			}
			if kind != test.wantKind {
				t.Fatalf("failure kind = %d, want %d", kind, test.wantKind)
			}
		})
	}
}
