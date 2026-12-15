package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/nexssp/ops/project"
)

func TestRunVPSScaffoldWritesProjectSpecificManifest(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "my-web-app")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyConfig := []byte("nexss: programmer\n")
	if err := os.WriteFile(filepath.Join(projectDir, "_nexss.yml"), legacyConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &vpsScaffoldTestUI{
		prompts: []string{
			"staging",
			"dist",
			`[{"run":["bun","run","build"],"dir":"ui"}]`,
			"build",
			"/health/ready",
			"12",
		},
		selections: []int{2, 2},
		confirmed:  true,
	}

	if err := runVPSScaffold(projectDir, ui); err != nil {
		t.Fatalf("run VPS scaffold: %v", err)
	}
	manifest, err := project.Load(projectDir)
	if err != nil {
		t.Fatalf("load generated manifest: %v", err)
	}
	if manifest.Project.Name != "my-web-app" {
		t.Errorf("project name = %q, want my-web-app", manifest.Project.Name)
	}
	if manifest.OPS.Adapter != "vps" || manifest.OPS.Deployment == nil {
		t.Fatalf("generated OPS metadata = %#v, want VPS deployment", manifest.OPS)
	}
	deployment := manifest.OPS.Deployment
	if deployment.Profile != "staging" || deployment.RootTemplate != project.DefaultVPSRootTemplate {
		t.Errorf("profile/root template = %q/%q", deployment.Profile, deployment.RootTemplate)
	}
	if deployment.Artifact.Path != "dist" {
		t.Errorf("artifact path = %q, want dist", deployment.Artifact.Path)
	}
	if len(deployment.Build) != 1 || strings.Join(deployment.Build[0].Run, " ") != "bun run build" || deployment.Build[0].Dir != "ui" {
		t.Errorf("build steps = %#v, want one bun build command in ui", deployment.Build)
	}
	if deployment.Runtime.Kind != "static" || deployment.Runtime.PublicDirectory != "build" {
		t.Errorf("runtime = %#v, want static serving build", deployment.Runtime)
	}
	if deployment.Health.Kind != "readiness" || deployment.Health.Path != "/health/ready" || deployment.Health.TimeoutSeconds != 12 {
		t.Errorf("health check = %#v, want readiness /health/ready with 12s timeout", deployment.Health)
	}
	if got, err := os.ReadFile(filepath.Join(projectDir, "_nexss.yml")); err != nil || string(got) != string(legacyConfig) {
		t.Errorf("_nexss.yml changed: content=%q, err=%v", got, err)
	}
	entries, err := os.ReadDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("scaffold created %d directory entries, want only nexss.ops.yml alongside _nexss.yml", len(entries))
	}
	if len(ui.prompts) != 0 || len(ui.selections) != 0 || !ui.confirmCalled {
		t.Errorf("not all project-specific prompts were used: prompts=%d selections=%d confirmed=%v", len(ui.prompts), len(ui.selections), ui.confirmCalled)
	}
}

func TestRunVPSScaffoldMergesMissingFieldsAndPreservesExistingYAML(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "existing-app")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(projectDir, project.ManifestFileName)
	original := []byte(`# retain this file comment
vendor_extension:
  keep: true
project:
  name: existing-api
  secret_namespace: shared-auth
ops:
  version: 1
  adapter: vps
  setup:
    settings:
      - id: API_TOKEN
        label: API token
        type: string
        required: true
        secret: true
  deployment:
    version: 1
    driver: vps
    profile: staging # retain this profile
    artifact:
      path: release
      exclude: [node_modules]
    runtime:
      kind: systemd
      systemd_scope: user
    health:
      kind: readiness
    future_extension:
      owner: project
`)
	if err := os.WriteFile(manifestPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &vpsScaffoldTestUI{
		prompts:   []string{"", "/health/ready", "17"},
		confirmed: true,
	}

	if err := runVPSScaffold(projectDir, ui); err != nil {
		t.Fatalf("merge VPS scaffold: %v", err)
	}
	if !reflect.DeepEqual(ui.promptLabels, []string{"Build steps", "Health endpoint path", "Health-check timeout in seconds"}) {
		t.Errorf("prompted for %v; want only missing VPS fields", ui.promptLabels)
	}
	if !ui.confirmCalled {
		t.Fatal("merge confirmation was not shown")
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, preserved := range []string{
		"# retain this file comment",
		"# retain this profile",
		"vendor_extension:",
		"keep: true",
		"secret_namespace: shared-auth",
		"future_extension:",
		"owner: project",
		"systemd_scope: user",
		"path: release",
		"profile: staging",
	} {
		if !strings.Contains(text, preserved) {
			t.Errorf("merged manifest lost %q:\n%s", preserved, text)
		}
	}
	if !strings.Contains(text, "root_template: "+project.DefaultVPSRootTemplate) {
		t.Errorf("default root template was not added:\n%s", text)
	}
	if strings.Contains(text, "build:") {
		t.Errorf("blank optional build prompt unexpectedly added build configuration:\n%s", text)
	}

	var merged project.Manifest
	if err := yaml.Unmarshal(data, &merged); err != nil {
		t.Fatalf("decode merged known fields: %v", err)
	}
	if err := project.Validate(merged); err != nil {
		t.Fatalf("validate merged manifest fields: %v", err)
	}
	if merged.Project.Name != "existing-api" || merged.Project.SecretNamespace != "shared-auth" {
		t.Errorf("existing project metadata changed: %#v", merged.Project)
	}
	if len(merged.OPS.Setup.Settings) != 1 || merged.OPS.Setup.Settings[0].ID != "API_TOKEN" || !merged.OPS.Setup.Settings[0].Secret {
		t.Errorf("existing setup settings changed: %#v", merged.OPS.Setup.Settings)
	}
	deployment := merged.OPS.Deployment
	if deployment.Profile != "staging" || deployment.Artifact.Path != "release" || deployment.Runtime.SystemdScope != "user" {
		t.Errorf("existing deployment values changed: %#v", deployment)
	}
	if deployment.Health.Kind != "readiness" || deployment.Health.Path != "/health/ready" || deployment.Health.TimeoutSeconds != 17 {
		t.Errorf("missing health fields were not merged: %#v", deployment.Health)
	}
	if deployment.RootTemplate != project.DefaultVPSRootTemplate {
		t.Errorf("root template = %q, want default", deployment.RootTemplate)
	}
	info, err := os.Stat(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0o600 {
		t.Errorf("manifest permissions = %04o, want 0600", got)
	}
}

func TestRunVPSScaffoldCompleteManifestIsUnchanged(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "complete-app")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(projectDir, project.ManifestFileName)
	original := []byte(`project:
  name: already-configured
ops:
  version: 1
  adapter: vps
  deployment:
    version: 1
    driver: vps
    profile: production
    root_template: /srv/apps/{project}
    artifact:
      path: dist
      exclude: [node_modules]
    build:
      - run: [bun, run, build]
        dir: ui
    runtime:
      kind: systemd
      systemd_scope: user
      environment_file_link: .env
    health:
      kind: readiness
      path: /health/ready
      run_from: target
      timeout_seconds: 20
`)
	if err := os.WriteFile(manifestPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &vpsScaffoldTestUI{}

	if err := runVPSScaffold(projectDir, ui); err != nil {
		t.Fatalf("run VPS scaffold on complete manifest: %v", err)
	}
	if ui.confirmCalled || len(ui.prompts) != 0 || len(ui.selections) != 0 {
		t.Fatalf("complete manifest unexpectedly prompted or confirmed: %#v", ui)
	}
	if got, err := os.ReadFile(manifestPath); err != nil || string(got) != string(original) {
		t.Fatalf("complete manifest changed: content=%q, err=%v", got, err)
	}
}

func TestRunVPSScaffoldConflictingAdapterLeavesManifestUnchanged(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "other-adapter")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(projectDir, project.ManifestFileName)
	original := []byte("project:\n  name: existing-app\nops:\n  version: 1\n  adapter: sample-service\n")
	if err := os.WriteFile(manifestPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &vpsScaffoldTestUI{}

	err := runVPSScaffold(projectDir, ui)
	if err == nil || !strings.Contains(err.Error(), "will not replace") {
		t.Fatalf("run VPS scaffold error = %v, want adapter conflict", err)
	}
	if ui.confirmCalled || len(ui.prompts) != 0 {
		t.Fatal("scaffold prompted before reporting the adapter conflict")
	}
	if got, err := os.ReadFile(manifestPath); err != nil || string(got) != string(original) {
		t.Fatalf("conflicting manifest changed: content=%q, err=%v", got, err)
	}
}

func TestRunVPSScaffoldCancellationDoesNotWriteManifest(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "cancelled-app")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ui := &vpsScaffoldTestUI{
		prompts:    []string{"production", "release", "", "/health/live", "5"},
		selections: []int{1, 1},
		confirmed:  false,
	}

	if err := runVPSScaffold(projectDir, ui); err != nil {
		t.Fatalf("cancel VPS scaffold: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, project.ManifestFileName)); !os.IsNotExist(err) {
		t.Fatalf("manifest created after cancellation (stat error: %v)", err)
	}
}

func TestRunVPSScaffoldCancellationLeavesExistingManifestUnchanged(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "cancelled-existing-app")
	if err := os.Mkdir(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(projectDir, project.ManifestFileName)
	original := []byte("# keep existing setup\nproject:\n  name: existing-app\nops:\n  version: 1\n  adapter: vps\n")
	if err := os.WriteFile(manifestPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &vpsScaffoldTestUI{
		prompts:    []string{"production", "release", "", "/health/live", "5"},
		selections: []int{1, 1},
		confirmed:  false,
	}

	if err := runVPSScaffold(projectDir, ui); err != nil {
		t.Fatalf("cancel existing manifest merge: %v", err)
	}
	if !ui.confirmCalled {
		t.Fatal("merge confirmation was not shown")
	}
	if got, err := os.ReadFile(manifestPath); err != nil || string(got) != string(original) {
		t.Fatalf("existing manifest changed after cancellation: content=%q, err=%v", got, err)
	}
}

type vpsScaffoldTestUI struct {
	prompts       []string
	promptLabels  []string
	selections    []int
	confirmed     bool
	confirmCalled bool
}

func (*vpsScaffoldTestUI) Interactive() bool { return true }
func (*vpsScaffoldTestUI) Info(string)       {}
func (*vpsScaffoldTestUI) Success(string)    {}
func (*vpsScaffoldTestUI) Warn(string)       {}
func (*vpsScaffoldTestUI) Error(string)      {}

func (ui *vpsScaffoldTestUI) Select(string, []string) (int, error) {
	if len(ui.selections) == 0 {
		return 0, os.ErrClosed
	}
	choice := ui.selections[0]
	ui.selections = ui.selections[1:]
	return choice, nil
}

func (ui *vpsScaffoldTestUI) Prompt(setting project.Setting) (string, error) {
	ui.promptLabels = append(ui.promptLabels, setting.Label)
	if len(ui.prompts) == 0 {
		return "", os.ErrClosed
	}
	value := ui.prompts[0]
	ui.prompts = ui.prompts[1:]
	return value, nil
}

func (ui *vpsScaffoldTestUI) Confirm(string) (bool, error) {
	ui.confirmCalled = true
	return ui.confirmed, nil
}
