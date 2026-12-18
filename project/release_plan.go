package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	releasePlanVersion    = 1
	maxKnownHostsFileSize = 8 << 20
)

var (
	errReleasePlanManifestMismatch = errors.New("local release plan does not match the current project manifest")
	errReleasePlanTargetMismatch   = errors.New("local release plan is already bound to a different target")
)

type releasePlanTargetMismatchError struct {
	boundTargetSHA256    string
	currentTargetSHA256  string
	currentTargetDisplay string
}

func (err *releasePlanTargetMismatchError) Error() string {
	return errReleasePlanTargetMismatch.Error()
}

func (err *releasePlanTargetMismatchError) Is(target error) bool {
	return target == errReleasePlanTargetMismatch
}

// releasePlanRecord binds a locally built archive to the normalized project
// manifest and records its target before the first upload transfer. It contains
// fingerprints only; runtime secrets continue to be resolved freshly at activation.
type releasePlanRecord struct {
	Version        int                      `json:"version"`
	ArtifactSHA256 string                   `json:"artifact_sha256"`
	ManifestSHA256 string                   `json:"manifest_sha256"`
	TargetSHA256   string                   `json:"target_sha256,omitempty"`
	GitHubRelease  *GitHubReleaseProvenance `json:"github_release,omitempty"`
	GitTag         string                   `json:"git_tag,omitempty"`
	GitCommit      string                   `json:"git_commit,omitempty"`
}

type releaseTargetPlan struct {
	ProjectName string             `json:"project_name"`
	ProfileName string             `json:"profile_name"`
	SSH         VPSSSHConfig       `json:"ssh"`
	KnownHosts  knownHostsState    `json:"known_hosts"`
	Binding     VPSProjectTarget   `json:"binding"`
	Redis       *VPSRedisTarget    `json:"redis,omitempty"`
	OpenObserve *OpenObserveTarget `json:"openobserve,omitempty"`
}

type knownHostsState struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func releasePlanPath(project ProjectContext, releaseID string) (string, error) {
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return "", fmt.Errorf("invalid release identifier")
	}
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, releaseID+".tar.gz.plan.json"), nil
}

func releaseManifestFingerprint(manifest Manifest) (string, error) {
	canonical, err := json.Marshal(manifest)
	if err != nil {
		return "", fmt.Errorf("canonicalize release manifest")
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func releaseTargetFingerprint(project ProjectContext, profile VPSProfile, binding VPSProjectTarget) (string, error) {
	profileName := profile.profileName
	if profileName == "" && project.Manifest.OPS.Deployment != nil {
		profileName = project.Manifest.OPS.Deployment.Profile
	}
	knownHosts, err := readKnownHostsState(profile.SSH)
	if err != nil {
		return "", err
	}
	canonical, err := json.Marshal(releaseTargetPlan{
		ProjectName: project.Manifest.Project.Name,
		ProfileName: profileName,
		SSH:         profile.SSH,
		KnownHosts:  knownHosts,
		Binding:     binding,
		Redis:       profile.Redis,
		OpenObserve: profile.OpenObserve,
	})
	if err != nil {
		return "", fmt.Errorf("canonicalize release target")
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func releaseTargetDisplay(project ProjectContext, profile VPSProfile, binding VPSProjectTarget) string {
	profileName := profile.profileName
	if profileName == "" && project.Manifest.OPS.Deployment != nil {
		profileName = project.Manifest.OPS.Deployment.Profile
	}
	if profileName == "" {
		profileName = "configured VPS profile"
	}

	endpoint := formatSSHTargetSummary(profile.SSH)
	return fmt.Sprintf("%s — %s — %s", profileName, endpoint, binding.Root)
}

func effectiveKnownHostsPath(config VPSSSHConfig) (string, error) {
	filePath := strings.TrimSpace(config.KnownHostsFile)
	if filePath == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", fmt.Errorf("resolve the default known-hosts file")
		}
		filePath = filepath.Join(home, ".ssh", "known_hosts")
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return "", fmt.Errorf("resolve the known-hosts file path")
	}
	return filepath.Clean(absPath), nil
}

func openSSHConfigValue(value string) (string, error) {
	if strings.ContainsAny(value, "\x00\r\n") {
		return "", fmt.Errorf("known-hosts path contains a line break or NUL byte")
	}
	escaped := strings.NewReplacer("\\", "\\\\", `"`, `\"`).Replace(value)
	return `"` + escaped + `"`, nil
}

func readKnownHostsState(config VPSSSHConfig) (knownHostsState, error) {
	filePath, err := effectiveKnownHostsPath(config)
	if err != nil {
		return knownHostsState{}, err
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxKnownHostsFileSize || (runtime.GOOS != "windows" && info.Mode().Perm()&0o444 == 0) {
		return knownHostsState{}, fmt.Errorf("known-hosts file is unavailable or unsafe")
	}
	file, err := os.Open(filePath)
	if err != nil {
		return knownHostsState{}, fmt.Errorf("known-hosts file is unreadable")
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || openedInfo.Size() > maxKnownHostsFileSize {
		return knownHostsState{}, fmt.Errorf("known-hosts file changed while opening")
	}
	contents, err := io.ReadAll(io.LimitReader(file, maxKnownHostsFileSize+1))
	if err != nil || len(contents) == 0 || len(contents) > maxKnownHostsFileSize {
		clear(contents)
		return knownHostsState{}, fmt.Errorf("known-hosts file is unreadable or empty")
	}
	digest := sha256.Sum256(contents)
	clear(contents)
	return knownHostsState{Path: filePath, Size: openedInfo.Size(), SHA256: hex.EncodeToString(digest[:])}, nil
}

func newReleasePlan(project ProjectContext, artifact []byte) (releasePlanRecord, error) {
	manifestDigest, err := releaseManifestFingerprint(project.Manifest)
	if err != nil {
		return releasePlanRecord{}, err
	}
	artifactDigest := sha256.Sum256(artifact)
	return releasePlanRecord{
		Version:        releasePlanVersion,
		ArtifactSHA256: hex.EncodeToString(artifactDigest[:]),
		ManifestSHA256: manifestDigest,
	}, nil
}

func writeReleasePlan(project ProjectContext, releaseID string, plan releasePlanRecord) error {
	path, err := releasePlanPath(project, releaseID)
	if err != nil {
		return err
	}
	if plan.Version != releasePlanVersion || !isSHA256Digest(plan.ArtifactSHA256) || !isSHA256Digest(plan.ManifestSHA256) || (plan.TargetSHA256 != "" && !isSHA256Digest(plan.TargetSHA256)) || (plan.GitHubRelease != nil && !validGitHubProvenance(*plan.GitHubRelease, releaseID)) || !validReleaseTagProvenance(plan.GitTag, plan.GitCommit, releaseID) || (plan.GitHubRelease != nil && plan.GitTag != "") {
		return fmt.Errorf("release plan is invalid")
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return fmt.Errorf("encode release plan")
	}
	data = append(data, '\n')
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create private local release cache")
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("secure local release cache")
	}
	temporary, err := os.CreateTemp(directory, ".release-plan-*.tmp")
	if err != nil {
		return fmt.Errorf("create local release plan")
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("secure local release plan")
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write local release plan")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync local release plan")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close local release plan")
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish local release plan")
	}
	return nil
}

func loadReleasePlan(project ProjectContext, releaseID string) (releasePlanRecord, error) {
	path, err := releasePlanPath(project, releaseID)
	if err != nil {
		return releasePlanRecord{}, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 4096 || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		return releasePlanRecord{}, fmt.Errorf("local release plan is unavailable or unsafe")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return releasePlanRecord{}, fmt.Errorf("read local release plan")
	}
	defer clear(data)
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var plan releasePlanRecord
	if err := decoder.Decode(&plan); err != nil {
		return releasePlanRecord{}, fmt.Errorf("parse local release plan")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return releasePlanRecord{}, fmt.Errorf("local release plan contains trailing data")
	}
	if plan.Version != releasePlanVersion || !isSHA256Digest(plan.ArtifactSHA256) || !isSHA256Digest(plan.ManifestSHA256) || (plan.TargetSHA256 != "" && !isSHA256Digest(plan.TargetSHA256)) || (plan.GitHubRelease != nil && !validGitHubProvenance(*plan.GitHubRelease, releaseID)) || !validReleaseTagProvenance(plan.GitTag, plan.GitCommit, releaseID) || (plan.GitHubRelease != nil && plan.GitTag != "") {
		return releasePlanRecord{}, fmt.Errorf("local release plan is invalid")
	}
	return plan, nil
}

func verifyReleasePlanManifest(project ProjectContext, plan releasePlanRecord) error {
	manifestDigest, err := releaseManifestFingerprint(project.Manifest)
	if err != nil {
		return err
	}
	if plan.ManifestSHA256 != manifestDigest {
		return errReleasePlanManifestMismatch
	}
	return nil
}

// verifyReleasePlanUploadTarget checks target identity without binding an unbound plan.
func verifyReleasePlanUploadTarget(project ProjectContext, releaseID string, profile VPSProfile, binding VPSProjectTarget) (string, error) {
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		return "", err
	}
	if err := verifyReleasePlanManifest(project, plan); err != nil {
		return "", err
	}
	targetDigest, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		return "", err
	}
	if plan.TargetSHA256 != "" && plan.TargetSHA256 != targetDigest {
		return "", &releasePlanTargetMismatchError{
			boundTargetSHA256:    plan.TargetSHA256,
			currentTargetSHA256:  targetDigest,
			currentTargetDisplay: releaseTargetDisplay(project, profile, binding),
		}
	}
	return targetDigest, nil
}

func bindReleasePlanTarget(project ProjectContext, releaseID string, profile VPSProfile, binding VPSProjectTarget) error {
	targetDigest, err := verifyReleasePlanUploadTarget(project, releaseID, profile, binding)
	if err != nil {
		return err
	}
	return bindReleasePlanTargetFingerprint(project, releaseID, profile, binding, targetDigest)
}

func rebindReleasePlanTarget(project ProjectContext, releaseID string, profile VPSProfile, binding VPSProjectTarget, mismatch *releasePlanTargetMismatchError) error {
	if mismatch == nil || !isSHA256Digest(mismatch.boundTargetSHA256) || !isSHA256Digest(mismatch.currentTargetSHA256) {
		return fmt.Errorf("release target rebind confirmation is invalid")
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		return err
	}
	if err := verifyReleasePlanManifest(project, plan); err != nil {
		return err
	}
	if plan.TargetSHA256 != mismatch.boundTargetSHA256 {
		return fmt.Errorf("local release plan changed after target rebind confirmation; no upload was started")
	}
	targetDigest, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		return err
	}
	if targetDigest != mismatch.currentTargetSHA256 {
		return fmt.Errorf("configured target changed after target rebind confirmation; no upload was started")
	}
	plan.TargetSHA256 = targetDigest
	return writeReleasePlan(project, releaseID, plan)
}

func reconcileReleasePlanRootFingerprint(project ProjectContext, previousTargetSHA256, currentTargetSHA256 string) (int, error) {
	if !isSHA256Digest(previousTargetSHA256) || !isSHA256Digest(currentTargetSHA256) {
		return 0, fmt.Errorf("release target fingerprint is invalid")
	}
	if previousTargetSHA256 == currentTargetSHA256 {
		return 0, nil
	}
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("list local release plans for target-root reconciliation")
	}
	const suffix = ".tar.gz.plan.json"
	updated := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}
		releaseID := strings.TrimSuffix(entry.Name(), suffix)
		if !safeReleaseIDPattern.MatchString(releaseID) {
			continue
		}
		plan, err := loadReleasePlan(project, releaseID)
		if err != nil || plan.TargetSHA256 != previousTargetSHA256 {
			continue
		}
		if err := verifyReleasePlanManifest(project, plan); err != nil {
			continue
		}
		plan.TargetSHA256 = currentTargetSHA256
		if err := writeReleasePlan(project, releaseID, plan); err != nil {
			return updated, fmt.Errorf("reconcile local release plan %q to the confirmed target root: %w", releaseID, err)
		}
		updated++
	}
	return updated, nil
}

func bindReleasePlanTargetFingerprint(project ProjectContext, releaseID string, profile VPSProfile, binding VPSProjectTarget, expectedDigest string) error {
	if !isSHA256Digest(expectedDigest) {
		return fmt.Errorf("release target fingerprint is invalid")
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		return err
	}
	if err := verifyReleasePlanManifest(project, plan); err != nil {
		return err
	}
	targetDigest, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		return err
	}
	if targetDigest != expectedDigest {
		return fmt.Errorf("release target changed during upload; local release plan was not bound")
	}
	if plan.TargetSHA256 != "" {
		if plan.TargetSHA256 != expectedDigest {
			return &releasePlanTargetMismatchError{
				boundTargetSHA256:    plan.TargetSHA256,
				currentTargetSHA256:  expectedDigest,
				currentTargetDisplay: releaseTargetDisplay(project, profile, binding),
			}
		}
		return nil
	}
	plan.TargetSHA256 = expectedDigest
	return writeReleasePlan(project, releaseID, plan)
}

func verifyReleasePlanTarget(project ProjectContext, releaseID string, profile VPSProfile, binding VPSProjectTarget) error {
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		return err
	}
	if err := verifyReleasePlanManifest(project, plan); err != nil {
		return err
	}
	if plan.TargetSHA256 == "" {
		return fmt.Errorf("local release plan has not been bound to an uploaded target")
	}
	targetDigest, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		return err
	}
	if plan.TargetSHA256 != targetDigest {
		return fmt.Errorf("current target does not match the uploaded release plan")
	}
	return nil
}

func isSHA256Digest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && strings.ToLower(value) == value
}
