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
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment,
		EnvironmentBinding{Name: "PUBLIC_ORIGIN", Setting: "PUBLIC_URL"},
		EnvironmentBinding{Name: "PAYMENT_API_KEY", Setting: "PAYMENT_SECRET"},
		EnvironmentBinding{Name: "APP_RUN_MODE", Setting: "RUN_MODE"},
		EnvironmentBinding{Name: "UPLOAD_DIR", Setting: "TARGET_DATA_DIR"},
	)
	manifest.OPS.Deployment.EnvironmentValues = map[string]string{"APP_ENV": "production"}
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
		"APP_ENV=\"\"\n",
		"DATABASE_URL=\"\"\n",
		"PAYMENT_API_KEY=\"\"\n",
		"PUBLIC_ORIGIN=\"https://app.example.test\"\n",
		"APP_RUN_MODE=\"production\"\n",
		"UPLOAD_DIR=\"\"\n",
		"REDIS_URL=\"\"\n",
		"Secret value omitted; set it locally.",
		"Target-specific default is resolved by OPS for the selected profile.",
		"Value omitted because environment_values has no secret classification.",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("environment example is missing %q:\n%s", expected, text)
		}
	}
	for _, excluded := range []string{"PUBLIC_BUILD_FLAG", "OTEL_AUTH", "APP_ENV=\"production\""} {
		if strings.Contains(text, excluded) {
			t.Errorf("environment example unexpectedly contains %q:\n%s", excluded, text)
		}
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
