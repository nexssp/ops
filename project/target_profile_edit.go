package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

var errTargetSetupCancelled = errors.New("target setup cancelled")

func formatSSHTargetDetails(config VPSSSHConfig) string {
	host := strings.TrimSpace(config.Host)
	if host == "" {
		return "(unset)"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	port := config.Port
	if port == 0 {
		port = 22
	}
	if strings.TrimSpace(config.User) != "" {
		return fmt.Sprintf("host %s, user %s, port %d", host, strings.TrimSpace(config.User), port)
	}
	return fmt.Sprintf("host %s, port %d", host, port)
}

func formatSSHTargetSummary(config VPSSSHConfig) string {
	details := formatSSHTargetDetails(config)
	if config.HostAlias != "" {
		return fmt.Sprintf("SSH alias %s — %s (display only; strict host-key checking)", config.HostAlias, details)
	}
	return fmt.Sprintf("manual SSH — %s (display only; strict host-key checking)", details)
}

func sshTargetConfigChanged(saved, candidate VPSSSHConfig) bool {
	return !reflect.DeepEqual(saved, candidate)
}

func reportPendingSSHTargetChange(ui SetupUI, saved, candidate VPSSSHConfig) {
	if !sshTargetConfigChanged(saved, candidate) {
		return
	}
	ui.Warn("SSH target change pending (not saved).")
	ui.Info("Saved: " + formatSSHTargetSummary(saved))
	ui.Info("Selected: " + formatSSHTargetSummary(candidate))
	ui.Warn("Shared profile: affects all deployments; existing plans are not redirected. Use a new profile for another target; Back discards.")
}

func editSavedTargetProfile(ctx context.Context, ui SetupUI, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, editSSH bool) (VPSProfile, VPSProjectTarget, error) {
	return editTargetProfileDetails(ctx, ui, project, profile, binding, "", targetPathSuggestions{Previous: binding}, editSSH, false)
}

func editTargetProfileDetails(
	ctx context.Context,
	ui SetupUI,
	project ProjectContext,
	profile VPSProfile,
	binding VPSProjectTarget,
	homeDir string,
	suggestions targetPathSuggestions,
	editSSH bool,
	skipSSH bool,
) (VPSProfile, VPSProjectTarget, error) {
	var err error
	if !skipSSH && editSSH {
		sshConfig, selected, sshErr := configureTargetSSHWithOptions(ctx, ui, profile.SSH, false, false)
		if sshErr != nil {
			return profile, binding, sshErr
		}
		if !selected {
			return profile, binding, errTargetSetupCancelled
		}
		profile.SSH = sshConfig
	}

	binding, err = editTargetProjectBindingWithContext(ui, project, profile.SSH.User, homeDir, binding, suggestions)
	if err != nil {
		return profile, binding, err
	}
	deployment := project.Manifest.OPS.Deployment

	if deployment.RedisACL != nil || profile.Redis != nil {
		redis := VPSRedisTarget{}
		if profile.Redis != nil {
			redis = *profile.Redis
		}
		redis.Host, err = promptEditableTargetValue(ui, "Redis host", "Reachable from the VPS; use a private address where possible.", redis.Host, deployment.RedisACL != nil)
		if err != nil {
			return profile, binding, err
		}
		port := ""
		if redis.Port > 0 {
			port = strconv.Itoa(redis.Port)
		}
		port, err = promptEditableTargetValue(ui, "Redis port", "TCP port for the existing shared Redis service.", port, deployment.RedisACL != nil)
		if err != nil {
			return profile, binding, err
		}
		if port == "" {
			profile.Redis = nil
		} else {
			redis.Port, err = strconv.Atoi(port)
			if err != nil {
				return profile, binding, fmt.Errorf("Redis port must be an integer")
			}
			redis.AdminUser, err = promptEditableTargetValue(ui, "Redis provisioning admin user", "Administrative Redis identity used only to provision the configured ACL user.", redis.AdminUser, deployment.RedisACL != nil)
			if err != nil {
				return profile, binding, err
			}
			tlsValue := strconv.FormatBool(redis.TLS)
			tlsValue, err = promptEditableTargetValue(ui, "Use Redis TLS", "Enter true or false.", tlsValue, deployment.RedisACL != nil)
			if err != nil {
				return profile, binding, err
			}
			if tlsValue != "" {
				redis.TLS, err = strconv.ParseBool(tlsValue)
				if err != nil {
					return profile, binding, fmt.Errorf("Redis TLS choice must be true or false")
				}
			}
			database := strconv.Itoa(redis.Database)
			database, err = promptEditableTargetValue(ui, "Redis database number", "Database index from 0 to 15.", database, deployment.RedisACL != nil)
			if err != nil {
				return profile, binding, err
			}
			if database != "" {
				redis.Database, err = strconv.Atoi(database)
				if err != nil {
					return profile, binding, fmt.Errorf("Redis database number must be an integer")
				}
			}
			profile.Redis = &redis
		}
	}

	if deployment.Observability.Provider == "openobserve" || profile.OpenObserve != nil {
		openObserve := OpenObserveTarget{}
		if profile.OpenObserve != nil {
			openObserve = *profile.OpenObserve
		}
		openObserve.Endpoint, err = promptEditableTargetValue(ui, "OpenObserve OTLP endpoint", "Shared collector endpoint; clear to leave export unconfigured.", openObserve.Endpoint, false)
		if err != nil {
			return profile, binding, err
		}
		openObserve.AuthSecretRef = deployment.Observability.AuthSecretSetting
		if openObserve.AuthSecretRef == "" {
			openObserve.AuthSecretRef, err = promptEditableTargetValue(ui, "OpenObserve auth secret reference", "Optional ID of a declared secret setting stored in the target's native secret store.", openObserve.AuthSecretRef, false)
			if err != nil {
				return profile, binding, err
			}
		}
		if openObserve.Endpoint == "" && openObserve.AuthSecretRef == "" {
			profile.OpenObserve = nil
		} else {
			profile.OpenObserve = &openObserve
		}
	}
	return profile, binding, nil
}

func editTargetProjectBinding(ui SetupUI, project ProjectContext, binding VPSProjectTarget) (VPSProjectTarget, error) {
	return editTargetProjectBindingWithContext(ui, project, "", "", binding, targetPathSuggestions{Previous: binding})
}

func editTargetProjectBindingWithContext(
	ui SetupUI,
	project ProjectContext,
	sshUser string,
	homeDir string,
	binding VPSProjectTarget,
	suggestions targetPathSuggestions,
) (VPSProjectTarget, error) {
	var err error
	deployment := project.Manifest.OPS.Deployment

	previousRoot := binding.Root
	previousAutoBackup := defaultRemotePostgresBackupRootForTarget(sshUser, homeDir, previousRoot)

	binding.Root, err = promptValidatedEditableTargetValueWithPrevious(
		ui,
		"Remote release root",
		"Absolute private path for immutable releases and current/previous code pointers.",
		binding.Root,
		suggestions.Previous.Root,
		true,
		func(value string) error {
			if err := validateRemoteAbsolutePath(value); err != nil {
				return fmt.Errorf("release root must be an absolute remote path")
			}
			return nil
		},
	)
	if err != nil {
		return binding, err
	}

	if deployment.Runtime.PublicDirectory != "" {
		binding.PublicRoot, err = promptValidatedEditableTargetValueWithPrevious(
			ui,
			"External public root",
			"Absolute existing web-server document-root path; OPS preserves a real directory before linking it to the active release.",
			binding.PublicRoot,
			suggestions.Previous.PublicRoot,
			true,
			func(value string) error {
				if err := validateRemoteAbsolutePath(value); err != nil {
					return fmt.Errorf("public_root must be an absolute remote path")
				}
				if remotePathTreesOverlap(value, binding.Root) || remotePathTreesOverlap(value+".nexss-ops-backup", binding.Root) {
					return fmt.Errorf("public_root must not overlap the private release root")
				}
				return nil
			},
		)
		if err != nil {
			return binding, err
		}
	} else if binding.PublicRoot != "" {
		ui.Warn(fmt.Sprintf("Cleared saved External public root (%s) because the deployment does not declare runtime.public_directory.", binding.PublicRoot))
		binding.PublicRoot = ""
	}

	if deployment.PostgresBackup != nil {
		updatedBackupSuggestion := defaultRemotePostgresBackupRootForTarget(sshUser, homeDir, binding.Root)
		if updatedBackupSuggestion == "" {
			updatedBackupSuggestion = suggestions.BackupRoot
		}
		if binding.BackupRoot == "" || (binding.Root != previousRoot && binding.BackupRoot == previousAutoBackup) {
			binding.BackupRoot = updatedBackupSuggestion
		}
		if binding.BackupRoot != "" && validateBackupRootPath(binding.BackupRoot, binding.Root, binding.PublicRoot, "") != nil {
			ui.Warn(fmt.Sprintf("Replaced unsafe Remote backup root (%s) with safe suggestion %s.", binding.BackupRoot, updatedBackupSuggestion))
			binding.BackupRoot = updatedBackupSuggestion
		}
		databaseEnv := deployment.PostgresBackup.DatabaseEnv
		if databaseEnv == "" {
			databaseEnv = "DATABASE_URL"
		}
		backupDescription := fmt.Sprintf("Absolute private path for verified PostgreSQL dumps on this same VPS using the app's existing database (%s; no second database). Must stay outside htdocs, public root, releases, and current/previous.", databaseEnv)
		binding.BackupRoot, err = promptValidatedEditableTargetValueWithPrevious(
			ui,
			"Remote backup root",
			backupDescription,
			binding.BackupRoot,
			suggestions.Previous.BackupRoot,
			true,
			func(value string) error {
				return validateBackupRootPath(value, binding.Root, binding.PublicRoot, binding.EnvironmentFile)
			},
		)
		if err != nil {
			return binding, err
		}
		binding.LocalBackupDirectory, err = promptEditableTargetValueWithPrevious(ui, "Local PostgreSQL backup download directory", "Private local folder for verified snapshot bundles; stored only in the private target profile.", binding.LocalBackupDirectory, suggestions.Previous.LocalBackupDirectory, true)
		if err != nil {
			return binding, err
		}
	}

	if deployment.Runtime.Kind == "systemd" {
		if service := deployment.Runtime.ServiceName; service != "" {
			binding.Service = service
		} else {
			binding.Service, err = promptValidatedEditableTargetValue(
				ui,
				"Systemd service",
				"Existing systemd unit to restart after code activation.",
				binding.Service,
				true,
				func(value string) error {
					if !systemdServicePattern.MatchString(value) {
						return fmt.Errorf("service must be a valid systemd unit name")
					}
					return nil
				},
			)
			if err != nil {
				return binding, err
			}
		}
	}

	needsEnvironmentFile := hasRuntimeEnvironment(deployment)
	if needsEnvironmentFile || binding.EnvironmentFile != "" {
		binding.EnvironmentFile, err = promptValidatedEditableTargetValueWithPrevious(
			ui,
			"Environment file",
			"Absolute external path outside the repository; default mode is 0600.",
			binding.EnvironmentFile,
			suggestions.Previous.EnvironmentFile,
			needsEnvironmentFile,
			func(value string) error {
				if value == "" {
					return nil
				}
				if err := validateRemoteAbsolutePath(value); err != nil {
					return fmt.Errorf("environment_file must be an absolute remote path")
				}
				for _, opsPath := range []string{
					path.Join(binding.Root, "releases"),
					path.Join(binding.Root, "incoming"),
					path.Join(binding.Root, "current"),
					path.Join(binding.Root, "previous"),
				} {
					if remotePathTreesOverlap(value, opsPath) {
						return fmt.Errorf("environment_file must not overlap OPS-managed release, upload, or pointer paths")
					}
				}
				if binding.BackupRoot != "" && remotePathTreesOverlap(value, binding.BackupRoot) {
					return fmt.Errorf("environment_file must not overlap backup_root")
				}
				if binding.PublicRoot != "" && (remotePathTreesOverlap(value, binding.PublicRoot) || remotePathTreesOverlap(value, binding.PublicRoot+".nexss-ops-backup")) {
					return fmt.Errorf("environment_file must not overlap public_root")
				}
				return nil
			},
		)
		if err != nil {
			return binding, err
		}
	}
	if binding.EnvironmentFile != "" {
		mode, modeErr := promptValidatedEditableTargetValue(
			ui,
			"Environment file mode",
			"Use 0640 only when the application needs direct file access and a specific Unix group is configured.",
			binding.EnvironmentFileMode,
			false,
			func(value string) error {
				if value != "" && value != "0600" && value != "0640" {
					return fmt.Errorf("environment_file_mode must be 0600 or 0640")
				}
				return nil
			},
		)
		if modeErr != nil {
			return binding, modeErr
		}
		if mode == "" {
			mode = "0600"
		}
		binding.EnvironmentFileMode = mode
		if mode == "0640" {
			binding.EnvironmentFileGroup, err = promptValidatedEditableTargetValue(
				ui,
				"Environment file group",
				"Existing Unix group allowed to read the environment file.",
				binding.EnvironmentFileGroup,
				true,
				func(value string) error {
					if !unixGroupPattern.MatchString(value) {
						return fmt.Errorf("environment_file_group must be a safe Unix group name")
					}
					return nil
				},
			)
			if err != nil {
				return binding, err
			}
		} else {
			binding.EnvironmentFileGroup = ""
		}
	} else {
		binding.EnvironmentFileMode = ""
		binding.EnvironmentFileGroup = ""
	}

	binding.HealthBaseURL, err = promptValidatedEditableTargetValue(
		ui,
		"Health-check base URL",
		"Absolute HTTP(S) origin reachable from the OPS controller or target as declared.",
		binding.HealthBaseURL,
		true,
		func(value string) error {
			return validateHealthBaseURL(value)
		},
	)
	if err != nil {
		return binding, err
	}
	return binding, nil
}

func promptValidatedEditableTargetValue(
	ui SetupUI,
	label string,
	description string,
	current string,
	required bool,
	validate func(string) error,
) (string, error) {
	return promptValidatedEditableTargetValueWithPrevious(ui, label, description, current, current, required, validate)
}

func promptValidatedEditableTargetValueWithPrevious(
	ui SetupUI,
	label string,
	description string,
	current string,
	previous string,
	required bool,
	validate func(string) error,
) (string, error) {
	for {
		value, err := promptEditableTargetValueWithPrevious(ui, label, description, current, previous, required)
		if err != nil {
			return "", err
		}
		if validate != nil {
			if validationErr := validate(value); validationErr != nil {
				ui.Error(fmt.Sprintf("%s: %v", label, validationErr))
				continue
			}
		}
		return value, nil
	}
}

func promptEditableTargetValue(ui SetupUI, label, description, current string, required bool) (string, error) {
	return promptEditableTargetValueWithPrevious(ui, label, description, current, current, required)
}

func promptEditableTargetValueWithPrevious(ui SetupUI, label, description, current, previous string, required bool) (string, error) {
	switch {
	case previous != "" && previous != current:
		description += " Previously saved value: " + previous + ". Selected value: " + current + ". Leave blank to keep the selected value."
	case previous == "" && current != "":
		description += " Suggested value: " + current + ". Leave blank to use it."
	case previous != "" && current == "":
		description += " Previously saved value: " + previous + ". The selected value is empty. Leave blank to keep it empty."
	case current != "":
		description += " Current value: " + current + ". Leave blank to keep it."
	default:
		description += " Leave blank to keep it empty."
	}
	if !required {
		description += " Enter !clear to remove it."
	}
	setting := Setting{
		ID:          "target_" + strings.ReplaceAll(strings.ToLower(label), " ", "_"),
		Label:       label,
		Description: description,
		Type:        SettingString,
		Required:    required,
	}
	value, err := ui.Prompt(setting)
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if value == "" {
		if required && current == "" {
			return "", fmt.Errorf("%s is required", label)
		}
		return current, nil
	}
	if value == "!clear" {
		if required {
			return "", fmt.Errorf("%s is required and cannot be cleared", label)
		}
		return "", nil
	}
	if hasControlCharacters(value) {
		return "", fmt.Errorf("%s must not contain control characters", label)
	}
	return value, nil
}

func findFreshOpenSSHConfigAliasChoice(choices []openSSHConfigAliasChoice, selected openSSHConfigAliasChoice) (openSSHConfigAliasChoice, error) {
	for _, choice := range choices {
		if choice.alias == selected.alias && choice.selectorSHA256 == selected.selectorSHA256 {
			choice.label = selected.label
			return choice, nil
		}
	}
	return openSSHConfigAliasChoice{}, fmt.Errorf("SSH settings for alias %q changed while its profile choices were displayed; reopen target setup to review the updated details", selected.alias)
}

func configureTargetSSH(ctx context.Context, ui SetupUI, current VPSSSHConfig, creating bool) (VPSSSHConfig, bool, error) {
	return configureTargetSSHWithOptions(ctx, ui, current, creating, false)
}

func configureTargetSSHWithOptions(ctx context.Context, ui SetupUI, current VPSSSHConfig, creating, allowKeepCurrent bool) (VPSSSHConfig, bool, error) {
	choices, err := listOpenSSHConfigAliasChoices()
	if err != nil {
		if current.HostAlias != "" && !allowKeepCurrent {
			return current, false, fmt.Errorf("list OpenSSH config aliases before editing this target: %w", err)
		}
		ui.Warn(fmt.Sprintf("OpenSSH alias profiles are unavailable: %v. You can keep the current target or enter host, user, and port manually.", err))
		choices = nil
	}

	canKeepCurrent := !creating && allowKeepCurrent && current.Host != "" && current.User != ""
	if canKeepCurrent || len(choices) > 0 || current.HostAlias != "" {
		previewResolved := make([]resolvedOpenSSHConfig, len(choices))
		previewAvailable := make([]bool, len(choices))
		currentlySelected := make([]bool, len(choices))
		options := make([]string, 0, len(choices)+2)
		if canKeepCurrent {
			options = append(options, "Keep current SSH target: "+formatSSHTargetSummary(current))
		}
		for index, choice := range choices {
			var label string
			resolved, resolveErr := resolveOpenSSHConfigAliasChoice(ctx, choice, "")
			if resolveErr != nil {
				label = choice.alias + " | unsupported SSH settings: " + resolveErr.Error()
			} else {
				label = formatOpenSSHConfigAliasChoice(choice, resolved)
				previewResolved[index] = resolved
				previewAvailable[index] = true
				currentlySelected[index] = choice.alias == current.HostAlias && resolvedOpenSSHConfigMatchesPin(resolved, current)
			}
			choices[index].label = label
			if currentlySelected[index] {
				label += " (currently selected)"
			}
			options = append(options, label)
		}
		if current.HostAlias == "" && !canKeepCurrent {
			options = append(options, "Enter host, user, and port manually")
		} else if current.HostAlias != "" {
			options = append(options, "Switch to explicit host, user, and port")
		} else {
			options = append(options, "Edit host, user, and port manually")
		}
		choice, selectErr := ui.Select("Choose an SSH alias or manual host. Endpoint details are display-only; SSH uses the alias or host/port. Strict host-key checking stays enabled.", options)
		if errors.Is(selectErr, io.EOF) {
			return current, false, nil
		}
		if selectErr != nil {
			return current, false, selectErr
		}
		if choice == 0 {
			return current, false, nil
		}
		if choice < 1 || choice > len(options) {
			return current, false, fmt.Errorf("SSH target chooser returned an invalid choice")
		}
		aliasOffset := 0
		if canKeepCurrent {
			if choice == 1 {
				return current, true, nil
			}
			aliasOffset = 1
		}
		aliasIndex := choice - 1 - aliasOffset
		if aliasIndex >= 0 && aliasIndex < len(choices) {
			selectedChoice := choices[aliasIndex]
			freshChoices, freshErr := listOpenSSHConfigAliasChoices()
			if freshErr != nil {
				return current, false, fmt.Errorf("refresh SSH profile choices before saving: %w", freshErr)
			}
			selectedChoice, freshErr = findFreshOpenSSHConfigAliasChoice(freshChoices, selectedChoice)
			if freshErr != nil {
				return current, false, freshErr
			}
			resolved, resolveErr := resolveOpenSSHConfigAliasChoice(ctx, selectedChoice, "")
			if resolveErr != nil {
				return current, false, resolveErr
			}
			latestChoices, latestErr := listOpenSSHConfigAliasChoices()
			if latestErr != nil {
				return current, false, fmt.Errorf("verify SSH profile choices before saving: %w", latestErr)
			}
			selectedChoice, latestErr = findFreshOpenSSHConfigAliasChoice(latestChoices, selectedChoice)
			if latestErr != nil {
				return current, false, latestErr
			}
			if previewAvailable[aliasIndex] && resolved.fingerprint != previewResolved[aliasIndex].fingerprint {
				return current, false, fmt.Errorf("SSH settings for alias %q changed while its profile choices were displayed; reopen target setup to review the updated details", selectedChoice.alias)
			}
			updated := pinOpenSSHConfigAlias(current, selectedChoice.alias, resolved)
			if creating {
				ui.Info(fmt.Sprintf("OpenSSH choice %q resolves to host %s, user %s, port %d. Saving pins these settings; later config changes require re-saving the profile.", selectedChoice.alias, resolved.hostname, resolved.user, resolved.port))
			}
			if !creating {
				updated.KnownHostsFile, err = promptEditableTargetValue(ui, "Known hosts file", "Optional absolute known_hosts path; Nexss OPS keeps strict host-key checking enabled for the resolved host.", updated.KnownHostsFile, false)
				if err != nil {
					return current, false, err
				}
			}
			reportPendingSSHTargetChange(ui, current, updated)
			return updated, true, nil
		}
	}

	savedTarget := current
	current.HostAlias = ""
	current.ConfigSHA256 = ""
	current.IdentityFiles = nil
	current.CertificateFiles = nil
	current.IdentityAgent = ""
	current.IdentitiesOnly = false
	current.OpenSSHOptions = nil
	if creating {
		current.Host, err = promptTargetValue(ui, "SSH host", "Host name or IP address for this private target; example: vps.example.com.", true, "")
		if err != nil {
			return current, false, err
		}
		current.User, err = promptTargetValue(ui, "SSH user", "Remote deployment account; batch SSH authentication is required. Example: deploy.", true, "")
		if err != nil {
			return current, false, err
		}
		portText, portErr := promptValidatedEditableTargetValue(ui, "SSH port", "SSH TCP port; default is 22.", "22", true, func(value string) error {
			_, err := parseSSHPort(value)
			return err
		})
		if portErr != nil {
			return current, false, portErr
		}
		current.Port, err = parseSSHPort(portText)
		if err != nil {
			return current, false, err
		}
		return current, true, nil
	}
	current.Host, err = promptEditableTargetValue(ui, "SSH host", "Host name or IP address for this private target.", current.Host, true)
	if err != nil {
		return current, false, err
	}
	current.User, err = promptEditableTargetValue(ui, "SSH user", "Remote deployment account; batch SSH authentication is required.", current.User, true)
	if err != nil {
		return current, false, err
	}
	currentPort := "22"
	if current.Port > 0 {
		currentPort = strconv.Itoa(current.Port)
	}
	portText, err := promptValidatedEditableTargetValue(ui, "SSH port", "SSH port.", currentPort, true, func(value string) error {
		_, err := parseSSHPort(value)
		return err
	})
	if err != nil {
		return current, false, err
	}
	current.Port, err = parseSSHPort(portText)
	if err != nil {
		return current, false, err
	}
	current.IdentityFile, err = promptEditableTargetValue(ui, "SSH identity file", "Optional absolute path to the private key; key material stays in the SSH agent or key file.", current.IdentityFile, false)
	if err != nil {
		return current, false, err
	}
	current.KnownHostsFile, err = promptEditableTargetValue(ui, "Known hosts file", "Optional absolute known_hosts path; strict host-key checking remains enabled.", current.KnownHostsFile, false)
	if err != nil {
		return current, false, err
	}
	reportPendingSSHTargetChange(ui, savedTarget, current)
	return current, true, nil
}

func parseSSHPort(value string) (int, error) {
	port, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("SSH port must be an integer between 1 and 65535")
	}
	return port, nil
}

func chooseTargetProfile(config TargetProfilesFile, project ProjectContext, profilesPath, current string, ui SetupUI) (string, bool, error) {
	profileNames := make([]string, 0, len(config.Profiles))
	for name := range config.Profiles {
		profileNames = append(profileNames, name)
	}
	sort.Strings(profileNames)
	options := make([]string, 0, len(profileNames)+1)
	ui.Info("Profile status: [READY] all required settings are valid; [REQUIRED MISSING] or [INVALID] means select the profile to configure or repair it; [DEFAULT] marks editable suggestions.")
	for _, name := range profileNames {
		profile := config.Profiles[name]
		readiness := targetProfileStatusForProject(project, name, profile, profilesPath)
		label := formatTargetProfileChoice(name, profile, current, readiness)
		options = append(options, label)
		if len(readiness.defaults) > 0 {
			ui.Warn(fmt.Sprintf("[DEFAULT] %s uses editable suggested values: %s", name, strings.Join(readiness.defaults, "; ")))
		}
	}
	options = append(options, "Create a new target profile")
	choice, err := ui.Select("Choose a private target profile", options)
	if err != nil {
		return "", false, err
	}
	if choice == 0 {
		return "", false, nil
	}
	if choice < 1 || choice > len(options) {
		return "", false, fmt.Errorf("target profile chooser returned an invalid choice")
	}
	if choice <= len(profileNames) {
		return profileNames[choice-1], true, nil
	}
	name, err := promptTargetValue(ui, "New target profile name", "Lowercase identifier for a reusable VPS target, such as production or staging.", true, "")
	if err != nil {
		return "", false, err
	}
	if !deploymentNamePattern.MatchString(name) {
		return "", false, fmt.Errorf("target profile name must be a lowercase identifier")
	}
	if _, exists := config.Profiles[name]; exists {
		return "", false, fmt.Errorf("target profile %q already exists; choose it from the profile list", name)
	}
	return name, true, nil
}

func formatTargetProfileChoice(name string, profile VPSProfile, current string, readiness targetProfileStatus) string {
	destination := formatSSHTargetDetails(profile.SSH)
	if profile.SSH.HostAlias != "" {
		destination = "alias " + profile.SSH.HostAlias + " | " + destination
	}
	label := fmt.Sprintf("[%s] %s — %s", readiness.status, name, destination)
	if readiness.message != "" {
		label += " — " + readiness.message
	}
	if name == current {
		label += " (currently selected)"
	}
	return label
}
