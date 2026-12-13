package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	maxRuntimeEnvironmentFileBytes = 1 << 20
	maxRuntimeEnvironmentLineBytes = 256 << 10
	maxRuntimeEnvironmentEntries   = 4096
)

// RuntimeEnvironmentReader reads the configured external runtime file through
// the adapter's strict-host transport. Implementations must bound the result
// and must not log or display file contents.
type RuntimeEnvironmentReader interface {
	ReadRuntimeEnvironment(context.Context, ProjectContext) ([]byte, error)
}

// ReadRuntimeEnvironment reads only the configured external environment file.
// The file is never copied to a local temporary file or emitted to the terminal.
func (client VPSAdapterClient) ReadRuntimeEnvironment(ctx context.Context, project ProjectContext) ([]byte, error) {
	if err := project.Validate(); err != nil {
		return nil, err
	}
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil || !hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		return nil, fmt.Errorf("this project has no external VPS runtime environment file")
	}
	adapter := client.sharedAdapter()
	_, profile, binding, err := adapter.target(project)
	if err != nil {
		return nil, err
	}
	return adapter.releaseDriver().ReadRuntimeEnvironment(ctx, profile.SSH, binding.EnvironmentFile, binding.EnvironmentFileMode)
}

// ReadRuntimeEnvironment reads a regular environment file over strict-host SSH.
// It accepts only the configured file mode and caps captured output at 1 MiB.
func (driver *VPSReleaseDriver) ReadRuntimeEnvironment(ctx context.Context, sshConfig VPSSSHConfig, filePath, configuredMode string) ([]byte, error) {
	if err := validateRemoteAbsolutePath(filePath); err != nil {
		return nil, fmt.Errorf("external runtime environment file path is invalid")
	}
	mode := strings.TrimLeft(configuredMode, "0")
	if mode == "" {
		mode = "600"
	}
	if mode != "600" && mode != "640" {
		return nil, fmt.Errorf("external runtime environment file mode is unsupported")
	}
	program := "set -eu; file=" + shellQuote(filePath) + "; " +
		"[ -f \"$file\" ] && [ ! -L \"$file\" ] && [ -r \"$file\" ] || exit 2; " +
		"mode=$(stat -c '%a' -- \"$file\"); [ \"$mode\" = " + shellQuote(mode) + " ] || exit 2; " +
		"cat -- \"$file\""
	contents, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return nil, fmt.Errorf("could not safely read the external runtime environment file over strict-host SSH")
	}
	if len(contents) > maxRuntimeEnvironmentFileBytes {
		clear(contents)
		return nil, fmt.Errorf("external runtime environment file exceeds the size limit")
	}
	return contents, nil
}

// RunEnvironmentReview displays declared runtime settings from the selected VPS
// file. Secret values and undeclared values are never shown.
func RunEnvironmentReview(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if project.Manifest.OPS.Deployment == nil || !hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		return fmt.Errorf("this project has no external systemd runtime environment to review")
	}
	reader, ok := client.(RuntimeEnvironmentReader)
	if !ok {
		return fmt.Errorf("the selected adapter does not support bounded remote environment review")
	}
	contents, err := reader.ReadRuntimeEnvironment(ctx, project)
	if err != nil {
		return err
	}
	defer clear(contents)
	values, err := parseRuntimeEnvironment(contents)
	if err != nil {
		return err
	}
	mapped, err := runtimeSettingBindings(project.Manifest)
	if err != nil {
		return err
	}
	ui.Info("Remote runtime environment review — values are read-only; secrets are hidden.")
	known := make(map[string]struct{}, len(mapped))
	for _, item := range mapped {
		known[item.binding.Name] = struct{}{}
		value, found := values[item.binding.Name]
		if !found {
			ui.Info(item.setting.ID + ": not present remotely")
			continue
		}
		if err := ValidateValue(item.setting, value); err != nil && value != "" {
			ui.Info(item.setting.ID + ": present but invalid for the declared setting type")
			continue
		}
		if item.setting.Secret {
			if value == "" {
				ui.Info(item.setting.ID + ": empty (secret value hidden)")
			} else {
				ui.Info(item.setting.ID + ": configured (secret value hidden)")
			}
			continue
		}
		if value == "" {
			ui.Info(item.setting.ID + ": empty")
		} else {
			ui.Info(item.setting.ID + ": " + value)
		}
	}
	ignored := 0
	for name := range values {
		if _, found := known[name]; !found {
			ignored++
		}
	}
	if ignored > 0 {
		ui.Info(fmt.Sprintf("%d undeclared or OPS-managed runtime value(s) omitted.", ignored))
	}
	return nil
}

// RunEnvironmentImport imports only declared settings present in the remote
// runtime file. Matching local values are replaced after explicit confirmation;
// absent and undeclared settings are left unchanged.
func RunEnvironmentImport(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if !ui.Interactive() {
		return fmt.Errorf("environment import requires an interactive terminal")
	}
	if project.Manifest.OPS.Deployment == nil || !hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		return fmt.Errorf("this project has no external systemd runtime environment to import")
	}
	reader, ok := client.(RuntimeEnvironmentReader)
	if !ok {
		return fmt.Errorf("the selected adapter does not support bounded remote environment import")
	}
	contents, err := reader.ReadRuntimeEnvironment(ctx, project)
	if err != nil {
		return err
	}
	defer clear(contents)
	remoteValues, err := parseRuntimeEnvironment(contents)
	if err != nil {
		return err
	}
	mapped, err := runtimeSettingBindings(project.Manifest)
	if err != nil {
		return err
	}
	values := make(SetupValues)
	for _, item := range mapped {
		value, found := remoteValues[item.binding.Name]
		if !found {
			continue
		}
		if value == "" {
			values[item.setting.ID] = SettingInput{Action: SetupClear}
			continue
		}
		if err := ValidateValue(item.setting, value); err != nil {
			return fmt.Errorf("remote setting %q does not match its declared type; no local setting was changed", item.setting.ID)
		}
		values[item.setting.ID] = SettingInput{Action: SetupSet, Value: value}
	}
	if len(values) == 0 {
		ui.Info("No declared runtime settings were found in the remote file; local settings were not changed.")
		return nil
	}
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	if err := ValidateSetupValues(project.Manifest, values, checks); err != nil {
		return fmt.Errorf("remote environment import is not valid for the declared project settings: %w", err)
	}
	showEnvironmentImportPreview(project.Manifest, values, checks, ui)
	confirmed, err := ui.Confirm("Import the declared runtime settings into local OPS storage? Matching local values will be replaced; absent settings, other local settings, and the VPS file will remain unchanged.")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read environment import confirmation")
	}
	if _, err := client.Call(ctx, AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterConfigure, Project: project, Values: values}); err != nil {
		return fmt.Errorf("environment import failed; the remote runtime file was not changed: %w", err)
	}
	ui.Success("Declared runtime settings imported to local OPS storage; secret values remain in native secret storage.")
	return nil
}

type runtimeSettingBinding struct {
	binding EnvironmentBinding
	setting Setting
}

func runtimeSettingBindings(manifest Manifest) ([]runtimeSettingBinding, error) {
	deployment := manifest.OPS.Deployment
	if deployment == nil {
		return nil, fmt.Errorf("deployment manifest is missing")
	}
	settings := settingsByID(manifest.OPS.Setup.Settings)
	result := make([]runtimeSettingBinding, 0, len(deployment.Environment))
	seen := make(map[string]struct{}, len(deployment.Environment))
	for _, binding := range deployment.Environment {
		setting, found := settings[binding.Setting]
		if !found {
			return nil, fmt.Errorf("runtime environment binding references an undeclared setting")
		}
		if _, duplicate := seen[binding.Name]; duplicate {
			return nil, fmt.Errorf("runtime environment contains a duplicate declared binding")
		}
		seen[binding.Name] = struct{}{}
		result = append(result, runtimeSettingBinding{binding: binding, setting: setting})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].setting.ID < result[j].setting.ID })
	return result, nil
}

func showEnvironmentImportPreview(manifest Manifest, values SetupValues, checks []Check, ui SetupUI) {
	statusByID := make(map[string]CheckStatus, len(checks))
	for _, check := range checks {
		statusByID[check.ID] = check.Status
	}
	settings := settingsByID(manifest.OPS.Setup.Settings)
	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		state := "new local value"
		if status := statusByID[id]; status == CheckReady || status == CheckInvalid {
			state = "replace existing local value"
		}
		operation := "set"
		if values[id].Action == SetupClear {
			operation = "clear optional value"
		}
		qualifier := ""
		if settings[id].Secret {
			qualifier = " (secret value hidden)"
		}
		ui.Info(fmt.Sprintf("%s: %s%s — %s", id, operation, qualifier, state))
	}
}

func parseRuntimeEnvironment(data []byte) (map[string]string, error) {
	if len(data) > maxRuntimeEnvironmentFileBytes {
		return nil, fmt.Errorf("runtime environment file exceeds the size limit")
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("runtime environment file is not valid UTF-8")
	}
	values := make(map[string]string)
	seen := make(map[string]string)
	lineCount := 0
	for start := 0; start <= len(data); {
		end := bytes.IndexByte(data[start:], '\n')
		if end < 0 {
			end = len(data)
		} else {
			end += start
		}
		line := data[start:end]
		if len(line) > maxRuntimeEnvironmentLineBytes {
			return nil, fmt.Errorf("runtime environment contains an oversized line")
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			lineCount++
			if lineCount > maxRuntimeEnvironmentEntries {
				return nil, fmt.Errorf("runtime environment contains too many entries")
			}
			name, raw, found := strings.Cut(string(line), "=")
			name = strings.TrimSpace(name)
			if !found || !environmentNamePattern.MatchString(name) {
				return nil, fmt.Errorf("runtime environment contains a malformed assignment")
			}
			if previous, duplicate := seen[strings.ToUpper(name)]; duplicate {
				return nil, fmt.Errorf("runtime environment contains duplicate setting names %q and %q", previous, name)
			}
			seen[strings.ToUpper(name)] = name
			value, err := parseRuntimeEnvironmentValue(raw)
			if err != nil || hasControlCharacters(value) {
				return nil, fmt.Errorf("runtime environment contains an invalid value for %q", name)
			}
			values[name] = value
		}
		if end == len(data) {
			break
		}
		start = end + 1
	}
	return values, nil
}

func parseRuntimeEnvironmentValue(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if strings.HasPrefix(value, "\"") || strings.HasSuffix(value, "\"") {
		if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
			return "", fmt.Errorf("unbalanced double quotes")
		}
		body := value[1 : len(value)-1]
		var output strings.Builder
		output.Grow(len(body))
		for index := 0; index < len(body); index++ {
			if body[index] == '\\' && index+1 < len(body) {
				index++
				switch body[index] {
				case '\\', '"':
					output.WriteByte(body[index])
				default:
					output.WriteByte('\\')
					output.WriteByte(body[index])
				}
				continue
			}
			output.WriteByte(body[index])
		}
		return output.String(), nil
	}
	if strings.HasPrefix(value, "'") || strings.HasSuffix(value, "'") {
		if len(value) < 2 || value[0] != '\'' || value[len(value)-1] != '\'' {
			return "", fmt.Errorf("unbalanced single quotes")
		}
		return value[1 : len(value)-1], nil
	}
	return value, nil
}
