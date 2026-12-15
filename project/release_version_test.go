package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseVersionTagPatternAcceptsOnlyCanonicalVersions(t *testing.T) {
	for _, test := range []struct {
		tag   string
		valid bool
	}{
		{tag: "v0.0.0", valid: true},
		{tag: "v1.2.3", valid: true},
		{tag: "v123456789012345678901234567890123456789012345678901234567890123.0.0", valid: true},
		{tag: "1.2.3"},
		{tag: "v01.2.3"},
		{tag: "v1.02.3"},
		{tag: "v1.2.03"},
		{tag: "v1.2"},
		{tag: "v1.2.3-rc.1"},
		{tag: "v1.2.3+build.1"},
		{tag: "v1234567890123456789012345678901234567890123456789012345678901234.0.0"},
	} {
		t.Run(test.tag, func(t *testing.T) {
			if got := releaseVersionTagPattern.MatchString(test.tag); got != test.valid {
				t.Fatalf("releaseVersionTagPattern.MatchString(%q) = %t, want %t", test.tag, got, test.valid)
			}
			if got := safeReleaseIDPattern.MatchString(test.tag); got != test.valid {
				t.Fatalf("safeReleaseIDPattern.MatchString(%q) = %t, want %t", test.tag, got, test.valid)
			}
		})
	}
}

func TestResolveGitVersionTagRequiresCleanUniqueCanonicalTag(t *testing.T) {
	tests := []struct {
		name         string
		tags         []string
		dirty        bool
		untracked    bool
		tagNotAtHead bool
		wantErr      string
	}{
		{name: "clean tagged head", tags: []string{"v1.2.3"}},
		{name: "missing version tag", wantErr: "requires an exact vX.Y.Z tag"},
		{name: "noncanonical tag", tags: []string{"v1.2.3-rc.1"}, wantErr: "requires an exact vX.Y.Z tag"},
		{name: "ambiguous version tags", tags: []string{"v1.2.3", "v2.0.0"}, wantErr: "multiple vX.Y.Z tags"},
		{name: "dirty tracked tree", tags: []string{"v1.2.3"}, dirty: true, wantErr: "Git working tree is not clean"},
		{name: "untracked file", tags: []string{"v1.2.3"}, untracked: true, wantErr: "Git working tree is not clean"},
		{name: "tag not at head", tags: []string{"v1.2.3"}, tagNotAtHead: true, wantErr: "requires an exact vX.Y.Z tag"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "tracked.txt"), []byte("baseline\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			initReleaseTestGitRepo(t, directory, test.tags...)
			if test.dirty {
				if err := os.WriteFile(filepath.Join(directory, "tracked.txt"), []byte("modified\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.untracked {
				if err := os.WriteFile(filepath.Join(directory, "untracked.txt"), []byte("untracked\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.tagNotAtHead {
				runReleaseTestGit(t, directory, "commit", "--allow-empty", "-m", "new untagged commit")
			}
			tag, commit, err := resolveGitVersionTag(context.Background(), directory)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("resolveGitVersionTag() error = %v, want substring %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveGitVersionTag() error = %v", err)
			}
			if tag != test.tags[0] || !gitCommitPattern.MatchString(commit) {
				t.Fatalf("resolveGitVersionTag() = (%q, %q), want tag %q and a full commit", tag, commit, test.tags[0])
			}
		})
	}
}

func TestDirectBuildRejectsDirtyOrInvalidTagBeforeRunningCommands(t *testing.T) {
	tests := []struct {
		name         string
		tags         []string
		dirty        bool
		untracked    bool
		tagNotAtHead bool
		wantErr      string
	}{
		{name: "no tag", wantErr: "requires an exact vX.Y.Z tag"},
		{name: "noncanonical tag", tags: []string{"v1.2.3-rc.1"}, wantErr: "requires an exact vX.Y.Z tag"},
		{name: "multiple tags", tags: []string{"v1.2.3", "v2.0.0"}, wantErr: "multiple vX.Y.Z tags"},
		{name: "dirty tree", tags: []string{"v1.2.3"}, dirty: true, wantErr: "Git working tree is not clean"},
		{name: "untracked file", tags: []string{"v1.2.3"}, untracked: true, wantErr: "Git working tree is not clean"},
		{name: "tag not at head", tags: []string{"v1.2.3"}, tagNotAtHead: true, wantErr: "requires an exact vX.Y.Z tag"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			project, driver, _ := newVersionedBuildFixture(t, test.tags...)
			if test.dirty {
				if err := os.WriteFile(filepath.Join(project.Dir, "uncommitted.txt"), []byte("dirty\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.untracked {
				if err := os.WriteFile(filepath.Join(project.Dir, "untracked.txt"), []byte("untracked\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.tagNotAtHead {
				runReleaseTestGit(t, project.Dir, "commit", "--allow-empty", "-m", "new untagged commit")
			}
			if _, err := driver.Build(context.Background(), project, nil); err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Build() error = %v, want substring %q", err, test.wantErr)
			}
			if _, err := os.Stat(filepath.Join(project.Dir, "build-count")); !os.IsNotExist(err) {
				t.Fatalf("build command ran despite invalid source state: stat error = %v", err)
			}
		})
	}
}

func TestDirectBuildReusesVerifiedArtifactWithoutRebuilding(t *testing.T) {
	project, driver, tag := newVersionedBuildFixture(t, "v1.2.3")
	var firstProgress []string
	ctx := withBuildProgressReporter(context.Background(), func(message string) {
		firstProgress = append(firstProgress, message)
	})
	firstID, err := driver.Build(ctx, project, nil)
	if err != nil {
		t.Fatalf("first Build() error = %v", err)
	}
	if firstID != tag {
		t.Fatalf("first Build() release ID = %q, want version tag %q", firstID, tag)
	}
	countPath := filepath.Join(project.Dir, "build-count")
	firstCount, err := os.ReadFile(countPath)
	if err != nil {
		t.Fatalf("read first build count: %v", err)
	}

	var secondProgress []string
	ctx = withBuildProgressReporter(context.Background(), func(message string) {
		secondProgress = append(secondProgress, message)
	})
	secondID, err := driver.Build(ctx, project, nil)
	if err != nil {
		t.Fatalf("second Build() error = %v", err)
	}
	if secondID != tag {
		t.Fatalf("second Build() release ID = %q, want version tag %q", secondID, tag)
	}
	secondCount, err := os.ReadFile(countPath)
	if err != nil {
		t.Fatalf("read second build count: %v", err)
	}
	if string(secondCount) != string(firstCount) || strings.Count(string(secondCount), "run\n") != 1 {
		t.Fatalf("build command ran again: count after first = %q, after second = %q", firstCount, secondCount)
	}
	if !containsString(secondProgress, "Reusing verified cached artifact for v1.2.3; build commands were not run.") {
		t.Fatalf("second build progress = %v, want explicit cache reuse status", secondProgress)
	}
	plan, err := loadReleasePlan(project, tag)
	if err != nil {
		t.Fatalf("load cached release plan: %v", err)
	}
	if plan.GitTag != tag || plan.GitCommit == "" {
		t.Fatalf("cached version provenance = (%q, %q), want tag %q and commit", plan.GitTag, plan.GitCommit, tag)
	}
	if !containsString(firstProgress, "Building release v1.2.3 from clean tagged commit") {
		t.Fatalf("first build progress = %v, want versioned build status", firstProgress)
	}
}

func TestDirectBuildFailsClosedOnIncompleteOrMismatchedCache(t *testing.T) {
	for _, scenario := range []string{"missing checksum", "mismatched commit"} {
		t.Run(scenario, func(t *testing.T) {
			project, driver, tag := newVersionedBuildFixture(t, "v1.2.3")
			if _, err := driver.Build(context.Background(), project, nil); err != nil {
				t.Fatalf("initial Build() error = %v", err)
			}
			countPath := filepath.Join(project.Dir, "build-count")
			before, err := os.ReadFile(countPath)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "missing checksum":
				directory, err := builtArtifactDirectory(project)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(directory, tag+".tar.gz.sha256")); err != nil {
					t.Fatal(err)
				}
			case "mismatched commit":
				plan, err := loadReleasePlan(project, tag)
				if err != nil {
					t.Fatal(err)
				}
				plan.GitCommit = strings.Repeat("0", 40)
				if plan.GitCommit == mustTestGitHead(t, project.Dir) {
					plan.GitCommit = strings.Repeat("1", 40)
				}
				if err := writeReleasePlan(project, tag, plan); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := driver.Build(context.Background(), project, nil); err == nil || !strings.Contains(err.Error(), "refusing to rebuild") {
				t.Fatalf("Build() error = %v, want fail-closed cache error", err)
			}
			after, err := os.ReadFile(countPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Fatalf("build command ran after cache failure: before %q, after %q", before, after)
			}
		})
	}
}

func TestRetaggedCachedReleaseIsRejectedBeforeUploadAndActivation(t *testing.T) {
	project, driver, tag := newVersionedBuildFixture(t, "v1.2.3")
	if _, err := driver.Build(context.Background(), project, nil); err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	runReleaseTestGit(t, project.Dir, "commit", "--allow-empty", "-m", "new corrected version")
	runReleaseTestGit(t, project.Dir, "tag", "--force", tag, "HEAD")

	if _, err := driver.Build(context.Background(), project, nil); err == nil || !strings.Contains(err.Error(), "does not match current commit") {
		t.Fatalf("Build() after retag error = %v, want refusal to reuse or replace old artifact", err)
	}
	profile := VPSProfile{}
	binding := VPSProjectTarget{}
	if err := driver.Upload(context.Background(), project, profile, binding, tag); err == nil || !strings.Contains(err.Error(), "different commit") {
		t.Fatalf("Upload() after retag error = %v, want stale provenance rejection", err)
	}
	if err := driver.Activate(context.Background(), project, profile, binding, nil, tag); err == nil || !strings.Contains(err.Error(), "different commit") {
		t.Fatalf("Activate() after retag error = %v, want stale provenance rejection", err)
	}
}

func TestDirectBuildDoesNotSaveArtifactWhenBuildDirtiesWorktree(t *testing.T) {
	project, driver, tag := newVersionedBuildFixture(t, "v1.2.3")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for direct build tests")
	}
	project.Manifest.OPS.Deployment.Build = []CommandSpec{{Run: []string{sh, "-c", "printf 'modified source\\n' > source.txt; mkdir -p dist; printf 'artifact\\n' > dist/app"}, Dir: "."}}
	if _, err := driver.Build(context.Background(), project, nil); err == nil || !strings.Contains(err.Error(), "working tree became dirty during release build") {
		t.Fatalf("Build() error = %v, want post-build dirty-tree rejection", err)
	}
	if _, err := loadBuiltArtifact(project, tag); err == nil {
		t.Fatal("Build() saved an artifact from a build that modified the tagged source tree")
	}
}

func newVersionedBuildFixture(t *testing.T, tags ...string) (ProjectContext, *VPSReleaseDriver, string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for direct build tests")
	}
	project := testProjectContext(t, deploymentTestManifest())
	deployment := project.Manifest.OPS.Deployment
	deployment.Artifact = ArtifactSpec{Path: "dist"}
	deployment.Build = []CommandSpec{{Run: []string{sh, "-c", "printf 'run\\n' >> build-count; mkdir -p dist; printf 'verified artifact\\n' > dist/app"}, Dir: "."}}
	if err := os.WriteFile(filepath.Join(project.Dir, ".gitignore"), []byte("/dist/\n/build-count\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Dir, "source.txt"), []byte("release source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initReleaseTestGitRepo(t, project.Dir, tags...)
	cacheRoot := filepath.Join(t.TempDir(), "cache")
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	tag := ""
	if len(tags) > 0 {
		tag = tags[0]
	}
	return project, &VPSReleaseDriver{}, tag
}

func initReleaseTestGitRepo(t *testing.T, directory string, tags ...string) string {
	t.Helper()
	runReleaseTestGit(t, directory, "init", "--quiet")
	runReleaseTestGit(t, directory, "config", "user.name", "OPS tests")
	runReleaseTestGit(t, directory, "config", "user.email", "ops-tests@example.invalid")
	runReleaseTestGit(t, directory, "add", "--all")
	runReleaseTestGit(t, directory, "commit", "--quiet", "-m", "test baseline")
	commit := mustTestGitHead(t, directory)
	for _, tag := range tags {
		runReleaseTestGit(t, directory, "tag", tag)
	}
	return commit
}

func runReleaseTestGit(t *testing.T, directory string, arguments ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, arguments...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(arguments, " "), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output))
}

func mustTestGitHead(t *testing.T, directory string) string {
	t.Helper()
	return runReleaseTestGit(t, directory, "rev-parse", "HEAD")
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if strings.Contains(value, expected) {
			return true
		}
	}
	return false
}
