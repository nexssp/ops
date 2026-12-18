package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReconcileManifestRootUpdatesSelectedTargetProfile(t *testing.T) {
	const (
		manifestRoot = "/home/deploy-user/apps/project-example"
		staleRoot    = "/home/deploy-user/app"
	)
	project, client, profilesPath := manifestRootReconciliationFixture(t, "/home/{username}/apps/{project}", staleRoot)
	ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}

	proceed, err := client.reconcileManifestRoot(project, ui)
	if err != nil || !proceed {
		t.Fatalf("reconcileManifestRoot() = (%t, %v), want (true, nil)", proceed, err)
	}
	config, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	binding := config.Profiles["production"].Projects[project.Manifest.Project.Name]
	if binding.Root != manifestRoot {
		t.Fatalf("saved root = %q, want %q", binding.Root, manifestRoot)
	}
	if binding.Service != "project-example.service" || binding.EnvironmentFile != "/etc/project-example.env" || binding.HealthBaseURL != "https://project-example.example.invalid" {
		t.Fatalf("reconciliation changed unrelated target bindings: %#v", binding)
	}
	messages := strings.Join(ui.messages, "\n")
	for _, path := range []string{staleRoot, manifestRoot} {
		if !strings.Contains(messages, path) {
			t.Errorf("operator prompt/success messages omit %q: %s", path, messages)
		}
	}
}

func TestReconcileManifestRootDeclineLeavesProfileUnchanged(t *testing.T) {
	const staleRoot = "/home/deploy-user/app"
	project, client, profilesPath := manifestRootReconciliationFixture(t, "/home/{username}/apps/{project}", staleRoot)
	ui := &fakeSetupUI{interactive: true, confirms: []bool{false}}

	proceed, err := client.reconcileManifestRoot(project, ui)
	if err != nil || proceed {
		t.Fatalf("reconcileManifestRoot() = (%t, %v), want (false, nil)", proceed, err)
	}
	config, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if got := config.Profiles["production"].Projects[project.Manifest.Project.Name].Root; got != staleRoot {
		t.Fatalf("declined reconciliation saved root %q, want unchanged %q", got, staleRoot)
	}
}

func TestReconcileManifestRootAbortsIfSSHTargetChangesDuringConfirmation(t *testing.T) {
	const staleRoot = "/home/deploy-user/app"
	project, client, profilesPath := manifestRootReconciliationFixture(t, "/home/{username}/apps/{project}", staleRoot)
	ui := &mutatingConfirmationUI{
		fakeSetupUI: &fakeSetupUI{interactive: true, confirms: []bool{true}},
		beforeConfirm: func() error {
			config, err := LoadTargetProfiles(profilesPath)
			if err != nil {
				return err
			}
			profile := config.Profiles["production"]
			profile.SSH.Host = "changed.example.invalid"
			config.Profiles["production"] = profile
			return SaveTargetProfiles(profilesPath, config)
		},
	}

	proceed, err := client.reconcileManifestRoot(project, ui)
	if proceed || err == nil || !strings.Contains(err.Error(), "selected target profile changed") {
		t.Fatalf("reconcileManifestRoot() = (%t, %v), want changed-target error", proceed, err)
	}
	config, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	profile := config.Profiles["production"]
	if profile.Projects[project.Manifest.Project.Name].Root != staleRoot || profile.SSH.Host != "changed.example.invalid" {
		t.Fatalf("concurrent target change was overwritten: %#v", profile)
	}
}

func TestReconcileManifestRootFailsClosedWithoutInteractiveTerminal(t *testing.T) {
	const staleRoot = "/home/deploy-user/app"
	project, client, profilesPath := manifestRootReconciliationFixture(t, "/home/{username}/apps/{project}", staleRoot)

	proceed, err := client.reconcileManifestRoot(project, &fakeSetupUI{})
	if proceed || err == nil || !strings.Contains(err.Error(), "interactive confirmation is required") {
		t.Fatalf("reconcileManifestRoot() = (%t, %v), want interactive-confirmation error", proceed, err)
	}
	config, loadErr := LoadTargetProfiles(profilesPath)
	if loadErr != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", loadErr)
	}
	if got := config.Profiles["production"].Projects[project.Manifest.Project.Name].Root; got != staleRoot {
		t.Fatalf("noninteractive reconciliation saved root %q, want unchanged %q", got, staleRoot)
	}
}

func TestReconcileManifestRootSkipsMatchingOrImplicitRoots(t *testing.T) {
	for _, test := range []struct {
		name         string
		manifestRoot string
		savedRoot    string
	}{
		{name: "matching explicit root", manifestRoot: "/home/{username}/apps/{project}", savedRoot: "/home/deploy-user/apps/project-example"},
		{name: "no explicit root", manifestRoot: "", savedRoot: "/home/deploy-user/app"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, client, _ := manifestRootReconciliationFixture(t, test.manifestRoot, test.savedRoot)
			ui := &fakeSetupUI{interactive: true}
			proceed, err := client.reconcileManifestRoot(project, ui)
			if err != nil || !proceed {
				t.Fatalf("reconcileManifestRoot() = (%t, %v), want (true, nil)", proceed, err)
			}
			if len(ui.messages) != 0 {
				t.Fatalf("unexpected reconciliation messages: %v", ui.messages)
			}
		})
	}
}

func TestReconcileManifestRootMigratesOnlyPlansBoundToPreviousTarget(t *testing.T) {
	project, client, profilesPath := manifestRootReconciliationFixture(t, "/home/{username}/apps/{project}", "/home/deploy-user/app")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	config, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	profile := config.Profiles["production"]
	profile.profileName = "production"
	binding := profile.Projects[project.Manifest.Project.Name]
	for _, releaseID := range []string{"v0.4.101", "v0.4.102"} {
		if err := saveBuiltArtifact(project, releaseID, []byte("release "+releaseID)); err != nil {
			t.Fatal(err)
		}
	}
	if err := bindReleasePlanTarget(project, "v0.4.101", profile, binding); err != nil {
		t.Fatalf("bind prior-target plan: %v", err)
	}
	otherProfile := profile
	otherProfile.SSH.Host = "another-vps.example.invalid"
	if err := bindReleasePlanTarget(project, "v0.4.102", otherProfile, binding); err != nil {
		t.Fatalf("bind alternate-target plan: %v", err)
	}
	otherTargetSHA256, err := releaseTargetFingerprint(project, otherProfile, binding)
	if err != nil {
		t.Fatal(err)
	}

	ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}
	proceed, err := client.reconcileManifestRoot(project, ui)
	if err != nil || !proceed {
		t.Fatalf("reconcileManifestRoot() = (%t, %v), want (true, nil)", proceed, err)
	}
	updatedConfig, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedProfile := updatedConfig.Profiles["production"]
	updatedProfile.profileName = "production"
	updatedBinding := updatedProfile.Projects[project.Manifest.Project.Name]
	if _, err := verifyReleasePlanUploadTarget(project, "v0.4.101", updatedProfile, updatedBinding); err != nil {
		t.Fatalf("matching plan did not follow confirmed root update: %v", err)
	}
	otherPlan, err := loadReleasePlan(project, "v0.4.102")
	if err != nil {
		t.Fatal(err)
	}
	if otherPlan.TargetSHA256 != otherTargetSHA256 {
		t.Fatalf("alternate-target plan fingerprint changed to %q, want untouched %q", otherPlan.TargetSHA256, otherTargetSHA256)
	}
	if _, err := verifyReleasePlanUploadTarget(project, "v0.4.102", updatedProfile, updatedBinding); !errors.Is(err, errReleasePlanTargetMismatch) {
		t.Fatalf("alternate-target plan upload error = %v, want protected target mismatch", err)
	}
	if !strings.Contains(strings.Join(ui.messages, "\n"), "Reconciled 1 local release plan") {
		t.Fatalf("confirmation result does not report the exact plan migration: %v", ui.messages)
	}
}

func manifestRootReconciliationFixture(t *testing.T, manifestRoot, savedRoot string) (ProjectContext, VPSAdapterClient, string) {
	t.Helper()
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = manifestRoot
	project := testProjectContext(t, manifest)
	config := testTargetProfiles()
	profile := config.Profiles["production"]
	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(knownHostsPath, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatalf("write test known-hosts file: %v", err)
	}
	profile.SSH.KnownHostsFile = knownHostsPath
	binding := profile.Projects[project.Manifest.Project.Name]
	binding.Root = savedRoot
	profile.Projects[project.Manifest.Project.Name] = binding
	config.Profiles["production"] = profile
	profilesDir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(profilesDir, 0o700); err != nil {
		t.Fatalf("create private target-profile directory: %v", err)
	}
	profilesPath := filepath.Join(profilesDir, "targets.yml")
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	return project, VPSAdapterClient{ProfilesPath: profilesPath}, profilesPath
}
