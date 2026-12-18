package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestRunBuildReportsProgressBeforeStarting(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	ui := &fakeSetupUI{}
	client := &buildProgressTestClient{ui: ui, releaseID: "20261215T113000Z-abcdef12"}
	if err := RunBuild(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunBuild() error = %v", err)
	}
	if len(client.messagesAtBuild) != 1 || client.messagesAtBuild[0] != "Preparing local release..." {
		t.Fatalf("messages before BuildRelease() = %v, want the build-start message", client.messagesAtBuild)
	}
	if len(ui.messages) < 2 || ui.messages[len(ui.messages)-2] != "Local release "+client.releaseID+" is ready." {
		t.Fatalf("UI messages = %v, want release readiness before next-step hint", ui.messages)
	}
	if got := ui.messages[len(ui.messages)-1]; got != "Next: nexssops deploy "+client.releaseID+" to upload and separately confirm activation, or nexssops upload "+client.releaseID+" to stage only." {
		t.Fatalf("next-step message = %q, want combined deploy and upload-only commands", got)
	}
}

type buildProgressTestClient struct {
	ui              *fakeSetupUI
	releaseID       string
	messagesAtBuild []string
}

func (*buildProgressTestClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (client *buildProgressTestClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	client.messagesAtBuild = append([]string(nil), client.ui.messages...)
	return client.releaseID, nil
}

func (*buildProgressTestClient) UploadRelease(context.Context, ProjectContext, string) error {
	return nil
}

func (*buildProgressTestClient) ActivateRelease(context.Context, ProjectContext, string) error {
	return nil
}

func TestRunUploadSelectsFromNewestFirstBuildsAndShowsTargetPresence(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	olderID, stagedID, newestID := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	for index, id := range []string{olderID, stagedID, newestID} {
		if err := saveBuiltArtifact(project, id, []byte("release "+id)); err != nil {
			t.Fatalf("save built release %q: %v", id, err)
		}
		cacheDir, err := builtArtifactDirectory(project)
		if err != nil {
			t.Fatal(err)
		}
		checksum := filepath.Join(cacheDir, id+".tar.gz.sha256")
		builtAt := time.Unix(int64(index+1)*10, 0)
		if err := os.Chtimes(checksum, builtAt, builtAt); err != nil {
			t.Fatal(err)
		}
	}
	client := &uploadSelectionTestClient{
		installed: []ReleaseRecord{{ID: olderID}},
		staged:    []StagedReleaseRecord{{ID: stagedID}},
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{2}, confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, "", ui); err != nil {
		t.Fatalf("RunUpload() error = %v", err)
	}
	if client.uploadedID != stagedID || client.uploadCalls != 1 {
		t.Fatalf("uploaded release = %q in %d calls, want staged release %q once", client.uploadedID, client.uploadCalls, stagedID)
	}
	if client.installedCalls != 1 || client.stagedCalls != 1 {
		t.Fatalf("target inventory calls = installed:%d staged:%d, want one each", client.installedCalls, client.stagedCalls)
	}
	if len(ui.menus) != 1 {
		t.Fatalf("selection menus = %d, want 1", len(ui.menus))
	}
	menu := ui.menus[0]
	newestAt, stagedAt, olderAt := strings.Index(menu, newestID), strings.Index(menu, stagedID), strings.Index(menu, olderID)
	if newestAt < 0 || stagedAt < 0 || olderAt < 0 || !(newestAt < stagedAt && stagedAt < olderAt) {
		t.Fatalf("upload choices are not newest-first or omit a build: %s", menu)
	}
	for _, status := range []string{"not on target", "already staged on target", "already installed on target"} {
		if !strings.Contains(menu, status) {
			t.Errorf("upload choices omit target status %q: %s", status, menu)
		}
	}
}

func TestRunUploadCancelsOnSelectionEOF(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const releaseID = "1111111111111111111111111111111111111111"
	if err := saveBuiltArtifact(project, releaseID, []byte("release")); err != nil {
		t.Fatal(err)
	}
	client := &uploadSelectionTestClient{}
	ui := &fakeSetupUI{interactive: true}
	if err := RunUpload(context.Background(), project, client, "", ui); err != nil {
		t.Fatalf("RunUpload() error = %v, want clean cancellation on EOF", err)
	}
	if client.uploadCalls != 0 || len(ui.confirms) != 0 {
		t.Fatalf("upload calls = %d, remaining confirmations = %d; cancellation must not upload or confirm", client.uploadCalls, len(ui.confirms))
	}
}

func TestRunUploadFailsClosedWhenTargetInventoryFails(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const releaseID = "1111111111111111111111111111111111111111"
	if err := saveBuiltArtifact(project, releaseID, []byte("release")); err != nil {
		t.Fatal(err)
	}
	client := &uploadSelectionTestClient{installedErr: errors.New("target unavailable")}
	ui := &fakeSetupUI{interactive: true, selects: []int{1}, confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, "", ui); err == nil || !strings.Contains(err.Error(), "target unavailable") {
		t.Fatalf("RunUpload() error = %v, want target inventory failure", err)
	}
	if client.uploadCalls != 0 {
		t.Fatalf("RunUpload() uploaded despite target inventory failure: %d calls", client.uploadCalls)
	}
}

func TestRunUploadWithExplicitIDSkipsPickerAndInventory(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	const releaseID = "1111111111111111111111111111111111111111"
	client := &uploadSelectionTestClient{}
	ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, releaseID, ui); err != nil {
		t.Fatalf("RunUpload(explicit ID) error = %v", err)
	}
	if client.uploadedID != releaseID || len(ui.menus) != 0 || client.installedCalls != 0 || client.stagedCalls != 0 {
		t.Fatalf("explicit upload result: ID=%q menus=%d installed=%d staged=%d", client.uploadedID, len(ui.menus), client.installedCalls, client.stagedCalls)
	}
	if got := ui.messages[len(ui.messages)-1]; got != "Next: nexssops activate "+releaseID {
		t.Fatalf("next-step message = %q, want explicit activation command", got)
	}
}

func TestRunDeployReleaseUploadsBeforeSeparateActivationConfirmation(t *testing.T) {
	project, client, ui := deployReleaseTestInputs(t, []bool{true, true})
	const releaseID = "v0.4.101"

	if err := RunDeployRelease(context.Background(), project, client, releaseID, ui); err != nil {
		t.Fatalf("RunDeployRelease() error = %v", err)
	}
	if got, want := strings.Join(client.events, ","), "upload,preflight,activate"; got != want {
		t.Fatalf("release operations = %q, want %q", got, want)
	}
	confirmations := releaseConfirmationMessages(ui)
	if len(confirmations) != 2 || !strings.Contains(confirmations[0], "Upload release "+releaseID+" to "+client.target.display) || !strings.Contains(confirmations[1], "Activate release "+releaseID+" on "+client.target.display) {
		t.Fatalf("confirmations = %q, want separate upload and activation prompts showing %q", confirmations, client.target.display)
	}
	verifiedAt := messageIndex(ui.messages, "is verified in the target staging area")
	activationAt := messageIndex(ui.messages, "Activate release "+releaseID)
	if verifiedAt < 0 || activationAt <= verifiedAt {
		t.Fatalf("upload verification must precede activation prompt; messages = %q", ui.messages)
	}
}

func TestRunDeployReleaseUploadCancellationOrFailureNeverActivates(t *testing.T) {
	t.Run("cancelled upload", func(t *testing.T) {
		project, client, ui := deployReleaseTestInputs(t, []bool{false})
		if err := RunDeployRelease(context.Background(), project, client, "v0.4.101", ui); err != nil {
			t.Fatalf("RunDeployRelease() error = %v, want clean cancellation", err)
		}
		if len(client.events) != 0 || len(releaseConfirmationMessages(ui)) != 1 {
			t.Fatalf("cancelled deployment operations=%v prompts=%q; want no upload/activation", client.events, releaseConfirmationMessages(ui))
		}
	})

	t.Run("upload failure", func(t *testing.T) {
		project, client, ui := deployReleaseTestInputs(t, []bool{true})
		client.uploadErr = errors.New("network interrupted")
		if err := RunDeployRelease(context.Background(), project, client, "v0.4.101", ui); err == nil || !strings.Contains(err.Error(), "network interrupted") {
			t.Fatalf("RunDeployRelease() error = %v, want upload failure", err)
		}
		if got, want := strings.Join(client.events, ","), "upload"; got != want || len(releaseConfirmationMessages(ui)) != 1 {
			t.Fatalf("failed upload operations=%q prompts=%q; want no activation", got, releaseConfirmationMessages(ui))
		}
	})
}

func TestRunDeployReleaseRequiresSeparateActivationConfirmationAfterRebind(t *testing.T) {
	project, client, ui := deployReleaseTestInputs(t, []bool{true, true, false})
	client.uploadErr = releaseTargetMismatch(client.target)

	if err := RunDeployRelease(context.Background(), project, client, "v0.4.101", ui); err != nil {
		t.Fatalf("RunDeployRelease() error = %v", err)
	}
	if got, want := strings.Join(client.events, ","), "upload,rebind,preflight"; got != want {
		t.Fatalf("release operations = %q, want %q after activation is declined", got, want)
	}
	if len(releaseConfirmationMessages(ui)) != 3 {
		t.Fatalf("confirmations = %q, want upload, rebind, and later activation prompts", releaseConfirmationMessages(ui))
	}
	if !strings.Contains(strings.Join(ui.messages, "\n"), "Current target: "+client.target.display) {
		t.Fatalf("rebind confirmation does not identify the selected target: %q", ui.messages)
	}
}

func TestRunDeployReleaseDecliningRebindStopsBeforeActivation(t *testing.T) {
	project, client, ui := deployReleaseTestInputs(t, []bool{true, false})
	client.uploadErr = releaseTargetMismatch(client.target)

	if err := RunDeployRelease(context.Background(), project, client, "v0.4.101", ui); err != nil {
		t.Fatalf("RunDeployRelease() error = %v, want clean rebind cancellation", err)
	}
	if got, want := strings.Join(client.events, ","), "upload"; got != want {
		t.Fatalf("release operations = %q, want no rebind upload or activation", got)
	}
	if len(releaseConfirmationMessages(ui)) != 2 {
		t.Fatalf("confirmations = %q, want upload and rebind only", releaseConfirmationMessages(ui))
	}
}

func deployReleaseTestInputs(t *testing.T, confirms []bool) (ProjectContext, *combinedDeployTestClient, *fakeSetupUI) {
	t.Helper()
	project := testProjectContext(t, deploymentTestManifest())
	writeSerializedManifest(t, project.Dir, project.Manifest)
	ui := &fakeSetupUI{confirms: confirms}
	client := &combinedDeployTestClient{
		target: releaseTargetSnapshot{
			fingerprint: strings.Repeat("a", 64),
			display:     "production — manual SSH — host ops.example.test, user deploy, port 2222 (display only; strict host-key checking) — /srv/apps/sample",
		},
	}
	return project, client, ui
}

func releaseConfirmationMessages(ui *fakeSetupUI) []string {
	var messages []string
	for _, message := range ui.messages {
		if strings.HasPrefix(message, "Upload release ") || strings.HasPrefix(message, "Activate release ") || strings.Contains(message, "Rebind it to the currently configured target") {
			messages = append(messages, message)
		}
	}
	return messages
}

func messageIndex(messages []string, contains string) int {
	for index, message := range messages {
		if strings.Contains(message, contains) {
			return index
		}
	}
	return -1
}

type combinedDeployTestClient struct {
	target       releaseTargetSnapshot
	uploadErr    error
	rebindErr    error
	preflightErr error
	activateErr  error
	events       []string
}

func (*combinedDeployTestClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (*combinedDeployTestClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	return "", nil
}

func (client *combinedDeployTestClient) UploadRelease(context.Context, ProjectContext, string) error {
	client.events = append(client.events, "upload")
	return client.uploadErr
}

func (client *combinedDeployTestClient) uploadReleaseToTarget(context.Context, ProjectContext, string, releaseTargetSnapshot) error {
	client.events = append(client.events, "upload")
	return client.uploadErr
}

func (client *combinedDeployTestClient) uploadReleaseWithTargetRebindOnTarget(context.Context, ProjectContext, string, *releasePlanTargetMismatchError, releaseTargetSnapshot) error {
	client.events = append(client.events, "rebind")
	return client.rebindErr
}

func (client *combinedDeployTestClient) resolveReleaseTarget(ProjectContext) (releaseTargetSnapshot, error) {
	return client.target, nil
}

func (client *combinedDeployTestClient) PreflightActivation(context.Context, ProjectContext) error {
	client.events = append(client.events, "preflight")
	return client.preflightErr
}

func (client *combinedDeployTestClient) preflightActivationOnTarget(context.Context, ProjectContext, releaseTargetSnapshot) error {
	client.events = append(client.events, "preflight")
	return client.preflightErr
}

func (client *combinedDeployTestClient) ActivateRelease(context.Context, ProjectContext, string) error {
	client.events = append(client.events, "activate")
	return client.activateErr
}

func (client *combinedDeployTestClient) activateReleaseOnTarget(context.Context, ProjectContext, string, releaseTargetSnapshot) error {
	client.events = append(client.events, "activate")
	return client.activateErr
}

func releaseTargetMismatch(target releaseTargetSnapshot) *releasePlanTargetMismatchError {
	return &releasePlanTargetMismatchError{
		boundTargetSHA256:    strings.Repeat("1", 64),
		currentTargetSHA256:  target.fingerprint,
		currentTargetDisplay: target.display,
	}
}

func TestRunUploadSkipsStaleCacheAndUploadsCurrentBuild(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const staleID = "v0.4.94"
	const currentID = "v0.4.101"
	if err := saveBuiltArtifact(project, staleID, []byte("release "+staleID)); err != nil {
		t.Fatalf("save stale built release %q: %v", staleID, err)
	}
	project.Manifest.OPS.Deployment.Artifact.Exclude = append(project.Manifest.OPS.Deployment.Artifact.Exclude, "dist/generated")
	if err := saveBuiltArtifact(project, currentID, []byte("release "+currentID)); err != nil {
		t.Fatalf("save current built release %q: %v", currentID, err)
	}
	client := &uploadSelectionTestClient{}
	ui := &fakeSetupUI{confirms: []bool{true}}
	if err := RunUpload(context.Background(), project, client, "", ui); err != nil {
		t.Fatalf("RunUpload() error = %v", err)
	}
	if client.uploadCalls != 1 || client.uploadedID != currentID {
		t.Fatalf("uploaded release = %q in %d calls, want current build %q once", client.uploadedID, client.uploadCalls, currentID)
	}
	warning := ""
	for _, message := range ui.messages {
		if strings.Contains(message, staleID) {
			warning = message
		}
	}
	if !strings.Contains(warning, "stale") || !strings.Contains(warning, "Cached files were kept") {
		t.Fatalf("stale cache warning = %q, want stale ID and retained-cache notice", warning)
	}
}

func TestRunUploadWithOnlyStaleCacheReportsUnavailableCurrentBuild(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(project.Dir, "cache"))
	const staleID = "v0.4.94"
	if err := saveBuiltArtifact(project, staleID, []byte("stale release")); err != nil {
		t.Fatal(err)
	}
	project.Manifest.OPS.Deployment.Artifact.Exclude = append(project.Manifest.OPS.Deployment.Artifact.Exclude, "dist/generated")
	client := &uploadSelectionTestClient{}
	ui := &fakeSetupUI{}
	err := RunUpload(context.Background(), project, client, "", ui)
	if err == nil || !strings.Contains(err.Error(), staleID) || !strings.Contains(err.Error(), "current project manifest") {
		t.Fatalf("RunUpload() error = %v, want stale ID and manifest mismatch", err)
	}
	if client.uploadCalls != 0 {
		t.Fatalf("RunUpload() uploaded with no current build: %d calls", client.uploadCalls)
	}
	if len(ui.confirms) != 0 {
		t.Fatal("RunUpload() asked for confirmation without a current build")
	}
}

type uploadSelectionTestClient struct {
	installed      []ReleaseRecord
	staged         []StagedReleaseRecord
	installedErr   error
	stagedErr      error
	installedCalls int
	stagedCalls    int
	uploadCalls    int
	uploadedID     string
}

func (*uploadSelectionTestClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (*uploadSelectionTestClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	return "", nil
}

func (client *uploadSelectionTestClient) UploadRelease(_ context.Context, _ ProjectContext, releaseID string) error {
	client.uploadCalls++
	client.uploadedID = releaseID
	return nil
}

func (*uploadSelectionTestClient) ActivateRelease(context.Context, ProjectContext, string) error {
	return nil
}

func (client *uploadSelectionTestClient) ListReleases(context.Context, ProjectContext) ([]ReleaseRecord, error) {
	client.installedCalls++
	return client.installed, client.installedErr
}

func (*uploadSelectionTestClient) CleanupReleases(context.Context, ProjectContext, []string) error {
	return nil
}

func (client *uploadSelectionTestClient) ListStagedReleases(context.Context, ProjectContext) ([]StagedReleaseRecord, error) {
	client.stagedCalls++
	return client.staged, client.stagedErr
}

func TestRunUploadRequiresSeparateConfirmationToRebindAndNeverActivates(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	const releaseID = "1111111111111111111111111111111111111111"
	client := &targetMismatchUploadClient{}
	ui := &fakeSetupUI{confirms: []bool{true, true}}
	if err := RunUpload(context.Background(), project, client, releaseID, ui); err != nil {
		t.Fatalf("RunUpload() error = %v", err)
	}
	if client.uploadCalls != 1 || client.rebindCalls != 1 || client.activatedCalls != 0 {
		t.Fatalf("upload/rebind/activation calls = %d/%d/%d, want 1/1/0", client.uploadCalls, client.rebindCalls, client.activatedCalls)
	}
	if client.confirmedMismatch == nil {
		t.Fatal("confirmed rebind did not receive the target fingerprints from the mismatch")
	}
	var rebindPrompt string
	for _, message := range ui.messages {
		if strings.Contains(message, "Rebind it to the currently configured target") {
			rebindPrompt = message
		}
	}
	if !strings.Contains(rebindPrompt, "partial staged copy") || !strings.Contains(rebindPrompt, "will not activate") {
		t.Fatalf("rebind prompt = %q, want prior-stage and no-activation warning", rebindPrompt)
	}
	if got := ui.messages[len(ui.messages)-2]; got != "Release "+releaseID+" is verified in the target staging area; it has not been activated." {
		t.Fatalf("upload result = %q, want explicit staged-but-not-activated status", got)
	}
}

func TestRunUploadDecliningTargetRebindKeepsPlanBoundAndDoesNotUploadOrActivate(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	const releaseID = "1111111111111111111111111111111111111111"
	client := &targetMismatchUploadClient{}
	ui := &fakeSetupUI{confirms: []bool{true, false}}
	if err := RunUpload(context.Background(), project, client, releaseID, ui); err != nil {
		t.Fatalf("RunUpload() error = %v, want clean cancellation", err)
	}
	if client.uploadCalls != 1 || client.rebindCalls != 0 || client.activatedCalls != 0 {
		t.Fatalf("upload/rebind/activation calls = %d/%d/%d, want 1/0/0", client.uploadCalls, client.rebindCalls, client.activatedCalls)
	}
	if got := ui.messages[len(ui.messages)-1]; got != "Upload cancelled; the saved release record remains bound to its existing target." {
		t.Fatalf("cancellation message = %q", got)
	}
}

func TestRunUploadTargetMismatchFailsClosedWithoutRebindSupport(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	const releaseID = "1111111111111111111111111111111111111111"
	client := &targetMismatchOnlyUploadClient{}
	ui := &fakeSetupUI{confirms: []bool{true, false}}
	err := RunUpload(context.Background(), project, client, releaseID, ui)
	if !errors.Is(err, errReleasePlanTargetMismatch) {
		t.Fatalf("RunUpload() error = %v, want fail-closed target mismatch", err)
	}
	if client.uploadCalls != 1 || len(ui.confirms) != 1 {
		t.Fatalf("upload calls = %d, unused confirmations = %d; no rebind prompt is available without the internal capability", client.uploadCalls, len(ui.confirms))
	}
}

type targetMismatchUploadClient struct {
	uploadSelectionTestClient
	rebindCalls       int
	activatedCalls    int
	confirmedMismatch *releasePlanTargetMismatchError
}

func (client *targetMismatchUploadClient) UploadRelease(_ context.Context, _ ProjectContext, releaseID string) error {
	client.uploadCalls++
	client.uploadedID = releaseID
	return &releasePlanTargetMismatchError{
		boundTargetSHA256:   strings.Repeat("1", 64),
		currentTargetSHA256: strings.Repeat("2", 64),
	}
}

func (client *targetMismatchUploadClient) uploadReleaseWithTargetRebind(_ context.Context, _ ProjectContext, _ string, mismatch *releasePlanTargetMismatchError) error {
	client.rebindCalls++
	client.confirmedMismatch = mismatch
	return nil
}

func (client *targetMismatchUploadClient) ActivateRelease(context.Context, ProjectContext, string) error {
	client.activatedCalls++
	return nil
}

type targetMismatchOnlyUploadClient struct {
	uploadSelectionTestClient
}

func (client *targetMismatchOnlyUploadClient) UploadRelease(context.Context, ProjectContext, string) error {
	client.uploadCalls++
	return &releasePlanTargetMismatchError{
		boundTargetSHA256:   strings.Repeat("1", 64),
		currentTargetSHA256: strings.Repeat("2", 64),
	}
}

func TestRunActivateReloadsManifestAfterConfirmation(t *testing.T) {
	projectDir := t.TempDir()
	originalManifest := validManifest()
	writeSerializedManifest(t, projectDir, originalManifest)
	project, err := LoadContext(projectDir)
	if err != nil {
		t.Fatalf("LoadContext() error = %v", err)
	}

	updatedManifest := originalManifest
	updatedManifest.Project.Name = "updated-sample"
	client := &captureActivationClient{}
	ui := &mutatingConfirmationUI{
		fakeSetupUI: &fakeSetupUI{confirms: []bool{true}},
		beforeConfirm: func() error {
			return writeSerializedManifestError(projectDir, updatedManifest)
		},
	}

	if err := RunActivate(context.Background(), project, client, "20261212T210000Z-abcdef12", ui); err != nil {
		t.Fatalf("RunActivate() error = %v", err)
	}
	if client.activationCalls != 1 {
		t.Fatalf("activation calls = %d, want 1", client.activationCalls)
	}
	if got := client.activatedProject.Manifest.Project.Name; got != updatedManifest.Project.Name {
		t.Fatalf("activated manifest project name = %q, want %q", got, updatedManifest.Project.Name)
	}
	if got := ui.messages[len(ui.messages)-1]; got != "Next: nexssops status" {
		t.Fatalf("next-step message = %q, want readiness status command", got)
	}
}

func TestRunActivateFailsClosedWhenManifestBecomesInvalid(t *testing.T) {
	projectDir := t.TempDir()
	writeSerializedManifest(t, projectDir, validManifest())
	project, err := LoadContext(projectDir)
	if err != nil {
		t.Fatalf("LoadContext() error = %v", err)
	}

	client := &captureActivationClient{}
	ui := &mutatingConfirmationUI{
		fakeSetupUI: &fakeSetupUI{confirms: []bool{true}},
		beforeConfirm: func() error {
			return os.WriteFile(filepath.Join(projectDir, ManifestFileName), []byte("ops: [invalid"), 0o600)
		},
	}

	if err := RunActivate(context.Background(), project, client, "20261212T210000Z-abcdef12", ui); err == nil {
		t.Fatal("RunActivate() succeeded with an invalid current manifest")
	}
	if client.activationCalls != 0 {
		t.Fatalf("activation calls = %d, want 0", client.activationCalls)
	}
}

func TestRunActivatePreflightsRequiredRuntimeSettingsBeforeConfirmation(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	writeSerializedManifest(t, project.Dir, project.Manifest)
	profiles, err := yaml.Marshal(testTargetProfiles())
	if err != nil {
		t.Fatal(err)
	}
	profilesPath := filepath.Join(t.TempDir(), "targets.yml")
	if err := os.WriteFile(profilesPath, profiles, 0o600); err != nil {
		t.Fatal(err)
	}
	client := &activationPreflightSpy{VPSAdapterClient: VPSAdapterClient{
		ProfilesPath: profilesPath,
		NewProjectSecretStore: func(ProjectContext) (SecretStore, error) {
			return newMemorySecretStore(), nil
		},
	}}
	ui := &fakeSetupUI{interactive: true}
	err = RunActivate(context.Background(), project, client, "v0.4.101", ui)
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "nexssops setup") {
		t.Fatalf("RunActivate() error = %v, want missing DATABASE_URL with setup remediation", err)
	}
	if client.activationCalls != 0 {
		t.Fatalf("activation calls = %d, want preflight to stop before activation or backup", client.activationCalls)
	}
	for _, message := range ui.messages {
		if strings.Contains(message, "Activate release") {
			t.Fatalf("activation confirmation shown before required setting check: %q", message)
		}
	}
}

type captureActivationClient struct {
	activatedProject ProjectContext
	activationCalls  int
}

func (*captureActivationClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (*captureActivationClient) BuildRelease(context.Context, ProjectContext) (string, error) {
	return "", nil
}

func (*captureActivationClient) UploadRelease(context.Context, ProjectContext, string) error {
	return nil
}

func (client *captureActivationClient) ActivateRelease(_ context.Context, project ProjectContext, _ string) error {
	client.activatedProject = project
	client.activationCalls++
	return nil
}

type activationPreflightSpy struct {
	VPSAdapterClient
	activationCalls int
}

func (client *activationPreflightSpy) ActivateRelease(ctx context.Context, project ProjectContext, releaseID string) error {
	client.activationCalls++
	return client.VPSAdapterClient.ActivateRelease(ctx, project, releaseID)
}

type mutatingConfirmationUI struct {
	*fakeSetupUI
	beforeConfirm func() error
}

func (ui *mutatingConfirmationUI) Confirm(message string) (bool, error) {
	if ui.beforeConfirm != nil {
		if err := ui.beforeConfirm(); err != nil {
			return false, err
		}
	}
	return ui.fakeSetupUI.Confirm(message)
}

func writeSerializedManifest(t *testing.T, projectDir string, manifest Manifest) {
	t.Helper()
	if err := writeSerializedManifestError(projectDir, manifest); err != nil {
		t.Fatal(err)
	}
}

func writeSerializedManifestError(projectDir string, manifest Manifest) error {
	data, err := yaml.Marshal(manifest)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(projectDir, ManifestFileName), data, 0o600)
}
