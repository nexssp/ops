package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReleaseManifestFingerprintNormalizesYAMLOrderAndFormatting(t *testing.T) {
	first := `project:
  name: demo
ops:
  version: 1
  adapter: vps
  setup:
    settings: []
  deployment:
    version: 1
    driver: vps
    profile: production
    artifact:
      path: dist
    runtime:
      kind: static
    health:
      kind: readiness
      path: /health/ready
      timeout_seconds: 3
`
	second := `ops:
    deployment: {health: {timeout_seconds: 3, path: /health/ready, kind: readiness}, runtime: {kind: static}, artifact: {path: dist}, profile: production, driver: vps, version: 1}
    setup: {settings: []}
    adapter: vps
    version: 1
project: {name: demo} # equivalent data, different ordering and presentation
`
	firstManifest, err := decodeManifest([]byte(first))
	if err != nil {
		t.Fatalf("decode first manifest: %v", err)
	}
	secondManifest, err := decodeManifest([]byte(second))
	if err != nil {
		t.Fatalf("decode reordered manifest: %v", err)
	}
	firstDigest, err := releaseManifestFingerprint(firstManifest)
	if err != nil {
		t.Fatal(err)
	}
	secondDigest, err := releaseManifestFingerprint(secondManifest)
	if err != nil {
		t.Fatal(err)
	}
	if firstDigest != secondDigest {
		t.Fatalf("normalized manifest digests differ: %s != %s", firstDigest, secondDigest)
	}
}

func TestReleaseTargetDisplayIncludesProfileEndpointAndProjectRoot(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	profile := VPSProfile{
		SSH: VPSSSHConfig{
			Host:      "ops.example.test",
			User:      "deploy",
			Port:      2222,
			HostAlias: "prod-ops",
		},
		profileName: "production",
	}
	binding := VPSProjectTarget{Root: "/srv/apps/sample"}

	display := releaseTargetDisplay(project, profile, binding)
	for _, expected := range []string{"production", "SSH alias prod-ops", "host ops.example.test, user deploy, port 2222", "display only", "/srv/apps/sample"} {
		if !strings.Contains(display, expected) {
			t.Errorf("target display %q omits %q", display, expected)
		}
	}
}

func TestReleasePlanBindsManifestArtifactAndTargetWithoutStoringValues(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(projectDir, "cache"))
	const privateValue = "plan-must-not-store-this-runtime-value"
	manifest := deploymentTestManifest()
	manifest.OPS.Deployment.EnvironmentValues = map[string]string{"APP_PRIVATE_VALUE": privateValue}
	project := ProjectContext{Dir: projectDir, Manifest: manifest}
	releaseID := "20261212T180000Z-abcdefgh"
	artifact := []byte("verified local artifact")
	if err := saveBuiltArtifact(project, releaseID, artifact); err != nil {
		t.Fatalf("saveBuiltArtifact() error = %v", err)
	}

	planPath, err := releasePlanPath(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	planBytes, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(planBytes), privateValue) {
		t.Fatal("release plan persisted a runtime value")
	}
	planInfo, err := os.Stat(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && planInfo.Mode().Perm() != 0o600 {
		t.Fatalf("release plan mode = %04o, want 0600", planInfo.Mode().Perm())
	}
	if _, err := loadBuiltArtifact(project, releaseID); err != nil {
		t.Fatalf("loadBuiltArtifact() rejected unchanged plan: %v", err)
	}

	knownHosts := filepath.Join(projectDir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	profile.profileName = "production"
	profile.SSH.KnownHostsFile = knownHosts
	binding := profile.Projects[project.Manifest.Project.Name]
	if err := bindReleasePlanTarget(project, releaseID, profile, binding); err != nil {
		t.Fatalf("bindReleasePlanTarget() error = %v", err)
	}
	if err := verifyReleasePlanTarget(project, releaseID, profile, binding); err != nil {
		t.Fatalf("verifyReleasePlanTarget() rejected unchanged target: %v", err)
	}

	changedProfile := profile
	changedProfile.SSH.Host = "different.example.invalid"
	if err := verifyReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("activation accepted a changed SSH host")
	}
	changedProfile = profile
	changedProfile.SSH.IdentityFile = filepath.Join(projectDir, "different-key-reference")
	if err := verifyReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("activation accepted a changed SSH key reference")
	}
	changedProfile = profile
	changedProfile.SSH.HostAlias = "prod-edge"
	changedProfile.SSH.ConfigSHA256 = strings.Repeat("a", 64)
	changedProfile.SSH.IdentityFile = ""
	changedProfile.SSH.IdentityFiles = []string{filepath.Join(projectDir, "pinned-key-reference")}
	changedProfile.SSH.IdentityAgent = "none"
	changedProfile.SSH.IdentitiesOnly = true
	if err := changedProfile.SSH.Validate(); err != nil {
		t.Fatalf("changed alias profile validation error = %v", err)
	}
	if err := verifyReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("activation accepted changed OpenSSH alias pin metadata")
	}
	if err := bindReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("upload rebound an immutable release plan to a changed OpenSSH alias pin")
	}
	changedProfile = profile
	changedProfile.SSH.KnownHostsFile = filepath.Join(projectDir, "other-known-hosts")
	if err := os.WriteFile(changedProfile.SSH.KnownHostsFile, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("activation accepted a changed known-hosts file reference")
	}
	changedProfile = profile
	changedProfile.profileName = "staging"
	if err := verifyReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("activation accepted a changed selected profile")
	}
	if err := bindReleasePlanTarget(project, releaseID, changedProfile, binding); err == nil {
		t.Fatal("upload rebound an immutable release plan to a different profile")
	}
	changedBinding := binding
	changedBinding.Root = filepath.Join(projectDir, "different-target-root")
	if err := verifyReleasePlanTarget(project, releaseID, profile, changedBinding); err == nil {
		t.Fatal("activation accepted a changed project target binding")
	}

	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-changed-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyReleasePlanTarget(project, releaseID, profile, binding); err == nil {
		t.Fatal("activation accepted changed known-hosts contents")
	}
	if err := os.Remove(knownHosts); err != nil {
		t.Fatal(err)
	}
	if err := verifyReleasePlanTarget(project, releaseID, profile, binding); err == nil {
		t.Fatal("activation accepted a missing known-hosts file")
	}

	changedManifest := project
	changedDeployment := *project.Manifest.OPS.Deployment
	changedManifest.Manifest.OPS.Deployment = &changedDeployment
	changedDeployment.Runtime.Kind = "static"
	if _, err := loadBuiltArtifact(changedManifest, releaseID); err == nil {
		t.Fatal("artifact load accepted a changed deployment policy")
	}

	archivePath := filepath.Join(filepath.Dir(planPath), releaseID+".tar.gz")
	if err := os.WriteFile(archivePath, []byte("tampered local artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBuiltArtifact(project, releaseID); err == nil {
		t.Fatal("artifact load accepted local artifact tampering")
	}
}

func TestReleasePlanFailsClosedForMissingUnreadableAndTamperedState(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(projectDir, "cache"))
	project := ProjectContext{Dir: projectDir, Manifest: deploymentTestManifest()}
	releaseID := "20261212T180001Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, []byte("verified local artifact")); err != nil {
		t.Fatal(err)
	}
	planPath, err := releasePlanPath(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(planPath); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBuiltArtifact(project, releaseID); err == nil {
		t.Fatal("artifact load accepted a missing plan record")
	}
	plan, err := newReleasePlan(project, []byte("verified local artifact"))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReleasePlan(project, releaseID, plan); err != nil {
		t.Fatal(err)
	}
	if err := saveBuiltArtifact(project, releaseID+"-invalid", []byte("unused")); err == nil {
		t.Fatal("saveBuiltArtifact() accepted an invalid release ID")
	}

	knownHosts := filepath.Join(projectDir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("host ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	profile.SSH.KnownHostsFile = knownHosts
	if _, err := readKnownHostsState(profile.SSH); err != nil {
		t.Fatalf("readKnownHostsState() rejected readable file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(knownHosts, 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := readKnownHostsState(profile.SSH); err == nil {
			t.Fatal("known-hosts state with no read permission was accepted")
		}
		if err := os.Chmod(knownHosts, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	archivePath := filepath.Join(filepath.Dir(planPath), releaseID+".tar.gz")
	tamperedArtifact := []byte("tampered archive and matching checksum")
	if err := os.WriteFile(archivePath, tamperedArtifact, 0o600); err != nil {
		t.Fatal(err)
	}
	artifactDigest := sha256.Sum256(tamperedArtifact)
	sumPath := archivePath + ".sha256"
	checksum := hex.EncodeToString(artifactDigest[:]) + "  " + filepath.Base(archivePath) + "\n"
	if err := os.WriteFile(sumPath, []byte(checksum), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBuiltArtifact(project, releaseID); err == nil {
		t.Fatal("artifact load accepted a changed archive and matching checksum sidecar")
	}

	plan, err = loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	plan.ArtifactSHA256 = strings.Repeat("0", 64)
	if err := writeReleasePlan(project, releaseID, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBuiltArtifact(project, releaseID); err == nil {
		t.Fatal("artifact load accepted a tampered plan digest")
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(planPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := loadReleasePlan(project, releaseID); err == nil {
			t.Fatal("release plan with group/world permissions was accepted")
		}
	}
}

func TestResolvedActiveProfileNameIsBoundToReleaseTarget(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	profilesPath := filepath.Join(directory, "targets.yml")
	profiles := testTargetProfiles()
	staging := profiles.Profiles["production"]
	staging.SSH.Host = "staging.example.invalid"
	staging.Projects["project-example"] = VPSProjectTarget{Root: "/srv/staging/project-example", Service: "project-example.service"}
	profiles.Profiles["staging"] = staging
	profiles.ActiveProfiles = map[string]string{"project-example": "staging"}
	if err := SaveTargetProfiles(profilesPath, profiles); err != nil {
		t.Fatalf("SaveTargetProfiles() error = %v", err)
	}
	project := ProjectContext{Dir: directory, Manifest: deploymentTestManifest()}
	adapter := SharedVPSAdapter{ProfilesPath: profilesPath}
	_, profile, binding, err := adapter.target(project)
	if err != nil {
		t.Fatalf("target() error = %v", err)
	}
	if profile.profileName != "staging" || profile.SSH.Host != "staging.example.invalid" || binding.Root != "/srv/staging/project-example" {
		t.Fatalf("resolved target = (%q, %q, %q), want active staging profile", profile.profileName, profile.SSH.Host, binding.Root)
	}
}

func TestReleasePlanTargetRebindRequiresExactConfirmedFingerprints(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const releaseID = "20261217T125500Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, []byte("verified local artifact")); err != nil {
		t.Fatalf("saveBuiltArtifact() error = %v", err)
	}
	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalProfile := testTargetProfiles().Profiles["production"]
	originalProfile.profileName = "production"
	originalProfile.SSH.KnownHostsFile = knownHosts
	binding := originalProfile.Projects[project.Manifest.Project.Name]
	if err := bindReleasePlanTarget(project, releaseID, originalProfile, binding); err != nil {
		t.Fatalf("bindReleasePlanTarget() error = %v", err)
	}
	originalTarget, err := releaseTargetFingerprint(project, originalProfile, binding)
	if err != nil {
		t.Fatal(err)
	}
	newProfile := originalProfile
	newProfile.SSH.Host = "new-target.example.invalid"
	_, err = verifyReleasePlanUploadTarget(project, releaseID, newProfile, binding)
	if !errors.Is(err, errReleasePlanTargetMismatch) {
		t.Fatalf("verifyReleasePlanUploadTarget() error = %v, want target mismatch", err)
	}
	var mismatch *releasePlanTargetMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("target mismatch error type = %T, want captured mismatch fingerprints", err)
	}
	if mismatch.boundTargetSHA256 != originalTarget {
		t.Fatalf("captured bound target = %q, want %q", mismatch.boundTargetSHA256, originalTarget)
	}
	if !strings.Contains(mismatch.currentTargetDisplay, "new-target.example.invalid") || !strings.Contains(mismatch.currentTargetDisplay, binding.Root) {
		t.Fatalf("captured current target display = %q, want host and root", mismatch.currentTargetDisplay)
	}

	driftedProfile := newProfile
	driftedProfile.SSH.Host = "unconfirmed-target.example.invalid"
	if err := rebindReleasePlanTarget(project, releaseID, driftedProfile, binding, mismatch); err == nil || !strings.Contains(err.Error(), "configured target changed") {
		t.Fatalf("rebindReleasePlanTarget() after config drift error = %v, want fail-closed drift error", err)
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	if plan.TargetSHA256 != originalTarget {
		t.Fatalf("plan target after rejected drift = %q, want original %q", plan.TargetSHA256, originalTarget)
	}

	if err := rebindReleasePlanTarget(project, releaseID, newProfile, binding, mismatch); err != nil {
		t.Fatalf("rebindReleasePlanTarget() for confirmed target error = %v", err)
	}
	newTarget, err := releaseTargetFingerprint(project, newProfile, binding)
	if err != nil {
		t.Fatal(err)
	}
	plan, err = loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	if plan.TargetSHA256 != newTarget {
		t.Fatalf("rebound plan target = %q, want %q", plan.TargetSHA256, newTarget)
	}
	if err := bindReleasePlanTarget(project, releaseID, originalProfile, binding); !errors.Is(err, errReleasePlanTargetMismatch) {
		t.Fatalf("default bind back to original target error = %v, want fail-closed mismatch", err)
	}
}
