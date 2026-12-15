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
	message string
	cause   error
}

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
			return &safeSSHCommandError{
				message: fmt.Sprintf("remote command failed with exit status %d", status),
				cause:   cause,
			}
		}
		if status == 255 {
			if message := classifyOpenSSHDiagnostic(strings.ToLower(string(diagnostic)), diagnosticsTruncated, identityFileState); message != "" {
				return &safeSSHCommandError{message: message, cause: cause}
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

func classifyOpenSSHDiagnostic(text string, diagnosticsTruncated bool, identityFileState sshIdentityFileState) string {
	switch {
	case strings.Contains(text, "remote host identification has changed") || strings.Contains(text, "host key has changed"):
		return "SSH host key differs from the configured known_hosts entry; independently verify the server fingerprint before changing trust"
	case strings.Contains(text, "no ") && strings.Contains(text, " host key is known") && strings.Contains(text, "strict checking"):
		return "SSH host key is missing from configured known_hosts; independently verify the server fingerprint before changing trust"
	case strings.Contains(text, "host key verification failed") || strings.Contains(text, "host key mismatch"):
		return "SSH host-key verification failed; the configured known_hosts entry may be missing or changed. Independently verify the server fingerprint before changing trust"
	case strings.Contains(text, "permission denied (") || strings.Contains(text, "no more authentication methods to try") || strings.Contains(text, "too many authentication failures"):
		return classifySSHAuthenticationFailure(text, diagnosticsTruncated, identityFileState)
	case strings.Contains(text, "could not resolve hostname") || strings.Contains(text, "ssh: connect to host ") || strings.Contains(text, "kex_exchange_identification:") || strings.Contains(text, "ssh_exchange_identification:") || strings.Contains(text, "connection timed out during banner exchange") || strings.Contains(text, "connection closed by") || strings.Contains(text, "client_loop: send disconnect:"):
		return "SSH network or transport connection failed; check DNS, reachability, and port access"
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
