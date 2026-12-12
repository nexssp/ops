package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadReadsOPSSectionAndIgnoresExistingWorkspaceSections(t *testing.T) {
	projectDir := t.TempDir()
	manifestYAML := `project:
  name: sample
  module: sample
sdk:
  generate_ts: true
deploy:
  registry: localhost:5000
ops:
  version: 1
  adapter: sample
  setup:
    providers:
      - id: database
        name: Database provider documentation
        url: https://www.postgresql.org/docs/
    settings:
      - id: DATABASE_URL
        label: PostgreSQL connection string
        type: string
        required: true
        secret: true
        provider: database
      - id: DATA_DIR
        label: Local data directory
        type: string
        required: false
`
	writeManifest(t, projectDir, manifestYAML)

	projectContext, err := LoadContext(projectDir)
	if err != nil {
		t.Fatalf("LoadContext() error = %v", err)
	}
	if !filepath.IsAbs(projectContext.Dir) {
		t.Fatalf("project directory is not absolute: %q", projectContext.Dir)
	}
	manifest := projectContext.Manifest
	if manifest.Project.Name != "sample" || manifest.OPS.Adapter != "sample" {
		t.Fatalf("unexpected manifest identity: %+v", manifest)
	}
	if len(manifest.OPS.Setup.Providers) != 1 || manifest.OPS.Setup.Providers[0].ID != "database" {
		t.Fatalf("unexpected providers: %+v", manifest.OPS.Setup.Providers)
	}
	if len(manifest.OPS.Setup.Settings) != 2 || !manifest.OPS.Setup.Settings[0].Secret || manifest.OPS.Setup.Settings[1].Required {
		t.Fatalf("unexpected settings: %+v", manifest.OPS.Setup.Settings)
	}
}

func TestLoadRejectsUnknownOPSFieldsButKeepsOtherSections(t *testing.T) {
	projectDir := t.TempDir()
	manifestYAML := `project:
  name: sample
  module: sample/module
sdk:
  generate_ts: true
ops:
  version: 1
  adapter: sample
  setup: {}
  typo: true
`
	writeManifest(t, projectDir, manifestYAML)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "field typo not found") {
		t.Fatalf("Load() error = %v, want strict unknown OPS field error", err)
	}
}

func TestLoadRejectsUnsupportedVersionMultipleDocumentsAndOversize(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: sample
ops:
  version: 2
  adapter: sample
`)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "ops.version must be 1") {
		t.Fatalf("Load() error = %v, want unsupported version error", err)
	}

	writeManifest(t, projectDir, `project:
  name: sample
ops:
  version: 1
  adapter: sample
---
project:
  name: second
ops:
  version: 1
  adapter: sample
`)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("Load() error = %v, want multiple-document error", err)
	}

	if err := os.WriteFile(filepath.Join(projectDir, ManifestFileName), make([]byte, maxManifestSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("Load() error = %v, want size-limit error", err)
	}
}

func TestValidateRejectsUnknownProviderAndUnsafeURL(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Providers[0].URL = "file:///tmp/provider"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), `provider "database" URL`) {
		t.Fatalf("Validate() error = %v, want invalid provider URL", err)
	}

	manifest = validManifest()
	manifest.OPS.Setup.Providers[0].URL = "https://user:password@example.test/docs"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "embedded credentials") {
		t.Fatalf("Validate() error = %v, want credential-bearing URL error", err)
	}

	manifest = validManifest()
	manifest.OPS.Setup.Settings[0].Provider = "missing"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("Validate() error = %v, want unknown provider error", err)
	}
}

func TestValidateRejectsDuplicateIDsAcrossManifestSections(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Providers = append(manifest.OPS.Setup.Providers, manifest.OPS.Setup.Providers[0])
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "duplicate manifest id") {
		t.Fatalf("Validate() error = %v, want duplicate provider ID error", err)
	}

	manifest = validManifest()
	manifest.OPS.Setup.Settings[0].ID = "database"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "duplicate manifest id") {
		t.Fatalf("Validate() error = %v, want cross-section duplicate ID error", err)
	}
}

func TestValidateValue(t *testing.T) {
	tests := []struct {
		name    string
		setting Setting
		value   string
		wantErr bool
	}{
		{name: "required blank", setting: Setting{Label: "Base URL", Required: true, Type: SettingURL}, wantErr: true},
		{name: "optional blank", setting: Setting{Label: "Data directory", Type: SettingString}, wantErr: false},
		{name: "valid URL", setting: Setting{Label: "Base URL", Type: SettingURL}, value: "https://example.test", wantErr: false},
		{name: "relative URL", setting: Setting{Label: "Base URL", Type: SettingURL}, value: "/app", wantErr: true},
		{name: "credential-bearing URL", setting: Setting{Label: "Base URL", Type: SettingURL}, value: "https://user:pass@example.test", wantErr: true},
		{name: "valid email", setting: Setting{Label: "Email", Type: SettingEmail}, value: "user@example.test", wantErr: false},
		{name: "display-name email", setting: Setting{Label: "Email", Type: SettingEmail}, value: "User <user@example.test>", wantErr: true},
		{name: "integer", setting: Setting{Label: "Replicas", Type: SettingInteger}, value: "2", wantErr: false},
		{name: "invalid integer", setting: Setting{Label: "Replicas", Type: SettingInteger}, value: "two", wantErr: true},
		{name: "boolean", setting: Setting{Label: "Enabled", Type: SettingBoolean}, value: "false", wantErr: false},
		{name: "invalid boolean", setting: Setting{Label: "Enabled", Type: SettingBoolean}, value: "yes", wantErr: true},
		{name: "control character", setting: Setting{Label: "Token", Type: SettingString}, value: "line1\nline2", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateValue(test.setting, test.value)
			if (err != nil) != test.wantErr {
				t.Fatalf("ValidateValue() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestValidateSetupValuesRequiresExplicitAndSafeOperations(t *testing.T) {
	manifest := validManifest()
	ready := []Check{{ID: "DATABASE_URL", Status: CheckReady, Required: true}}
	missing := []Check{{ID: "DATABASE_URL", Status: CheckMissing, Required: true}}

	tests := []struct {
		name    string
		values  SetupValues
		checks  []Check
		wantErr string
	}{
		{name: "required set", values: SetupValues{"DATABASE_URL": {Action: SetupSet, Value: "opaque-token"}}, checks: missing},
		{name: "keep ready", values: SetupValues{"DATABASE_URL": {Action: SetupKeep}}, checks: ready},
		{name: "keep missing", values: SetupValues{"DATABASE_URL": {Action: SetupKeep}}, checks: missing, wantErr: "not ready"},
		{name: "clear required", values: SetupValues{"DATABASE_URL": {Action: SetupClear}}, checks: ready, wantErr: "cannot be cleared"},
		{name: "empty set", values: SetupValues{"DATABASE_URL": {Action: SetupSet}}, checks: missing, wantErr: "empty value"},
		{name: "unknown setting", values: SetupValues{"UNKNOWN": {Action: SetupSet, Value: "x"}}, checks: ready, wantErr: "unknown setting"},
		{name: "missing required check", values: SetupValues{}, checks: nil, wantErr: "required readiness check"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateSetupValues(manifest, test.values, test.checks)
			if test.wantErr == "" && err != nil {
				t.Fatalf("ValidateSetupValues() error = %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("ValidateSetupValues() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}
}

func TestValidationErrorsDoNotEchoSecretValues(t *testing.T) {
	secret := "https://bad value with secret"
	setting := Setting{ID: "TOKEN", Label: "Token", Type: SettingURL}
	err := ValidateValue(setting, secret)
	if err == nil {
		t.Fatal("ValidateValue() error = nil, want invalid URL error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("validation error leaked value: %v", err)
	}
}

func TestValidateChecksRejectsInvalidStatusesAndMissingRequiredSettings(t *testing.T) {
	manifest := validManifest()
	if err := ValidateChecks(manifest, nil); err == nil || !strings.Contains(err.Error(), "required readiness check") {
		t.Fatalf("ValidateChecks() error = %v, want required check error", err)
	}
	if err := ValidateChecks(manifest, []Check{{ID: "DATABASE_URL", Status: "unknown", Required: true}}); err == nil || !strings.Contains(err.Error(), "unsupported status") {
		t.Fatalf("ValidateChecks() error = %v, want unsupported status error", err)
	}
	if err := ValidateChecks(manifest, []Check{{ID: "DATABASE_URL", Status: CheckReady}}); err == nil || !strings.Contains(err.Error(), "required readiness check") {
		t.Fatalf("ValidateChecks() error = %v, want required flag error", err)
	}
}

func writeManifest(t *testing.T, projectDir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(projectDir, ManifestFileName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func validManifest() Manifest {
	return Manifest{
		Project: ProjectMetadata{Name: "sample"},
		OPS: OPSMetadata{
			Version: ManifestVersion,
			Adapter: "sample",
			Setup: SetupSpec{
				Providers: []Provider{{ID: "database", Name: "Database", URL: "https://database.podatki.gov.pl/"}},
				Settings:  []Setting{{ID: "DATABASE_URL", Label: "Database URL", Type: SettingString, Required: true, Secret: true, Provider: "database"}},
			},
		},
	}
}
