package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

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
