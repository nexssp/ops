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
	ChooseProfile        bool
	EditSSH              bool
	remoteInspector      targetRemoteInspector
	targetSetupCancelled *bool
}

type targetPathSuggestions struct {
	Root                 string
	BackupRoot           string
	LocalBackupDirectory string
	PublicRoot           string
	EnvironmentFile      string
	Service              string
	HealthBaseURL        string
	Previous             VPSProjectTarget
}

// RunTargetSetupWithOptions guides the operator through selecting or creating a
// private target profile, choosing an SSH alias or explicit host/user/port,
// inspecting the remote account read-only when reachable, deriving user-aware
// safe paths, verifying paths read-only, optionally creating explicitly approved
// missing remote folders, and saving only after confirmation.
func RunTargetSetupWithOptions(ctx context.Context, project ProjectContext, profilesPath string, options TargetSetupOptions, ui SetupUI) (resultErr error) {
	if options.targetSetupCancelled != nil {
		*options.targetSetupCancelled = false
	}
	defer func() {
		if errors.Is(resultErr, errTargetSetupCancelled) {
			resultErr = cancelTargetSetup(ui, options)
		}
	}()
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

	projectName := project.Manifest.Project.Name
	config := TargetProfilesFile{Version: TargetProfilesVersion, Profiles: make(map[string]VPSProfile)}
	if _, err := os.Lstat(profilesPath); err == nil {
		config, err = loadTargetProfilesForEditing(profilesPath, projectName, project.Manifest.OPS.Deployment.Profile)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect private target profile file")
	}
	if config.Profiles == nil {
		config.Profiles = make(map[string]VPSProfile)
	}
	inspector := options.remoteInspector
	if inspector == nil {
		inspector = sshTargetRemoteInspector{}
	}

	profileName := config.ActiveProfiles[projectName]
	if profileName == "" {
		profileName = project.Manifest.OPS.Deployment.Profile
	}
	configuredProfileName := profileName
	if len(config.Profiles) > 0 || options.ChooseProfile {
		var selected bool
		profileName, selected, err = chooseTargetProfile(config, project, profilesPath, profileName, ui)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return cancelTargetSetup(ui, options)
			}
			return targetPromptError(err)
		}
		if !selected {
			return cancelTargetSetup(ui, options)
		}
	} else {
		ui.Info(fmt.Sprintf("Creating private target profile %q (saved outside this repository).", profileName))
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
	savedSSH := profile.SSH

	binding, bindingExists := profile.Projects[projectName]
	originalBinding := binding
	deployment := project.Manifest.OPS.Deployment
	editingAgain := false
	for {
		if !profileExists && !editingAgain {
			ui.Info("Choose an SSH alias or enter host, user, and port. Strict host-key checking stays enabled.")
			sshConfig, selected, sshErr := configureTargetSSHWithOptions(ctx, ui, profile.SSH, true, false)
			if sshErr != nil {
				return targetPromptError(sshErr)
			}
			if !selected {
				return cancelTargetSetup(ui, options)
			}
			profile.SSH = sshConfig
		} else {
			allowKeepCurrent := !(options.EditSSH && !editingAgain)
			sshConfig, selected, sshErr := configureTargetSSHWithOptions(ctx, ui, profile.SSH, false, allowKeepCurrent)
			if sshErr != nil {
				return targetPromptError(sshErr)
			}
			if !selected {
				return cancelTargetSetup(ui, options)
			}
			profile.SSH = sshConfig
		}
		ui.Info(fmt.Sprintf("Selected: %s", formatSSHTargetSummary(profile.SSH)))

		snapshot := inspector.InspectAccount(ctx, profile.SSH)
		canUseTrustHostKeyCommand := profileExists && configuredProfileName == profileName && !sshTargetConfigChanged(savedSSH, profile.SSH)
		showTargetRemoteAccountSnapshot(ui, profile.SSH, snapshot, canUseTrustHostKeyCommand)

		suggestions, err := deriveTargetPathSuggestions(project, profile.SSH.User, snapshot.HomeDir, profilesPath)
		if err != nil {
			return err
		}
		suggestions.Previous = originalBinding
		binding = reconcileTargetBindingForSSHUser(ui, project, profile.SSH.User, snapshot.HomeDir, binding, suggestions)

		ui.Info("Set deployment paths and runtime settings. Press Enter to keep the selected value.")
		profileEditorUsed := bindingExists || editingAgain
		if !bindingExists && !editingAgain {
			binding, err = editTargetProjectBindingWithContext(ui, project, profile.SSH.User, snapshot.HomeDir, binding, suggestions)
			if err != nil {
				return targetPromptError(err)
			}
		} else {
			profile, binding, err = editTargetProfileDetails(ctx, ui, project, profile, binding, snapshot.HomeDir, suggestions, false, true)
			if err != nil {
				if errors.Is(err, errTargetSetupCancelled) {
					return cancelTargetSetup(ui, options)
				}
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
			ui.Info("Configure the Redis provisioning endpoint. The administrator credential is entered later in deployment setup and stored only in the profile's native secret store.")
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
			ui.Error(fmt.Sprintf("Target profile validation failed: %v", err))
			choice, selectErr := ui.Select("Fix the configuration before saving?", []string{"Return to editing"})
			if selectErr != nil {
				if errors.Is(selectErr, io.EOF) {
					return cancelTargetSetup(ui, options)
				}
				return fmt.Errorf("read target profile recovery choice: %w", selectErr)
			}
			if choice == 0 {
				return cancelTargetSetup(ui, options)
			}
			editingAgain = true
			continue
		}
		if profile.OpenObserve != nil && profile.OpenObserve.AuthSecretRef != "" && !hasSecretSetting(project.Manifest, profile.OpenObserve.AuthSecretRef) {
			return fmt.Errorf("OpenObserve auth reference must name a configured secret setting")
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		showTargetSetupSummary(ui, profileName, project, profile, binding, profilesPath)
		checkReport := inspector.CheckBinding(ctx, profile.SSH, binding, deployment.Runtime)
		showTargetRemoteCheckReport(ui, profile.SSH, checkReport)

		missingDirs := creatableMissingRemoteDirectories(checkReport)
		if len(missingDirs) > 0 {
			ui.Warn(fmt.Sprintf("Missing remote folders on %s (not created yet):", formatSSHTargetDetails(profile.SSH)))
			for _, dir := range missingDirs {
				ui.Info(fmt.Sprintf("  - %s (mode %s)", dir.Path, dir.Mode))
			}
			choice, selectErr := ui.Select("Save the private VPS target profile?", []string{
				"Save target profile (without creating remote folders)",
				"Create the listed missing remote folders and save target profile",
				"Return to editing",
			})
			if errors.Is(selectErr, io.EOF) {
				return cancelTargetSetup(ui, options)
			}
			if selectErr != nil {
				return fmt.Errorf("read target profile confirmation: %w", selectErr)
			}
			switch choice {
			case 0:
				return cancelTargetSetup(ui, options)
			case 1:
				if err := SaveTargetProfiles(profilesPath, config); err != nil {
					return err
				}
				ui.Success("Private VPS target profile saved with mode 0600 (remote folders unchanged).")
				return nil
			case 2:
				if err := inspector.CreateDirectories(ctx, profile.SSH, missingDirs); err != nil {
					ui.Error(fmt.Sprintf("Failed to create remote folders on %s: %v", formatSSHTargetDetails(profile.SSH), err))
					editingAgain = true
					continue
				}
				for _, dir := range missingDirs {
					ui.Success(fmt.Sprintf("Created remote folder %s (mode %s)", dir.Path, dir.Mode))
				}
				if err := SaveTargetProfiles(profilesPath, config); err != nil {
					return err
				}
				ui.Success("Private VPS target profile saved with mode 0600.")
				return nil
			case 3:
				editingAgain = true
				continue
			default:
				return fmt.Errorf("target setup UI returned an invalid save choice")
			}
		}

		choice, err := ui.Select("Save the private VPS target profile?", []string{"Save target profile", "Return to editing"})
		if errors.Is(err, io.EOF) {
			return cancelTargetSetup(ui, options)
		}
		if err != nil {
			return fmt.Errorf("read target profile confirmation: %w", err)
		}
		switch choice {
		case 0:
			return cancelTargetSetup(ui, options)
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

func cancelTargetSetup(ui SetupUI, options TargetSetupOptions) error {
	if options.targetSetupCancelled != nil {
		*options.targetSetupCancelled = true
	}
	ui.Info("Target setup cancelled. No target profile changes were saved.")
	return nil
}

func showTargetRemoteProbeFailure(ui SetupUI, err error, operation string) {
	if sshFailureKindOf(err) == sshFailureRemoteCommand {
		ui.Warn(fmt.Sprintf("SSH reached the host, but the read-only %s failed.", operation))
		ui.Info(fmt.Sprintf("Reason: %v", err))
		ui.Info("Next: " + sshRemoteCommandNextStep(err))
		return
	}
	ui.Warn(fmt.Sprintf("Read-only SSH %s did not complete.", operation))
	ui.Info(fmt.Sprintf("Reason: %v", err))
}

func showTargetRemoteAccountSnapshot(ui SetupUI, sshConfig VPSSSHConfig, snapshot targetRemoteAccountSnapshot, trustCommandUsesSavedTarget bool) {
	if snapshot.Reachable {
		homeDisplay := snapshot.HomeDir
		if homeDisplay == "" {
			homeDisplay = "/home/" + sshConfig.User
		}
		userDisplay := snapshot.RemoteUser
		if userDisplay == "" {
			userDisplay = sshConfig.User
		}
		ui.Success(fmt.Sprintf("SSH inspection OK: user %s, home %s", userDisplay, homeDisplay))
		if snapshot.RemoteUser != "" && sshConfig.User != "" && snapshot.RemoteUser != sshConfig.User {
			ui.Warn(fmt.Sprintf("Mismatch: SSH logged in as %q, but the profile user is %q.", snapshot.RemoteUser, sshConfig.User))
		}
		if len(snapshot.HomeFolders) > 0 {
			ui.Info(fmt.Sprintf("Remote folders in %s: %s", homeDisplay, strings.Join(snapshot.HomeFolders, ", ")))
		}
		if len(snapshot.AppFolders) > 0 {
			ui.Info(fmt.Sprintf("Existing folders in %s/apps: %s", homeDisplay, strings.Join(snapshot.AppFolders, ", ")))
		}
		if len(snapshot.BackupFolders) > 0 {
			ui.Info(fmt.Sprintf("Existing folders in %s/backups: %s", homeDisplay, strings.Join(snapshot.BackupFolders, ", ")))
		}
		return
	}
	if snapshot.Err != nil {
		showTargetRemoteProbeFailure(ui, snapshot.Err, "account inspection")
		switch sshFailureKindOf(snapshot.Err) {
		case sshFailureUnknownHostKey:
			if trustCommandUsesSavedTarget {
				ui.Info("After independently verifying the server fingerprint, run `nexssops target trust-host-key` to explicitly trust it.")
			} else {
				ui.Info("This selected target is not yet the active saved destination. Save the target profile first; then run `nexssops target trust-host-key` to verify and explicitly trust its fingerprint.")
			}
		case sshFailureChangedHostKey:
			ui.Warn("The server host key differs from the saved entry. Independently verify the server fingerprint and resolve the mismatch before changing trust.")
		}
	}
}

func showTargetSetupSummary(ui SetupUI, profileName string, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, profilesPath string) {
	deployment := project.Manifest.OPS.Deployment
	ui.Info("Target profile summary (saved only to private profile file, outside repository):")
	ui.Info(fmt.Sprintf("  Profile:              %s", profileName))
	ui.Info(fmt.Sprintf("  Profile file:         %s", profilesPath))
	ui.Info(fmt.Sprintf("  SSH target:           %s", formatSSHTargetSummary(profile.SSH)))
	if profile.SSH.IdentityFile != "" {
		ui.Info(fmt.Sprintf("  SSH identity file:    %s", profile.SSH.IdentityFile))
	}
	knownHostsDisplay := profile.SSH.KnownHostsFile
	if knownHostsDisplay == "" {
		knownHostsDisplay = "default (~/.ssh/known_hosts)"
	}
	ui.Info(fmt.Sprintf("  Known hosts file:     %s", knownHostsDisplay))
	ui.Info(fmt.Sprintf("  Remote release root:  %s", binding.Root))
	if deployment.Runtime.PublicDirectory != "" || binding.PublicRoot != "" {
		publicDisplay := binding.PublicRoot
		if publicDisplay == "" {
			publicDisplay = "(unset)"
		}
		ui.Info(fmt.Sprintf("  External public root: %s", publicDisplay))
	}
	if binding.EnvironmentFile != "" {
		envDisplay := fmt.Sprintf("%s (mode %s)", binding.EnvironmentFile, binding.EnvironmentFileMode)
		if binding.EnvironmentFileGroup != "" {
			envDisplay = fmt.Sprintf("%s (mode %s, group %s)", binding.EnvironmentFile, binding.EnvironmentFileMode, binding.EnvironmentFileGroup)
		}
		ui.Info(fmt.Sprintf("  Environment file:     %s", envDisplay))
	}
	if deployment.PostgresBackup != nil {
		databaseEnv := deployment.PostgresBackup.DatabaseEnv
		if databaseEnv == "" {
			databaseEnv = "DATABASE_URL"
		}
		ui.Info(fmt.Sprintf("  Remote backup root:   %s (same VPS, uses %s; no second database)", binding.BackupRoot, databaseEnv))
		ui.Info(fmt.Sprintf("  Local backup folder:  %s", binding.LocalBackupDirectory))
	}
	if deployment.Runtime.Kind == "systemd" {
		scope := deployment.Runtime.SystemdScope
		if scope == "" {
			scope = "system"
		}
		ui.Info(fmt.Sprintf("  Systemd service:      %s (%s scope)", binding.Service, scope))
	}
	healthURL := binding.HealthBaseURL
	if deployment.Health.Path != "" {
		healthURL = strings.TrimRight(binding.HealthBaseURL, "/") + deployment.Health.Path
	}
	if deployment.Health.RunFrom != "" {
		healthURL += fmt.Sprintf(" (checked from %s)", deployment.Health.RunFrom)
	}
	ui.Info(fmt.Sprintf("  Health-check URL:     %s", healthURL))
	if profile.Redis != nil {
		ui.Info(fmt.Sprintf("  Redis provisioning:   %s:%d (admin %s, tls=%t, db=%d)", profile.Redis.Host, profile.Redis.Port, profile.Redis.AdminUser, profile.Redis.TLS, profile.Redis.Database))
	}
	if profile.OpenObserve != nil {
		ui.Info(fmt.Sprintf("  OpenObserve endpoint: %s", profile.OpenObserve.Endpoint))
	}
}

func showTargetRemoteCheckReport(ui SetupUI, sshConfig VPSSSHConfig, report targetRemoteCheckReport) {
	ui.Info("Remote path check (read-only):")
	if report.Reachable {
		userNote := report.RemoteUser
		if userNote == "" {
			userNote = sshConfig.User
		}
		ui.Success(fmt.Sprintf("  [OK] SSH connection (remote user %s)", userNote))
		if report.RemoteUser != "" && sshConfig.User != "" && report.RemoteUser != sshConfig.User {
			ui.Warn(fmt.Sprintf("  [MISMATCH] SSH remote user is %q, expected %q", report.RemoteUser, sshConfig.User))
		}
	} else if report.Err != nil {
		showTargetRemoteProbeFailure(ui, report.Err, "path check")
	} else {
		ui.Info("  [SKIPPED] Live SSH path check unavailable")
	}

	for _, check := range report.PathChecks {
		if check.Mismatch != "" {
			ui.Warn(fmt.Sprintf("  [MISMATCH] %s (%s): %s", check.Label, check.Path, check.Mismatch))
			continue
		}
		if !report.Reachable {
			continue
		}
		switch {
		case check.ExpectFile && check.Kind == remotePathExistsFile:
			ui.Success(fmt.Sprintf("  [OK] %s: %s (file exists)", check.Label, check.Path))
		case check.ExpectFile && check.Kind == remotePathMissing:
			ui.Info(fmt.Sprintf("  [MISSING] %s: %s (file does not exist yet; created during env apply or setup)", check.Label, check.Path))
		case check.Kind == remotePathExistsDir:
			ui.Success(fmt.Sprintf("  [OK] %s: %s (directory exists, writable)", check.Label, check.Path))
		case check.Kind == remotePathExistsSymlink:
			ui.Success(fmt.Sprintf("  [OK] %s: %s (symlink exists)", check.Label, check.Path))
		case check.Kind == remotePathMissing:
			ui.Warn(fmt.Sprintf("  [MISSING] %s: %s (does not exist yet)", check.Label, check.Path))
		default:
			ui.Info(fmt.Sprintf("  [INFO] %s: %s (%s)", check.Label, check.Path, check.Kind))
		}
	}

	if report.Reachable && report.ServiceChecked && report.ServiceName != "" {
		if report.ServiceFound {
			ui.Success(fmt.Sprintf("  [OK] Systemd service: %s found on target", report.ServiceName))
		} else {
			ui.Warn(fmt.Sprintf("  [MISSING] Systemd service: %s was not found on target yet", report.ServiceName))
		}
	}
}

func deriveTargetPathSuggestions(project ProjectContext, sshUser, homeDir, profilesPath string) (targetPathSuggestions, error) {
	deployment := project.Manifest.OPS.Deployment
	projectName := project.Manifest.Project.Name

	rootTemplate := deploymentPathTemplate(deployment.RootTemplate, DefaultVPSRootTemplate)
	root, err := resolveRemotePathTemplateForHome(rootTemplate, sshUser, homeDir, projectName)
	if err != nil {
		return targetPathSuggestions{}, fmt.Errorf("resolve remote release-root template: %w", err)
	}
	suggestions := targetPathSuggestions{
		Root:          root,
		HealthBaseURL: deployment.Health.BaseURL,
	}
	if deployment.Runtime.PublicDirectory != "" && deployment.PublicRootTemplate != "" {
		publicRoot, pubErr := resolveRemotePathTemplateForHome(deployment.PublicRootTemplate, sshUser, homeDir, projectName)
		if pubErr != nil {
			return targetPathSuggestions{}, fmt.Errorf("resolve external public-root template: %w", pubErr)
		}
		suggestions.PublicRoot = publicRoot
	}
	if hasRuntimeEnvironment(deployment) {
		envTemplate := deploymentPathTemplate(deployment.EnvironmentFileTemplate, DefaultVPSEnvironmentFileTemplate)
		envFile, envErr := resolveRemotePathTemplateForHome(envTemplate, sshUser, homeDir, projectName)
		if envErr != nil {
			return targetPathSuggestions{}, fmt.Errorf("resolve environment-file template: %w", envErr)
		}
		suggestions.EnvironmentFile = envFile
	}
	if deployment.PostgresBackup != nil {
		suggestions.BackupRoot = defaultRemotePostgresBackupRootForTarget(sshUser, homeDir, root)
		if profilesPath != "" {
			suggestions.LocalBackupDirectory = defaultLocalBackupDirectory(profilesPath)
		}
	}
	if deployment.Runtime.Kind == "systemd" {
		suggestions.Service = defaultSystemdServiceName(project)
	}
	return suggestions, nil
}

func resolveRemotePathTemplateForHome(template, username, homeDir, projectName string) (string, error) {
	resolved, err := resolveRemotePathTemplate(template, username, projectName)
	if err != nil {
		return "", err
	}
	if homeDir == "" || validateRemoteAbsolutePath(homeDir) != nil {
		return resolved, nil
	}
	cleanedHome := path.Clean(homeDir)
	defaultHome := path.Join("/home", username)
	if cleanedHome != defaultHome && (resolved == defaultHome || strings.HasPrefix(resolved, defaultHome+"/")) {
		rewritten := cleanedHome + strings.TrimPrefix(resolved, defaultHome)
		if validateRemoteAbsolutePath(rewritten) == nil {
			return rewritten, nil
		}
	}
	return resolved, nil
}

func reconcileTargetBindingForSSHUser(
	ui SetupUI,
	project ProjectContext,
	sshUser string,
	homeDir string,
	binding VPSProjectTarget,
	suggestions targetPathSuggestions,
) VPSProjectTarget {
	deployment := project.Manifest.OPS.Deployment

	if deployment.Runtime.PublicDirectory == "" && binding.PublicRoot != "" {
		ui.Warn(fmt.Sprintf("Saved External public root (%s) does not apply because this manifest has no runtime.public_directory; clearing it.", binding.PublicRoot))
		binding.PublicRoot = ""
	}

	if binding.Root == "" {
		binding.Root = suggestions.Root
	} else if owner := pathHomeUser(binding.Root); owner != "" && sshUser != "" && owner != sshUser && suggestions.Root != "" {
		ui.Warn(fmt.Sprintf("Saved Remote release root (%s) belongs to /home/%s, not SSH user %s; suggesting %s instead.", binding.Root, owner, sshUser, suggestions.Root))
		binding.Root = suggestions.Root
	}

	if deployment.Runtime.PublicDirectory != "" {
		if binding.PublicRoot == "" {
			binding.PublicRoot = suggestions.PublicRoot
		} else if owner := pathHomeUser(binding.PublicRoot); owner != "" && sshUser != "" && owner != sshUser && suggestions.PublicRoot != "" {
			ui.Warn(fmt.Sprintf("Saved External public root (%s) belongs to /home/%s, not SSH user %s; suggesting %s instead.", binding.PublicRoot, owner, sshUser, suggestions.PublicRoot))
			binding.PublicRoot = suggestions.PublicRoot
		}
	}

	if hasRuntimeEnvironment(deployment) {
		if binding.EnvironmentFile == "" {
			binding.EnvironmentFile = suggestions.EnvironmentFile
		} else if owner := pathHomeUser(binding.EnvironmentFile); owner != "" && sshUser != "" && owner != sshUser && suggestions.EnvironmentFile != "" {
			ui.Warn(fmt.Sprintf("Saved Environment file (%s) belongs to /home/%s, not SSH user %s; suggesting %s instead.", binding.EnvironmentFile, owner, sshUser, suggestions.EnvironmentFile))
			binding.EnvironmentFile = suggestions.EnvironmentFile
		}
	}
	if binding.EnvironmentFile != "" && binding.EnvironmentFileMode == "" {
		binding.EnvironmentFileMode = "0600"
	}

	if deployment.PostgresBackup != nil {
		backupSuggestion := defaultRemotePostgresBackupRootForTarget(sshUser, homeDir, binding.Root)
		if backupSuggestion == "" {
			backupSuggestion = suggestions.BackupRoot
		}
		switch {
		case binding.BackupRoot == "":
			binding.BackupRoot = backupSuggestion
		case validateBackupRootPath(binding.BackupRoot, binding.Root, binding.PublicRoot, binding.EnvironmentFile) != nil:
			err := validateBackupRootPath(binding.BackupRoot, binding.Root, binding.PublicRoot, binding.EnvironmentFile)
			ui.Warn(fmt.Sprintf("Saved Remote backup root (%s) is unsafe (%v); suggesting %s instead.", binding.BackupRoot, err, backupSuggestion))
			binding.BackupRoot = backupSuggestion
		default:
			if owner := pathHomeUser(binding.BackupRoot); owner != "" && sshUser != "" && owner != sshUser && backupSuggestion != "" {
				ui.Warn(fmt.Sprintf("Saved Remote backup root (%s) belongs to /home/%s, not SSH user %s; suggesting %s instead.", binding.BackupRoot, owner, sshUser, backupSuggestion))
				binding.BackupRoot = backupSuggestion
			}
		}
		if binding.LocalBackupDirectory == "" {
			binding.LocalBackupDirectory = suggestions.LocalBackupDirectory
		}
	}

	if deployment.Runtime.Kind == "systemd" {
		binding.Service = effectiveRuntimeServiceName(deployment.Runtime, binding.Service)
		if binding.Service == "" {
			binding.Service = suggestions.Service
		}
	}
	if binding.HealthBaseURL == "" {
		binding.HealthBaseURL = suggestions.HealthBaseURL
	}
	return binding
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
	suggestions, err := deriveTargetPathSuggestions(project, profile.SSH.User, "", "")
	if err != nil {
		return binding, err
	}
	if binding.Root == "" {
		binding.Root = suggestions.Root
	}
	if project.Manifest.OPS.Deployment.Runtime.PublicDirectory != "" && binding.PublicRoot == "" {
		binding.PublicRoot = suggestions.PublicRoot
	}
	if binding.EnvironmentFile == "" && hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		binding.EnvironmentFile = suggestions.EnvironmentFile
	}
	if binding.EnvironmentFile != "" && binding.EnvironmentFileMode == "" {
		binding.EnvironmentFileMode = "0600"
	}
	runtime := project.Manifest.OPS.Deployment.Runtime
	if runtime.Kind == "systemd" {
		binding.Service = effectiveRuntimeServiceName(runtime, binding.Service)
		if binding.Service == "" {
			binding.Service = suggestions.Service
		}
	}
	if binding.HealthBaseURL == "" {
		binding.HealthBaseURL = suggestions.HealthBaseURL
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
		backupRootDefault := defaultRemotePostgresBackupRootForTarget(profile.SSH.User, "", binding.Root)
		fields = append(fields,
			targetSetupStatusField{label: "Remote backup root", value: binding.BackupRoot, required: true, defaultValue: backupRootDefault, example: "/home/<ssh-user>/backups/postgres"},
			targetSetupStatusField{label: "Local PostgreSQL backup download directory", value: binding.LocalBackupDirectory, required: true, defaultValue: defaultLocalBackupDirectory(profilesPath)},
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
			targetSetupStatusField{label: "Environment file", value: binding.EnvironmentFile, required: needsEnvironmentFile, defaultValue: resolveTargetPathDefault(deployment.EnvironmentFileTemplate, DefaultVPSEnvironmentFileTemplate, profile.SSH.User, project.Manifest.Project.Name), example: "/home/<ssh-user>/apps/<application>/shared/.env"},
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

type targetProfileStatus struct {
	status   string
	message  string
	defaults []string
}

func targetProfileStatusForProject(project ProjectContext, profileName string, profile VPSProfile, profilesPath string) targetProfileStatus {
	targetName := project.Manifest.Project.Name
	binding, bindingExists := profile.Projects[targetName]
	fields := targetSetupChecklistFields(project, profile, binding, profilesPath)
	missing := make([]string, 0)
	defaults := make([]string, 0)
	for _, field := range fields {
		value := strings.TrimSpace(field.value)
		if field.required && value == "" {
			missingLabel := field.label
			if field.defaultValue != "" {
				missingLabel += " (suggested: " + field.defaultValue + ")"
			}
			missing = append(missing, missingLabel)
		}
		if value != "" && field.defaultValue != "" && value == field.defaultValue {
			defaults = append(defaults, field.label+" "+value)
		}
	}
	if !bindingExists {
		missing = append(missing, "project-specific target paths (not configured)")
	}
	if len(missing) > 0 {
		return targetProfileStatus{
			status:   "REQUIRED MISSING",
			message:  "Missing: " + strings.Join(missing, "; ") + ". Select to configure.",
			defaults: defaults,
		}
	}

	validatedProfile := profile
	validatedProfile.Projects = map[string]VPSProjectTarget{targetName: binding}
	validationConfig := TargetProfilesFile{
		Version:  TargetProfilesVersion,
		Profiles: map[string]VPSProfile{profileName: validatedProfile},
	}
	if err := ValidateTargetProfiles(validationConfig); err != nil {
		fieldLabel := targetProfileInvalidFieldLabel(err.Error())
		return targetProfileStatus{
			status:   "INVALID",
			message:  fmt.Sprintf("%s is invalid or unsafe: %v. Select to repair.", fieldLabel, err),
			defaults: defaults,
		}
	}
	return targetProfileStatus{status: "READY", message: "All required settings are valid.", defaults: defaults}
}

func targetProfileInvalidFieldLabel(validationMessage string) string {
	message := strings.ToLower(validationMessage)
	switch {
	case strings.Contains(message, "backup_root"):
		return "Remote backup root"
	case strings.Contains(message, "public_root"):
		return "External public root"
	case strings.Contains(message, "environment_file_mode"):
		return "Environment file mode"
	case strings.Contains(message, "environment_file_group"):
		return "Environment file group"
	case strings.Contains(message, "environment_file"):
		return "Environment file"
	case strings.Contains(message, "release root"):
		return "Remote release root"
	case strings.Contains(message, "health_base_url"):
		return "Health-check base URL"
	case strings.Contains(message, "service"):
		return "Systemd service"
	case strings.Contains(message, "ssh") || strings.Contains(message, "host") || strings.Contains(message, "user"):
		return "SSH target"
	case strings.Contains(message, "redis"):
		return "Redis target"
	case strings.Contains(message, "openobserve"):
		return "OpenObserve target"
	default:
		return "Target settings"
	}
}

func showTargetSetupChecklist(ui SetupUI, fields []targetSetupStatusField) {
	ui.Info("Private VPS target profile status:")
	for _, field := range fields {
		status := targetSetupFieldStatus(field)
		label := field.label
		displayValue := strings.TrimSpace(field.value)
		switch {
		case displayValue != "":
			label += ": " + displayValue
		case status == "DEFAULT" && field.defaultValue != "" && !field.hideDefaultValue:
			label += " — suggested: " + field.defaultValue
		case field.example != "":
			label += " (example: " + field.example + ")"
		}
		if printer, ok := ui.(interface{ fieldStatus(status, label string) }); ok {
			printer.fieldStatus(status, label)
			continue
		}
		message := fmt.Sprintf("[%s] %s", status, label)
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

func defaultLocalBackupDirectory(profilesPath string) string {
	return filepath.Join(filepath.Dir(profilesPath), "backups")
}

func defaultRemotePostgresBackupRootForTarget(sshUser, homeDir, releaseRoot string) string {
	baseHome := ""
	if homeDir != "" && validateRemoteAbsolutePath(homeDir) == nil {
		baseHome = path.Clean(homeDir)
	} else if user := strings.TrimSpace(sshUser); user != "" && !strings.ContainsAny(user, "/\\\x00\n\r") {
		baseHome = path.Join("/home", user)
	}
	if baseHome == "" {
		return defaultRemotePostgresBackupRoot(releaseRoot)
	}
	candidate := path.Join(baseHome, "backups", "postgres")
	if validateBackupRootPath(candidate, releaseRoot, "", "") != nil {
		return ""
	}
	return candidate
}

func defaultRemotePostgresBackupRoot(releaseRoot string) string {
	if !path.IsAbs(releaseRoot) || validateRemoteAbsolutePath(releaseRoot) != nil {
		return ""
	}
	if owner := pathHomeUser(releaseRoot); owner != "" {
		candidate := path.Join("/home", owner, "backups", "postgres")
		if validateBackupRootPath(candidate, releaseRoot, "", "") == nil {
			return candidate
		}
	}
	return ""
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
		return errTargetSetupCancelled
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
