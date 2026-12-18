package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestValidateDeploymentSupportsProjectScopedVPSFeatures(t *testing.T) {
	manifest := deploymentTestManifest()
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	manifest.OPS.Deployment.Runtime.SystemdScope = "user"
	manifest.OPS.Deployment.Health.RunFrom = "target"
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with user service scope and target health probe error = %v", err)
	}
	manifest.OPS.Deployment.Runtime.Kind = "static"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "requires runtime.kind: systemd") {
		t.Fatalf("Validate() with static runtime and user scope error = %v, want scope/runtime mismatch", err)
	}
	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.Health.RunFrom = "remote"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "run_from must be controller or target") {
		t.Fatalf("Validate() with unsupported health location error = %v, want location validation", err)
	}
	manifest = deploymentTestManifest()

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

	manifest = deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{ID: "PUBLIC_SITE_KEY", Label: "Public site key", Type: SettingString, Required: true})
	manifest.OPS.Deployment.BuildEnvironment = []BuildEnvironmentBinding{{Name: "PUBLIC_TURNSTILE_SITE_KEY", Setting: "PUBLIC_SITE_KEY"}}
	manifest.OPS.Deployment.BuildEnvironmentValues = map[string]string{"PUBLIC_REGISTRATION_ENABLED": "false"}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want a public build binding accepted: ", err)
	}

	manifest.OPS.Setup.Settings[len(manifest.OPS.Setup.Settings)-1].Secret = true
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "non-secret") {
		t.Fatalf("Validate() error = %v, want secret build binding rejection", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.BuildEnvironment = []BuildEnvironmentBinding{{Name: "PUBLIC_KEY", Setting: "MISSING"}}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "non-secret") {
		t.Fatalf("Validate() error = %v, want undeclared build setting rejection", err)
	}

	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL.AllowCommands = []string{"+ping", "+eval", "+evalsha", "+hmget", "+hmset", "+expire"}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want the scoped NFlow Redis commands accepted", err)
	}
	manifest.OPS.Deployment.RedisACL.AllowCommands = append(manifest.OPS.Deployment.RedisACL.AllowCommands, "+flushall")
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("Validate() error = %v, want dangerous Redis command rejection", err)
	}
}

func TestValidateDeploymentRejectsRedisPasswordKeySettingCollision(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "REDIS_PASSWORD", Label: "Other secret", Type: SettingString, Secret: true,
	})
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "Redis password_key") {
		t.Fatalf("Validate() error = %v, want Redis password_key/setup setting collision rejection", err)
	}
}

func TestValidateRuntimeServiceName(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.Runtime.ServiceName = "worker@production.service"
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with runtime.service_name error = %v", err)
	}

	manifest.OPS.Deployment.Runtime.ServiceName = "not a unit"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "valid systemd unit name") {
		t.Fatalf("Validate() with invalid runtime.service_name error = %v, want unit-name validation", err)
	}

	manifest.OPS.Deployment.Runtime.Kind = "static"
	manifest.OPS.Deployment.Runtime.ServiceName = "worker.service"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "requires runtime.kind: systemd") {
		t.Fatalf("Validate() with static runtime.service_name error = %v, want runtime-kind validation", err)
	}
}

func TestValidateRuntimeListenerPorts(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.Runtime.Kind = "systemd"
	manifest.OPS.Deployment.Runtime.ListenerPorts = []int{9639, 9090}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with listener ports error = %v", err)
	}

	manifest.OPS.Deployment.Runtime.ListenerPorts = []int{0}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "between 1 and 65535") {
		t.Fatalf("Validate() with port zero error = %v, want port-range rejection", err)
	}

	manifest.OPS.Deployment.Runtime.ListenerPorts = []int{9639, 9639}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "duplicate port 9639") {
		t.Fatalf("Validate() with duplicate listener port error = %v, want duplicate rejection", err)
	}

	manifest.OPS.Deployment.Runtime.Kind = "static"
	manifest.OPS.Deployment.Runtime.ListenerPorts = []int{9639}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "requires runtime.kind: systemd") {
		t.Fatalf("Validate() with static listener port error = %v, want runtime-kind rejection", err)
	}
}

func TestValidateDeploymentExecutableArtifactPaths(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.Runtime.PublicDirectory = "../public"
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "public_directory") {
		t.Fatalf("Validate() error = %v, want unsafe public directory rejection", err)
	}
	manifest = deploymentTestManifest()
	manifest.OPS.Deployment.Artifact.ExecutableFiles = []string{"bin/app"}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with executable artifact path error = %v", err)
	}

	manifest.OPS.Deployment.Artifact.ExecutableFiles = []string{"bin/app", "bin/app"}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "duplicate path") {
		t.Fatalf("Validate() with duplicate executable artifact path error = %v, want duplicate rejection", err)
	}

	manifest.OPS.Deployment.Artifact.ExecutableFiles = []string{"../outside"}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "executable_files") {
		t.Fatalf("Validate() with escaping executable artifact path error = %v, want unsafe path rejection", err)
	}
}

func TestDeploymentRootTemplateIsSafeAndUsesSupportedPlaceholders(t *testing.T) {
	decoded, err := decodeManifest([]byte("project:\n  name: project-example\nops:\n  version: 1\n  adapter: vps\n  deployment:\n    root_template: /home/{username}/apps/{project}\n"))
	if err != nil {
		t.Fatalf("decodeManifest() with root_template error = %v", err)
	}
	if got := decoded.OPS.Deployment.RootTemplate; got != "/home/{username}/apps/{project}" {
		t.Fatalf("decoded root template = %q", got)
	}

	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with root template error = %v", err)
	}
	resolved, err := resolveRemoteRootTemplate(manifest.OPS.Deployment.RootTemplate, "deploy", manifest.Project.Name)
	if err != nil {
		t.Fatalf("resolveRemoteRootTemplate() error = %v", err)
	}
	if want := "/home/deploy/apps/project-example"; resolved != want {
		t.Fatalf("resolved root = %q, want %q", resolved, want)
	}

	for _, template := range []string{
		"home/{username}/apps/{project}",
		"/home/{username}/../apps/{project}",
		"/home/{username}/apps/{unknown}",
	} {
		manifest.OPS.Deployment.RootTemplate = template
		if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "root_template") {
			t.Errorf("Validate() with root_template %q error = %v, want template validation error", template, err)
		}
	}
}

func TestDeploymentTargetPathTemplatesAndHealthBaseURL(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.PublicRootTemplate = "/home/{username}/htdocs/{project}/public"
	manifest.OPS.Deployment.EnvironmentFileTemplate = "/home/{username}/apps/{project}/shared/.env"
	manifest.OPS.Deployment.Health.BaseURL = "https://service.example.test"
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with target setup defaults error = %v", err)
	}

	for field, invalid := range map[string]*string{
		"public_root_template":      &manifest.OPS.Deployment.PublicRootTemplate,
		"environment_file_template": &manifest.OPS.Deployment.EnvironmentFileTemplate,
	} {
		original := *invalid
		*invalid = "/home/{username}/../unsafe/{project}"
		if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("Validate() with invalid %s error = %v, want field-specific template error", field, err)
		}
		*invalid = original
	}
	for _, baseURL := range []string{"service.example.test", "ftp://service.example.test", "https://user:pass@service.example.test", "https://service.example.test/base", "https://service.example.test/?x=1"} {
		manifest.OPS.Deployment.Health.BaseURL = baseURL
		if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "health.base_url") {
			t.Errorf("Validate() with health base URL %q error = %v, want origin validation error", baseURL, err)
		}
	}
}

func TestValidateHealthPathIsPathOnly(t *testing.T) {
	manifest := deploymentTestManifest()
	for _, healthPath := range []string{"/health/ready?full=1", "/health/ready#status"} {
		manifest.OPS.Deployment.Health.Path = healthPath
		if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "health.path") {
			t.Errorf("Validate(health.path=%q) error = %v, want path-only validation error", healthPath, err)
		}
	}
	manifest.OPS.Deployment.Health.Path = "/health/ready%3Ffull=1"
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() with encoded path delimiter error = %v, want valid path", err)
	}
}

func TestBuildEnvironmentReachesOnlyTheLocalBuildProcess(t *testing.T) {
	projectDir := t.TempDir()
	outputPath := filepath.Join(projectDir, "build-env.txt")
	project := ProjectContext{Dir: projectDir}
	var progress []string
	ctx := withBuildProgressReporter(context.Background(), func(message string) {
		progress = append(progress, message)
	})
	driver := &VPSReleaseDriver{}
	command := CommandSpec{Run: []string{"/bin/sh", "-c", "printf '%s|%s' \"$PUBLIC_TURNSTILE_SITE_KEY\" \"$PATH\" > \"" + outputPath + "\""}}
	if err := driver.runBuild(ctx, project, []CommandSpec{command}, map[string]string{"PUBLIC_TURNSTILE_SITE_KEY": "public-test-key"}); err != nil {
		t.Fatalf("runBuild() error = %v", err)
	}
	if len(progress) != 1 || progress[0] != "Build step 1/1: sh" {
		t.Fatalf("build progress = %v, want concise command label", progress)
	}
	contents, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(contents), "public-test-key|") {
		t.Fatalf("build environment output = %q, want injected public key and inherited PATH", contents)
	}
}

func TestBuildReleaseWithoutBuildSettingsDoesNotOpenSecretStore(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	artifactDir := filepath.Join(projectDir, "dist")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "app"), []byte("verified build artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := deploymentTestManifest()
	manifest.Project.Name = "build-without-secret-inputs"
	manifest.OPS.Deployment.Artifact = ArtifactSpec{Path: "dist"}
	manifest.OPS.Deployment.Build = nil
	project := ProjectContext{Dir: projectDir, Manifest: manifest}
	initReleaseTestGitRepo(t, projectDir, "v1.2.3")
	secretStoreOpened := false
	var progress []string
	ctx := withBuildProgressReporter(context.Background(), func(message string) {
		progress = append(progress, message)
	})
	client := VPSAdapterClient{
		NewProjectSecretStore: func(ProjectContext) (SecretStore, error) {
			secretStoreOpened = true
			return nil, nil
		},
	}

	releaseID, err := client.BuildRelease(ctx, project)
	if err != nil {
		t.Fatalf("BuildRelease() error = %v", err)
	}
	if secretStoreOpened {
		t.Fatal("BuildRelease() opened the project secret store without build setting bindings")
	}
	if len(progress) != 4 || progress[0] != "Checking clean Git tree and release version tag..." || !strings.HasPrefix(progress[1], "Building release v1.2.3 from clean tagged commit ") || progress[2] != "Packaging release artifact for v1.2.3..." || progress[3] != "Saving verified release artifact and version provenance..." {
		t.Fatalf("build progress = %v, want versioned build, packaging, and save steps", progress)
	}
	artifact, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		t.Fatalf("loadBuiltArtifact() error = %v", err)
	}
	defer clear(artifact)
	if len(artifact) == 0 {
		t.Fatal("verified local build archive is empty")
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

func TestTargetProfileBackupRootMayBeInsideAppRootOutsideLiveReleasePaths(t *testing.T) {
	root := "/srv/apps/example-project"
	binding := VPSProjectTarget{
		Root:       root,
		BackupRoot: root + "/backups/postgres",
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("Validate() error = %v, want app-local backup root outside live release paths accepted", err)
	}

	for _, backupRoot := range []string{
		root,
		root + "/releases",
		root + "/releases/2026-12-12",
		root + "/incoming",
		root + "/current/backups",
		root + "/previous/backups",
		"/srv/apps",
		"/home/deploy/htdocs/site.example.test",
		"/home/deploy/htdocs",
		"/home/deploy/public_html/backups",
		"/srv/wwwroot/db",
	} {
		binding.BackupRoot = backupRoot
		if err := binding.Validate(); err == nil {
			t.Errorf("Validate(backup_root=%q) error = nil, want overlap with live release paths rejected", backupRoot)
		}
	}
}

func TestTargetProfileBackupRootRejectsPublicWebDirsAndOverlaps(t *testing.T) {
	base := VPSProjectTarget{
		Root:            "/home/deploy/apps/sample-app",
		PublicRoot:      "/home/deploy/sites/example",
		EnvironmentFile: "/home/deploy/apps/sample-app/shared/sample-app.env",
		BackupRoot:      "/home/deploy/backups/postgres",
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("Validate(safe backup root) error = %v", err)
	}
	for _, unsafe := range []string{
		"/home/deploy/htdocs/site.example.test",
		"/home/deploy/HTDOCS/backups",
		"/var/www/public_html/example",
		"/srv/wwwroot/postgres",
		"/home/deploy/sites/example",
		"/home/deploy/sites/example/backups",
		"/home/deploy/sites/example.nexss-ops-backup",
		"/home/deploy/apps/sample-app/current",
		"/home/deploy/apps/sample-app/releases/2026",
		"/home/deploy/apps/sample-app/incoming",
		"/home/deploy/apps/sample-app/shared/sample-app.env",
	} {
		candidate := base
		candidate.BackupRoot = unsafe
		if err := candidate.Validate(); err == nil {
			t.Errorf("Validate(backup_root=%q) = nil, want rejection", unsafe)
		}
	}
}

func TestTargetProfilePublicRootMustStayOutsidePrivateDeploymentPaths(t *testing.T) {
	binding := VPSProjectTarget{
		Root:            "/srv/apps/example",
		BackupRoot:      "/srv/apps/example/backups/postgres",
		EnvironmentFile: "/srv/apps/example/shared/.env",
		PublicRoot:      "/srv/htdocs/example",
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("Validate() error = %v, want separated public root accepted", err)
	}
	for _, candidate := range []string{"/srv/apps", "/srv/apps/example/public", "/srv/apps/example/backups", "/srv/apps/example/shared"} {
		binding.PublicRoot = candidate
		if err := binding.Validate(); err == nil || !strings.Contains(err.Error(), "public_root") {
			t.Errorf("Validate(public_root=%q) error = %v, want private-path overlap rejected", candidate, err)
		}
	}
}

func TestTargetProfilesRejectCrossProjectPathAndServiceCollisions(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(VPSProjectTarget) VPSProjectTarget
		want   string
	}{
		{name: "duplicate environment file", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.EnvironmentFile = "/etc/project-example.env"
			return binding
		}, want: "overlapping managed paths"},
		{name: "another app uses environment undo file", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.EnvironmentFile = "/etc/project-example.env.ops-previous"
			return binding
		}, want: "overlapping managed paths"},
		{name: "another app uses generated code rollback sibling", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.Root = "/etc/project-example.env.ops-code-rollback-20261216T080000Z-abcdefgh"
			return binding
		}, want: "overlapping managed paths"},
		{name: "another app uses generated code environment temporary", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.Root = "/etc/project-example.env.ops-code-new-20261216T080000Z-abcdefgh"
			return binding
		}, want: "overlapping managed paths"},
		{name: "another app uses generated environment temporary", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.Root = "/etc/project-example.env.ops-new-20261216T080000Z-abcdefgh"
			return binding
		}, want: "overlapping managed paths"},
		{name: "another app uses generated undo backup temporary", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.Root = "/etc/project-example.env.ops-previous.ops-new-.ops-previous"
			return binding
		}, want: "overlapping managed paths"},
		{name: "overlapping root", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.Root = "/srv/projects"
			return binding
		}, want: "overlapping managed paths"},
		{name: "duplicate service", mutate: func(binding VPSProjectTarget) VPSProjectTarget {
			binding.Service = "project-example.service"
			return binding
		}, want: "share a systemd service"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			profiles := testTargetProfiles()
			production := profiles.Profiles["production"]
			production.Projects["other-project"] = test.mutate(VPSProjectTarget{
				Root:            "/srv/projects/other",
				EnvironmentFile: "/etc/other.env",
				Service:         "other-project.service",
			})
			profiles.Profiles["production"] = production
			err := ValidateTargetProfiles(profiles)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateTargetProfiles() error = %v, want %q collision", err, test.want)
			}
			if strings.Contains(err.Error(), "/") || strings.Contains(err.Error(), ".service") {
				t.Fatalf("ValidateTargetProfiles() error = %q, want value-free collision error", err)
			}
		})
	}
}

func TestTargetProfilesAllowSeparateAppPathsAndOwnEnvironmentFiles(t *testing.T) {
	profiles := testTargetProfiles()
	production := profiles.Profiles["production"]
	production.Projects["other-project"] = VPSProjectTarget{
		Root:            "/srv/projects/other",
		EnvironmentFile: "/srv/projects/other/shared/.env",
		Service:         "other-project.service",
	}
	profiles.Profiles["production"] = production
	if err := ValidateTargetProfiles(profiles); err != nil {
		t.Fatalf("ValidateTargetProfiles() error = %v, want separate app paths and own environment file accepted", err)
	}
}

func TestTargetBindingRejectsEnvironmentFileOverManagedPaths(t *testing.T) {
	binding := VPSProjectTarget{
		Root:            "/srv/apps/example",
		BackupRoot:      "/srv/apps/example/backups/postgres",
		EnvironmentFile: "/srv/apps/example/shared/.env",
	}
	for _, environmentPath := range []string{
		"/srv/apps/example/releases/current/.env",
		"/srv/apps/example/incoming/.env",
		"/srv/apps/example/current/.env",
		"/srv/apps/example/previous/.env",
	} {
		binding.EnvironmentFile = environmentPath
		if err := binding.Validate(); err == nil || !strings.Contains(err.Error(), "environment_file") {
			t.Errorf("Validate(environment_file=%q) error = %v, want OPS-managed path overlap rejected", environmentPath, err)
		}
	}
	binding.EnvironmentFile = "/srv/apps/example/shared/.env"
	binding.BackupRoot = "/srv/apps/example/shared"
	if err := binding.Validate(); err == nil || !strings.Contains(err.Error(), "backup_root") {
		t.Errorf("Validate(overlapping backup_root) error = %v, want environment-file overlap rejected", err)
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
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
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
	if runtime.GOOS != "windows" {
		if _, err := LoadTargetProfiles(filePath); err == nil || !strings.Contains(err.Error(), "permissions") {
			t.Fatalf("LoadTargetProfiles() error = %v, want private-mode rejection", err)
		}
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

func TestPackageArtifactPreservesDeclaredExecutablePermissions(t *testing.T) {
	projectDir := t.TempDir()
	executablePath := filepath.Join(projectDir, "dist", "bin", "app")
	if err := os.MkdirAll(filepath.Dir(executablePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executablePath, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive, err := packageArtifact(projectDir, ArtifactSpec{Path: "dist", ExecutableFiles: []string{"bin/app"}})
	if err != nil {
		t.Fatalf("packageArtifact() error = %v", err)
	}
	defer clear(archive)
	compressor, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer compressor.Close()
	reader := tar.NewReader(compressor)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "bin/app" {
			if header.Mode != 0o755 {
				t.Fatalf("executable archive mode = %#o, want 0755", header.Mode)
			}
			return
		}
	}
	t.Fatal("archive is missing declared executable bin/app")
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

func TestPackageArtifactRejectsControlCharactersInEntryPaths(t *testing.T) {
	projectDir := t.TempDir()
	artifactDir := filepath.Join(projectDir, "dist")
	if err := os.Mkdir(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "line\nbreak"), []byte("content"), 0o600); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("platform does not permit control characters in filenames: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := packageArtifact(projectDir, ArtifactSpec{Path: "dist"}); err == nil {
		t.Fatal("packageArtifact() error = nil, want control-character filename rejection")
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

func TestRuntimeValuesIncludeTrackedValuesAndSkipMissingOptionalBindings(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "none"}
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{ID: "OPTIONAL_VALUE", Label: "Optional value", Type: SettingString})
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment, EnvironmentBinding{Name: "OPTIONAL_VALUE", Setting: "OPTIONAL_VALUE"})
	manifest.OPS.Deployment.EnvironmentValues = map[string]string{"AUTH_TURNSTILE_ENABLED": "true"}
	store := newMemorySecretStore()
	store.values["DATABASE_URL"] = "postgres://example.invalid/db"
	values, err := (SharedVPSAdapter{}).runtimeValues(context.Background(), ProjectContext{Manifest: manifest}, store, testTargetProfiles().Profiles["production"], "production")
	if err != nil {
		t.Fatalf("runtimeValues() error = %v", err)
	}
	if values["AUTH_TURNSTILE_ENABLED"] != "true" {
		t.Fatalf("tracked runtime value = %q, want true", values["AUTH_TURNSTILE_ENABLED"])
	}
	if _, found := values["OPTIONAL_VALUE"]; found {
		t.Fatal("missing optional runtime setting was emitted")
	}
}

func TestRuntimeValuesResolveRemoteBasePathDefaultAndPreferStoredValue(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "none"}
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "DATA_DIR", Label: "Data directory", Type: SettingString,
		DefaultTemplate: "{remote_base_path}/shared/data",
	})
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment, EnvironmentBinding{Name: "DATA_DIR", Setting: "DATA_DIR"})
	store := newMemorySecretStore()
	store.values["DATABASE_URL"] = "postgres://example.invalid/db"
	project := ProjectContext{Manifest: manifest}
	profile := testTargetProfiles().Profiles["production"]
	adapter := SharedVPSAdapter{}

	values, err := adapter.runtimeValues(context.Background(), project, store, profile, "production")
	if err != nil {
		t.Fatalf("runtimeValues() error = %v", err)
	}
	if got, want := values["DATA_DIR"], "/srv/projects/example/shared/data"; got != want {
		t.Fatalf("DATA_DIR = %q, want target-root default %q", got, want)
	}

	if err := store.Set(context.Background(), "DATA_DIR", "/mnt/staging-data"); err != nil {
		t.Fatal(err)
	}
	values, err = adapter.runtimeValues(context.Background(), project, store, profile, "production")
	if err != nil {
		t.Fatalf("runtimeValues() with stored override error = %v", err)
	}
	if got := values["DATA_DIR"]; got != "/mnt/staging-data" {
		t.Fatalf("DATA_DIR = %q, want explicit stored value", got)
	}
}

func TestReadinessResolvesRemoteBasePathDefault(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "none"}
	manifest.OPS.Setup.Settings = []Setting{{
		ID: "DATA_DIR", Label: "Data directory", Type: SettingString,
		DefaultTemplate: "{remote_base_path}/shared/data",
	}}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "DATA_DIR", Setting: "DATA_DIR"}}
	profilesDir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(profilesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profilesPath := filepath.Join(profilesDir, "targets.yml")
	if err := SaveTargetProfiles(profilesPath, testTargetProfiles()); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	adapter := SharedVPSAdapter{ProfilesPath: profilesPath}
	checks, err := adapter.Readiness(context.Background(), ProjectContext{Manifest: manifest}, newMemorySecretStore())
	if err != nil {
		t.Fatalf("Readiness() error = %v", err)
	}
	for _, check := range checks {
		if check.ID == "DATA_DIR" {
			if check.Status != CheckReady {
				t.Fatalf("DATA_DIR readiness = %+v, want resolved default ready", check)
			}
			return
		}
	}
	t.Fatal("Readiness() omitted DATA_DIR check")
}

func TestReadinessRequiresEnvironmentFileForTrackedRuntimeValues(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.Environment = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "none"}
	manifest.OPS.Deployment.EnvironmentValues = map[string]string{"APP_MODE": "production"}
	profiles := testTargetProfiles()
	profile := profiles.Profiles["production"]
	binding := profile.Projects[manifest.Project.Name]
	binding.EnvironmentFile = ""
	profile.Projects[manifest.Project.Name] = binding
	profile.OpenObserve = nil
	profiles.Profiles["production"] = profile

	profilesDir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(profilesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profilesPath := filepath.Join(profilesDir, "targets.yml")
	if err := SaveTargetProfiles(profilesPath, profiles); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	checks, err := (SharedVPSAdapter{ProfilesPath: profilesPath}).Readiness(context.Background(), ProjectContext{Manifest: manifest}, newMemorySecretStore())
	if err != nil {
		t.Fatalf("Readiness() error = %v", err)
	}
	for _, check := range checks {
		if check.ID == "runtime_environment" {
			if check.Status != CheckMissing || !check.Required ||
				!strings.Contains(check.Message, "nexssops target") ||
				!strings.Contains(check.Message, "Environment file") ||
				!strings.Contains(check.Message, "/home/deploy-user/apps/project-example/shared/.env") ||
				!strings.Contains(check.Message, "mode 0600") ||
				!strings.Contains(check.Message, "nexssops setup") {
				t.Fatalf("runtime_environment readiness = %+v, want required missing check", check)
			}
			return
		}
	}
	t.Fatal("Readiness() omitted required runtime_environment check")
}

func TestReadinessExplainsOptionalPostgresBackupRoot(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Deployment.PostgresBackup = &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"}
	profiles := testTargetProfiles()
	profile := profiles.Profiles["production"]
	binding := profile.Projects[manifest.Project.Name]
	binding.BackupRoot = ""
	profile.Projects[manifest.Project.Name] = binding
	profiles.Profiles["production"] = profile

	profilesDir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(profilesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profilesPath := filepath.Join(profilesDir, "targets.yml")
	if err := SaveTargetProfiles(profilesPath, profiles); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	adapter := SharedVPSAdapter{ProfilesPath: profilesPath}
	checks, err := adapter.Readiness(context.Background(), ProjectContext{Manifest: manifest}, newMemorySecretStore())
	if err != nil {
		t.Fatalf("Readiness() with PostgreSQL backup error = %v", err)
	}
	foundBackupCheck := false
	for _, check := range checks {
		if check.ID == "backup_root" {
			foundBackupCheck = true
			if check.Status != CheckMissing || !check.Required ||
				!strings.Contains(check.Message, "nexssops target") ||
				!strings.Contains(check.Message, "Remote backup root") ||
				!strings.Contains(check.Message, "PostgreSQL snapshots") ||
				!strings.Contains(check.Message, "release ZIPs contain code, not database data") ||
				!strings.Contains(check.Message, "remove that stanza to opt out") {
				t.Fatalf("backup_root readiness = %+v, want actionable required check", check)
			}
		}
	}
	if !foundBackupCheck {
		t.Fatal("Readiness() omitted required backup_root check")
	}

	manifest.OPS.Deployment.PostgresBackup = nil
	checks, err = adapter.Readiness(context.Background(), ProjectContext{Manifest: manifest}, newMemorySecretStore())
	if err != nil {
		t.Fatalf("Readiness() without PostgreSQL backup error = %v", err)
	}
	for _, check := range checks {
		if check.ID == "backup_root" {
			t.Fatalf("backup_root readiness = %+v, want no check when PostgreSQL backup is omitted", check)
		}
	}
}

func TestRuntimeValuesConfigureNexssOTLPAndStandardOpenTelemetry(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment, EnvironmentBinding{Name: "OTEL_AUTH", Setting: "OTEL_AUTH"})
	projectStore := newMemorySecretStore()
	projectStore.values["DATABASE_URL"] = "postgres://example.invalid/db"
	targetStore := newMemorySecretStore()
	targetStore.values["OTEL_AUTH"] = "Authorization=Bearer test-token"
	profile := testTargetProfiles().Profiles["production"]
	profile.OpenObserve = &OpenObserveTarget{
		Endpoint:      "http://observe.example.invalid/api/default",
		AuthSecretRef: "OTEL_AUTH",
	}
	adapter := SharedVPSAdapter{
		NewTargetSecretStore: func(string) (SecretStore, error) { return targetStore, nil },
	}
	values, err := adapter.runtimeValues(context.Background(), ProjectContext{Manifest: manifest}, projectStore, profile, "production")
	if err != nil {
		t.Fatalf("runtimeValues() error = %v", err)
	}
	for name, want := range map[string]string{
		"OTLP_ENDPOINT":               profile.OpenObserve.Endpoint,
		"OTLP_HEADERS":                "Authorization=Bearer test-token",
		"OTLP_INSECURE":               "true",
		"OTEL_EXPORTER_OTLP_ENDPOINT": profile.OpenObserve.Endpoint,
		"OTEL_EXPORTER_OTLP_HEADERS":  "Authorization=Bearer test-token",
		"OTEL_EXPORTER_OTLP_TIMEOUT":  "2000",
		"OTEL_SERVICE_NAME":           "project-example",
	} {
		if values[name] != want {
			t.Errorf("runtime value %s = %q, want %q", name, values[name], want)
		}
	}
	if _, found := values["OTEL_AUTH"]; found {
		t.Fatal("raw OpenObserve auth secret leaked into the runtime environment")
	}
}

func TestConditionalRuntimeValuesUseDefaultAndSkipSecretWhenDisabled(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{Provider: "none"}
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "AUTH_TURNSTILE_ENABLED", Label: "Turnstile enabled", Type: SettingBoolean, Default: "true"},
		Setting{ID: "AUTH_TURNSTILE_SECRET_KEY", Label: "Turnstile server key", Type: SettingString, Secret: true, RequiredWhen: &SettingCondition{Setting: "AUTH_TURNSTILE_ENABLED", Equals: "true"}},
	)
	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment,
		EnvironmentBinding{Name: "AUTH_TURNSTILE_ENABLED", Setting: "AUTH_TURNSTILE_ENABLED"},
		EnvironmentBinding{Name: "AUTH_TURNSTILE_SECRET_KEY", Setting: "AUTH_TURNSTILE_SECRET_KEY"},
	)
	store := newMemorySecretStore()
	store.values["DATABASE_URL"] = "postgres://example.invalid/db"
	project := ProjectContext{Manifest: manifest}
	profile := testTargetProfiles().Profiles["production"]
	adapter := SharedVPSAdapter{}
	if _, err := adapter.runtimeValues(context.Background(), project, store, profile, "production"); err == nil || !strings.Contains(err.Error(), "required runtime setting") {
		t.Fatalf("runtimeValues(default enabled) error = %v, want missing conditional secret to block", err)
	}
	if err := store.Set(context.Background(), "AUTH_TURNSTILE_ENABLED", "false"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), "AUTH_TURNSTILE_SECRET_KEY", "old-server-secret"); err != nil {
		t.Fatal(err)
	}
	values, err := adapter.runtimeValues(context.Background(), project, store, profile, "production")
	if err != nil {
		t.Fatalf("runtimeValues(disabled) error = %v", err)
	}
	if values["AUTH_TURNSTILE_ENABLED"] != "false" {
		t.Fatalf("runtime Turnstile switch = %q, want false", values["AUTH_TURNSTILE_ENABLED"])
	}
	if _, found := values["AUTH_TURNSTILE_SECRET_KEY"]; found {
		t.Fatal("conditional Turnstile secret was passed to runtime while disabled")
	}
}

func TestBuildEnvironmentValuesResolvePublicSettings(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{ID: "PUBLIC_SITE_KEY", Label: "Public site key", Type: SettingString, Required: true})
	manifest.OPS.Deployment.BuildEnvironment = []BuildEnvironmentBinding{{Name: "PUBLIC_TURNSTILE_SITE_KEY", Setting: "PUBLIC_SITE_KEY"}}
	manifest.OPS.Deployment.BuildEnvironmentValues = map[string]string{"PUBLIC_REGISTRATION_ENABLED": "false"}
	store := newMemorySecretStore()
	store.values["PUBLIC_SITE_KEY"] = "public-site-key"
	values, err := (SharedVPSAdapter{}).buildEnvironmentValues(context.Background(), ProjectContext{Manifest: manifest}, store)
	if err != nil {
		t.Fatalf("buildEnvironmentValues() error = %v", err)
	}
	if values["PUBLIC_TURNSTILE_SITE_KEY"] != "public-site-key" || values["PUBLIC_REGISTRATION_ENABLED"] != "false" {
		t.Fatalf("build environment values = %#v, want bound key and tracked flag", values)
	}
}

func TestConditionalTurnstileBuildUsesDefaultAndSkipsSiteKeyWhenDisabled(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings,
		Setting{ID: "AUTH_TURNSTILE_ENABLED", Label: "Turnstile enabled", Type: SettingBoolean, Default: "true"},
		Setting{ID: "PUBLIC_TURNSTILE_SITE_KEY", Label: "Turnstile site key", Type: SettingString, RequiredWhen: &SettingCondition{Setting: "AUTH_TURNSTILE_ENABLED", Equals: "true"}},
	)
	manifest.OPS.Deployment.BuildEnvironment = []BuildEnvironmentBinding{
		{Name: "PUBLIC_TURNSTILE_ENABLED", Setting: "AUTH_TURNSTILE_ENABLED"},
		{Name: "PUBLIC_TURNSTILE_SITE_KEY", Setting: "PUBLIC_TURNSTILE_SITE_KEY"},
	}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want conditional build bindings accepted", err)
	}
	store := newMemorySecretStore()
	if _, err := (SharedVPSAdapter{}).buildEnvironmentValues(context.Background(), ProjectContext{Manifest: manifest}, store); err == nil || !strings.Contains(err.Error(), "required build setting") {
		t.Fatalf("buildEnvironmentValues(enabled by default) error = %v, want missing site key to block", err)
	}
	if err := store.Set(context.Background(), "AUTH_TURNSTILE_ENABLED", "false"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), "PUBLIC_TURNSTILE_SITE_KEY", "previous-public-key"); err != nil {
		t.Fatal(err)
	}
	values, err := (SharedVPSAdapter{}).buildEnvironmentValues(context.Background(), ProjectContext{Manifest: manifest}, store)
	if err != nil {
		t.Fatalf("buildEnvironmentValues(disabled) error = %v", err)
	}
	if values["PUBLIC_TURNSTILE_ENABLED"] != "false" {
		t.Fatalf("Turnstile build toggle = %q, want false", values["PUBLIC_TURNSTILE_ENABLED"])
	}
	if _, found := values["PUBLIC_TURNSTILE_SITE_KEY"]; found {
		t.Fatal("conditional site key was passed into the build when Turnstile was disabled")
	}
}

func TestEnvironmentOnlyUpdateAndUndoDoNotBuildOrSwitchCode(t *testing.T) {
	projectDir := t.TempDir()
	environmentPath := filepath.Join(projectDir, "runtime.env")
	if err := os.WriteFile(environmentPath, []byte("PUBLIC_VALUE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	buildMarker := filepath.Join(projectDir, "build-was-run")
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.Build = []CommandSpec{{Run: []string{"/bin/sh", "-c", "touch " + shellQuote(buildMarker)}}}
	project := ProjectContext{Dir: projectDir, Manifest: manifest}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusOK) }))
	defer server.Close()
	fakeSSH := filepath.Join(projectDir, "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeSudo := filepath.Join(projectDir, "sudo")
	if err := os.WriteFile(fakeSudo, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", projectDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	profile := testTargetProfiles().Profiles["production"]
	binding := profile.Projects["project-example"]
	binding.EnvironmentFile = environmentPath
	binding.EnvironmentFileMode = "0600"
	binding.HealthBaseURL = server.URL
	driver := &VPSReleaseDriver{SSHPath: fakeSSH, HTTPClient: server.Client(), HealthAttempts: 1, PollInterval: time.Millisecond}
	if err := driver.UpdateEnvironment(context.Background(), project, profile, binding, map[string]string{"PUBLIC_VALUE": "new"}); err != nil {
		t.Fatalf("UpdateEnvironment() error = %v", err)
	}
	updated, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(updated) != "PUBLIC_VALUE=\"new\"\n" {
		t.Fatalf("updated environment = %q, want new value", updated)
	}
	if err := driver.UndoEnvironment(context.Background(), project, profile, binding); err != nil {
		t.Fatalf("UndoEnvironment() error = %v", err)
	}
	restored, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != "PUBLIC_VALUE=old\n" {
		t.Fatalf("restored environment = %q, want original value", restored)
	}
	if _, err := os.Stat(buildMarker); !os.IsNotExist(err) {
		t.Fatalf("build marker stat error = %v, want no build", err)
	}
	if _, err := os.Stat(environmentPath + ".ops-previous"); !os.IsNotExist(err) {
		t.Fatalf("undo snapshot stat error = %v, want consumed snapshot", err)
	}
}

func TestDeployWithEmptyEnvironmentValuesPreservesExistingRuntimeFile(t *testing.T) {
	projectDir := t.TempDir()
	artifactDir := filepath.Join(projectDir, "dist")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "app"), []byte("artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	environmentPath := filepath.Join(projectDir, "runtime.env")
	const original = "UNMANAGED_VALUE=keep-me\n"
	if err := os.WriteFile(environmentPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusOK) }))
	defer server.Close()
	fakeSSH := filepath.Join(projectDir, "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{
		Project: ProjectMetadata{Name: "project-example"},
		OPS: OPSMetadata{
			Version: ManifestVersion,
			Adapter: "vps",
			Deployment: &DeploymentSpec{
				Version:  DeploymentSchemaVersion,
				Driver:   "vps",
				Profile:  "production",
				Artifact: ArtifactSpec{Path: "dist"},
				Runtime:  RuntimeSpec{Kind: "static"},
				Health:   HealthCheckSpec{Kind: "readiness", Path: "/health/ready", TimeoutSeconds: 2},
			},
		},
	}
	profile := testTargetProfiles().Profiles["production"]
	knownHosts := filepath.Join(projectDir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile.SSH.KnownHostsFile = knownHosts
	binding := profile.Projects["project-example"]
	binding.Root = filepath.Join(projectDir, "remote", "project-example")
	binding.EnvironmentFile = environmentPath
	binding.HealthBaseURL = server.URL
	driver := &VPSReleaseDriver{SSHPath: fakeSSH, HTTPClient: server.Client(), HealthAttempts: 1, PollInterval: time.Millisecond}
	initReleaseTestGitRepo(t, projectDir, "v1.2.3")
	if err := driver.Deploy(context.Background(), ProjectContext{Dir: projectDir, Manifest: manifest}, profile, binding, nil, nil); err != nil {
		t.Fatalf("Deploy() with empty runtime values error = %v", err)
	}
	updated, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(updated) != original {
		t.Fatalf("runtime environment after empty deploy = %q, want original %q", updated, original)
	}
}

func TestUserSystemdScopeUsesSSHAccountManager(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(workDir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(workDir, "systemctl.log")
	systemctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(logPath) + "\nif [ \"$1\" = --user ] && [ \"$2\" = show ]; then printf loaded; fi\n"
	if err := os.WriteFile(filepath.Join(binDir, "systemctl"), []byte(systemctl), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	sshConfig := VPSSSHConfig{Host: "vps.example.invalid", User: "site-user", Port: 22}
	if err := driver.checkUserService(context.Background(), sshConfig, "app.service"); err != nil {
		t.Fatalf("checkUserService() error = %v", err)
	}
	if err := driver.restartRuntime(context.Background(), sshConfig, RuntimeSpec{Kind: "systemd", SystemdScope: "user"}, "app.service"); err != nil {
		t.Fatalf("restartRuntime() error = %v", err)
	}
	if err := driver.restartRuntime(context.Background(), sshConfig, RuntimeSpec{Kind: "systemd", SystemdScope: "user", ServiceName: "declared.service"}, "stale-binding.service"); err != nil {
		t.Fatalf("restartRuntime() with manifest service name error = %v", err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "--user show --property=LoadState") || !strings.Contains(string(log), "--user restart -- app.service") || !strings.Contains(string(log), "--user restart -- declared.service") || strings.Contains(string(log), "--user restart -- stale-binding.service") || strings.Contains(string(log), "sudo") {
		t.Fatalf("systemctl calls = %q, want user manager preflight and restart without sudo", log)
	}
}

func TestVerifyRuntimeIdentityChecksActivatedExecutableAndListenerOwnership(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(workDir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tools := map[string]string{
		"systemctl": "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SYSTEMCTL_LOG\"\ncase \"$*\" in *--property=ActiveState*) printf '%s' \"${FAKE_ACTIVE_STATE:-active}\" ;; *--property=MainPID*) printf '%s' \"${FAKE_MAIN_PID:-4242}\" ;; *) exit 2 ;; esac\n",
		"readlink":  "#!/bin/sh\nlast=\nfor arg do last=$arg; done\ncase \"$last\" in /proc/*/exe) printf '%s\\n' \"$FAKE_RUNNING_EXE\" ;; *) printf '%s\\n' \"$last\" ;; esac\n",
		"ss":        "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SS_LOG\"\nprintf 'LISTEN 0 128 127.0.0.1:9639 0.0.0.0:* users:((\\\"app\\\",pid=%s,fd=3))\\n' \"$FAKE_LISTENER_PID\"\n",
	}
	for name, contents := range tools {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(contents), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ssLog := filepath.Join(workDir, "ss.log")
	t.Setenv("SS_LOG", ssLog)
	systemctlLog := filepath.Join(workDir, "systemctl.log")
	t.Setenv("SYSTEMCTL_LOG", systemctlLog)
	t.Setenv("FAKE_MAIN_PID", "4242")
	t.Setenv("FAKE_RUNNING_EXE", "/srv/ksef/releases/v0.1.136/bin/invoicerx")
	t.Setenv("FAKE_LISTENER_PID", "4242")

	driver := &VPSReleaseDriver{SSHPath: sshPath, HealthAttempts: 1}
	sshConfig := VPSSSHConfig{Host: "vps.example.invalid", User: "site-user", Port: 22}
	runtimeSpec := RuntimeSpec{Kind: "systemd", SystemdScope: "user", ServiceName: "ksef-nexss.service", ListenerPorts: []int{9639, 9090}}
	if err := driver.verifyRuntimeIdentity(context.Background(), sshConfig, runtimeSpec, "stale-ksef.service", "/srv/ksef/releases/v0.1.136", []string{"bin/invoicerx"}); err != nil {
		t.Fatalf("verifyRuntimeIdentity() for the activated process error = %v", err)
	}
	systemctlCalls, err := os.ReadFile(systemctlLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(systemctlCalls), "ksef-nexss.service") || strings.Contains(string(systemctlCalls), "stale-ksef.service") {
		t.Fatalf("systemctl identity checks = %q, want manifest unit and no stale binding", systemctlCalls)
	}
	ssCalls, err := os.ReadFile(ssLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ssCalls), "sport = :9639") || !strings.Contains(string(ssCalls), "sport = :9090") {
		t.Fatalf("listener checks = %q, want both KSeF TCP ports", ssCalls)
	}

	t.Setenv("FAKE_RUNNING_EXE", "/srv/ksef/releases/v0.1.114/bin/invoicerx")
	err = driver.verifyRuntimeIdentity(context.Background(), sshConfig, runtimeSpec, "stale-ksef.service", "/srv/ksef/releases/v0.1.136", []string{"bin/invoicerx"})
	if err == nil || !strings.Contains(err.Error(), "did not serve the activated release") || !strings.Contains(err.Error(), "/srv/ksef/releases/v0.1.136/bin/invoicerx") {
		t.Fatalf("verifyRuntimeIdentity() with old executable error = %v, want activation identity failure", err)
	}

	t.Setenv("FAKE_RUNNING_EXE", "/srv/ksef/releases/v0.1.136/bin/invoicerx")
	t.Setenv("FAKE_LISTENER_PID", "9999")
	err = driver.verifyRuntimeIdentity(context.Background(), sshConfig, runtimeSpec, "stale-ksef.service", "/srv/ksef/releases/v0.1.136", []string{"bin/invoicerx"})
	if err == nil || !strings.Contains(err.Error(), "did not serve the activated release") || !strings.Contains(err.Error(), "ksef-nexss.service") || !strings.Contains(err.Error(), "listener port 9639") || !strings.Contains(err.Error(), "MainPID 4242") {
		t.Fatalf("verifyRuntimeIdentity() with foreign listener error = %v, want activation identity failure", err)
	}
}

func TestTargetHealthProbeUsesVPSLoopback(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(workDir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(workDir, "curl.log")
	curl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(logPath) + "\nprintf 204\n"
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curl), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	driver := &VPSReleaseDriver{SSHPath: sshPath, HealthAttempts: 1}
	health := HealthCheckSpec{Kind: "readiness", Path: "/readyz", RunFrom: "target", TimeoutSeconds: 2}
	err := driver.waitRuntimeHealth(context.Background(), VPSSSHConfig{Host: "vps.example.invalid", User: "site-user", Port: 22}, health, "http://127.0.0.1:9090")
	if err != nil {
		t.Fatalf("waitRuntimeHealth() error = %v", err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "http://127.0.0.1:9090/readyz") || !strings.Contains(string(log), "--max-time 2") {
		t.Fatalf("curl arguments = %q, want target loopback readiness URL and configured timeout", log)
	}
}

func TestDeployEnvironmentSnapshotIsRetainedAtStableProtectedPath(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(workDir, "runtime.env")
	if err := os.WriteFile(targetPath, []byte("OLD_VALUE=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath := targetPath + ".ops-previous"
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	sshConfig := VPSSSHConfig{Host: "vps.example.invalid", User: "site-user", Port: 22}
	if err := driver.installEnvironment(context.Background(), sshConfig, targetPath, backupPath, "0600", "", []byte("NEW_VALUE=secret\n")); err != nil {
		t.Fatalf("installEnvironment() error = %v", err)
	}
	contents, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read retained snapshot: %v", err)
	}
	if string(contents) != "OLD_VALUE=secret\n" {
		t.Fatalf("snapshot contents = %q, want original environment", contents)
	}
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat retained snapshot: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestInstallEnvironmentAcceptsExistingFilesAndRejectsUnsafePaths(t *testing.T) {
	t.Run("both paths are regular files", func(t *testing.T) {
		workDir := t.TempDir()
		targetPath := filepath.Join(workDir, "runtime.env")
		backupPath := targetPath + ".ops-previous"
		if err := os.WriteFile(targetPath, []byte("LIVE=old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(backupPath, []byte("OLDER=old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
		sshConfig := VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}
		if err := driver.installEnvironment(context.Background(), sshConfig, targetPath, backupPath, "0600", "", []byte("LIVE=new\n")); err != nil {
			t.Fatalf("installEnvironment() error = %v", err)
		}
		backup, err := os.ReadFile(backupPath)
		if err != nil || string(backup) != "LIVE=old\n" {
			t.Fatalf("previous environment = %q, err = %v; want original live file", backup, err)
		}
		target, err := os.ReadFile(targetPath)
		if err != nil || string(target) != "LIVE=new\n" {
			t.Fatalf("live environment = %q, err = %v; want new contents", target, err)
		}
	})

	for _, invalidPath := range []string{"target", "backup"} {
		for _, unsafeKind := range []string{"directory", "symlink"} {
			t.Run(invalidPath+" "+unsafeKind, func(t *testing.T) {
				workDir := t.TempDir()
				targetPath := filepath.Join(workDir, "runtime.env")
				backupPath := targetPath + ".ops-previous"
				unsafePath := targetPath
				if invalidPath == "backup" {
					unsafePath = backupPath
				}
				if invalidPath == "backup" {
					if err := os.WriteFile(targetPath, []byte("LIVE=old\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				switch unsafeKind {
				case "directory":
					if err := os.Mkdir(unsafePath, 0o700); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Symlink("missing-target", unsafePath); err != nil {
						t.Skipf("symlink creation is unavailable: %v", err)
					}
				}
				driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
				sshConfig := VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}
				if err := driver.installEnvironment(context.Background(), sshConfig, targetPath, backupPath, "0600", "", []byte("LIVE=new\n")); err == nil {
					t.Fatalf("installEnvironment() error = nil, want unsafe %s path rejection", unsafeKind)
				}
				info, err := os.Lstat(unsafePath)
				if err != nil {
					t.Fatalf("unsafe path info = %v, err = %v", info, err)
				}
				if unsafeKind == "directory" && !info.IsDir() || unsafeKind == "symlink" && info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("unsafe path info = %v; want %s preserved", info, unsafeKind)
				}
			})
		}
	}
}

func TestRestoreEnvironmentRejectsUnsafeTargetsAndRestoresRegularBackup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("restoreEnvironment test requires the GNU/Linux shell used by the VPS driver")
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	sshConfig := VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}

	t.Run("regular files restore", func(t *testing.T) {
		targetPath := filepath.Join(t.TempDir(), "runtime.env")
		backupPath := targetPath + ".ops-previous"
		if err := os.WriteFile(targetPath, []byte("LIVE=old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(backupPath, []byte("LIVE=previous\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := driver.restoreEnvironment(context.Background(), sshConfig, targetPath, backupPath); err != nil {
			t.Fatalf("restoreEnvironment() error = %v", err)
		}
		contents, err := os.ReadFile(targetPath)
		if err != nil || string(contents) != "LIVE=previous\n" {
			t.Fatalf("restored environment = %q, err = %v", contents, err)
		}
		if _, err := os.Lstat(backupPath); !os.IsNotExist(err) {
			t.Fatalf("backup remains after restore: %v", err)
		}
	})

	for _, unsafeKind := range []string{"directory", "symlink"} {
		t.Run("target "+unsafeKind, func(t *testing.T) {
			targetPath := filepath.Join(t.TempDir(), "runtime.env")
			backupPath := targetPath + ".ops-previous"
			if err := os.WriteFile(backupPath, []byte("LIVE=previous\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if unsafeKind == "directory" {
				if err := os.Mkdir(targetPath, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink("missing-target", targetPath); err != nil {
				t.Skipf("symlink creation is unavailable: %v", err)
			}

			if err := driver.restoreEnvironment(context.Background(), sshConfig, targetPath, backupPath); err == nil {
				t.Fatalf("restoreEnvironment() error = nil, want unsafe target rejection")
			}
			info, err := os.Lstat(targetPath)
			if err != nil {
				t.Fatalf("unsafe target was removed: %v", err)
			}
			if unsafeKind == "directory" && !info.IsDir() || unsafeKind == "symlink" && info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("target info = %v; want original %s preserved", info, unsafeKind)
			}
			if _, err := os.Stat(backupPath); err != nil {
				t.Fatalf("backup changed after rejected restore: %v", err)
			}
		})
	}

	t.Run("missing backup removes regular target", func(t *testing.T) {
		targetPath := filepath.Join(t.TempDir(), "runtime.env")
		if err := os.WriteFile(targetPath, []byte("LIVE=old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := driver.restoreEnvironment(context.Background(), sshConfig, targetPath, targetPath+".ops-previous"); err != nil {
			t.Fatalf("restoreEnvironment() error = %v", err)
		}
		if _, err := os.Lstat(targetPath); !os.IsNotExist(err) {
			t.Fatalf("target remains after restore with no backup: %v", err)
		}
	})
}

func TestEnvironmentStagingFailurePreservesLiveAndPreviousFiles(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	failingCat := filepath.Join(workDir, "cat")
	if err := os.WriteFile(failingCat, []byte("#!/bin/sh\nexit 42\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", workDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	targetPath := filepath.Join(workDir, "runtime.env")
	backupPath := filepath.Join(workDir, "runtime.env.previous")
	const live = "LIVE_VALUE=keep\n"
	const previous = "PREVIOUS_VALUE=keep\n"
	if err := os.WriteFile(targetPath, []byte(live), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupPath, []byte(previous), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	sshConfig := VPSSSHConfig{Host: "ssh.example.invalid", User: "deploy", Port: 22}
	if err := driver.installEnvironment(context.Background(), sshConfig, targetPath, backupPath, "0600", "", []byte("NEW_VALUE=new\n")); err == nil {
		t.Fatal("installEnvironment() error = nil, want staging failure")
	}
	for filename, want := range map[string]string{targetPath: live, backupPath: previous} {
		got, err := os.ReadFile(filename)
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", filename, got, want)
		}
	}
}

func TestEmptyEnvironmentUpdateDoesNotContactTargetOrChangeFile(t *testing.T) {
	projectDir := t.TempDir()
	environmentPath := filepath.Join(projectDir, "runtime.env")
	const original = "LIVE_VALUE=keep\n"
	if err := os.WriteFile(environmentPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	sshCalled := filepath.Join(projectDir, "ssh-called")
	fakeSSH := filepath.Join(projectDir, "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\ntouch "+shellQuote(sshCalled)+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	binding := profile.Projects["project-example"]
	binding.EnvironmentFile = environmentPath
	driver := &VPSReleaseDriver{SSHPath: fakeSSH}
	err := driver.UpdateEnvironment(context.Background(), ProjectContext{Manifest: deploymentTestManifest()}, profile, binding, nil)
	if err == nil || !strings.Contains(err.Error(), "no runtime environment values") {
		t.Fatalf("UpdateEnvironment() error = %v, want empty-values rejection", err)
	}
	if _, err := os.Stat(sshCalled); !os.IsNotExist(err) {
		t.Fatalf("SSH marker stat error = %v, want no target contact", err)
	}
	updated, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(updated) != original {
		t.Fatalf("runtime environment after empty update = %q, want original %q", updated, original)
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

func TestProvisionRedisACLRequiresTLSWhenDeclared(t *testing.T) {
	driver := &VPSReleaseDriver{}
	profile := VPSProfile{Redis: &VPSRedisTarget{Host: "redis.example.invalid", Port: 6380, AdminUser: "ops-provisioner"}}
	spec := RedisACLSpec{Username: "project-example", KeyPattern: "~project-example:*", AllowCommands: []string{"+ping"}, RequireTLS: true}
	if err := driver.provisionRedisACL(context.Background(), profile, spec, "admin-secret", "project-secret"); err == nil || !strings.Contains(err.Error(), "requires Redis TLS") {
		t.Fatalf("provisionRedisACL() error = %v, want TLS required", err)
	}
}

func TestConfigurePreservesGeneratedRedisPasswordAfterAmbiguousACLFailure(t *testing.T) {
	profilesDirectory := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(profilesDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	profilesPath := filepath.Join(profilesDirectory, "targets.yml")
	if err := SaveTargetProfiles(profilesPath, testTargetProfiles()); err != nil {
		t.Fatal(err)
	}
	projectSecrets := newMemorySecretStore()
	targetSecrets := newMemorySecretStore()
	targetSecrets.values["REDIS_ADMIN"] = "redis-admin-secret"
	sshPath := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\ncat >/dev/null\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RedisACL.RequireTLS = true
	project := testProjectContext(t, manifest)
	adapter := SharedVPSAdapter{
		ProfilesPath:         profilesPath,
		NewTargetSecretStore: func(string) (SecretStore, error) { return targetSecrets, nil },
		Driver:               &VPSReleaseDriver{SSHPath: sshPath},
	}
	err := adapter.Configure(context.Background(), project, nil, projectSecrets)
	if adapterErr, ok := err.(AdapterError); !ok || adapterErr.Code != "redis_acl_partial" {
		t.Fatalf("Configure() error = %v, want redis_acl_partial", err)
	}
	password, found, err := projectSecrets.Get(context.Background(), "REDIS_PASSWORD")
	if err != nil || !found || password == "" {
		t.Fatalf("generated Redis password = (%q, %t, %v), want preserved credential", password, found, err)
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
		HealthCheckSpec{},
		binding,
		"/srv/apps/project-example/current",
		"/srv/apps/project-example/releases/20261212T092200Z-a1b2c3d4",
		"",
		false,
	)
	if pointerRestored {
		t.Fatal("recoverRuntime() pointerRestored = true, want false")
	}
	var adapterErr AdapterError
	if !errors.As(err, &adapterErr) || adapterErr.Code != "recovery_failed" {
		t.Fatalf("recoverRuntime() error = %v, want recovery_failed", err)
	}
	for _, cause := range []string{"restore previous code release pointer", "restart project service during recovery"} {
		if !strings.Contains(err.Error(), cause) {
			t.Errorf("recoverRuntime() error = %v, want visible cause %q", err, cause)
		}
	}
}

func TestRecoverRuntimeRestoresPublicRootBeforeHealthCheck(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "apps", "example")
	currentPath := filepath.Join(root, "current")
	activeRelease := filepath.Join(root, "releases", "new")
	if err := os.MkdirAll(filepath.Join(activeRelease, "public"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(activeRelease, currentPath); err != nil {
		t.Fatal(err)
	}
	publicParent := filepath.Join(base, "htdocs")
	publicRoot := filepath.Join(publicParent, "public")
	backup := publicRoot + ".nexss-ops-backup"
	if err := os.MkdirAll(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "legacy.html"), []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "current", "public"), publicRoot); err != nil {
		t.Fatal(err)
	}

	var probeSawRestoredRoot bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		info, statErr := os.Lstat(publicRoot)
		contents, readErr := os.ReadFile(filepath.Join(publicRoot, "legacy.html"))
		probeSawRestoredRoot = statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && readErr == nil && string(contents) == "legacy"
		if !probeSawRestoredRoot {
			http.Error(writer, "public root has not been restored", http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t), HTTPClient: server.Client(), HealthAttempts: 1}
	pointerRestored, err := driver.recoverRuntime(
		context.Background(),
		VPSSSHConfig{Host: "localhost", User: "tester", Port: 22},
		RuntimeSpec{Kind: "static", PublicDirectory: "public"},
		HealthCheckSpec{Path: "/health", TimeoutSeconds: 2},
		VPSProjectTarget{Root: root, PublicRoot: publicRoot, HealthBaseURL: server.URL},
		currentPath,
		"",
		"",
		false,
	)
	if err != nil || !pointerRestored {
		t.Fatalf("recoverRuntime() = (%t, %v), want restored pointer state and successful recovery", pointerRestored, err)
	}
	if !probeSawRestoredRoot {
		t.Fatal("recovery health check ran before the original public root was restored")
	}
	if _, err := os.Lstat(currentPath); !os.IsNotExist(err) {
		t.Fatalf("initial-deployment current pointer remains after recovery: %v", err)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("public-root preservation backup remains after recovery: %v", err)
	}
}

func TestWaitHealthHonorsConfiguredTimeoutWithCustomClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	driver := &VPSReleaseDriver{HTTPClient: &http.Client{}, HealthAttempts: 1}
	started := time.Now()
	err := driver.waitHealth(ctx, HealthCheckSpec{Kind: "readiness", Path: "/health/ready", TimeoutSeconds: 1}, server.URL)
	if err == nil {
		t.Fatal("waitHealth() error = nil, want configured request timeout")
	}
	if ctx.Err() != nil || time.Since(started) >= 3*time.Second {
		t.Fatalf("waitHealth() took %s or exhausted parent context; configured timeout was not enforced", time.Since(started))
	}
}

func TestVPSExampleManifestsValidate(t *testing.T) {
	for _, directory := range []string{"../examples/vps/go", "../examples/vps/php", "../examples/vps/nflow", "../examples/vps/nflow/ui"} {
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
