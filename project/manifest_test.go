package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLoadRequiresCanonicalManifestFilename(t *testing.T) {
	if ManifestFileName != "nexss.ops.yml" {
		t.Fatalf("ManifestFileName = %q, want nexss.ops.yml", ManifestFileName)
	}

	projectDir := t.TempDir()
	programmerPath := filepath.Join(projectDir, "_nexss.yml")
	if err := os.WriteFile(programmerPath, []byte("Nexss Programmer configuration"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "nexss.ops.yml") {
		t.Fatalf("Load() error = %v, want missing canonical manifest error", err)
	}

	writeManifest(t, projectDir, `project:
  name: canonical
ops:
  version: 1
  adapter: sample
`)
	manifest, err := Load(projectDir)
	if err != nil || manifest.Project.Name != "canonical" {
		t.Fatalf("Load() = %+v, %v; want canonical OPS manifest", manifest, err)
	}
}

func TestRuntimeSpecReadsServiceNameFromYAML(t *testing.T) {
	var runtime RuntimeSpec
	if err := yaml.Unmarshal([]byte("kind: systemd\nservice_name: worker.service\n"), &runtime); err != nil {
		t.Fatalf("yaml.Unmarshal() error = %v", err)
	}
	if runtime.ServiceName != "worker.service" {
		t.Fatalf("runtime.service_name = %q, want worker.service", runtime.ServiceName)
	}
}

func TestDiscoverContextUsesWorkspaceSelectorAndPrefersDirectManifest(t *testing.T) {
	workspaceDir := t.TempDir()
	selectedDir := filepath.Join(workspaceDir, "nexss_invoicerx")
	if err := os.Mkdir(selectedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, selectedDir, `project:
  name: selected-project
ops:
  version: 1
  adapter: sample
`)
	selectorPath := filepath.Join(workspaceDir, ProjectSelectorFileName)
	if err := os.WriteFile(selectorPath, []byte("project_dir: ./nexss_invoicerx\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workspaceDir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(originalDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()

	selected, err := DiscoverContext()
	if err != nil || selected.Manifest.Project.Name != "selected-project" || selected.Dir != selectedDir {
		t.Fatalf("DiscoverContext() = %+v, %v; want relative selector target %q", selected, err, selectedDir)
	}

	writeManifest(t, workspaceDir, `project:
  name: current-folder-project
ops:
  version: 1
  adapter: sample
`)
	selected, err = DiscoverContext()
	if err != nil || selected.Manifest.Project.Name != "current-folder-project" || selected.Dir != workspaceDir {
		t.Fatalf("DiscoverContext() = %+v, %v; want current-folder manifest to take precedence", selected, err)
	}
}

func TestDiscoverContextRejectsInvalidSelectorAndDoesNotSearchParents(t *testing.T) {
	workspaceDir := t.TempDir()
	subdirectory := filepath.Join(workspaceDir, "nested")
	if err := os.Mkdir(subdirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(originalDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()
	if err := os.Chdir(workspaceDir); err != nil {
		t.Fatal(err)
	}
	selectorPath := filepath.Join(workspaceDir, ProjectSelectorFileName)
	missingManifestDir := filepath.Join(workspaceDir, "missing")
	if err := os.Mkdir(missingManifestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		data string
		want string
	}{
		{name: "empty project directory", data: "project_dir: ''\n", want: "requires a non-empty project_dir"},
		{name: "unknown field", data: "project_dir: ./app\nunknown: true\n", want: "field unknown not found"},
		{name: "missing target manifest", data: "project_dir: ./missing\n", want: ManifestFileName},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(selectorPath, []byte(test.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := DiscoverContext(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("DiscoverContext() error = %v, want substring %q", err, test.want)
			}
		})
	}
	if err := os.Chdir(subdirectory); err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverContext(); err == nil || !strings.Contains(err.Error(), ManifestFileName) {
		t.Fatalf("DiscoverContext() from child directory error = %v, want no-parent-search manifest error", err)
	}
}

func TestLoadReadsOPSManifestAndNormalizesCatalogSettings(t *testing.T) {
	projectDir := t.TempDir()
	manifestYAML := `project:
  name: sample
ops:
  version: 1
  adapter: sample
  setup:
    catalog:
      database:
        - postgresql
    settings:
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
	if len(manifest.OPS.Setup.Providers) != 1 || manifest.OPS.Setup.Providers[0].ID != "postgresql" {
		t.Fatalf("unexpected providers: %+v", manifest.OPS.Setup.Providers)
	}
	settings := make(map[string]Setting, len(manifest.OPS.Setup.Settings))
	for _, setting := range manifest.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	if len(settings) != 6 || !settings["DATABASE_URL"].Secret || !settings["DATABASE_URL"].Required || settings["DATA_DIR"].Required {
		t.Fatalf("unexpected settings: %+v", manifest.OPS.Setup.Settings)
	}
}

func TestLoadDefaultsOmittedSettingTypeAndRequired(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: setting-defaults
ops:
  version: 1
  adapter: sample
  setup:
    settings:
      - id: REQUIRED_STRING
      - id: OPTIONAL_STRING
        required: false
      - id: REQUIRED_BOOLEAN
        type: boolean
      - id: OPTIONAL_BOOLEAN
        type: boolean
        required: false
`)

	manifest, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	settings := make(map[string]Setting, len(manifest.OPS.Setup.Settings))
	for _, setting := range manifest.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	for id, want := range map[string]struct {
		typeValue SettingType
		required  bool
	}{
		"REQUIRED_STRING":  {typeValue: SettingString, required: true},
		"OPTIONAL_STRING":  {typeValue: SettingString, required: false},
		"REQUIRED_BOOLEAN": {typeValue: SettingBoolean, required: true},
		"OPTIONAL_BOOLEAN": {typeValue: SettingBoolean, required: false},
	} {
		got, exists := settings[id]
		if !exists || got.Type != want.typeValue || got.Required != want.required {
			t.Errorf("setting %q = %+v, want type %q and required=%t", id, got, want.typeValue, want.required)
		}
	}
}

func TestLoadDiagnosesExplicitRedundantSettingDefaults(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: setting-style
ops:
  version: 1
  adapter: sample
  setup:
    settings:
      - id: REDUNDANT
        type: string
        required: true
      - id: OPTIONAL
        required: false
      - id: BOOLEAN
        type: boolean
`)

	_, diagnostics, err := LoadContextWithDiagnostics(projectDir)
	if err != nil {
		t.Fatalf("LoadContextWithDiagnostics() error = %v", err)
	}
	if len(diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v, want only explicit string and required-true defaults", diagnostics)
	}
	if diagnostics[0].SettingID != "REDUNDANT" || diagnostics[0].Field != "type" || diagnostics[0].Value != "string" || diagnostics[0].Line == 0 {
		t.Errorf("first diagnostic = %+v, want the explicit string default with a source line", diagnostics[0])
	}
	if diagnostics[1].SettingID != "REDUNDANT" || diagnostics[1].Field != "required" || diagnostics[1].Value != "true" || diagnostics[1].Line == 0 {
		t.Errorf("second diagnostic = %+v, want the explicit required-true default with a source line", diagnostics[1])
	}
}

func TestLoadRejectsExplicitEmptySettingType(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: empty-setting-type
ops:
  version: 1
  adapter: sample
  setup:
    settings:
      - id: EMPTY_TYPE
        type: ""
        required: false
`)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), `setting "EMPTY_TYPE" has unsupported type ""`) {
		t.Fatalf("Load() error = %v, want explicit empty type rejected", err)
	}
}

func TestLoadReadsAndValidatesNativeMenu(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: native-sample
ops:
  version: 1
  native_menu:
    run: ["powershell.exe", "-NoProfile", "-File", "ops.ps1"]
`)

	manifest, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if manifest.OPS.NativeMenu == nil || len(manifest.OPS.NativeMenu.Run) != 4 || manifest.OPS.NativeMenu.Run[3] != "ops.ps1" {
		t.Fatalf("native menu = %+v, want configured PowerShell argument array", manifest.OPS.NativeMenu)
	}

	manifest.OPS.NativeMenu.Run = nil
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "between 1 and 64 arguments") {
		t.Fatalf("Validate() error = %v, want empty native menu command rejected", err)
	}
	manifest.OPS.NativeMenu.Run = []string{"powershell.exe", "line1\nline2"}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "control characters") {
		t.Fatalf("Validate() error = %v, want control characters rejected", err)
	}

	manifest.OPS.NativeMenu.Run = []string{"powershell.exe", "-File", "ops.ps1"}
	manifest.OPS.Adapter = "native-menu"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "omit ops.adapter") {
		t.Fatalf("Validate() error = %v, want native launcher rejected as adapter", err)
	}
}

func TestValidateRequiresAdapterWhenNativeMenuIsAbsent(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Adapter = ""
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "ops.adapter is required") {
		t.Fatalf("Validate() error = %v, want adapter required for adapter-backed projects", err)
	}
}

func TestLoadRejectsUnknownTopLevelSections(t *testing.T) {
	projectDir := t.TempDir()
	manifestYAML := `project:
  name: sample
sdk:
  generate_ts: true
deploy:
  registry: localhost:5000
ops:
  version: 1
  adapter: sample
  setup: {}
`
	writeManifest(t, projectDir, manifestYAML)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), `unknown top-level manifest field "sdk"`) {
		t.Fatalf("Load() error = %v, want ignored SDK/deploy sections rejected", err)
	}
}

func TestLoadRejectsUnknownProjectAndOPSFields(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: sample
  module: sample/module
ops:
  version: 1
  adapter: sample
  setup: {}
`)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "field module not found") {
		t.Fatalf("Load() error = %v, want unknown project field rejected", err)
	}

	writeManifest(t, projectDir, `project:
  name: sample
ops:
  version: 1
  adapter: sample
  setup: {}
  typo: true
`)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "field typo not found") {
		t.Fatalf("Load() error = %v, want unknown OPS field rejected", err)
	}
}

func TestLoadRejectsProjectOwnedProviderDefinitions(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: sample
ops:
  version: 1
  adapter: sample
  setup:
    providers:
      - id: custom
        name: Custom provider
        url: https://example.test/docs
`)
	if _, err := Load(projectDir); err == nil || !strings.Contains(err.Error(), "field providers not found") {
		t.Fatalf("Load() error = %v, want project-owned provider definitions rejected", err)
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

func TestValidateRejectsUnknownProviderAndInvalidCatalogCategory(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{ID: "APP_TOKEN", Type: SettingString, Provider: "missing"})
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("Validate() error = %v, want unknown provider error", err)
	}

	manifest = validManifest()
	manifest.OPS.Setup.Catalog["Invalid Category"] = catalogSelections("postgresql")
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "lowercase identifier") {
		t.Fatalf("Validate() error = %v, want invalid catalog category rejected", err)
	}
}

func TestValidateSupportsRepeatedTypedProviderInstances(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog["login"] = catalogSelections("google")
	manifest.OPS.Setup.Catalog["ai"] = catalogSelections("openai-compatible", "openai-compatible")
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "GOOGLE_REDIRECT_URL", Label: "Google redirect URL", Type: SettingURL, Provider: "google"},
		Setting{ID: "OPENAI_PRIMARY_KEY", Label: "Primary endpoint API key", Type: SettingString, Secret: true, Provider: "openai_compatible_1"},
		Setting{ID: "OPENAI_SECONDARY_URL", Label: "Secondary endpoint URL", Type: SettingURL, Provider: "openai_compatible_2"},
	)
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want repeated provider type accepted", err)
	}
}

func TestValidateRejectsDuplicateIDsAcrossManifestSections(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Catalog["database"] = append(manifest.OPS.Setup.Catalog["database"],
		prefixedCatalogSelection("postgresql", "AUTH_"),
		prefixedCatalogSelection("postgresql", "AUTH_"),
	)
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "duplicate provider instance") {
		t.Fatalf("Validate() error = %v, want duplicate catalog provider selection error", err)
	}

	manifest = validManifest()
	manifest.OPS.Setup.Settings[0].ID = "postgresql"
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
		{name: "optional blank enum", setting: Setting{Label: "Log level", Type: SettingString, Enum: []string{"debug", "info"}}, value: "", wantErr: false},
		{name: "required blank enum", setting: Setting{Label: "Log level", Type: SettingString, Required: true, Enum: []string{"debug", "info"}}, value: "", wantErr: true},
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

func TestSettingFormatConstraintIsLoadedAndValidatedWithoutEchoingValues(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: format-validation
ops:
  version: 1
  adapter: sample
  setup:
    settings:
      - id: BACKUP_KEY
        label: Backup key
        type: string
        required: true
        secret: true
        format: 64 hexadecimal characters (32 bytes)
        pattern: '[0-9A-Fa-f]{64}'
`)
	manifest, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	setting := manifest.OPS.Setup.Settings[0]
	if setting.Format != "64 hexadecimal characters (32 bytes)" || setting.Pattern != "[0-9A-Fa-f]{64}" {
		t.Fatalf("loaded format constraint = (%q, %q), want the declared guidance and pattern", setting.Format, setting.Pattern)
	}
	if err := ValidateValue(setting, strings.Repeat("a", 64)); err != nil {
		t.Fatalf("ValidateValue(valid key) error = %v", err)
	}
	for _, value := range []string{strings.Repeat("a", 63), strings.Repeat("g", 64), strings.Repeat("a", 65)} {
		err := ValidateValue(setting, value)
		if err == nil || !strings.Contains(err.Error(), setting.Format) {
			t.Errorf("ValidateValue(invalid key) error = %v, want format guidance %q", err, setting.Format)
		}
		if err != nil && strings.Contains(err.Error(), value) {
			t.Errorf("validation error exposed the submitted secret value: %v", err)
		}
	}
}

func TestValidateRejectsIncompleteOrInvalidSettingFormatConstraints(t *testing.T) {
	for _, test := range []struct {
		name    string
		setting Setting
		wantErr string
	}{
		{name: "missing pattern", setting: Setting{ID: "KEY", Label: "Key", Type: SettingString, Format: "64 hexadecimal characters"}, wantErr: "both format and pattern"},
		{name: "missing guidance", setting: Setting{ID: "KEY", Label: "Key", Type: SettingString, Pattern: "[0-9a-f]{64}"}, wantErr: "both format and pattern"},
		{name: "invalid pattern", setting: Setting{ID: "KEY", Label: "Key", Type: SettingString, Format: "hexadecimal", Pattern: "["}, wantErr: "invalid format pattern"},
		{name: "non-string type", setting: Setting{ID: "KEY", Label: "Key", Type: SettingInteger, Format: "hexadecimal", Pattern: "[0-9a-f]+"}, wantErr: "only supported for string settings"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := validManifest()
			manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, test.setting)
			if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Validate() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}
}

func TestValidateSettingEnumAndDefaults(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "LOG_LEVEL", Label: "Log level", Type: SettingString,
		Enum: []string{"debug", "info", "warn"}, Default: "info",
	})
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want valid enum and member default accepted", err)
	}

	setting := manifest.OPS.Setup.Settings[len(manifest.OPS.Setup.Settings)-1]
	if err := ValidateValue(setting, "warn"); err != nil {
		t.Fatalf("ValidateValue() error = %v, want enum member accepted", err)
	}
	if err := ValidateValue(setting, "INFO"); err == nil {
		t.Fatal("ValidateValue() accepted nonmember value; enum matching must be exact")
	}

	manifest.OPS.Setup.Settings[len(manifest.OPS.Setup.Settings)-1].Default = "trace"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "invalid default value") {
		t.Fatalf("Validate() error = %v, want nonmember default rejected", err)
	}
}

func TestValidateRemoteBasePathDefaultTemplates(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "DATA_DIR", Label: "Data directory", Type: SettingString,
		DefaultTemplate: "{remote_base_path}/shared/data",
	})
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want remote-base default template accepted", err)
	}
	encoded, err := yaml.Marshal(manifest)
	if err != nil {
		t.Fatalf("yaml.Marshal() error = %v", err)
	}
	decoded, err := decodeManifest(encoded)
	if err != nil {
		t.Fatalf("decodeManifest() error = %v", err)
	}
	if got := decoded.OPS.Setup.Settings[len(decoded.OPS.Setup.Settings)-1].DefaultTemplate; got != "{remote_base_path}/shared/data" {
		t.Fatalf("decoded default_template = %q, want remote-base path template", got)
	}

	tests := []struct {
		name    string
		setting Setting
		wantErr string
	}{
		{
			name:    "static and templated defaults",
			setting: Setting{ID: "DATA_DIR", Label: "Data directory", Type: SettingString, Default: "/srv/app/shared/data", DefaultTemplate: "{remote_base_path}/shared/data"},
			wantErr: "either default or default_template",
		},
		{
			name:    "path traversal",
			setting: Setting{ID: "DATA_DIR", Label: "Data directory", Type: SettingString, DefaultTemplate: "{remote_base_path}/../public/data"},
			wantErr: "invalid default_template",
		},
		{
			name:    "unknown placeholder",
			setting: Setting{ID: "DATA_DIR", Label: "Data directory", Type: SettingString, DefaultTemplate: "{target_root}/shared/data"},
			wantErr: "invalid default_template",
		},
		{
			name:    "secret setting",
			setting: Setting{ID: "DATA_DIR", Label: "Data directory", Type: SettingString, Secret: true, DefaultTemplate: "{remote_base_path}/shared/data"},
			wantErr: "non-secret string setting",
		},
		{
			name:    "non-string setting",
			setting: Setting{ID: "DATA_DIR", Label: "Data directory", Type: SettingBoolean, DefaultTemplate: "{remote_base_path}/shared/data"},
			wantErr: "non-secret string setting",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := deploymentTestManifest()
			candidate.OPS.Setup.Settings = append(candidate.OPS.Setup.Settings, test.setting)
			if err := Validate(candidate); err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Validate() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}

	manifest = validManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "DATA_DIR", Label: "Data directory", Type: SettingString,
		DefaultTemplate: "{remote_base_path}/shared/data",
	})
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "requires ops.adapter: vps and ops.deployment") {
		t.Fatalf("Validate(non-VPS) error = %v, want VPS deployment requirement", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "DATA_DIR", Label: "Data directory", Type: SettingString,
		DefaultTemplate: "{remote_base_path}/shared/data",
	})
	manifest.OPS.Deployment.BuildEnvironment = []BuildEnvironmentBinding{{Name: "DATA_DIR", Setting: "DATA_DIR"}}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "target-relative default_template") {
		t.Fatalf("Validate(build binding) error = %v, want target-relative build default rejection", err)
	}
}

func TestValidateRejectsInvalidSettingEnums(t *testing.T) {
	tests := []struct {
		name    string
		setting Setting
		wantErr string
	}{
		{name: "non-string type", setting: Setting{ID: "MODE", Label: "Mode", Type: SettingBoolean, Enum: []string{"true"}}, wantErr: "only supported for string"},
		{name: "empty list", setting: Setting{ID: "MODE", Label: "Mode", Type: SettingString, Enum: []string{}}, wantErr: "must not be empty"},
		{name: "blank member", setting: Setting{ID: "MODE", Label: "Mode", Type: SettingString, Enum: []string{" "}}, wantErr: "non-blank"},
		{name: "control character", setting: Setting{ID: "MODE", Label: "Mode", Type: SettingString, Enum: []string{"line\nbreak"}}, wantErr: "control characters"},
		{name: "duplicate member", setting: Setting{ID: "MODE", Label: "Mode", Type: SettingString, Enum: []string{"one", "one"}}, wantErr: "duplicate member"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manifest := validManifest()
			manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, test.setting)
			if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Validate() error = %v, want substring %q", err, test.wantErr)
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

func TestValidateSupportsNonSecretDefaultsAndConditionalRequirements(t *testing.T) {
	manifest := validManifest()
	manifest.Project.SecretNamespace = "nflow_backend_demo"
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "TURNSTILE_ENABLED", Label: "Turnstile enabled", Type: SettingBoolean, Default: "true"},
		Setting{ID: "TURNSTILE_SECRET", Label: "Turnstile secret", Type: SettingString, Secret: true, RequiredWhen: &SettingCondition{Setting: "TURNSTILE_ENABLED", Equals: "true"}},
	)
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want conditional setup metadata accepted", err)
	}

	manifest.OPS.Setup.Defaults = map[string]string{"DATABASE_URL": "not-allowed"}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "cannot set secret") {
		t.Fatalf("Validate() error = %v, want secret default rejection", err)
	}

	manifest = validManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "TURNSTILE_ENABLED", Label: "Turnstile enabled", Type: SettingBoolean, Default: "true"},
		Setting{ID: "TURNSTILE_SECRET", Label: "Turnstile secret", Type: SettingString, RequiredWhen: &SettingCondition{Setting: "MISSING", Equals: "true"}},
	)
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "reference a different declared setting") {
		t.Fatalf("Validate() error = %v, want unknown conditional setting rejection", err)
	}
}

func TestValidateSetupValuesUsesConditionalRequirednessAndProposedToggle(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "TURNSTILE_ENABLED", Label: "Turnstile enabled", Type: SettingBoolean, Default: "true"},
		Setting{ID: "TURNSTILE_SECRET", Label: "Turnstile secret", Type: SettingString, Secret: true, RequiredWhen: &SettingCondition{Setting: "TURNSTILE_ENABLED", Equals: "true"}},
	)
	checks := []Check{
		{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		{ID: "TURNSTILE_ENABLED", Status: CheckReady},
		{ID: "TURNSTILE_SECRET", Status: CheckMissing, Required: true},
	}
	off := SetupValues{
		"TURNSTILE_ENABLED": {Action: SetupSet, Value: "false"},
		"TURNSTILE_SECRET":  {Action: SetupClear},
	}
	if err := ValidateSetupValues(manifest, off, checks); err != nil {
		t.Fatalf("ValidateSetupValues(disabled) error = %v, want disabled challenge to permit clearing its key", err)
	}
	on := SetupValues{"TURNSTILE_ENABLED": {Action: SetupSet, Value: "true"}}
	if err := ValidateSetupValues(manifest, on, checks); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("ValidateSetupValues(enabled) error = %v, want missing conditional secret to block keep", err)
	}
	if err := ValidateChecks(manifest, checks[:2]); err == nil || !strings.Contains(err.Error(), "conditional setting") {
		t.Fatalf("ValidateChecks() error = %v, want readiness check required for conditional setting", err)
	}
}

func writeManifest(t *testing.T, projectDir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(projectDir, ManifestFileName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func validManifest() Manifest {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "sample"},
		OPS: OPSMetadata{
			Version: ManifestVersion,
			Adapter: "sample",
			Setup: SetupSpec{
				Catalog: ProviderCatalogSpec{"database": catalogSelections("postgresql")},
			},
		},
	}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		panic(err)
	}
	return normalized
}

func TestLoadAcceptsFormatPatternAndSecretGenerator(t *testing.T) {
	projectDir := t.TempDir()
	writeManifest(t, projectDir, `project:
  name: generator-test
ops:
  version: 1
  adapter: sample
  setup:
    settings:
      - id: BACKUP_KEY
        type: string
        required: true
        secret: true
        format: 64 lowercase hexadecimal characters
        pattern: '^[0-9a-f]{64}$'
        generate:
          encoding: hex
          bytes: 32
`)
	manifest, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	setting := manifest.OPS.Setup.Settings[0]
	if setting.Format != "64 lowercase hexadecimal characters" || setting.Pattern != `^[0-9a-f]{64}$` {
		t.Fatalf("setting format metadata = %+v", setting)
	}
	if setting.Generate == nil || setting.Generate.Encoding != "hex" || setting.Generate.Bytes != 32 {
		t.Fatalf("setting generator = %+v, want 32-byte hex generator", setting.Generate)
	}
}
