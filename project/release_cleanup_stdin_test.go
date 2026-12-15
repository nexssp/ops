package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupReleasesStreamsIDsOverStandardInput(t *testing.T) {
	workDir := t.TempDir()
	programPath := filepath.Join(workDir, "remote-program")
	stdinPath := filepath.Join(workDir, "ssh-stdin")
	sshPath := filepath.Join(workDir, "ssh")
	script := "#!/bin/sh\n" +
		"last=\nfor arg do last=$arg; done\n" +
		"printf '%s' \"$last\" > \"$SSH_PROGRAM_CAPTURE\"\n" +
		"cat > \"$SSH_STDIN_CAPTURE\"\n"
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_PROGRAM_CAPTURE", programPath)
	t.Setenv("SSH_STDIN_CAPTURE", stdinPath)

	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = fmt.Sprintf("%040x", i+1)
	}
	root := filepath.Join(workDir, "remote-root")
	if err := (&VPSReleaseDriver{SSHPath: sshPath}).CleanupReleases(t.Context(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root, ids); err != nil {
		t.Fatalf("CleanupReleases() error = %v", err)
	}

	program, err := os.ReadFile(programPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(program) > 16*1024 {
		t.Fatalf("remote shell argument is %d bytes; release IDs should be streamed over stdin", len(program))
	}
	if strings.Contains(string(program), ids[0]) || !strings.Contains(string(program), `cat > "$candidates_file"`) {
		t.Fatalf("remote program embeds candidate IDs or omits the stdin reader: %s", program)
	}

	stdin, err := os.ReadFile(stdinPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n" + strings.Join(ids, "\n") + "\n"
	if string(stdin) != want {
		t.Fatalf("SSH stdin payload length = %d, want %d; IDs were not sent as newline-delimited input", len(stdin), len(want))
	}
}
