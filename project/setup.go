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
	return runSetupWithState(ctx, project, client, ui, nil)
}

func runSetupWithState(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI, stateStore setupStateStore) error {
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
		targetSetupCancelled := false
		if err := RunTargetSetupWithOptions(ctx, project, "", TargetSetupOptions{targetSetupCancelled: &targetSetupCancelled}, ui); err != nil {
			return err
		}
		if targetSetupCancelled {
			ui.Info("Application setup was not started. The target profile remains incomplete, and no application settings were changed.")
			return nil
		}
		checks, err = fetchReadiness(ctx, project, client)
		if err != nil {
			return err
		}
		if checkStatusMap(checks)["vps_target"] != CheckReady {
			return fmt.Errorf("private VPS target profile is still incomplete; setup stopped")
		}
	}
	if stateStore == nil {
		var err error
		if vpsClient, ok := client.(VPSAdapterClient); ok {
			stateStore, err = newProjectSetupStateStoreForProfile(project, vpsClient.selectedProfileName(project))
		} else if vpsClient, ok := client.(*VPSAdapterClient); ok {
			stateStore, err = newProjectSetupStateStoreForProfile(project, vpsClient.selectedProfileName(project))
		} else {
			stateStore, err = newProjectSetupStateStore(project)
		}
		if err != nil {
			return fmt.Errorf("open setup settings: %w", err)
		}
	}
	ui.Info(fmt.Sprintf("Setup for %s (%s)", project.Manifest.Project.Name, project.Manifest.OPS.Adapter))
	for _, provider := range project.Manifest.OPS.Setup.Providers {
		ui.Info(fmt.Sprintf("Provider: %s — %s", providerDisplayName(provider), provider.URL))
	}
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, false) {
		var settingsPath string
		var err error
		if project.Manifest.OPS.Adapter == "vps" {
			if vpsClient, ok := client.(VPSAdapterClient); ok {
				settingsPath, err = DefaultReadableSettingsPathForProfile(project, vpsClient.selectedProfileName(project))
			} else if vpsClient, ok := client.(*VPSAdapterClient); ok {
				settingsPath, err = DefaultReadableSettingsPathForProfile(project, vpsClient.selectedProfileName(project))
			} else {
				settingsPath, err = DefaultReadableSettingsPath(project)
			}
		} else {
			settingsPath, err = DefaultReadableSettingsPath(project)
		}
		if err != nil {
			return err
		}
		ui.Info(fmt.Sprintf("Ordinary settings file (readable JSON, mode 0600): %s", settingsPath))
	}
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, true) {
		ui.Info("Secret settings stay in the OS credential service; setup menus show only masked previews.")
	}
	showChecks(ui, project.Manifest, checks)

	settings := project.Manifest.OPS.Setup.Settings
	state, err := stateStore.load(ctx, settings)
	if err != nil {
		return fmt.Errorf("load saved setup values: %w", err)
	}
	values := state.values

	groups := setupSettingGroups(settings, project.Manifest.OPS.Setup.Providers)
	for {
		choices := make([]string, 0, len(groups)+1)
		for _, group := range groups {
			choices = append(choices, fmt.Sprintf("[%s] %s", setupGroupStatus(group, settings, values, state.current, checks), group.label))
		}
		resetChoice := 0
		if state.draftSet {
			resetChoice = len(choices) + 1
			choices = append(choices, "RESET unsaved changes (restore saved values)")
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
				settingChoices := make([]string, 0, len(group.settings)*2+1)
				entries := make([]setupSettingChoice, 0, len(group.settings)*2)
				statusByID := checkStatusMap(checks)
				for _, setting := range group.settings {
					required := settingRequiredForSetup(setting, settingsByID(settings), values, checksByID(checks))
					status := setupSettingStatus(required, statusByID[setting.ID])
					operation := values[setting.ID].Action
					switch operation {
					case SetupSet:
						status = setupStatusNotApplied
					case SetupClear:
						status = setupStatusNotApplied
					}
					current := state.current[setting.ID]
					if current.found && status == setupStatusOptional {
						status = setupStatusSet
					}
					label := setupSettingChoiceLabel(setting, current, operation)
					settingChoices = append(settingChoices, fmt.Sprintf("[%s] %s", status, label))
					entries = append(entries, setupSettingChoice{setting: setting})
					if operation != SetupClear && !required && current.found {
						settingChoices = append(settingChoices, fmt.Sprintf("[%s] Clear %s", setupStatusOptional, setupSettingName(setting)))
						entries = append(entries, setupSettingChoice{setting: setting, clear: true})
					}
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
				if settingChoice < 1 || settingChoice > len(entries) {
					return fmt.Errorf("setup UI returned an invalid setting choice")
				}
				entry := entries[settingChoice-1]
				setting := entry.setting
				if entry.clear {
					values[setting.ID] = SettingInput{Action: SetupClear}
					ui.Info("Clear scheduled; the saved value stays unchanged until you apply setup.")
				} else {
					before := values[setting.ID]
					required := settingRequiredForSetup(setting, settingsByID(settings), values, checksByID(checks))
					displayLabel := fmt.Sprintf("%s — %s", group.label, setupSettingName(setting))
					if err := editSetting(ctx, ui, setting, displayLabel, required, values); err != nil {
						return err
					}
					if values[setting.ID] == before {
						continue
					}
				}
				if err := stateStore.save(ctx, settings, values); err != nil {
					return fmt.Errorf("save setup draft: %w", err)
				}
				state.draftSet = true
				input := values[setting.ID]
				if input.Action == SetupSet {
					state.current[setting.ID] = setupDisplayedValue{value: input.Value, found: true, isDraft: true}
				} else {
					state.current[setting.ID] = setupDisplayedValue{isDraft: true}
				}
			}
			continue
		}
		if resetChoice != 0 && choice == resetChoice {
			resetConfirmation, err := ui.Select("Discard all unsaved setup changes and restore the last saved values?", []string{"Discard changes", "Keep editing"})
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read setup reset confirmation: %w", err)
			}
			switch resetConfirmation {
			case 0:
				return nil
			case 2:
				continue
			case 1:
			default:
				return fmt.Errorf("setup UI returned an invalid reset choice")
			}
			state, err = stateStore.reset(ctx, settings)
			if err != nil {
				return fmt.Errorf("reset setup draft: %w", err)
			}
			values = state.values
			ui.Success("Unsaved changes discarded; saved values restored.")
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
			applyChoice, err := ui.Select("Apply these setup changes?", []string{"Apply changes", "Return to editing"})
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read setup confirmation: %w", err)
			}
			switch applyChoice {
			case 0:
				return nil
			case 2:
				continue
			case 1:
			default:
				return fmt.Errorf("setup UI returned an invalid apply choice")
			}

			request := AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterConfigure, Project: project, Values: cloneSetupValues(values)}
			if _, err := client.Call(ctx, request); err != nil {
				return fmt.Errorf("setup apply failed: %w", err)
			}
			if err := stateStore.clear(ctx, settings); err != nil {
				return fmt.Errorf("setup was applied, but its saved draft could not be cleared: %w", err)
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

type setupSettingChoice struct {
	setting Setting
	clear   bool
}

func setupGroupStatus(group setupSettingGroup, settings []Setting, values SetupValues, current map[string]setupDisplayedValue, checks []Check) string {
	settingsByID := settingsByID(settings)
	readiness := checksByID(checks)
	statusByID := checkStatusMap(checks)
	var configured, requiredMissing, attention, pending bool
	for _, setting := range group.settings {
		status := statusByID[setting.ID]
		input := values[setting.ID]
		if input.Action == SetupSet || input.Action == SetupClear {
			pending = true
			continue
		}
		if status == CheckInvalid || status == CheckWarning {
			attention = true
		}
		if settingRequiredForSetup(setting, settingsByID, values, readiness) && status == CheckMissing {
			requiredMissing = true
		}
		if status == CheckReady || current[setting.ID].found {
			configured = true
		}
	}
	switch {
	case requiredMissing:
		return setupStatusRequired
	case attention:
		return setupStatusAttention
	case pending:
		return setupStatusNotApplied
	case configured:
		return setupStatusSet
	default:
		return setupStatusOptional
	}
}

func setupSettingChoiceLabel(setting Setting, current setupDisplayedValue, action SetupAction) string {
	label := setupSettingName(setting)
	if action == SetupClear {
		return label + " — will be cleared"
	}
	if current.found {
		value := current.value
		if setting.Secret {
			value = maskSetupSecret(value)
		}
		label += " = " + value
	} else if setting.Secret {
		label += " (secret)"
	}
	return label
}

func setupSettingName(setting Setting) string {
	if setting.Label == "" || setting.Label == setting.ID {
		return setting.ID
	}
	return setting.ID + " — " + setting.Label
}

func maskSetupSecret(value string) string {
	characters := []rune(value)
	switch {
	case len(characters) == 0:
		return "(empty)"
	case len(characters) == 1:
		return "*"
	case len(characters) <= 6:
		return string(characters[0]) + "****" + string(characters[len(characters)-1])
	default:
		return string(characters[:3]) + "..." + string(characters[len(characters)-3:])
	}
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

func hasSetupSettingClass(settings []Setting, secret bool) bool {
	for _, setting := range settings {
		if setting.Secret == secret {
			return true
		}
	}
	return false
}

func editSetting(ctx context.Context, ui SetupUI, setting Setting, displayLabel string, required bool, values SetupValues) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if setting.Generate != nil {
		choice, err := ui.Select("Choose how to set "+displayLabel, []string{
			"Enter a custom value (input hidden)",
			"Generate and display once",
		})
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("choose input method for setting %q: %w", setting.ID, err)
		}
		switch choice {
		case 0:
			return nil
		case 1:
		case 2:
			generated, err := generateSettingValue(setting)
			if err != nil {
				return err
			}
			if err := ValidateValue(setting, generated); err != nil {
				ui.Error("Generated value did not match the setting's declared format; check the project manifest.")
				return nil
			}
			ui.Info("Generated secret value — copy it now to your secure notes. It will not be shown again.")
			ui.Info(generated)
			saved, err := ui.Confirm("Have you saved this key to your secure notes for future restores?")
			if errors.Is(err, io.EOF) || (err == nil && !saved) {
				ui.Warn("Key was not staged. Generate another only when you are ready to save it.")
				return nil
			}
			if err != nil {
				return fmt.Errorf("confirm saving generated setting %q: %w", setting.ID, err)
			}
			values[setting.ID] = SettingInput{Action: SetupSet, Value: generated}
			ui.Success("Generated value staged; it will stay in this setup draft until you apply or reset it.")
			return nil
		default:
			return fmt.Errorf("invalid input choice %d for setting %q", choice, setting.ID)
		}
	}
	ui.Info("Enter a new value; leave it blank to keep the current value.")
	promptSetting := setting
	promptSetting.Label = displayLabel
	promptSetting.Required = required
	for {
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
		ui.Success("Value staged; it will stay in this setup draft until you apply or reset it.")
		return nil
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
		proceed, err := reconcileManifestRootIfNeeded(project, client, ui)
		if err != nil {
			return fmt.Errorf("reconcile deployment target root: %w", err)
		}
		if !proceed {
			return nil
		}
		var releaseID string
		err = runBuildWithProgress(ctx, ui, "Preparing local release...", func(buildContext context.Context) error {
			var err error
			releaseID, err = phases.BuildRelease(buildContext, project)
			return err
		})
		if err != nil {
			return fmt.Errorf("deploy build failed: %w", err)
		}
		ui.Info("Release " + releaseID + " is ready; uploading with resumable verification.")
		if uploadErr := phases.UploadRelease(ctx, project, releaseID); uploadErr != nil {
			var mismatch *releasePlanTargetMismatchError
			if !errors.As(uploadErr, &mismatch) {
				return fmt.Errorf("deploy upload failed: %w", uploadErr)
			}
			rebinder, ok := client.(releaseTargetRebindClient)
			if !ok {
				return fmt.Errorf("deploy upload failed: %w", uploadErr)
			}
			confirmed, confirmErr := ui.Confirm(releaseTargetRebindPrompt(mismatch.currentTargetDisplay))
			if confirmErr != nil {
				return fmt.Errorf("read deploy target rebind confirmation: %w", confirmErr)
			}
			if !confirmed {
				ui.Info("Deploy cancelled before activation; the release plan remains bound to its existing target.")
				return nil
			}
			if err := rebinder.uploadReleaseWithTargetRebind(ctx, project, releaseID, mismatch); err != nil {
				return fmt.Errorf("deploy upload failed after target rebind confirmation: %w", err)
			}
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
