package project

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateProjectMenuActionsKeepsProviderIndependentFromAdapter(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.MenuActions = &ProjectMenuActionsSpec{Provider: "ksef"}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if manifest.OPS.Adapter != "sample" || manifest.OPS.MenuActions.Provider != "ksef" {
		t.Fatalf("provider unexpectedly replaced adapter: %+v", manifest.OPS)
	}
}

func TestLoadParsesOptionalProjectMenuActions(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: menu-actions
ops:
  version: 1
  adapter: sample
  menu_actions:
    provider: sample-actions
    submenu: false
  setup:
    settings: []
`)
	manifest, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if manifest.OPS.MenuActions == nil || manifest.OPS.MenuActions.Provider != "sample-actions" || manifest.OPS.MenuActions.Submenu == nil || *manifest.OPS.MenuActions.Submenu {
		t.Fatalf("menu_actions was not decoded as declared: %+v", manifest.OPS.MenuActions)
	}
}

func TestLoadDefaultsProjectMenuActionSubmenuToTrue(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: menu-actions
ops:
  version: 1
  adapter: sample
  menu_actions:
    provider: sample-actions
  setup:
    settings: []
`)
	manifest, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !defaultProjectMenuActionSubmenu(manifest.OPS.MenuActions) {
		t.Fatal("omitted submenu did not default to true")
	}
}

func TestValidateProjectMenuActionsRejectsInvalidProviderAndNativeMenuComposition(t *testing.T) {
	for _, test := range []struct {
		name     string
		provider string
		native   bool
	}{
		{name: "path-like provider", provider: "../ksef"},
		{name: "uppercase provider", provider: "KSeF"},
		{name: "native menu replacement", provider: "ksef", native: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := validManifest()
			manifest.OPS.MenuActions = &ProjectMenuActionsSpec{Provider: test.provider}
			if test.native {
				manifest.OPS.Adapter = ""
				manifest.OPS.NativeMenu = &NativeMenuSpec{Run: []string{"project-menu"}}
			}
			if err := Validate(manifest); err == nil {
				t.Fatal("Validate() succeeded for invalid project menu action configuration")
			}
		})
	}
}

func TestProjectMenuActionResponseRejectsUnboundedOrUnknownData(t *testing.T) {
	for _, test := range []struct {
		name string
		data string
	}{
		{name: "unknown field", data: `{"version":1,"title":"Actions","actions":[],"command":"sh"}`},
		{name: "trailing JSON", data: `{"version":1,"title":"Actions","actions":[]} {}`},
		{name: "not an object", data: `[]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeProjectMenuActionResponse([]byte(test.data)); err == nil {
				t.Fatal("decodeProjectMenuActionResponse() succeeded for invalid response")
			}
		})
	}
	if _, err := decodeProjectMenuActionResponse(make([]byte, maxProjectMenuActionResponseSize+1)); err == nil {
		t.Fatal("decodeProjectMenuActionResponse() accepted an oversized response")
	}
}

func TestValidateProjectMenuActionRequiresOPSConfirmationForMutation(t *testing.T) {
	mutating := ProjectMenuAction{ID: "release.activate", Title: "Activate release", Mutates: true}
	if err := validateProjectMenuAction(mutating); err == nil {
		t.Fatal("mutating action without confirmation was accepted")
	}
	mutating.Confirmation = "Activate this release?"
	if err := validateProjectMenuAction(mutating); err != nil {
		t.Fatalf("valid mutating action rejected: %v", err)
	}
	readOnly := ProjectMenuAction{ID: "release.list", Title: "List releases", Confirmation: "confirm"}
	if err := validateProjectMenuAction(readOnly); err == nil {
		t.Fatal("read-only action supplied a mutation confirmation")
	}
}

func TestValidateProjectMenuActionParameterDefaultAndEnum(t *testing.T) {
	action := ProjectMenuAction{
		ID:    "release.select",
		Title: "Select release",
		Parameters: []ProjectMenuActionParameter{{
			ID: "release", Label: "Release", Type: SettingString, Required: boolPointer(true),
			Default: "staging", Enum: []string{"staging", "production"},
		}},
	}
	if err := validateProjectMenuAction(action); err != nil {
		t.Fatalf("valid parameter rejected: %v", err)
	}
	action.Parameters[0].Default = "unknown"
	if err := validateProjectMenuAction(action); err == nil {
		t.Fatal("default outside the enum was accepted")
	}
}

func TestProjectMenuActionParameterRequiredDefaultsToTrue(t *testing.T) {
	parameter := ProjectMenuActionParameter{ID: "name", Label: "Name"}
	if !projectMenuActionParameterRequired(parameter) {
		t.Fatal("omitted required flag did not default to true")
	}
	parameter.Required = boolPointer(false)
	if projectMenuActionParameterRequired(parameter) {
		t.Fatal("explicit required:false was treated as required")
	}
}

func TestProjectMenuActionResponseEnvelopeRequiresVersionAndOperationShape(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation string
		response  ProjectMenuActionResponse
	}{
		{name: "missing version", operation: "list", response: ProjectMenuActionResponse{Title: "Actions"}},
		{name: "invalid list action", operation: "list", response: ProjectMenuActionResponse{Version: ProjectMenuActionProtocolVersion, Title: "Actions", Actions: []ProjectMenuAction{{ID: "bad id", Title: "Bad"}}}},
		{name: "unexpected invoke actions", operation: "invoke", response: ProjectMenuActionResponse{Version: ProjectMenuActionProtocolVersion, Actions: []ProjectMenuAction{{ID: "valid", Title: "Unexpected"}}}},
		{name: "invalid error code", operation: "invoke", response: ProjectMenuActionResponse{Version: ProjectMenuActionProtocolVersion, ErrorCode: "not safe"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateProjectMenuActionResponseEnvelope("sample-actions", test.operation, test.response); err == nil {
				t.Fatal("invalid provider envelope was accepted")
			}
		})
	}
}

func TestCommandProjectMenuActionClientUsesFixedExecutableName(t *testing.T) {
	project := testProjectContext(t, validManifest())
	project.Manifest.OPS.MenuActions = &ProjectMenuActionsSpec{Provider: "sample-actions"}
	var lookedUp string
	client := CommandProjectMenuActionClient{LookPath: func(name string) (string, error) {
		lookedUp = name
		return "", errors.New("not installed")
	}}
	_, err := client.Call(context.Background(), ProjectMenuActionRequest{
		Version: ProjectMenuActionProtocolVersion, Provider: "sample-actions", Operation: "list", Project: projectMenuActionProject(project),
	})
	if err == nil {
		t.Fatal("Call() succeeded without an installed provider")
	}
	if lookedUp != "nexssp-project-actions-sample-actions" {
		t.Fatalf("looked up executable %q", lookedUp)
	}
}

func TestProjectActionRequestDoesNotSerializeTheManifest(t *testing.T) {
	project := testProjectContext(t, validManifest())
	project.Manifest.OPS.MenuActions = &ProjectMenuActionsSpec{Provider: "sample-actions"}
	request := ProjectMenuActionRequest{
		Version:   ProjectMenuActionProtocolVersion,
		Provider:  "sample-actions",
		Operation: "list",
		Project:   projectMenuActionProject(project),
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	if strings.Contains(string(data), "DATABASE_URL") || strings.Contains(string(data), "postgresql.org") {
		t.Fatalf("action request unexpectedly included setup manifest details: %s", data)
	}
}

func TestFilteredProjectMenuActionEnvironmentDropsApplicationSecrets(t *testing.T) {
	got := filteredProjectMenuActionEnvironment([]string{
		"PATH=/usr/bin", "HOME=/home/operator", "SSH_AUTH_SOCK=/tmp/agent.sock",
		"DATABASE_URL=postgres://private", "OPENAI_API_KEY=private-token", "LANG=en_US.UTF-8",
	})
	joined := strings.Join(got, "\n")
	for _, expected := range []string{"PATH=/usr/bin", "HOME=/home/operator", "SSH_AUTH_SOCK=/tmp/agent.sock", "LANG=en_US.UTF-8"} {
		if !strings.Contains(joined, expected) {
			t.Errorf("filtered environment omitted %q: %v", expected, got)
		}
	}
	for _, forbidden := range []string{"DATABASE_URL", "OPENAI_API_KEY"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("filtered environment retained %q: %v", forbidden, got)
		}
	}
}

func TestRunProjectMenuActionSubmenuConfirmsAndPassesValidatedParameters(t *testing.T) {
	project := testProjectContext(t, validManifest())
	project.Manifest.OPS.MenuActions = &ProjectMenuActionsSpec{Provider: "sample-actions"}
	client := &fakeProjectMenuActionClient{responses: []ProjectMenuActionResponse{
		{
			Version: ProjectMenuActionProtocolVersion,
			Title:   "Project actions",
			Actions: []ProjectMenuAction{{
				ID: "schema.update", Title: "Update schema", Mutates: true,
				Confirmation: "Apply the schema update?",
				Parameters: []ProjectMenuActionParameter{{
					ID: "mode", Label: "Mode", Type: SettingString, Required: boolPointer(true),
					Enum: []string{"dry-run", "apply"},
				}},
			}},
		},
		{Version: ProjectMenuActionProtocolVersion, Message: "Schema update completed."},
		{Version: ProjectMenuActionProtocolVersion, Title: "Project actions"},
	}}
	ui := &fakeSetupUI{
		interactive: true,
		selects:     []int{1, 0},
		prompts:     []string{"apply"},
		confirms:    []bool{true},
	}
	if err := RunProjectMenuActionSubmenu(context.Background(), project, nil, client, ui); err != nil {
		t.Fatalf("RunProjectMenuActionSubmenu() error = %v", err)
	}
	if len(client.requests) != 3 {
		t.Fatalf("provider calls = %d, want list, invoke, list", len(client.requests))
	}
	invocation := client.requests[1]
	if invocation.Operation != "invoke" || invocation.ActionID != "schema.update" || invocation.Parameters["mode"] != "apply" {
		t.Fatalf("unexpected invocation request: %+v", invocation)
	}
	joined := strings.Join(ui.messages, "\n")
	if !strings.Contains(joined, "Apply the schema update?") || !strings.Contains(joined, "Schema update completed.") {
		t.Fatalf("confirmation or success message missing: %s", joined)
	}
}

func TestRunProjectMenuActionSubmenuDoesNotInvokeAfterDeclinedConfirmation(t *testing.T) {
	project := testProjectContext(t, validManifest())
	project.Manifest.OPS.MenuActions = &ProjectMenuActionsSpec{Provider: "sample-actions"}
	client := &fakeProjectMenuActionClient{responses: []ProjectMenuActionResponse{
		{Version: ProjectMenuActionProtocolVersion, Title: "Actions", Actions: []ProjectMenuAction{{ID: "mutate", Title: "Mutate", Mutates: true, Confirmation: "Proceed?"}}},
		{Version: ProjectMenuActionProtocolVersion, Title: "Actions"},
	}}
	ui := &fakeSetupUI{interactive: true, selects: []int{1, 0}, confirms: []bool{false}}
	if err := RunProjectMenuActionSubmenu(context.Background(), project, nil, client, ui); err != nil {
		t.Fatalf("RunProjectMenuActionSubmenu() error = %v", err)
	}
	for _, request := range client.requests {
		if request.Operation == "invoke" {
			t.Fatal("provider invoked after the user declined confirmation")
		}
	}
}

type fakeProjectMenuActionClient struct {
	responses []ProjectMenuActionResponse
	requests  []ProjectMenuActionRequest
}

func (client *fakeProjectMenuActionClient) Call(_ context.Context, request ProjectMenuActionRequest) (ProjectMenuActionResponse, error) {
	client.requests = append(client.requests, request)
	if len(client.responses) == 0 {
		return ProjectMenuActionResponse{}, errors.New("unexpected provider request")
	}
	response := client.responses[0]
	client.responses = client.responses[1:]
	return response, nil
}

func boolPointer(value bool) *bool { return &value }
