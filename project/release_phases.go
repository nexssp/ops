package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const releaseUploadChunkSize = 8 << 20

// BuiltReleaseRecord describes one verified release artifact in the private local cache.
type BuiltReleaseRecord struct {
	ID      string
	BuiltAt time.Time
}

// ReleasePhasesClient exposes the distinct build, upload, and activation phases.
type ReleasePhasesClient interface {
	BuildRelease(context.Context, ProjectContext) (string, error)
	UploadRelease(context.Context, ProjectContext, string) error
	ActivateRelease(context.Context, ProjectContext, string) error
}

// ReleaseActivationPreflightClient validates activation inputs without changing target state.
type ReleaseActivationPreflightClient interface {
	PreflightActivation(context.Context, ProjectContext) error
}

// Build creates a private local archive and checksum without contacting a target.
func (driver *VPSReleaseDriver) Build(ctx context.Context, project ProjectContext, buildValues map[string]string) (string, error) {
	ctx = withOperationLogName(ctx, "release build")
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil {
		return "", fmt.Errorf("deployment manifest is missing")
	}
	var releaseID string
	commitAddressed := deployment.Artifact.SourceArchive != ""
	if commitAddressed {
		var archivePath string
		var err error
		releaseID, archivePath, err = resolveSourceArchive(ctx, project.Dir, deployment.Artifact.SourceArchive)
		if err != nil {
			return "", err
		}
		exists, err := sourceArchiveAlreadyExists(archivePath)
		if err != nil {
			return "", err
		}
		if !exists {
			if err := driver.runBuild(ctx, project, deployment.Build, buildValues); err != nil {
				return "", err
			}
		}
		if err := importSourceArchive(ctx, project.Dir, deployment.Artifact, archivePath, releaseID); err != nil {
			return "", err
		}
	} else {
		return driver.buildVersionedRelease(ctx, project, deployment, buildValues)
	}
	reportBuildProgress(ctx, "Packaging local release artifact...")
	artifact, err := packageArtifact(project.Dir, deployment.Artifact)
	if err != nil {
		return "", err
	}
	defer clear(artifact)
	existing, exists, err := loadBuiltArtifactIfPresent(project, releaseID)
	if err != nil {
		return "", err
	}
	if exists {
		defer clear(existing)
		if !bytes.Equal(existing, artifact) {
			return "", fmt.Errorf("commit-addressed local release already exists with different contents")
		}
		return releaseID, nil
	}
	reportBuildProgress(ctx, "Saving local release artifact and checksum...")
	if err := saveBuiltArtifact(project, releaseID, artifact); err != nil {
		return "", err
	}
	return releaseID, nil
}

func (driver *VPSReleaseDriver) buildVersionedRelease(ctx context.Context, project ProjectContext, deployment *DeploymentSpec, buildValues map[string]string) (string, error) {
	reportBuildProgress(ctx, "Checking clean Git tree and release version tag...")
	tag, commit, err := resolveGitVersionTag(ctx, project.Dir)
	if err != nil {
		return "", err
	}
	unlock, err := acquireReleaseBuildLock(project, tag)
	if err != nil {
		return "", err
	}
	lockedTag, lockedCommit, err := resolveGitVersionTag(ctx, project.Dir)
	if err != nil {
		unlockErr := unlock()
		if unlockErr != nil {
			return "", fmt.Errorf("revalidate release source: %w (release build lock cleanup failed: %v)", err, unlockErr)
		}
		return "", err
	}
	if lockedTag != tag || lockedCommit != commit {
		unlockErr := unlock()
		if unlockErr != nil {
			return "", fmt.Errorf("Git HEAD or version tag changed while acquiring the release lock; lock cleanup failed: %w", unlockErr)
		}
		return "", fmt.Errorf("Git HEAD or version tag changed while acquiring the release lock; retry from the intended clean version tag")
	}
	releaseID, buildErr := driver.buildLockedVersionedRelease(ctx, project, deployment, buildValues, tag, commit)
	unlockErr := unlock()
	if buildErr != nil {
		if unlockErr != nil {
			return "", fmt.Errorf("%w (release build lock cleanup failed: %v)", buildErr, unlockErr)
		}
		return "", buildErr
	}
	if unlockErr != nil {
		return "", unlockErr
	}
	return releaseID, nil
}

func (driver *VPSReleaseDriver) buildLockedVersionedRelease(ctx context.Context, project ProjectContext, deployment *DeploymentSpec, buildValues map[string]string, tag, commit string) (string, error) {
	if exists, err := verifyCachedVersionedArtifact(project, tag, commit); err != nil {
		return "", err
	} else if exists {
		if err := verifyGitVersionTagAtHead(ctx, project.Dir, tag, commit); err != nil {
			return "", err
		}
		reportBuildProgress(ctx, "Reusing verified cached artifact for "+tag+"; build commands were not run.")
		return tag, nil
	}
	reportBuildProgress(ctx, "Building release "+tag+" from clean tagged commit "+commit[:12]+"...")
	if err := driver.runBuild(ctx, project, deployment.Build, buildValues); err != nil {
		return "", err
	}
	if err := verifyGitVersionTagAtHead(ctx, project.Dir, tag, commit); err != nil {
		return "", err
	}
	reportBuildProgress(ctx, "Packaging release artifact for "+tag+"...")
	artifact, err := packageArtifact(project.Dir, deployment.Artifact)
	if err != nil {
		return "", err
	}
	defer clear(artifact)
	if err := verifyGitVersionTagAtHead(ctx, project.Dir, tag, commit); err != nil {
		return "", err
	}
	reportBuildProgress(ctx, "Saving verified release artifact and version provenance...")
	if err := saveBuiltArtifactWithTagProvenance(project, tag, artifact, tag, commit); err != nil {
		return "", err
	}
	return tag, nil
}

func verifyCachedVersionedArtifact(project ProjectContext, tag, commit string) (bool, error) {
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return false, err
	}
	archivePath := filepath.Join(directory, tag+".tar.gz")
	sumPath := archivePath + ".sha256"
	planPath, err := releasePlanPath(project, tag)
	if err != nil {
		return false, err
	}
	cachePresent := false
	for _, cachePath := range []string{archivePath, sumPath, planPath} {
		if _, err := os.Lstat(cachePath); err == nil {
			cachePresent = true
		} else if !os.IsNotExist(err) {
			return false, fmt.Errorf("inspect cached release %q: %w", tag, err)
		}
	}
	if !cachePresent {
		return false, nil
	}
	artifact, err := loadBuiltArtifact(project, tag)
	if err != nil {
		return false, fmt.Errorf("cached release %q is incomplete or invalid; refusing to rebuild: %w", tag, err)
	}
	clear(artifact)
	plan, err := loadReleasePlan(project, tag)
	if err != nil {
		return false, fmt.Errorf("cached release %q has no valid version provenance; refusing to rebuild: %w", tag, err)
	}
	if plan.GitTag != tag || plan.GitCommit != commit {
		return false, fmt.Errorf("cached artifact for release tag %q does not match current commit %s; refusing to rebuild or replace it—create a new version tag for corrections", tag, commit)
	}
	return true, nil
}

// Upload resumes a previously built archive from the verified remote byte offset.
func (driver *VPSReleaseDriver) Upload(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, releaseID string) error {
	return driver.upload(ctx, project, profile, binding, releaseID, nil, "")
}

func (driver *VPSReleaseDriver) uploadToTarget(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, releaseID, expectedTargetSHA256 string) error {
	return driver.upload(ctx, project, profile, binding, releaseID, nil, expectedTargetSHA256)
}

func (driver *VPSReleaseDriver) uploadWithTargetRebind(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, releaseID string, mismatch *releasePlanTargetMismatchError) error {
	if mismatch == nil {
		return fmt.Errorf("release target rebind confirmation is invalid")
	}
	return driver.upload(ctx, project, profile, binding, releaseID, mismatch, mismatch.currentTargetSHA256)
}

func (driver *VPSReleaseDriver) upload(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, releaseID string, mismatch *releasePlanTargetMismatchError, expectedTargetSHA256 string) (uploadErr error) {
	ctx = withOperationLogName(ctx, "release upload")
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("invalid release identifier")
	}
	unlock, err := acquireReleaseOperationLock(project, releaseID)
	if err != nil {
		return err
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			if uploadErr == nil {
				uploadErr = unlockErr
			} else {
				uploadErr = fmt.Errorf("%w (release operation lock cleanup failed: %v)", uploadErr, unlockErr)
			}
		}
	}()
	artifact, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		return fmt.Errorf("verify local release %q before upload: %w", releaseID, err)
	}
	defer clear(artifact)
	if err := verifyBuiltReleaseTag(ctx, project, releaseID); err != nil {
		return err
	}
	if mismatch == nil {
		var targetDigest string
		targetDigest, err = verifyReleasePlanUploadTarget(project, releaseID, profile, binding)
		if err == nil && expectedTargetSHA256 != "" && targetDigest != expectedTargetSHA256 {
			err = fmt.Errorf("configured target changed after confirmation; no upload was started")
		}
		if err == nil {
			err = bindReleasePlanTargetFingerprint(project, releaseID, profile, binding, targetDigest)
		}
	} else {
		if expectedTargetSHA256 != "" && expectedTargetSHA256 != mismatch.currentTargetSHA256 {
			return fmt.Errorf("confirmed target changed after confirmation; no upload was started")
		}
		err = rebindReleasePlanTarget(project, releaseID, profile, binding, mismatch)
	}
	if err != nil {
		return err
	}
	digest := sha256.Sum256(artifact)
	digestText := hex.EncodeToString(digest[:])
	incomingDir := path.Join(binding.Root, "incoming", releaseID)
	archivePath := path.Join(incomingDir, "release.tar.gz")
	partialPath := archivePath + ".partial"
	sumPath := archivePath + ".sha256"
	state, err := driver.uploadState(ctx, profile.SSH, binding.Root, incomingDir, archivePath, partialPath, sumPath, digestText)
	if err != nil {
		return err
	}
	if state.complete {
		return nil
	}
	if state.offset > int64(len(artifact)) {
		return fmt.Errorf("remote release upload is larger than the local artifact")
	}
	verifyPrefix := func(offset int64) error {
		if offset == 0 {
			return nil
		}
		prefixDigest := sha256.Sum256(artifact[:offset])
		if err := driver.verifyUploadPrefix(ctx, profile.SSH, partialPath, offset, hex.EncodeToString(prefixDigest[:])); err != nil {
			return fmt.Errorf("remote partial release does not match the local artifact at byte %d: %w", offset, err)
		}
		return nil
	}
	if err := verifyPrefix(state.offset); err != nil {
		return err
	}
	for offset := state.offset; offset < int64(len(artifact)); {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := offset + releaseUploadChunkSize
		if end > int64(len(artifact)) {
			end = int64(len(artifact))
		}
		program := uploadChunkScript(incomingDir, partialPath, offset, end)
		if err := driver.runRemoteScript(ctx, profile.SSH, program, nil, artifact[offset:end]); err != nil {
			state, checkErr := driver.uploadState(ctx, profile.SSH, binding.Root, incomingDir, archivePath, partialPath, sumPath, digestText)
			if checkErr != nil {
				return errors.Join(fmt.Errorf("upload release chunk at byte %d: %w", offset, err), fmt.Errorf("check remote resume state after upload failure: %w", checkErr))
			}
			if state.complete {
				return nil
			}
			if state.offset <= offset || state.offset > int64(len(artifact)) {
				return fmt.Errorf("release upload failed at byte %d: %w", offset, err)
			}
			if err := verifyPrefix(state.offset); err != nil {
				return err
			}
			offset = state.offset
			continue
		}
		offset = end
	}
	if err := driver.runRemoteScript(ctx, profile.SSH, finalizeUploadScript(archivePath, partialPath, sumPath, int64(len(artifact)), digestText), nil, nil); err != nil {
		state, checkErr := driver.uploadState(ctx, profile.SSH, binding.Root, incomingDir, archivePath, partialPath, sumPath, digestText)
		if checkErr == nil && state.complete {
			return nil
		}
		finalizeErr := fmt.Errorf("finalize release upload: %w", err)
		if checkErr != nil {
			return errors.Join(finalizeErr, fmt.Errorf("verify remote upload after finalization failure: %w", checkErr))
		}
		return fmt.Errorf("%w; target did not report a verified complete archive", finalizeErr)
	}
	return nil
}

// Activate consumes a verified staged upload and applies declared deployment policy.
func (driver *VPSReleaseDriver) Activate(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values map[string]string, releaseID string) error {
	ctx = withOperationLogName(ctx, "release activation")
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil {
		return fmt.Errorf("deployment manifest is missing")
	}
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("invalid release identifier")
	}
	artifact, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		return err
	}
	if err := verifyBuiltReleaseTag(ctx, project, releaseID); err != nil {
		clear(artifact)
		return err
	}
	digest := sha256.Sum256(artifact)
	digestText := hex.EncodeToString(digest[:])
	clear(artifact)
	if err := verifyReleasePlanTarget(project, releaseID, profile, binding); err != nil {
		return err
	}
	if err := driver.validatePublicRoot(ctx, profile.SSH, deployment.Runtime, binding); err != nil {
		return fmt.Errorf("external public root is unsafe, unavailable, or conflicts with the configured deployment: %w", err)
	}
	if deployment.Runtime.Kind == "systemd" && deployment.Runtime.SystemdScope == "user" {
		if err := driver.checkUserService(ctx, profile.SSH, effectiveRuntimeServiceName(deployment.Runtime, binding.Service)); err != nil {
			return fmt.Errorf("site-user systemd manager or service is unavailable: %w", err)
		}
	}
	if deployment.Runtime.EnvironmentFileLink != "" && binding.EnvironmentFile == "" {
		return fmt.Errorf("target profile must configure an external environment_file for the declared runtime link")
	}
	if deployment.Runtime.EnvironmentFileLink != "" && len(values) == 0 {
		program := "set -eu; if [ -L " + shellQuote(binding.EnvironmentFile) + " ] || [ ! -f " + shellQuote(binding.EnvironmentFile) + " ]; then exit 2; fi"
		if err := driver.runRemoteScript(ctx, profile.SSH, program, nil, nil); err != nil {
			return fmt.Errorf("declared external environment file must already exist when no runtime values are configured: %w", err)
		}
	}
	if err := driver.prepareUploadedRelease(ctx, profile.SSH, binding.Root, releaseID, digestText); err != nil {
		return fmt.Errorf("uploaded release is unavailable or failed integrity verification: %w", err)
	}
	releasePath := path.Join(binding.Root, "releases", releaseID)
	currentPath := path.Join(binding.Root, "current")
	previousPath := path.Join(binding.Root, "previous")
	if deployment.Runtime.PublicDirectory != "" {
		publicPath := path.Join(releasePath, filepath.ToSlash(deployment.Runtime.PublicDirectory))
		if err := driver.validateReleasePublicDirectory(ctx, profile.SSH, releasePath, publicPath); err != nil {
			return fmt.Errorf("release is missing its declared public directory: %w", err)
		}
	}
	if binding.EnvironmentFile == "" && len(values) > 0 {
		return fmt.Errorf("target profile must configure an external environment_file for declared runtime values")
	}
	oldCurrent, err := driver.readlink(ctx, profile.SSH, currentPath)
	if err != nil {
		readErr := fmt.Errorf("inspect current code release pointer over strict-host SSH: %w", err)
		if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, ""); cleanupErr != nil {
			return errors.Join(readErr, fmt.Errorf("clean up unactivated release: %w", cleanupErr))
		}
		return readErr
	}
	managedOldCurrent := oldCurrent != "" && pathWithinReleaseRoot(binding.Root, oldCurrent)
	if oldCurrent != "" && !managedOldCurrent && !isReleaseDirectoryPointer(oldCurrent) {
		failure := fmt.Errorf("current release pointer is outside the configured releases directory")
		if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, ""); cleanupErr != nil {
			return errors.Join(failure, fmt.Errorf("clean up unactivated release: %w", cleanupErr))
		}
		return failure
	}
	if managedOldCurrent && binding.EnvironmentFile != "" {
		if err := driver.saveReleaseEnvironmentSnapshot(ctx, profile.SSH, oldCurrent, binding.EnvironmentFile, nil); err != nil {
			failure := fmt.Errorf("record the current release's runtime environment revision: %w", err)
			if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, ""); cleanupErr != nil {
				return errors.Join(failure, fmt.Errorf("cleanup after failed environment snapshot: %w", cleanupErr))
			}
			return fmt.Errorf("could not safely record the current release's runtime environment revision; deployment stopped before changing the environment: %w", err)
		}
	}
	environmentBackup := ""
	var environmentRevision []byte
	if len(values) > 0 {
		environmentRevision, err = environmentFile(values)
		if err != nil {
			return err
		}
		defer clear(environmentRevision)
		environmentBackup = binding.EnvironmentFile + ".ops-previous"
		if err := driver.installEnvironment(ctx, profile.SSH, binding.EnvironmentFile, environmentBackup, binding.EnvironmentFileMode, binding.EnvironmentFileGroup, environmentRevision); err != nil {
			return errors.Join(AdapterError{Code: "recovery_failed"}, fmt.Errorf("install runtime environment before activation: %w", err))
		}
	}
	if binding.EnvironmentFile != "" {
		if err := driver.saveReleaseEnvironmentSnapshot(ctx, profile.SSH, releasePath, binding.EnvironmentFile, environmentRevision); err != nil {
			failure := fmt.Errorf("save runtime environment revision for code release: %w", err)
			if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, environmentBackup); cleanupErr != nil {
				return errors.Join(failure, fmt.Errorf("cleanup after failed environment snapshot: %w", cleanupErr))
			}
			return failure
		}
	}
	if deployment.Runtime.EnvironmentFileLink != "" {
		linkPath := path.Join(releasePath, filepath.ToSlash(deployment.Runtime.EnvironmentFileLink))
		program := "set -eu; if [ -L " + shellQuote(linkPath) + " ] && [ \"$(readlink -- " + shellQuote(linkPath) + ")\" = " + shellQuote(binding.EnvironmentFile) + " ]; then exit 0; fi; test ! -e " + shellQuote(linkPath) + " && test ! -L " + shellQuote(linkPath) + "; mkdir -p -- " + shellQuote(path.Dir(linkPath)) + "; ln -s -- " + shellQuote(binding.EnvironmentFile) + " " + shellQuote(linkPath)
		if err := driver.runRemoteScript(ctx, profile.SSH, program, nil, nil); err != nil {
			failure := fmt.Errorf("link external environment file into release: %w", err)
			if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, environmentBackup); cleanupErr != nil {
				return errors.Join(failure, fmt.Errorf("cleanup after failed environment link: %w", cleanupErr))
			}
			return failure
		}
	}
	if hasConfiguredBackup(deployment) {
		if err := driver.runConfiguredBackup(ctx, project, profile, binding, values, "activate", releaseID, releasePath); err != nil {
			backupFailure := fmt.Errorf("pre-activation backup failed; code and environment were not activated: %w", err)
			if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, environmentBackup); cleanupErr != nil {
				backupFailure = errors.Join(backupFailure, fmt.Errorf("cleanup failed: %w", cleanupErr))
			}
			return backupFailure
		}
	}
	for _, hook := range deployment.Hooks.BeforeActivate {
		workdir := path.Join(releasePath, filepath.ToSlash(hook.Dir))
		if hook.Dir == "" {
			workdir = releasePath
		}
		if err := driver.runRemoteCommandWithOutput(ctx, profile.SSH, hook.Run, workdir, values); err != nil {
			variableNames := make([]string, 0, len(values))
			for name := range values {
				variableNames = append(variableNames, name)
			}
			sort.Strings(variableNames)
			available := strings.Join(variableNames, ", ")
			if available == "" {
				available = "none"
			}
			hookFailure := fmt.Errorf("deployment pre-activation hook failed; verify required runtime variables in nexssops setup for the selected target profile (available: %s): %w", available, err)
			if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, environmentBackup); cleanupErr != nil {
				return errors.Join(
					hookFailure,
					fmt.Errorf("cleanup after failed pre-activation hook: %w", cleanupErr),
				)
			}
			return hookFailure
		}
	}
	if deployment.Runtime.PublicDirectory != "" {
		publicPath := path.Join(releasePath, filepath.ToSlash(deployment.Runtime.PublicDirectory))
		if err := driver.validateReleasePublicDirectory(ctx, profile.SSH, releasePath, publicPath); err != nil {
			failure := fmt.Errorf("pre-activation hook removed or invalidated the declared public directory: %w", err)
			if cleanupErr := driver.abortUnactivated(ctx, profile.SSH, releasePath, binding, environmentBackup); cleanupErr != nil {
				return errors.Join(failure, fmt.Errorf("cleanup after invalid public directory: %w", cleanupErr))
			}
			return failure
		}
	}
	if err := driver.setCurrent(ctx, profile.SSH, currentPath, releasePath); err != nil {
		return driver.activationFailure(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, releasePath, "activate code release", err)
	}
	if err := driver.ensurePublicRoot(ctx, profile.SSH, deployment.Runtime, binding); err != nil {
		return driver.activationFailure(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, releasePath, "activate external public root", err)
	}
	if err := driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); err != nil {
		return driver.activationFailure(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, releasePath, "restart project service after activation", err)
	}
	if err := driver.verifyRuntimeIdentity(ctx, profile.SSH, deployment.Runtime, binding.Service, releasePath, deployment.Artifact.ExecutableFiles); err != nil {
		return driver.activationFailure(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, releasePath, "verify activated runtime identity", err)
	}
	if err := driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL); err != nil {
		return driver.activationFailure(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, releasePath, "project health check did not pass after activation", err)
	}
	if managedOldCurrent {
		if err := driver.setCurrent(ctx, profile.SSH, previousPath, oldCurrent); err != nil {
			return AdapterError{Code: "active_release_pointer_warning"}
		}
	}
	return nil
}

func (driver *VPSReleaseDriver) activationFailure(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, health HealthCheckSpec, binding VPSProjectTarget, currentPath, oldCurrent, environmentBackup, releasePath, phase string, cause error) error {
	failure := fmt.Errorf("%s: %w", phase, cause)
	pointerRestored, recoveryErr := driver.recoverRuntime(ctx, sshConfig, runtime, health, binding, currentPath, oldCurrent, environmentBackup, true)
	if recoveryErr != nil {
		failure = errors.Join(failure, fmt.Errorf("recover the previous runtime state: %w", recoveryErr))
	}
	if pointerRestored && recoveryErr == nil {
		if cleanupErr := driver.removeRemote(ctx, sshConfig, releasePath); cleanupErr != nil {
			failure = errors.Join(failure, fmt.Errorf("remove unactivated release: %w", cleanupErr))
		}
	}
	return failure
}

func (driver *VPSReleaseDriver) prepareUploadedRelease(ctx context.Context, sshConfig VPSSSHConfig, root, releaseID, expectedDigest string) error {
	if !isSHA256Digest(expectedDigest) {
		return fmt.Errorf("local release digest is invalid")
	}
	return driver.runRemoteScript(ctx, sshConfig, prepareUploadedReleaseScript(root, releaseID, expectedDigest), nil, nil)
}

func prepareUploadedReleaseScript(root, releaseID, expectedDigest string) string {
	releasePath := path.Join(root, "releases", releaseID)
	incomingDir := path.Join(root, "incoming", releaseID)
	archivePath := path.Join(incomingDir, "release.tar.gz")
	sumPath := archivePath + ".sha256"
	return `set -eu; umask 077; root=` + shellQuote(root) + `; releases="$root/releases"; target=` + shellQuote(releasePath) + `; incoming=` + shellQuote(incomingDir) + `; archive=` + shellQuote(archivePath) + `; sum=` + shellQuote(sumPath) + `; trusted=` + shellQuote(expectedDigest) + `
for directory in "$root" "$releases"; do if [ -L "$directory" ]; then exit 2; fi; done
mkdir -p -- "$releases"
[ -d "$incoming" ] && [ ! -L "$incoming" ] && [ -f "$archive" ] && [ ! -L "$archive" ] && [ -f "$sum" ] && [ ! -L "$sum" ] || exit 2
expected=$(awk 'NR==1 {print $1}' "$sum")
case "$expected" in *[!0-9a-f]*|'') exit 2 ;; esac
[ "${#expected}" -eq 64 ] && [ "$(cat "$sum")" = "$expected  release.tar.gz" ] || exit 2
[ "$expected" = "$trusted" ] || exit 2
actual=$(sha256sum "$archive" | awk '{print $1}')
[ "$actual" = "$expected" ] || exit 2
tar -tzf "$archive" | while IFS= read -r entry; do case "$entry" in /*|..|../*|*/../*|*/..|.nexss-ops-release.sha256|./.nexss-ops-release.sha256) exit 2 ;; esac; done
if [ -e "$target" ] || [ -L "$target" ]; then [ -d "$target" ] && [ ! -L "$target" ] || exit 2; marker="$target/.nexss-ops-release.sha256"; [ -f "$marker" ] && [ ! -L "$marker" ] && [ "$(cat "$marker")" = "$trusted" ] || exit 2; exit 0; fi
stage=$(mktemp -d "$releases/.ops-stage-` + releaseID + `.XXXXXXXX")
			trap 'rm -rf -- "$stage"' EXIT
			tar --no-same-owner --no-same-permissions -xzf "$archive" -C "$stage"
			printf '%s\n' "$trusted" > "$stage/.nexss-ops-release.sha256"
			chmod 0600 -- "$stage/.nexss-ops-release.sha256"
			mv -T -- "$stage" "$target"
		trap - EXIT`
}

func (driver *VPSReleaseDriver) uploadState(ctx context.Context, sshConfig VPSSSHConfig, root, incomingDir, archivePath, partialPath, sumPath, digest string) (uploadState, error) {
	program := uploadStateScript(root, incomingDir, archivePath, partialPath, sumPath, digest)
	output, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return uploadState{}, fmt.Errorf("inspect remote release upload state: %w", err)
	}
	text := strings.TrimSpace(string(output))
	if text == "COMPLETE" {
		return uploadState{complete: true}, nil
	}
	var offset int64
	if _, err := fmt.Sscanf(text, "%d", &offset); err != nil {
		return uploadState{}, fmt.Errorf("parse remote release upload state: %w", err)
	}
	if offset < 0 {
		return uploadState{}, fmt.Errorf("remote release upload state has a negative offset")
	}
	return uploadState{offset: offset}, nil
}

func (driver *VPSReleaseDriver) verifyUploadPrefix(ctx context.Context, sshConfig VPSSSHConfig, partialPath string, offset int64, digest string) error {
	_, err := driver.ssh(ctx, sshConfig, uploadPrefixScript(partialPath, offset, digest), nil, nil, true)
	if err != nil {
		return fmt.Errorf("verify remote release upload prefix: %w", err)
	}
	return nil
}

func uploadPrefixScript(partialPath string, offset int64, digest string) string {
	return `set -eu; partial=` + shellQuote(partialPath) + `; exec 9>` + shellQuote(partialPath+".lock") + `; flock -x 9
[ -f "$partial" ] && [ ! -L "$partial" ] || exit 2
size=$(wc -c < "$partial" | tr -d '[:space:]')
[ "$size" = ` + shellQuote(fmt.Sprint(offset)) + ` ] || exit 23
actual=$(head -c ` + shellQuote(fmt.Sprint(offset)) + ` "$partial" | sha256sum | awk '{print $1}')
[ "$actual" = ` + shellQuote(digest) + ` ]`
}

func uploadStateScript(root, incomingDir, archivePath, partialPath, sumPath, digest string) string {
	return `set -eu; umask 077; root=` + shellQuote(root) + `; incoming=` + shellQuote(incomingDir) + `; archive=` + shellQuote(archivePath) + `; partial=` + shellQuote(partialPath) + `; sum=` + shellQuote(sumPath) + `; expected=` + shellQuote(digest) + `
	if [ -L "$root" ]; then exit 2; fi
	mkdir -p -- "$incoming"
	[ -d "$incoming" ] && [ ! -L "$incoming" ] || exit 2
	chmod 0700 -- "$incoming"
	if [ -e "$archive" ] || [ -L "$archive" ]; then
  [ -f "$archive" ] && [ ! -L "$archive" ] || exit 2
  actual=$(sha256sum "$archive" | awk '{print $1}')
  [ "$actual" = "$expected" ] || exit 2
  printf '%s  release.tar.gz\n' "$expected" > "$sum.new"
  chmod 0600 "$sum.new"
  mv -f -- "$sum.new" "$sum"
  printf 'COMPLETE\n'
  exit 0
fi
if [ -L "$partial" ] || { [ -e "$partial" ] && [ ! -f "$partial" ]; }; then exit 2; fi
touch "$partial"
chmod 0600 "$partial"
size=$(wc -c < "$partial" | tr -d '[:space:]')
case "$size" in ''|*[!0-9]*) exit 2 ;; esac
printf '%s\n' "$size"`
}

type uploadState struct {
	offset   int64
	complete bool
}

func uploadChunkScript(incomingDir, partialPath string, offset, end int64) string {
	return `set -eu; incoming=` + shellQuote(incomingDir) + `; partial=` + shellQuote(partialPath) + `
[ -d "$incoming" ] && [ ! -L "$incoming" ] && [ -f "$partial" ] && [ ! -L "$partial" ] || exit 2
exec 9>` + shellQuote(partialPath+".lock") + `
flock -x 9
size=$(wc -c < "$partial" | tr -d '[:space:]')
[ "$size" = ` + shellQuote(fmt.Sprint(offset)) + ` ] || exit 23
cat >> "$partial"
size=$(wc -c < "$partial" | tr -d '[:space:]')
[ "$size" = ` + shellQuote(fmt.Sprint(end)) + ` ]`
}

func finalizeUploadScript(archivePath, partialPath, sumPath string, size int64, digest string) string {
	return `set -eu; archive=` + shellQuote(archivePath) + `; partial=` + shellQuote(partialPath) + `; sum=` + shellQuote(sumPath) + `
exec 9>` + shellQuote(partialPath+".lock") + `
flock -x 9
if [ -f "$archive" ] && [ ! -L "$archive" ]; then
  actual=$(sha256sum "$archive" | awk '{print $1}')
  [ "$actual" = ` + shellQuote(digest) + ` ] || exit 2
else
  actual_size=$(wc -c < "$partial" | tr -d '[:space:]')
  [ "$actual_size" = ` + shellQuote(fmt.Sprint(size)) + ` ]
  actual=$(sha256sum "$partial" | awk '{print $1}')
  [ "$actual" = ` + shellQuote(digest) + ` ]
  mv -f -- "$partial" "$archive"
fi
printf '%s  release.tar.gz\n' ` + shellQuote(digest) + ` > "$sum.new"
chmod 0600 "$sum.new"
mv -f -- "$sum.new" "$sum"`
}

func saveBuiltArtifact(project ProjectContext, releaseID string, artifact []byte) error {
	return saveBuiltArtifactWithPlan(project, releaseID, artifact, nil)
}

func saveBuiltArtifactWithPlan(project ProjectContext, releaseID string, artifact []byte, provenance *GitHubReleaseProvenance) error {
	return saveBuiltArtifactWithPlanAndTag(project, releaseID, artifact, provenance, "", "")
}

func saveBuiltArtifactWithTagProvenance(project ProjectContext, releaseID string, artifact []byte, tag, commit string) error {
	if !validReleaseTagProvenance(tag, commit, releaseID) || tag == "" {
		return fmt.Errorf("release tag provenance is invalid")
	}
	return saveBuiltArtifactWithPlanAndTag(project, releaseID, artifact, nil, tag, commit)
}

func saveBuiltArtifactWithPlanAndTag(project ProjectContext, releaseID string, artifact []byte, provenance *GitHubReleaseProvenance, tag, commit string) (saveErr error) {
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("invalid release identifier")
	}
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create private local release cache: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("secure local release cache: %w", err)
	}
	archivePath := filepath.Join(directory, releaseID+".tar.gz")
	sumPath := archivePath + ".sha256"
	planPath, err := releasePlanPath(project, releaseID)
	if err != nil {
		return err
	}
	for _, cachePath := range []string{archivePath, sumPath, planPath} {
		if _, err := os.Lstat(cachePath); err == nil {
			return fmt.Errorf("local release identifier already exists or has an incomplete cache entry")
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect local release cache file %q: %w", filepath.Base(cachePath), err)
		}
	}
	digest := sha256.Sum256(artifact)
	checksum := hex.EncodeToString(digest[:]) + "  " + filepath.Base(archivePath) + "\n"
	plan, err := newReleasePlan(project, artifact)
	if err != nil {
		return err
	}
	if provenance != nil {
		copy := *provenance
		plan.GitHubRelease = &copy
	}
	if tag != "" {
		plan.GitTag = tag
		plan.GitCommit = commit
	}
	archiveTemp, err := os.CreateTemp(directory, ".release-*.tmp")
	if err != nil {
		return fmt.Errorf("create local release archive: %w", err)
	}
	archiveTempName := archiveTemp.Name()
	defer func() {
		if err := removeReleaseCacheFile(archiveTempName); err != nil {
			saveErr = errors.Join(saveErr, fmt.Errorf("clean up temporary local release archive: %w", err))
		}
	}()
	if err := archiveTemp.Chmod(0o600); err != nil {
		return errors.Join(fmt.Errorf("secure local release archive: %w", err), closeReleaseCacheFile(archiveTemp))
	}
	written, err := archiveTemp.Write(artifact)
	if err != nil {
		return errors.Join(fmt.Errorf("write local release archive: %w", err), closeReleaseCacheFile(archiveTemp))
	}
	if written != len(artifact) {
		return errors.Join(fmt.Errorf("write local release archive: %w", io.ErrShortWrite), closeReleaseCacheFile(archiveTemp))
	}
	if err := archiveTemp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync local release archive: %w", err), closeReleaseCacheFile(archiveTemp))
	}
	if err := archiveTemp.Close(); err != nil {
		return fmt.Errorf("close local release archive: %w", err)
	}
	sumTemp, err := os.CreateTemp(directory, ".checksum-*.tmp")
	if err != nil {
		return fmt.Errorf("create local release checksum: %w", err)
	}
	sumTempName := sumTemp.Name()
	defer func() {
		if err := removeReleaseCacheFile(sumTempName); err != nil {
			saveErr = errors.Join(saveErr, fmt.Errorf("clean up temporary local release checksum: %w", err))
		}
	}()
	if err := sumTemp.Chmod(0o600); err != nil {
		return errors.Join(fmt.Errorf("secure local release checksum: %w", err), closeReleaseCacheFile(sumTemp))
	}
	written, err = io.WriteString(sumTemp, checksum)
	if err != nil {
		return errors.Join(fmt.Errorf("write local release checksum: %w", err), closeReleaseCacheFile(sumTemp))
	}
	if written != len(checksum) {
		return errors.Join(fmt.Errorf("write local release checksum: %w", io.ErrShortWrite), closeReleaseCacheFile(sumTemp))
	}
	if err := sumTemp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync local release checksum: %w", err), closeReleaseCacheFile(sumTemp))
	}
	if err := sumTemp.Close(); err != nil {
		return fmt.Errorf("close local release checksum: %w", err)
	}
	if err := os.Link(archiveTempName, archivePath); err != nil {
		return fmt.Errorf("publish local release archive: %w", err)
	}
	if err := os.Remove(archiveTempName); err != nil {
		return cleanupReleaseCacheFiles(fmt.Errorf("finish publishing local release archive: %w", err), archivePath)
	}
	if err := os.Link(sumTempName, sumPath); err != nil {
		return cleanupReleaseCacheFiles(fmt.Errorf("publish local release checksum: %w", err), archivePath)
	}
	if err := os.Remove(sumTempName); err != nil {
		return cleanupReleaseCacheFiles(fmt.Errorf("finish publishing local release checksum: %w", err), archivePath, sumPath)
	}
	if err := writeReleasePlan(project, releaseID, plan); err != nil {
		return cleanupReleaseCacheFiles(fmt.Errorf("write local release provenance: %w", err), archivePath, sumPath)
	}
	return nil
}

func closeReleaseCacheFile(file *os.File) error {
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary local release file: %w", err)
	}
	return nil
}

func removeReleaseCacheFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func cleanupReleaseCacheFiles(cause error, paths ...string) error {
	failures := []error{cause}
	for _, path := range paths {
		if err := removeReleaseCacheFile(path); err != nil {
			failures = append(failures, fmt.Errorf("remove partial local release cache file %q: %w", filepath.Base(path), err))
		}
	}
	return errors.Join(failures...)
}

func loadBuiltArtifactIfPresent(project ProjectContext, releaseID string) ([]byte, bool, error) {
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return nil, false, err
	}
	archivePath := filepath.Join(directory, releaseID+".tar.gz")
	if _, err := os.Lstat(archivePath); os.IsNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("inspect local release archive: %w", err)
	}
	artifact, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		return nil, false, err
	}
	return artifact, true, nil
}

func loadBuiltArtifact(project ProjectContext, releaseID string) ([]byte, error) {
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return nil, fmt.Errorf("invalid release identifier")
	}
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return nil, err
	}
	archivePath := filepath.Join(directory, releaseID+".tar.gz")
	sumPath := archivePath + ".sha256"
	archiveInfo, err := os.Lstat(archivePath)
	if err != nil {
		return nil, fmt.Errorf("inspect local built release: %w", err)
	}
	if !archiveInfo.Mode().IsRegular() || archiveInfo.Mode()&os.ModeSymlink != 0 || archiveInfo.Size() > maxDeploymentArtifactBytes+(16<<20) {
		return nil, fmt.Errorf("local built release is unavailable or unsafe")
	}
	sumInfo, err := os.Lstat(sumPath)
	if err != nil {
		return nil, fmt.Errorf("inspect local release checksum: %w", err)
	}
	if !sumInfo.Mode().IsRegular() || sumInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("local release checksum is unavailable or unsafe")
	}
	artifact, err := os.ReadFile(archivePath)
	if err != nil {
		return nil, fmt.Errorf("read local release archive: %w", err)
	}
	sumContents, err := os.ReadFile(sumPath)
	if err != nil {
		clear(artifact)
		return nil, fmt.Errorf("read local release checksum: %w", err)
	}
	defer clear(sumContents)
	digest := sha256.Sum256(artifact)
	expected := hex.EncodeToString(digest[:]) + "  " + filepath.Base(archivePath) + "\n"
	if string(sumContents) != expected {
		clear(artifact)
		return nil, fmt.Errorf("local release checksum does not match")
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		clear(artifact)
		return nil, err
	}
	if err := verifyReleasePlanManifest(project, plan); err != nil {
		clear(artifact)
		return nil, err
	}
	if plan.ArtifactSHA256 != hex.EncodeToString(digest[:]) {
		clear(artifact)
		return nil, fmt.Errorf("local release plan does not match the built artifact")
	}
	return artifact, nil
}

func builtArtifactDirectory(project ProjectContext) (string, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolve private local cache directory: %w", err)
	}
	absolute, err := filepath.Abs(project.Dir)
	if err != nil {
		return "", fmt.Errorf("resolve project directory for local release cache: %w", err)
	}
	identity := sha256.Sum256([]byte(filepath.Clean(absolute) + "\x00" + project.Manifest.Project.Name))
	return filepath.Join(root, "nexss-ops", "artifacts", hex.EncodeToString(identity[:12])), nil
}

// ListBuiltReleases returns verified local release artifacts, newest first.
func ListBuiltReleases(project ProjectContext) ([]BuiltReleaseRecord, error) {
	releases, _, err := listBuiltReleases(project)
	return releases, err
}

func listBuiltReleases(project ProjectContext) ([]BuiltReleaseRecord, []string, error) {
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("no local built release is available")
		}
		return nil, nil, fmt.Errorf("list local built releases: %w", err)
	}
	releases := make([]BuiltReleaseRecord, 0, len(entries))
	staleReleaseIDs := make([]string, 0)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".tar.gz.sha256") {
			continue
		}
		releaseID := strings.TrimSuffix(name, ".tar.gz.sha256")
		if !safeReleaseIDPattern.MatchString(releaseID) {
			continue
		}
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, staleReleaseIDs, fmt.Errorf("inspect local built release %q: %w", releaseID, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, staleReleaseIDs, fmt.Errorf("local built release %q has an unsafe checksum file", releaseID)
		}
		artifact, err := loadBuiltArtifact(project, releaseID)
		if err != nil {
			if errors.Is(err, errReleasePlanManifestMismatch) {
				staleReleaseIDs = append(staleReleaseIDs, releaseID)
				continue
			}
			return nil, staleReleaseIDs, fmt.Errorf("verify local built release %q: %w", releaseID, err)
		}
		clear(artifact)
		releases = append(releases, BuiltReleaseRecord{ID: releaseID, BuiltAt: info.ModTime()})
	}
	if len(releases) == 0 {
		if len(staleReleaseIDs) > 0 {
			return nil, staleReleaseIDs, fmt.Errorf("no current local built release is available; stale releases do not match the current project manifest: %s", strings.Join(staleReleaseIDs, ", "))
		}
		return nil, nil, fmt.Errorf("no local built release is available")
	}
	sort.Slice(releases, func(i, j int) bool {
		if releases[i].BuiltAt.Equal(releases[j].BuiltAt) {
			return releases[i].ID > releases[j].ID
		}
		return releases[i].BuiltAt.After(releases[j].BuiltAt)
	})
	return releases, staleReleaseIDs, nil
}

// LatestBuiltRelease returns the most recently built local release.
func LatestBuiltRelease(project ProjectContext) (string, error) {
	releases, err := ListBuiltReleases(project)
	if err != nil {
		return "", err
	}
	return releases[0].ID, nil
}
