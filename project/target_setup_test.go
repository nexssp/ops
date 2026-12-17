package project

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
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
	manifest.OPS.Deployment.Health.BaseURL = "https://boost.example.test"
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
		prompts:     []string{"vps.example.test", "nexss-boost", "", "", "", ""},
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

func TestRunTargetSetupUsesManifestTargetPathAndHealthDefaults(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/{project}/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static", PublicDirectory: "public"}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}}
	manifest.OPS.Deployment.Health.BaseURL = "https://boost.example.test"
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Setup.Settings = []Setting{{ID: "APP_ENV", Label: "App environment", Type: SettingString}}
	project := testProjectContext(t, manifest)
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1},
		prompts:     []string{"vps.example.test", "deploy", "", "", "", "", ""},
	}

	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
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
		"health URL":       {binding.HealthBaseURL, "https://boost.example.test"},
	} {
		if values[0] != values[1] {
			t.Errorf("%s = %q, want %q", label, values[0], values[1])
		}
	}
	if binding.EnvironmentFileMode != "0600" {
		t.Fatalf("environment file mode = %q, want default 0600", binding.EnvironmentFileMode)
	}
	checklist := strings.Join(ui.messages, "\n")
	if !strings.Contains(checklist, "[DEFAULT] Remote release root") || !strings.Contains(checklist, "suggested: /home/deploy/apps/project-example") {
		t.Fatalf("checklist did not show the derived release-root default: %s", checklist)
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
		Host: "vps1.nexss", User: "nexss-boost", Port: 22,
		HostAlias: "vps1.nexss", ConfigSHA256: strings.Repeat("a", 64),
	}
	config := TargetProfilesFile{
		Version:        TargetProfilesVersion,
		ActiveProfiles: map[string]string{project.Manifest.Project.Name: profileName},
		Profiles: map[string]VPSProfile{
			profileName: {
				SSH:      ssh,
				Projects: map[string]VPSProjectTarget{project.Manifest.Project.Name: {Root: "/home/nexss-boost/apps/project-example", HealthBaseURL: "https://project-example.example.test"}},
			},
		},
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{1}, prompts: []string{"/srv/custom/project-example", "", "", "", "", "", ""}}
	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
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
	if got, want := binding.BackupRoot, "/srv/custom/project-example/backups/postgres"; got != want {
		t.Fatalf("backup root = %q, want %q", got, want)
	}
	if updated.ActiveProfiles[project.Manifest.Project.Name] != profileName {
		t.Fatalf("active profile = %q, want %q", updated.ActiveProfiles[project.Manifest.Project.Name], profileName)
	}
	menus := strings.Join(ui.menus, "\n")
	if strings.Contains(menus, "Choose a private target profile") || strings.Contains(menus, "Choose an SSH profile") {
		t.Fatalf("ordinary target edit unexpectedly asked to reselect a profile or SSH target: %s", menus)
	}
	for _, setting := range ui.promptSettings {
		if strings.HasPrefix(setting.Label, "SSH ") {
			t.Fatalf("ordinary target edit prompted for saved SSH setting %q", setting.Label)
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
	manifest.OPS.Deployment.Health.BaseURL = "https://boost.example.test"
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
					project.Manifest.Project.Name: {Root: "/home/deploy/apps/project-example", HealthBaseURL: "https://boost.example.test"},
				},
			},
		},
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	prompts := make([]string, 10)
	ui := &fakeSetupUI{interactive: true, selects: []int{1, 1}, prompts: prompts}
	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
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
		name        string
		serviceName string
		wantService string
	}{
		{name: "project default", wantService: "project-example.service"},
		{name: "manifest service name", serviceName: "worker.service", wantService: "worker.service"},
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
						Projects: map[string]VPSProjectTarget{"shared-project": {Root: "/srv/shared-project"}},
					},
				},
			}
			if err := SaveTargetProfiles(profilesPath, config); err != nil {
				t.Fatalf("SaveTargetProfiles() error = %v", err)
			}
			ui := &fakeSetupUI{interactive: true, selects: []int{1, 1}, prompts: []string{"", "", "", "", ""}}
			if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
				t.Fatalf("RunTargetSetup() error = %v", err)
			}
			updated, err := LoadTargetProfiles(profilesPath)
			if err != nil {
				t.Fatalf("LoadTargetProfiles() error = %v", err)
			}
			profile := updated.Profiles["production"]
			if profile.SSH.Host != "vps.example.test" || profile.SSH.User != "deploy" {
				t.Fatalf("shared SSH profile changed: %+v", profile.SSH)
			}
			if got := profile.Projects[project.Manifest.Project.Name].Service; got != test.wantService {
				t.Fatalf("saved service = %q, want %q", got, test.wantService)
			}
			if got := profile.Projects[project.Manifest.Project.Name].Root; got != "/home/deploy/apps/project-example" {
				t.Fatalf("saved project root = %q, want the derived project binding", got)
			}
			if updated.ActiveProfiles[project.Manifest.Project.Name] != "production" {
				t.Fatalf("active profile = %q, want production", updated.ActiveProfiles[project.Manifest.Project.Name])
			}
		})
	}
}

func TestRunTargetSetupPromptsForNewProjectBindingOnSharedProfile(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/{project}/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "systemd", PublicDirectory: "public"}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}}
	manifest.OPS.Deployment.PostgresBackup = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "openobserve", AuthSecretSetting: "OTEL_AUTH", BestEffort: true}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.Health.BaseURL = "https://project-example.example.test"
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "APP_ENV", Label: "App environment", Type: SettingString},
		{ID: "OTEL_AUTH", Label: "OpenObserve auth header", Type: SettingString, Secret: true},
	}
	project := testProjectContext(t, manifest)
	profile := VPSProfile{
		SSH:         VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects:    map[string]VPSProjectTarget{"shared-project": {Root: "/srv/shared-project"}},
		OpenObserve: &OpenObserveTarget{Endpoint: "https://observe.example.test/api/default", AuthSecretRef: "OTEL_AUTH"},
	}
	profilesPath, profileName := saveTargetSetupSharedProfile(t, project, profile)
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1, 1},
		prompts:     []string{"/srv/apps/project-example", "/srv/www/project-example", "worker.service", "/etc/project-example.env", "0640", "www-data", "https://project-example.example.test"},
	}

	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{ChooseProfile: true}, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	gotProfile := updated.Profiles[profileName]
	binding := gotProfile.Projects[project.Manifest.Project.Name]
	for label, values := range map[string][2]string{
		"release root":      {binding.Root, "/srv/apps/project-example"},
		"public root":       {binding.PublicRoot, "/srv/www/project-example"},
		"systemd service":   {binding.Service, "worker.service"},
		"environment file":  {binding.EnvironmentFile, "/etc/project-example.env"},
		"environment mode":  {binding.EnvironmentFileMode, "0640"},
		"environment group": {binding.EnvironmentFileGroup, "www-data"},
		"health URL":        {binding.HealthBaseURL, "https://project-example.example.test"},
	} {
		if values[0] != values[1] {
			t.Errorf("%s = %q, want %q", label, values[0], values[1])
		}
	}
	if gotProfile.SSH.Host != "vps.example.test" || gotProfile.Projects["shared-project"].Root != "/srv/shared-project" {
		t.Fatalf("adding a project binding changed shared profile data: %+v", gotProfile)
	}
	if gotProfile.OpenObserve == nil || *gotProfile.OpenObserve != *profile.OpenObserve {
		t.Fatalf("adding a project binding changed shared OpenObserve settings: %+v", gotProfile.OpenObserve)
	}
	if !strings.Contains(strings.Join(ui.menus, "\n"), "project binding not configured") {
		t.Fatalf("profile chooser did not identify the missing project binding: %s", strings.Join(ui.menus, "\n"))
	}
	wantPromptLabels := []string{"Remote release root", "External public root", "Systemd service", "Environment file", "Environment file mode", "Environment file group", "Health-check base URL"}
	if len(ui.promptSettings) != len(wantPromptLabels) {
		t.Fatalf("target prompt count = %d, want %d (%+v)", len(ui.promptSettings), len(wantPromptLabels), ui.promptSettings)
	}
	for index, want := range wantPromptLabels {
		if got := ui.promptSettings[index].Label; got != want {
			t.Errorf("target prompt %d label = %q, want %q", index, got, want)
		}
	}
}

func TestRunTargetSetupReturnToEditingReopensProjectBindingEditor(t *testing.T) {
	project := testProjectContext(t, minimalTargetSetupManifest())
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{"shared-project": {Root: "/srv/shared-project"}},
	}
	profilesPath, profileName := saveTargetSetupSharedProfile(t, project, profile)
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1, 2, 1},
		prompts:     []string{"/srv/apps/project-example", "", "", "", "", "", "", ""},
	}

	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{ChooseProfile: true}, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if got := updated.Profiles[profileName].Projects[project.Manifest.Project.Name].Root; got != "/srv/apps/project-example" {
		t.Fatalf("saved project root = %q, want edited root", got)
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

func TestRunTargetSetupBackFromSaveDoesNotWriteNewBinding(t *testing.T) {
	project := testProjectContext(t, minimalTargetSetupManifest())
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{"shared-project": {Root: "/srv/shared-project"}},
	}
	profilesPath, profileName := saveTargetSetupSharedProfile(t, project, profile)
	before, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatalf("ReadFile(before) error = %v", err)
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{0}, prompts: []string{"", "", "", ""}}

	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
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
	if _, exists := loaded.Profiles[profileName].Projects[project.Manifest.Project.Name]; exists {
		t.Fatalf("backing out of save confirmation persisted the new project binding")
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

func saveTargetSetupSharedProfile(t *testing.T, project ProjectContext, profile VPSProfile) (string, string) {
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
		{root: "/srv/apps/project-example", want: "/srv/apps/project-example/backups/postgres"},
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
	for _, privateValue := range []string{"ssh.example", "deploy", "/home/user/.ssh/id_ed25519", "/srv/demo", "/etc/demo.env", "www-data"} {
		if strings.Contains(messages, privateValue) {
			t.Errorf("checklist exposed configured value %q", privateValue)
		}
	}
	if !strings.Contains(messages, "[REQUIRED MISSING] SSH host") && !strings.Contains(messages, "[SET] SSH host") {
		t.Fatal("checklist omitted the SSH host status")
	}
	if !strings.Contains(messages, "example: https://your-site.example") {
		t.Fatalf("checklist omitted the health URL example: %s", messages)
	}
	if !strings.Contains(messages, "[DEFAULT] Remote backup root") || strings.Contains(messages, "/srv/demo/backups/postgres") {
		t.Fatalf("checklist did not show a private, redacted backup-root default: %s", messages)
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
