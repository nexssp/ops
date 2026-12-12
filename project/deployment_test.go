package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateDeploymentSupportsProjectScopedVPSFeatures(t *testing.T) {
	manifest := deploymentTestManifest()
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	manifest.OPS.Deployment.RedisACL.KeyPattern = "~*"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "key_pattern") {
		t.Fatalf("Validate() error = %v, want scoped Redis key-pattern error", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL.AllowCommands = []string{"+@all"}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "explicit positive command rules") {
		t.Fatalf("Validate() error = %v, want explicit command allowlist error", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL.AllowCommands = []string{"+acl"}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("Validate() error = %v, want dangerous Redis command rejection", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.Observability.BestEffort = false
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "best-effort") {
		t.Fatalf("Validate() error = %v, want best-effort requirement", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.Runtime.EnvironmentFileLink = "../.env"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "environment_file_link") {
		t.Fatalf("Validate() error = %v, want unsafe runtime link rejection", err)
	}
}

func TestTargetProfileAcceptsVersionedPHPServiceAndScopedEnvironmentAccess(t *testing.T) {
	profiles := testTargetProfiles()
	profile := profiles.Profiles["production"]
	binding := profile.Projects["project-example"]
	binding.Service = "php8.4-fpm.service"
	binding.EnvironmentFile = "/etc/project-example.env"
	binding.EnvironmentFileMode = "0640"
	binding.EnvironmentFileGroup = "www-data"
	profile.Projects["project-example"] = binding
	profiles.Profiles["production"] = profile
	if err := ValidateTargetProfiles(profiles); err != nil {
		t.Fatalf("ValidateTargetProfiles() error = %v, want versioned service and group-readable env file accepted", err)
	}

	binding.EnvironmentFileMode = "0644"
	profile.Projects["project-example"] = binding
	profiles.Profiles["production"] = profile
	if err := ValidateTargetProfiles(profiles); err == nil {
		t.Fatal("ValidateTargetProfiles() error = nil, want world-readable environment file mode rejection")
	}
}

func TestSaveAndLoadTargetProfilesUsePrivatePermissions(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(directory, "targets.yml")
	profiles := testTargetProfiles()
	if err := SaveTargetProfiles(filePath, profiles); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("target profile mode = %04o, want 0600", info.Mode().Perm())
	}
	loaded, err := LoadTargetProfiles(filePath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	if loaded.Profiles["production"].OpenObserve.AuthSecretRef != "OTEL_AUTH" {
		t.Fatalf("OpenObserve auth reference was not preserved: %+v", loaded.Profiles["production"].OpenObserve)
	}
}

func TestLoadTargetProfilesRejectsInsecureModesAndSymlinks(t *testing.T) {
	directory := t.TempDir()
	filePath := filepath.Join(directory, "targets.yml")
	payload := []byte("version: 1\nprofiles: {}\n")
	if err := os.WriteFile(filePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTargetProfiles(filePath); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("LoadTargetProfiles() error = %v, want private-mode rejection", err)
	}
	if err := os.Chmod(filePath, 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(directory, "linked.yml")
	if err := os.Symlink(filePath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTargetProfiles(linkPath); err == nil || !strings.Contains(err.Error(), "non-symlink") {
		t.Fatalf("LoadTargetProfiles() error = %v, want symlink rejection", err)
	}
}

func TestTargetKeyringNamespacesAreProfileScoped(t *testing.T) {
	backend := newFakeKeyring()
	first, err := newTargetSecretStoreWithBackend("production", backend)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newTargetSecretStoreWithBackend("staging", backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Set(context.Background(), "OTEL_AUTH", "first-private-value"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := second.Get(context.Background(), "OTEL_AUTH"); err != nil || found {
		t.Fatalf("other profile read = (found %t, error %v), want isolated value", found, err)
	}
}

func TestPackageArtifactIncludesOnlyDeclaredFilesAndExclusions(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectDir, "dist", "private"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "dist", "app"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "dist", "private", "secret.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive, err := packageArtifact(projectDir, ArtifactSpec{Path: "dist", Exclude: []string{"dist/private"}})
	if err != nil {
		t.Fatalf("packageArtifact() error = %v", err)
	}
	defer clear(archive)
	compressor, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(compressor)
	var names []string
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
	}
	if err := compressor.Close(); err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "app" {
		t.Fatalf("archive entries = %v, want only app at the release root", names)
	}
}

func TestPackageArtifactRejectsSymlinks(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(projectDir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(projectDir, "dist", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := packageArtifact(projectDir, ArtifactSpec{Path: "dist"}); err == nil {
		t.Fatal("packageArtifact() error = nil, want symlink rejection")
	}
}

func TestPackageArtifactRejectsOversizedFilesBeforeReadingThem(t *testing.T) {
	projectDir := t.TempDir()
	artifactDir := filepath.Join(projectDir, "dist")
	if err := os.Mkdir(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(artifactDir, "oversized"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxDeploymentArtifactBytes + 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := packageArtifact(projectDir, ArtifactSpec{Path: "dist"}); err == nil {
		t.Fatal("packageArtifact() error = nil, want bounded-size rejection")
	}
}

func TestRemoteEnvironmentEncodingDoesNotPutSecretsInRemoteArguments(t *testing.T) {
	secret := "collector-secret-value"
	encoded, err := encodeRemoteEnvironment(map[string]string{"OTEL_HEADERS": secret}, []byte("trailing-payload\n"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("remote stdin framing contains the plain secret")
	}
	want := "OTEL_HEADERS=" + base64.StdEncoding.EncodeToString([]byte(secret)) + "\n\ntrailing-payload\n"
	if string(encoded) != want {
		t.Fatalf("remote stdin framing = %q, want %q", encoded, want)
	}
}

func TestEnvironmentFileQuotesSpecialCharactersAndRejectsControlCharacters(t *testing.T) {
	value := `postgres://user:pass"word\tail`
	encoded, err := environmentFile(map[string]string{"DATABASE_URL": value})
	if err != nil {
		t.Fatal(err)
	}
	want := "DATABASE_URL=\"postgres://user:pass\\\"word\\\\tail\"\n"
	if string(encoded) != want {
		t.Fatalf("environmentFile() = %q, want %q", encoded, want)
	}
	if _, err := environmentFile(map[string]string{"DATABASE_URL": "line1\nline2"}); err == nil {
		t.Fatal("environmentFile() error = nil, want control-character rejection")
	}
}

func TestProvisionRedisACLDispatchesWithAbsoluteWorkingDirectory(t *testing.T) {
	sshPath := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	profile := VPSProfile{
		SSH:   VPSSSHConfig{Host: "ssh.example.invalid", User: "deploy", Port: 22},
		Redis: &VPSRedisTarget{Host: "redis.example.invalid", Port: 6380, AdminUser: "ops-provisioner"},
	}
	spec := RedisACLSpec{Username: "project-example", KeyPattern: "~project-example:*", AllowCommands: []string{"+get", "+set"}}
	if err := driver.provisionRedisACL(context.Background(), profile, spec, "admin-secret", "project-secret"); err != nil {
		t.Fatalf("provisionRedisACL() error = %v", err)
	}
}

func TestRecoveryFailureIsReturnedToTheCaller(t *testing.T) {
	sshPath := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	binding := VPSProjectTarget{Service: "project-example.service"}
	pointerRestored, err := driver.recoverRuntime(
		context.Background(),
		VPSSSHConfig{Host: "ssh.example.invalid", User: "deploy", Port: 22},
		RuntimeSpec{Kind: "systemd"},
		binding,
		"/srv/apps/project-example/current",
		"/srv/apps/project-example/releases/20261212T092200Z-a1b2c3d4",
		"",
		false,
	)
	if pointerRestored {
		t.Fatal("recoverRuntime() pointerRestored = true, want false")
	}
	adapterErr, ok := err.(AdapterError)
	if !ok || adapterErr.Code != "recovery_failed" {
		t.Fatalf("recoverRuntime() error = %v, want recovery_failed", err)
	}
}

func TestVPSExampleManifestsValidate(t *testing.T) {
	for _, directory := range []string{"../examples/vps/go", "../examples/vps/php", "../examples/vps/nflow"} {
		t.Run(filepath.Base(directory), func(t *testing.T) {
			if _, err := LoadContext(directory); err != nil {
				t.Fatalf("LoadContext(%q) error = %v", directory, err)
			}
		})
	}
}

func deploymentTestManifest() Manifest {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "project-example"},
		OPS: OPSMetadata{
			Version: ManifestVersion,
			Adapter: "vps",
			Setup: SetupSpec{
				Settings: []Setting{
					{ID: "DATABASE_URL", Label: "Database URL", Type: SettingString, Required: true, Secret: true},
					{ID: "REDIS_ADMIN", Label: "Redis provisioning credential", Type: SettingString, Required: true, Secret: true},
					{ID: "OTEL_AUTH", Label: "OpenObserve auth header", Type: SettingString, Required: false, Secret: true},
				},
			},
		},
	}
	manifest.OPS.Deployment = &DeploymentSpec{
		Version:  DeploymentSchemaVersion,
		Driver:   "vps",
		Profile:  "production",
		Artifact: ArtifactSpec{Path: "dist", Exclude: []string{"dist/private"}},
		Build:    []CommandSpec{{Run: []string{"go", "build", "-o", "dist/app", "./cmd/app"}, Dir: "."}},
		Runtime:  RuntimeSpec{Kind: "systemd"},
		Environment: []EnvironmentBinding{
			{Name: "DATABASE_URL", Setting: "DATABASE_URL"},
		},
		Health: HealthCheckSpec{Kind: "readiness", Path: "/health/ready", TimeoutSeconds: 5},
		Hooks: LifecycleHooks{
			BeforeActivate: []CommandSpec{{Run: []string{"nflow", "run", "migrate.nflow"}}},
			Backup:         &CommandSpec{Run: []string{"./ops/backup.sh"}},
		},
		Observability: OpenObserveSpec{Provider: "openobserve", BestEffort: true},
		RedisACL: &RedisACLSpec{
			Username:           "project-example",
			KeyPattern:         "~example:*",
			AllowCommands:      []string{"+get", "+set"},
			AdminSecretSetting: "REDIS_ADMIN",
			PasswordKey:        "REDIS_PASSWORD",
			ConnectionEnv:      "REDIS_URL",
		},
	}
	return manifest
}

func testTargetProfiles() TargetProfilesFile {
	return TargetProfilesFile{
		Version: TargetProfilesVersion,
		Profiles: map[string]VPSProfile{
			"production": {
				SSH: VPSSSHConfig{Host: "ops.example.invalid", User: "deploy-user", Port: 22},
				Projects: map[string]VPSProjectTarget{
					"project-example": {Root: "/srv/projects/example", Service: "project-example.service", EnvironmentFile: "/etc/project-example.env", HealthBaseURL: "https://project-example.example.invalid"},
				},
				Redis:       &VPSRedisTarget{Host: "redis.example.invalid", Port: 6380, AdminUser: "ops-provisioner", TLS: true, Database: 2},
				OpenObserve: &OpenObserveTarget{Endpoint: "https://observe.example.invalid/api/default", AuthSecretRef: "OTEL_AUTH"},
			},
		},
	}
}
