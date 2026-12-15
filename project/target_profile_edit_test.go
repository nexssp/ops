package project

import (
	"context"
	"path/filepath"
	"testing"
)

func TestValidateTargetProfilesRequiresActiveSelectionToContainProjectBinding(t *testing.T) {
	config := testTargetProfiles()
	config.ActiveProfiles = map[string]string{"project-example": "production"}
	if err := ValidateTargetProfiles(config); err != nil {
		t.Fatalf("ValidateTargetProfiles(valid active profile) error = %v", err)
	}

	config.ActiveProfiles["project-example"] = "missing"
	if err := ValidateTargetProfiles(config); err == nil {
		t.Fatal("ValidateTargetProfiles() accepted an unknown active profile")
	}
	config.ActiveProfiles["project-example"] = "production"
	config.ActiveProfiles["other-project"] = "production"
	if err := ValidateTargetProfiles(config); err == nil {
		t.Fatal("ValidateTargetProfiles() accepted an active profile without that project's binding")
	}
}

func TestChooseTargetProfileCreatesSecondProfileWithoutOverwriting(t *testing.T) {
	config := testTargetProfiles()
	ui := &fakeSetupUI{selects: []int{2}, prompts: []string{"staging"}, interactive: true}
	name, selected, err := chooseTargetProfile(config, "project-example", "production", ui)
	if err != nil {
		t.Fatalf("chooseTargetProfile() error = %v", err)
	}
	if !selected || name != "staging" {
		t.Fatalf("chooseTargetProfile() = %q, %t; want staging, true", name, selected)
	}
	if _, exists := config.Profiles[name]; exists {
		t.Fatal("new profile choice overwrote or mutated the existing profile map")
	}
}

func TestChooseTargetProfileBackReturnsNoSelection(t *testing.T) {
	config := testTargetProfiles()
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}

	name, selected, err := chooseTargetProfile(config, "project-example", "production", ui)
	if err != nil {
		t.Fatalf("chooseTargetProfile() error = %v", err)
	}
	if selected || name != "" {
		t.Fatalf("chooseTargetProfile() = %q, %t; want empty name and no selection", name, selected)
	}
}

func TestSelectedTargetProfileNameUsesPrivatePerProjectSelection(t *testing.T) {
	manifest := deploymentTestManifest()
	project := ProjectContext{Manifest: manifest}
	config := TargetProfilesFile{ActiveProfiles: map[string]string{manifest.Project.Name: "staging"}}
	if got := selectedTargetProfileName(project, config); got != "staging" {
		t.Fatalf("selectedTargetProfileName() = %q, want staging", got)
	}
	config.ActiveProfiles = nil
	if got := selectedTargetProfileName(project, config); got != manifest.OPS.Deployment.Profile {
		t.Fatalf("selectedTargetProfileName() fallback = %q, want manifest default %q", got, manifest.OPS.Deployment.Profile)
	}
}

func TestEditSavedTargetProfilePersistsLocalBackupDirectory(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.PostgresBackup = &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	manifest.OPS.Deployment.Environment = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	project := ProjectContext{Dir: t.TempDir(), Manifest: manifest}
	binding := VPSProjectTarget{Root: "/srv/apps/project", BackupRoot: "/srv/backups/project", HealthBaseURL: "https://project.example.test"}
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "ops.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{manifest.Project.Name: binding},
	}
	destination := filepath.Join(t.TempDir(), "postgres-snapshots")
	ui := &fakeSetupUI{interactive: true, prompts: []string{"", "", "", "", "", "", "", destination, "", "", ""}}
	updatedProfile, updatedBinding, err := editSavedTargetProfile(context.Background(), ui, project, profile, binding)
	if err != nil {
		t.Fatalf("editSavedTargetProfile() error = %v", err)
	}
	updatedProfile.Projects[manifest.Project.Name] = updatedBinding
	if updatedBinding.LocalBackupDirectory != destination {
		t.Fatalf("local backup directory = %q, want %q", updatedBinding.LocalBackupDirectory, destination)
	}
	profilePath := filepath.Join(t.TempDir(), "private", "targets.yml")
	config := TargetProfilesFile{Version: TargetProfilesVersion, Profiles: map[string]VPSProfile{"production": updatedProfile}}
	if err := SaveTargetProfiles(profilePath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	loaded, err := LoadTargetProfiles(profilePath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if got := loaded.Profiles["production"].Projects[manifest.Project.Name].LocalBackupDirectory; got != destination {
		t.Fatalf("persisted local backup directory = %q, want %q", got, destination)
	}
}
