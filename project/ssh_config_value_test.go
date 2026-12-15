package project

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenSSHConfigValueQuotesAndEscapesPaths(t *testing.T) {
	tests := []struct {
		value string
		want  string
	}{
		{value: "/tmp/known hosts", want: `"/tmp/known hosts"`},
		{value: `/tmp/a"b`, want: `"/tmp/a\"b"`},
		{value: `/tmp/a\b`, want: `"/tmp/a\\b"`},
	}
	for _, test := range tests {
		got, err := openSSHConfigValue(test.value)
		if err != nil || got != test.want {
			t.Errorf("openSSHConfigValue(%q) = %q, %v; want %q", test.value, got, err, test.want)
		}
	}
	if _, err := openSSHConfigValue("/tmp/known\nhosts"); err == nil {
		t.Fatal("openSSHConfigValue() accepted a line break")
	}
}

func TestSSHCommandsPassKnownHostsPathsAsQuotedOpenSSHValues(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	argsPath := filepath.Join(workDir, "ssh-args")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$SSH_ARGS_CAPTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_ARGS_CAPTURE", argsPath)
	config := VPSSSHConfig{Host: "localhost", User: "tester", Port: 22, KnownHostsFile: filepath.Join(workDir, "known hosts")}
	driver := &VPSReleaseDriver{SSHPath: sshPath}

	if _, err := driver.ssh(context.Background(), config, "true", nil, nil, true); err != nil {
		t.Fatalf("ssh() error = %v", err)
	}
	assertKnownHostsArg := func() {
		t.Helper()
		args, err := os.ReadFile(argsPath)
		if err != nil {
			t.Fatal(err)
		}
		known, err := effectiveKnownHostsPath(config)
		if err != nil {
			t.Fatal(err)
		}
		quoted, err := openSSHConfigValue(known)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(args), "UserKnownHostsFile="+quoted) {
			t.Fatalf("SSH arguments omitted quoted known-host path %q: %s", quoted, args)
		}
	}
	assertKnownHostsArg()

	if err := driver.sshToWriter(context.Background(), config, "true", io.Discard, 1); err != nil {
		t.Fatalf("sshToWriter() error = %v", err)
	}
	assertKnownHostsArg()
}
