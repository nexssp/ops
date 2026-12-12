package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// ProjectMenuActionProtocolVersion versions the optional project action-provider JSON contract.
	ProjectMenuActionProtocolVersion = 1

	maxProjectMenuActionRequestSize  = 4 << 20
	maxProjectMenuActionResponseSize = 1 << 20
	maxProjectMenuActions            = 128
	maxProjectMenuActionParameters   = 32
	maxProjectMenuActionEnumValues   = 256
)

var projectMenuActionIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,319}$`)

// ValidateProjectMenuActions validates an optional provider identifier. The
// identifier is independent of ops.adapter and is never treated as a command.
func ValidateProjectMenuActions(manifest Manifest) error {
	spec := manifest.OPS.MenuActions
	if spec == nil {
		return nil
	}
	if manifest.OPS.NativeMenu != nil {
		return fmt.Errorf("ops.menu_actions cannot be combined with ops.native_menu because the native menu replaces the shared lifecycle menu")
	}
	if !adapterIDPattern.MatchString(spec.Provider) {
		return fmt.Errorf("ops.menu_actions.provider must be a lowercase identifier using letters, numbers, and hyphens")
	}
	return nil
}

// ProjectMenuActionsSpec enables a fixed, project-owned action provider while
// keeping OPS lifecycle actions available. Provider is an identifier, never a
// command or path. Submenu defaults to true when omitted.
type ProjectMenuActionsSpec struct {
	Provider string `yaml:"provider" json:"provider"`
	Submenu  *bool  `yaml:"submenu,omitempty" json:"submenu,omitempty"`
}

// ProjectMenuActionTarget is a sanitized copy of the selected private VPS
// profile and project binding. It contains no private keys or application
// secret values.
type ProjectMenuActionTarget struct {
	Profile string           `json:"profile"`
	SSH     VPSSSHConfig     `json:"ssh"`
	Project VPSProjectTarget `json:"project"`
}

// ProjectMenuActionParameter describes one bounded, non-secret input collected
// by OPS before invoking an action.
type ProjectMenuActionParameter struct {
	ID          string      `json:"id"`
	Label       string      `json:"label"`
	Description string      `json:"description,omitempty"`
	Type        SettingType `json:"type,omitempty"`
	Required    *bool       `json:"required,omitempty"`
	Default     string      `json:"default,omitempty"`
	Enum        []string    `json:"enum,omitempty"`
}

// ProjectMenuAction is a provider-defined menu entry. OPS owns the confirmation
// prompt for every action marked Mutates.
type ProjectMenuAction struct {
	ID           string                       `json:"id"`
	Title        string                       `json:"title"`
	Description  string                       `json:"description,omitempty"`
	Mutates      bool                         `json:"mutates,omitempty"`
	Confirmation string                       `json:"confirmation,omitempty"`
	Parameters   []ProjectMenuActionParameter `json:"parameters,omitempty"`
}

// ProjectMenuActionProject carries only the project directory and validated
// identifiers; setup values and the full manifest are never sent to providers.
type ProjectMenuActionProject struct {
	Directory string `json:"directory"`
	Name      string `json:"name"`
	Adapter   string `json:"adapter"`
	Provider  string `json:"provider"`
}

// ProjectMenuActionRequest is sent to the fixed provider executable on stdin.
type ProjectMenuActionRequest struct {
	Version    int                      `json:"version"`
	Provider   string                   `json:"provider"`
	Operation  string                   `json:"operation"`
	Project    ProjectMenuActionProject `json:"project"`
	Target     *ProjectMenuActionTarget `json:"target,omitempty"`
	ActionID   string                   `json:"action_id,omitempty"`
	Parameters map[string]string        `json:"parameters,omitempty"`
}

// ProjectMenuActionResponse is returned on stdout. ErrorCode is a stable,
// non-sensitive identifier; raw provider stderr is never shown to the user.
type ProjectMenuActionResponse struct {
	Version   int                 `json:"version"`
	Title     string              `json:"title,omitempty"`
	Actions   []ProjectMenuAction `json:"actions,omitempty"`
	Message   string              `json:"message,omitempty"`
	ErrorCode string              `json:"error_code,omitempty"`
}

// ProjectMenuActionClient is injectable so the composition and confirmation
// behavior can be tested without launching a real project provider.
type ProjectMenuActionClient interface {
	Call(context.Context, ProjectMenuActionRequest) (ProjectMenuActionResponse, error)
}

// ProjectMenuActionTargetResolver supplies sanitized target routing to an
// action provider without exposing secret-store values or private key contents.
type ProjectMenuActionTargetResolver interface {
	ResolveProjectMenuActionTarget(ProjectContext) (*ProjectMenuActionTarget, error)
}

func resolveProjectMenuActionTarget(client AdapterClient, project ProjectContext) (*ProjectMenuActionTarget, error) {
	if project.Manifest.OPS.Adapter != "vps" {
		return nil, nil
	}
	resolver, ok := client.(ProjectMenuActionTargetResolver)
	if !ok {
		return nil, fmt.Errorf("built-in VPS adapter cannot provide action target context")
	}
	return resolver.ResolveProjectMenuActionTarget(project)
}

func projectMenuActionProject(project ProjectContext) ProjectMenuActionProject {
	return ProjectMenuActionProject{
		Directory: project.Dir,
		Name:      project.Manifest.Project.Name,
		Adapter:   project.Manifest.OPS.Adapter,
		Provider:  project.Manifest.OPS.MenuActions.Provider,
	}
}

// CommandProjectMenuActionClient resolves only the fixed executable name
// nexssp-project-actions-<provider> on PATH; manifests cannot supply commands.
type CommandProjectMenuActionClient struct {
	LookPath func(string) (string, error)
}

// Call sends one bounded request to a project action provider and validates its
// response before any provider-controlled text or action reaches the UI.
func (client CommandProjectMenuActionClient) Call(ctx context.Context, request ProjectMenuActionRequest) (ProjectMenuActionResponse, error) {
	if err := validateProjectMenuActionRequest(request); err != nil {
		return ProjectMenuActionResponse{}, err
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return ProjectMenuActionResponse{}, fmt.Errorf("encode project action request")
	}
	defer clear(payload)
	if len(payload) > maxProjectMenuActionRequestSize {
		return ProjectMenuActionResponse{}, fmt.Errorf("project action request exceeds the size limit")
	}

	lookPath := client.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	executableName := "nexssp-project-actions-" + request.Provider
	executable, err := lookPath(executableName)
	if err != nil {
		return ProjectMenuActionResponse{}, fmt.Errorf("project action provider %q is not installed", request.Provider)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return ProjectMenuActionResponse{}, fmt.Errorf("resolve project action provider %q", request.Provider)
	}
	timeout := 2 * time.Minute
	if request.Operation == "invoke" {
		timeout = 20 * time.Minute
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(callCtx, executable)
	command.Dir = request.Project.Directory
	command.Env = filteredProjectMenuActionEnvironment(os.Environ())
	command.Stdin = bytes.NewReader(payload)
	command.Stderr = io.Discard
	output := &limitedBuffer{limit: maxProjectMenuActionResponseSize}
	command.Stdout = output
	if err := command.Run(); err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return ProjectMenuActionResponse{}, fmt.Errorf("project action provider %q timed out", request.Provider)
		}
		return ProjectMenuActionResponse{}, fmt.Errorf("project action provider %q failed", request.Provider)
	}
	response, err := decodeProjectMenuActionResponse(output.Bytes())
	if err != nil {
		return ProjectMenuActionResponse{}, err
	}
	if err := validateProjectMenuActionResponseEnvelope(request.Provider, request.Operation, response); err != nil {
		return ProjectMenuActionResponse{}, err
	}
	return response, nil
}

func filteredProjectMenuActionEnvironment(environment []string) []string {
	allowed := map[string]struct{}{
		"PATH": {}, "HOME": {}, "USER": {}, "LOGNAME": {}, "TMPDIR": {}, "TEMP": {}, "TMP": {},
		"SSH_AUTH_SOCK": {}, "SSH_AGENT_PID": {}, "XDG_RUNTIME_DIR": {}, "LANG": {}, "LC_ALL": {},
		"LC_CTYPE": {}, "TERM": {}, "SYSTEMROOT": {}, "WINDIR": {}, "PATHEXT": {},
	}
	filtered := make([]string, 0, len(environment))
	seen := make(map[string]struct{}, len(environment))
	for _, entry := range environment {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		canonical := strings.ToUpper(name)
		if _, exists := allowed[canonical]; !exists && !strings.HasPrefix(canonical, "LC_") {
			continue
		}
		if _, exists := seen[canonical]; exists {
			continue
		}
		seen[canonical] = struct{}{}
		filtered = append(filtered, entry)
	}
	return filtered
}

// ProjectMenuActionError preserves only the provider ID and stable error code.
type ProjectMenuActionError struct {
	Provider string
	Code     string
}

func (err ProjectMenuActionError) Error() string {
	return fmt.Sprintf("project action provider %q returned error %q", err.Provider, err.Code)
}

func decodeProjectMenuActionResponse(data []byte) (ProjectMenuActionResponse, error) {
	if len(data) == 0 || len(data) > maxProjectMenuActionResponseSize {
		return ProjectMenuActionResponse{}, fmt.Errorf("project action provider returned an empty or oversized response")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var response ProjectMenuActionResponse
	if err := decoder.Decode(&response); err != nil {
		return ProjectMenuActionResponse{}, fmt.Errorf("decode project action provider response")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ProjectMenuActionResponse{}, fmt.Errorf("project action provider returned trailing data")
	}
	return response, nil
}

func validateProjectMenuActionRequest(request ProjectMenuActionRequest) error {
	if request.Version != ProjectMenuActionProtocolVersion {
		return fmt.Errorf("project action request has an unsupported protocol version")
	}
	if !adapterIDPattern.MatchString(request.Provider) || request.Project.Provider != request.Provider {
		return fmt.Errorf("project action request does not match the declared provider")
	}
	if request.Project.Directory == "" || !filepath.IsAbs(request.Project.Directory) || hasControlCharacters(request.Project.Directory) {
		return fmt.Errorf("project action request has an invalid project directory")
	}
	if strings.TrimSpace(request.Project.Name) == "" || len(request.Project.Name) > 200 || hasControlCharacters(request.Project.Name) || !adapterIDPattern.MatchString(request.Project.Adapter) {
		return fmt.Errorf("project action request has invalid project identity")
	}
	if request.Target != nil {
		if request.Project.Adapter != "vps" {
			return fmt.Errorf("project action target is available only to the built-in VPS adapter")
		}
		if err := validateProjectMenuActionTarget(request.Project.Name, *request.Target); err != nil {
			return err
		}
	}
	switch request.Operation {
	case "list":
		if request.ActionID != "" || len(request.Parameters) != 0 {
			return fmt.Errorf("list project actions request must not contain action input")
		}
	case "invoke":
		if !projectMenuActionIDPattern.MatchString(request.ActionID) {
			return fmt.Errorf("invoke project action request has an invalid action ID")
		}
		if len(request.Parameters) > maxProjectMenuActionParameters {
			return fmt.Errorf("project action request exceeds the parameter limit")
		}
		for name, value := range request.Parameters {
			if !manifestIDPattern.MatchString(name) || len(value) > 4096 || hasControlCharacters(value) {
				return fmt.Errorf("project action request contains an invalid parameter")
			}
		}
	default:
		return fmt.Errorf("project action request has an unsupported operation")
	}
	return nil
}

func validateProjectMenuActionTarget(projectName string, target ProjectMenuActionTarget) error {
	profile := VPSProfile{
		SSH: target.SSH,
		Projects: map[string]VPSProjectTarget{
			projectName: target.Project,
		},
	}
	config := TargetProfilesFile{
		Version:  TargetProfilesVersion,
		Profiles: map[string]VPSProfile{target.Profile: profile},
	}
	if err := ValidateTargetProfiles(config); err != nil {
		return fmt.Errorf("project action target context is invalid")
	}
	return nil
}

func validateProjectMenuActionResponse(operation string, response ProjectMenuActionResponse) error {
	if len(response.Message) > 4096 || hasControlCharacters(response.Message) {
		return fmt.Errorf("project action provider returned an invalid message")
	}
	switch operation {
	case "list":
		if strings.TrimSpace(response.Title) == "" || len(response.Title) > 200 || hasControlCharacters(response.Title) {
			return fmt.Errorf("project action provider returned an invalid menu title")
		}
		if len(response.Actions) > maxProjectMenuActions {
			return fmt.Errorf("project action provider returned too many actions")
		}
		seen := make(map[string]struct{}, len(response.Actions))
		for index, action := range response.Actions {
			if err := validateProjectMenuAction(action); err != nil {
				return fmt.Errorf("project action provider returned invalid action %d", index+1)
			}
			if _, exists := seen[action.ID]; exists {
				return fmt.Errorf("project action provider returned a duplicate action ID")
			}
			seen[action.ID] = struct{}{}
		}
	case "invoke":
		if response.Title != "" || len(response.Actions) != 0 {
			return fmt.Errorf("project action provider returned unexpected action-list data")
		}
	}
	return nil
}

func validateProjectMenuAction(action ProjectMenuAction) error {
	if !projectMenuActionIDPattern.MatchString(action.ID) || strings.TrimSpace(action.Title) == "" || len(action.Title) > 200 || hasControlCharacters(action.Title) {
		return fmt.Errorf("action ID or title is invalid")
	}
	if len(action.Description) > 2048 || hasControlCharacters(action.Description) {
		return fmt.Errorf("action description is invalid")
	}
	if action.Mutates {
		if strings.TrimSpace(action.Confirmation) == "" || len(action.Confirmation) > 1024 || hasControlCharacters(action.Confirmation) {
			return fmt.Errorf("mutating action confirmation is required and must be bounded")
		}
	} else if action.Confirmation != "" {
		return fmt.Errorf("read-only action must not provide a mutation confirmation")
	}
	if len(action.Parameters) > maxProjectMenuActionParameters {
		return fmt.Errorf("action has too many parameters")
	}
	seen := make(map[string]struct{}, len(action.Parameters))
	for _, parameter := range action.Parameters {
		if !manifestIDPattern.MatchString(parameter.ID) || strings.TrimSpace(parameter.Label) == "" || len(parameter.Label) > 200 || hasControlCharacters(parameter.Label) {
			return fmt.Errorf("action parameter ID or label is invalid")
		}
		if len(parameter.Description) > 1024 || hasControlCharacters(parameter.Description) {
			return fmt.Errorf("action parameter description is invalid")
		}
		if !validSettingType(parameter.Type) && parameter.Type != "" {
			return fmt.Errorf("action parameter type is invalid")
		}
		typeName := parameter.Type
		if typeName == "" {
			typeName = SettingString
		}
		if len(parameter.Enum) > maxProjectMenuActionEnumValues || len(parameter.Enum) > 0 && typeName != SettingString {
			return fmt.Errorf("action parameter enum is invalid")
		}
		setting := Setting{ID: parameter.ID, Label: parameter.Label, Type: typeName, Required: projectMenuActionParameterRequired(parameter), Default: parameter.Default, Enum: parameter.Enum}
		if parameter.Default != "" {
			defaultSetting := setting
			defaultSetting.Required = false
			if err := ValidateValue(defaultSetting, parameter.Default); err != nil {
				return fmt.Errorf("action parameter default is invalid")
			}
		}
		if parameter.Enum != nil {
			if len(parameter.Enum) == 0 {
				return fmt.Errorf("action parameter enum must not be empty")
			}
			enumSeen := make(map[string]struct{}, len(parameter.Enum))
			for _, item := range parameter.Enum {
				if strings.TrimSpace(item) == "" || len(item) > 4096 || hasControlCharacters(item) {
					return fmt.Errorf("action parameter enum contains an invalid value")
				}
				if _, exists := enumSeen[item]; exists {
					return fmt.Errorf("action parameter enum contains a duplicate value")
				}
				enumSeen[item] = struct{}{}
			}
		}
		if _, exists := seen[parameter.ID]; exists {
			return fmt.Errorf("action has a duplicate parameter ID")
		}
		seen[parameter.ID] = struct{}{}
	}
	return nil
}

func projectMenuActionParameterRequired(parameter ProjectMenuActionParameter) bool {
	return parameter.Required == nil || *parameter.Required
}

func validateProjectMenuActionResponseEnvelope(provider, operation string, response ProjectMenuActionResponse) error {
	if response.Version != ProjectMenuActionProtocolVersion {
		return fmt.Errorf("project action provider returned an unsupported protocol version")
	}
	if response.ErrorCode != "" {
		if !adapterErrorCodePattern.MatchString(response.ErrorCode) {
			return fmt.Errorf("project action provider returned an invalid error code")
		}
		return ProjectMenuActionError{Provider: provider, Code: response.ErrorCode}
	}
	return validateProjectMenuActionResponse(operation, response)
}

// RunProjectMenuActionSubmenu renders and runs a provider's actions until the
// user returns to the shared OPS lifecycle menu.
func RunProjectMenuActionSubmenu(ctx context.Context, project ProjectContext, target *ProjectMenuActionTarget, client ProjectMenuActionClient, ui SetupUI) error {
	if err := project.Validate(); err != nil {
		return err
	}
	if ui == nil {
		return fmt.Errorf("setup UI is nil")
	}
	if client == nil {
		return fmt.Errorf("project action client is required")
	}
	if !ui.Interactive() {
		return fmt.Errorf("project action menu requires an interactive terminal")
	}
	provider := project.Manifest.OPS.MenuActions
	if provider == nil {
		return fmt.Errorf("project menu actions are not configured")
	}
	for {
		response, err := client.Call(ctx, ProjectMenuActionRequest{
			Version:   ProjectMenuActionProtocolVersion,
			Provider:  provider.Provider,
			Operation: "list",
			Project:   projectMenuActionProject(project),
			Target:    target,
		})
		if err != nil {
			return err
		}
		if err := validateProjectMenuActionResponseEnvelope(provider.Provider, "list", response); err != nil {
			return err
		}
		if response.Message != "" {
			ui.Info(response.Message)
		}
		if len(response.Actions) == 0 {
			return nil
		}
		options := make([]string, len(response.Actions))
		for index, action := range response.Actions {
			options[index] = action.Title
			if action.Description != "" {
				options[index] += " — " + action.Description
			}
		}
		choice, err := ui.Select(response.Title, options)
		if errors.Is(err, io.EOF) || choice == 0 && err == nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read project action choice: %w", err)
		}
		if choice < 1 || choice > len(response.Actions) {
			return fmt.Errorf("project action menu returned an invalid choice")
		}
		if err := runProjectMenuAction(ctx, project, target, response.Actions[choice-1], client, ui); err != nil {
			ui.Error(err.Error())
		}
	}
}

func runProjectMenuAction(ctx context.Context, project ProjectContext, target *ProjectMenuActionTarget, action ProjectMenuAction, client ProjectMenuActionClient, ui SetupUI) error {
	if err := validateProjectMenuAction(action); err != nil {
		return fmt.Errorf("project action descriptor is invalid")
	}
	parameters := make(map[string]string, len(action.Parameters))
	for _, parameter := range action.Parameters {
		typeName := parameter.Type
		if typeName == "" {
			typeName = SettingString
		}
		description := parameter.Description
		if parameter.Default != "" {
			if description != "" {
				description += " "
			}
			description += "Default: " + parameter.Default + ". Press Enter to use it."
		}
		if len(parameter.Enum) > 0 {
			if description != "" {
				description += " "
			}
			description += "Allowed values: " + strings.Join(parameter.Enum, ", ")
		}
		setting := Setting{ID: parameter.ID, Label: parameter.Label, Description: description, Type: typeName, Required: projectMenuActionParameterRequired(parameter), Enum: parameter.Enum}
		for {
			value, err := ui.Prompt(setting)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return fmt.Errorf("read project action parameter %q", parameter.ID)
			}
			if value == "" && parameter.Default != "" {
				value = parameter.Default
			}
			if value == "" && !projectMenuActionParameterRequired(parameter) {
				break
			}
			if err := ValidateValue(setting, value); err != nil {
				ui.Error(err.Error())
				continue
			}
			parameters[parameter.ID] = value
			break
		}
	}
	if action.Mutates {
		confirmed, err := ui.Confirm(action.Confirmation)
		if errors.Is(err, io.EOF) || !confirmed && err == nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read project action confirmation")
		}
	}
	response, err := client.Call(ctx, ProjectMenuActionRequest{
		Version:    ProjectMenuActionProtocolVersion,
		Provider:   project.Manifest.OPS.MenuActions.Provider,
		Operation:  "invoke",
		Project:    projectMenuActionProject(project),
		Target:     target,
		ActionID:   action.ID,
		Parameters: parameters,
	})
	if err != nil {
		return err
	}
	if err := validateProjectMenuActionResponseEnvelope(project.Manifest.OPS.MenuActions.Provider, "invoke", response); err != nil {
		return err
	}
	if response.Message != "" {
		ui.Success(response.Message)
	}
	return nil
}

// defaultProjectMenuActionSubmenu reports the OPS default when submenu is
// omitted, while preserving an explicit false choice.
func defaultProjectMenuActionSubmenu(spec *ProjectMenuActionsSpec) bool {
	return spec == nil || spec.Submenu == nil || *spec.Submenu
}
