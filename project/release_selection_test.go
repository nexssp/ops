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

type rollbackInventoryClient struct {
	installed []ReleaseRecord
	staged    []StagedReleaseRecord
	selected  string
	calls     int
}

func (client *rollbackInventoryClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (client *rollbackInventoryClient) ListReleases(context.Context, ProjectContext) ([]ReleaseRecord, error) {
	return client.installed, nil
}

func (client *rollbackInventoryClient) CleanupReleases(context.Context, ProjectContext, []string) error {
	return nil
}

func (client *rollbackInventoryClient) ListStagedReleases(context.Context, ProjectContext) ([]StagedReleaseRecord, error) {
	return client.staged, nil
}

func (client *rollbackInventoryClient) RollbackRelease(_ context.Context, _ ProjectContext, id string) error {
	client.calls++
	client.selected = id
	return nil
}

func TestRunRollbackToReleaseUsesInstalledInventoryNotStagedUploads(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	client := &rollbackInventoryClient{
		installed: []ReleaseRecord{
			{ID: "20261212T214500Z-aaaaaaaa", Active: true},
			{ID: "20261212T214400Z-bbbbbbbb", Previous: true},
			{ID: "20261212T214300Z-cccccccc"},
		},
		staged: []StagedReleaseRecord{{ID: "20261212T214600Z-dddddddd", StagedUnix: 1765575960, Size: 1, SHA256: "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"}},
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{1}, confirms: []bool{true}}
	if err := RunRollbackToRelease(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunRollbackToRelease() error = %v", err)
	}
	if client.calls != 1 || client.selected != "20261212T214400Z-bbbbbbbb" {
		t.Fatalf("rollback calls=%d selected=%q", client.calls, client.selected)
	}
	if len(ui.menus) != 1 || strings.Contains(ui.menus[0], "20261212T214600Z-dddddddd") {
		t.Fatalf("rollback chooser included staged upload: %v", ui.menus)
	}
}

func TestRollbackToPropagatesHealthFailureAndRestoresPreviousPointer(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	project.Manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	project.Manifest.OPS.Deployment.Runtime.PublicDirectory = "public"
	project.Manifest.OPS.Deployment.Health.RunFrom = "controller"
	project.Manifest.OPS.Deployment.Health.TimeoutSeconds = 1
	project.Manifest.OPS.Deployment.Hooks = LifecycleHooks{}
	root := filepath.Join(project.Dir, "remote")
	selectedID := "20261212T215000Z-eeeeeeee"
	activeID := "20261212T214900Z-ffffffff"
	selectedPath := filepath.Join(root, "releases", selectedID)
	activePath := filepath.Join(root, "releases", activeID)
	for _, directory := range []string{selectedPath, activePath} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(directory, "public"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	digest := strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(selectedPath, ".nexss-ops-release.sha256"), []byte(digest), 0o600); err != nil {
		t.Fatal(err)
	}
	currentPath := filepath.Join(root, "current")
	if err := os.Symlink(activePath, currentPath); err != nil {
		t.Fatal(err)
	}
	publicParent := filepath.Join(project.Dir, "htdocs")
	publicRoot := filepath.Join(publicParent, "public")
	if err := os.MkdirAll(publicParent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "current", "public"), publicRoot); err != nil {
		t.Fatal(err)
	}
	var healthCalls int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		healthCalls++
		if healthCalls == 1 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
	binding := VPSProjectTarget{Root: root, PublicRoot: publicRoot, HealthBaseURL: server.URL}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t), HTTPClient: server.Client(), HealthAttempts: 1, PollInterval: time.Millisecond}
	err := driver.RollbackTo(context.Background(), project, profile, binding, nil, selectedID, digest)
	if err == nil || !strings.Contains(err.Error(), "selected rollback failed health verification") {
		t.Fatalf("RollbackTo() error = %v, want health verification failure", err)
	}
	current, readErr := os.Readlink(currentPath)
	if readErr != nil {
		t.Fatalf("read restored current pointer: %v", readErr)
	}
	if current != activePath {
		t.Fatalf("current pointer = %q, want restored %q", current, activePath)
	}
	if got, err := os.Readlink(publicRoot); err != nil || got != filepath.Join(root, "current", "public") {
		t.Fatalf("public root after failed selected rollback = %q, err=%v; want current/public", got, err)
	}
	if healthCalls != 2 {
		t.Fatalf("health calls = %d, want failed candidate check and successful recovery check", healthCalls)
	}
	if err := os.RemoveAll(filepath.Join(selectedPath, "public")); err != nil {
		t.Fatal(err)
	}
	err = driver.RollbackTo(context.Background(), project, profile, binding, nil, selectedID, digest)
	if err == nil || !strings.Contains(err.Error(), "missing its declared public directory") {
		t.Fatalf("RollbackTo() with missing public directory error = %v", err)
	}
	current, readErr = os.Readlink(currentPath)
	if readErr != nil || current != activePath {
		t.Fatalf("current pointer after rejecting invalid release = %q, err=%v; want %q", current, readErr, activePath)
	}
	if healthCalls != 2 {
		t.Fatalf("health calls after rejecting invalid release = %d, want 2", healthCalls)
	}
}
