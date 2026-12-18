package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"strings"
)

// VPSAdapterClient runs the shared built-in VPS adapter in-process. It removes
// the need to install one nexssp-adapter executable per project.
type VPSAdapterClient struct {
	ProfilesPath                     string
	NewProjectSecretStore            SecretStoreFactory
	NewProjectSecretStoreWithProfile func(ProjectContext, string) (SecretStore, error)
	NewTargetSecretStore             func(string) (SecretStore, error)
	GitHubReleaseSource              GitHubReleaseRemote
	Driver                           *VPSReleaseDriver
}

// Call routes a request through the same bounded protocol and readiness gates
// used by external adapters, but binds the built-in adapter directly.
func (client VPSAdapterClient) Call(ctx context.Context, request AdapterRequest) (AdapterResponse, error) {
	if request.Project.Manifest.OPS.Adapter != "vps" {
		return AdapterResponse{}, fmt.Errorf("built-in VPS adapter requires ops.adapter: vps")
	}
	if err := validateAdapterRequest(request); err != nil {
		return AdapterResponse{}, err
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return AdapterResponse{}, fmt.Errorf("encode adapter request")
	}
	defer clear(payload)
	if len(payload) > maxAdapterRequestSize {
		return AdapterResponse{}, fmt.Errorf("adapter request exceeds the size limit")
	}
	var output bytes.Buffer
	adapter := SharedVPSAdapter{
		ProfilesPath:         client.ProfilesPath,
		NewTargetSecretStore: client.NewTargetSecretStore,
		Driver:               client.Driver,
	}
	storeFactory := client.NewProjectSecretStore
	if client.NewProjectSecretStoreWithProfile != nil {
		profileFactory := client.NewProjectSecretStoreWithProfile
		storeFactory = func(project ProjectContext) (SecretStore, error) {
			return profileFactory(project, client.selectedProfileName(project))
		}
	}
	if storeFactory == nil {
		storeFactory = func(project ProjectContext) (SecretStore, error) {
			return NewProfiledNativeSecretStore(project, client.selectedProfileName(project))
		}
	}
	if err := ServeAdapter(ctx, adapter, storeFactory, bytes.NewReader(payload), &output); err != nil {
		return AdapterResponse{}, err
	}
	response, err := decodeAdapterResponse(output.Bytes())
	if err != nil {
		return AdapterResponse{}, err
	}
	if response.Version != AdapterProtocolVersion {
		return AdapterResponse{}, fmt.Errorf("built-in VPS adapter returned an unsupported protocol version")
	}
	if response.ErrorCode != "" {
		return AdapterResponse{}, AdapterError{Code: response.ErrorCode}
	}
	if request.Action == AdapterReadiness {
		if err := ValidateChecks(request.Project.Manifest, response.Checks); err != nil {
			return AdapterResponse{}, fmt.Errorf("built-in VPS adapter returned invalid readiness data: %w", err)
		}
	} else if len(response.Checks) != 0 {
		return AdapterResponse{}, fmt.Errorf("built-in VPS adapter returned unexpected readiness data")
	}
	return response, nil
}

func (client VPSAdapterClient) selectedProfileName(project ProjectContext) string {
	path := client.ProfilesPath
	if path == "" {
		path, _ = DefaultTargetProfilesPath()
	}
	if path != "" {
		if config, err := LoadTargetProfiles(path); err == nil {
			return selectedTargetProfileName(project, config)
		}
	}
	if project.Manifest.OPS.Deployment != nil {
		return project.Manifest.OPS.Deployment.Profile
	}
	return ""
}

func (client VPSAdapterClient) reconcileManifestRoot(project ProjectContext, ui SetupUI) (bool, error) {
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil || deployment.RootTemplate == "" {
		return true, nil
	}

	profilesPath := client.ProfilesPath
	if strings.TrimSpace(profilesPath) == "" {
		var err error
		profilesPath, err = DefaultTargetProfilesPath()
		if err != nil {
			return false, fmt.Errorf("resolve private target profile path: %w", err)
		}
	}
	config, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		return false, err
	}
	profileName := selectedTargetProfileName(project, config)
	profile, ok := config.Profiles[profileName]
	if !ok {
		return false, fmt.Errorf("selected VPS target profile is not configured")
	}
	profile.profileName = profileName
	binding, ok := profile.Projects[project.Manifest.Project.Name]
	if !ok {
		return false, fmt.Errorf("project binding is not configured in the selected VPS target profile")
	}
	manifestRoot, err := resolveRemoteRootTemplate(deployment.RootTemplate, profile.SSH.User, project.Manifest.Project.Name)
	if err != nil {
		return false, fmt.Errorf("resolve explicit manifest release root: %w", err)
	}
	if binding.Root == manifestRoot {
		return true, nil
	}
	if ui == nil || !ui.Interactive() {
		return false, fmt.Errorf("saved target release root %q differs from explicit manifest root %q; interactive confirmation is required to reconcile before upload", binding.Root, manifestRoot)
	}
	previousTargetSHA256, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		return false, fmt.Errorf("fingerprint the saved target before root reconciliation: %w", err)
	}
	confirmed, err := ui.Confirm(fmt.Sprintf(
		"The saved target profile %q uses release root %q, but the manifest explicitly declares %q. Update the saved local target profile to the manifest root before upload? Local release plans bound exactly to the current profile and old root will be reconciled too. No remote files have been uploaded yet.",
		profileName, binding.Root, manifestRoot,
	))
	if err != nil {
		return false, fmt.Errorf("read manifest release-root reconciliation confirmation: %w", err)
	}
	if !confirmed {
		ui.Info("Deployment cancelled; the saved target release root was not changed.")
		return false, nil
	}

	latestConfig, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		return false, fmt.Errorf("reload target profile before root reconciliation: %w", err)
	}
	if selectedTargetProfileName(project, latestConfig) != profileName {
		return false, fmt.Errorf("selected target profile changed during root reconciliation; no upload was started")
	}
	latestProfile, ok := latestConfig.Profiles[profileName]
	if !ok || sshTargetConfigChanged(profile.SSH, latestProfile.SSH) {
		return false, fmt.Errorf("selected target profile changed during root reconciliation; no upload was started")
	}
	latestProfile.profileName = profileName
	latestBinding, ok := latestProfile.Projects[project.Manifest.Project.Name]
	if !ok {
		return false, fmt.Errorf("project binding changed during root reconciliation; no upload was started")
	}
	alreadyReconciled := latestBinding.Root == manifestRoot
	if !alreadyReconciled && latestBinding.Root != binding.Root {
		return false, fmt.Errorf("saved target release root changed during reconciliation; no upload was started")
	}
	previousBinding := latestBinding
	previousBinding.Root = binding.Root
	latestPreviousTargetSHA256, err := releaseTargetFingerprint(project, latestProfile, previousBinding)
	if err != nil || latestPreviousTargetSHA256 != previousTargetSHA256 {
		return false, fmt.Errorf("selected target changed during root reconciliation; no upload was started")
	}
	currentBinding := latestBinding
	currentBinding.Root = manifestRoot
	currentTargetSHA256, err := releaseTargetFingerprint(project, latestProfile, currentBinding)
	if err != nil {
		return false, fmt.Errorf("fingerprint the reconciled target root: %w", err)
	}
	migratedPlans, err := reconcileReleasePlanRootFingerprint(project, previousTargetSHA256, currentTargetSHA256)
	if err != nil {
		return false, err
	}
	if !alreadyReconciled {
		latestProfile.Projects[project.Manifest.Project.Name] = currentBinding
		latestConfig.Profiles[profileName] = latestProfile
		if err := SaveTargetProfiles(profilesPath, latestConfig); err != nil {
			return false, fmt.Errorf("save reconciled target release root: %w", err)
		}
	}
	if migratedPlans > 0 {
		ui.Info(fmt.Sprintf("Reconciled %d local release plan(s) to the confirmed profile root.", migratedPlans))
	}
	ui.Success(fmt.Sprintf("Updated saved target profile %q release root to %q.", profileName, manifestRoot))
	return true, nil
}

func (client VPSAdapterClient) projectSecretStore(project ProjectContext) (SecretStore, error) {
	return client.projectSecretStoreForProfile(project, client.selectedProfileName(project))
}

func (client VPSAdapterClient) projectSecretStoreForProfile(project ProjectContext, profileName string) (SecretStore, error) {
	if client.NewProjectSecretStoreWithProfile != nil {
		return client.NewProjectSecretStoreWithProfile(project, profileName)
	}
	if client.NewProjectSecretStore != nil {
		return client.NewProjectSecretStore(project)
	}
	return NewProfiledNativeSecretStore(project, profileName)
}

func (client VPSAdapterClient) sharedAdapter() SharedVPSAdapter {
	return SharedVPSAdapter{
		ProfilesPath:         client.ProfilesPath,
		NewTargetSecretStore: client.NewTargetSecretStore,
		Driver:               client.Driver,
	}
}

// ResolveProjectMenuActionTarget returns the selected target's non-secret SSH
// routing and project paths for a declared action provider.
func (client VPSAdapterClient) ResolveProjectMenuActionTarget(project ProjectContext) (*ProjectMenuActionTarget, error) {
	config, profile, binding, err := client.sharedAdapter().target(project)
	if err != nil {
		return nil, err
	}
	return &ProjectMenuActionTarget{
		Profile: selectedTargetProfileName(project, config),
		SSH:     profile.SSH,
		Project: binding,
	}, nil
}

// BuildRelease creates an artifact locally and does not read or contact a VPS target.
func (client VPSAdapterClient) BuildRelease(ctx context.Context, project ProjectContext) (string, error) {
	var secrets SecretStore
	if len(project.Manifest.OPS.Deployment.BuildEnvironment) > 0 {
		var err error
		secrets, err = client.projectSecretStore(project)
		if err != nil {
			return "", err
		}
	}
	adapter := client.sharedAdapter()
	values, err := adapter.buildEnvironmentValues(ctx, project, secrets)
	if err != nil {
		return "", err
	}
	return adapter.releaseDriver().Build(ctx, project, values)
}

// UploadRelease stages a previously built artifact on the selected private target.
func (client VPSAdapterClient) UploadRelease(ctx context.Context, project ProjectContext, releaseID string) error {
	return client.uploadRelease(ctx, project, releaseID, nil)
}

func (client VPSAdapterClient) resolveReleaseTarget(project ProjectContext) (releaseTargetSnapshot, error) {
	_, profile, binding, err := client.sharedAdapter().target(project)
	if err != nil {
		return releaseTargetSnapshot{}, err
	}
	fingerprint, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		return releaseTargetSnapshot{}, err
	}
	return releaseTargetSnapshot{
		profile:     profile,
		binding:     binding,
		fingerprint: fingerprint,
		display:     releaseTargetDisplay(project, profile, binding),
	}, nil
}

func (client VPSAdapterClient) uploadReleaseToTarget(ctx context.Context, project ProjectContext, releaseID string, target releaseTargetSnapshot) error {
	if err := target.validate(project); err != nil {
		return err
	}
	return client.sharedAdapter().releaseDriver().uploadToTarget(ctx, project, target.profile, target.binding, releaseID, target.fingerprint)
}

func (client VPSAdapterClient) uploadReleaseWithTargetRebind(ctx context.Context, project ProjectContext, releaseID string, mismatch *releasePlanTargetMismatchError) error {
	return client.uploadRelease(ctx, project, releaseID, mismatch)
}

func (client VPSAdapterClient) uploadReleaseWithTargetRebindOnTarget(ctx context.Context, project ProjectContext, releaseID string, mismatch *releasePlanTargetMismatchError, target releaseTargetSnapshot) error {
	if err := target.validate(project); err != nil {
		return err
	}
	if mismatch == nil || mismatch.currentTargetSHA256 != target.fingerprint {
		return fmt.Errorf("confirmed target no longer matches the saved target difference; no upload was started")
	}
	return client.sharedAdapter().releaseDriver().uploadWithTargetRebind(ctx, project, target.profile, target.binding, releaseID, mismatch)
}

func (client VPSAdapterClient) uploadRelease(ctx context.Context, project ProjectContext, releaseID string, mismatch *releasePlanTargetMismatchError) error {
	_, profile, binding, err := client.sharedAdapter().target(project)
	if err != nil {
		return err
	}
	driver := client.sharedAdapter().releaseDriver()
	if mismatch != nil {
		return driver.uploadWithTargetRebind(ctx, project, profile, binding, releaseID, mismatch)
	}
	return driver.Upload(ctx, project, profile, binding, releaseID)
}

// ActivateRelease activates one named, verified upload without rebuilding it.
func (client VPSAdapterClient) ActivateRelease(ctx context.Context, project ProjectContext, releaseID string) error {
	adapter, profile, binding, values, err := client.activationRuntimeValues(ctx, project)
	if err != nil {
		return err
	}
	return adapter.releaseDriver().Activate(ctx, project, profile, binding, values, releaseID)
}

// PreflightActivation checks required runtime settings without contacting or changing the target.
func (client VPSAdapterClient) PreflightActivation(ctx context.Context, project ProjectContext) error {
	_, _, _, values, err := client.activationRuntimeValues(ctx, project)
	clear(values)
	return err
}

func (client VPSAdapterClient) preflightActivationOnTarget(ctx context.Context, project ProjectContext, target releaseTargetSnapshot) error {
	if err := target.validate(project); err != nil {
		return err
	}
	_, _, _, values, err := client.activationRuntimeValuesForTarget(ctx, project, target.profile, target.binding)
	clear(values)
	return err
}

func (client VPSAdapterClient) activateReleaseOnTarget(ctx context.Context, project ProjectContext, releaseID string, target releaseTargetSnapshot) error {
	if err := target.validate(project); err != nil {
		return err
	}
	adapter, profile, binding, values, err := client.activationRuntimeValuesForTarget(ctx, project, target.profile, target.binding)
	if err != nil {
		return err
	}
	defer clear(values)
	return adapter.releaseDriver().Activate(ctx, project, profile, binding, values, releaseID)
}

func (client VPSAdapterClient) activationRuntimeValues(ctx context.Context, project ProjectContext) (SharedVPSAdapter, VPSProfile, VPSProjectTarget, map[string]string, error) {
	adapter := client.sharedAdapter()
	_, profile, binding, err := adapter.target(project)
	if err != nil {
		return SharedVPSAdapter{}, VPSProfile{}, VPSProjectTarget{}, nil, err
	}
	return client.activationRuntimeValuesForTarget(ctx, project, profile, binding)
}

func (client VPSAdapterClient) activationRuntimeValuesForTarget(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget) (SharedVPSAdapter, VPSProfile, VPSProjectTarget, map[string]string, error) {
	profileName := profile.profileName
	if profileName == "" {
		profileName = client.selectedProfileName(project)
	}
	secrets, err := client.projectSecretStoreForProfile(project, profileName)
	if err != nil {
		return SharedVPSAdapter{}, VPSProfile{}, VPSProjectTarget{}, nil, err
	}
	adapter := client.sharedAdapter()
	values, err := adapter.runtimeValues(ctx, project, secrets, profile, profileName)
	if err != nil {
		return SharedVPSAdapter{}, VPSProfile{}, VPSProjectTarget{}, nil, err
	}
	return adapter, profile, binding, values, nil
}

// SharedVPSAdapter implements common setup and lifecycle operations for
// project manifests that declare ops.adapter: vps.
type SharedVPSAdapter struct {
	ProfilesPath         string
	NewTargetSecretStore func(string) (SecretStore, error)
	Driver               *VPSReleaseDriver
}

func (adapter SharedVPSAdapter) ID() string { return "vps" }

func (adapter SharedVPSAdapter) Configure(ctx context.Context, project ProjectContext, values SetupValues, projectSecrets SecretStore) error {
	config, profile, _, err := adapter.target(project)
	if err != nil {
		return err
	}
	profileName := selectedTargetProfileName(project, config)
	targetSecrets, err := adapter.targetSecretStore(profileName)
	if err != nil && (project.Manifest.OPS.Deployment.RedisACL != nil || project.Manifest.OPS.Deployment.Observability.AuthSecretSetting != "" || profile.OpenObserve != nil && profile.OpenObserve.AuthSecretRef != "") {
		return err
	}
	changes := make([]secretChange, 0, len(values)+1)
	preserveRedisPassword := false
	redisPasswordChange := -1
	rollback := func() {
		for index := len(changes) - 1; index >= 0; index-- {
			if preserveRedisPassword && index == redisPasswordChange {
				continue
			}
			change := changes[index]
			if change.found {
				_ = change.store.Set(context.Background(), change.key, change.value)
			} else {
				_ = change.store.Delete(context.Background(), change.key)
			}
		}
	}
	set := func(store SecretStore, key, value string) error {
		old, found, err := store.Get(ctx, key)
		if err != nil {
			return err
		}
		changes = append(changes, secretChange{store: store, key: key, value: old, found: found})
		return store.Set(ctx, key, value)
	}
	clear := func(store SecretStore, key string) error {
		old, found, err := store.Get(ctx, key)
		if err != nil {
			return err
		}
		changes = append(changes, secretChange{store: store, key: key, value: old, found: found})
		return store.Delete(ctx, key)
	}
	for _, setting := range project.Manifest.OPS.Setup.Settings {
		input := values[setting.ID]
		if input.Action == "" || input.Action == SetupKeep {
			continue
		}
		store := projectSecrets
		if isTargetSecretSettingForProfile(project.Manifest, profile, setting.ID) {
			if targetSecrets == nil {
				rollback()
				return fmt.Errorf("target secret store unavailable")
			}
			store = targetSecrets
		}
		switch input.Action {
		case SetupSet:
			if err := set(store, setting.ID, input.Value); err != nil {
				rollback()
				return AdapterError{Code: "apply_partial"}
			}
		case SetupClear:
			if err := clear(store, setting.ID); err != nil {
				rollback()
				return AdapterError{Code: "apply_partial"}
			}
		}
	}
	if redis := project.Manifest.OPS.Deployment.RedisACL; redis != nil {
		if profile.Redis == nil {
			rollback()
			return fmt.Errorf("target profile is missing Redis provisioning configuration")
		}
		if redis.RequireTLS && !profile.Redis.TLS {
			rollback()
			return fmt.Errorf("this project requires Redis TLS in the private target profile")
		}
		if targetSecrets == nil {
			rollback()
			return fmt.Errorf("target secret store is unavailable")
		}
		password, found, err := projectSecrets.Get(ctx, redis.PasswordKey)
		if err != nil {
			rollback()
			return AdapterError{Code: "apply_partial"}
		}
		generatedPassword := !found
		if generatedPassword {
			password, err = newProjectPassword()
			if err != nil {
				rollback()
				return fmt.Errorf("generate project Redis credential")
			}
			if err := set(projectSecrets, redis.PasswordKey, password); err != nil {
				rollback()
				return AdapterError{Code: "apply_partial"}
			}
			redisPasswordChange = len(changes) - 1
		}
		adminPassword, found, err := targetSecrets.Get(ctx, redis.AdminSecretSetting)
		if err != nil || !found {
			rollback()
			return fmt.Errorf("Redis administrator secret is not configured in the target secret store")
		}
		driver := adapter.releaseDriver()
		preserveRedisPassword = generatedPassword
		if err := driver.provisionRedisACL(ctx, profile, *redis, adminPassword, password); err != nil {
			rollback()
			if generatedPassword {
				return AdapterError{Code: "redis_acl_partial"}
			}
			return AdapterError{Code: "apply_partial"}
		}
	}
	if err := ctx.Err(); err != nil {
		rollback()
		return err
	}
	return nil
}

func (adapter SharedVPSAdapter) Readiness(ctx context.Context, project ProjectContext, projectSecrets SecretStore) ([]Check, error) {
	checks := make([]Check, 0, len(project.Manifest.OPS.Setup.Settings)+4)
	config, profile, binding, profileErr := adapter.target(project)
	profileStatus := CheckReady
	profileMessage := "target profile and project binding are configured"
	if profileErr != nil {
		profileStatus = CheckMissing
		profileMessage = "configure the private target profile and its project binding"
	}
	checks = append(checks, Check{ID: "vps_target", Status: profileStatus, Message: profileMessage, Required: true})

	var targetSecrets SecretStore
	if profileErr == nil {
		targetSecrets, _ = adapter.targetSecretStore(selectedTargetProfileName(project, config))
	}
	setupSettings := project.Manifest.OPS.Setup.Settings
	if profileErr == nil {
		var err error
		setupSettings, err = resolveRemoteSettingDefaults(setupSettings, binding.Root)
		if err != nil {
			return nil, err
		}
	}
	settings := settingsByID(setupSettings)
	for _, setting := range setupSettings {
		store := projectSecrets
		if isTargetSecretSettingForProfile(project.Manifest, profile, setting.ID) {
			store = targetSecrets
		}
		required, requirementErr := settingRequiredFromStore(ctx, projectSecrets, setting, settings)
		check := Check{ID: setting.ID, Required: required}
		value, found, valueErr := readSettingValue(ctx, store, setting)
		switch {
		case requirementErr != nil:
			check.Status = CheckInvalid
			check.Required = true
			check.Message = "requiredness setting could not be read"
		case valueErr != nil:
			check.Status = CheckInvalid
			check.Message = "settings storage could not be read"
		case !found:
			check.Status = CheckMissing
			check.Message = "value is not configured"
		case ValidateValue(setting, value) != nil:
			check.Status = CheckInvalid
			check.Message = "configured value does not match the declared type"
		default:
			check.Status = CheckReady
			check.Message = "configured"
		}
		checks = append(checks, check)
	}

	deployment := project.Manifest.OPS.Deployment
	if deployment == nil {
		return checks, nil
	}
	if len(deployment.Build) > 0 {
		buildStatus := CheckReady
		for _, command := range deployment.Build {
			if _, err := exec.LookPath(command.Run[0]); err != nil {
				buildStatus = CheckMissing
				break
			}
		}
		message := "build tools are available"
		if buildStatus != CheckReady {
			message = "install the declared local build command"
		}
		checks = append(checks, Check{ID: "build_tools", Status: buildStatus, Message: message, Required: true})
	}
	if profileErr == nil && deployment.Runtime.Kind == "systemd" && strings.TrimSpace(effectiveRuntimeServiceName(deployment.Runtime, binding.Service)) == "" {
		checks = append(checks, Check{ID: "runtime_service", Status: CheckMissing, Message: "declare runtime.service_name or configure the project service binding in the private target profile", Required: true})
	}
	if profileErr == nil && deployment.Runtime.PublicDirectory != "" && binding.PublicRoot == "" {
		checks = append(checks, Check{ID: "public_root", Status: CheckMissing, Message: "configure the external public-root path in the private target profile", Required: true})
	}
	needsEnvironmentFile := len(deployment.Environment) > 0 || len(deployment.EnvironmentValues) > 0 || deployment.RedisACL != nil || deployment.Runtime.EnvironmentFileLink != ""
	if profileErr == nil && profile.OpenObserve != nil && profile.OpenObserve.Endpoint != "" {
		needsEnvironmentFile = true
	}
	if profileErr == nil && needsEnvironmentFile && binding.EnvironmentFile == "" {
		message := "run `nexssops target` and set Environment file in the private target profile"
		if suggestedPath := resolveTargetPathDefault(deployment.EnvironmentFileTemplate, DefaultVPSEnvironmentFileTemplate, profile.SSH.User, project.Manifest.Project.Name); suggestedPath != "" {
			message += fmt.Sprintf(" (suggested: %s, mode 0600)", suggestedPath)
		}
		message += "; `nexssops setup` is for project settings"
		checks = append(checks, Check{ID: "runtime_environment", Status: CheckMissing, Message: message, Required: true})
	}
	if profileErr == nil && deployment.PostgresBackup != nil && binding.BackupRoot == "" {
		message := "run `nexssops target` and set Remote backup root (example: /home/<ssh-user>/backups/postgres) for PostgreSQL snapshots. Code release ZIPs contain code, not database data. Required only while `ops.deployment.postgres_backup` is declared; remove that stanza to opt out"
		checks = append(checks, Check{ID: "backup_root", Status: CheckMissing, Message: message, Required: true})
	}
	if profileErr == nil && binding.HealthBaseURL == "" {
		checks = append(checks, Check{ID: "runtime_health", Status: CheckMissing, Message: "configure the health-check base URL in the private target profile", Required: true})
	}
	if deployment.RedisACL != nil {
		status, message := CheckMissing, "Redis ACL has not been provisioned for this project"
		if profileErr == nil && profile.Redis != nil {
			if deployment.RedisACL.RequireTLS && !profile.Redis.TLS {
				status, message = CheckInvalid, "this project requires Redis TLS in the private target profile"
			} else if _, found, err := projectSecrets.Get(ctx, deployment.RedisACL.PasswordKey); err == nil && found {
				status, message = CheckReady, "project-specific Redis ACL credential is present"
			}
		}
		checks = append(checks, Check{ID: "redis_acl", Status: status, Message: message, Required: true})
	}
	if deployment.Observability.Provider == "openobserve" {
		status, message := CheckWarning, "OpenObserve endpoint or auth is not configured; telemetry export remains best-effort"
		if profileErr == nil && profile.OpenObserve != nil {
			openObserve := profile.OpenObserve
			endpoint := openObserve.Endpoint
			secretID := openObserveSecretSetting(project.Manifest, profile)
			secretReady := secretID == ""
			if secretID != "" && targetSecrets != nil {
				_, secretReady, _ = targetSecrets.Get(ctx, secretID)
			}
			if secretID != "" && !hasSecretSetting(project.Manifest, secretID) {
				secretReady = false
				message = "OpenObserve auth reference must name a declared secret setup setting; telemetry export remains best-effort"
			}
			if endpoint != "" && secretReady {
				status, message = CheckReady, "shared OpenObserve endpoint and auth reference are configured; reachability is not assumed"
			}
		}
		checks = append(checks, Check{ID: "openobserve", Status: status, Message: message, Required: false})
	}
	return checks, nil
}

func (adapter SharedVPSAdapter) Deploy(ctx context.Context, project ProjectContext, projectSecrets SecretStore) error {
	config, profile, binding, err := adapter.target(project)
	if err != nil {
		return err
	}
	profileName := selectedTargetProfileName(project, config)
	values, err := adapter.runtimeValues(ctx, project, projectSecrets, profile, profileName)
	if err != nil {
		return err
	}
	buildValues, err := adapter.buildEnvironmentValues(ctx, project, projectSecrets)
	if err != nil {
		return err
	}
	driver := adapter.releaseDriver()
	releaseID, err := driver.Build(ctx, project, buildValues)
	if err != nil {
		return err
	}
	if err := driver.Upload(ctx, project, profile, binding, releaseID); err != nil {
		return err
	}
	return driver.Activate(ctx, project, profile, binding, values, releaseID)
}

func (adapter SharedVPSAdapter) buildEnvironmentValues(ctx context.Context, project ProjectContext, projectSecrets SecretStore) (map[string]string, error) {
	deployment := project.Manifest.OPS.Deployment
	values := cloneStringMap(deployment.BuildEnvironmentValues)
	settings := settingsByID(project.Manifest.OPS.Setup.Settings)
	for _, binding := range deployment.BuildEnvironment {
		setting := settings[binding.Setting]
		required, err := settingRequiredFromStore(ctx, projectSecrets, setting, settings)
		if err != nil {
			return nil, fmt.Errorf("build setting %q requiredness could not be read", binding.Setting)
		}
		if setting.RequiredWhen != nil && !required {
			continue
		}
		value, found, err := readSettingValue(ctx, projectSecrets, setting)
		if err != nil {
			return nil, fmt.Errorf("build setting %q could not be read", binding.Setting)
		}
		if !found {
			if required {
				return nil, fmt.Errorf("required build setting %q is unavailable", binding.Setting)
			}
			continue
		}
		values[binding.Name] = value
	}
	return values, nil
}

func (adapter SharedVPSAdapter) Backup(ctx context.Context, project ProjectContext, projectSecrets SecretStore) error {
	config, profile, binding, err := adapter.target(project)
	if err != nil {
		return err
	}
	profileName := selectedTargetProfileName(project, config)
	values, err := adapter.runtimeValues(ctx, project, projectSecrets, profile, profileName)
	if err != nil {
		return err
	}
	return adapter.releaseDriver().Backup(ctx, project, profile, binding, values)
}

func (adapter SharedVPSAdapter) Rollback(ctx context.Context, project ProjectContext, projectSecrets SecretStore) error {
	config, profile, binding, err := adapter.target(project)
	if err != nil {
		return err
	}
	profileName := selectedTargetProfileName(project, config)
	values, err := adapter.runtimeValues(ctx, project, projectSecrets, profile, profileName)
	if err != nil {
		return err
	}
	return adapter.releaseDriver().Rollback(ctx, project, profile, binding, values)
}

// UpdateEnvironment writes only the external runtime environment file, restarts
// the configured runtime, and verifies health. It does not build or switch code.
func (adapter SharedVPSAdapter) UpdateEnvironment(ctx context.Context, project ProjectContext, projectSecrets SecretStore) error {
	config, profile, binding, err := adapter.target(project)
	if err != nil {
		return err
	}
	profileName := selectedTargetProfileName(project, config)
	values, err := adapter.runtimeValues(ctx, project, projectSecrets, profile, profileName)
	if err != nil {
		return err
	}
	return adapter.releaseDriver().UpdateEnvironment(ctx, project, profile, binding, values)
}

// UndoEnvironment restores the one-step environment snapshot and leaves the
// active code release unchanged.
func (adapter SharedVPSAdapter) UndoEnvironment(ctx context.Context, project ProjectContext, _ SecretStore) error {
	_, profile, binding, err := adapter.target(project)
	if err != nil {
		return err
	}
	return adapter.releaseDriver().UndoEnvironment(ctx, project, profile, binding)
}

func (adapter SharedVPSAdapter) target(project ProjectContext) (TargetProfilesFile, VPSProfile, VPSProjectTarget, error) {
	config, err := LoadTargetProfiles(adapter.ProfilesPath)
	if err != nil {
		return TargetProfilesFile{}, VPSProfile{}, VPSProjectTarget{}, err
	}
	profileName := selectedTargetProfileName(project, config)
	profile, ok := config.Profiles[profileName]
	if !ok {
		return TargetProfilesFile{}, VPSProfile{}, VPSProjectTarget{}, fmt.Errorf("selected VPS target profile is not configured")
	}
	profile.profileName = profileName
	binding, ok := profile.Projects[project.Manifest.Project.Name]
	if !ok {
		return TargetProfilesFile{}, VPSProfile{}, VPSProjectTarget{}, fmt.Errorf("project binding is not configured in the selected VPS target profile")
	}
	return config, profile, binding, nil
}

func selectedTargetProfileName(project ProjectContext, config TargetProfilesFile) string {
	if selected := config.ActiveProfiles[project.Manifest.Project.Name]; selected != "" {
		return selected
	}
	return project.Manifest.OPS.Deployment.Profile
}

func (adapter SharedVPSAdapter) targetSecretStore(profile string) (SecretStore, error) {
	factory := adapter.NewTargetSecretStore
	if factory == nil {
		factory = NewTargetSecretStore
	}
	return factory(profile)
}

func (adapter SharedVPSAdapter) releaseDriver() *VPSReleaseDriver {
	if adapter.Driver != nil {
		return adapter.Driver
	}
	return newDefaultVPSReleaseDriver()
}

func isTargetSecretSetting(manifest Manifest, id string) bool {
	deployment := manifest.OPS.Deployment
	if deployment == nil {
		return false
	}
	if deployment.Observability.AuthSecretSetting == id && id != "" {
		return true
	}
	return deployment.RedisACL != nil && deployment.RedisACL.AdminSecretSetting == id
}

func isTargetSecretSettingForProfile(manifest Manifest, profile VPSProfile, id string) bool {
	if isTargetSecretSetting(manifest, id) {
		return true
	}
	return id != "" && profile.OpenObserve != nil && profile.OpenObserve.AuthSecretRef == id
}

func openObserveSecretSetting(manifest Manifest, profile VPSProfile) string {
	if profile.OpenObserve != nil && profile.OpenObserve.AuthSecretRef != "" {
		return profile.OpenObserve.AuthSecretRef
	}
	if manifest.OPS.Deployment != nil {
		return manifest.OPS.Deployment.Observability.AuthSecretSetting
	}
	return ""
}

func hasSecretSetting(manifest Manifest, id string) bool {
	for _, setting := range manifest.OPS.Setup.Settings {
		if setting.ID == id && setting.Secret {
			return true
		}
	}
	return false
}

func (adapter SharedVPSAdapter) runtimeValues(ctx context.Context, project ProjectContext, projectSecrets SecretStore, profile VPSProfile, profileName string) (map[string]string, error) {
	values := make(map[string]string, len(project.Manifest.OPS.Deployment.Environment)+len(project.Manifest.OPS.Deployment.EnvironmentValues)+4)
	for name, value := range project.Manifest.OPS.Deployment.EnvironmentValues {
		values[name] = value
	}
	target := profile.Projects[project.Manifest.Project.Name]
	setupSettings, err := resolveRemoteSettingDefaults(project.Manifest.OPS.Setup.Settings, target.Root)
	if err != nil {
		return nil, err
	}
	settings := settingsByID(setupSettings)
	for _, binding := range project.Manifest.OPS.Deployment.Environment {
		if isSetupOnlySecretSetting(project.Manifest, binding.Setting) || (binding.Setting != "" && binding.Setting == openObserveSecretSetting(project.Manifest, profile)) {
			continue
		}
		setting := settings[binding.Setting]
		required, requirementErr := settingRequiredFromStore(ctx, projectSecrets, setting, settings)
		if requirementErr != nil {
			return nil, fmt.Errorf("runtime setting %q requiredness could not be read", binding.Setting)
		}
		if setting.RequiredWhen != nil && !required {
			continue
		}
		store := projectSecrets
		if isTargetSecretSettingForProfile(project.Manifest, profile, binding.Setting) {
			var err error
			store, err = adapter.targetSecretStore(profileName)
			if err != nil {
				if !setting.Required {
					continue
				}
				return nil, err
			}
		}
		value, found, err := readSettingValue(ctx, store, setting)
		if err != nil {
			return nil, fmt.Errorf("runtime setting %q could not be read", binding.Setting)
		}
		if !found && required {
			settingDescription := fmt.Sprintf("required runtime setting %q", binding.Setting)
			if binding.Name != binding.Setting {
				settingDescription += fmt.Sprintf(" for runtime variable %q", binding.Name)
			}
			return nil, fmt.Errorf("%s is unavailable for target profile %q; configure it with nexssops setup before deploying", settingDescription, profileName)
		}
		if !found {
			continue
		}
		values[binding.Name] = value
	}
	deployment := project.Manifest.OPS.Deployment
	if redis := deployment.RedisACL; redis != nil {
		password, found, err := projectSecrets.Get(ctx, redis.PasswordKey)
		if err != nil || !found || profile.Redis == nil {
			return nil, fmt.Errorf("project-specific Redis ACL credential is not ready")
		}
		if redis.RequireTLS && !profile.Redis.TLS {
			return nil, fmt.Errorf("this project requires Redis TLS in the private target profile")
		}
		values[redis.ConnectionEnv] = redisConnectionURL(*profile.Redis, redis.Username, password)
	}
	if deployment.Observability.Provider == "openobserve" && profile.OpenObserve != nil && profile.OpenObserve.Endpoint != "" {
		if parsedEndpoint, err := url.ParseRequestURI(profile.OpenObserve.Endpoint); err == nil {
			var auth string
			secretID := openObserveSecretSetting(project.Manifest, profile)
			if secretID != "" {
				store, storeErr := adapter.targetSecretStore(profileName)
				if storeErr == nil {
					auth, _, _ = store.Get(ctx, secretID)
				}
			}
			if secretID == "" || auth != "" {
				values["OTEL_EXPORTER_OTLP_ENDPOINT"] = profile.OpenObserve.Endpoint
				values["OTEL_EXPORTER_OTLP_TIMEOUT"] = "2000"
				values["OTLP_ENDPOINT"] = profile.OpenObserve.Endpoint
				values["OTLP_INSECURE"] = "false"
				if parsedEndpoint.Scheme == "http" {
					values["OTLP_INSECURE"] = "true"
				}
				if auth != "" {
					values["OTEL_EXPORTER_OTLP_HEADERS"] = auth
					values["OTLP_HEADERS"] = auth
				}
				serviceName := deployment.Observability.ServiceName
				if serviceName == "" {
					serviceName = project.Manifest.Project.Name
				}
				values["OTEL_SERVICE_NAME"] = serviceName
			}
		}
	}
	return values, nil
}

type secretChange struct {
	store SecretStore
	key   string
	value string
	found bool
}

func newProjectPassword() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func redisConnectionURL(target VPSRedisTarget, username, password string) string {
	user := url.UserPassword(username, password)
	scheme := "redis"
	if target.TLS {
		scheme = "rediss"
	}
	return (&url.URL{Scheme: scheme, User: user, Host: net.JoinHostPort(target.Host, fmt.Sprint(target.Port)), Path: fmt.Sprintf("/%d", target.Database)}).String()
}

func remoteRedisCommand(target VPSRedisTarget, spec RedisACLSpec, password string) []byte {
	arguments := []string{"ACL", "SETUSER", spec.Username, "reset", "on", ">" + password, spec.KeyPattern}
	arguments = append(arguments, spec.AllowCommands...)
	return []byte(strings.Join(arguments, " ") + "\n")
}
