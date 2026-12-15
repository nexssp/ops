package project

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestRunSetupExitNeverApplies(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}

	if err := RunSetup(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only", client.calls)
	}
}

func TestRunSetupShowsProviderTypesAndSettingsStorage(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog["login"] = []string{"google"}
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "PUBLIC_URL", Label: "Service URL", Type: SettingURL, Provider: "google"},
	)
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{0}, interactive: true}
	if err := RunSetup(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	message := strings.Join(ui.messages, "\n")
	for _, want := range []string{"Login / Google", "Ordinary settings file (readable JSON, mode 0600)", "Secret settings are stored separately in the OS credential service"} {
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

func TestRunSetupConfirmsBeforeApplyAndNeverDisplaysValues(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{
		{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}},
		{{ID: "DATABASE_URL", Status: CheckReady, Required: true}},
	}}
	ui := &fakeSetupUI{selects: []int{1, 1, 1, 0, 2}, prompts: []string{"opaque-secret-value"}, confirms: []bool{true}, interactive: true}

	if err := RunSetup(context.Background(), project, client, ui); err != nil {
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
}

func TestRunSetupDeclinedConfirmationDoesNotApply(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{selects: []int{1, 1, 1, 0, 2, 0}, prompts: []string{"opaque-secret-value"}, confirms: []bool{false}, interactive: true}

	if err := RunSetup(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter calls = %+v, want readiness only", client.calls)
	}
}

func TestRunSetupClearsOptionalValueExplicitly(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog = nil
	manifest.OPS.Setup.Settings = []Setting{{ID: "DATA_DIR", Label: "Data directory", Type: SettingString}}
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATA_DIR", Status: CheckReady}}, {}}}
	ui := &fakeSetupUI{selects: []int{1, 1, 3, 0, 2}, confirms: []bool{true}, interactive: true}

	if err := RunSetup(context.Background(), project, client, ui); err != nil {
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
	if err := RunSetup(context.Background(), project, client, ui); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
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
		t.Fatalf("adapter action sequence = %v", got)
	}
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
	ui := &fakeSetupUI{selects: []int{1, 1, 1, 0, 2}, prompts: []string{"secret-do-not-print"}, confirms: []bool{true}, interactive: true}

	err := RunSetup(context.Background(), project, client, ui)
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
	if err := RunSetup(context.Background(), project, client, ui); err != nil {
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
	manifest.OPS.Setup.Catalog["login"] = []string{"google"}
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}}}
	ui := &fakeSetupUI{
		selects:     []int{2, 2, 1, 1, 1, 0, 0},
		prompts:     []string{"private-google-secret", "public-google-client-id"},
		interactive: true,
	}
	if err := RunSetup(context.Background(), project, client, ui); err != nil {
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
	manifest.OPS.Setup.Catalog["security"] = []string{"turnstile"}
	project := testProjectContext(t, manifest)
	client := &fakeAdapterClient{readinessQueue: [][]Check{{
		{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		{ID: "TURNSTILE_SITE_KEY", Status: CheckReady, Required: true},
		{ID: "TURNSTILE_SECRET_KEY", Status: CheckReady, Required: true},
	}}}
	ui := &fakeSetupUI{selects: []int{2, 0, 0}, interactive: true}

	if err := RunSetup(context.Background(), project, client, ui); err != nil {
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

func TestEditSettingOffersKeepAndClearOnlyForConfiguredValues(t *testing.T) {
	for _, test := range []struct {
		name      string
		required  bool
		status    CheckStatus
		wantKeep  bool
		wantClear bool
	}{
		{name: "required unset", required: true, status: CheckMissing},
		{name: "optional unset", status: CheckMissing},
		{name: "configured required", required: true, status: CheckReady, wantKeep: true},
		{name: "configured optional", status: CheckReady, wantKeep: true, wantClear: true},
		{name: "configured but invalid optional", status: CheckInvalid, wantKeep: true, wantClear: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ui := &fakeSetupUI{selects: []int{0}, interactive: true}
			setting := Setting{ID: "VALUE", Label: "Value"}
			checks := []Check{{ID: setting.ID, Status: test.status}}
			if err := editSetting(context.Background(), ui, setting, setting.Label, test.required, SetupValues{}, checks); err != nil {
				t.Fatalf("editSetting() error = %v", err)
			}
			gotKeep := strings.Contains(ui.menus[0], "Keep current value")
			if gotKeep != test.wantKeep {
				t.Fatalf("keep-current option present = %t, want %t: %s", gotKeep, test.wantKeep, ui.menus[0])
			}
			gotClear := strings.Contains(ui.menus[0], "Clear this optional value")
			if gotClear != test.wantClear {
				t.Fatalf("clear option present = %t, want %t: %s", gotClear, test.wantClear, ui.menus[0])
			}
		})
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
		"[PENDING] API token — new value entered",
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
		"\x1b[36m  3) [PENDING] API token — new value entered\x1b[0m\n",
		"\x1b[33m  4) [NEEDS ATTENTION] Optional key\x1b[0m\n",
		"  5) [OPTIONAL] Debug mode\n",
	} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("terminal output missing %q: %q", want, contents)
		}
	}
}

func TestRunSetupShowsNewValueAsPendingUntilApplied(t *testing.T) {
	project := testProjectContext(t, validManifest())
	client := &fakeAdapterClient{readinessQueue: [][]Check{{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}}}
	ui := &fakeSetupUI{
		selects:     []int{1, 1, 1, 0, 0},
		prompts:     []string{"staged-secret-value"},
		interactive: true,
	}

	if err := RunSetup(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunSetup() error = %v", err)
	}
	if len(ui.menus) < 4 {
		t.Fatalf("setup menus = %d, want pending status menu after editing", len(ui.menus))
	}
	menu := ui.menus[3]
	if !strings.Contains(menu, "[PENDING]") || !strings.Contains(menu, "new value entered") || strings.Contains(menu, "[REQUIRED]") {
		t.Fatalf("newly entered required value did not show pending status: %s", menu)
	}
	if strings.Contains(menu, "staged-secret-value") {
		t.Fatal("setup menu displayed the staged secret value")
	}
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
	interactive bool
	selects     []int
	prompts     []string
	confirms    []bool
	messages    []string
	menus       []string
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

func (ui *fakeSetupUI) Prompt(_ Setting) (string, error) {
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
