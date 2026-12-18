package project

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
	manifest.OPS.Deployment.Health.BaseURL = "https://service.example.test"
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
		selects:     []int{1},
		prompts:     []string{"vps.example.test", "deploy", "", "", "", ""},
	}

	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	profiles, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	got := profiles.Profiles["production"].Projects[project.Manifest.Project.Name].Root
	if want := "/home/deploy/apps/project-example"; got != want {
		t.Fatalf("saved release root = %q, want %q", got, want)
	}
}

func TestRunTargetSetupUsesManifestTargetPathAndHealthDefaults(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/{project}/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static", PublicDirectory: "public"}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}}
	manifest.OPS.Deployment.Health.BaseURL = "https://service.example.test"
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Setup.Settings = []Setting{{ID: "APP_ENV", Label: "App environment", Type: SettingString}}
	project := testProjectContext(t, manifest)
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1},
		prompts:     []string{"vps.example.test", "deploy", "", "", "", "", "", ""},
	}

	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	profiles, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	binding := profiles.Profiles["production"].Projects[project.Manifest.Project.Name]
	for label, values := range map[string][2]string{
		"release root":     {binding.Root, "/home/deploy/apps/project-example"},
		"public root":      {binding.PublicRoot, "/home/deploy/htdocs/project-example/public"},
		"environment file": {binding.EnvironmentFile, "/home/deploy/apps/project-example/shared/.env"},
		"health URL":       {binding.HealthBaseURL, "https://service.example.test"},
	} {
		if values[0] != values[1] {
			t.Errorf("%s = %q, want %q", label, values[0], values[1])
		}
	}
	if binding.EnvironmentFileMode != "0600" {
		t.Fatalf("environment file mode = %q, want default 0600", binding.EnvironmentFileMode)
	}
	summary := strings.Join(ui.messages, "\n")
	if !strings.Contains(summary, "host vps.example.test, user deploy, port 22") || !strings.Contains(summary, "display only") || !strings.Contains(summary, "/home/deploy/apps/project-example") {
		t.Fatalf("summary did not show the resolved SSH destination and release root: %s", summary)
	}
}

func TestRunTargetSetupEditsSelectedProfileAndDefaultsPostgresBackupRoot(t *testing.T) {
	manifest := minimalTargetSetupManifest()
	manifest.OPS.Deployment.PostgresBackup = &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "DATABASE_URL", Setting: "DATABASE_URL"}}
	manifest.OPS.Setup.Settings = []Setting{{ID: "DATABASE_URL", Label: "Database URL", Type: SettingString, Required: true, Secret: true}}
	project := testProjectContext(t, manifest)
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	profileName := project.Manifest.OPS.Deployment.Profile
	ssh := VPSSSHConfig{
		Host: "vps1.nexss", User: "deploy", Port: 22,
		HostAlias: "vps1.nexss", ConfigSHA256: strings.Repeat("a", 64),
	}
	config := TargetProfilesFile{
		Version:        TargetProfilesVersion,
		ActiveProfiles: map[string]string{project.Manifest.Project.Name: profileName},
		Profiles: map[string]VPSProfile{
			profileName: {
				SSH:      ssh,
				Projects: map[string]VPSProjectTarget{project.Manifest.Project.Name: {Root: "/home/deploy/apps/project-example", HealthBaseURL: "https://project-example.example.test"}},
			},
		},
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{1, 1, 1}, prompts: []string{"/srv/custom/project-example", "", "", "", "", "", ""}}
	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	updatedProfile := updated.Profiles[profileName]
	if !reflect.DeepEqual(updatedProfile.SSH, ssh) {
		t.Fatalf("saved SSH target changed without --edit-ssh: %+v", updatedProfile.SSH)
	}
	binding := updatedProfile.Projects[project.Manifest.Project.Name]
	if got, want := binding.BackupRoot, "/home/deploy/backups/postgres"; got != want {
		t.Fatalf("backup root = %q, want %q", got, want)
	}
	if updated.ActiveProfiles[project.Manifest.Project.Name] != profileName {
		t.Fatalf("active profile = %q, want %q", updated.ActiveProfiles[project.Manifest.Project.Name], profileName)
	}
	menus := strings.Join(ui.menus, "\n")
	if !strings.Contains(menus, "Choose a private target profile") || !strings.Contains(menus, "Keep current SSH target: SSH alias vps1.nexss") || !strings.Contains(menus, "display only") {
		t.Fatalf("target setup did not offer profile selection and current SSH confirmation: %s", menus)
	}
	for _, setting := range ui.promptSettings {
		if strings.HasPrefix(setting.Label, "SSH ") {
			t.Fatalf("keeping the current SSH target unexpectedly prompted for %q", setting.Label)
		}
	}
}

func TestRunTargetSetupAppliesDefaultsBeforeEditingExistingBinding(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/{project}/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static", PublicDirectory: "public"}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}}
	manifest.OPS.Deployment.Health.BaseURL = "https://service.example.test"
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Setup.Settings = []Setting{{ID: "APP_ENV", Label: "App environment", Type: SettingString}}
	project := testProjectContext(t, manifest)
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	profileName := project.Manifest.OPS.Deployment.Profile
	config := TargetProfilesFile{
		Version:        TargetProfilesVersion,
		ActiveProfiles: map[string]string{project.Manifest.Project.Name: profileName},
		Profiles: map[string]VPSProfile{
			profileName: {
				SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
				Projects: map[string]VPSProjectTarget{
					project.Manifest.Project.Name: {Root: "/home/deploy/apps/project-example", HealthBaseURL: "https://service.example.test"},
				},
			},
		},
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	prompts := make([]string, 10)
	ui := &fakeSetupUI{interactive: true, selects: []int{1, 1, 1}, prompts: prompts}
	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	binding := updated.Profiles[profileName].Projects[project.Manifest.Project.Name]
	for label, values := range map[string][2]string{
		"public root":      {binding.PublicRoot, "/home/deploy/htdocs/project-example/public"},
		"environment file": {binding.EnvironmentFile, "/home/deploy/apps/project-example/shared/.env"},
		"environment mode": {binding.EnvironmentFileMode, "0600"},
	} {
		if values[0] != values[1] {
			t.Errorf("%s = %q, want %q", label, values[0], values[1])
		}
	}
}

func TestRunTargetSetupStoresResolvedSystemdServiceInSelectedProfile(t *testing.T) {
	for _, test := range []struct {
		name           string
		serviceName    string
		initialService string
		wantService    string
	}{
		{name: "default service", wantService: "project-example.service"},
		{name: "manifest service name", serviceName: "worker.service", wantService: "worker.service"},
		{name: "manifest service name replaces stale binding", serviceName: "worker.service", initialService: "old-worker.service", wantService: "worker.service"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := deploymentTestManifest()
			manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "systemd", ServiceName: test.serviceName}
			manifest.OPS.Deployment.Health.BaseURL = "https://project-example.example.test"
			manifest.OPS.Deployment.Environment = nil
			manifest.OPS.Deployment.RedisACL = nil
			manifest.OPS.Deployment.Observability = OpenObserveSpec{}
			manifest.OPS.Deployment.Hooks.Backup = nil
			project := testProjectContext(t, manifest)
			profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
			config := TargetProfilesFile{
				Version: TargetProfilesVersion,
				Profiles: map[string]VPSProfile{
					"production": {
						SSH:      VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
						Projects: map[string]VPSProjectTarget{project.Manifest.Project.Name: {Root: "/srv/shared-target", HealthBaseURL: "https://project-example.example.test", Service: test.initialService}},
					},
				},
			}
			if err := SaveTargetProfiles(profilesPath, config); err != nil {
				t.Fatalf("SaveTargetProfiles() error = %v", err)
			}
			ui := &fakeSetupUI{interactive: true, selects: []int{1, 1, 1}, prompts: []string{"", "", "", "", ""}}
			if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
				t.Fatalf("RunTargetSetup() error = %v", err)
			}
			updated, err := LoadTargetProfiles(profilesPath)
			if err != nil {
				t.Fatalf("LoadTargetProfiles() error = %v", err)
			}
			profile := updated.Profiles["production"]
			if profile.SSH.Host != "vps.example.test" || profile.SSH.User != "deploy" {
				t.Fatalf("SSH target changed without an edit: %+v", profile.SSH)
			}
			if got := profile.Projects[project.Manifest.Project.Name].Service; got != test.wantService {
				t.Fatalf("saved service = %q, want %q", got, test.wantService)
			}
			if got := profile.Projects[project.Manifest.Project.Name].Root; got != "/srv/shared-target" {
				t.Fatalf("saved release root = %q, want the configured default", got)
			}
			if updated.ActiveProfiles[project.Manifest.Project.Name] != "production" {
				t.Fatalf("active profile = %q, want production", updated.ActiveProfiles[project.Manifest.Project.Name])
			}
		})
	}
}

func TestRunTargetSetupEditsSelectedProfileWithGenericChoices(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.Project.Name = "sample-app"
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/{project}/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "systemd", PublicDirectory: "public"}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}}
	manifest.OPS.Deployment.PostgresBackup = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "openobserve", AuthSecretSetting: "OTEL_AUTH", BestEffort: true}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.Health.BaseURL = "https://service.example.test"
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "APP_ENV", Label: "App environment", Type: SettingString},
		{ID: "OTEL_AUTH", Label: "OpenObserve auth header", Type: SettingString, Secret: true},
	}
	target := testProjectContext(t, manifest)
	profile := VPSProfile{
		SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{
			manifest.Project.Name: {
				Root: "/srv/apps/old-app", PublicRoot: "/srv/www/old-app",
				Service: "old-app.service", EnvironmentFile: "/etc/old-app.env",
				EnvironmentFileMode: "0600", HealthBaseURL: "https://old.example.test",
			},
		},
		OpenObserve: &OpenObserveTarget{Endpoint: "https://observe.example.test/api/default", AuthSecretRef: "OTEL_AUTH"},
	}
	profilesPath, profileName := saveTargetSetupProfile(t, target, profile)
	inspector := &fakeTargetRemoteInspector{}
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1, 1, 1},
		prompts:     []string{"/srv/apps/sample-app", "/srv/www/sample-app", "worker.service", "/etc/sample-app.env", "0640", "www-data", "https://service.example.test", ""},
	}

	if err := RunTargetSetupWithOptions(context.Background(), target, profilesPath, TargetSetupOptions{ChooseProfile: true, remoteInspector: inspector}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	updatedProfile := updated.Profiles[profileName]
	binding := updatedProfile.Projects[manifest.Project.Name]
	for label, values := range map[string][2]string{
		"release root":      {binding.Root, "/srv/apps/sample-app"},
		"public root":       {binding.PublicRoot, "/srv/www/sample-app"},
		"systemd service":   {binding.Service, "worker.service"},
		"environment file":  {binding.EnvironmentFile, "/etc/sample-app.env"},
		"environment mode":  {binding.EnvironmentFileMode, "0640"},
		"environment group": {binding.EnvironmentFileGroup, "www-data"},
		"health URL":        {binding.HealthBaseURL, "https://service.example.test"},
	} {
		if values[0] != values[1] {
			t.Errorf("%s = %q, want %q", label, values[0], values[1])
		}
	}
	if updatedProfile.OpenObserve == nil || *updatedProfile.OpenObserve != *profile.OpenObserve {
		t.Fatalf("target-level OpenObserve settings changed: %+v", updatedProfile.OpenObserve)
	}
	chooserMenus := strings.Join(ui.menus, "\n")
	if !strings.Contains(chooserMenus, "production — host vps.example.test, user deploy, port 22") {
		t.Fatalf("profile chooser omitted the generic resolved target label: %s", chooserMenus)
	}
	if strings.Contains(chooserMenus, manifest.Project.Name) {
		t.Fatalf("profile chooser included application-specific detail: %s", chooserMenus)
	}
	wantPromptLabels := []string{"Remote release root", "External public root", "Systemd service", "Environment file", "Environment file mode", "Environment file group", "Health-check base URL", "OpenObserve OTLP endpoint"}
	if len(ui.promptSettings) != len(wantPromptLabels) {
		t.Fatalf("target prompt count = %d, want %d (%+v)", len(ui.promptSettings), len(wantPromptLabels), ui.promptSettings)
	}
	for index, want := range wantPromptLabels {
		if got := ui.promptSettings[index].Label; got != want {
			t.Errorf("target prompt %d label = %q, want %q", index, got, want)
		}
	}
}

func TestRunTargetSetupReturnToEditingReopensPathEditor(t *testing.T) {
	target := testProjectContext(t, minimalTargetSetupManifest())
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{target.Manifest.Project.Name: {Root: "/srv/old-target", HealthBaseURL: "https://project-example.example.test"}},
	}
	profilesPath, profileName := saveTargetSetupProfile(t, target, profile)
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1, 1, 2, 1, 1},
		prompts:     []string{"/srv/apps/project-example", "", "", "", "", "", "", ""},
	}

	if err := RunTargetSetupWithOptions(context.Background(), target, profilesPath, TargetSetupOptions{ChooseProfile: true, remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if got := updated.Profiles[profileName].Projects[target.Manifest.Project.Name].Root; got != "/srv/apps/project-example" {
		t.Fatalf("saved release root = %q, want edited root", got)
	}
	rootPrompts := 0
	for _, setting := range ui.promptSettings {
		if setting.Label == "Remote release root" {
			rootPrompts++
		}
	}
	if rootPrompts != 2 {
		t.Fatalf("remote release root prompt count = %d, want 2 after Return to editing", rootPrompts)
	}
	if got := strings.Count(strings.Join(ui.menus, "\n"), "Save target profile\nReturn to editing"); got != 2 {
		t.Fatalf("save review count = %d, want initial and reopened review", got)
	}
}

func TestRunTargetSetupBackFromSaveDoesNotWriteProfileChanges(t *testing.T) {
	target := testProjectContext(t, minimalTargetSetupManifest())
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{target.Manifest.Project.Name: {Root: "/srv/old-target", HealthBaseURL: "https://project-example.example.test"}},
	}
	profilesPath, profileName := saveTargetSetupProfile(t, target, profile)
	before, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatalf("ReadFile(before) error = %v", err)
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{1, 1, 0}, prompts: []string{"", "", "", ""}}

	if err := RunTargetSetupWithOptions(context.Background(), target, profilesPath, TargetSetupOptions{remoteInspector: &fakeTargetRemoteInspector{}}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}
	after, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatalf("ReadFile(after) error = %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("backing out of save confirmation changed target profile file\nbefore:\n%s\nafter:\n%s", before, after)
	}
	loaded, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if got := loaded.Profiles[profileName].Projects[target.Manifest.Project.Name].Root; got != "/srv/old-target" {
		t.Fatalf("backing out changed the saved release root to %q", got)
	}
}

func minimalTargetSetupManifest() Manifest {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	manifest.OPS.Deployment.Environment = nil
	manifest.OPS.Deployment.PostgresBackup = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.Health.BaseURL = "https://project-example.example.test"
	manifest.OPS.Setup.Settings = nil
	return manifest
}

func saveTargetSetupProfile(t *testing.T, project ProjectContext, profile VPSProfile) (string, string) {
	t.Helper()
	profileName := project.Manifest.OPS.Deployment.Profile
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	config := TargetProfilesFile{
		Version:  TargetProfilesVersion,
		Profiles: map[string]VPSProfile{profileName: profile},
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	return profilesPath, profileName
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

func TestDefaultRemotePostgresBackupRootRequiresNormalizedAbsoluteRoot(t *testing.T) {
	for _, test := range []struct {
		root string
		want string
	}{
		{root: "/home/deploy/apps/sample-app", want: "/home/deploy/backups/postgres"},
		{root: "relative/project"},
		{root: "/srv/apps/../project-example"},
		{root: "/srv/apps/project-example\n"},
	} {
		if got := defaultRemotePostgresBackupRoot(test.root); got != test.want {
			t.Errorf("defaultRemotePostgresBackupRoot(%q) = %q, want %q", test.root, got, test.want)
		}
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
		"Remote backup root":  "DEFAULT",
		"Local PostgreSQL backup download directory": "DEFAULT",
		"Systemd service":                   "DEFAULT",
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
	for _, visibleValue := range []string{"ssh.example", "deploy", "/srv/demo", "/etc/demo.env", "www-data"} {
		if !strings.Contains(messages, visibleValue) {
			t.Errorf("checklist hid configured value %q from operator review: %s", visibleValue, messages)
		}
	}
	if !strings.Contains(messages, "[REQUIRED MISSING] SSH host") && !strings.Contains(messages, "[SET] SSH host") {
		t.Fatal("checklist omitted the SSH host status")
	}
	if !strings.Contains(messages, "example: https://your-site.example") {
		t.Fatalf("checklist omitted the health URL example: %s", messages)
	}
	if !strings.Contains(messages, "[DEFAULT] Remote backup root") || !strings.Contains(messages, "/home/deploy/backups/postgres") {
		t.Fatalf("checklist did not show the safe user-aware backup-root suggestion: %s", messages)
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
		"\x1b[91m[REQUIRED MISSING] Field\x1b[0m",
		"\x1b[32m[SET] Field\x1b[0m",
		"\x1b[33m[DEFAULT] Field\x1b[0m",
		"[OPTIONAL] Field\n",
	} {
		if !strings.Contains(string(contents), expected) {
			t.Errorf("colored status output missing %q: %q", expected, contents)
		}
	}
}

func TestTerminalUISelectColorsProfileReadinessStatuses(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "selector-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	ui := &TerminalUI{
		reader:      bufio.NewReader(strings.NewReader("1\n")),
		output:      output,
		interactive: true,
		color:       true,
	}
	choice, err := ui.Select("Choose a target profile", []string{
		"[READY] production — host vps.example.test, user deploy, port 22",
		"[REQUIRED MISSING] staging — Remote release root. Select to configure.",
		"[INVALID] backup root is unsafe. Select to repair.",
		"[DEFAULT] SSH port 22 (editable)",
	})
	if err != nil || choice != 1 {
		t.Fatalf("Select() = %d, error %v; want first profile", choice, err)
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"\x1b[32m  1) [READY] production",
		"\x1b[91m  2) [REQUIRED MISSING] staging",
		"\x1b[91m  3) [INVALID] backup root",
		"\x1b[33m  4) [DEFAULT] SSH port 22",
	} {
		if !strings.Contains(string(contents), expected) {
			t.Errorf("colored selector output missing %q: %q", expected, contents)
		}
	}
}

func postgresTargetSetupManifest() Manifest {
	manifest := deploymentTestManifest()
	manifest.Project = ProjectMetadata{Name: "sample-app"}
	manifest.OPS.Deployment.Profile = "production"
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/sample-app"
	manifest.OPS.Deployment.PublicRootTemplate = ""
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/sample-app/shared/sample-app.env"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{
		Kind:                "systemd",
		ServiceName:         "sample-app.service",
		SystemdScope:        "user",
		EnvironmentFileLink: ".env",
	}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "DATABASE_URL", Setting: "DATABASE_URL"}}
	manifest.OPS.Deployment.PostgresBackup = &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL", ServerMajor: 18}
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.Health = HealthCheckSpec{
		Kind:           "readiness",
		Path:           "/readyz",
		BaseURL:        "http://127.0.0.1:9090",
		RunFrom:        "target",
		TimeoutSeconds: 10,
	}
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "DATABASE_URL", Label: "Database URL", Type: SettingString, Required: true, Secret: true},
	}
	return manifest
}

func publicBackupTargetSetupManifest() Manifest {
	manifest := deploymentTestManifest()
	manifest.Project = ProjectMetadata{Name: "sample-app"}
	manifest.OPS.Deployment.Profile = "production"
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = ""
	manifest.OPS.Deployment.Runtime = RuntimeSpec{
		Kind:            "static",
		PublicDirectory: "public",
	}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "DATABASE_URL", Setting: "DATABASE_URL"}}
	manifest.OPS.Deployment.PostgresBackup = &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"}
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.Health = HealthCheckSpec{
		Kind:           "readiness",
		Path:           "/",
		BaseURL:        "https://service.example.test",
		TimeoutSeconds: 10,
	}
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "DATABASE_URL", Label: "Database URL", Type: SettingString, Required: true, Secret: true},
	}
	return manifest
}

func TestRunTargetSetupCreatesProfileRejectsPublicBackupAndApprovesFolders(t *testing.T) {
	target := testProjectContext(t, postgresTargetSetupManifest())
	targetKey := target.Manifest.Project.Name
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	existing := TargetProfilesFile{
		Version:        TargetProfilesVersion,
		ActiveProfiles: map[string]string{targetKey: "production"},
		Profiles: map[string]VPSProfile{
			"production": {
				SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
				Projects: map[string]VPSProjectTarget{
					targetKey: {Root: "/home/deploy/apps/sample-app", BackupRoot: "/home/deploy/backups/postgres", EnvironmentFile: "/home/deploy/apps/sample-app/shared/sample-app.env", EnvironmentFileMode: "0600", Service: "sample-app.service", HealthBaseURL: "http://127.0.0.1:9090"},
				},
			},
		},
	}
	if err := SaveTargetProfiles(profilesPath, existing); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}

	inspector := &fakeTargetRemoteInspector{
		accountSnapshot: targetRemoteAccountSnapshot{Reachable: true, RemoteUser: "deploy", HomeDir: "/home/deploy", HomeFolders: []string{"htdocs"}},
		checkReport: targetRemoteCheckReport{
			Reachable: true, RemoteUser: "deploy", HomeDir: "/home/deploy", ServiceChecked: true, ServiceFound: true, ServiceName: "sample-app.service",
			PathChecks: []remotePathCheck{
				{Label: "Remote release root", Path: "/home/deploy/apps/sample-app", Kind: remotePathMissing, Writable: true, Creatable: true, CreateMode: "0750"},
				{Label: "Remote backup root", Path: "/home/deploy/backups/postgres", Kind: remotePathMissing, Writable: true, Creatable: true, CreateMode: "0700"},
				{Label: "Environment file folder", Path: "/home/deploy/apps/sample-app/shared", Kind: remotePathMissing, Writable: true, Creatable: true, CreateMode: "0700"},
				{Label: "Environment file", Path: "/home/deploy/apps/sample-app/shared/sample-app.env", Kind: remotePathMissing, ExpectFile: true},
			},
		},
	}
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{2, 2},
		prompts: []string{
			"staging", "vps.example.test", "deploy", "2222", "",
			"/home/deploy/htdocs/site.example.test", "", "", "", "", "", "",
		},
	}
	if err := RunTargetSetupWithOptions(context.Background(), target, profilesPath, TargetSetupOptions{remoteInspector: inspector}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}

	loaded, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if loaded.ActiveProfiles[targetKey] != "staging" {
		t.Fatalf("active profile = %q, want staging", loaded.ActiveProfiles[targetKey])
	}
	profile := loaded.Profiles["staging"]
	if profile.SSH.User != "deploy" || profile.SSH.Host != "vps.example.test" || profile.SSH.Port != 2222 {
		t.Fatalf("saved SSH config = %+v", profile.SSH)
	}
	binding := profile.Projects[targetKey]
	if binding.Root != "/home/deploy/apps/sample-app" {
		t.Fatalf("saved release root = %q", binding.Root)
	}
	if binding.BackupRoot != "/home/deploy/backups/postgres" {
		t.Fatalf("saved backup root = %q, want generic per-user backup path", binding.BackupRoot)
	}
	menus := strings.Join(ui.menus, "\n")
	if strings.Contains(menus, target.Manifest.Project.Name) {
		t.Fatalf("profile chooser included app-specific information: %s", menus)
	}
	messages := strings.Join(ui.messages, "\n")
	for _, want := range []string{
		"host vps.example.test, user deploy, port 2222", "public web directory", "same VPS, uses DATABASE_URL; no second database",
		"[OK] SSH connection (remote user deploy)", "[MISSING] Remote backup root: /home/deploy/backups/postgres",
		"Created remote folder /home/deploy/backups/postgres",
	} {
		if !strings.Contains(messages, want) {
			t.Errorf("wizard messages missing %q:\n%s", want, messages)
		}
	}
	if len(inspector.createdDirs) != 1 || len(inspector.createdDirs[0]) != 3 {
		t.Fatalf("expected one explicitly approved directory creation with 3 folders, got %+v", inspector.createdDirs)
	}
	for _, created := range inspector.createdDirs[0] {
		if strings.Contains(created.Path, "htdocs") {
			t.Fatalf("directory creation included a public web path: %+v", created)
		}
	}
}

func TestRunTargetSetupReconcilesDifferentUserAndUnsafePublicBackup(t *testing.T) {
	target := testProjectContext(t, postgresTargetSetupManifest())
	ui := &fakeSetupUI{interactive: true}
	suggestions, err := deriveTargetPathSuggestions(target, "deploy", "/home/deploy", filepath.Join(t.TempDir(), "targets.yml"))
	if err != nil {
		t.Fatalf("deriveTargetPathSuggestions() error = %v", err)
	}
	stale := VPSProjectTarget{
		Root:            "/home/other-user/apps/sample-app",
		BackupRoot:      "/home/deploy/htdocs/site.example.test",
		EnvironmentFile: "/home/other-user/apps/sample-app/shared/sample-app.env",
		PublicRoot:      "/home/deploy/htdocs/site.example.test",
	}
	reconciled := reconcileTargetBindingForSSHUser(ui, target, "deploy", "/home/deploy", stale, suggestions)
	if reconciled.Root != "/home/deploy/apps/sample-app" {
		t.Fatalf("reconciled root = %q", reconciled.Root)
	}
	if reconciled.BackupRoot != "/home/deploy/backups/postgres" {
		t.Fatalf("reconciled backup root = %q, want generic per-user backup path", reconciled.BackupRoot)
	}
	if reconciled.EnvironmentFile != "/home/deploy/apps/sample-app/shared/sample-app.env" {
		t.Fatalf("reconciled environment file = %q", reconciled.EnvironmentFile)
	}
	if reconciled.PublicRoot != "" {
		t.Fatalf("reconciled public root = %q, want empty", reconciled.PublicRoot)
	}
	warnings := strings.Join(ui.messages, "\n")
	if !strings.Contains(warnings, "/home/other-user") || !strings.Contains(warnings, "unsafe") {
		t.Fatalf("expected clear account mismatch and unsafe-backup warnings, got: %s", warnings)
	}
}

func TestRunTargetSetupSavesWithoutCreatingFolders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := testProjectContext(t, publicBackupTargetSetupManifest())
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")

	inspector := &fakeTargetRemoteInspector{
		accountSnapshot: targetRemoteAccountSnapshot{
			Reachable:   true,
			RemoteUser:  "deploy",
			HomeDir:     "/home/deploy",
			HomeFolders: []string{"apps", "htdocs"},
			AppFolders:  []string{"sample-app"},
		},
		checkReport: targetRemoteCheckReport{
			Reachable:  true,
			RemoteUser: "deploy",
			HomeDir:    "/home/deploy",
			PathChecks: []remotePathCheck{
				{Label: "Remote release root", Path: "/home/deploy/apps/sample-app", Kind: remotePathExistsDir, Writable: true, Creatable: true, CreateMode: "0750"},
				{Label: "Remote backup root", Path: "/home/deploy/backups/postgres", Kind: remotePathMissing, Writable: true, Creatable: true, CreateMode: "0700"},
				{Label: "External public root", Path: "/home/deploy/htdocs/public", Kind: remotePathExistsDir, Writable: true},
				{Label: "Environment file folder", Path: "/home/deploy/apps/sample-app/shared", Kind: remotePathMissing, Writable: true, Creatable: true, CreateMode: "0700"},
				{Label: "Environment file", Path: "/home/deploy/apps/sample-app/shared/.env", Kind: remotePathMissing, ExpectFile: true},
			},
		},
	}

	ui := &fakeSetupUI{
		interactive: true,
		// 1 = Save target profile (without creating remote folders).
		selects: []int{1},
		prompts: []string{
			"vps.example.test",                     // SSH host
			"deploy",                               // SSH user
			"",                                     // SSH port (default 22)
			"",                                     // Remote release root
			"",                                     // External public root (/home/deploy/htdocs/public)
			"/home/deploy/apps/sample-app/current", // Rejected overlapping current backup root
			"/home/deploy/htdocs/public/backups",   // Rejected public_root/htdocs overlap
			"",                                     // Accept safe suggestion /home/deploy/backups/postgres
			"",                                     // Local backup directory
			"",                                     // Environment file
			"",                                     // Environment file mode
			"",                                     // Health-check base URL
		},
	}

	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: inspector}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}
	if len(inspector.createdDirs) != 0 {
		t.Fatalf("save-without-creating unexpectedly created remote folders: %+v", inspector.createdDirs)
	}
	loaded, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	binding := loaded.Profiles["production"].Projects["sample-app"]
	if binding.Root != "/home/deploy/apps/sample-app" {
		t.Fatalf("release root = %q, want /home/deploy/apps/sample-app", binding.Root)
	}
	if binding.PublicRoot != "/home/deploy/htdocs/public" {
		t.Fatalf("public root = %q, want /home/deploy/htdocs/public", binding.PublicRoot)
	}
	if binding.BackupRoot != "/home/deploy/backups/postgres" {
		t.Fatalf("backup root = %q, want /home/deploy/backups/postgres", binding.BackupRoot)
	}
}

func TestRunTargetSetupShowsMismatchesAndUnreachableHostKeyGuidance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := testProjectContext(t, minimalTargetSetupManifest())
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")

	inspector := &fakeTargetRemoteInspector{
		accountSnapshot: targetRemoteAccountSnapshot{
			Reachable: false,
			Err:       &safeSSHCommandError{message: "SSH host key is missing from configured known_hosts", kind: sshFailureUnknownHostKey},
		},
		checkReport: targetRemoteCheckReport{
			Reachable: false,
			Err:       &safeSSHCommandError{message: "SSH host key is missing from configured known_hosts", kind: sshFailureUnknownHostKey},
		},
	}

	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1},
		prompts: []string{
			"vps.example.test",
			"other-user",
			"abc",  // Invalid port triggers inline re-prompt
			"2222", // Valid port
			"/home/deploy/apps/project-example",
			"",
		},
	}

	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{remoteInspector: inspector}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}
	messages := strings.Join(ui.messages, "\n")
	for _, want := range []string{
		"SSH port must be an integer between 1 and 65535",
		"host vps.example.test, user other-user, port 2222",
		"nexssops target trust-host-key",
		"Save the target profile first",
		"Read-only SSH account inspection did not complete.",
		"[MISMATCH] Remote release root (/home/deploy/apps/project-example): path is under /home/deploy, but selected SSH user is other-user",
	} {
		if !strings.Contains(messages, want) {
			t.Errorf("messages missing %q:\n%s", want, messages)
		}
	}
}

func TestRunTargetSetupRepairsUnsafeSavedBackupFolder(t *testing.T) {
	target := testProjectContext(t, postgresTargetSetupManifest())
	targetKey := target.Manifest.Project.Name
	profileName := "production"
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	unsafeRoot := "/home/deploy/htdocs/site.example.test"
	repairedRoot := "/home/deploy/backups/postgres"
	config := TargetProfilesFile{
		Version:        TargetProfilesVersion,
		ActiveProfiles: map[string]string{targetKey: profileName},
		Profiles: map[string]VPSProfile{
			profileName: {
				SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
				Projects: map[string]VPSProjectTarget{
					targetKey: {
						Root: "/home/deploy/apps/sample-app", BackupRoot: unsafeRoot,
						EnvironmentFile: "/home/deploy/apps/sample-app/shared/sample-app.env", EnvironmentFileMode: "0600",
						Service: "sample-app.service", HealthBaseURL: "http://127.0.0.1:9090",
					},
				},
			},
		},
	}
	if err := ValidateTargetProfiles(config); err == nil || !strings.Contains(err.Error(), "backup_root must not be inside a public web directory") {
		t.Fatalf("ValidateTargetProfiles(unsafe backup root) error = %v", err)
	}
	if err := SaveTargetProfiles(profilesPath, config); err == nil || !strings.Contains(err.Error(), "backup_root must not be inside a public web directory") {
		t.Fatalf("SaveTargetProfiles(unsafe backup root) error = %v, want strict rejection", err)
	}
	if err := os.MkdirAll(filepath.Dir(profilesPath), 0o700); err != nil {
		t.Fatal(err)
	}
	payload, err := yaml.Marshal(config)
	if err != nil {
		t.Fatalf("yaml.Marshal() error = %v", err)
	}
	if err := os.WriteFile(profilesPath, payload, 0o600); err != nil {
		t.Fatalf("write unsafe target profile: %v", err)
	}
	if _, err := LoadTargetProfiles(profilesPath); err == nil || !strings.Contains(err.Error(), "backup_root must not be inside a public web directory") {
		t.Fatalf("LoadTargetProfiles(unsafe backup root) error = %v, want strict rejection", err)
	}

	inspector := &fakeTargetRemoteInspector{
		accountSnapshot: targetRemoteAccountSnapshot{Reachable: true, RemoteUser: "deploy", HomeDir: "/home/deploy"},
		checkReport:     targetRemoteCheckReport{Reachable: false, Err: errors.New("remote path check unavailable in test")},
	}
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1, 1, 1},
		prompts:     []string{"", repairedRoot, "", "", "", "", ""},
	}
	if err := RunTargetSetupWithOptions(context.Background(), target, profilesPath, TargetSetupOptions{remoteInspector: inspector}, ui); err != nil {
		t.Fatalf("RunTargetSetupWithOptions() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles(repaired profile) error = %v", err)
	}
	if got := updated.Profiles[profileName].Projects[targetKey].BackupRoot; got != repairedRoot {
		t.Fatalf("saved backup_root = %q, want %q", got, repairedRoot)
	}
	messages := strings.Join(ui.messages, "\n")
	if !strings.Contains(messages, unsafeRoot) || !strings.Contains(messages, "public web directory") || !strings.Contains(messages, "unsafe") {
		t.Fatalf("target editor did not clearly explain the saved backup folder problem: %s", messages)
	}
}
