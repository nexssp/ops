package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPathsOnDifferentVolumes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows paths have volume names only on Windows")
	}
	if !pathsOnDifferentVolumes(`D:\Desktop\project`, `C:\Users\operator\AppData\Roaming\nexss\ops\targets.yml`) {
		t.Fatal("expected project and user config on different drives to be treated as separate volumes")
	}
	if pathsOnDifferentVolumes(`D:\Desktop\project`, `d:\private\targets.yml`) {
		t.Fatal("paths on the same drive should not be treated as different volumes")
	}
}

func TestRunTargetSetupUsesManifestRootTemplateAsDefault(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.RootTemplate = "/home/{username}/apps/{project}"
	manifest.OPS.Deployment.Runtime = RuntimeSpec{Kind: "static"}
	manifest.OPS.Deployment.Environment = nil
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Observability = OpenObserveSpec{}
	manifest.OPS.Deployment.Hooks.Backup = nil
	manifest.OPS.Setup.Settings = nil
	project := testProjectContext(t, manifest)
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	ui := &fakeSetupUI{
		interactive: true,
		prompts:     []string{"vps.example.test", "nexss-boost", "", "", "", "", "https://boost.example.test"},
		confirms:    []bool{true},
	}

	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
		t.Fatalf("RunTargetSetup() error = %v", err)
	}
	profiles, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatalf("LoadTargetProfiles() error = %v", err)
	}
	got := profiles.Profiles["production"].Projects[project.Manifest.Project.Name].Root
	if want := "/home/nexss-boost/apps/project-example"; got != want {
		t.Fatalf("saved release root = %q, want %q", got, want)
	}
}

func TestEnsureTargetProfilesPathOutsideProject(t *testing.T) {
	temp := t.TempDir()
	projectDir := filepath.Join(temp, "repo")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	privateDir := filepath.Join(temp, "private")
	if err := os.MkdirAll(privateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("rejects path inside repository", func(t *testing.T) {
		path := filepath.Join(projectDir, "config", "targets.yml")
		if err := ensureTargetProfilesPathOutsideProject(path, projectDir); err == nil {
			t.Fatal("expected repository-local target profile to be rejected")
		}
	})

	t.Run("allows private path outside repository", func(t *testing.T) {
		path := filepath.Join(privateDir, "ops", "targets.yml")
		if err := ensureTargetProfilesPathOutsideProject(path, projectDir); err != nil {
			t.Fatalf("external target profile path was rejected: %v", err)
		}
	})

	t.Run("rejects symlinked parent into repository", func(t *testing.T) {
		alias := filepath.Join(privateDir, "repo-link")
		if err := os.Symlink(projectDir, alias); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		path := filepath.Join(alias, "targets.yml")
		if err := ensureTargetProfilesPathOutsideProject(path, projectDir); err == nil {
			t.Fatal("expected symlinked repository path to be rejected")
		}
	})

	t.Run("rejects existing file symlink into repository", func(t *testing.T) {
		target := filepath.Join(projectDir, "targets.yml")
		if err := os.WriteFile(target, []byte("version: 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(privateDir, "targets.yml")
		if err := os.Symlink(target, alias); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		if err := ensureTargetProfilesPathOutsideProject(alias, projectDir); err == nil {
			t.Fatal("expected file symlink into repository to be rejected")
		}
	})
}
