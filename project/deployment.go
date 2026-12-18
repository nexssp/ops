package project

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DeploymentSchemaVersion           = 1
	TargetProfilesVersion             = 1
	DefaultVPSRootTemplate            = "/home/{username}/apps/{project}"
	DefaultVPSEnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	maxTargetProfilesSize             = 1 << 20
)

var (
	deploymentNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	redisUserPattern       = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	redisPatternPattern    = regexp.MustCompile(`^~[A-Za-z0-9:_-]+:\*$`)
	redisCommandPattern    = regexp.MustCompile(`^\+[a-z][a-z0-9_-]*$`)
	systemdServicePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,246}\.service$`)
	unixGroupPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)
)

// DeploymentSpec describes portable release behavior. Server addresses,
// usernames, concrete remote paths, and credentials are resolved from a private
// target profile; path templates and a health origin only supply setup defaults.
type DeploymentSpec struct {
	Version                 int                       `yaml:"version" json:"version"`
	Driver                  string                    `yaml:"driver" json:"driver"`
	Profile                 string                    `yaml:"profile" json:"profile"`
	RootTemplate            string                    `yaml:"root_template,omitempty" json:"root_template,omitempty"`
	PublicRootTemplate      string                    `yaml:"public_root_template,omitempty" json:"public_root_template,omitempty"`
	EnvironmentFileTemplate string                    `yaml:"environment_file_template,omitempty" json:"environment_file_template,omitempty"`
	Artifact                ArtifactSpec              `yaml:"artifact" json:"artifact"`
	Build                   []CommandSpec             `yaml:"build,omitempty" json:"build,omitempty"`
	BuildEnvironmentValues  map[string]string         `yaml:"build_environment_values,omitempty" json:"build_environment_values,omitempty"`
	BuildEnvironment        []BuildEnvironmentBinding `yaml:"build_environment,omitempty" json:"build_environment,omitempty"`
	Runtime                 RuntimeSpec               `yaml:"runtime" json:"runtime"`
	Environment             []EnvironmentBinding      `yaml:"environment,omitempty" json:"environment,omitempty"`
	EnvironmentFromSettings bool                      `yaml:"environment_from_settings,omitempty" json:"environment_from_settings,omitempty"`
	EnvironmentFromCatalog  *bool                     `yaml:"environment_from_catalog,omitempty" json:"environment_from_catalog,omitempty"`
	EnvironmentExclude      []string                  `yaml:"environment_exclude,omitempty" json:"environment_exclude,omitempty"`
	EnvironmentValues       map[string]string         `yaml:"environment_values,omitempty" json:"environment_values,omitempty"`
	environmentValuesOrder  []string
	PostgresBackup          *PostgresBackupSpec `yaml:"postgres_backup,omitempty" json:"postgres_backup,omitempty"`
	Health                  HealthCheckSpec     `yaml:"health" json:"health"`
	Hooks                   LifecycleHooks      `yaml:"hooks" json:"hooks"`
	Observability           OpenObserveSpec     `yaml:"observability" json:"observability"`
	RedisACL                *RedisACLSpec       `yaml:"redis_acl,omitempty" json:"redis_acl,omitempty"`
}

// PostgresBackupSpec opts into the built-in verified custom-format backup.
// The database URL is resolved from the runtime environment, never the manifest.
type PostgresBackupSpec struct {
	DatabaseEnv string `yaml:"database_env" json:"database_env"`
	ServerMajor int    `yaml:"server_major,omitempty" json:"server_major,omitempty"`
}

// ArtifactSpec selects a project-relative directory to package for a release.
// SourceArchive imports a verified archive whose path contains {commit}; the
// imported source package must include release-id and SHA256SUMS files.
type ArtifactSpec struct {
	Path            string                   `yaml:"path" json:"path"`
	SourceArchive   string                   `yaml:"source_archive,omitempty" json:"source_archive,omitempty"`
	GitHubRelease   *GitHubReleaseSourceSpec `yaml:"github_release,omitempty" json:"github_release,omitempty"`
	Exclude         []string                 `yaml:"exclude,omitempty" json:"exclude,omitempty"`
	ExecutableFiles []string                 `yaml:"executable_files,omitempty" json:"executable_files,omitempty"`
}

// GitHubReleaseSourceSpec opts into importing commit-addressed, checksum-verified
// GitHub Release assets. Access tokens come only from native secret storage.
type GitHubReleaseSourceSpec struct {
	Repository          string `yaml:"repository" json:"repository"`
	TokenSetting        string `yaml:"token_setting" json:"token_setting"`
	ArchiveAssetPattern string `yaml:"archive_asset_pattern" json:"archive_asset_pattern"`
}

// CommandSpec is an argument vector. It is never interpreted by a shell.
type CommandSpec struct {
	Run []string `yaml:"run" json:"run"`
	Dir string   `yaml:"dir,omitempty" json:"dir,omitempty"`
}

// RuntimeSpec selects how the shared driver activates the release.
type RuntimeSpec struct {
	Kind                string `yaml:"kind" json:"kind"`                                       // systemd or static
	ServiceName         string `yaml:"service_name,omitempty" json:"service_name,omitempty"`   // explicit systemd unit; overrides a saved target binding
	SystemdScope        string `yaml:"systemd_scope,omitempty" json:"systemd_scope,omitempty"` // system or user; empty keeps the system default
	EnvironmentFileLink string `yaml:"environment_file_link,omitempty" json:"environment_file_link,omitempty"`
	PublicDirectory     string `yaml:"public_directory,omitempty" json:"public_directory,omitempty"`
	ListenerPorts       []int  `yaml:"listener_ports,omitempty" json:"listener_ports,omitempty"` // TCP ports that the systemd MainPID must own after activation
}

func effectiveRuntimeServiceName(runtime RuntimeSpec, targetService string) string {
	if runtime.ServiceName != "" {
		return runtime.ServiceName
	}
	return targetService
}

// EnvironmentBinding maps a project setup setting into the external runtime
// environment file. If name or setting is omitted, OPS infers it from the other
// when both names are intended to be identical. Secret values are fetched from
// the native secret store and never serialized into the manifest or logged by OPS.
type EnvironmentBinding struct {
	Name    string `yaml:"name,omitempty" json:"name,omitempty"`
	Setting string `yaml:"setting,omitempty" json:"setting,omitempty"`
}

// BuildEnvironmentBinding passes one non-secret project setting to local build
// commands, for example a public static-UI site key. Omitted identical names
// are inferred from the specified side.
type BuildEnvironmentBinding struct {
	Name    string `yaml:"name,omitempty" json:"name,omitempty"`
	Setting string `yaml:"setting,omitempty" json:"setting,omitempty"`
}

// HealthCheckSpec chooses an explicit liveness or readiness HTTP endpoint.
// Path is an absolute URL path only; query strings and fragments are not supported.
type HealthCheckSpec struct {
	Kind           string `yaml:"kind" json:"kind"` // liveness or readiness
	Path           string `yaml:"path" json:"path"`
	BaseURL        string `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	RunFrom        string `yaml:"run_from,omitempty" json:"run_from,omitempty"` // controller or target
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
}

// LifecycleHooks contains the narrowly scoped application-specific operations
// the shared release driver cannot infer safely.
type LifecycleHooks struct {
	BeforeActivate []CommandSpec `yaml:"before_activate,omitempty" json:"before_activate,omitempty"`
	Backup         *CommandSpec  `yaml:"backup" json:"backup"`
}

// OpenObserveSpec declares an optional OTLP integration. Endpoint and auth are
// resolved from the target profile; export is best-effort and never blocks app
// startup or code deployment.
type OpenObserveSpec struct {
	Provider          string `yaml:"provider" json:"provider"`
	AuthSecretSetting string `yaml:"auth_secret_setting,omitempty" json:"auth_secret_setting,omitempty"`
	ServiceName       string `yaml:"service_name,omitempty" json:"service_name,omitempty"`
	BestEffort        bool   `yaml:"best_effort" json:"best_effort"`
}

// RedisACLSpec declares a project-scoped Redis ACL account. OPS generates a
// unique application password, provisions only the named key pattern and the
// explicit command allowlist, and stores the generated password in the
// project's native secret-store namespace.
type RedisACLSpec struct {
	Username           string   `yaml:"username" json:"username"`
	KeyPattern         string   `yaml:"key_pattern" json:"key_pattern"`
	AllowCommands      []string `yaml:"allow_commands" json:"allow_commands"`
	RequireTLS         bool     `yaml:"require_tls,omitempty" json:"require_tls,omitempty"`
	AdminSecretSetting string   `yaml:"admin_secret_setting" json:"admin_secret_setting"`
	PasswordKey        string   `yaml:"password_key" json:"password_key"`
	ConnectionEnv      string   `yaml:"connection_env" json:"connection_env"`
}

// TargetProfilesFile is stored outside project repositories. It contains
// operator-specific SSH routing and remote paths, but never private key material
// or application passwords.
type TargetProfilesFile struct {
	Version        int                   `yaml:"version"`
	Profiles       map[string]VPSProfile `yaml:"profiles"`
	ActiveProfiles map[string]string     `yaml:"active_profiles,omitempty"`
}

// VPSProfile describes one SSH target and its per-project bindings.
type VPSProfile struct {
	SSH         VPSSSHConfig                `yaml:"ssh"`
	Projects    map[string]VPSProjectTarget `yaml:"projects"`
	Redis       *VPSRedisTarget             `yaml:"redis,omitempty"`
	OpenObserve *OpenObserveTarget          `yaml:"openobserve,omitempty"`
	profileName string                      `yaml:"-" json:"-"`
}

// VPSSSHConfig holds non-secret connection references. Private keys remain in
// the user's SSH agent or at IdentityFile; host key checking is always strict.
type VPSSSHConfig struct {
	Host             string            `yaml:"host" json:"host"`
	User             string            `yaml:"user" json:"user"`
	Port             int               `yaml:"port" json:"port"`
	IdentityFile     string            `yaml:"identity_file,omitempty" json:"identity_file,omitempty"`
	KnownHostsFile   string            `yaml:"known_hosts_file,omitempty" json:"known_hosts_file,omitempty"`
	HostAlias        string            `yaml:"host_alias,omitempty" json:"host_alias,omitempty"`
	ConfigSHA256     string            `yaml:"config_sha256,omitempty" json:"config_sha256,omitempty"`
	IdentityFiles    []string          `yaml:"identity_files,omitempty" json:"identity_files,omitempty"`
	CertificateFiles []string          `yaml:"certificate_files,omitempty" json:"certificate_files,omitempty"`
	IdentityAgent    string            `yaml:"identity_agent,omitempty" json:"identity_agent,omitempty"`
	IdentitiesOnly   bool              `yaml:"identities_only,omitempty" json:"identities_only,omitempty"`
	OpenSSHOptions   map[string]string `yaml:"open_ssh_options,omitempty" json:"open_ssh_options,omitempty"`
}

// VPSProjectTarget contains this project's remote filesystem and runtime
// bindings. These values belong only in the private target profile.
type VPSProjectTarget struct {
	Root                 string `yaml:"root" json:"root"`
	PublicRoot           string `yaml:"public_root,omitempty" json:"public_root,omitempty"`
	BackupRoot           string `yaml:"backup_root,omitempty" json:"backup_root,omitempty"`
	LocalBackupDirectory string `yaml:"local_backup_directory,omitempty" json:"local_backup_directory,omitempty"`
	Service              string `yaml:"service,omitempty" json:"service,omitempty"`
	EnvironmentFile      string `yaml:"environment_file,omitempty" json:"environment_file,omitempty"`
	EnvironmentFileMode  string `yaml:"environment_file_mode,omitempty" json:"environment_file_mode,omitempty"`
	EnvironmentFileGroup string `yaml:"environment_file_group,omitempty" json:"environment_file_group,omitempty"`
	HealthBaseURL        string `yaml:"health_base_url,omitempty" json:"health_base_url,omitempty"`
}

// VPSRedisTarget describes the Redis endpoint and the administrator identity
// used only for provisioning project-specific ACL users.
type VPSRedisTarget struct {
	Host      string `yaml:"host"`
	Port      int    `yaml:"port"`
	AdminUser string `yaml:"admin_user"`
	TLS       bool   `yaml:"tls,omitempty"`
	Database  int    `yaml:"database,omitempty"`
}

// OpenObserveTarget identifies the shared OTLP collector endpoint. Its auth
// secret is held in the target-level native secret store under the setting ID
// named by each project's manifest.
type OpenObserveTarget struct {
	Endpoint      string `yaml:"endpoint"`
	AuthSecretRef string `yaml:"auth_secret_ref,omitempty"`
}

// DefaultTargetProfilesPath returns the OS-specific user configuration path.
// NEXSS_OPS_TARGETS_FILE can point to another private file.
func DefaultTargetProfilesPath() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("NEXSS_OPS_TARGETS_FILE")); configured != "" {
		return filepath.Abs(configured)
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(configDir, "nexss", "ops", "targets.yml"), nil
}

// LoadTargetProfiles reads a private, strict YAML file without following
// symlinks. On Unix, group/world-readable permissions are rejected.
func LoadTargetProfiles(filePath string) (TargetProfilesFile, error) {
	return loadTargetProfiles(filePath, ValidateTargetProfiles)
}

// loadTargetProfilesForEditing allows the target editor to repair an unsafe saved
// backup path only when removing that path leaves the selected profile valid.
func loadTargetProfilesForEditing(filePath, targetKey, defaultProfile string) (TargetProfilesFile, error) {
	return loadTargetProfiles(filePath, func(config TargetProfilesFile) error {
		if validationErr := ValidateTargetProfiles(config); validationErr == nil {
			return nil
		} else {
			profileName := config.ActiveProfiles[targetKey]
			if profileName == "" {
				profileName = defaultProfile
			}
			profile, exists := config.Profiles[profileName]
			if !exists {
				return validationErr
			}
			binding, exists := profile.Projects[targetKey]
			if !exists || binding.BackupRoot == "" {
				return validationErr
			}
			backupErr := validateBackupRootPath(binding.BackupRoot, binding.Root, binding.PublicRoot, binding.EnvironmentFile)
			if backupErr == nil {
				return validationErr
			}

			candidate := config
			candidate.Profiles = make(map[string]VPSProfile, len(config.Profiles))
			for name, existingProfile := range config.Profiles {
				if name == profileName {
					candidateProfile := existingProfile
					candidateProfile.Projects = make(map[string]VPSProjectTarget, len(existingProfile.Projects))
					for existingTarget, existingBinding := range existingProfile.Projects {
						if existingTarget == targetKey {
							existingBinding.BackupRoot = ""
						}
						candidateProfile.Projects[existingTarget] = existingBinding
					}
					existingProfile = candidateProfile
				}
				candidate.Profiles[name] = existingProfile
			}
			if remainingErr := ValidateTargetProfiles(candidate); remainingErr != nil {
				return fmt.Errorf("target profile %q has invalid backup_root: %v; remaining profile validation failed: %w", profileName, backupErr, remainingErr)
			}
			return nil
		}
	})
}

func loadTargetProfiles(filePath string, validate func(TargetProfilesFile) error) (TargetProfilesFile, error) {
	if strings.TrimSpace(filePath) == "" {
		var err error
		filePath, err = DefaultTargetProfilesPath()
		if err != nil {
			return TargetProfilesFile{}, err
		}
	}
	info, err := os.Lstat(filePath)
	if err != nil {
		return TargetProfilesFile{}, fmt.Errorf("target profiles are unavailable; create the private target profile file first")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return TargetProfilesFile{}, fmt.Errorf("target profile file must be a regular non-symlink file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return TargetProfilesFile{}, fmt.Errorf("target profile file permissions must be 0600 or stricter")
	}
	if info.Size() > maxTargetProfilesSize {
		return TargetProfilesFile{}, fmt.Errorf("target profile file exceeds the %d-byte size limit", maxTargetProfilesSize)
	}
	file, err := os.Open(filePath)
	if err != nil {
		return TargetProfilesFile{}, fmt.Errorf("open target profile file")
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return TargetProfilesFile{}, fmt.Errorf("target profile file changed while opening; retry the operation")
	}
	if runtime.GOOS != "windows" && openedInfo.Mode().Perm()&0o077 != 0 {
		return TargetProfilesFile{}, fmt.Errorf("target profile file permissions must be 0600 or stricter")
	}
	if openedInfo.Size() > maxTargetProfilesSize {
		return TargetProfilesFile{}, fmt.Errorf("target profile file exceeds the %d-byte size limit", maxTargetProfilesSize)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxTargetProfilesSize+1))
	if err != nil {
		return TargetProfilesFile{}, fmt.Errorf("read target profile file")
	}
	if len(data) > maxTargetProfilesSize {
		return TargetProfilesFile{}, fmt.Errorf("target profile file exceeds the %d-byte size limit", maxTargetProfilesSize)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var profiles TargetProfilesFile
	if err := decoder.Decode(&profiles); err != nil {
		return TargetProfilesFile{}, fmt.Errorf("parse target profile file: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return TargetProfilesFile{}, fmt.Errorf("multiple target profile YAML documents are not supported")
		}
		return TargetProfilesFile{}, fmt.Errorf("parse trailing target profile data")
	}
	if err := validate(profiles); err != nil {
		return TargetProfilesFile{}, err
	}
	return profiles, nil
}

// ValidateDeployment validates deployment metadata and references to setup
// settings. It intentionally rejects unsupported driver/runtime semantics.
func ValidateDeployment(manifest Manifest) error {
	deployment := manifest.OPS.Deployment
	if deployment == nil {
		if manifest.OPS.Adapter == "vps" {
			return fmt.Errorf("ops.deployment is required for the built-in vps adapter")
		}
		return nil
	}
	if manifest.OPS.Adapter != "vps" {
		return fmt.Errorf("ops.deployment requires ops.adapter: vps")
	}
	if deployment.Version != DeploymentSchemaVersion {
		return fmt.Errorf("ops.deployment.version must be %d, got %d", DeploymentSchemaVersion, deployment.Version)
	}
	if deployment.Driver != "vps" {
		return fmt.Errorf("ops.deployment.driver must be vps")
	}
	if !deploymentNamePattern.MatchString(deployment.Profile) {
		return fmt.Errorf("ops.deployment.profile must be a lowercase profile identifier")
	}
	if _, err := resolveRemotePathTemplate(deployment.RootTemplate, "ops-user", "ops-project"); err != nil {
		return fmt.Errorf("ops.deployment.root_template: %w", err)
	}
	if _, err := resolveRemotePathTemplate(deployment.PublicRootTemplate, "ops-user", "ops-project"); err != nil {
		return fmt.Errorf("ops.deployment.public_root_template: %w", err)
	}
	if _, err := resolveRemotePathTemplate(deployment.EnvironmentFileTemplate, "ops-user", "ops-project"); err != nil {
		return fmt.Errorf("ops.deployment.environment_file_template: %w", err)
	}
	if err := validateProjectRelativePath(deployment.Artifact.Path, false); err != nil {
		return fmt.Errorf("ops.deployment.artifact.path: %w", err)
	}
	if deployment.Artifact.SourceArchive != "" {
		if err := validateSourceArchivePattern(deployment.Artifact.SourceArchive, deployment.Artifact.Path); err != nil {
			return fmt.Errorf("ops.deployment.artifact.source_archive: %w", err)
		}
	}
	for _, exclude := range deployment.Artifact.Exclude {
		if err := validateProjectRelativePath(exclude, true); err != nil {
			return fmt.Errorf("ops.deployment.artifact.exclude: %w", err)
		}
	}
	executableFiles := make(map[string]struct{}, len(deployment.Artifact.ExecutableFiles))
	for _, executable := range deployment.Artifact.ExecutableFiles {
		if err := validateProjectRelativePath(executable, false); err != nil {
			return fmt.Errorf("ops.deployment.artifact.executable_files: %w", err)
		}
		if _, exists := executableFiles[executable]; exists {
			return fmt.Errorf("ops.deployment.artifact.executable_files contains duplicate path %q", executable)
		}
		executableFiles[executable] = struct{}{}
	}
	if len(deployment.Build) > 64 {
		return fmt.Errorf("ops.deployment.build exceeds the 64-command limit")
	}
	if err := validateCommands(deployment.Build, "ops.deployment.build"); err != nil {
		return err
	}
	for name, value := range deployment.BuildEnvironmentValues {
		if !environmentNamePattern.MatchString(name) || hasControlCharacters(value) {
			return fmt.Errorf("build_environment_values must contain valid variable names and single-line values")
		}
	}
	settings := make(map[string]Setting, len(manifest.OPS.Setup.Settings))
	for _, setting := range manifest.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	if err := validateGitHubReleaseSource(deployment.Artifact.GitHubRelease, settings); err != nil {
		return err
	}
	if source := deployment.Artifact.GitHubRelease; source != nil {
		for _, binding := range deployment.Environment {
			if binding.Setting == source.TokenSetting {
				return fmt.Errorf("GitHub Release access token must not be bound to the runtime environment")
			}
		}
		for _, binding := range deployment.BuildEnvironment {
			if binding.Setting == source.TokenSetting {
				return fmt.Errorf("GitHub Release access token must not be bound to the build environment")
			}
		}
	}
	buildBindings := make(map[string]struct{}, len(deployment.BuildEnvironment))
	for _, binding := range deployment.BuildEnvironment {
		if !environmentNamePattern.MatchString(binding.Name) {
			return fmt.Errorf("invalid build environment variable name %q", binding.Name)
		}
		if _, exists := buildBindings[binding.Name]; exists {
			return fmt.Errorf("duplicate build environment variable binding %q", binding.Name)
		}
		if _, exists := deployment.BuildEnvironmentValues[binding.Name]; exists {
			return fmt.Errorf("build environment variable %q is declared as both a setup binding and a tracked value", binding.Name)
		}
		setting, exists := settings[binding.Setting]
		if !exists || setting.Secret {
			return fmt.Errorf("build environment binding %q must reference a declared non-secret setup setting", binding.Name)
		}
		if setting.DefaultTemplate != "" {
			return fmt.Errorf("build environment binding %q must not use a target-relative default_template", binding.Name)
		}
		buildBindings[binding.Name] = struct{}{}
	}
	if deployment.Runtime.Kind != "systemd" && deployment.Runtime.Kind != "static" {
		return fmt.Errorf("ops.deployment.runtime.kind must be systemd or static")
	}
	if len(deployment.Runtime.ListenerPorts) > 16 {
		return fmt.Errorf("ops.deployment.runtime.listener_ports exceeds the 16-port limit")
	}
	listenerPorts := make(map[int]struct{}, len(deployment.Runtime.ListenerPorts))
	for _, port := range deployment.Runtime.ListenerPorts {
		if deployment.Runtime.Kind != "systemd" {
			return fmt.Errorf("ops.deployment.runtime.listener_ports requires runtime.kind: systemd")
		}
		if port < 1 || port > 65535 {
			return fmt.Errorf("ops.deployment.runtime.listener_ports values must be between 1 and 65535")
		}
		if _, exists := listenerPorts[port]; exists {
			return fmt.Errorf("ops.deployment.runtime.listener_ports contains duplicate port %d", port)
		}
		listenerPorts[port] = struct{}{}
	}
	if deployment.Runtime.SystemdScope != "" {
		if deployment.Runtime.Kind != "systemd" {
			return fmt.Errorf("ops.deployment.runtime.systemd_scope requires runtime.kind: systemd")
		}
		if deployment.Runtime.SystemdScope != "system" && deployment.Runtime.SystemdScope != "user" {
			return fmt.Errorf("ops.deployment.runtime.systemd_scope must be system or user")
		}
	}
	if deployment.Runtime.ServiceName != "" {
		if deployment.Runtime.Kind != "systemd" {
			return fmt.Errorf("ops.deployment.runtime.service_name requires runtime.kind: systemd")
		}
		if !systemdServicePattern.MatchString(deployment.Runtime.ServiceName) {
			return fmt.Errorf("ops.deployment.runtime.service_name must be a valid systemd unit name")
		}
	}
	if deployment.Runtime.EnvironmentFileLink != "" {
		if err := validateProjectRelativePath(deployment.Runtime.EnvironmentFileLink, false); err != nil {
			return fmt.Errorf("ops.deployment.runtime.environment_file_link: %w", err)
		}
	}
	if deployment.Runtime.PublicDirectory != "" {
		if err := validateProjectRelativePath(deployment.Runtime.PublicDirectory, false); err != nil {
			return fmt.Errorf("ops.deployment.runtime.public_directory: %w", err)
		}
	}
	if deployment.Health.Kind != "liveness" && deployment.Health.Kind != "readiness" {
		return fmt.Errorf("ops.deployment.health.kind must be liveness or readiness")
	}
	if deployment.Health.RunFrom != "" && deployment.Health.RunFrom != "controller" && deployment.Health.RunFrom != "target" {
		return fmt.Errorf("ops.deployment.health.run_from must be controller or target")
	}
	if !strings.HasPrefix(deployment.Health.Path, "/") || strings.Contains(deployment.Health.Path, "..") || strings.ContainsAny(deployment.Health.Path, "?#") || hasControlCharacters(deployment.Health.Path) {
		return fmt.Errorf("ops.deployment.health.path must be a safe absolute URL path")
	}
	if deployment.Health.TimeoutSeconds < 1 || deployment.Health.TimeoutSeconds > 300 {
		return fmt.Errorf("ops.deployment.health.timeout_seconds must be between 1 and 300")
	}
	if deployment.Health.BaseURL != "" {
		if err := validateHealthBaseURL(deployment.Health.BaseURL); err != nil {
			return fmt.Errorf("ops.deployment.health.base_url: %w", err)
		}
	}
	if deployment.Runtime.Kind == "systemd" && manifest.OPS.Deployment.Runtime.Kind == "" {
		return fmt.Errorf("ops.deployment.runtime.kind is required")
	}
	if len(deployment.Environment) > 256 {
		return fmt.Errorf("ops.deployment.environment exceeds the 256-binding limit")
	}
	bindings := make(map[string]struct{}, len(deployment.Environment))
	bindingSettings := make(map[string]Setting, len(deployment.Environment))
	for _, binding := range deployment.Environment {
		if !environmentNamePattern.MatchString(binding.Name) {
			return fmt.Errorf("invalid environment variable name %q", binding.Name)
		}
		if isSetupOnlySecretSetting(manifest, binding.Setting) {
			return fmt.Errorf("setup-only secret setting %q must not be bound to the runtime environment", binding.Setting)
		}
		if _, exists := bindings[binding.Name]; exists {
			return fmt.Errorf("duplicate environment variable binding %q", binding.Name)
		}
		bindings[binding.Name] = struct{}{}
		setting, exists := settings[binding.Setting]
		if !exists {
			return fmt.Errorf("environment binding %q references unknown setup setting %q", binding.Name, binding.Setting)
		}
		bindingSettings[binding.Name] = setting
	}
	for name, value := range deployment.EnvironmentValues {
		if !environmentNamePattern.MatchString(name) || hasControlCharacters(value) {
			return fmt.Errorf("environment_values must contain valid variable names and single-line values")
		}
		if _, exists := bindings[name]; exists {
			return fmt.Errorf("environment variable %q is declared as both a secret binding and a tracked value", name)
		}
		if deployment.RedisACL != nil && name == deployment.RedisACL.ConnectionEnv {
			return fmt.Errorf("environment_values must not override the generated Redis connection variable")
		}
	}
	if err := validateCommands(deployment.Hooks.BeforeActivate, "ops.deployment.hooks.before_activate"); err != nil {
		return err
	}
	if deployment.PostgresBackup != nil && deployment.Hooks.Backup != nil {
		return fmt.Errorf("configure only one of ops.deployment.postgres_backup and ops.deployment.hooks.backup")
	}
	if deployment.PostgresBackup != nil {
		backup := deployment.PostgresBackup
		if !environmentNamePattern.MatchString(backup.DatabaseEnv) {
			return fmt.Errorf("ops.deployment.postgres_backup.database_env must be a valid environment variable name")
		}
		setting, exists := bindingSettings[backup.DatabaseEnv]
		if !exists || !setting.Required || !setting.Secret {
			return fmt.Errorf("postgres_backup.database_env must map to a required secret environment setting")
		}
		if backup.ServerMajor != 0 && (backup.ServerMajor < 9 || backup.ServerMajor > 99) {
			return fmt.Errorf("postgres_backup.server_major must be omitted or between 9 and 99")
		}
	}
	if deployment.Hooks.Backup != nil {
		if err := validateCommands([]CommandSpec{*deployment.Hooks.Backup}, "ops.deployment.hooks.backup"); err != nil {
			return err
		}
	}
	if deployment.Observability.Provider != "" && deployment.Observability.Provider != "none" && deployment.Observability.Provider != "openobserve" {
		return fmt.Errorf("ops.deployment.observability.provider must be openobserve or none")
	}
	if deployment.Observability.Provider == "openobserve" && !deployment.Observability.BestEffort {
		return fmt.Errorf("OpenObserve export must be best-effort")
	}
	if deployment.Observability.Provider != "openobserve" && (deployment.Observability.AuthSecretSetting != "" || deployment.Observability.ServiceName != "") {
		return fmt.Errorf("OpenObserve settings require provider: openobserve")
	}
	if deployment.Observability.AuthSecretSetting != "" {
		setting, exists := settings[deployment.Observability.AuthSecretSetting]
		if !exists || !setting.Secret {
			return fmt.Errorf("OpenObserve auth_secret_setting must reference a secret setup setting")
		}
	}
	if deployment.Observability.ServiceName != "" && (len(deployment.Observability.ServiceName) > 128 || hasControlCharacters(deployment.Observability.ServiceName)) {
		return fmt.Errorf("OpenObserve service_name must be at most 128 characters without control characters")
	}
	if deployment.RedisACL != nil {
		redis := deployment.RedisACL
		if !redisUserPattern.MatchString(redis.Username) || redis.Username == "default" {
			return fmt.Errorf("Redis ACL username must be a lowercase project-specific identifier")
		}
		if !redisPatternPattern.MatchString(redis.KeyPattern) {
			return fmt.Errorf("Redis ACL key_pattern must scope keys to one project prefix, for example ~project:*")
		}
		if len(redis.AllowCommands) == 0 || len(redis.AllowCommands) > 128 {
			return fmt.Errorf("Redis ACL allow_commands must contain between 1 and 128 explicit commands")
		}
		seenCommands := make(map[string]struct{}, len(redis.AllowCommands))
		for _, command := range redis.AllowCommands {
			if !redisCommandPattern.MatchString(command) {
				return fmt.Errorf("Redis ACL commands must be explicit positive command rules such as +get; categories and wildcards are not accepted")
			}
			if strings.Contains("|+acl|+bgrewriteaof|+bgsave|+config|+debug|+eval_ro|+evalsha_ro|+fcall|+fcall_ro|+flushall|+flushdb|+function|+keys|+migrate|+module|+monitor|+psync|+replicaof|+restore|+save|+script|+shutdown|+slaveof|+swapdb|+sync|", "|"+command+"|") {
				return fmt.Errorf("Redis ACL command %q is not allowed for an application user", command)
			}
			if _, exists := seenCommands[command]; exists {
				return fmt.Errorf("duplicate Redis ACL command rule %q", command)
			}
			seenCommands[command] = struct{}{}
		}
		admin, exists := settings[redis.AdminSecretSetting]
		if !exists || !admin.Secret || !admin.Required {
			return fmt.Errorf("Redis admin_secret_setting must reference a required secret setup setting")
		}
		if !manifestIDPattern.MatchString(redis.PasswordKey) {
			return fmt.Errorf("Redis password_key must be a valid setting-style identifier")
		}
		if _, exists := settings[redis.PasswordKey]; exists {
			return fmt.Errorf("Redis password_key must not collide with a setup setting ID")
		}
		if !environmentNamePattern.MatchString(redis.ConnectionEnv) {
			return fmt.Errorf("Redis connection_env must be a valid environment variable name")
		}
		if _, exists := bindings[redis.ConnectionEnv]; exists {
			return fmt.Errorf("Redis connection_env must not duplicate an environment binding")
		}
	}
	return nil
}

func hasConfiguredBackup(deployment *DeploymentSpec) bool {
	return deployment != nil && (deployment.PostgresBackup != nil || deployment.Hooks.Backup != nil)
}

func hasRuntimeEnvironment(deployment *DeploymentSpec) bool {
	return deployment != nil &&
		(len(deployment.Environment) > 0 || len(deployment.EnvironmentValues) > 0 || deployment.RedisACL != nil || deployment.Runtime.EnvironmentFileLink != "" || deployment.Observability.Provider == "openobserve")
}

func publicRootPaths(runtime RuntimeSpec, binding VPSProjectTarget) (publicRoot, target, backup string, err error) {
	if runtime.PublicDirectory == "" {
		if binding.PublicRoot != "" {
			return "", "", "", fmt.Errorf("target profile configures public_root but the manifest has no runtime.public_directory")
		}
		return "", "", "", nil
	}
	if binding.PublicRoot == "" {
		return "", "", "", fmt.Errorf("target profile must configure public_root for the declared runtime.public_directory")
	}
	if err := validateRemoteAbsolutePath(binding.PublicRoot); err != nil {
		return "", "", "", fmt.Errorf("target profile public_root must be an absolute remote path")
	}
	publicRoot = path.Clean(binding.PublicRoot)
	target = path.Join(binding.Root, "current", filepath.ToSlash(runtime.PublicDirectory))
	backup = publicRoot + ".nexss-ops-backup"
	return publicRoot, target, backup, nil
}

// ValidateTargetProfiles checks the private target-profile schema without
// including its values in validation errors.
func ValidateTargetProfiles(config TargetProfilesFile) error {
	if config.Version != TargetProfilesVersion {
		return fmt.Errorf("target profile version must be %d", TargetProfilesVersion)
	}
	if len(config.Profiles) == 0 {
		return fmt.Errorf("target profile file must define at least one profile")
	}
	targetsByEndpoint := make(map[targetEndpoint][]VPSProjectTarget)
	for name, profile := range config.Profiles {
		if !deploymentNamePattern.MatchString(name) {
			return fmt.Errorf("target profile name must be a lowercase identifier")
		}
		if err := profile.SSH.Validate(); err != nil {
			return fmt.Errorf("target profile %q has invalid SSH settings: %w", name, err)
		}
		if len(profile.Projects) == 0 {
			return fmt.Errorf("target profile %q must define at least one project binding", name)
		}
		for projectName, binding := range profile.Projects {
			if !deploymentNamePattern.MatchString(projectName) {
				return fmt.Errorf("target profile project key must be a lowercase identifier")
			}
			if err := binding.Validate(); err != nil {
				return fmt.Errorf("target profile %q project binding %q is invalid: %w", name, projectName, err)
			}
			targetsByEndpoint[sshTargetEndpoint(profile.SSH)] = append(targetsByEndpoint[sshTargetEndpoint(profile.SSH)], binding)
		}
		if profile.Redis != nil {
			if strings.TrimSpace(profile.Redis.Host) == "" || hasControlCharacters(profile.Redis.Host) || strings.HasPrefix(profile.Redis.Host, "-") {
				return fmt.Errorf("target profile %q has invalid Redis host configuration", name)
			}
			if profile.Redis.Port < 1 || profile.Redis.Port > 65535 || !redisUserPattern.MatchString(profile.Redis.AdminUser) {
				return fmt.Errorf("target profile %q has invalid Redis administrator configuration", name)
			}
			if profile.Redis.Database < 0 || profile.Redis.Database > 15 {
				return fmt.Errorf("target profile %q has an invalid Redis database number", name)
			}
		}
		if profile.OpenObserve != nil && profile.OpenObserve.Endpoint != "" {
			if err := validateHTTPURL(profile.OpenObserve.Endpoint); err != nil {
				return fmt.Errorf("target profile %q has an invalid OpenObserve endpoint", name)
			}
		}
		if profile.OpenObserve != nil && profile.OpenObserve.AuthSecretRef != "" && !manifestIDPattern.MatchString(profile.OpenObserve.AuthSecretRef) {
			return fmt.Errorf("target profile %q has an invalid OpenObserve auth secret reference", name)
		}
	}
	for _, targets := range targetsByEndpoint {
		for index, first := range targets {
			if first.Service != "" {
				for _, second := range targets[index+1:] {
					if first.Service == second.Service {
						return fmt.Errorf("target profile projects must not share a systemd service")
					}
				}
			}
			firstPaths := managedRemotePaths(first)
			for _, second := range targets[index+1:] {
				for _, firstPath := range firstPaths {
					for _, secondPath := range managedRemotePaths(second) {
						if managedRemotePathsOverlap(firstPath, secondPath) {
							return fmt.Errorf("target profile projects must not share overlapping managed paths")
						}
					}
				}
			}
		}
	}
	for projectName, profileName := range config.ActiveProfiles {
		if !deploymentNamePattern.MatchString(projectName) {
			return fmt.Errorf("active target profile project key must be a lowercase identifier")
		}
		profile, exists := config.Profiles[profileName]
		if !exists {
			return fmt.Errorf("active target profile references an unknown profile")
		}
		if _, exists := profile.Projects[projectName]; !exists {
			return fmt.Errorf("active target profile does not contain its project binding")
		}
	}
	return nil
}

type targetEndpoint struct {
	host string
	user string
	port int
}

func sshTargetEndpoint(config VPSSSHConfig) targetEndpoint {
	return targetEndpoint{host: strings.ToLower(config.Host), user: config.User, port: config.Port}
}

type managedRemotePath struct {
	value           string
	generatedPrefix bool
}

func managedRemotePaths(binding VPSProjectTarget) []managedRemotePath {
	paths := []managedRemotePath{{value: binding.Root}}
	for _, remotePath := range []string{binding.PublicRoot, binding.BackupRoot, binding.EnvironmentFile} {
		if remotePath != "" {
			paths = append(paths, managedRemotePath{value: remotePath})
		}
	}
	if binding.EnvironmentFile != "" {
		paths = append(paths, managedRemotePath{value: binding.EnvironmentFile + ".ops-previous"})
		for _, suffix := range []string{
			".ops-new-",
			".ops-previous.ops-new-",
			".ops-code-rollback-",
			".ops-code-new-",
			".ops-update-",
			".ops-previous-new-",
			".ops-undo-current-",
			".ops-undo-new-",
		} {
			paths = append(paths, managedRemotePath{value: binding.EnvironmentFile + suffix, generatedPrefix: true})
		}
	}
	if binding.PublicRoot != "" {
		paths = append(paths, managedRemotePath{value: binding.PublicRoot + ".nexss-ops-backup"})
	}
	return paths
}

func managedRemotePathsOverlap(first, second managedRemotePath) bool {
	if !first.generatedPrefix && !second.generatedPrefix {
		return remotePathTreesOverlap(first.value, second.value)
	}
	if first.generatedPrefix && second.generatedPrefix {
		return strings.HasPrefix(first.value, second.value) || strings.HasPrefix(second.value, first.value)
	}
	if first.generatedPrefix {
		return strings.HasPrefix(second.value, first.value)
	}
	return strings.HasPrefix(first.value, second.value)
}

func (config VPSSSHConfig) Validate() error {
	if strings.TrimSpace(config.Host) == "" || hasControlCharacters(config.Host) || strings.HasPrefix(config.Host, "-") {
		return fmt.Errorf("host is required")
	}
	for _, char := range config.Host {
		if !(char == '.' || char == ':' || char == '-' || char == '_' || char >= '0' && char <= '9' || char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z') {
			return fmt.Errorf("host contains unsupported characters")
		}
	}
	if !deploymentNamePattern.MatchString(strings.ToLower(strings.ReplaceAll(config.User, ".", "-"))) || strings.Contains(config.User, " ") {
		return fmt.Errorf("user is required and must be an SSH identifier")
	}
	if config.Port < 1 || config.Port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	for _, localPath := range []string{config.IdentityFile, config.KnownHostsFile} {
		if localPath != "" && (hasControlCharacters(localPath) || !filepath.IsAbs(localPath)) {
			return fmt.Errorf("local SSH file paths must be absolute and contain no control characters")
		}
	}
	if config.HostAlias == "" {
		if config.ConfigSHA256 != "" || len(config.IdentityFiles) > 0 || len(config.CertificateFiles) > 0 || config.IdentityAgent != "" || config.IdentitiesOnly {
			return fmt.Errorf("OpenSSH config pin requires a host alias")
		}
		if len(config.OpenSSHOptions) > 0 {
			return fmt.Errorf("OpenSSH config pin requires a host alias")
		}
	} else {
		if !concreteSSHHostAliasPattern.MatchString(config.HostAlias) || !isSHA256Digest(config.ConfigSHA256) || config.IdentityFile != "" {
			return fmt.Errorf("OpenSSH config alias or saved pin is invalid")
		}
		if err := validatePinnedOpenSSHOptions(config.OpenSSHOptions); err != nil {
			return fmt.Errorf("saved OpenSSH authentication or algorithm settings are invalid: %w", err)
		}
		for _, value := range append(slices.Clone(config.IdentityFiles), config.CertificateFiles...) {
			if hasControlCharacters(value) {
				return fmt.Errorf("OpenSSH identity references must not contain control characters")
			}
		}
		if hasControlCharacters(config.IdentityAgent) {
			return fmt.Errorf("OpenSSH identity-agent reference must not contain control characters")
		}
	}
	return nil
}

func (binding VPSProjectTarget) Validate() error {
	if err := validateRemoteAbsolutePath(binding.Root); err != nil {
		return fmt.Errorf("release root must be an absolute remote path")
	}
	if binding.PublicRoot != "" {
		if err := validateRemoteAbsolutePath(binding.PublicRoot); err != nil {
			return fmt.Errorf("public_root must be an absolute remote path")
		}
		for _, privatePath := range []string{binding.Root, binding.BackupRoot, binding.EnvironmentFile} {
			if privatePath != "" && remotePathTreesOverlap(binding.PublicRoot, privatePath) {
				return fmt.Errorf("public_root must not overlap the private release, backup, or environment paths")
			}
		}
		backupPath := binding.PublicRoot + ".nexss-ops-backup"
		for _, privatePath := range []string{binding.Root, binding.BackupRoot, binding.EnvironmentFile} {
			if privatePath != "" && remotePathTreesOverlap(backupPath, privatePath) {
				return fmt.Errorf("public_root backup path must not overlap private release, backup, or environment paths")
			}
		}
	}
	if binding.LocalBackupDirectory != "" && (hasControlCharacters(binding.LocalBackupDirectory) || !filepath.IsAbs(binding.LocalBackupDirectory)) {
		return fmt.Errorf("local_backup_directory must be an absolute local path without control characters")
	}
	if binding.BackupRoot != "" {
		if err := validateBackupRootPath(binding.BackupRoot, binding.Root, binding.PublicRoot, binding.EnvironmentFile); err != nil {
			return err
		}
	}
	if binding.Service != "" && !systemdServicePattern.MatchString(binding.Service) {
		return fmt.Errorf("service must be a valid systemd unit name")
	}
	if binding.EnvironmentFile != "" {
		if err := validateRemoteAbsolutePath(binding.EnvironmentFile); err != nil {
			return fmt.Errorf("environment_file must be an absolute remote path")
		}
		for _, opsPath := range []string{
			path.Join(binding.Root, "releases"),
			path.Join(binding.Root, "incoming"),
			path.Join(binding.Root, "current"),
			path.Join(binding.Root, "previous"),
		} {
			if remotePathTreesOverlap(binding.EnvironmentFile, opsPath) {
				return fmt.Errorf("environment_file must not overlap OPS-managed release, upload, or pointer paths")
			}
		}
	}
	if binding.EnvironmentFileMode != "" && binding.EnvironmentFileMode != "0600" && binding.EnvironmentFileMode != "0640" {
		return fmt.Errorf("environment_file_mode must be 0600 or 0640")
	}
	if binding.EnvironmentFileGroup != "" && !unixGroupPattern.MatchString(binding.EnvironmentFileGroup) {
		return fmt.Errorf("environment_file_group must be a safe Unix group name")
	}
	if (binding.EnvironmentFileMode != "" || binding.EnvironmentFileGroup != "") && binding.EnvironmentFile == "" {
		return fmt.Errorf("environment_file_mode and environment_file_group require environment_file")
	}
	if binding.EnvironmentFileMode == "0640" && binding.EnvironmentFileGroup == "" {
		return fmt.Errorf("environment_file_group is required for mode 0640")
	}
	if binding.EnvironmentFileGroup != "" && binding.EnvironmentFileMode != "0640" {
		return fmt.Errorf("environment_file_group requires mode 0640")
	}
	if binding.HealthBaseURL != "" {
		if err := validateHealthBaseURL(binding.HealthBaseURL); err != nil {
			return fmt.Errorf("health_base_url %w", err)
		}
	}
	return nil
}

func remotePathInsidePublicWebDir(remotePath string) bool {
	cleaned := path.Clean(remotePath)
	for _, segment := range strings.Split(strings.TrimPrefix(cleaned, "/"), "/") {
		switch strings.ToLower(segment) {
		case "htdocs", "public_html", "wwwroot":
			return true
		}
	}
	return false
}

func validateBackupRootPath(backupRoot, releaseRoot, publicRoot, environmentFile string) error {
	if err := validateRemoteAbsolutePath(backupRoot); err != nil {
		return fmt.Errorf("backup_root must be an absolute remote path")
	}
	if remotePathInsidePublicWebDir(backupRoot) {
		return fmt.Errorf("backup_root must not be inside a public web directory (htdocs)")
	}
	if releaseRoot != "" && validateRemoteAbsolutePath(releaseRoot) == nil {
		for _, livePath := range []string{
			path.Join(releaseRoot, "releases"),
			path.Join(releaseRoot, "incoming"),
			path.Join(releaseRoot, "current"),
			path.Join(releaseRoot, "previous"),
		} {
			if remotePathTreesOverlap(backupRoot, livePath) {
				return fmt.Errorf("backup_root must not overlap releases, incoming, or current/previous pointers")
			}
		}
	}
	if publicRoot != "" && validateRemoteAbsolutePath(publicRoot) == nil {
		if remotePathTreesOverlap(backupRoot, publicRoot) || remotePathTreesOverlap(backupRoot, publicRoot+".nexss-ops-backup") {
			return fmt.Errorf("backup_root must not overlap public_root")
		}
	}
	if environmentFile != "" && validateRemoteAbsolutePath(environmentFile) == nil {
		if remotePathTreesOverlap(backupRoot, environmentFile) {
			return fmt.Errorf("backup_root must not overlap the runtime environment file")
		}
	}
	return nil
}

func validateCommands(commands []CommandSpec, field string) error {
	if len(commands) > 64 {
		return fmt.Errorf("%s exceeds the 64-command limit", field)
	}
	for index, command := range commands {
		if len(command.Run) == 0 || len(command.Run) > 128 {
			return fmt.Errorf("%s[%d].run must contain between 1 and 128 arguments", field, index)
		}
		for _, argument := range command.Run {
			if argument == "" || len(argument) > 4096 || hasControlCharacters(argument) {
				return fmt.Errorf("%s[%d].run contains an empty, oversized, or unsafe argument", field, index)
			}
		}
		if command.Dir != "" {
			if err := validateProjectRelativePath(command.Dir, true); err != nil {
				return fmt.Errorf("%s[%d].dir: %w", field, index, err)
			}
		}
	}
	return nil
}

func validateProjectRelativePath(value string, allowDot bool) error {
	if value == "" || hasControlCharacters(value) || strings.Contains(value, "\\") || filepath.IsAbs(value) {
		return fmt.Errorf("must be a safe project-relative path")
	}
	clean := path.Clean(value)
	if clean == ".." || strings.HasPrefix(clean, "../") || (!allowDot && clean == ".") {
		return fmt.Errorf("must not escape the project directory")
	}
	if clean != value && !(allowDot && value == ".") {
		return fmt.Errorf("must not contain traversal or non-normalized path segments")
	}
	return nil
}

func remotePathTreesOverlap(first, second string) bool {
	first = path.Clean(first)
	second = path.Clean(second)
	firstPrefix := strings.TrimRight(first, "/") + "/"
	secondPrefix := strings.TrimRight(second, "/") + "/"
	return first == second || strings.HasPrefix(first, secondPrefix) || strings.HasPrefix(second, firstPrefix)
}

func validateRemoteAbsolutePath(value string) error {
	if value == "" || hasControlCharacters(value) || !path.IsAbs(value) {
		return fmt.Errorf("must be an absolute POSIX path")
	}
	clean := path.Clean(value)
	if clean != value || strings.Contains(value, "//") {
		return fmt.Errorf("must be normalized and contain no traversal segments")
	}
	return nil
}

func resolveRemoteRootTemplate(template, username, projectName string) (string, error) {
	return resolveRemotePathTemplate(template, username, projectName)
}

func resolveRemotePathTemplate(template, username, projectName string) (string, error) {
	if template == "" {
		return "", nil
	}
	resolved := strings.NewReplacer(
		"{username}", username,
		"{project}", projectName,
	).Replace(template)
	if strings.ContainsAny(resolved, "{}") {
		return "", fmt.Errorf("only {username} and {project} placeholders are supported")
	}
	if err := validateRemoteAbsolutePath(resolved); err != nil {
		return "", fmt.Errorf("must resolve to a normalized absolute remote path")
	}
	return resolved, nil
}

func validateHealthBaseURL(value string) error {
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("must be an absolute http or https origin without credentials, path, query, or fragment")
	}
	return nil
}
