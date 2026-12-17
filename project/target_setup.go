package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// RunTargetSetup creates or extends the private target profile for the current
// project. It never writes target data into the project manifest or repository.
func RunTargetSetup(ctx context.Context, project ProjectContext, profilesPath string, ui SetupUI) error {
	return RunTargetSetupWithOptions(ctx, project, profilesPath, TargetSetupOptions{}, ui)
}

// TargetSetupOptions controls optional changes to an existing target profile.
type TargetSetupOptions struct {
	ChooseProfile bool
	EditSSH       bool
}

// RunTargetSetupWithOptions creates or extends a private target profile, applying
// only the explicitly requested profile and SSH selection changes.
func RunTargetSetupWithOptions(ctx context.Context, project ProjectContext, profilesPath string, options TargetSetupOptions, ui SetupUI) error {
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
	if options.ChooseProfile || len(config.Profiles) > 0 {
		_, profileExists := config.Profiles[profileName]
		if options.ChooseProfile || !profileExists {
			var selected bool
			profileName, selected, err = chooseTargetProfile(config, projectName, profileName, ui)
			if err != nil {
				return targetPromptError(err)
			}
			if !selected {
				return nil
			}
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
		sshConfig, selected, err := configureTargetSSH(ctx, ui, profile.SSH, true)
		if err != nil {
			return targetPromptError(err)
		}
		if !selected {
			return nil
		}
		profile.SSH = sshConfig
	}

	binding, bindingExists := profile.Projects[projectName]
	if project.Manifest.OPS.Deployment.PostgresBackup != nil && binding.LocalBackupDirectory == "" {
		binding.LocalBackupDirectory = defaultLocalBackupDirectory(profilesPath, projectName)
	}
	binding, err = applyTargetSetupDefaults(project, profile, binding)
	if err != nil {
		return err
	}
	deployment := project.Manifest.OPS.Deployment
	editingAgain := false
	for {
		showTargetSetupChecklist(ui, targetSetupChecklistFields(project, profile, binding, profilesPath))
		profileEditorUsed := bindingExists || editingAgain
		if !bindingExists && !editingAgain {
			ui.Info("Configure this project's release root and runtime bindings. Manifest defaults are prefilled; leave a value blank to keep it.")
			binding, err = editTargetProjectBinding(ui, project, binding)
			if err != nil {
				return targetPromptError(err)
			}
		} else if profileExists || editingAgain {
			profile, binding, err = editSavedTargetProfile(ctx, ui, project, profile, binding, options.EditSSH)
			if err != nil {
				if errors.Is(err, errTargetSetupCancelled) {
					return nil
				}
				return targetPromptError(err)
			}
		}
		if project.Manifest.OPS.Deployment.PostgresBackup != nil && binding.BackupRoot == "" {
			binding.BackupRoot = defaultRemotePostgresBackupRoot(binding.Root)
		}
		if project.Manifest.OPS.Deployment.PostgresBackup != nil && binding.BackupRoot == "" {
			if binding.BackupRoot, err = promptTargetValue(ui, "Remote backup root", "Absolute private path for verified PostgreSQL dumps; do not overlap releases or current/previous code pointers. Example: /home/<ssh-user>/apps/<project>/backups/postgres.", true, ""); err != nil {
				return targetPromptError(err)
			}
		}
		if deployment.Runtime.PublicDirectory != "" && binding.PublicRoot == "" {
			if binding.PublicRoot, err = promptTargetValue(ui, "External public root", "Absolute existing web-server document-root path; OPS preserves a real directory before linking it to the active release. Example: /home/<ssh-user>/htdocs/<configured-site-root>.", true, ""); err != nil {
				return targetPromptError(err)
			}
		}
		if binding.EnvironmentFileMode == "0640" && binding.EnvironmentFileGroup == "" {
			if binding.EnvironmentFileGroup, err = promptTargetValue(ui, "Environment file group", "Existing Unix group that is allowed to read this project's environment file. Example: www-data.", true, ""); err != nil {
				return targetPromptError(err)
			}
		}
		if binding.HealthBaseURL == "" {
			if binding.HealthBaseURL, err = promptTargetValue(ui, "Health-check base URL", "Absolute http(s) origin reachable from this OPS machine; the manifest supplies the endpoint path. Example: https://your-site.example.", true, ""); err != nil {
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

		if !profileEditorUsed && deployment.RedisACL != nil && profile.Redis == nil {
			ui.Info("Configure the Redis provisioning endpoint. The administrator credential is entered later in project setup and stored only in the profile's native secret store.")
			redis := &VPSRedisTarget{}
			if redis.Host, err = promptTargetValue(ui, "Redis host", "Reachable from the VPS; use a private address where possible. Example: 127.0.0.1 when Redis runs on this VPS.", true, ""); err != nil {
				return targetPromptError(err)
			}
			portText, err := promptTargetValue(ui, "Redis port", "Observed TCP port for the existing shared Redis service; common example: 6379.", true, "")
			if err != nil {
				return targetPromptError(err)
			}
			redis.Port, err = strconv.Atoi(portText)
			if err != nil {
				return fmt.Errorf("Redis port must be an integer")
			}
			if redis.AdminUser, err = promptTargetValue(ui, "Redis provisioning admin user", "Administrative Redis identity used only to provision this project's ACL user. Example: ops-provisioner.", true, ""); err != nil {
				return targetPromptError(err)
			}
			redis.TLS = deployment.RedisACL.RequireTLS
			redis.Database = 0
			profile.Redis = redis
		}

		if !profileEditorUsed && deployment.Observability.Provider == "openobserve" && profile.OpenObserve == nil {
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
		choice, err := ui.Select("Save the private VPS target profile outside this project repository?", []string{"Save target profile", "Return to editing"})
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read target profile confirmation: %w", err)
		}
		switch choice {
		case 0:
			return nil
		case 2:
			editingAgain = true
			continue
		case 1:
			if err := SaveTargetProfiles(profilesPath, config); err != nil {
				return err
			}
			ui.Success("Private VPS target profile saved with mode 0600.")
			return nil
		default:
			return fmt.Errorf("target setup UI returned an invalid save choice")
		}
	}
}

type targetSetupStatusField struct {
	label            string
	value            string
	required         bool
	defaultValue     string
	example          string
	hideDefaultValue bool
}

func deploymentPathTemplate(manifestTemplate, fallback string) string {
	if manifestTemplate != "" {
		return manifestTemplate
	}
	return fallback
}

func defaultSystemdServiceName(project ProjectContext) string {
	if serviceName := project.Manifest.OPS.Deployment.Runtime.ServiceName; serviceName != "" {
		return serviceName
	}
	return project.Manifest.Project.Name + ".service"
}

func applyTargetSetupDefaults(project ProjectContext, profile VPSProfile, binding VPSProjectTarget) (VPSProjectTarget, error) {
	deployment := project.Manifest.OPS.Deployment
	projectName := project.Manifest.Project.Name
	if binding.Root == "" {
		rootTemplate := deploymentPathTemplate(deployment.RootTemplate, DefaultVPSRootTemplate)
		root, err := resolveRemotePathTemplate(rootTemplate, profile.SSH.User, projectName)
		if err != nil {
			return binding, fmt.Errorf("resolve remote release-root template: %w", err)
		}
		binding.Root = root
	}
	if deployment.Runtime.PublicDirectory != "" && binding.PublicRoot == "" {
		publicRoot, err := resolveRemotePathTemplate(deployment.PublicRootTemplate, profile.SSH.User, projectName)
		if err != nil {
			return binding, fmt.Errorf("resolve external public-root template: %w", err)
		}
		binding.PublicRoot = publicRoot
	}
	if binding.EnvironmentFile == "" && hasRuntimeEnvironment(deployment) {
		environmentFile, err := resolveRemotePathTemplate(deploymentPathTemplate(deployment.EnvironmentFileTemplate, DefaultVPSEnvironmentFileTemplate), profile.SSH.User, projectName)
		if err != nil {
			return binding, fmt.Errorf("resolve environment-file template: %w", err)
		}
		binding.EnvironmentFile = environmentFile
	}
	if binding.EnvironmentFile != "" && binding.EnvironmentFileMode == "" {
		binding.EnvironmentFileMode = "0600"
	}
	if deployment.Runtime.Kind == "systemd" && binding.Service == "" {
		binding.Service = defaultSystemdServiceName(project)
	}
	if binding.HealthBaseURL == "" {
		binding.HealthBaseURL = deployment.Health.BaseURL
	}
	return binding, nil
}

func resolveTargetPathDefault(manifestTemplate, fallback, username, projectName string) string {
	if username == "" {
		return ""
	}
	resolved, err := resolveRemotePathTemplate(deploymentPathTemplate(manifestTemplate, fallback), username, projectName)
	if err != nil {
		return ""
	}
	return resolved
}

func targetSetupChecklistFields(project ProjectContext, profile VPSProfile, binding VPSProjectTarget, profilesPath string) []targetSetupStatusField {
	deployment := project.Manifest.OPS.Deployment
	sshPortValue := ""
	if profile.SSH.Port > 0 {
		sshPortValue = strconv.Itoa(profile.SSH.Port)
	}
	fields := []targetSetupStatusField{
		{label: "SSH host", value: profile.SSH.Host, required: true, example: "vps.example.com"},
		{label: "SSH user", value: profile.SSH.User, required: true, example: "deploy"},
		{label: "SSH port", value: sshPortValue, defaultValue: "22"},
		{label: "SSH identity file", value: profile.SSH.IdentityFile},
		{label: "Known hosts file", value: profile.SSH.KnownHostsFile},
		{label: "Remote release root", value: binding.Root, required: true, defaultValue: resolveTargetPathDefault(deployment.RootTemplate, DefaultVPSRootTemplate, profile.SSH.User, project.Manifest.Project.Name)},
	}
	if profile.SSH.HostAlias != "" {
		fields = append(fields, targetSetupStatusField{label: "OpenSSH config alias", value: profile.SSH.HostAlias, required: true})
	}
	if deployment.PostgresBackup != nil {
		backupRootDefault := defaultRemotePostgresBackupRoot(binding.Root)
		fields = append(fields,
			targetSetupStatusField{label: "Remote backup root", value: binding.BackupRoot, required: true, defaultValue: backupRootDefault, example: "/home/<ssh-user>/apps/<project>/backups/postgres", hideDefaultValue: true},
			targetSetupStatusField{label: "Local PostgreSQL backup download directory", value: binding.LocalBackupDirectory, defaultValue: defaultLocalBackupDirectory(profilesPath, project.Manifest.Project.Name)},
		)
	}
	if deployment.Runtime.Kind == "systemd" {
		fields = append(fields, targetSetupStatusField{label: "Systemd service", value: binding.Service, required: true, defaultValue: defaultSystemdServiceName(project)})
	}
	if deployment.Runtime.PublicDirectory != "" {
		fields = append(fields, targetSetupStatusField{label: "External public root", value: binding.PublicRoot, required: true, defaultValue: resolveTargetPathDefault(deployment.PublicRootTemplate, "", profile.SSH.User, project.Manifest.Project.Name), example: "/home/<ssh-user>/htdocs/<configured-site-root>"})
	}
	needsEnvironmentFile := hasRuntimeEnvironment(deployment)
	if needsEnvironmentFile || binding.EnvironmentFile != "" {
		fields = append(fields,
			targetSetupStatusField{label: "Environment file", value: binding.EnvironmentFile, required: needsEnvironmentFile, defaultValue: resolveTargetPathDefault(deployment.EnvironmentFileTemplate, DefaultVPSEnvironmentFileTemplate, profile.SSH.User, project.Manifest.Project.Name), example: "/home/<ssh-user>/apps/<project>/shared/.env"},
			targetSetupStatusField{label: "Environment file mode", value: binding.EnvironmentFileMode, defaultValue: "0600"},
		)
		if binding.EnvironmentFileMode == "0640" {
			fields = append(fields, targetSetupStatusField{label: "Environment file group", value: binding.EnvironmentFileGroup, required: true})
		}
	}
	fields = append(fields, targetSetupStatusField{label: "Health-check base URL", value: binding.HealthBaseURL, required: true, defaultValue: deployment.Health.BaseURL, example: "https://your-site.example"})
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
			targetSetupStatusField{label: "Redis host", value: redis.Host, required: redisRequired, example: "127.0.0.1"},
			targetSetupStatusField{label: "Redis port", value: portValue, required: redisRequired, example: "6379"},
			targetSetupStatusField{label: "Redis provisioning admin user", value: redis.AdminUser, required: redisRequired, example: "ops-provisioner"},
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
	ui.Info("Private VPS target profile status (saved values are hidden; editable defaults and examples are shown):")
	for _, field := range fields {
		status := targetSetupFieldStatus(field)
		label := field.label
		if field.example != "" && strings.TrimSpace(field.value) == "" && field.defaultValue == "" {
			label += " (example: " + field.example + ")"
		}
		message := fmt.Sprintf("[%s] %s", status, label)
		if status == "DEFAULT" && field.defaultValue != "" && !field.hideDefaultValue {
			message += " — suggested: " + field.defaultValue
		}
		if printer, ok := ui.(interface{ fieldStatus(status, label string) }); ok {
			printer.fieldStatus(status, label)
			continue
		}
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

func defaultRemotePostgresBackupRoot(releaseRoot string) string {
	if !path.IsAbs(releaseRoot) || validateRemoteAbsolutePath(releaseRoot) != nil {
		return ""
	}
	backupRoot := path.Join(releaseRoot, "backups", "postgres")
	if err := validateRemoteAbsolutePath(backupRoot); err != nil {
		return ""
	}
	return backupRoot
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
