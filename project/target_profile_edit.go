package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

func editSavedTargetProfile(ctx context.Context, ui SetupUI, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, editSSH bool) (VPSProfile, VPSProjectTarget, error) {
	var err error
	if editSSH {
		sshConfig, selected, err := configureTargetSSH(ctx, ui, profile.SSH, false)
		if err != nil {
			return profile, binding, err
		}
		if !selected {
			return profile, binding, errTargetSetupCancelled
		}
		profile.SSH = sshConfig
	}

	binding, err = editTargetProjectBinding(ui, project, binding)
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
			redis.AdminUser, err = promptEditableTargetValue(ui, "Redis provisioning admin user", "Administrative Redis identity used only to provision this project's ACL user.", redis.AdminUser, deployment.RedisACL != nil)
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
	var err error
	binding.Root, err = promptEditableTargetValue(ui, "Remote release root", "Absolute path for immutable releases and current/previous code pointers.", binding.Root, true)
	if err != nil {
		return binding, err
	}
	if project.Manifest.OPS.Deployment.PostgresBackup != nil {
		if binding.BackupRoot == "" {
			binding.BackupRoot = defaultRemotePostgresBackupRoot(binding.Root)
		}
		binding.BackupRoot, err = promptEditableTargetValue(ui, "Remote backup root", "Absolute private path for verified PostgreSQL dumps, outside live release paths.", binding.BackupRoot, true)
		if err != nil {
			return binding, err
		}
		binding.LocalBackupDirectory, err = promptEditableTargetValue(ui, "Local PostgreSQL backup download directory", "Private local folder for verified snapshot bundles; stored only in the private target profile.", binding.LocalBackupDirectory, true)
		if err != nil {
			return binding, err
		}
	}
	publicRootRequired := project.Manifest.OPS.Deployment.Runtime.PublicDirectory != ""
	binding.PublicRoot, err = promptEditableTargetValue(ui, "External public root", "Absolute existing web-server document-root path; OPS preserves a real directory before linking it to the active release.", binding.PublicRoot, publicRootRequired)
	if err != nil {
		return binding, err
	}
	if project.Manifest.OPS.Deployment.Runtime.Kind == "systemd" {
		binding.Service, err = promptEditableTargetValue(ui, "Systemd service", "Existing systemd unit to restart after code activation.", binding.Service, true)
		if err != nil {
			return binding, err
		}
	}
	deployment := project.Manifest.OPS.Deployment
	needsEnvironmentFile := len(deployment.Environment) > 0 || deployment.RedisACL != nil || deployment.Observability.Provider == "openobserve" || deployment.Runtime.EnvironmentFileLink != ""
	binding.EnvironmentFile, err = promptEditableTargetValue(ui, "Environment file", "Absolute external path outside the repository; default mode is 0600.", binding.EnvironmentFile, needsEnvironmentFile)
	if err != nil {
		return binding, err
	}
	if binding.EnvironmentFile != "" {
		mode, modeErr := promptEditableTargetValue(ui, "Environment file mode", "Use 0640 only when the application needs direct file access and a specific Unix group is configured.", binding.EnvironmentFileMode, false)
		if modeErr != nil {
			return binding, modeErr
		}
		if mode == "" {
			mode = "0600"
		}
		binding.EnvironmentFileMode = mode
		if mode == "0640" {
			binding.EnvironmentFileGroup, err = promptEditableTargetValue(ui, "Environment file group", "Existing Unix group allowed to read this project's environment file.", binding.EnvironmentFileGroup, true)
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
	binding.HealthBaseURL, err = promptEditableTargetValue(ui, "Health-check base URL", "Absolute HTTP(S) origin reachable from the OPS controller or target as declared.", binding.HealthBaseURL, true)
	if err != nil {
		return binding, err
	}
	return binding, nil
}

func promptEditableTargetValue(ui SetupUI, label, description, current string, required bool) (string, error) {
	if current != "" {
		description += " Current value: " + current + ". Leave blank to keep it."
	} else {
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

var errTargetSetupCancelled = errors.New("target setup cancelled")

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
	choices, err := listOpenSSHConfigAliasChoices()
	if err != nil {
		if current.HostAlias != "" {
			return current, false, fmt.Errorf("list OpenSSH config aliases before editing this target: %w", err)
		}
		ui.Warn(fmt.Sprintf("OpenSSH alias profiles are unavailable: %v. Use the explicit host, user, and port option to run with an isolated SSH config.", err))
		choices = nil
	}

	if len(choices) > 0 || current.HostAlias != "" {
		previewResolved := make([]resolvedOpenSSHConfig, len(choices))
		previewAvailable := make([]bool, len(choices))
		currentlySelected := make([]bool, len(choices))
		options := make([]string, 0, len(choices)+1)
		for index, choice := range choices {
			var label string
			resolved, err := resolveOpenSSHConfigAliasChoice(ctx, choice, "")
			if err != nil {
				label = choice.alias + " | unsupported SSH settings: " + err.Error()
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
		if current.HostAlias == "" {
			options = append(options, "Enter host, user, and port manually")
		} else {
			options = append(options, "Switch to explicit host, user, and port")
		}
		choice, err := ui.Select("Choose an SSH profile; options show destination, port, user, keys, certificates, agent, and authentication settings", options)
		if errors.Is(err, io.EOF) {
			return current, false, nil
		}
		if err != nil {
			return current, false, err
		}
		if choice == 0 {
			return current, false, nil
		}
		if choice < 1 || choice > len(options) {
			return current, false, fmt.Errorf("SSH target chooser returned an invalid choice")
		}
		if choice <= len(choices) {
			selectedChoice := choices[choice-1]
			freshChoices, err := listOpenSSHConfigAliasChoices()
			if err != nil {
				return current, false, fmt.Errorf("refresh SSH profile choices before saving: %w", err)
			}
			selectedChoice, err = findFreshOpenSSHConfigAliasChoice(freshChoices, selectedChoice)
			if err != nil {
				return current, false, err
			}
			resolved, err := resolveOpenSSHConfigAliasChoice(ctx, selectedChoice, "")
			if err != nil {
				return current, false, err
			}
			latestChoices, err := listOpenSSHConfigAliasChoices()
			if err != nil {
				return current, false, fmt.Errorf("verify SSH profile choices before saving: %w", err)
			}
			selectedChoice, err = findFreshOpenSSHConfigAliasChoice(latestChoices, selectedChoice)
			if err != nil {
				return current, false, err
			}
			if previewAvailable[choice-1] && resolved.fingerprint != previewResolved[choice-1].fingerprint {
				return current, false, fmt.Errorf("SSH settings for alias %q changed while its profile choices were displayed; reopen target setup to review the updated details", selectedChoice.alias)
			}
			updated := pinOpenSSHConfigAlias(current, selectedChoice.alias, resolved)
			pinChanged := current.HostAlias != selectedChoice.alias || current.ConfigSHA256 != resolved.fingerprint || current.Host != resolved.hostname || current.User != resolved.user || current.Port != resolved.port
			if !creating && pinChanged {
				ui.Warn(fmt.Sprintf("Saved SSH target was %s@%s:%d (alias %q); this selection resolves to %s@%s:%d (%s). Saving changes this target profile; existing release plans remain bound to the previous target and will not be redirected.", current.User, current.Host, current.Port, current.HostAlias, resolved.user, resolved.hostname, resolved.port, selectedChoice.label))
			} else {
				ui.Info(fmt.Sprintf("OpenSSH choice %q resolves to %s@%s:%d. Saving pins this effective configuration; a later config change will block SSH use until the profile is re-saved.", selectedChoice.label, resolved.user, resolved.hostname, resolved.port))
			}
			if !creating {
				updated.KnownHostsFile, err = promptEditableTargetValue(ui, "Known hosts file", "Optional absolute known_hosts path; Nexss OPS keeps strict host-key checking enabled for the resolved host.", updated.KnownHostsFile, false)
				if err != nil {
					return current, false, err
				}
			}
			return updated, true, nil
		}
	}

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
		current.Port = 22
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
	port, err := promptEditableTargetValue(ui, "SSH port", "SSH port.", strconv.Itoa(current.Port), true)
	if err != nil {
		return current, false, err
	}
	current.Port, err = strconv.Atoi(port)
	if err != nil {
		return current, false, fmt.Errorf("SSH port must be an integer")
	}
	current.IdentityFile, err = promptEditableTargetValue(ui, "SSH identity file", "Optional absolute path to the private key; key material stays in the SSH agent or key file.", current.IdentityFile, false)
	if err != nil {
		return current, false, err
	}
	current.KnownHostsFile, err = promptEditableTargetValue(ui, "Known hosts file", "Optional absolute known_hosts path; strict host-key checking remains enabled.", current.KnownHostsFile, false)
	if err != nil {
		return current, false, err
	}
	return current, true, nil
}

func chooseTargetProfile(config TargetProfilesFile, projectName, current string, ui SetupUI) (string, bool, error) {
	profileNames := make([]string, 0, len(config.Profiles))
	for name := range config.Profiles {
		profileNames = append(profileNames, name)
	}
	sort.Strings(profileNames)
	options := make([]string, 0, len(profileNames)+1)
	for _, name := range profileNames {
		label := name
		if name == current {
			label += " (currently selected for this project)"
		}
		if _, configured := config.Profiles[name].Projects[projectName]; !configured {
			label += " (target shared, project binding not configured)"
		}
		options = append(options, label)
	}
	options = append(options, "Create a new target profile")
	choice, err := ui.Select("Choose a private target profile for this project", options)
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
	name, err := promptTargetValue(ui, "New target profile name", "Lowercase identifier for a reusable VPS target, such as staging or production.", true, "")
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
