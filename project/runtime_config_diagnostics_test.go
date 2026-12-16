package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeValuesNamesMissingVariableAndSelectedProfile(t *testing.T) {
	manifest := deploymentTestManifest()
	project := ProjectContext{Dir: t.TempDir(), Manifest: manifest}
	profile := testTargetProfiles().Profiles["production"]
	_, err := (SharedVPSAdapter{}).runtimeValues(context.Background(), project, newMemorySecretStore(), profile, "production")
	if err == nil {
		t.Fatal("runtimeValues() error = nil, want missing required DATABASE_URL")
	}
	for _, want := range []string{"DATABASE_URL", "production", "nexssops setup", "before deploying"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("runtimeValues() error = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "configured value redacted") {
		t.Fatalf("missing-setting diagnostic should not include a configured value: %q", err)
	}
}

func TestProfiledReadableSettingsAreIsolatedByProjectAndProfile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	manifest := deploymentTestManifest()
	first := testProjectContext(t, manifest)
	secondManifest := manifest
	secondManifest.Project.Name = "other-project"
	second := testProjectContext(t, secondManifest)
	paths := make([]string, 0, 3)
	for _, item := range []struct {
		project ProjectContext
		profile string
	}{{first, "production"}, {first, "staging"}, {second, "production"}} {
		settingsPath, err := DefaultReadableSettingsPathForProfile(item.project, item.profile)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, settingsPath)
	}
	if paths[0] == paths[1] || paths[0] == paths[2] || paths[1] == paths[2] {
		t.Fatalf("profiled settings paths are not unique: %q", paths)
	}
	production, err := NewReadableSettingsStore(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Set(context.Background(), "PUBLIC_URL", "https://production.example.test"); err != nil {
		t.Fatal(err)
	}
	for _, settingsPath := range paths[1:] {
		store, err := NewReadableSettingsStore(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		if value, found, err := store.Get(context.Background(), "PUBLIC_URL"); err != nil || found {
			t.Fatalf("isolated settings store read PUBLIC_URL=(%q,%t,%v)", value, found, err)
		}
	}
	info, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("profile settings file mode = %v, want 0600", info.Mode().Perm())
	}
}
