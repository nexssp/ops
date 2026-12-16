package project

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tracedEnvironmentTestSSH(t *testing.T) (string, string) {
	t.Helper()
	tracePath := filepath.Join(t.TempDir(), "remote-shell.trace")
	sshPath := filepath.Join(t.TempDir(), "ssh")
	script := "#!/bin/sh\nlast=\nfor arg do last=$arg; done\n/bin/sh -x -c \"$last\" 2>" + shellQuote(tracePath) + "\n"
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return sshPath, tracePath
}

func TestReleaseEnvironmentRevisionSaveApplyAndRejectMissing(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("remote shell fixture requires POSIX paths")
	}
	ctx := context.Background()
	ssh, tracePath := tracedEnvironmentTestSSH(t)
	sshConfig := VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}
	driver := &VPSReleaseDriver{SSHPath: ssh}
	root := t.TempDir()
	environmentPath := filepath.Join(root, "runtime.env")
	backupPath := filepath.Join(root, "runtime.env.code-rollback")
	firstRelease := filepath.Join(root, "releases", "first")
	secondRelease := filepath.Join(root, "releases", "second")
	absentRelease := filepath.Join(root, "releases", "absent")
	missingRelease := filepath.Join(root, "releases", "missing")
	for _, release := range []string{firstRelease, secondRelease, absentRelease, missingRelease} {
		if err := os.MkdirAll(release, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := driver.saveReleaseEnvironmentSnapshot(ctx, sshConfig, firstRelease, environmentPath, nil); err != nil {
		t.Fatalf("save first release environment: %v", err)
	}
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := driver.saveReleaseEnvironmentSnapshot(ctx, sshConfig, secondRelease, environmentPath, nil); err != nil {
		t.Fatalf("save second release environment: %v", err)
	}
	if err := driver.applyReleaseEnvironment(ctx, sshConfig, firstRelease, environmentPath, backupPath, "0600", "", "20261216T080000Z-abcdefgh"); err != nil {
		trace, _ := os.ReadFile(tracePath)
		t.Fatalf("apply first release environment: %v\nremote trace:\n%s", err, trace)
	}
	if got, err := os.ReadFile(environmentPath); err != nil || string(got) != "DATABASE_URL=first\n" {
		t.Fatalf("restored runtime environment = %q, err=%v; want first revision", got, err)
	}
	if got, err := os.ReadFile(backupPath); err != nil || string(got) != "DATABASE_URL=second\n" {
		t.Fatalf("rollback backup = %q, err=%v; want prior live revision", got, err)
	}
	snapshotInfo, err := os.Stat(filepath.Join(firstRelease, releaseEnvironmentSnapshotName))
	if err != nil {
		t.Fatalf("stat private release snapshot: %v", err)
	}
	if snapshotInfo.Mode().Perm() != 0o600 {
		t.Fatalf("release snapshot mode = %v, want 0600", snapshotInfo.Mode().Perm())
	}

	if err := os.Remove(environmentPath); err != nil {
		t.Fatal(err)
	}
	if err := driver.saveReleaseEnvironmentSnapshot(ctx, sshConfig, absentRelease, environmentPath, nil); err != nil {
		t.Fatalf("save absent environment revision: %v", err)
	}
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=present\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	absentBackupPath := filepath.Join(root, "runtime.env.absent-rollback")
	if err := driver.applyReleaseEnvironment(ctx, sshConfig, absentRelease, environmentPath, absentBackupPath, "0600", "", "20261216T080001Z-abcdefgh"); err != nil {
		t.Fatalf("apply absent environment revision: %v", err)
	}
	if _, err := os.Lstat(environmentPath); !os.IsNotExist(err) {
		t.Fatalf("environment file after absent revision: err=%v, want file removed", err)
	}
	if got, err := os.ReadFile(absentBackupPath); err != nil || string(got) != "DATABASE_URL=present\n" {
		t.Fatalf("backup of present environment = %q, err=%v", got, err)
	}

	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := driver.applyReleaseEnvironment(ctx, sshConfig, missingRelease, environmentPath, backupPath, "0600", "", "20261216T080002Z-abcdefgh"); err == nil {
		t.Fatal("apply missing release snapshot succeeded, want fail closed")
	}
	if got, err := os.ReadFile(environmentPath); err != nil || string(got) != "DATABASE_URL=keep\n" {
		t.Fatalf("environment after missing-snapshot rejection = %q, err=%v", got, err)
	}
}

func TestPreviousCodeRollbackRestoresItsEnvironmentRevision(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	project.Manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	project.Manifest.OPS.Deployment.Hooks = LifecycleHooks{}
	project.Manifest.OPS.Deployment.Health.RunFrom = "controller"
	root := filepath.Join(project.Dir, "remote")
	currentRelease := filepath.Join(root, "releases", "current")
	previousRelease := filepath.Join(root, "releases", "previous")
	for _, release := range []string{currentRelease, previousRelease} {
		if err := os.MkdirAll(release, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	currentPath := filepath.Join(root, "current")
	previousPath := filepath.Join(root, "previous")
	if err := os.Symlink(currentRelease, currentPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(previousRelease, previousPath); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusOK) }))
	defer server.Close()
	environmentPath := filepath.Join(project.Dir, "runtime.env")
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=current\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{Root: root, EnvironmentFile: environmentPath, HealthBaseURL: server.URL}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t), HTTPClient: server.Client(), HealthAttempts: 1, PollInterval: time.Millisecond}
	if err := driver.saveReleaseEnvironmentSnapshot(context.Background(), profile.SSH, previousRelease, environmentPath, []byte("DATABASE_URL=previous\n")); err != nil {
		t.Fatalf("save previous release environment: %v", err)
	}
	if err := driver.Rollback(context.Background(), project, profile, binding, nil); err != nil {
		t.Fatalf("Rollback() error = %v", err)
	}
	if got, err := os.Readlink(currentPath); err != nil || got != previousRelease {
		t.Fatalf("current code pointer = %q, err=%v; want previous release", got, err)
	}
	if got, err := os.ReadFile(environmentPath); err != nil || string(got) != "DATABASE_URL=previous\n" {
		t.Fatalf("runtime environment after rollback = %q, err=%v; want paired previous revision", got, err)
	}
	if got, err := os.Readlink(previousPath); err != nil || got != currentRelease {
		t.Fatalf("previous code pointer = %q, err=%v; want former current release", got, err)
	}
}

func TestPreviousCodeRollbackPreservesPreExistingEnvironmentBackupCollision(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("fake SSH executable requires POSIX paths")
	}
	project := testProjectContext(t, deploymentTestManifest())
	project.Manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	project.Manifest.OPS.Deployment.Hooks = LifecycleHooks{}
	root := filepath.Join(project.Dir, "remote")
	currentRelease := filepath.Join(root, "releases", "current")
	previousRelease := filepath.Join(root, "releases", "previous")
	for _, release := range []string{currentRelease, previousRelease} {
		if err := os.MkdirAll(release, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	currentPath := filepath.Join(root, "current")
	previousPath := filepath.Join(root, "previous")
	if err := os.Symlink(currentRelease, currentPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(previousRelease, previousPath); err != nil {
		t.Fatal(err)
	}
	environmentPath := filepath.Join(project.Dir, "runtime.env")
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=current\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	collisionRecord := filepath.Join(project.Dir, "collision-path.txt")
	sshPath := filepath.Join(project.Dir, "ssh")
	sshScript := "#!/bin/sh\nlast=\nfor arg do last=$arg; done\n" +
		"case \"$last\" in *\".ops-code-rollback-\"*) backup=$(printf '%s\\n' \"$last\" | grep -oE '/tmp/[^[:space:]]*\\.ops-code-rollback-[0-9]{8}T[0-9]{6}Z-[a-z0-9]{8}' | head -n 1); " +
		"if [ -n \"$backup\" ]; then printf '%s\\n' \"$backup\" > " + shellQuote(collisionRecord) + "; printf '%s\\n' 'pre-existing collision' > \"$backup\"; fi ;; esac\n" +
		"exec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(sshPath, []byte(sshScript), 0o700); err != nil {
		t.Fatal(err)
	}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{Root: root, EnvironmentFile: environmentPath}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	if err := driver.saveReleaseEnvironmentSnapshot(context.Background(), profile.SSH, previousRelease, environmentPath, []byte("DATABASE_URL=previous\n")); err != nil {
		t.Fatalf("save previous release environment: %v", err)
	}
	err := driver.Rollback(context.Background(), project, profile, binding, nil)
	if err == nil || !strings.Contains(err.Error(), "runtime environment revision") {
		t.Fatalf("Rollback() error = %v, want rejection of colliding environment backup path", err)
	}
	collisionPath, err := os.ReadFile(collisionRecord)
	if err != nil {
		t.Fatalf("read generated collision path: %v", err)
	}
	collisionPathText := strings.TrimSpace(string(collisionPath))
	if !strings.HasPrefix(collisionPathText, environmentPath+".ops-code-rollback-") {
		t.Fatalf("collision path = %q, want generated rollback sibling", collisionPath)
	}
	if got, err := os.ReadFile(collisionPathText); err != nil || string(got) != "pre-existing collision\n" {
		t.Fatalf("pre-existing collision file = %q, err=%v; want unchanged sentinel", got, err)
	}
	if got, err := os.ReadFile(environmentPath); err != nil || string(got) != "DATABASE_URL=current\n" {
		t.Fatalf("runtime environment after rejected rollback = %q, err=%v; want unchanged", got, err)
	}
}

func TestSelectedCodeRollbackRestoresEnvironmentOnHealthFailure(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	project.Manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	project.Manifest.OPS.Deployment.Hooks = LifecycleHooks{}
	project.Manifest.OPS.Deployment.Health.RunFrom = "controller"
	root := filepath.Join(project.Dir, "remote")
	currentID, selectedID := "20261216T080100Z-aaaaaaaa", "20261216T080000Z-bbbbbbbb"
	currentRelease := filepath.Join(root, "releases", currentID)
	selectedRelease := filepath.Join(root, "releases", selectedID)
	for _, release := range []string{currentRelease, selectedRelease} {
		if err := os.MkdirAll(release, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	currentPath := filepath.Join(root, "current")
	if err := os.Symlink(currentRelease, currentPath); err != nil {
		t.Fatal(err)
	}
	const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := os.WriteFile(filepath.Join(selectedRelease, ".nexss-ops-release.sha256"), []byte(digest), 0o600); err != nil {
		t.Fatal(err)
	}
	var healthCalls int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		healthCalls++
		if healthCalls == 1 {
			http.Error(writer, "candidate unhealthy", http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	environmentPath := filepath.Join(project.Dir, "runtime.env")
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=current\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{Root: root, EnvironmentFile: environmentPath, HealthBaseURL: server.URL}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t), HTTPClient: server.Client(), HealthAttempts: 1, PollInterval: time.Millisecond}
	if err := driver.saveReleaseEnvironmentSnapshot(context.Background(), profile.SSH, selectedRelease, environmentPath, []byte("DATABASE_URL=selected\n")); err != nil {
		t.Fatalf("save selected release environment: %v", err)
	}
	err := driver.RollbackTo(context.Background(), project, profile, binding, nil, selectedID, digest)
	if err == nil || !strings.Contains(err.Error(), "selected rollback failed health verification") {
		t.Fatalf("RollbackTo() error = %v, want health failure with recovery", err)
	}
	if got, err := os.Readlink(currentPath); err != nil || got != currentRelease {
		t.Fatalf("current code pointer after failed rollback = %q, err=%v; want original current release", got, err)
	}
	if got, err := os.ReadFile(environmentPath); err != nil || string(got) != "DATABASE_URL=current\n" {
		t.Fatalf("environment after failed rollback = %q, err=%v; want original runtime revision", got, err)
	}
	if healthCalls != 2 {
		t.Fatalf("health calls = %d, want failed candidate check and successful recovery", healthCalls)
	}
}
