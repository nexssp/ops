package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestRunBuildReportsProgressBeforeStarting(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	ui := &fakeSetupUI{}
	client := &buildProgressTestClient{ui: ui, releaseID: "20261215T113000Z-abcdef12"}
	if err := RunBuild(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunBuild() error = %v", err)
	}
	if len(client.messagesAtBuild) != 1 || client.messagesAtBuild[0] != "Preparing local release..." {
		t.Fatalf("messages before BuildRelease() = %v, want the build-start message", client.messagesAtBuild)
	}
	if got := ui.messages[len(ui.messages)-1]; got != "Local release "+client.releaseID+" is ready." {
		t.Fatalf("final UI message = %q, want release readiness", got)
	}
}

type buildProgressTestClient struct {
	ui              *fakeSetupUI
	releaseID       string
	messagesAtBuild []string
}

func (*buildProgressTestClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (client *buildProgressTestClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	client.messagesAtBuild = append([]string(nil), client.ui.messages...)
	return client.releaseID, nil
}

func (*buildProgressTestClient) UploadRelease(context.Context, ProjectContext, string) error {
	return nil
}

func (*buildProgressTestClient) ActivateRelease(context.Context, ProjectContext, string) error {
	return nil
}

func TestRunUploadSelectsFromNewestFirstBuildsAndShowsTargetPresence(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	olderID, stagedID, newestID := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	for index, id := range []string{olderID, stagedID, newestID} {
		if err := saveBuiltArtifact(project, id, []byte("release "+id)); err != nil {
			t.Fatalf("save built release %q: %v", id, err)
		}
		cacheDir, err := builtArtifactDirectory(project)
		if err != nil {
			t.Fatal(err)
		}
		checksum := filepath.Join(cacheDir, id+".tar.gz.sha256")
		builtAt := time.Unix(int64(index+1)*10, 0)
		if err := os.Chtimes(checksum, builtAt, builtAt); err != nil {
			t.Fatal(err)
		}
	}
	client := &uploadSelectionTestClient{
		installed: []ReleaseRecord{{ID: olderID}},
		staged:    []StagedReleaseRecord{{ID: stagedID}},
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{2}, confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, "", ui); err != nil {
		t.Fatalf("RunUpload() error = %v", err)
	}
	if client.uploadedID != stagedID || client.uploadCalls != 1 {
		t.Fatalf("uploaded release = %q in %d calls, want staged release %q once", client.uploadedID, client.uploadCalls, stagedID)
	}
	if client.installedCalls != 1 || client.stagedCalls != 1 {
		t.Fatalf("target inventory calls = installed:%d staged:%d, want one each", client.installedCalls, client.stagedCalls)
	}
	if len(ui.menus) != 1 {
		t.Fatalf("selection menus = %d, want 1", len(ui.menus))
	}
	menu := ui.menus[0]
	newestAt, stagedAt, olderAt := strings.Index(menu, newestID), strings.Index(menu, stagedID), strings.Index(menu, olderID)
	if newestAt < 0 || stagedAt < 0 || olderAt < 0 || !(newestAt < stagedAt && stagedAt < olderAt) {
		t.Fatalf("upload choices are not newest-first or omit a build: %s", menu)
	}
	for _, status := range []string{"not on target", "already staged on target", "already installed on target"} {
		if !strings.Contains(menu, status) {
			t.Errorf("upload choices omit target status %q: %s", status, menu)
		}
	}
}

func TestRunUploadCancelsOnSelectionEOF(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const releaseID = "1111111111111111111111111111111111111111"
	if err := saveBuiltArtifact(project, releaseID, []byte("release")); err != nil {
		t.Fatal(err)
	}
	client := &uploadSelectionTestClient{}
	ui := &fakeSetupUI{interactive: true}
	if err := RunUpload(context.Background(), project, client, "", ui); err != nil {
		t.Fatalf("RunUpload() error = %v, want clean cancellation on EOF", err)
	}
	if client.uploadCalls != 0 || len(ui.confirms) != 0 {
		t.Fatalf("upload calls = %d, remaining confirmations = %d; cancellation must not upload or confirm", client.uploadCalls, len(ui.confirms))
	}
}

func TestRunUploadFailsClosedWhenTargetInventoryFails(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const releaseID = "1111111111111111111111111111111111111111"
	if err := saveBuiltArtifact(project, releaseID, []byte("release")); err != nil {
		t.Fatal(err)
	}
	client := &uploadSelectionTestClient{installedErr: errors.New("target unavailable")}
	ui := &fakeSetupUI{interactive: true, selects: []int{1}, confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, "", ui); err == nil || !strings.Contains(err.Error(), "target unavailable") {
		t.Fatalf("RunUpload() error = %v, want target inventory failure", err)
	}
	if client.uploadCalls != 0 {
		t.Fatalf("RunUpload() uploaded despite target inventory failure: %d calls", client.uploadCalls)
	}
}

func TestRunUploadWithExplicitIDSkipsPickerAndInventory(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	const releaseID = "1111111111111111111111111111111111111111"
	client := &uploadSelectionTestClient{}
	ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, releaseID, ui); err != nil {
		t.Fatalf("RunUpload(explicit ID) error = %v", err)
	}
	if client.uploadedID != releaseID || len(ui.menus) != 0 || client.installedCalls != 0 || client.stagedCalls != 0 {
		t.Fatalf("explicit upload result: ID=%q menus=%d installed=%d staged=%d", client.uploadedID, len(ui.menus), client.installedCalls, client.stagedCalls)
	}
}

type uploadSelectionTestClient struct {
	installed      []ReleaseRecord
	staged         []StagedReleaseRecord
	installedErr   error
	stagedErr      error
	installedCalls int
	stagedCalls    int
	uploadCalls    int
	uploadedID     string
}

func (*uploadSelectionTestClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (*uploadSelectionTestClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	return "", nil
}

func (client *uploadSelectionTestClient) UploadRelease(_ context.Context, _ ProjectContext, releaseID string) error {
	client.uploadCalls++
	client.uploadedID = releaseID
	return nil
}

func (*uploadSelectionTestClient) ActivateRelease(context.Context, ProjectContext, string) error {
	return nil
}

func (client *uploadSelectionTestClient) ListReleases(context.Context, ProjectContext) ([]ReleaseRecord, error) {
	client.installedCalls++
	return client.installed, client.installedErr
}

func (*uploadSelectionTestClient) CleanupReleases(context.Context, ProjectContext, []string) error {
	return nil
}

func (client *uploadSelectionTestClient) ListStagedReleases(context.Context, ProjectContext) ([]StagedReleaseRecord, error) {
	client.stagedCalls++
	return client.staged, client.stagedErr
}

func TestRunActivateReloadsManifestAfterConfirmation(t *testing.T) {
	projectDir := t.TempDir()
	originalManifest := validManifest()
	writeSerializedManifest(t, projectDir, originalManifest)
	project, err := LoadContext(projectDir)
	if err != nil {
		t.Fatalf("LoadContext() error = %v", err)
	}

	updatedManifest := originalManifest
	updatedManifest.Project.Name = "updated-sample"
	client := &captureActivationClient{}
	ui := &mutatingConfirmationUI{
		fakeSetupUI: &fakeSetupUI{confirms: []bool{true}},
		beforeConfirm: func() error {
			return writeSerializedManifestError(projectDir, updatedManifest)
		},
	}

	if err := RunActivate(context.Background(), project, client, "20261212T210000Z-abcdef12", ui); err != nil {
		t.Fatalf("RunActivate() error = %v", err)
	}
	if client.activationCalls != 1 {
		t.Fatalf("activation calls = %d, want 1", client.activationCalls)
	}
	if got := client.activatedProject.Manifest.Project.Name; got != updatedManifest.Project.Name {
		t.Fatalf("activated manifest project name = %q, want %q", got, updatedManifest.Project.Name)
	}
}

func TestRunActivateFailsClosedWhenManifestBecomesInvalid(t *testing.T) {
	projectDir := t.TempDir()
	writeSerializedManifest(t, projectDir, validManifest())
	project, err := LoadContext(projectDir)
	if err != nil {
		t.Fatalf("LoadContext() error = %v", err)
	}

	client := &captureActivationClient{}
	ui := &mutatingConfirmationUI{
		fakeSetupUI: &fakeSetupUI{confirms: []bool{true}},
		beforeConfirm: func() error {
			return os.WriteFile(filepath.Join(projectDir, ManifestFileName), []byte("ops: [invalid"), 0o600)
		},
	}

	if err := RunActivate(context.Background(), project, client, "20261212T210000Z-abcdef12", ui); err == nil {
		t.Fatal("RunActivate() succeeded with an invalid current manifest")
	}
	if client.activationCalls != 0 {
		t.Fatalf("activation calls = %d, want 0", client.activationCalls)
	}
}

type captureActivationClient struct {
	activatedProject ProjectContext
	activationCalls  int
}

func (*captureActivationClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (*captureActivationClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	return "", nil
}

func (*captureActivationClient) UploadRelease(context.Context, ProjectContext, string) error {
	return nil
}

func (client *captureActivationClient) ActivateRelease(_ context.Context, project ProjectContext, _ string) error {
	client.activatedProject = project
	client.activationCalls++
	return nil
}

type mutatingConfirmationUI struct {
	*fakeSetupUI
	beforeConfirm func() error
}

func (ui *mutatingConfirmationUI) Confirm(message string) (bool, error) {
	if ui.beforeConfirm != nil {
		if err := ui.beforeConfirm(); err != nil {
			return false, err
		}
	}
	return ui.fakeSetupUI.Confirm(message)
}

func writeSerializedManifest(t *testing.T, projectDir string, manifest Manifest) {
	t.Helper()
	if err := writeSerializedManifestError(projectDir, manifest); err != nil {
		t.Fatal(err)
	}
}

func writeSerializedManifestError(projectDir string, manifest Manifest) error {
	data, err := yaml.Marshal(manifest)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(projectDir, ManifestFileName), data, 0o600)
}
