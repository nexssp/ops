package project

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunSetupExitNeverApplies(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only", client.calls)
	}
}

func TestRunSetupBackFromTargetProfileChoiceIsCleanCancellation(t *testing.T) {
	project := testProjectContext(t, minimalTargetSetupManifest())
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	config := TargetProfilesFile{
		Version: TargetProfilesVersion,
		Profiles: map[string]VPSProfile{
			"production": {
				SSH: VPSSSHConfig{Host: "vps.example.test", User: "deploy", Port: 22},
				Projects: map[string]VPSProjectTarget{
					"another-project": {Root: "/srv/apps/another-project", HealthBaseURL: "https://another.example.test"},
				},
			},
		},
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	before, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXSS_OPS_TARGETS_FILE", profilesPath)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "vps_target", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{interactive: true, selects: []int{0}}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("runSetupForTest() after explicit Back returned error: %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want only the initial readiness check after cancellation", client.calls)
	}
	messages := strings.Join(ui.messages, "\n")
	for _, want := range []string{"Target setup cancelled", "no application settings were changed"} {
		if !strings.Contains(strings.ToLower(messages), strings.ToLower(want)) {
			t.Errorf("cancellation output missing %q: %s", want, messages)
		}
	}
	if strings.Contains(messages, "setup stopped") || strings.Contains(messages, "still incomplete") {
		t.Fatalf("explicit cancellation was reported as a setup failure: %s", messages)
	}
	after, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("target profiles changed after Back/exit")
	}
}

func TestRunSetupShowsProviderTypesAndSettingsStorage(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog["login"] = catalogSelections("google")
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "PUBLIC_URL", Label: "Service URL", Type: SettingURL, Provider: "google"},
	)
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}
	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	message := strings.Join(ui.messages, "\n")
	for _, want := range []string{"Login / Google", "Ordinary settings file (readable JSON, mode 0600)", "Secret settings stay in the OS credential service; setup menus show only masked previews"} {
		if !strings.Contains(message, want) {
			t.Fatalf("setup output missing %q: %s", want, message)
		}
	}
}

func TestProviderDisplayNameUsesCategoryAndName(t *testing.T) {
	provider := Provider{ID: "openai_compatible_1", Name: "OpenAI-compatible endpoint (instance 1)", Category: "ai", Type: "openai-compatible"}
	if got, want := providerDisplayName(provider), "AI / OpenAI-compatible endpoint (instance 1)"; got != want {
		t.Fatalf("providerDisplayName() = %q, want %q", got, want)
	}
}

func TestRunSetupConfirmsBeforeApplyAndMasksSecretValues(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{
		{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}},
		{{ID: "DATABASE_URL", Status: CheckReady, Required: true}},
	}}
	ui := &fakeSetupUI{selects: []int{1, 1, 0, 3, 1}, prompts: []string{"opaque-secret-value"}, interactive: true}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 3 || client.calls[0].Action != AdapterReadiness || client.calls[1].Action != AdapterConfigure || client.calls[2].Action != AdapterReadiness {
		t.Fatalf("adapter action sequence = %v", actions(client.calls))
	}
	if got := client.calls[1].Values["DATABASE_URL"]; got.Action != SetupSet || got.Value != "opaque-secret-value" {
		t.Fatalf("configured value = %+v", got)
	}
	if strings.Contains(strings.Join(ui.messages, "\n"), "opaque-secret-value") {
		t.Fatal("setup UI displayed a secret value")
	}
	menus := strings.Join(ui.menus, "\n")
	if !strings.Contains(menus, "opa...lue") || strings.Contains(menus, "opaque-secret-value") {
		t.Fatalf("setup menu should show only a partial secret preview: %s", menus)
	}
}

func TestRunSetupReturnToEditingDoesNotApply(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{1, 1, 0, 3, 2, 0}, prompts: []string{"opaque-secret-value"}, interactive: true}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only", client.calls)
	}
	if !strings.Contains(strings.Join(ui.menus, "\n"), "Apply changes\nReturn to editing") {
		t.Fatalf("apply review menu did not expose apply and return choices: %s", strings.Join(ui.menus, "\n"))
	}
	if got := strings.Count(strings.Join(ui.menus, "\n"), "Choose a setup item"); got != 3 {
		t.Fatalf("top-level setup menu shown %d times, want initial, post-edit, and post-return menus", got)
	}
}

func TestRunSetupBackFromReviewExitsWithoutApplying(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{1, 1, 0, 3, 0}, prompts: []string{"opaque-secret-value"}, interactive: true}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only after backing out", client.calls)
	}
	if got := strings.Count(strings.Join(ui.menus, "\n"), "Choose a setup item"); got != 2 {
		t.Fatalf("top-level setup menu shown %d times, want no additional menu after Back/exit", got)
	}
}

func TestRunSetupClearsOptionalValueExplicitly(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog = nil
	manifest.OPS.Setup.Settings = []Setting{{ID: "DATA_DIR", Label: "Data directory", Type: SettingString}}
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATA_DIR", Status: CheckReady}}, {}}}
	ui := &fakeSetupUI{selects: []int{1, 2, 0, 3, 1}, interactive: true}

	stateStore := &memorySetupStateStore{saved: map[string]setupDisplayedValue{"DATA_DIR": {value: "/srv/data", found: true}}}
	if err := runSetupWithState(context.Background(), project, client, ui, stateStore); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 3 || client.calls[1].Action != AdapterConfigure {
		t.Fatalf("adapter action sequence = %v", actions(client.calls))
	}
	if got := client.calls[1].Values["DATA_DIR"].Action; got != SetupClear {
		t.Fatalf("optional setting action = %q, want clear", got)
	}
}

func TestRunSetupRequiresInteractiveTerminalBeforeCallingAdapter(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{}
	ui := &fakeSetupUI{interactive: false}
	if err := runSetupForTest(context.Background(), project, client, ui); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("RunSetup() error = %v, want interactive terminal error", err)
	}
	if len(client.calls) != 0 {
		t.Fatalf("adapter calls = %+v, want none", client.calls)
	}
}

func TestRunDeployBlocksUntilRequiredChecksAreReady(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{interactive: false}

	err := RunDeploy(context.Background(), project, client, ui)
	if !errors.Is(err, ErrReadinessBlocked) {
		t.Fatalf("RunDeploy() error = %v, want ErrReadinessBlocked", err)
	}
	if got := actions(client.calls); len(got) != 1 || got[0] != AdapterReadiness {
		t.Fatalf("adapter action sequence = %v, want readiness only", got)
	}
}

func TestRunDeployCallsAdapterWhenRequiredChecksAreReady(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{interactive: false}

	if err := RunDeploy(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunDeploy() error = %v", err)
	}
	if got := actions(client.calls); len(got) != 2 || got[0] != AdapterReadiness || got[1] != AdapterDeploy {
		t.Fatalf("adapter action sequence = %v, want readiness then AdapterDeploy", got)
	}
}

func TestRunDeployStopsAfterAnyFailedReleasePhase(t *testing.T) {
	for _, test := range []struct {
		name       string
		failureAt  string
		wantEvents string
	}{
		{name: "build", failureAt: "build", wantEvents: "build"},
		{name: "upload", failureAt: "upload", wantEvents: "build,upload"},
		{name: "activation", failureAt: "activate", wantEvents: "build,upload,activate"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := testProjectContext(t, deploymentTestManifest())
			failure := errors.New(test.failureAt + " failed")
			client := &runDeployPhasesTestClient{
				fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
					{ID: "DATABASE_URL", Status: CheckReady, Required: true},
					{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
				}}},
			}
			switch test.failureAt {
			case "build":
				client.buildErr = failure
			case "upload":
				client.uploadErr = failure
			case "activate":
				client.activateErr = failure
			}
			ui := &fakeSetupUI{confirms: []bool{true}}
			err := RunDeploy(context.Background(), project, client, ui)
			if !errors.Is(err, failure) {
				t.Fatalf("RunDeploy() error = %v, want original %v", err, failure)
			}
			if got := strings.Join(client.events, ","); got != test.wantEvents {
				t.Fatalf("release phases = %q, want %q", got, test.wantEvents)
			}
		})
	}
}

func TestRunDeployConfirmsTargetRebindAndNeverActivatesAfterDeclineOrFailure(t *testing.T) {
	for _, test := range []struct {
		name          string
		confirmRebind bool
		rebindErr     error
		wantEvents    string
		wantError     string
	}{
		{name: "confirmed", confirmRebind: true, wantEvents: "build,upload,rebind,activate"},
		{name: "declined", wantEvents: "build,upload"},
		{name: "rebind failed", confirmRebind: true, rebindErr: errors.New("target changed after confirmation"), wantEvents: "build,upload,rebind", wantError: "target changed after confirmation"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := testProjectContext(t, deploymentTestManifest())
			base := &runDeployPhasesTestClient{
				fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
					{ID: "DATABASE_URL", Status: CheckReady, Required: true},
					{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
				}}},
			}
			client := &runDeployRebindTestClient{runDeployPhasesTestClient: base, rebindErr: test.rebindErr}
			base.uploadErr = &releasePlanTargetMismatchError{
				boundTargetSHA256:    strings.Repeat("1", 64),
				currentTargetSHA256:  strings.Repeat("2", 64),
				currentTargetDisplay: "production — host vps.example.test — /home/deploy/apps/project",
			}
			ui := &fakeSetupUI{confirms: []bool{true, test.confirmRebind}}
			err := RunDeploy(context.Background(), project, client, ui)
			if test.wantError == "" {
				if err != nil {
					t.Fatalf("RunDeploy() error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("RunDeploy() error = %v, want %q", err, test.wantError)
			}
			if got := strings.Join(client.events, ","); got != test.wantEvents {
				t.Fatalf("release phases = %q, want %q", got, test.wantEvents)
			}
			promptCount := 0
			for _, message := range ui.messages {
				if strings.Contains(message, "Rebind it to the currently configured target") {
					promptCount++
					for _, want := range []string{"Current target: production", "will not activate"} {
						if !strings.Contains(message, want) {
							t.Errorf("rebind prompt %q omits %q", message, want)
						}
					}
				}
			}
			if promptCount != 1 {
				t.Fatalf("target rebind confirmations = %d, want exactly one; messages=%v", promptCount, ui.messages)
			}
		})
	}
}

type runDeployPhasesTestClient struct {
	*fakeAdapterClient
	events      []string
	buildErr    error
	uploadErr   error
	activateErr error
}

func (client *runDeployPhasesTestClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	client.events = append(client.events, "build")
	if client.buildErr != nil {
		return "", client.buildErr
	}
	return "v0.4.101", nil
}

func (client *runDeployPhasesTestClient) UploadRelease(context.Context, ProjectContext, string) error {
	client.events = append(client.events, "upload")
	return client.uploadErr
}

func (client *runDeployPhasesTestClient) ActivateRelease(context.Context, ProjectContext, string) error {
	client.events = append(client.events, "activate")
	return client.activateErr
}

type runDeployRebindTestClient struct {
	*runDeployPhasesTestClient
	rebindErr error
}

func (client *runDeployRebindTestClient) uploadReleaseWithTargetRebind(context.Context, ProjectContext, string, *releasePlanTargetMismatchError) error {
	client.events = append(client.events, "rebind")
	return client.rebindErr
}

func TestRunBackupAndRollbackAreNotBlockedByDeploymentReadiness(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(context.Context, ProjectContext, AdapterClient, SetupUI) error
		want AdapterAction
	}{
		{name: "backup", run: RunBackup, want: AdapterBackup},
		{name: "code rollback", run: RunRollback, want: AdapterRollback},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := testProjectContext(t, validManifest())
			client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
			ui := &fakeSetupUI{confirms: []bool{true}}
			if err := test.run(context.Background(), project, client, ui); err != nil {
				t.Fatalf("lifecycle action error = %v", err)
			}
			if got := actions(client.calls); len(got) != 2 || got[0] != AdapterReadiness || got[1] != test.want {
				t.Fatalf("adapter action sequence = %v, want readiness then %s", got, test.want)
			}
		})
	}
}

func TestRunEnvironmentUpdateAndUndoUseSeparateConfirmedActions(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{
		{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
	}}}
	ui := &fakeSetupUI{confirms: []bool{true, true}}
	if err := RunEnvironmentUpdate(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunEnvironmentUpdate() error = %v", err)
	}
	if err := RunEnvironmentUndo(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunEnvironmentUndo() error = %v", err)
	}
	if got := actions(client.calls); len(got) != 3 || got[0] != AdapterReadiness || got[1] != AdapterEnvironmentUpdate || got[2] != AdapterEnvironmentUndo {
		t.Fatalf("adapter action sequence = %v, want readiness, environment update, environment undo", got)
	}
	messages := strings.Join(ui.messages, "\n")
	if !strings.Contains(messages, "will not build or switch code") || !strings.Contains(messages, "code was not changed") {
		t.Fatalf("environment operation confirmations do not distinguish code changes: %s", messages)
	}
}

func TestStaticRuntimeEnvironmentUpdateAndUndoAreAvailableWithoutRestart(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	project.Manifest.OPS.Deployment.Runtime.Kind = "static"
	client := &fakeAdapterClient{readinessQueue: [][]Check{{
		{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
	}}}
	ui := &fakeSetupUI{confirms: []bool{true, true}}
	if !hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		t.Fatal("static deployment with runtime settings was not recognized")
	}
	if err := RunEnvironmentUpdate(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunEnvironmentUpdate() error = %v", err)
	}
	if err := RunEnvironmentUndo(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunEnvironmentUndo() error = %v", err)
	}
	if got := actions(client.calls); len(got) != 3 || got[0] != AdapterReadiness || got[1] != AdapterEnvironmentUpdate || got[2] != AdapterEnvironmentUndo {
		t.Fatalf("adapter action sequence = %v, want readiness, environment update, environment undo", got)
	}
	messages := strings.Join(ui.messages, "\n")
	if strings.Count(messages, "static runtime is not restarted") != 2 || strings.Contains(messages, "restart the existing runtime") {
		t.Fatalf("static environment confirmations must state that the runtime is not restarted: %s", messages)
	}
}

func TestRunEnvironmentUpdateStopsWhenRequiredReadinessIsMissing(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{
		{ID: "DATABASE_URL", Status: CheckMissing, Required: true},
		{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
	}}}
	ui := &fakeSetupUI{confirms: []bool{true}}
	err := RunEnvironmentUpdate(context.Background(), project, client, ui)
	if !errors.Is(err, ErrReadinessBlocked) {
		t.Fatalf("RunEnvironmentUpdate() error = %v, want ErrReadinessBlocked", err)
	}
	if got := actions(client.calls); len(got) != 1 || got[0] != AdapterReadiness {
		t.Fatalf("adapter action sequence = %v, want readiness only", got)
	}
}

func TestRunSetupSurfacesPartialApplyCodeWithoutValue(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{
		readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}},
		callErrors:     map[AdapterAction]error{AdapterConfigure: AdapterError{Code: "apply_partial"}},
	}
	ui := &fakeSetupUI{selects: []int{1, 1, 0, 3, 1}, prompts: []string{"secret-do-not-print"}, interactive: true}

	err := runSetupForTest(context.Background(), project, client, ui)
	if err == nil || !strings.Contains(err.Error(), "recovery guidance") {
		t.Fatalf("RunSetup() error = %v, want partial-apply recovery guidance", err)
	}
	if strings.Contains(err.Error()+strings.Join(ui.messages, "\n"), "secret-do-not-print") {
		t.Fatal("partial apply error or UI output leaked a value")
	}
}

func TestRunSetupGroupsUnlinkedOrdinaryAndSecretSettingsTogether(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog = nil
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "PUBLIC_URL", Label: "Service URL", Type: SettingURL},
		{ID: "API_TOKEN", Label: "API token", Type: SettingString, Secret: true},
	}
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{}}}
	ui := &fakeSetupUI{selects: []int{1, 0, 0}, interactive: true}
	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if !strings.Contains(ui.menus[0], "Project settings") || strings.Contains(ui.menus[0], "Edit secrets") || strings.Contains(ui.menus[0], "Edit ordinary settings") {
		t.Fatalf("top-level setup menu did not group project settings: %s", ui.menus[0])
	}
	if !strings.Contains(ui.menus[1], "Service URL") || !strings.Contains(ui.menus[1], "API token") {
		t.Fatalf("ordinary and secret fields were not shown together: %s", ui.menus[1])
	}
}

func TestRunSetupGroupsProviderFieldsAndStaysInProviderMenu(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog["login"] = catalogSelections("google")
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{
		selects:     []int{2, 2, 1, 0, 0},
		prompts:     []string{"private-google-secret", "public-google-client-id"},
		interactive: true,
	}
	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if !strings.Contains(ui.menus[0], "Login / Google") || strings.Contains(ui.menus[0], "Edit secrets") {
		t.Fatalf("provider was not one top-level setup item: %s", ui.menus[0])
	}
	if !strings.Contains(ui.menus[1], "GOOGLE_CLIENT_ID") || !strings.Contains(ui.menus[1], "GOOGLE_CLIENT_SECRET") {
		t.Fatalf("public and secret Google fields were not grouped: %s", ui.menus[1])
	}
	if strings.SplitN(ui.menus[1], "\n", 2)[0] != strings.SplitN(ui.menus[3], "\n", 2)[0] {
		t.Fatalf("editing a provider field left its menu before the user backed out:\nfirst: %s\nafter edit: %s", ui.menus[1], ui.menus[3])
	}
	if !strings.Contains(ui.menus[3], "GOOGLE_CLIENT_ID") || !strings.Contains(ui.menus[3], "GOOGLE_CLIENT_SECRET") {
		t.Fatalf("provider menu no longer contains all its fields after an edit: %s", ui.menus[3])
	}
	if strings.Contains(strings.Join(ui.messages, "\n")+strings.Join(ui.menus, "\n"), "private-google-secret") {
		t.Fatal("setup UI displayed a secret value")
	}
}

func TestRunSetupShowsTurnstileAsOneSecuritySetupItem(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog["security"] = catalogSelections("turnstile")
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{
		{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		{ID: "TURNSTILE_SITE_KEY", Status: CheckReady, Required: true},
		{ID: "TURNSTILE_SECRET_KEY", Status: CheckReady, Required: true},
	}}}
	ui := &fakeSetupUI{selects: []int{2, 0, 0}, interactive: true}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if !strings.Contains(ui.menus[0], "Security / Cloudflare Turnstile") || strings.Contains(ui.menus[0], "TURNSTILE_SITE_KEY") || strings.Contains(ui.menus[0], "TURNSTILE_SECRET_KEY") {
		t.Fatalf("Turnstile was not presented as one top-level setup item: %s", ui.menus[0])
	}
	if !strings.Contains(ui.menus[1], "TURNSTILE_SITE_KEY") || !strings.Contains(ui.menus[1], "TURNSTILE_SECRET_KEY") {
		t.Fatalf("Turnstile site and secret keys were not grouped under the provider: %s", ui.menus[1])
	}
}

func TestSetupSettingStatusReflectsConfigurationAndRequirement(t *testing.T) {
	for _, test := range []struct {
		name     string
		required bool
		status   CheckStatus
		want     string
	}{
		{name: "required missing", required: true, status: CheckMissing, want: setupStatusRequired},
		{name: "required invalid configured value", required: true, status: CheckInvalid, want: setupStatusAttention},
		{name: "configured", required: true, status: CheckReady, want: setupStatusSet},
		{name: "optional missing", status: CheckMissing, want: setupStatusOptional},
		{name: "optional invalid configured value", status: CheckInvalid, want: setupStatusAttention},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := setupSettingStatus(test.required, test.status); got != test.want {
				t.Fatalf("setupSettingStatus() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestEditSettingPromptsImmediatelyWithoutActionMenu(t *testing.T) {
	ui := &fakeSetupUI{prompts: []string{"entered-value"}, interactive: true}
	values := SetupValues{"VALUE": {Action: SetupKeep}}
	setting := Setting{ID: "VALUE", Label: "Value", Type: SettingString}
	if err := editSetting(context.Background(), ui, setting, setting.Label, true, values); err != nil {
		t.Fatalf("editSetting() error = %v", err)
	}
	if len(ui.promptSettings) != 1 || !ui.promptSettings[0].Required {
		t.Fatalf("prompt settings = %+v, want effective required flag", ui.promptSettings)
	}
	if got := values[setting.ID]; got.Action != SetupSet || got.Value != "entered-value" {
		t.Fatalf("edited value = %+v, want direct set", got)
	}
	if len(ui.menus) != 0 {
		t.Fatalf("editSetting() showed an extra action menu: %v", ui.menus)
	}
}

func TestEditSettingRetriesInvalidValueInSamePrompt(t *testing.T) {
	ui := &fakeSetupUI{prompts: []string{"not a URL", "https://service.example.test"}, interactive: true}
	values := SetupValues{"SERVICE_URL": {Action: SetupKeep}}
	setting := Setting{ID: "SERVICE_URL", Label: "Service URL", Type: SettingURL}
	if err := editSetting(context.Background(), ui, setting, setting.Label, false, values); err != nil {
		t.Fatalf("editSetting() error = %v", err)
	}
	if got := values[setting.ID]; got.Action != SetupSet || got.Value != "https://service.example.test" {
		t.Fatalf("edited value = %+v, want valid URL", got)
	}
	if len(ui.menus) != 0 || !strings.Contains(strings.Join(ui.messages, "\n"), "must be an absolute http or https URL") {
		t.Fatalf("invalid value should be reported and retried without a menu: menus=%v messages=%v", ui.menus, ui.messages)
	}
}

func TestTerminalUISelectColorsSetupStatuses(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "terminal-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	ui := &TerminalUI{
		output:      output,
		reader:      bufio.NewReader(strings.NewReader("0\n")),
		interactive: true,
		color:       true,
	}
	if _, err := ui.Select("Settings", []string{
		"[REQUIRED] Database URL",
		"[SET] API endpoint",
		"[SET-NOT-APPLIED] API token",
		"[NEEDS ATTENTION] Optional key",
		"[OPTIONAL] Debug mode",
	}); err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\x1b[91m  1) [REQUIRED] Database URL\x1b[0m\n",
		"\x1b[32m  2) [SET] API endpoint\x1b[0m\n",
		"\x1b[36m  3) [SET-NOT-APPLIED] API token\x1b[0m\n",
		"\x1b[33m  4) [NEEDS ATTENTION] Optional key\x1b[0m\n",
		"  5) [OPTIONAL] Debug mode\n",
	} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("terminal output missing %q: %q", want, contents)
		}
	}
}

func TestRunSetupShowsNewValueAsNotAppliedUntilApplied(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{
		selects:     []int{1, 1, 0, 0},
		prompts:     []string{"staged-secret-value"},
		interactive: true,
	}

	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(ui.menus) < 3 {
		t.Fatalf("setup menus = %d, want pending status menu after editing", len(ui.menus))
	}
	menu := ui.menus[2]
	if !strings.Contains(menu, "[SET-NOT-APPLIED]") || !strings.Contains(menu, "DATABASE_URL = sta...lue") || strings.Contains(menu, "staged-secret-value") || strings.Contains(menu, "[REQUIRED]") {
		t.Fatalf("newly entered required value did not show pending status: %s", menu)
	}
}

func TestRunSetupMarksMissingProviderGroupRequired(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}
	if err := runSetupForTest(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if !strings.Contains(ui.menus[0], "[REQUIRED] Database / PostgreSQL") {
		t.Fatalf("missing required database group is not marked required: %s", ui.menus[0])
	}
}

func TestSetupDisplaysOrdinaryValuesAndMasksSecrets(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog = nil
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "DB_MAX_CONNS", Label: "DB_MAX_CONNS", Type: SettingString},
		{ID: "RESEND_API_KEY", Label: "Resend API key", Type: SettingString, Secret: true},
	}
	project := testProjectContext(t, manifest)
	store := &memorySetupStateStore{saved: map[string]setupDisplayedValue{
		"DB_MAX_CONNS":   {value: "25", found: true},
		"RESEND_API_KEY": {value: "abcdefghijklmnop", found: true},
	}}
	client := &fakeAdapterClient{readinessQueue: [][]Check{{
		{ID: "DB_MAX_CONNS", Status: CheckReady},
		{ID: "RESEND_API_KEY", Status: CheckReady},
	}}}
	ui := &fakeSetupUI{selects: []int{1, 0, 0}, interactive: true}
	if err := runSetupWithState(context.Background(), project, client, ui, store); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	menu := ui.menus[1]
	if !strings.Contains(menu, "[SET] DB_MAX_CONNS = 25") || strings.Contains(menu, "DB_MAX_CONNS — DB_MAX_CONNS") {
		t.Fatalf("ordinary configured value was duplicated or not shown once: %s", menu)
	}
	if !strings.Contains(menu, "RESEND_API_KEY — Resend API key = abc...nop") || strings.Contains(menu, "abcdefghijklmnop") {
		t.Fatalf("secret value preview was not masked: %s", menu)
	}
}

func TestSetupSettingNameAvoidsDuplicateIdentifier(t *testing.T) {
	for _, test := range []struct {
		setting Setting
		want    string
	}{
		{setting: Setting{ID: "DB_MAX_CONNS", Label: "DB_MAX_CONNS"}, want: "DB_MAX_CONNS"},
		{setting: Setting{ID: "DB_MAX_CONNS", Label: "Maximum database connections"}, want: "DB_MAX_CONNS — Maximum database connections"},
	} {
		if got := setupSettingName(test.setting); got != test.want {
			t.Errorf("setupSettingName(%+v) = %q, want %q", test.setting, got, test.want)
		}
	}
}

func TestMaskSetupSecretShowsThreeCharactersAtEachEndAndOnlyEndsWhenShort(t *testing.T) {
	for _, test := range []struct {
		value string
		want  string
	}{
		{value: "abcdefghijkl", want: "abc...jkl"},
		{value: "123456", want: "1****6"},
		{value: "12345", want: "1****5"},
		{value: "x", want: "*"},
	} {
		if got := maskSetupSecret(test.value); got != test.want {
			t.Errorf("maskSetupSecret(%q) = %q, want %q", test.value, got, test.want)
		}
	}
}

func TestRunSetupResetRestoresLastSavedValue(t *testing.T) {
	project := testProjectContext(t, validManifest())
	store := &memorySetupStateStore{saved: map[string]setupDisplayedValue{
		"DATABASE_URL": {value: "before-secret-value", found: true},
	}}
	firstClient := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	firstUI := &fakeSetupUI{
		selects:     []int{1, 1, 0, 0},
		prompts:     []string{"after-secret-value"},
		interactive: true,
	}
	if err := runSetupWithState(context.Background(), project, firstClient, firstUI, store); err != nil {
		t.Fatalf("first RunSetup() error = %v", err)
	}
	if got := store.draft["DATABASE_URL"]; got.Action != SetupSet || got.Value != "after-secret-value" {
		t.Fatalf("persisted draft = %+v, want changed value", got)
	}

	secondClient := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	secondUI := &fakeSetupUI{selects: []int{2, 1, 1, 0, 0}, interactive: true}
	if err := runSetupWithState(context.Background(), project, secondClient, secondUI, store); err != nil {
		t.Fatalf("second RunSetup() error = %v", err)
	}
	if len(store.draft) != 0 {
		t.Fatalf("draft after reset = %+v, want empty", store.draft)
	}
	if got := strings.Join(secondUI.menus, "\n"); !strings.Contains(got, "bef...lue") || strings.Contains(got, "aft...lue") {
		t.Fatalf("reset did not restore and display the saved secret: %s", got)
	}
	if len(firstClient.calls) != 1 || len(secondClient.calls) != 1 {
		t.Fatalf("reset unexpectedly applied setup: first=%v second=%v", actions(firstClient.calls), actions(secondClient.calls))
	}
}

func TestRunSetupBackFromResetConfirmationPreservesDraft(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	store := &memorySetupStateStore{
		saved: map[string]setupDisplayedValue{"DATABASE_URL": {value: "before-secret-value", found: true}},
		draft: SetupValues{"DATABASE_URL": {Action: SetupSet, Value: "after-secret-value"}},
	}
	ui := &fakeSetupUI{selects: []int{2, 0}, interactive: true}

	if err := runSetupWithState(context.Background(), project, client, ui, store); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if got := store.draft["DATABASE_URL"]; got.Action != SetupSet || got.Value != "after-secret-value" {
		t.Fatalf("draft after backing out of reset confirmation = %+v, want unchanged draft", got)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only", client.calls)
	}
}

func TestRunSetupKeepEditingFromResetConfirmationPreservesDraft(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	store := &memorySetupStateStore{
		saved: map[string]setupDisplayedValue{"DATABASE_URL": {value: "before-secret-value", found: true}},
		draft: SetupValues{"DATABASE_URL": {Action: SetupSet, Value: "after-secret-value"}},
	}
	ui := &fakeSetupUI{selects: []int{2, 2, 0}, interactive: true}

	if err := runSetupWithState(context.Background(), project, client, ui, store); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if got := store.draft["DATABASE_URL"]; got.Action != SetupSet || got.Value != "after-secret-value" {
		t.Fatalf("draft after choosing Keep editing = %+v, want unchanged draft", got)
	}
	if got := strings.Count(strings.Join(ui.menus, "\n"), "Review and apply changes"); got != 2 {
		t.Fatalf("top-level setup menu shown %d times, want it reopened after Keep editing", got)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only", client.calls)
	}
}

func TestProjectSetupDraftPersistsSecretsSeparatelyAndResetRestoresAppliedValues(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "RESEND_API_KEY", Label: "Resend API key", Type: SettingString, Secret: true},
	)
	project := testProjectContext(t, manifest)
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	backend := newFakeKeyring()
	ctx := context.Background()
	settings := project.Manifest.OPS.Setup.Settings
	store, err := newProjectSetupStateStoreWithBackend(project, backend, settingsPath)
	if err != nil {
		t.Fatalf("newProjectSetupStateStoreWithBackend() error = %v", err)
	}
	for _, applied := range []struct{ id, value string }{
		{id: "DB_MAX_CONNS", value: "12"},
		{id: "RESEND_API_KEY", value: "applied-secret-value"},
	} {
		if err := store.applied.Set(ctx, applied.id, applied.value); err != nil {
			t.Fatalf("save applied setting %q: %v", applied.id, err)
		}
	}
	draft := make(SetupValues, len(settings))
	for _, setting := range settings {
		draft[setting.ID] = SettingInput{Action: SetupKeep}
	}
	draft["DB_MAX_CONNS"] = SettingInput{Action: SetupSet, Value: "24"}
	draft["RESEND_API_KEY"] = SettingInput{Action: SetupSet, Value: "draft-secret-value"}
	if err := store.save(ctx, settings, draft); err != nil {
		t.Fatalf("save setup draft: %v", err)
	}

	draftData, err := os.ReadFile(settingsPath + ".draft")
	if err != nil {
		t.Fatalf("read draft file: %v", err)
	}
	if !strings.Contains(string(draftData), "24") || strings.Contains(string(draftData), "draft-secret-value") || strings.Contains(string(draftData), "applied-secret-value") {
		t.Fatalf("draft file must contain ordinary values only: %s", draftData)
	}

	reloaded, err := newProjectSetupStateStoreWithBackend(project, backend, settingsPath)
	if err != nil {
		t.Fatalf("reopen setup state store: %v", err)
	}
	state, err := reloaded.load(ctx, settings)
	if err != nil {
		t.Fatalf("load setup draft after reopening: %v", err)
	}
	if got := state.values["DB_MAX_CONNS"]; got.Action != SetupSet || got.Value != "24" {
		t.Fatalf("reloaded ordinary draft = %+v, want 24", got)
	}
	if got := state.values["RESEND_API_KEY"]; got.Action != SetupSet || got.Value != "draft-secret-value" {
		t.Fatalf("reloaded secret draft = %+v, want draft secret", got)
	}

	reset, err := reloaded.reset(ctx, settings)
	if err != nil {
		t.Fatalf("reset setup draft: %v", err)
	}
	for id, want := range map[string]string{"DB_MAX_CONNS": "12", "RESEND_API_KEY": "applied-secret-value"} {
		if got := reset.values[id]; got.Action != SetupKeep {
			t.Errorf("reset value for %s = %+v, want keep", id, got)
		}
		if got := reset.current[id]; !got.found || got.value != want {
			t.Errorf("reset current value for %s = %+v, want %q", id, got, want)
		}
	}
	if _, err := os.Stat(settingsPath + ".draft"); !os.IsNotExist(err) {
		t.Errorf("draft file after reset stat error = %v, want not-exist", err)
	}
	if _, found, err := reloaded.secretDrafts.Get(ctx, setupDraftSecretKey("RESEND_API_KEY")); err != nil || found {
		t.Errorf("secret draft after reset = (found %t, error %v), want absent", found, err)
	}
}

func runSetupForTest(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	return runSetupWithState(ctx, project, client, ui, &memorySetupStateStore{})
}

type memorySetupStateStore struct {
	saved map[string]setupDisplayedValue
	draft SetupValues
}

func (store *memorySetupStateStore) load(ctx context.Context, settings []Setting) (setupState, error) {
	if err := ctx.Err(); err != nil {
		return setupState{}, err
	}
	state := setupState{values: make(SetupValues, len(settings)), current: make(map[string]setupDisplayedValue, len(settings))}
	for _, setting := range settings {
		state.values[setting.ID] = SettingInput{Action: SetupKeep}
		state.current[setting.ID] = store.saved[setting.ID]
		if input, found := store.draft[setting.ID]; found {
			state.values[setting.ID] = input
			state.draftSet = true
			if input.Action == SetupSet {
				state.current[setting.ID] = setupDisplayedValue{value: input.Value, found: true, isDraft: true}
			} else if input.Action == SetupClear {
				state.current[setting.ID] = setupDisplayedValue{isDraft: true}
			}
		}
	}
	return state, nil
}

func (store *memorySetupStateStore) save(ctx context.Context, settings []Setting, values SetupValues) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store.draft = make(SetupValues)
	for _, setting := range settings {
		input := values[setting.ID]
		if input.Action != SetupKeep {
			store.draft[setting.ID] = input
		}
	}
	return nil
}

func (store *memorySetupStateStore) reset(ctx context.Context, settings []Setting) (setupState, error) {
	store.draft = nil
	return store.load(ctx, settings)
}

func (store *memorySetupStateStore) clear(ctx context.Context, settings []Setting) error {
	store.draft = nil
	return ctx.Err()
}

type fakeAdapterClient struct {
	calls          []AdapterRequest
	readinessQueue [][]Check
	callErrors     map[AdapterAction]error
}

func (client *fakeAdapterClient) Call(_ context.Context, request AdapterRequest) (AdapterResponse, error) {
	copyRequest := request
	copyRequest.Values = cloneSetupValues(request.Values)
	client.calls = append(client.calls, copyRequest)
	if err := client.callErrors[request.Action]; err != nil {
		return AdapterResponse{}, err
	}
	if request.Action == AdapterReadiness {
		if len(client.readinessQueue) == 0 {
			return AdapterResponse{}, errors.New("test readiness queue exhausted")
		}
		checks := client.readinessQueue[0]
		client.readinessQueue = client.readinessQueue[1:]
		return AdapterResponse{Version: AdapterProtocolVersion, Checks: checks}, nil
	}
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

type fakeSetupUI struct {
	interactive    bool
	selects        []int
	prompts        []string
	promptSettings []Setting
	confirms       []bool
	messages       []string
	menus          []string
}

func (ui *fakeSetupUI) Interactive() bool      { return ui.interactive }
func (ui *fakeSetupUI) Info(message string)    { ui.messages = append(ui.messages, message) }
func (ui *fakeSetupUI) Success(message string) { ui.messages = append(ui.messages, message) }
func (ui *fakeSetupUI) Warn(message string)    { ui.messages = append(ui.messages, message) }
func (ui *fakeSetupUI) Error(message string)   { ui.messages = append(ui.messages, message) }

func (ui *fakeSetupUI) Select(title string, options []string) (int, error) {
	ui.menus = append(ui.menus, title+"\n"+strings.Join(options, "\n"))
	if len(ui.selects) == 0 {
		return 0, io.EOF
	}
	choice := ui.selects[0]
	ui.selects = ui.selects[1:]
	return choice, nil
}

func (ui *fakeSetupUI) Prompt(setting Setting) (string, error) {
	ui.promptSettings = append(ui.promptSettings, setting)
	if len(ui.prompts) == 0 {
		return "", io.EOF
	}
	value := ui.prompts[0]
	ui.prompts = ui.prompts[1:]
	return value, nil
}

func (ui *fakeSetupUI) Confirm(message string) (bool, error) {
	ui.messages = append(ui.messages, message)
	if len(ui.confirms) == 0 {
		return false, io.EOF
	}
	confirmed := ui.confirms[0]
	ui.confirms = ui.confirms[1:]
	return confirmed, nil
}

func testProjectContext(t *testing.T, manifest Manifest) ProjectContext {
	t.Helper()
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	return ProjectContext{Dir: t.TempDir(), Manifest: normalized}
}

func actions(requests []AdapterRequest) []AdapterAction {
	result := make([]AdapterAction, len(requests))
	for index, request := range requests {
		result[index] = request.Action
	}
	return result
}

func TestEditSettingGeneratesSecretAndDisplaysItOnce(t *testing.T) {
	setting := Setting{
		ID:      "BACKUP_KEY",
		Label:   "Backup key",
		Type:    SettingString,
		Secret:  true,
		Pattern: `^[0-9a-f]{64}$`,
		Generate: &SettingGenerator{
			Encoding: "hex",
			Bytes:    32,
		},
	}
	t.Run("visible generate action displays once and stages after save confirmation", func(t *testing.T) {
		ui := &fakeSetupUI{selects: []int{2}, confirms: []bool{true}, interactive: true}
		values := SetupValues{"BACKUP_KEY": {Action: SetupKeep}}
		if err := editSetting(context.Background(), ui, setting, setting.Label, true, values); err != nil {
			t.Fatalf("editSetting() error = %v", err)
		}
		generated := values[setting.ID].Value
		if values[setting.ID].Action != SetupSet || len(generated) != 64 {
			t.Fatalf("staged value = %+v, want a 64-character generated secret", values[setting.ID])
		}
		if count := strings.Count(strings.Join(ui.messages, "\n"), generated); count != 1 {
			t.Fatalf("generated value appeared %d times in setup messages, want exactly once", count)
		}
		menu := strings.Join(ui.menus, "\n")
		for _, want := range []string{"Enter a custom value (input hidden)", "Generate and display once"} {
			if !strings.Contains(menu, want) {
				t.Fatalf("setting action menu missing %q: %s", want, menu)
			}
		}
		messages := strings.Join(ui.messages, "\n")
		if !strings.Contains(messages, "secure notes") || strings.Contains(messages, ":generate") {
			t.Fatalf("generation guidance is incomplete or still describes the hidden command: %s", messages)
		}
	})
	t.Run("declining save confirmation does not stage key", func(t *testing.T) {
		ui := &fakeSetupUI{selects: []int{2}, confirms: []bool{false}, interactive: true}
		values := SetupValues{"BACKUP_KEY": {Action: SetupKeep}}
		if err := editSetting(context.Background(), ui, setting, setting.Label, true, values); err != nil {
			t.Fatalf("editSetting() error = %v", err)
		}
		if got := values[setting.ID]; got.Action != SetupKeep {
			t.Fatalf("setting after declining save confirmation = %+v, want unchanged value", got)
		}
		if !strings.Contains(strings.Join(ui.messages, "\n"), "Key was not staged") {
			t.Fatalf("declining save confirmation did not explain the result: %v", ui.messages)
		}
	})
	t.Run("manual custom value remains available", func(t *testing.T) {
		customValue := strings.Repeat("a", 64)
		ui := &fakeSetupUI{selects: []int{1}, prompts: []string{customValue}, interactive: true}
		values := SetupValues{"BACKUP_KEY": {Action: SetupKeep}}
		if err := editSetting(context.Background(), ui, setting, setting.Label, true, values); err != nil {
			t.Fatalf("editSetting() error = %v", err)
		}
		if got := values[setting.ID]; got.Action != SetupSet || got.Value != customValue {
			t.Fatalf("custom value = %+v, want selected value staged", got)
		}
		if strings.Contains(strings.Join(ui.messages, "\n"), customValue) {
			t.Fatal("manually entered secret was displayed")
		}
	})
}
