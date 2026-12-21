package project

import (
	"strings"
	"testing"
)

func TestRenderEnvironmentExampleUsesRuntimeBindingsAndSafeDefaults(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "PUBLIC_URL", Label: "Public URL", Type: SettingURL, Required: true, Default: "https://app.example.test"},
		Setting{ID: "PAYMENT_SECRET", Label: "Payment secret", Type: SettingString, Required: true, Secret: true},
		Setting{ID: "RUN_MODE", Label: "Run mode", Type: SettingString, Required: false, Default: "production"},
		Setting{ID: "TARGET_DATA_DIR", Label: "Target data directory", Type: SettingString, Required: false, DefaultTemplate: "{remote_base_path}/shared/data"},
	)
	manifest.OPS.Setup.Catalog = ProviderCatalogSpec{"payments": catalogSelections("stripe")}
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment,
		EnvironmentBinding{Name: "PUBLIC_ORIGIN", Setting: "PUBLIC_URL"},
		EnvironmentBinding{Name: "PAYMENT_API_KEY", Setting: "PAYMENT_SECRET"},
		EnvironmentBinding{Name: "APP_RUN_MODE", Setting: "RUN_MODE"},
		EnvironmentBinding{Name: "UPLOAD_DIR", Setting: "TARGET_DATA_DIR"},
	)
	manifest.OPS.Deployment.EnvironmentValues = map[string]string{"APP_ENV": "production"}
	manifest.OPS.Deployment.environmentValuesOrder = []string{"APP_ENV"}
	manifest.OPS.Deployment.BuildEnvironmentValues = map[string]string{"PUBLIC_BUILD_FLAG": "true"}

	first, err := RenderEnvironmentExample(manifest)
	if err != nil {
		t.Fatalf("RenderEnvironmentExample() error = %v", err)
	}
	second, err := RenderEnvironmentExample(manifest)
	if err != nil {
		t.Fatalf("second RenderEnvironmentExample() error = %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("environment example is not deterministic:\n%s\n---\n%s", first, second)
	}

	text := string(first)
	for _, expected := range []string{
		"DATABASE_URL=\"\" # required\n",
		"PUBLIC_ORIGIN=\"https://app.example.test\"\n",
		"PAYMENT_API_KEY=\"\" # required\n",
		"APP_RUN_MODE=\"production\"\n",
		"UPLOAD_DIR=\"\"\n",
		"APP_ENV=\"\"\n",
		"REDIS_URL=\"\"\n",
		"# Payments\n",
		"Target-specific default is resolved by OPS for the selected profile.",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("environment example is missing %q:\n%s", expected, text)
		}
	}
	for _, omitted := range []string{
		"Secret value omitted; set it locally.",
		"Value omitted because environment_values has no secret classification.",
		"# Secret setup values are blank",
	} {
		if strings.Contains(text, omitted) {
			t.Errorf("environment example contains an omission comment %q:\n%s", omitted, text)
		}
	}
	for _, excluded := range []string{"PUBLIC_BUILD_FLAG", "OTEL_AUTH", "APP_ENV=\"production\""} {
		if strings.Contains(text, excluded) {
			t.Errorf("environment example unexpectedly contains %q:\n%s", excluded, text)
		}
	}
	assertEnvironmentExampleOrder(t, text, []string{
		"APP_ENV=", "DATABASE_URL=", "PUBLIC_ORIGIN=", "PAYMENT_API_KEY=", "APP_RUN_MODE=", "UPLOAD_DIR=", "STRIPE_PUBLIC_KEY=", "REDIS_URL=",
	})
	if strings.Index(text, "APP_ENV=") > strings.Index(text, "# Payments\n") {
		t.Errorf("APP_ENV should precede provider category headings:\n%s", text)
	}
	if strings.Index(text, "UPLOAD_DIR=") > strings.Index(text, "# Payments\n") {
		t.Errorf("application settings should precede provider category headings:\n%s", text)
	}
	if got := strings.Count(text, "# Payments\n"); got != 1 {
		t.Errorf("Payments heading count = %d, want one:\n%s", got, text)
	}
	if strings.Index(text, "# Payments\n") > strings.Index(text, "STRIPE_PUBLIC_KEY=") {
		t.Errorf("Payments heading should precede catalog fields:\n%s", text)
	}
}

func TestRenderEnvironmentExamplePreservesCatalogAndSettingOrder(t *testing.T) {
	manifestYAML := `project:
  name: env-order
ops:
  version: 1
  adapter: vps
  setup:
    catalog:
      payments:
        - stripe
      database:
        - postgresql
    settings:
      - id: ZULU
        type: string
        required: false
      - id: ALPHA
        type: string
        required: true
  deployment:
    version: 1
    driver: vps
    profile: production
    artifact:
      path: dist
    runtime:
      kind: systemd
    environment:
      - name: ZULU
        setting: ZULU
      - name: ALPHA
        setting: ALPHA
      - name: PRIMARY_DATABASE_URL
        setting: DATABASE_URL
    environment_values:
      ZULU_TRACKED: sample
      ALPHA_TRACKED: sample
    health:
      kind: liveness
      path: /health
      timeout_seconds: 5
`
	manifest, err := decodeManifest([]byte(manifestYAML))
	if err != nil {
		t.Fatalf("decodeManifest() error = %v", err)
	}
	output, err := RenderEnvironmentExample(manifest)
	if err != nil {
		t.Fatalf("RenderEnvironmentExample() error = %v", err)
	}
	text := string(output)
	assertEnvironmentExampleOrder(t, text, []string{
		"ZULU=", "ALPHA=", "STRIPE_PUBLIC_KEY=", "PRIMARY_DATABASE_URL=", "ZULU_TRACKED=", "ALPHA_TRACKED=",
	})
	if !strings.Contains(text, "PRIMARY_DATABASE_URL=\"\" # required\n") {
		t.Errorf("blank required provider binding is missing inline marker:\n%s", text)
	}
	if !strings.Contains(text, "ALPHA=\"\" # required\n") {
		t.Errorf("blank required app setting is missing inline marker:\n%s", text)
	}
	for _, section := range []string{"# Payments\n", "# Database\n"} {
		if got := strings.Count(text, section); got != 1 {
			t.Errorf("heading %q count = %d, want one:\n%s", section, got, text)
		}
	}
	if strings.Index(text, "# Payments\n") > strings.Index(text, "# Database\n") {
		t.Errorf("provider categories do not follow setup.catalog declaration order:\n%s", text)
	}
	if strings.Index(text, "ALPHA=") > strings.Index(text, "# Payments\n") {
		t.Errorf("app settings should precede provider catalog sections:\n%s", text)
	}
	if strings.Contains(text, "\nDATABASE_URL=\"\"") {
		t.Errorf("renamed provider binding was emitted a second time under its catalog field name:\n%s", text)
	}
	if strings.Contains(text, "ZULU_TRACKED=\"sample\"") || strings.Contains(text, "ALPHA_TRACKED=\"sample\"") {
		t.Errorf("environment_values data must remain blank in the example:\n%s", text)
	}
}

func TestRenderEnvironmentExampleAnnotatesEnumValues(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "APP_ENV", Label: "Application environment", Type: SettingString,
		Default: "prod", Enum: []string{"prod", "dev"},
	})
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment,
		EnvironmentBinding{Name: "APP_ENV", Setting: "APP_ENV"},
	)

	output, err := RenderEnvironmentExample(manifest)
	if err != nil {
		t.Fatalf("RenderEnvironmentExample() error = %v", err)
	}
	if !strings.Contains(string(output), "APP_ENV=\"prod\" # prod, dev\n") {
		t.Fatalf("enum setting did not include its default and allowed values:\n%s", output)
	}
}

func TestRenderEnvironmentExampleRejectsSecretDefaults(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings[0].Default = "private-secret-value"
	output, err := RenderEnvironmentExample(manifest)
	if err == nil || !strings.Contains(err.Error(), "must not declare a default because it is secret") {
		t.Fatalf("RenderEnvironmentExample() error = %v, want secret default rejection", err)
	}
	if strings.Contains(string(output), "private-secret-value") {
		t.Fatalf("environment example contains a rejected secret value: %s", output)
	}
}

func TestRenderEnvironmentExampleRequiresDeclaredRuntimeEnvironment(t *testing.T) {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "sample"},
		OPS:     OPSMetadata{Version: ManifestVersion, Adapter: "sample"},
	}
	if _, err := RenderEnvironmentExample(manifest); err == nil || !strings.Contains(err.Error(), "does not declare ops.deployment") {
		t.Fatalf("RenderEnvironmentExample() error = %v, want missing deployment guidance", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.Environment = nil
	manifest.OPS.Deployment.EnvironmentValues = nil
	manifest.OPS.Deployment.RedisACL = nil
	if _, err := RenderEnvironmentExample(manifest); err == nil || !strings.Contains(err.Error(), "no runtime environment variables") {
		t.Fatalf("RenderEnvironmentExample() error = %v, want missing runtime variables guidance", err)
	}
}

func assertEnvironmentExampleOrder(t *testing.T, text string, names []string) {
	t.Helper()
	previous := -1
	for _, name := range names {
		position := strings.Index(text, name)
		if position < 0 {
			t.Fatalf("environment example is missing %q:\n%s", name, text)
		}
		if position <= previous {
			t.Errorf("manifest order was not preserved at %q:\n%s", name, text)
		}
		previous = position
	}
}

func TestEnvironmentExampleShowsPlaceholderCommentWithoutSettingSecretDefault(t *testing.T) {
	manifest := deploymentTestManifest()
	const example = "postgres://postgres_user:password@localhost:5432/postgres_db?sslmode=disable"
	manifest.OPS.Setup.Settings[0].Example = example

	output, err := RenderEnvironmentExample(manifest)
	if err != nil {
		t.Fatalf("RenderEnvironmentExample() error = %v", err)
	}
	text := string(output)
	wantComment := "# Example placeholder (replace placeholders; not active): " + example
	if !strings.Contains(text, wantComment) {
		t.Fatalf("environment example is missing the documented placeholder comment %q:\n%s", wantComment, text)
	}
	if !strings.Contains(text, "DATABASE_URL=\"\" # required") {
		t.Fatalf("example placeholder must not become an active secret value:\n%s", text)
	}
	if strings.Contains(text, "DATABASE_URL=\"postgres://") {
		t.Fatalf("environment example contains an active database URL:\n%s", text)
	}
}
