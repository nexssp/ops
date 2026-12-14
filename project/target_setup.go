package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// RunTargetSetup creates or extends the private target profile for the current
// project. It never writes target data into the project manifest or repository.
func RunTargetSetup(ctx context.Context, project ProjectContext, profilesPath string, ui SetupUI) error {
	if err := validateRunInputs(project, &targetSetupClient{}, ui); err != nil {
		return err
	}
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil {
		return fmt.Errorf("private VPS target setup requires ops.adapter: vps and ops.deployment")
	}
	if !ui.Interactive() {
		return fmt.Errorf("private VPS target setup requires an interactive terminal")
	}
	if strings.TrimSpace(profilesPath) == "" {
		var err error
		profilesPath, err = DefaultTargetProfilesPath()
		if err != nil {
			return err
		}
	}
	profilesPath, err := filepath.Abs(profilesPath)
	if err != nil {
		return fmt.Errorf("resolve private target profile path")
	}
	if err := ensureTargetProfilesPathOutsideProject(profilesPath, project.Dir); err != nil {
		return err
	}

	config := TargetProfilesFile{Version: TargetProfilesVersion, Profiles: make(map[string]VPSProfile)}
	if _, err := os.Lstat(profilesPath); err == nil {
		config, err = LoadTargetProfiles(profilesPath)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect private target profile file")
	}
	if config.Profiles == nil {
		config.Profiles = make(map[string]VPSProfile)
	}
	projectName := project.Manifest.Project.Name
	profileName := config.ActiveProfiles[projectName]
	if profileName == "" {
		profileName = project.Manifest.OPS.Deployment.Profile
	}
	if len(config.Profiles) > 0 {
		var selected bool
		profileName, selected, err = chooseTargetProfile(config, projectName, profileName, ui)
		if err != nil {
			return targetPromptError(err)
		}
		if !selected {
			return nil
		}
	}
	if config.ActiveProfiles == nil {
		config.ActiveProfiles = make(map[string]string)
	}
	config.ActiveProfiles[projectName] = profileName
	profile, profileExists := config.Profiles[profileName]
	if !profileExists {
		profile = VPSProfile{Projects: make(map[string]VPSProjectTarget)}
	}
	if profile.Projects == nil {
		profile.Projects = make(map[string]VPSProjectTarget)
	}

	if !profileExists {
		ui.Info("Configure the SSH target once. Host, account, and remote paths are saved only in the private target profile file.")
		if profile.SSH.Host, err = promptTargetValue(ui, "SSH host", "Host name or IP address for this private target.", true, ""); err != nil {
			return targetPromptError(err)
		}
		if profile.SSH.User, err = promptTargetValue(ui, "SSH user", "Remote deployment account; batch SSH authentication is required.", true, ""); err != nil {
			return targetPromptError(err)
		}
		portText, err := promptTargetValue(ui, "SSH port", "SSH port (default 22).", false, "22")
		if err != nil {
			return targetPromptError(err)
		}
		if portText == "" {
			portText = "22"
		}
		profile.SSH.Port, err = strconv.Atoi(portText)
		if err != nil {
			return fmt.Errorf("SSH port must be an integer")
		}
		if profile.SSH.IdentityFile, err = promptTargetValue(ui, "SSH identity file", "Optional absolute path to the private key; key material stays outside this file.", false, ""); err != nil {
			return targetPromptError(err)
		}
		if profile.SSH.KnownHostsFile, err = promptTargetValue(ui, "Known hosts file", "Optional absolute known_hosts path; strict host-key checking remains enabled.", false, ""); err != nil {
			return targetPromptError(err)
		}
	}

	binding, bindingExists := profile.Projects[projectName]
	if project.Manifest.OPS.Deployment.PostgresBackup != nil && binding.LocalBackupDirectory == "" {
		binding.LocalBackupDirectory = defaultLocalBackupDirectory(profilesPath, projectName)
	}
	showTargetSetupChecklist(ui, targetSetupChecklistFields(project, profile, binding, profilesPath))
	if !bindingExists {
		ui.Info("Configure this project's release root and runtime bindings in the private target profile.")
	} else if profileExists {
		profile, binding, err = editSavedTargetProfile(ui, project, profile, binding)
		if err != nil {
			return targetPromptError(err)
		}
	}
	if binding.Root == "" {
		rootDefault, err := resolveRemoteRootTemplate(project.Manifest.OPS.Deployment.RootTemplate, profile.SSH.User, projectName)
		if err != nil {
			return fmt.Errorf("resolve remote release-root template: %w", err)
		}
		if binding.Root, err = promptTargetValue(ui, "Remote release root", "Absolute path for immutable releases and current/previous code pointers.", true, rootDefault); err != nil {
			return targetPromptError(err)
		}
	}
	if project.Manifest.OPS.Deployment.PostgresBackup != nil && binding.BackupRoot == "" {
		if binding.BackupRoot, err = promptTargetValue(ui, "Remote backup root", "Absolute private path for verified PostgreSQL dumps; do not overlap releases or current/previous code pointers.", true, ""); err != nil {
			return targetPromptError(err)
		}
	}
	if project.Manifest.OPS.Deployment.PostgresBackup != nil && !bindingExists {
		binding.LocalBackupDirectory, err = promptTargetValue(ui, "Local PostgreSQL backup download directory", "Private local folder for verified snapshot bundles; saved only in this private target profile.", false, binding.LocalBackupDirectory)
		if err != nil {
			return targetPromptError(err)
		}
	}
	if project.Manifest.OPS.Deployment.Runtime.Kind == "systemd" && binding.Service == "" {
		if binding.Service, err = promptTargetValue(ui, "Systemd service", "Existing systemd unit to restart after code activation.", true, ""); err != nil {
			return targetPromptError(err)
		}
	}
	deployment := project.Manifest.OPS.Deployment
	if deployment.Runtime.PublicDirectory != "" && binding.PublicRoot == "" {
		if binding.PublicRoot, err = promptTargetValue(ui, "External public root", "Absolute existing web-server document-root path; OPS preserves a real directory before linking it to the active release.", true, ""); err != nil {
			return targetPromptError(err)
		}
	}
	if binding.EnvironmentFile == "" && (len(deployment.Environment) > 0 || deployment.RedisACL != nil || deployment.Observability.Provider == "openobserve" || deployment.Runtime.EnvironmentFileLink != "") {
		if binding.EnvironmentFile, err = promptTargetValue(ui, "Environment file", "Absolute external path outside the repository; default mode is 0600.", true, ""); err != nil {
			return targetPromptError(err)
		}
	}
	if binding.EnvironmentFile != "" && binding.EnvironmentFileMode == "" {
		binding.EnvironmentFileMode, err = promptTargetValue(ui, "Environment file mode", "Use 0640 only when the application needs direct file access and a specific Unix group is configured.", false, "0600")
		if err != nil {
			return targetPromptError(err)
		}
	}
	if binding.EnvironmentFileMode == "0640" && binding.EnvironmentFileGroup == "" {
		if binding.EnvironmentFileGroup, err = promptTargetValue(ui, "Environment file group", "Existing Unix group that is allowed to read this project's environment file.", true, ""); err != nil {
			return targetPromptError(err)
		}
	}
	if binding.HealthBaseURL == "" {
		if binding.HealthBaseURL, err = promptTargetValue(ui, "Health-check base URL", "Absolute http(s) origin reachable from this OPS machine; the manifest supplies the endpoint path.", true, ""); err != nil {
			return targetPromptError(err)
		}
	}
	if deployment.PostgresBackup != nil {
		if binding.LocalBackupDirectory == "" {
			return fmt.Errorf("local PostgreSQL backup download directory is required")
		}
		binding.LocalBackupDirectory, err = filepath.Abs(binding.LocalBackupDirectory)
		if err != nil {
			return fmt.Errorf("resolve local PostgreSQL backup download directory")
		}
		if err := ensureTargetProfilesPathOutsideProject(binding.LocalBackupDirectory, project.Dir); err != nil {
			return fmt.Errorf("local PostgreSQL backup download directory: %w", err)
		}
	}
	profile.Projects[projectName] = binding

	if deployment.RedisACL != nil && profile.Redis == nil {
		ui.Info("Configure the Redis provisioning endpoint. The administrator credential is entered later in project setup and stored only in the profile's native secret store.")
		redis := &VPSRedisTarget{}
		if redis.Host, err = promptTargetValue(ui, "Redis host", "Reachable from the VPS; use a private address where possible.", true, ""); err != nil {
			return targetPromptError(err)
		}
		portText, err := promptTargetValue(ui, "Redis port", "TCP port for the existing shared Redis service.", true, "")
		if err != nil {
			return targetPromptError(err)
		}
		redis.Port, err = strconv.Atoi(portText)
		if err != nil {
			return fmt.Errorf("Redis port must be an integer")
		}
		if redis.AdminUser, err = promptTargetValue(ui, "Redis provisioning admin user", "Administrative Redis identity used only to provision this project's ACL user.", true, ""); err != nil {
			return targetPromptError(err)
		}
		tlsDefault := "false"
		if deployment.RedisACL.RequireTLS {
			tlsDefault = "true"
		}
		tlsText, err := promptTargetValue(ui, "Use Redis TLS", "Enter true or false.", false, tlsDefault)
		if err != nil {
			return targetPromptError(err)
		}
		if tlsText == "" {
			tlsText = "false"
		}
		redis.TLS, err = strconv.ParseBool(tlsText)
		if err != nil {
			return fmt.Errorf("Redis TLS choice must be true or false")
		}
		databaseText, err := promptTargetValue(ui, "Redis database number", "Database index from 0 to 15 (default 0).", false, "0")
		if err != nil {
			return targetPromptError(err)
		}
		if databaseText == "" {
			databaseText = "0"
		}
		redis.Database, err = strconv.Atoi(databaseText)
		if err != nil {
			return fmt.Errorf("Redis database number must be an integer")
		}
		profile.Redis = redis
	}

	if deployment.Observability.Provider == "openobserve" && profile.OpenObserve == nil {
		ui.Info("OpenObserve is optional and best-effort. Leaving its endpoint blank does not block deployment or application startup.")
		openObserve := &OpenObserveTarget{}
		if openObserve.Endpoint, err = promptTargetValue(ui, "OpenObserve OTLP endpoint", "Shared collector endpoint; blank leaves export unconfigured.", false, ""); err != nil {
			return targetPromptError(err)
		}
		openObserve.AuthSecretRef = deployment.Observability.AuthSecretSetting
		if openObserve.AuthSecretRef == "" {
			if openObserve.AuthSecretRef, err = promptTargetValue(ui, "OpenObserve auth secret reference", "Optional ID of a declared secret setting stored in the target's native secret store.", false, ""); err != nil {
				return targetPromptError(err)
			}
		}
		if openObserve.Endpoint != "" || openObserve.AuthSecretRef != "" {
			profile.OpenObserve = openObserve
		}
	}

	config.Version = TargetProfilesVersion
	config.Profiles[profileName] = profile
	if err := ValidateTargetProfiles(config); err != nil {
		return fmt.Errorf("private target profile is invalid: %w", err)
	}
	if profile.OpenObserve != nil && profile.OpenObserve.AuthSecretRef != "" && !hasSecretSetting(project.Manifest, profile.OpenObserve.AuthSecretRef) {
		return fmt.Errorf("OpenObserve auth reference must name a secret setting in this project's manifest")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	confirmed, err := ui.Confirm("Save the private VPS target profile outside this project repository?")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read target profile confirmation")
	}
	if !confirmed {
		return nil
	}
	if err := SaveTargetProfiles(profilesPath, config); err != nil {
		return err
	}
	ui.Success("Private VPS target profile saved with mode 0600.")
	return nil
}

type targetSetupStatusField struct {
	label        string
	value        string
	required     bool
	defaultValue string
}

func targetSetupChecklistFields(project ProjectContext, profile VPSProfile, binding VPSProjectTarget, profilesPath string) []targetSetupStatusField {
	deployment := project.Manifest.OPS.Deployment
	sshPortValue := ""
	if profile.SSH.Port > 0 {
		sshPortValue = strconv.Itoa(profile.SSH.Port)
	}
	fields := []targetSetupStatusField{
		{label: "SSH host", value: profile.SSH.Host, required: true},
		{label: "SSH user", value: profile.SSH.User, required: true},
		{label: "SSH port", value: sshPortValue, defaultValue: "22"},
		{label: "SSH identity file", value: profile.SSH.IdentityFile},
		{label: "Known hosts file", value: profile.SSH.KnownHostsFile},
		{label: "Remote release root", value: binding.Root, required: true},
	}
	if deployment.PostgresBackup != nil {
		fields = append(fields,
			targetSetupStatusField{label: "Remote backup root", value: binding.BackupRoot, required: true},
			targetSetupStatusField{label: "Local PostgreSQL backup download directory", value: binding.LocalBackupDirectory, defaultValue: defaultLocalBackupDirectory(profilesPath, project.Manifest.Project.Name)},
		)
	}
	if deployment.Runtime.Kind == "systemd" {
		fields = append(fields, targetSetupStatusField{label: "Systemd service", value: binding.Service, required: true})
	}
	if deployment.Runtime.PublicDirectory != "" {
		fields = append(fields, targetSetupStatusField{label: "External public root", value: binding.PublicRoot, required: true})
	}
	needsEnvironmentFile := len(deployment.Environment) > 0 || deployment.RedisACL != nil || deployment.Observability.Provider == "openobserve" || deployment.Runtime.EnvironmentFileLink != ""
	if needsEnvironmentFile || binding.EnvironmentFile != "" {
		fields = append(fields,
			targetSetupStatusField{label: "Environment file", value: binding.EnvironmentFile, required: needsEnvironmentFile},
			targetSetupStatusField{label: "Environment file mode", value: binding.EnvironmentFileMode, defaultValue: "0600"},
		)
		if binding.EnvironmentFileMode == "0640" {
			fields = append(fields, targetSetupStatusField{label: "Environment file group", value: binding.EnvironmentFileGroup, required: true})
		}
	}
	fields = append(fields, targetSetupStatusField{label: "Health-check base URL", value: binding.HealthBaseURL, required: true})
	if deployment.RedisACL != nil || profile.Redis != nil {
		redis := VPSRedisTarget{}
		if profile.Redis != nil {
			redis = *profile.Redis
		}
		tlsDefault := "false"
		redisRequired := deployment.RedisACL != nil
		if deployment.RedisACL != nil && deployment.RedisACL.RequireTLS {
			tlsDefault = "true"
		}
		tlsValue := ""
		portValue := ""
		databaseValue := ""
		if profile.Redis != nil {
			tlsValue = strconv.FormatBool(redis.TLS)
			if redis.Port > 0 {
				portValue = strconv.Itoa(redis.Port)
			}
			databaseValue = strconv.Itoa(redis.Database)
		}
		fields = append(fields,
			targetSetupStatusField{label: "Redis host", value: redis.Host, required: redisRequired},
			targetSetupStatusField{label: "Redis port", value: portValue, required: redisRequired},
			targetSetupStatusField{label: "Redis provisioning admin user", value: redis.AdminUser, required: redisRequired},
			targetSetupStatusField{label: "Use Redis TLS", value: tlsValue, defaultValue: tlsDefault},
			targetSetupStatusField{label: "Redis database number", value: databaseValue, defaultValue: "0"},
		)
	}
	if deployment.Observability.Provider == "openobserve" || profile.OpenObserve != nil {
		endpoint, authSecretRef := "", ""
		if profile.OpenObserve != nil {
			endpoint = profile.OpenObserve.Endpoint
			authSecretRef = profile.OpenObserve.AuthSecretRef
		}
		fields = append(fields, targetSetupStatusField{label: "OpenObserve OTLP endpoint", value: endpoint})
		if deployment.Observability.AuthSecretSetting == "" {
			fields = append(fields, targetSetupStatusField{label: "OpenObserve auth secret reference", value: authSecretRef})
		}
	}
	return fields
}

func targetSetupFieldStatus(field targetSetupStatusField) string {
	value := strings.TrimSpace(field.value)
	if value != "" {
		if field.defaultValue != "" && value == field.defaultValue {
			return "DEFAULT"
		}
		return "SET"
	}
	if field.defaultValue != "" {
		return "DEFAULT"
	}
	if field.required {
		return "REQUIRED MISSING"
	}
	return "OPTIONAL"
}

func showTargetSetupChecklist(ui SetupUI, fields []targetSetupStatusField) {
	ui.Info("Private VPS target profile field status (configured values are hidden):")
	for _, field := range fields {
		status := targetSetupFieldStatus(field)
		if printer, ok := ui.(interface{ fieldStatus(status, label string) }); ok {
			printer.fieldStatus(status, field.label)
			continue
		}
		message := fmt.Sprintf("[%s] %s", status, field.label)
		switch status {
		case "REQUIRED MISSING":
			ui.Error(message)
		case "SET":
			ui.Success(message)
		case "DEFAULT":
			ui.Warn(message)
		default:
			ui.Info(message)
		}
	}
}

func ensureTargetProfilesPathOutsideProject(profilesPath, projectDir string) error {
	projectRoot, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return fmt.Errorf("resolve project directory for private target profile safety")
	}
	resolvedPath, err := resolveFuturePath(profilesPath)
	if err != nil {
		return fmt.Errorf("resolve private target profile destination")
	}
	relative, err := filepath.Rel(projectRoot, resolvedPath)
	if err != nil {
		if pathsOnDifferentVolumes(projectRoot, resolvedPath) {
			return nil
		}
		return fmt.Errorf("compare private target profile destination with project directory")
	}
	if relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		return fmt.Errorf("private target profile must be stored outside the project repository")
	}
	return nil
}

func pathsOnDifferentVolumes(first, second string) bool {
	firstVolume, secondVolume := filepath.VolumeName(first), filepath.VolumeName(second)
	return firstVolume != "" && secondVolume != "" && !strings.EqualFold(firstVolume, secondVolume)
}

func defaultLocalBackupDirectory(profilesPath, projectName string) string {
	return filepath.Join(filepath.Dir(profilesPath), "backups", projectName)
}

func resolveFuturePath(filePath string) (string, error) {
	absolute, err := filepath.Abs(filePath)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	missing := []string{filepath.Base(absolute)}
	ancestor := filepath.Dir(absolute)
	for {
		resolved, err := filepath.EvalSymlinks(ancestor)
		if err == nil {
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", err
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
	}
}

func promptTargetValue(ui SetupUI, label, description string, required bool, defaultValue string) (string, error) {
	setting := Setting{ID: "target_" + strings.ReplaceAll(strings.ToLower(label), " ", "_"), Label: label, Description: description, Type: SettingString, Required: required}
	if defaultValue != "" {
		setting.Description += " Default: " + defaultValue
	}
	value, err := ui.Prompt(setting)
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if value == "" {
		if defaultValue != "" {
			return defaultValue, nil
		}
		if required {
			return "", fmt.Errorf("%s is required", label)
		}
		return "", nil
	}
	if hasControlCharacters(value) {
		return "", fmt.Errorf("%s must not contain control characters", label)
	}
	return value, nil
}

func targetPromptError(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// SaveTargetProfiles writes a validated target profile atomically with private
// permissions. The file is never located under or copied into a project.
func SaveTargetProfiles(filePath string, config TargetProfilesFile) error {
	if err := ValidateTargetProfiles(config); err != nil {
		return err
	}
	filePath, err := filepath.Abs(filePath)
	if err != nil {
		return fmt.Errorf("resolve private target profile path")
	}
	parent := filepath.Dir(filePath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create private target profile directory")
	}
	parentInfo, err := os.Lstat(parent)
	if err != nil || parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
		return fmt.Errorf("private target profile directory must be a regular directory")
	}
	if runtime.GOOS != "windows" && parentInfo.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("private target profile directory must not be group/world accessible")
	}
	if info, err := os.Lstat(filePath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("target profile file must be a regular non-symlink file")
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("target profile file permissions must be 0600 or stricter")
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect target profile file")
	}
	payload, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode private target profiles")
	}
	defer clear(payload)
	temporary, err := os.CreateTemp(parent, ".targets-*.yml")
	if err != nil {
		return fmt.Errorf("create private target profile temporary file")
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return fmt.Errorf("secure private target profile file")
	}
	if _, err := temporary.Write(payload); err != nil {
		temporary.Close()
		return fmt.Errorf("write private target profile file")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync private target profile file")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close private target profile file")
	}
	if err := os.Rename(temporaryPath, filePath); err != nil {
		return fmt.Errorf("install private target profile file")
	}
	return nil
}

// targetSetupClient satisfies the shared input validator without being used for
// adapter operations; target setup writes only the private profile file.
type targetSetupClient struct{}

func (targetSetupClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{}, fmt.Errorf("target setup does not call an application adapter")
}
