package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ProjectContext carries the absolute project directory and its validated manifest.
type ProjectContext struct {
	Dir      string   `json:"dir"`
	Manifest Manifest `json:"manifest"`
}

// Validate ensures adapters receive a complete, validated project context.
func (project ProjectContext) Validate() error {
	if !filepath.IsAbs(project.Dir) {
		return fmt.Errorf("project directory must be absolute")
	}
	info, err := os.Stat(project.Dir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("project directory must exist")
	}
	if err := Validate(project.Manifest); err != nil {
		return fmt.Errorf("invalid project manifest: %w", err)
	}
	return nil
}

// SecretStore is the OS-neutral boundary for project and provider credentials.
// Values are never written to project manifests. Implementations and adapters
// must not log or display credential values.
type SecretStore interface {
	Get(ctx context.Context, key string) (value string, found bool, err error)
	Set(ctx context.Context, key, value string) error
	Delete(ctx context.Context, key string) error
}

// SetupAction distinguishes an explicit update, preserve, or clear operation.
type SetupAction string

const (
	SetupSet   SetupAction = "set"
	SetupKeep  SetupAction = "keep"
	SetupClear SetupAction = "clear"
)

// SettingInput is an unambiguous setup operation. Value is used only for Set;
// Keep preserves existing data and Clear explicitly removes optional data.
type SettingInput struct {
	Action SetupAction `json:"action"`
	Value  string      `json:"value,omitempty"`
}

// SetupValues maps manifest setting IDs to explicit actions.
type SetupValues map[string]SettingInput

// CheckStatus is the generic readiness state returned by an adapter.
type CheckStatus string

const (
	CheckReady   CheckStatus = "ready"
	CheckMissing CheckStatus = "missing"
	CheckInvalid CheckStatus = "invalid"
	CheckWarning CheckStatus = "warning"
)

// Check describes readiness without carrying the checked value. In particular,
// adapters must not put credentials or other secret material in Message.
type Check struct {
	ID       string      `json:"id"`
	Status   CheckStatus `json:"status"`
	Message  string      `json:"message,omitempty"`
	Required bool        `json:"required,omitempty"`
}

const maxReadinessChecks = 128

var checkIDPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// ValidateChecks verifies adapter readiness output and requires a check for each
// required manifest setting. A required check must be marked Required by the adapter.
func ValidateChecks(manifest Manifest, checks []Check) error {
	if err := Validate(manifest); err != nil {
		return err
	}
	if len(checks) > maxReadinessChecks {
		return fmt.Errorf("readiness checks exceed the %d-item limit", maxReadinessChecks)
	}
	byID := make(map[string]Check, len(checks))
	for index, check := range checks {
		if !checkIDPattern.MatchString(check.ID) {
			return fmt.Errorf("readiness check %d has a missing or invalid id", index)
		}
		if _, exists := byID[check.ID]; exists {
			return fmt.Errorf("duplicate readiness check id %q", check.ID)
		}
		if !validCheckStatus(check.Status) {
			return fmt.Errorf("readiness check %q has unsupported status %q", check.ID, check.Status)
		}
		if len(check.Message) > 4096 || hasControlCharacters(check.Message) {
			return fmt.Errorf("readiness check %q message must be at most 4096 characters and contain no control characters", check.ID)
		}
		byID[check.ID] = check
	}
	for _, setting := range manifest.OPS.Setup.Settings {
		if !setting.Required && setting.RequiredWhen == nil {
			continue
		}
		check, exists := byID[setting.ID]
		if setting.RequiredWhen != nil && !exists {
			return fmt.Errorf("adapter must return a readiness check for conditional setting %q", setting.ID)
		}
		if !exists || setting.Required && !check.Required {
			return fmt.Errorf("adapter must return a required readiness check for setting %q", setting.ID)
		}
	}
	return nil
}

// ValidateSetupValues checks every proposed operation before an adapter is called.
func ValidateSetupValues(manifest Manifest, values SetupValues, checks []Check) error {
	if err := ValidateChecks(manifest, checks); err != nil {
		return err
	}
	settings := make(map[string]Setting, len(manifest.OPS.Setup.Settings))
	readiness := make(map[string]Check, len(checks))
	for _, setting := range manifest.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	for _, check := range checks {
		readiness[check.ID] = check
	}
	for id := range values {
		if _, exists := settings[id]; !exists {
			return fmt.Errorf("setup input references unknown setting %q", id)
		}
	}
	for _, setting := range manifest.OPS.Setup.Settings {
		input, exists := values[setting.ID]
		if !exists {
			input = SettingInput{Action: SetupKeep}
		}
		required := settingRequiredForSetup(setting, settings, values, readiness)
		switch input.Action {
		case SetupSet:
			if strings.TrimSpace(input.Value) == "" {
				return fmt.Errorf("setting %q cannot be set to an empty value; use clear for optional settings", setting.ID)
			}
			if err := ValidateValue(setting, input.Value); err != nil {
				return err
			}
		case SetupKeep:
			if required && readiness[setting.ID].Status != CheckReady {
				return fmt.Errorf("required setting %q is not ready; enter a value before applying setup", setting.ID)
			}
		case SetupClear:
			if required {
				return fmt.Errorf("required setting %q cannot be cleared", setting.ID)
			}
		default:
			return fmt.Errorf("setting %q has unsupported setup action %q", setting.ID, input.Action)
		}
		if input.Action != SetupSet && input.Value != "" {
			return fmt.Errorf("setting %q must not include a value for action %q", setting.ID, input.Action)
		}
	}
	return nil
}

func validCheckStatus(status CheckStatus) bool {
	switch status {
	case CheckReady, CheckMissing, CheckInvalid, CheckWarning:
		return true
	default:
		return false
	}
}

// Adapter supplies project-specific setup and deployment behavior. Configure is
// invoked once, only after validation and confirmation. Implementations must
// validate all inputs before persisting any, use atomic file replacement where
// practical, avoid partial secret writes, and report a typed error code if an
// apply cannot be completed safely.
type Adapter interface {
	// ID is the lowercase adapter identifier declared by ops.adapter.
	ID() string

	// Configure maps the explicit Set/Keep/Clear operations to project
	// configuration. Secret values must be written only through SecretStore.
	Configure(ctx context.Context, project ProjectContext, values SetupValues, secrets SecretStore) error

	// Readiness checks current settings and provider connectivity without
	// changing project or provider state. Required setting checks use the
	// setting ID, are marked Required, and never return the setting value.
	Readiness(ctx context.Context, project ProjectContext, secrets SecretStore) ([]Check, error)

	// Deploy performs only the application-specific deploy steps for the
	// selected project. The shared CLI calls it only after required checks pass.
	Deploy(ctx context.Context, project ProjectContext, secrets SecretStore) error
}

// LifecycleAdapter is an optional extension for adapters that provide explicit
// backup and code-release rollback operations. Rollback must not restore data.
type LifecycleAdapter interface {
	Backup(ctx context.Context, project ProjectContext, secrets SecretStore) error
	Rollback(ctx context.Context, project ProjectContext, secrets SecretStore) error
}

// EnvironmentAdapter provides explicit remote environment-file update and undo
// operations. Undo does not require current setup values or alter code releases.
type EnvironmentAdapter interface {
	UpdateEnvironment(ctx context.Context, project ProjectContext, secrets SecretStore) error
	UndoEnvironment(ctx context.Context, project ProjectContext, secrets SecretStore) error
}

// ReleaseRecord describes one immutable code release without exposing remote
// file contents or environment values.
type ReleaseRecord struct {
	ID             string
	ModifiedAtUnix int64
	Active         bool
	Previous       bool
}

// ReleaseManagementClient exposes read-only release inventory and explicit
// pruning for adapters that can safely protect active and previous releases.
type ReleaseManagementClient interface {
	ListReleases(ctx context.Context, project ProjectContext) ([]ReleaseRecord, error)
	CleanupReleases(ctx context.Context, project ProjectContext, releaseIDs []string) error
}

// AdapterError carries a stable, non-secret error code across the adapter
// process boundary. Do not put raw values or provider responses in Code.
type AdapterError struct {
	Code string
}

func (err AdapterError) Error() string {
	if err.Code == "" || !adapterErrorCodePattern.MatchString(err.Code) {
		return "adapter operation failed"
	}
	switch err.Code {
	case "secret_store_unavailable":
		return "native OS keyring unavailable; unlock it or enable the platform credential service"
	case "readiness_blocked":
		return "required readiness checks are not ready"
	case "apply_partial":
		return "adapter reported a partial setup apply; review its recovery guidance before retrying"
	case "redis_acl_partial":
		return "Redis ACL provisioning may have partially applied; the generated project credential was preserved, so verify ACL status before retrying"
	case "deploy_partial":
		return "adapter reported an incomplete deployment; review its recovery guidance before retrying"
	case "recovery_failed":
		return "deployment recovery was not verified; inspect the code pointer, environment file, and service before retrying"
	case "active_release_pointer_warning":
		return "the code release is active and healthy, but the previous-release pointer was not recorded; rollback may be unavailable until that pointer is repaired"
	case "cleanup_failed":
		return "deployment is active, but temporary remote cleanup failed; inspect the target before retrying"
	}
	return "adapter operation failed (" + err.Code + ")"
}
