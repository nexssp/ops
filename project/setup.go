package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// SetupUI is the terminal interaction surface used by the generic setup flow.
// Secret prompts must not echo the entered value.
type SetupUI interface {
	Interactive() bool
	Info(message string)
	Success(message string)
	Warn(message string)
	Error(message string)
	Select(title string, options []string) (int, error)
	Prompt(setting Setting) (string, error)
	Confirm(message string) (bool, error)
}

// ErrReadinessBlocked indicates that one or more required readiness checks are
// not ready, so the adapter's deploy operation was not called.
var ErrReadinessBlocked = errors.New("deployment blocked by required readiness checks")

// RunSetup presents the generic setup experience and applies changes only after
// all proposed values validate and the user confirms the apply operation.
func RunSetup(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if !ui.Interactive() {
		return fmt.Errorf("setup requires an interactive terminal")
	}
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	if project.Manifest.OPS.Adapter == "vps" && checkStatusMap(checks)["vps_target"] != CheckReady {
		ui.Warn("The private VPS target profile needs to be configured before application settings can be applied.")
		if err := RunTargetSetup(ctx, project, "", ui); err != nil {
			return err
		}
		checks, err = fetchReadiness(ctx, project, client)
		if err != nil {
			return err
		}
		if checkStatusMap(checks)["vps_target"] != CheckReady {
			return fmt.Errorf("private VPS target profile is still incomplete; setup stopped")
		}
	}
	ui.Info(fmt.Sprintf("Setup for %s (%s)", project.Manifest.Project.Name, project.Manifest.OPS.Adapter))
	for _, provider := range project.Manifest.OPS.Setup.Providers {
		ui.Info(fmt.Sprintf("Provider: %s — %s", providerDisplayName(provider), provider.URL))
	}
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, false) {
		settingsPath, err := DefaultReadableSettingsPath(project)
		if err != nil {
			return err
		}
		ui.Info(fmt.Sprintf("Ordinary settings file (readable JSON, mode 0600): %s", settingsPath))
	}
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, true) {
		ui.Info("Secret settings are stored separately in the OS credential service; values are not displayed.")
	}
	showChecks(ui, project.Manifest, checks)

	settings := project.Manifest.OPS.Setup.Settings
	values := make(SetupValues, len(settings))
	for _, setting := range settings {
		values[setting.ID] = SettingInput{Action: SetupKeep}
	}

	groups := setupSettingGroups(settings, project.Manifest.OPS.Setup.Providers)
	for {
		choices := make([]string, 0, len(groups)+1)
		for _, group := range groups {
			choices = append(choices, group.label)
		}
		choices = append(choices, "Review and apply changes")
		choice, err := ui.Select("Choose a setup item", choices)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read setup choice: %w", err)
		}
		if choice == 0 {
			return nil
		}
		if choice < 0 || choice > len(choices) {
			return fmt.Errorf("setup UI returned an invalid choice")
		}
		if choice <= len(groups) {
			group := groups[choice-1]
			for {
				settingChoices := make([]string, 0, len(group.settings)+1)
				statusByID := checkStatusMap(checks)
				for _, setting := range group.settings {
					required := settingRequiredForSetup(setting, settingsByID(settings), values, checksByID(checks))
					status := setupSettingStatus(required, statusByID[setting.ID])
					label := setting.Label
					operation := values[setting.ID].Action
					switch operation {
					case SetupSet:
						status = setupStatusPending
						label += " — new value entered"
					case SetupClear:
						label += " — clear scheduled"
					}
					if setting.Secret {
						label += " (secret)"
					}
					settingChoices = append(settingChoices, fmt.Sprintf("[%s] %s", status, label))
				}
				settingChoices = append(settingChoices, "Back to setup items")
				settingChoice, err := ui.Select(group.label, settingChoices)
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return fmt.Errorf("read setting choice: %w", err)
				}
				if settingChoice == 0 || settingChoice == len(settingChoices) {
					break
				}
				if settingChoice < 1 || settingChoice > len(group.settings) {
					return fmt.Errorf("setup UI returned an invalid setting choice")
				}
				setting := group.settings[settingChoice-1]
				required := settingRequiredForSetup(setting, settingsByID(settings), values, checksByID(checks))
				displayLabel := group.label + " — " + setting.Label
				if err := editSetting(ctx, ui, setting, displayLabel, required, values, checks); err != nil {
					return err
				}
			}
			continue
		}

		/*
		 * All edits above are staged in memory. Only this explicit review path
		 * validates and applies them.
		 */
		{
			if err := ValidateSetupValues(project.Manifest, values, checks); err != nil {
				ui.Error(err.Error())
				continue
			}
			ui.Info(setupSummary(settings, values))
			confirmed, err := ui.Confirm("Apply these setup changes?")
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read setup confirmation: %w", err)
			}
			if !confirmed {
				continue
			}

			request := AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterConfigure, Project: project, Values: cloneSetupValues(values)}
			if _, err := client.Call(ctx, request); err != nil {
				return fmt.Errorf("setup apply failed: %w", err)
			}
			ui.Success("Setup changes applied.")
			checks, err = fetchReadiness(ctx, project, client)
			if err != nil {
				return fmt.Errorf("setup was applied, but readiness could not be verified: %w", err)
			}
			showChecks(ui, project.Manifest, checks)
			if hasBlockingChecks(checks) {
				ui.Warn("Setup was applied, but required readiness checks are still not ready.")
				return ErrReadinessBlocked
			}
			ui.Success("Project is ready.")
			return nil
		}
	}
}

type setupSettingGroup struct {
	label    string
	settings []Setting
}

func setupSettingGroups(settings []Setting, providers []Provider) []setupSettingGroup {
	groups := make([]setupSettingGroup, len(providers))
	providerIndexes := make(map[string]int, len(providers))
	for index, provider := range providers {
		groups[index].label = providerDisplayName(provider)
		providerIndexes[provider.ID] = index
	}

	unlinked := make([]Setting, 0)
	for _, setting := range settings {
		if index, found := providerIndexes[setting.Provider]; setting.Provider != "" && found {
			groups[index].settings = append(groups[index].settings, setting)
			continue
		}
		unlinked = append(unlinked, setting)
	}

	result := make([]setupSettingGroup, 0, len(groups)+1)
	for _, group := range groups {
		if len(group.settings) > 0 {
			result = append(result, group)
		}
	}
	if len(unlinked) > 0 {
		result = append(result, setupSettingGroup{label: "Project settings", settings: unlinked})
	}
	return result
}

func providerDisplayName(provider Provider) string {
	if provider.Category == "" {
		return provider.Name
	}
	category := strings.ToUpper(provider.Category[:1]) + provider.Category[1:]
	if provider.Category == "ai" {
		category = "AI"
	}
	return category + " / " + provider.Name
}

func setupSettingStatus(required bool, status CheckStatus) string {
	switch {
	case status == CheckReady:
		return setupStatusSet
	case status == CheckInvalid || status == CheckWarning:
		return setupStatusAttention
	case required:
		return setupStatusRequired
	default:
		return setupStatusOptional
	}
}

func settingHasConfiguredValue(status CheckStatus) bool {
	return status == CheckReady || status == CheckInvalid
}

func hasSetupSettingClass(settings []Setting, secret bool) bool {
	for _, setting := range settings {
		if setting.Secret == secret {
			return true
		}
	}
	return false
}

func editSetting(ctx context.Context, ui SetupUI, setting Setting, displayLabel string, required bool, values SetupValues, checks []Check) error {
	status := checkStatusMap(checks)[setting.ID]
	canKeep := settingHasConfiguredValue(status)
	canClear := !required && canKeep
	options := make([]string, 0, 3)
	operations := make([]SetupAction, 0, 3)
	if canKeep {
		options = append(options, "Keep current value")
		operations = append(operations, SetupKeep)
	}
	options = append(options, "Enter or replace value")
	operations = append(operations, SetupSet)
	if canClear {
		options = append(options, "Clear this optional value")
		operations = append(operations, SetupClear)
	}

	for {
		choice, err := ui.Select(fmt.Sprintf("%s — choose an action", displayLabel), options)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read setting action: %w", err)
		}
		if choice == 0 {
			return nil
		}
		if choice < 0 || choice > len(operations) {
			return fmt.Errorf("setup UI returned an invalid setting action")
		}
		action := operations[choice-1]
		switch action {
		case SetupKeep:
			values[setting.ID] = SettingInput{Action: SetupKeep}
			return nil
		case SetupClear:
			values[setting.ID] = SettingInput{Action: SetupClear}
			ui.Info("Clear scheduled; nothing has been changed yet.")
			return nil
		case SetupSet:
			if err := ctx.Err(); err != nil {
				return err
			}
			ui.Info("Leave the value blank to return without changing it.")
			promptSetting := setting
			promptSetting.Label = displayLabel
			value, err := ui.Prompt(promptSetting)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read setting %q: %w", setting.ID, err)
			}
			if value == "" {
				return nil
			}
			if err := ValidateValue(setting, value); err != nil {
				ui.Error(err.Error())
				continue
			}
			values[setting.ID] = SettingInput{Action: SetupSet, Value: value}
			ui.Success("Value collected; it will not be saved until you apply setup.")
			return nil
		default:
			return fmt.Errorf("unsupported setup action %q", action)
		}
	}
}

// RunDeploy checks readiness before calling the explicit project adapter deploy.
func RunDeploy(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	showChecks(ui, project.Manifest, checks)
	if hasBlockingChecks(checks) {
		ui.Warn("Deployment was not started because required checks are not ready.")
		return ErrReadinessBlocked
	}
	if phases, ok := client.(ReleasePhasesClient); ok {
		confirmed, err := ui.Confirm("Build, upload, and activate a new release for this project?")
		if err != nil {
			return fmt.Errorf("read deploy confirmation: %w", err)
		}
		if !confirmed {
			ui.Info("Deploy cancelled.")
			return nil
		}
		releaseID, err := phases.BuildRelease(ctx, project)
		if err != nil {
			return fmt.Errorf("deploy build failed: %w", err)
		}
		ui.Info("Built release " + releaseID + "; uploading with resumable verification.")
		if err := phases.UploadRelease(ctx, project, releaseID); err != nil {
			return fmt.Errorf("deploy upload failed: %w", err)
		}
		if err := phases.ActivateRelease(ctx, project, releaseID); err != nil {
			return fmt.Errorf("deploy activation failed: %w", err)
		}
		ui.Success("Deploy completed with release " + releaseID + ".")
		return nil
	}
	request := AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterDeploy, Project: project}
	if _, err := client.Call(ctx, request); err != nil {
		return fmt.Errorf("deploy failed: %w", err)
	}
	ui.Success("Deploy completed.")
	return nil
}

func validateRunInputs(project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := project.Validate(); err != nil {
		return err
	}
	if client == nil {
		return fmt.Errorf("adapter client is nil")
	}
	if ui == nil {
		return fmt.Errorf("setup UI is nil")
	}
	return nil
}

func fetchReadiness(ctx context.Context, project ProjectContext, client AdapterClient) ([]Check, error) {
	response, err := client.Call(ctx, AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterReadiness, Project: project})
	if err != nil {
		return nil, fmt.Errorf("readiness check failed: %w", err)
	}
	if err := ValidateChecks(project.Manifest, response.Checks); err != nil {
		return nil, fmt.Errorf("adapter returned invalid readiness data: %w", err)
	}
	return response.Checks, nil
}

func showChecks(ui SetupUI, manifest Manifest, checks []Check) {
	labels := make(map[string]string, len(manifest.OPS.Setup.Settings))
	for _, setting := range manifest.OPS.Setup.Settings {
		labels[setting.ID] = setting.Label
	}
	for _, check := range checks {
		label := labels[check.ID]
		if label == "" {
			label = check.ID
		}
		message := string(check.Status)
		if check.Message != "" {
			message += " — " + check.Message
		}
		if check.Required && check.Status != CheckReady {
			ui.Warn(fmt.Sprintf("Readiness: %s — %s", label, message))
		} else if check.Status == CheckReady {
			ui.Success(fmt.Sprintf("Readiness: %s — %s", label, message))
		} else {
			ui.Info(fmt.Sprintf("Readiness: %s — %s", label, message))
		}
	}
}

func checkStatusMap(checks []Check) map[string]CheckStatus {
	result := make(map[string]CheckStatus, len(checks))
	for _, check := range checks {
		result[check.ID] = check.Status
	}
	return result
}

func setupSummary(settings []Setting, values SetupValues) string {
	var setCount, keepCount, clearCount int
	for _, setting := range settings {
		switch values[setting.ID].Action {
		case SetupSet:
			setCount++
		case SetupClear:
			clearCount++
		default:
			keepCount++
		}
	}
	parts := []string{}
	if setCount != 0 {
		parts = append(parts, fmt.Sprintf("%d value(s) to set", setCount))
	}
	if clearCount != 0 {
		parts = append(parts, fmt.Sprintf("%d optional value(s) to clear", clearCount))
	}
	if keepCount != 0 {
		parts = append(parts, fmt.Sprintf("%d value(s) to keep", keepCount))
	}
	if len(parts) == 0 {
		return "No settings are defined."
	}
	return "Review: " + strings.Join(parts, ", ") + ". No values are displayed."
}

func cloneSetupValues(values SetupValues) SetupValues {
	clone := make(SetupValues, len(values))
	for key, value := range values {
		clone[key] = value
	}
	return clone
}
