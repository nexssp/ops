package project

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func editSavedTargetProfile(ui SetupUI, project ProjectContext, profile VPSProfile, binding VPSProjectTarget) (VPSProfile, VPSProjectTarget, error) {
	var err error
	profile.SSH.Host, err = promptEditableTargetValue(ui, "SSH host", "Host name or IP address for this private target.", profile.SSH.Host, true)
	if err != nil {
		return profile, binding, err
	}
	profile.SSH.User, err = promptEditableTargetValue(ui, "SSH user", "Remote deployment account; batch SSH authentication is required.", profile.SSH.User, true)
	if err != nil {
		return profile, binding, err
	}
	port, err := promptEditableTargetValue(ui, "SSH port", "SSH port.", strconv.Itoa(profile.SSH.Port), true)
	if err != nil {
		return profile, binding, err
	}
	profile.SSH.Port, err = strconv.Atoi(port)
	if err != nil {
		return profile, binding, fmt.Errorf("SSH port must be an integer")
	}
	profile.SSH.IdentityFile, err = promptEditableTargetValue(ui, "SSH identity file", "Optional absolute path to the private key; key material stays in the SSH agent or key file.", profile.SSH.IdentityFile, false)
	if err != nil {
		return profile, binding, err
	}
	profile.SSH.KnownHostsFile, err = promptEditableTargetValue(ui, "Known hosts file", "Optional absolute known_hosts path; strict host-key checking remains enabled.", profile.SSH.KnownHostsFile, false)
	if err != nil {
		return profile, binding, err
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
