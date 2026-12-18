package project

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const maxSSHDiagnosticBytes = 32 << 10

type sshDiagnosticBuffer struct {
	data      []byte
	limit     int
	truncated bool
}

func (buffer *sshDiagnosticBuffer) Write(data []byte) (int, error) {
	written := len(data)
	remaining := buffer.limit - len(buffer.data)
	if remaining < len(data) {
		buffer.truncated = true
	}
	if remaining > 0 {
		if remaining > len(data) {
			remaining = len(data)
		}
		buffer.data = append(buffer.data, data[:remaining]...)
	}
	return written, nil
}

type sshIdentityFileState uint8

const (
	sshIdentityFileNotConfigured sshIdentityFileState = iota
	sshIdentityFileReadable
	sshIdentityFileMissing
	sshIdentityFileUnreadable
)

func inspectSSHIdentityFile(identityFile string) sshIdentityFileState {
	if identityFile == "" {
		return sshIdentityFileNotConfigured
	}

	info, err := os.Stat(identityFile)
	if errors.Is(err, os.ErrNotExist) {
		return sshIdentityFileMissing
	}
	if err != nil || !info.Mode().IsRegular() {
		return sshIdentityFileUnreadable
	}

	file, err := os.Open(identityFile)
	if err != nil {
		return sshIdentityFileUnreadable
	}
	defer file.Close()

	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return sshIdentityFileUnreadable
	}
	return sshIdentityFileReadable
}

type safeSSHCommandError struct {
	message                 string
	kind                    sshFailureKind
	remoteDiagnosticSummary string
	cause                   error
}

type sshFailureKind uint8

const (
	sshFailureOther sshFailureKind = iota
	sshFailureUnknownHostKey
	sshFailureChangedHostKey
	sshFailureHostKeyVerification
	sshFailureRemoteCommand
)

func (failure *safeSSHCommandError) Error() string {
	return failure.message
}

func (failure *safeSSHCommandError) Unwrap() error {
	return failure.cause
}

func classifySSHCommandFailure(cause error, diagnostic []byte, diagnosticsTruncated bool, identityFileState sshIdentityFileState) error {
	var exitError *exec.ExitError
	if errors.As(cause, &exitError) {
		status := exitError.ExitCode()
		if status >= 0 && status != 255 {
			message := fmt.Sprintf("remote command failed with exit status %d", status)
			summary := safeSSHDiagnosticSummary(diagnostic)
			if summary != "" {
				message += "; remote diagnostic (sanitized): " + summary
			} else if diagnosticsTruncated {
				message += "; remote diagnostics were truncated"
			} else {
				message += "; no safe remote diagnostic was available"
			}
			return &safeSSHCommandError{
				message:                 message,
				kind:                    sshFailureRemoteCommand,
				remoteDiagnosticSummary: summary,
				cause:                   cause,
			}
		}
		if status == 255 {
			if message, kind := classifyOpenSSHDiagnostic(strings.ToLower(string(diagnostic)), diagnosticsTruncated, identityFileState); message != "" {
				return &safeSSHCommandError{message: message, kind: kind, cause: cause}
			}
			if diagnosticsTruncated {
				return &safeSSHCommandError{
					message: "strict-host SSH failed with exit status 255 and truncated diagnostics; transport, authentication, host-key, or remote-command failure cannot be distinguished. Check reachability, strict host-key trust, and authentication setup",
					cause:   cause,
				}
			}
			return &safeSSHCommandError{
				message: "strict-host SSH failed with exit status 255 and no recognized diagnostic; transport, authentication, or a remote command exiting 255 cannot be distinguished. Check reachability, strict host-key trust, and authentication setup",
				cause:   cause,
			}
		}
	}

	return &safeSSHCommandError{
		message: "strict-host SSH command failed before a remote exit status was available",
		cause:   cause,
	}
}

func classifyOpenSSHDiagnostic(text string, diagnosticsTruncated bool, identityFileState sshIdentityFileState) (string, sshFailureKind) {
	switch {
	case strings.Contains(text, "remote host identification has changed") || strings.Contains(text, "host key has changed"):
		return "SSH host key differs from the configured known_hosts entry; independently verify the server fingerprint before changing trust", sshFailureChangedHostKey
	case strings.Contains(text, "no ") && strings.Contains(text, " host key is known") && strings.Contains(text, "strict checking"):
		return "SSH host key is missing from configured known_hosts; independently verify the server fingerprint before changing trust", sshFailureUnknownHostKey
	case strings.Contains(text, "host key verification failed") || strings.Contains(text, "host key mismatch"):
		return "SSH host-key verification failed; the configured known_hosts entry may be missing or changed. Independently verify the server fingerprint before changing trust", sshFailureHostKeyVerification
	case strings.Contains(text, "permission denied (") || strings.Contains(text, "no more authentication methods to try") || strings.Contains(text, "too many authentication failures"):
		return classifySSHAuthenticationFailure(text, diagnosticsTruncated, identityFileState), sshFailureOther
	case strings.Contains(text, "could not resolve hostname") || strings.Contains(text, "ssh: connect to host ") || strings.Contains(text, "kex_exchange_identification:") || strings.Contains(text, "ssh_exchange_identification:") || strings.Contains(text, "connection timed out during banner exchange") || strings.Contains(text, "connection closed by") || strings.Contains(text, "client_loop: send disconnect:"):
		return "SSH network or transport connection failed; check DNS, reachability, and port access", sshFailureOther
	default:
		return "", sshFailureOther
	}
}

func sshFailureKindOf(err error) sshFailureKind {
	var failure *safeSSHCommandError
	if errors.As(err, &failure) {
		return failure.kind
	}
	return sshFailureOther
}

const (
	postgresServerVersionQueryFailureSummary  = "PostgreSQL backup failed during server version query"
	postgresBackupDestinationCollisionSummary = "PostgreSQL backup destination collision; existing snapshot was preserved"
)

func sshRemoteCommandNextStep(err error) string {
	var failure *safeSSHCommandError
	if !errors.As(err, &failure) || failure.kind != sshFailureRemoteCommand {
		return ""
	}
	if strings.HasPrefix(failure.remoteDiagnosticSummary, postgresServerVersionQueryFailureSummary) {
		return "Correct the PostgreSQL connection issue shown above from the activation host, then retry; if no cause is shown, collect psql stderr with credentials and endpoint details redacted."
	}
	if strings.HasPrefix(failure.remoteDiagnosticSummary, postgresBackupDestinationCollisionSummary) {
		return "Retry the same operation; each attempt receives a fresh backup name. If the collision recurs, run `nexssops backup list` and inspect the destination name shown above under the configured remote backup root."
	}
	switch failure.remoteDiagnosticSummary {
	case "permission denied":
		return "Check the remote account's access to its home directory and configured paths."
	case "no such file or directory":
		return "Check the remote home directory and configured paths."
	case "command not found":
		return "Check that the remote shell provides the required inspection utilities, then retry."
	case "not a directory":
		return "Check the configured remote paths."
	case "operation not permitted":
		return "Check the remote account's permissions on the affected path."
	case "read-only file system":
		return "Check the remote filesystem before creating any missing folders."
	case "no space left on device":
		return "Free space on the remote filesystem, then retry."
	case "disk quota exceeded":
		return "Check the remote account's disk quota, then retry."
	default:
		return "Check the remote command's required inputs, access, and dependencies, then retry."
	}
}

func safeSSHDiagnosticSummary(diagnostic []byte) string {
	text := strings.ToLower(string(diagnostic))
	stage := safePostgresBackupStageSummary(text)
	cause := safeSSHDiagnosticCauseSummary(text)
	if stage != "" {
		if strings.HasPrefix(stage, postgresBackupDestinationCollisionSummary) {
			if name := safePostgresBackupDestinationName(string(diagnostic)); name != "" {
				stage += "; destination name: " + name
			}
		}
		if postgresCause := safePostgresDiagnosticCauseSummary(text); postgresCause != "" {
			cause = postgresCause
		}
		if cause != "" {
			return stage + "; " + cause
		}
		return stage
	}
	return cause
}

func safePostgresBackupStageSummary(text string) string {
	switch {
	case strings.Contains(text, "nexss_ops_backup_failure: configuration_validation"):
		return "PostgreSQL backup failed during configuration validation"
	case strings.Contains(text, "nexss_ops_backup_failure: backup_name_validation"):
		return "PostgreSQL backup failed during backup-name validation"
	case strings.Contains(text, "nexss_ops_backup_failure: backup_directory_validation"):
		return "PostgreSQL backup failed during backup-directory validation"
	case strings.Contains(text, "nexss_ops_backup_failure: backup_directory_preparation"):
		return "PostgreSQL backup failed during backup-directory preparation"
	case strings.Contains(text, "nexss_ops_backup_failure: server_version_query"):
		return postgresServerVersionQueryFailureSummary
	case strings.Contains(text, "nexss_ops_backup_failure: server_version_validation"):
		return "PostgreSQL backup failed during server version validation"
	case strings.Contains(text, "nexss_ops_backup_failure: client_version_query"):
		return "PostgreSQL backup failed during client version query"
	case strings.Contains(text, "nexss_ops_backup_failure: client_version_validation"):
		return "PostgreSQL backup failed during client version validation"
	case strings.Contains(text, "nexss_ops_backup_failure: version_compatibility_check"):
		return "PostgreSQL backup failed during version compatibility check"
	case strings.Contains(text, "nexss_ops_backup_failure: snapshot_creation"):
		return "PostgreSQL backup failed during snapshot creation"
	case strings.Contains(text, "nexss_ops_backup_failure: snapshot_verification"):
		return "PostgreSQL backup failed during snapshot verification"
	case strings.Contains(text, "nexss_ops_backup_failure: backup_destination_collision"):
		return postgresBackupDestinationCollisionSummary
	case strings.Contains(text, "nexss_ops_backup_failure: backup_publication"):
		return "PostgreSQL backup failed during backup publication"
	default:
		return ""
	}
}

func safePostgresBackupDestinationName(text string) string {
	const marker = "nexss_ops_backup_destination_collision: name="

	index := strings.Index(strings.ToLower(text), marker)
	if index < 0 {
		return ""
	}
	candidate, _, _ := strings.Cut(text[index+len(marker):], "\n")
	candidate = strings.TrimSpace(candidate)
	if backupIDPattern.MatchString(candidate) {
		return candidate
	}
	return ""
}

func safeSSHDiagnosticCauseSummary(text string) string {
	switch {
	case strings.Contains(text, "permission denied"):
		return "permission denied"
	case strings.Contains(text, "no such file or directory"):
		return "no such file or directory"
	case strings.Contains(text, "command not found"):
		return "command not found"
	case strings.Contains(text, "not a directory"):
		return "not a directory"
	case strings.Contains(text, "operation not permitted"):
		return "operation not permitted"
	case strings.Contains(text, "read-only file system"):
		return "read-only file system"
	case strings.Contains(text, "no space left on device"):
		return "no space left on device"
	case strings.Contains(text, "disk quota exceeded"):
		return "disk quota exceeded"
	case strings.Contains(text, "connection refused"):
		return "connection refused"
	case strings.Contains(text, "timed out"):
		return "timed out"
	default:
		return ""
	}
}

func safePostgresDiagnosticCauseSummary(text string) string {
	switch {
	case strings.Contains(text, "password authentication failed") || strings.Contains(text, "no password supplied") || strings.Contains(text, "authentication failed"):
		return "PostgreSQL authentication failed"
	case strings.Contains(text, "no pg_hba.conf entry"):
		return "PostgreSQL access rules rejected the connection"
	case strings.Contains(text, "could not translate host name") || strings.Contains(text, "could not resolve hostname"):
		return "PostgreSQL server host could not be resolved"
	case strings.Contains(text, "connection refused"):
		return "PostgreSQL server refused the connection"
	case strings.Contains(text, "connection timed out") || strings.Contains(text, "timeout expired") || strings.Contains(text, "timed out"):
		return "PostgreSQL connection timed out"
	case strings.Contains(text, "certificate verify failed") || strings.Contains(text, "certificate has expired") || strings.Contains(text, "ssl error"):
		return "PostgreSQL TLS or certificate verification failed"
	case strings.Contains(text, "database ") && strings.Contains(text, " does not exist"):
		return "Configured PostgreSQL database was not found"
	case strings.Contains(text, "role ") && strings.Contains(text, " does not exist"):
		return "Configured PostgreSQL role was not found"
	case strings.Contains(text, "server closed the connection unexpectedly") || strings.Contains(text, "connection reset by peer") || strings.Contains(text, "connection to server was lost"):
		return "PostgreSQL server connection was lost"
	case strings.Contains(text, "no route to host") || strings.Contains(text, "network is unreachable"):
		return "PostgreSQL server is not reachable over the network"
	default:
		return ""
	}
}

func classifySSHAuthenticationFailure(text string, diagnosticsTruncated bool, identityFileState sshIdentityFileState) string {
	if !diagnosticsTruncated {
		offeredPublicKey := strings.Contains(text, "offering public key:")
		serverAcceptedPublicKey := strings.Contains(text, "server accepts key:")
		if offeredPublicKey && !serverAcceptedPublicKey {
			return "SSH authentication failed: the server rejected every public-key identity offered by the client; verify that the matching public key is authorized and allowed by server policy"
		}
		if offeredPublicKey && serverAcceptedPublicKey {
			return "SSH authentication failed after the server accepted an offered public-key identity; the trace does not show why authentication did not complete. Check local key-signing or agent access and server-side account policy"
		}
	}

	switch identityFileState {
	case sshIdentityFileMissing:
		return "SSH authentication failed: the explicitly configured identity file is missing locally; check that the key file exists at its configured location"
	case sshIdentityFileUnreadable:
		return "SSH authentication failed: the explicitly configured identity file is not readable as a regular file; check local file access and permissions"
	}

	if !diagnosticsTruncated && !strings.Contains(text, "offering public key:") && strings.Contains(text, "no more authentication methods to try") {
		return "SSH authentication failed: the client offered no public-key identity. The trace cannot distinguish missing or unreadable default key files, an unavailable or empty SSH agent, or client authentication policy excluding keys; check local key/agent availability and SSH authentication settings"
	}

	return "SSH authentication failed; the output does not show whether a public-key identity was offered or why access was rejected. Check the configured identity, a usable default key or SSH agent, and server-side authorized-key/account policy"
}
