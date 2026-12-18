package project

import (
	"context"
	"path/filepath"
	"strings"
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
	project := testProjectContext(t, minimalTargetSetupManifest())
	name, selected, err := chooseTargetProfile(config, project, filepath.Join(t.TempDir(), "targets.yml"), "production", ui)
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
	project := testProjectContext(t, minimalTargetSetupManifest())

	name, selected, err := chooseTargetProfile(config, project, filepath.Join(t.TempDir(), "targets.yml"), "production", ui)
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
	ui := &fakeSetupUI{interactive: true, prompts: []string{"", "", destination, "", "", ""}}
	updatedProfile, updatedBinding, err := editSavedTargetProfile(context.Background(), ui, project, profile, binding, false)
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

func TestChooseTargetProfileShowsReadinessAndEditableDefaults(t *testing.T) {
	project := testProjectContext(t, minimalTargetSetupManifest())
	projectName := project.Manifest.Project.Name
	profilesPath := filepath.Join(t.TempDir(), "targets.yml")
	config := TargetProfilesFile{Profiles: map[string]VPSProfile{
		"production": {
			SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
			Projects: map[string]VPSProjectTarget{projectName: {
				Root:          "/home/deploy/apps/project-example",
				HealthBaseURL: "https://project-example.example.test",
			}},
		},
		"staging": {
			SSH: VPSSSHConfig{Host: "stage.example.test", User: "deploy", Port: 22},
		},
	}}
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}

	if _, selected, err := chooseTargetProfile(config, project, profilesPath, "production", ui); err != nil || selected {
		t.Fatalf("chooseTargetProfile(back) = selected %t, error %v; want no selection", selected, err)
	}
	menu := strings.Join(ui.menus, "\n")
	for _, want := range []string{
		"[READY] production — host vps.example.test, user deploy, port 22",
		"[REQUIRED MISSING] staging — host stage.example.test, user deploy, port 22",
		"Remote release root (suggested: /home/deploy/apps/project-example)",
		"Select to configure.",
	} {
		if !strings.Contains(menu, want) {
			t.Errorf("profile chooser missing %q:\n%s", want, menu)
		}
	}
	if messages := strings.Join(ui.messages, "\n"); !strings.Contains(messages, "[DEFAULT] production uses editable suggested values: SSH port 22") {
		t.Fatalf("profile chooser did not explain editable defaults in amber status language: %s", messages)
	}
}

func TestTargetProfileReadinessNamesUnsafeFieldAndRepairAction(t *testing.T) {
	project := testProjectContext(t, postgresTargetSetupManifest())
	projectName := project.Manifest.Project.Name
	profile := VPSProfile{
		SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
		Projects: map[string]VPSProjectTarget{projectName: {
			Root:                 "/home/deploy/apps/sample-app",
			BackupRoot:           "/home/deploy/htdocs/site.example.test",
			LocalBackupDirectory: filepath.Join(t.TempDir(), "backups"),
			EnvironmentFile:      "/home/deploy/apps/sample-app/shared/sample-app.env",
			EnvironmentFileMode:  "0600",
			Service:              "sample-app.service",
			HealthBaseURL:        "http://127.0.0.1:9090",
		}},
	}
	readiness := targetProfileStatusForProject(project, "production", profile, filepath.Join(t.TempDir(), "targets.yml"))
	label := formatTargetProfileChoice("production", profile, "production", readiness)
	for _, want := range []string{"[INVALID]", "Remote backup root is invalid or unsafe", "public web directory", "Select to repair."} {
		if !strings.Contains(label, want) {
			t.Errorf("unsafe profile label missing %q: %s", want, label)
		}
	}
}

func TestFormatSSHTargetSummaryMarksEndpointAsDisplayOnly(t *testing.T) {
	summary := formatSSHTargetSummary(VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22, HostAlias: "prod-edge"})
	for _, want := range []string{"SSH alias prod-edge", "host vps.example.test, user deploy, port 22", "display only", "strict host-key checking"} {
		if !strings.Contains(summary, want) {
			t.Errorf("SSH target summary %q is missing %q", summary, want)
		}
	}
	if strings.Contains(summary, "deploy@vps.example.test:22") {
		t.Fatalf("SSH target summary looks like a shell destination: %q", summary)
	}
}

func TestReportPendingSSHTargetChangeNamesSavedAndSelectedTargets(t *testing.T) {
	ui := &fakeSetupUI{}
	saved := VPSSSHConfig{Host: "vps.example.test", User: "deploy-old", Port: 22}
	candidate := VPSSSHConfig{Host: "vps.example.test", User: "deploy-new", Port: 22}

	reportPendingSSHTargetChange(ui, saved, candidate)

	if len(ui.messages) != 4 {
		t.Fatalf("pending SSH messages = %d, want 4 separate lines: %q", len(ui.messages), ui.messages)
	}
	joined := strings.Join(ui.messages, "\n")
	for _, want := range []string{
		"SSH target change pending (not saved)",
		"Saved: manual SSH — host vps.example.test, user deploy-old, port 22 (display only; strict host-key checking)",
		"Selected: manual SSH — host vps.example.test, user deploy-new, port 22 (display only; strict host-key checking)",
		"affects all deployments",
		"not redirected",
		"new profile for another target",
		"Back discards",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("pending SSH message missing %q:\n%s", want, joined)
		}
	}
	for _, message := range ui.messages {
		if strings.Contains(message, "\n") {
			t.Errorf("wizard combined multiple output lines into one message: %q", message)
		}
	}
	if sshTargetConfigChanged(saved, saved) {
		t.Fatal("identical SSH settings were reported as a changed target")
	}
}

func TestPromptEditableTargetValueDistinguishesSavedCurrentAndSuggestion(t *testing.T) {
	ui := &fakeSetupUI{prompts: []string{"", "", ""}}
	cases := []struct {
		label    string
		current  string
		previous string
		want     []string
		unwant   []string
	}{
		{
			label:    "changed from saved value",
			current:  "/home/deploy-new/apps/project",
			previous: "/home/deploy-old/apps/project",
			want:     []string{"Previously saved value: /home/deploy-old/apps/project", "Selected value: /home/deploy-new/apps/project", "Leave blank to keep the selected value"},
			unwant:   []string{"Current value: /home/deploy-new/apps/project"},
		},
		{
			label:   "new suggestion",
			current: "/home/deploy/apps/project",
			want:    []string{"Suggested value: /home/deploy/apps/project", "Leave blank to use it"},
		},
		{
			label:    "unchanged saved value",
			current:  "/home/deploy/apps/project",
			previous: "/home/deploy/apps/project",
			want:     []string{"Current value: /home/deploy/apps/project", "Leave blank to keep it"},
		},
	}

	for _, test := range cases {
		t.Run(test.label, func(t *testing.T) {
			_, err := promptEditableTargetValueWithPrevious(ui, "Remote release root", "Absolute private path.", test.current, test.previous, true)
			if err != nil {
				t.Fatalf("promptEditableTargetValueWithPrevious() error = %v", err)
			}
			description := ui.promptSettings[len(ui.promptSettings)-1].Description
			for _, want := range test.want {
				if !strings.Contains(description, want) {
					t.Errorf("prompt description missing %q: %s", want, description)
				}
			}
			for _, unwanted := range test.unwant {
				if strings.Contains(description, unwanted) {
					t.Errorf("prompt description contains misleading wording %q: %s", unwanted, description)
				}
			}
		})
	}
}
