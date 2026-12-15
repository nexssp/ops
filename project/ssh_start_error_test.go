package project

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSSHStartFailureDoesNotExposeConnectionPaths(t *testing.T) {
	config := VPSSSHConfig{
		Host:           "private-host-marker",
		User:           "private-user-marker",
		Port:           22,
		IdentityFile:   "/private/identity-key-marker",
		KnownHostsFile: "/private/known-hosts-marker",
	}
	driver := &VPSReleaseDriver{SSHPath: "/private/ssh-binary-marker"}
	_, err := driver.ssh(context.Background(), config, "inspect /private/remote-root", nil, nil, true)
	if err == nil {
		t.Fatal("ssh() error = nil, want process-start failure")
	}
	if !strings.Contains(err.Error(), "failed before a remote exit status was available") {
		t.Fatalf("ssh() error = %q, want safe process-start context", err)
	}
	for _, privateValue := range []string{
		"private-host-marker",
		"private-user-marker",
		"ssh-binary-marker",
		"identity-key-marker",
		"known-hosts-marker",
		"/private/",
	} {
		if strings.Contains(err.Error(), privateValue) {
			t.Errorf("ssh() error exposed private connection or path value %q", privateValue)
		}
	}
	if errors.Unwrap(err) == nil {
		t.Fatalf("ssh() error chain = %T, want an underlying process-start cause", err)
	}
}
