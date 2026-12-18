package project

import (
	"context"
	"strings"
	"testing"
)

type fakeTargetRemoteInspector struct {
	accountSnapshot targetRemoteAccountSnapshot
	checkReport     targetRemoteCheckReport
	createErr       error

	inspectCalls []VPSSSHConfig
	checkCalls   []VPSProjectTarget
	createdDirs  [][]remoteDirectorySpec
}

func (f *fakeTargetRemoteInspector) InspectAccount(_ context.Context, sshConfig VPSSSHConfig) targetRemoteAccountSnapshot {
	f.inspectCalls = append(f.inspectCalls, sshConfig)
	return f.accountSnapshot
}

func (f *fakeTargetRemoteInspector) CheckBinding(_ context.Context, sshConfig VPSSSHConfig, binding VPSProjectTarget, runtime RuntimeSpec) targetRemoteCheckReport {
	f.checkCalls = append(f.checkCalls, binding)
	report := f.checkReport
	if len(report.PathChecks) == 0 {
		report.PathChecks = plannedBindingPathChecks(binding)
	}
	if report.ServiceName == "" {
		report.ServiceName = binding.Service
	}
	if runtime.Kind == "systemd" && report.ServiceName == "" {
		report.ServiceName = binding.Service
	}
	annotateLocalPathMismatches(sshConfig, &report)
	return report
}

func (f *fakeTargetRemoteInspector) CreateDirectories(_ context.Context, _ VPSSSHConfig, directories []remoteDirectorySpec) error {
	copied := make([]remoteDirectorySpec, len(directories))
	copy(copied, directories)
	f.createdDirs = append(f.createdDirs, copied)
	return f.createErr
}

func TestParseRemoteAccountSnapshot(t *testing.T) {
	output := []byte(strings.Join([]string{
		"NEXSS_OPS_PROBE=1",
		"USER=deploy",
		"HOME=/home/deploy",
		"HOME_DIR=htdocs",
		"HOME_DIR=apps",
		"HOME_DIR=../escape",
		"APPS_DIR=sample-app",
		"BACKUPS_DIR=sample-app",
	}, "\n") + "\n")

	snapshot := parseRemoteAccountSnapshot(output)
	if !snapshot.Reachable {
		t.Fatal("expected reachable snapshot")
	}
	if snapshot.RemoteUser != "deploy" || snapshot.HomeDir != "/home/deploy" {
		t.Fatalf("unexpected account identity: %+v", snapshot)
	}
	if got := strings.Join(snapshot.HomeFolders, ","); got != "apps,htdocs" {
		t.Fatalf("HomeFolders = %q, want apps,htdocs (unsafe entry filtered)", got)
	}
	if got := strings.Join(snapshot.AppFolders, ","); got != "sample-app" {
		t.Fatalf("AppFolders = %q, want sample-app", got)
	}
	if got := strings.Join(snapshot.BackupFolders, ","); got != "sample-app" {
		t.Fatalf("BackupFolders = %q, want sample-app", got)
	}

	nonProbe := parseRemoteAccountSnapshot([]byte("USER=ignored\n"))
	if nonProbe.Reachable {
		t.Fatal("expected non-probe stdout to stay unreachable")
	}
}

func TestParseRemoteCheckReportAndCreatableMissingDirectories(t *testing.T) {
	binding := VPSProjectTarget{
		Root:            "/home/deploy/apps/sample-app",
		BackupRoot:      "/home/deploy/backups/postgres",
		PublicRoot:      "/home/deploy/htdocs/site.example.test",
		EnvironmentFile: "/home/deploy/apps/sample-app/shared/sample-app.env",
		Service:         "sample-app.service",
	}
	planned := plannedBindingPathChecks(binding)
	output := []byte(strings.Join([]string{
		"NEXSS_OPS_PROBE=1",
		"USER=deploy",
		"HOME=/home/deploy",
		"PATH_0=missing|1|1",
		"PATH_1=missing|0|1",
		"PATH_2=dir|1|1",
		"PATH_3=missing|0|1",
		"PATH_4=missing|0|1",
		"SERVICE=found",
	}, "\n") + "\n")

	report := parseRemoteCheckReport(output, planned, binding.Service)
	annotateLocalPathMismatches(VPSSSHConfig{User: "deploy"}, &report)
	if !report.Reachable || !report.ServiceChecked || !report.ServiceFound {
		t.Fatalf("unexpected report header: %+v", report)
	}

	missing := creatableMissingRemoteDirectories(report)
	if len(missing) != 3 {
		t.Fatalf("creatable missing count = %d (%+v), want 3 (root, env dir, backup root)", len(missing), missing)
	}
	gotPaths := []string{missing[0].Path, missing[1].Path, missing[2].Path}
	joined := strings.Join(gotPaths, "\n")
	for _, want := range []string{
		"/home/deploy/apps/sample-app",
		"/home/deploy/apps/sample-app/shared",
		"/home/deploy/backups/postgres",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected creatable directory %q in %v", want, gotPaths)
		}
	}
	if strings.Contains(joined, "htdocs") || strings.Contains(joined, ".env") {
		t.Fatalf("creatable list unexpectedly included public web dir or file: %v", gotPaths)
	}
}

func TestCreatableMissingRemoteDirectoriesSkipsMismatchedAndUnwritablePaths(t *testing.T) {
	report := targetRemoteCheckReport{
		Reachable: true,
		PathChecks: []remotePathCheck{
			{
				Label:      "Remote release root",
				Path:       "/home/deploy/apps/sample-app",
				Kind:       remotePathMissing,
				Writable:   true,
				Creatable:  true,
				CreateMode: "0750",
			},
			{
				Label:      "Remote backup root",
				Path:       "/home/deploy/backups/postgres",
				Kind:       remotePathMissing,
				Writable:   false,
				Creatable:  true,
				CreateMode: "0700",
			},
		},
	}
	annotateLocalPathMismatches(VPSSSHConfig{User: "other-user"}, &report)
	if report.PathChecks[0].Mismatch == "" {
		t.Fatal("expected /home/deploy mismatch annotation for SSH user other-user")
	}
	if dirs := creatableMissingRemoteDirectories(report); len(dirs) != 0 {
		t.Fatalf("creatableMissingRemoteDirectories() = %+v, want empty for mismatched/unwritable paths", dirs)
	}
}

func TestCreateDirectoriesRefusesPublicWebDirAndInvalidModes(t *testing.T) {
	inspector := sshTargetRemoteInspector{sshPath: "/nonexistent/ssh"}
	ssh := VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22}

	if err := inspector.CreateDirectories(context.Background(), ssh, []remoteDirectorySpec{
		{Path: "/home/deploy/htdocs/backups", Mode: "0700"},
	}); err == nil || !strings.Contains(err.Error(), "public web directory") {
		t.Fatalf("CreateDirectories(htdocs) error = %v, want public web directory rejection", err)
	}
	if err := inspector.CreateDirectories(context.Background(), ssh, []remoteDirectorySpec{
		{Path: "/home/deploy/backups/postgres", Mode: "0777"},
	}); err == nil || !strings.Contains(err.Error(), "unsupported remote directory mode") {
		t.Fatalf("CreateDirectories(0777) error = %v, want mode rejection", err)
	}
}

func TestCreatableMissingRemoteDirectoriesRequiresConfirmedDestination(t *testing.T) {
	confirmed := remotePathCheck{
		Label:      "Remote release root",
		Path:       "/home/deploy/apps/project",
		Kind:       remotePathMissing,
		Writable:   true,
		Creatable:  true,
		CreateMode: "0750",
	}

	for _, test := range []struct {
		name   string
		report targetRemoteCheckReport
		want   int
	}{
		{
			name: "unreachable inspection",
			report: targetRemoteCheckReport{
				PathChecks: []remotePathCheck{confirmed},
			},
		},
		{
			name: "reachable but path state unreported",
			report: targetRemoteCheckReport{
				Reachable: true,
				PathChecks: []remotePathCheck{{
					Label: "Remote release root", Path: confirmed.Path, Writable: true, Creatable: true, CreateMode: "0750",
				}},
			},
		},
		{
			name: "reachable and explicitly missing",
			report: targetRemoteCheckReport{
				Reachable:  true,
				PathChecks: []remotePathCheck{confirmed},
			},
			want: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := len(creatableMissingRemoteDirectories(test.report)); got != test.want {
				t.Fatalf("creatable directory count = %d, want %d", got, test.want)
			}
		})
	}
}

func TestCreatableMissingRemoteDirectoriesRejectsUnexpectedRemoteIdentity(t *testing.T) {
	report := targetRemoteCheckReport{
		Reachable:  true,
		RemoteUser: "unexpected-user",
		PathChecks: []remotePathCheck{{
			Label: "Remote release root", Path: "/srv/apps/project", Kind: remotePathMissing,
			Writable: true, Creatable: true, CreateMode: "0750",
		}},
	}

	annotateLocalPathMismatches(VPSSSHConfig{User: "deploy"}, &report)
	if got := len(creatableMissingRemoteDirectories(report)); got != 0 {
		t.Fatalf("unexpected remote identity allowed %d folder creations", got)
	}
	if !strings.Contains(report.PathChecks[0].Mismatch, "remote SSH identity is unexpected-user") {
		t.Fatalf("remote identity mismatch not reported: %+v", report.PathChecks[0])
	}
}

func TestShowTargetRemoteProbeFailureDistinguishesRemoteExitFromSSHFailure(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		want   []string
		unwant []string
	}{
		{
			name: "remote probe command failed",
			err: &safeSSHCommandError{
				message:                 "remote command failed with exit status 1; remote diagnostic (sanitized): command not found",
				kind:                    sshFailureRemoteCommand,
				remoteDiagnosticSummary: "command not found",
			},
			want:   []string{"SSH reached the host, but the read-only account inspection failed", "Reason: remote command failed with exit status 1; remote diagnostic (sanitized): command not found", "Next: Check that the remote shell provides the required inspection utilities, then retry."},
			unwant: []string{"could not connect", "authentication failed", "command not found at /"},
		},
		{
			name:   "SSH authentication failed before remote command",
			err:    &safeSSHCommandError{message: "SSH authentication failed; check the configured identity", kind: sshFailureOther},
			want:   []string{"Read-only SSH account inspection did not complete", "Reason: SSH authentication failed"},
			unwant: []string{"SSH reached the host", "Next:"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ui := &fakeSetupUI{}
			showTargetRemoteProbeFailure(ui, test.err, "account inspection")
			joined := strings.Join(ui.messages, "\n")
			for _, want := range test.want {
				if !strings.Contains(joined, want) {
					t.Errorf("messages %q omit %q", joined, want)
				}
			}
			for _, unwanted := range test.unwant {
				if strings.Contains(joined, unwanted) {
					t.Errorf("messages %q include misleading or unsafe text %q", joined, unwanted)
				}
			}
			for _, message := range ui.messages {
				if strings.Contains(message, "\n") {
					t.Errorf("failure message is not on a separate line: %q", message)
				}
			}
		})
	}

	pathErr := &safeSSHCommandError{
		message:                 "remote command failed with exit status 1; remote diagnostic (sanitized): command not found",
		kind:                    sshFailureRemoteCommand,
		remoteDiagnosticSummary: "command not found",
	}
	pathUI := &fakeSetupUI{}
	showTargetRemoteCheckReport(pathUI, VPSSSHConfig{}, targetRemoteCheckReport{Err: pathErr})
	pathMessages := strings.Join(pathUI.messages, "\n")
	if !strings.Contains(pathMessages, "SSH reached the host, but the read-only path check failed") || strings.Contains(pathMessages, "UNREACHABLE") {
		t.Fatalf("remote path-probe failure was mislabeled: %s", pathMessages)
	}
}
