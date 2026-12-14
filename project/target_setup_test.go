package project

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPathsOnDifferentVolumes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows paths have volume names only on Windows")
	}
	if !pathsOnDifferentVolumes(`D:\Desktop\project`, `C:\Users\operator\AppData\Roaming\nexss\ops\targets.yml`) {
		t.Fatal("expected project and user config on different drives to be treated as separate volumes")
	}
	if pathsOnDifferentVolumes(`D:\Desktop\project`, `d:\private\targets.yml`) {
		t.Fatal("paths on the same drive should not be treated as different volumes")
	}
}

func TestRunTargetSetupUsesManifestRootTemplateAsDefault(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	manifest.OPS.Deployment.Environment = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Setup.Settings = nil
	project := testProjectContext(t, manifest)
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	ui := &fakeSetupUI{
		interactive: true,
		prompts:     []string{"vps.example.test", "nexss-boost", "", "", "", "", "https://boost.example.test"},
		confirms:    []bool{true},
	}

	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	profiles, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	got := profiles.Profiles["production"].Projects[project.Manifest.Project.Name].Root
	if want := "/home/nexss-boost/apps/project-example"; got != want {
		t.Fatalf("saved release root = %q, want %q", got, want)
	}
}

func TestEnsureTargetProfilesPathOutsideProject(t *testing.T) {
	temp := t.TempDir()
	projectDir := filepath.Join(temp, "repo")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	privateDir := filepath.Join(temp, "private")
	if err := os.MkdirAll(privateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("rejects path inside repository", func(t *testing.T) {
		path := filepath.Join(projectDir, "config", "targets.yml")
		if err := ensureTargetProfilesPathOutsideProject(path, projectDir); err == nil {
			t.Fatal("expected repository-local target profile to be rejected")
		}
	})

	t.Run("allows private path outside repository", func(t *testing.T) {
		path := filepath.Join(privateDir, "ops", "targets.yml")
		if err := ensureTargetProfilesPathOutsideProject(path, projectDir); err != nil {
			t.Fatalf("external target profile path was rejected: %v", err)
		}
	})

	t.Run("rejects symlinked parent into repository", func(t *testing.T) {
		alias := filepath.Join(privateDir, "repo-link")
		if err := os.Symlink(projectDir, alias); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		path := filepath.Join(alias, "targets.yml")
		if err := ensureTargetProfilesPathOutsideProject(path, projectDir); err == nil {
			t.Fatal("expected symlinked repository path to be rejected")
		}
	})

	t.Run("rejects existing file symlink into repository", func(t *testing.T) {
		target := filepath.Join(projectDir, "targets.yml")
		if err := os.WriteFile(target, []byte("version: 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(privateDir, "targets.yml")
		if err := os.Symlink(target, alias); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		if err := ensureTargetProfilesPathOutsideProject(alias, projectDir); err == nil {
			t.Fatal("expected file symlink into repository to be rejected")
		}
	})
}

func TestTargetSetupFieldStatus(t *testing.T) {
	tests := []struct {
		name  string
		field targetSetupStatusField
		want  string
	}{
		{name: "required missing", field: targetSetupStatusField{label: "SSH host", required: true}, want: "REQUIRED MISSING"},
		{name: "set", field: targetSetupStatusField{label: "SSH host", value: "vps.example", required: true}, want: "SET"},
		{name: "configured default", field: targetSetupStatusField{label: "Environment file mode", value: "0600", defaultValue: "0600"}, want: "DEFAULT"},
		{name: "available default", field: targetSetupStatusField{label: "SSH port", defaultValue: "22"}, want: "DEFAULT"},
		{name: "optional", field: targetSetupStatusField{label: "Known hosts file"}, want: "OPTIONAL"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := targetSetupFieldStatus(test.field); got != test.want {
				t.Fatalf("targetSetupFieldStatus() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTargetSetupChecklistCoversDeclaredTargetFieldsWithoutShowingValues(t *testing.T) {
	deployment := &DeploymentSpec{
		Runtime:        RuntimeSpec{Kind: "systemd", PublicDirectory: "public"},
		Environment:    []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}},
		PostgresBackup: &PostgresBackupSpec{},
		RedisACL:       &RedisACLSpec{RequireTLS: true},
		Observability:  OpenObserveSpec{Provider: "openobserve"},
	}
	project := ProjectContext{Manifest: Manifest{
		Project: ProjectMetadata{Name: "demo"},
		OPS:     OPSMetadata{Deployment: deployment},
	}}
	profile := VPSProfile{SSH: VPSSSHConfig{Host: "ssh.example", User: "deploy", Port: 22, IdentityFile: "/home/user/.ssh/id_ed25519"}}
	binding := VPSProjectTarget{Root: "/srv/demo", PublicRoot: "/srv/demo/public", EnvironmentFile: "/etc/demo.env", EnvironmentFileMode: "0640", EnvironmentFileGroup: "www-data"}
	fields := targetSetupChecklistFields(project, profile, binding, filepath.Join(t.TempDir(), "targets.yml"))
	statuses := make(map[string]string, len(fields))
	for _, field := range fields {
		statuses[field.label] = targetSetupFieldStatus(field)
	}
	for label, want := range map[string]string{
		"SSH host":            "SET",
		"SSH port":            "DEFAULT",
		"Remote release root": "SET",
		"Remote backup root":  "REQUIRED MISSING",
		"Local PostgreSQL backup download directory": "DEFAULT",
		"Systemd service":                   "REQUIRED MISSING",
		"External public root":              "SET",
		"Environment file":                  "SET",
		"Environment file mode":             "SET",
		"Environment file group":            "SET",
		"Health-check base URL":             "REQUIRED MISSING",
		"Redis host":                        "REQUIRED MISSING",
		"Use Redis TLS":                     "DEFAULT",
		"Redis database number":             "DEFAULT",
		"OpenObserve OTLP endpoint":         "OPTIONAL",
		"OpenObserve auth secret reference": "OPTIONAL",
	} {
		if got := statuses[label]; got != want {
			t.Errorf("status for %q = %q, want %q", label, got, want)
		}
	}

	ui := &fakeSetupUI{}
	showTargetSetupChecklist(ui, fields)
	messages := strings.Join(ui.messages, "\n")
	for _, privateValue := range []string{"ssh.example", "deploy", "/home/user/.ssh/id_ed25519", "/srv/demo", "/etc/demo.env", "www-data"} {
		if strings.Contains(messages, privateValue) {
			t.Errorf("checklist exposed configured value %q", privateValue)
		}
	}
	if !strings.Contains(messages, "[REQUIRED MISSING] SSH host") && !strings.Contains(messages, "[SET] SSH host") {
		t.Fatal("checklist omitted the SSH host status")
	}
}

func TestTerminalUIFieldStatusUsesDistinctColors(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "terminal-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	ui := &TerminalUI{output: output, color: true}
	for _, status := range []string{"REQUIRED MISSING", "SET", "DEFAULT", "OPTIONAL"} {
		ui.fieldStatus(status, "Field")
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"\x1b[31m[REQUIRED MISSING] Field\x1b[0m",
		"\x1b[32m[SET] Field\x1b[0m",
		"\x1b[33m[DEFAULT] Field\x1b[0m",
		"\x1b[90m[OPTIONAL] Field\x1b[0m",
	} {
		if !strings.Contains(string(contents), expected) {
			t.Errorf("colored status output missing %q: %q", expected, contents)
		}
	}
}
