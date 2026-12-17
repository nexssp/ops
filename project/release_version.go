package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var releaseVersionTagPattern = regexp.MustCompile(`^v(?:0|[1-9][0-9]{0,62})\.(?:0|[1-9][0-9]{0,62})\.(?:0|[1-9][0-9]{0,62})$`)

func resolveGitVersionTag(ctx context.Context, projectDir string) (string, string, error) {
	rootOutput, err := runReleaseGitCommand(ctx, projectDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", fmt.Errorf("locate the project Git repository: %w", err)
	}
	gitRoot := strings.TrimSpace(string(rootOutput))
	if gitRoot == "" {
		return "", "", fmt.Errorf("locate the project Git repository: Git returned an empty root path")
	}
	status, err := runReleaseGitCommand(ctx, gitRoot, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return "", "", fmt.Errorf("check Git working tree before release build: %w", err)
	}
	if strings.TrimSpace(string(status)) != "" {
		return "", "", fmt.Errorf("Git working tree is not clean; commit, stash, or remove these changes before building: %s", formatDirtyGitStatus(status))
	}

	headOutput, err := runReleaseGitCommand(ctx, gitRoot, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("resolve Git HEAD before release build: %w", err)
	}
	commit := strings.TrimSpace(string(headOutput))
	if !gitCommitPattern.MatchString(commit) {
		return "", "", fmt.Errorf("Git returned an unsupported HEAD commit identifier")
	}

	tagOutput, err := runReleaseGitCommand(ctx, gitRoot, "tag", "--points-at", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("list version tags at Git HEAD: %w", err)
	}
	var versionTags []string
	for _, tag := range strings.Fields(string(tagOutput)) {
		if releaseVersionTagPattern.MatchString(tag) {
			versionTags = append(versionTags, tag)
		}
	}
	if len(versionTags) == 0 {
		return "", "", fmt.Errorf("release build requires an exact vX.Y.Z tag pointing at HEAD; create and checkout the version tag before building")
	}
	if len(versionTags) > 1 {
		return "", "", fmt.Errorf("multiple vX.Y.Z tags point at HEAD (%s); keep exactly one release tag at HEAD before building", strings.Join(versionTags, ", "))
	}
	return versionTags[0], commit, nil
}

func runReleaseGitCommand(ctx context.Context, projectDir string, arguments ...string) ([]byte, error) {
	commandArguments := append([]string{"-C", projectDir}, arguments...)
	command := exec.CommandContext(ctx, "git", commandArguments...)
	output, err := command.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(safeTerminalText(string(output)))
		if detail != "" {
			return nil, fmt.Errorf("git %s failed: %w (%s)", arguments[0], err, detail)
		}
		return nil, fmt.Errorf("git %s failed: %w", arguments[0], err)
	}
	return output, nil
}

func formatDirtyGitStatus(status []byte) string {
	lines := strings.Split(strings.TrimSpace(string(status)), "\n")
	const maxEntries = 12
	if len(lines) > maxEntries {
		lines = append(lines[:maxEntries], fmt.Sprintf("... and %d more change(s)", len(strings.Split(strings.TrimSpace(string(status)), "\n"))-maxEntries))
	}
	for index, line := range lines {
		lines[index] = safeTerminalText(strings.TrimSpace(line))
	}
	return strings.Join(lines, "; ")
}

func resolveReleaseTagCommit(ctx context.Context, projectDir, tag string) (string, error) {
	if !releaseVersionTagPattern.MatchString(tag) {
		return "", fmt.Errorf("invalid release version tag %q", tag)
	}
	output, err := runReleaseGitCommand(ctx, projectDir, "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(output))
	if !gitCommitPattern.MatchString(commit) {
		return "", fmt.Errorf("Git returned an unsupported commit for release tag %q", tag)
	}
	return commit, nil
}

func verifyGitVersionTagAtHead(ctx context.Context, projectDir, tag, expectedCommit string) error {
	headOutput, err := runReleaseGitCommand(ctx, projectDir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("verify Git HEAD after build: %w", err)
	}
	if strings.TrimSpace(string(headOutput)) != expectedCommit {
		return fmt.Errorf("Git HEAD changed while building release %q; the artifact was not saved", tag)
	}
	tagCommit, err := resolveReleaseTagCommit(ctx, projectDir, tag)
	if err != nil {
		return fmt.Errorf("verify release tag %q after build: %w", tag, err)
	}
	if tagCommit != expectedCommit {
		return fmt.Errorf("release tag %q changed while building; the artifact was not saved", tag)
	}
	status, err := runReleaseGitCommand(ctx, projectDir, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("verify Git working tree after build: %w", err)
	}
	if strings.TrimSpace(string(status)) != "" {
		return fmt.Errorf("Git working tree became dirty during release build %q; artifact was not saved: %s", tag, formatDirtyGitStatus(status))
	}
	return nil
}

func verifyBuiltReleaseTag(ctx context.Context, project ProjectContext, releaseID string) error {
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		return err
	}
	if !releaseVersionTagPattern.MatchString(releaseID) {
		if plan.GitTag != "" {
			return fmt.Errorf("local release plan contains version-tag provenance for a non-version release ID")
		}
		return nil
	}
	if plan.GitTag != releaseID || !validReleaseTagProvenance(plan.GitTag, plan.GitCommit, releaseID) {
		return fmt.Errorf("release %q is missing valid Git version-tag provenance", releaseID)
	}
	tagCommit, err := resolveReleaseTagCommit(ctx, project.Dir, plan.GitTag)
	if err != nil {
		return fmt.Errorf("verify release tag %q before upload or activation: %w", plan.GitTag, err)
	}
	if tagCommit != plan.GitCommit {
		return fmt.Errorf("release tag %q now points to a different commit than its cached artifact; create a new version tag before uploading or activating", plan.GitTag)
	}
	return nil
}

func acquireReleaseBuildLock(project ProjectContext, releaseID string) (func() error, error) {
	return acquireReleaseOperationLock(project, releaseID)
}

func acquireReleaseOperationLock(project ProjectContext, releaseID string) (func() error, error) {
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, fmt.Errorf("create private local release cache: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return nil, fmt.Errorf("secure local release cache: %w", err)
	}
	lockPath := filepath.Join(directory, releaseID+".build.lock")
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("a release operation for %q is already running or a stale lock exists at %s; confirm no release operation is active before removing the lock", releaseID, lockPath)
		}
		return nil, fmt.Errorf("create local release operation lock at %s: %w", lockPath, err)
	}
	owner := fmt.Sprintf("pid=%d\nstarted_at=%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(lockPath, "owner"), []byte(owner), 0o600); err != nil {
		cleanupErr := os.RemoveAll(lockPath)
		if cleanupErr != nil {
			return nil, fmt.Errorf("write local release operation lock: %v; clean up failed lock: %w", err, cleanupErr)
		}
		return nil, fmt.Errorf("write local release operation lock: %w", err)
	}
	return func() error {
		if err := os.RemoveAll(lockPath); err != nil {
			return fmt.Errorf("remove local release operation lock at %s: %w", lockPath, err)
		}
		return nil
	}, nil
}

func validReleaseTagProvenance(tag, commit, releaseID string) bool {
	if tag == "" && commit == "" {
		return true
	}
	return tag == releaseID && releaseVersionTagPattern.MatchString(tag) && gitCommitPattern.MatchString(commit)
}
