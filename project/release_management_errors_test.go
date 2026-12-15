package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRemoteInventoriesPreserveSSHFailureAndSafeContext(t *testing.T) {
	config := VPSSSHConfig{
		Host:           "private-host-value",
		User:           "private-user-value",
		Port:           22,
		IdentityFile:   "/private/key/path",
		KnownHostsFile: "/private/known-hosts/path",
	}
	const root = "/private/releases-root"

	tests := []struct {
		name        string
		wantContext string
		list        func(context.Context, *VPSReleaseDriver, VPSSSHConfig, string) error
	}{
		{
			name:        "installed releases",
			wantContext: "read remote release inventory over strict-host SSH",
			list: func(ctx context.Context, driver *VPSReleaseDriver, config VPSSSHConfig, root string) error {
				_, err := driver.ListReleases(ctx, config, root)
				return err
			},
		},
		{
			name:        "staged releases",
			wantContext: "read remote staged release inventory over strict-host SSH",
			list: func(ctx context.Context, driver *VPSReleaseDriver, config VPSSSHConfig, root string) error {
				_, err := driver.ListStagedReleases(ctx, config, root)
				return err
			},
		},
		{
			name:        "PostgreSQL backups",
			wantContext: "read or verify remote PostgreSQL backup inventory over strict-host SSH",
			list: func(ctx context.Context, driver *VPSReleaseDriver, config VPSSSHConfig, root string) error {
				_, err := driver.ListPostgresBackups(ctx, config, root)
				return err
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
			err := test.list(ctx, driver, config, root)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("inventory error = %v, want wrapped context.Canceled", err)
			}
			if !strings.Contains(err.Error(), test.wantContext) {
				t.Fatalf("inventory error = %q, want context %q", err, test.wantContext)
			}
			for _, privateValue := range []string{
				config.Host,
				config.User,
				config.IdentityFile,
				config.KnownHostsFile,
				root,
			} {
				if strings.Contains(err.Error(), privateValue) {
					t.Errorf("inventory error exposed private value %q: %v", privateValue, err)
				}
			}
		})
	}
}

func TestListReleasesPreservesCurrentAndPreviousPointerFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH executable requires a POSIX shell")
	}

	tests := []struct {
		name        string
		failOnCall  int
		wantContext string
	}{
		{
			name:        "current pointer",
			failOnCall:  2,
			wantContext: "inspect current release pointer over strict-host SSH",
		},
		{
			name:        "previous pointer",
			failOnCall:  3,
			wantContext: "inspect previous release pointer over strict-host SSH",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			driver := &VPSReleaseDriver{
				SSHPath:           fakeSSHWithSlowInvocation(t, test.failOnCall),
				SSHCommandTimeout: 100 * time.Millisecond,
			}
			_, err := driver.ListReleases(context.Background(), VPSSSHConfig{
				Host: "private-host-value",
				User: "private-user-value",
				Port: 22,
			}, "/private/releases-root")
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("ListReleases() error = %v, want wrapped context.DeadlineExceeded", err)
			}
			if !strings.Contains(err.Error(), test.wantContext) {
				t.Fatalf("ListReleases() error = %q, want context %q", err, test.wantContext)
			}
			if strings.Contains(err.Error(), "private-host-value") || strings.Contains(err.Error(), "private-user-value") || strings.Contains(err.Error(), "/private/") {
				t.Fatalf("ListReleases() error exposed a private connection or path value: %v", err)
			}
		})
	}
}

func fakeSSHWithSlowInvocation(t *testing.T, failOnCall int) string {
	t.Helper()

	sshPath := filepath.Join(t.TempDir(), "ssh")
	counterPath := filepath.Join(t.TempDir(), "ssh-call-count")
	script := fmt.Sprintf("#!/bin/sh\ncount=0\nif [ -f %s ]; then count=$(cat -- %s); fi\ncount=$((count + 1))\nprintf '%%s' \"$count\" > %s\nif [ \"$count\" -eq %d ]; then exec sleep 1; fi\n", shellQuote(counterPath), shellQuote(counterPath), shellQuote(counterPath), failOnCall)
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return sshPath
}
