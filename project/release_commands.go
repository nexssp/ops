package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// RunBuild creates a local release artifact and never contacts the target.
func RunBuild(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	phases, ok := client.(ReleasePhasesClient)
	if !ok {
		return fmt.Errorf("the selected project adapter does not support separate release builds")
	}
	var releaseID string
	err := runBuildWithProgress(ctx, ui, "Preparing local release...", func(buildContext context.Context) error {
		var err error
		releaseID, err = phases.BuildRelease(buildContext, project)
		return err
	})
	if err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	ui.Success("Local release " + releaseID + " is ready.")
	ui.Info("Next: nexssops deploy " + releaseID + " to upload and separately confirm activation, or nexssops upload " + releaseID + " to stage only.")
	return nil
}

type releaseTargetSnapshot struct {
	profile     VPSProfile
	binding     VPSProjectTarget
	fingerprint string
	display     string
}

func (snapshot releaseTargetSnapshot) validate(project ProjectContext) error {
	if !isSHA256Digest(snapshot.fingerprint) {
		return fmt.Errorf("resolved target identity is invalid")
	}
	fingerprint, err := releaseTargetFingerprint(project, snapshot.profile, snapshot.binding)
	if err != nil {
		return err
	}
	if fingerprint != snapshot.fingerprint {
		return fmt.Errorf("target identity changed after it was displayed; no operation was started")
	}
	return nil
}

type releaseTargetSnapshotClient interface {
	resolveReleaseTarget(ProjectContext) (releaseTargetSnapshot, error)
	uploadReleaseToTarget(context.Context, ProjectContext, string, releaseTargetSnapshot) error
	uploadReleaseWithTargetRebindOnTarget(context.Context, ProjectContext, string, *releasePlanTargetMismatchError, releaseTargetSnapshot) error
	preflightActivationOnTarget(context.Context, ProjectContext, releaseTargetSnapshot) error
	activateReleaseOnTarget(context.Context, ProjectContext, string, releaseTargetSnapshot) error
}

type manifestRootReconciliationClient interface {
	reconcileManifestRoot(ProjectContext, SetupUI) (bool, error)
}

func reconcileManifestRootIfNeeded(project ProjectContext, client AdapterClient, ui SetupUI) (bool, error) {
	reconciler, ok := client.(manifestRootReconciliationClient)
	if !ok {
		return true, nil
	}
	return reconciler.reconcileManifestRoot(project, ui)
}

type releaseTargetRebindClient interface {
	uploadReleaseWithTargetRebind(context.Context, ProjectContext, string, *releasePlanTargetMismatchError) error
}

func releaseTargetRebindPrompt(currentTarget string) string {
	prompt := "The local release plan's target fingerprint differs from the selected profile. This can follow a saved root or target configuration change. Rebind it to the currently configured target and upload? A complete or partial staged copy may remain under the previous target; this will not activate the release."
	if currentTarget != "" {
		prompt = "The local release plan's target fingerprint differs from the selected profile. This can follow a saved root or target configuration change. Current target: " + currentTarget + ". Rebind it to the currently configured target and upload? A complete or partial staged copy may remain under the previous target; this will not activate the release."
	}
	return prompt
}

// RunUpload resumes a selected local build unless a release ID is supplied.
func RunUpload(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI) error {
	_, _, err := runUpload(ctx, project, client, releaseID, ui, true)
	return err
}

func runUpload(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI, showNextStep bool) (bool, *releaseTargetSnapshot, error) {
	if err := validateRunInputs(project, client, ui); err != nil {
		return false, nil, err
	}
	phases, ok := client.(ReleasePhasesClient)
	if !ok {
		return false, nil, fmt.Errorf("the selected project adapter does not support separate release uploads")
	}
	proceed, err := reconcileManifestRootIfNeeded(project, client, ui)
	if err != nil {
		return false, nil, fmt.Errorf("reconcile upload target root: %w", err)
	}
	if !proceed {
		return false, nil, nil
	}
	var targetSnapshot *releaseTargetSnapshot
	var targetClient releaseTargetSnapshotClient
	if resolvedClient, ok := client.(releaseTargetSnapshotClient); ok {
		targetClient = resolvedClient
		snapshot, err := targetClient.resolveReleaseTarget(project)
		if err != nil {
			return false, nil, fmt.Errorf("resolve upload target: %w", err)
		}
		targetSnapshot = &snapshot
	}
	if releaseID == "" {
		var err error
		releaseID, err = selectBuiltReleaseForUpload(ctx, project, client, ui)
		if err != nil {
			return false, targetSnapshot, err
		}
		if releaseID == "" {
			return false, targetSnapshot, nil
		}
	}
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return false, targetSnapshot, fmt.Errorf("invalid release identifier")
	}
	confirmation := "Upload release " + releaseID + " to the configured target?"
	if targetSnapshot != nil {
		confirmation = "Upload release " + releaseID + " to " + targetSnapshot.display + "?"
	}
	confirmed, err := ui.Confirm(confirmation)
	if err != nil {
		return false, targetSnapshot, fmt.Errorf("read upload confirmation: %w", err)
	}
	if !confirmed {
		ui.Info("Upload cancelled.")
		return false, targetSnapshot, nil
	}
	var uploadErr error
	if targetSnapshot != nil {
		uploadErr = targetClient.uploadReleaseToTarget(ctx, project, releaseID, *targetSnapshot)
	} else {
		uploadErr = phases.UploadRelease(ctx, project, releaseID)
	}
	if uploadErr != nil {
		var mismatch *releasePlanTargetMismatchError
		if !errors.As(uploadErr, &mismatch) {
			return false, targetSnapshot, fmt.Errorf("upload failed: %w", uploadErr)
		}
		var legacyRebinder releaseTargetRebindClient
		if targetSnapshot != nil {
		} else {
			legacyRebinder, _ = client.(releaseTargetRebindClient)
			if legacyRebinder == nil {
				return false, nil, fmt.Errorf("upload failed: %w", uploadErr)
			}
		}
		currentTarget := mismatch.currentTargetDisplay
		if currentTarget == "" && targetSnapshot != nil {
			currentTarget = targetSnapshot.display
		}
		confirmed, confirmErr := ui.Confirm(releaseTargetRebindPrompt(currentTarget))
		if confirmErr != nil {
			return false, targetSnapshot, fmt.Errorf("read target rebind confirmation: %w", confirmErr)
		}
		if !confirmed {
			ui.Info("Upload cancelled; the saved release record remains bound to its existing target.")
			return false, targetSnapshot, nil
		}
		var rebindErr error
		if targetSnapshot != nil {
			rebindErr = targetClient.uploadReleaseWithTargetRebindOnTarget(ctx, project, releaseID, mismatch, *targetSnapshot)
		} else {
			rebindErr = legacyRebinder.uploadReleaseWithTargetRebind(ctx, project, releaseID, mismatch)
		}
		if rebindErr != nil {
			return false, targetSnapshot, fmt.Errorf("upload failed after target rebind confirmation: %w", rebindErr)
		}
	}
	ui.Success("Release " + releaseID + " is verified in the target staging area; it has not been activated.")
	if showNextStep {
		ui.Info("Next: nexssops activate " + releaseID)
	}
	return true, targetSnapshot, nil
}

// RunDeployRelease uploads an already-built local release and, only after verified
// upload, asks separately before activating it.
func RunDeployRelease(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI) error {
	if releaseID == "" {
		return fmt.Errorf("deploying an existing release requires its release ID")
	}
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("invalid release identifier")
	}
	uploaded, targetSnapshot, err := runUpload(ctx, project, client, releaseID, ui, false)
	if err != nil || !uploaded {
		return err
	}
	return runActivate(ctx, project, client, releaseID, ui, targetSnapshot)
}

func selectBuiltReleaseForUpload(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) (string, error) {
	releases, staleReleaseIDs, err := listBuiltReleases(project)
	if len(staleReleaseIDs) > 0 {
		ui.Warn("Skipped stale local release(s) that do not match the current project manifest: " + strings.Join(staleReleaseIDs, ", ") + ". Cached files were kept.")
	}
	if err != nil {
		return "", err
	}
	if !ui.Interactive() && len(releases) > 1 {
		return "", fmt.Errorf("multiple local builds are available; run upload in an interactive terminal or specify a release ID")
	}
	statuses, err := builtReleaseTargetStatuses(ctx, project, client, releases)
	if err != nil {
		return "", err
	}
	options := make([]string, len(releases))
	for index, release := range releases {
		options[index] = fmt.Sprintf("%s — built %s — %s", release.ID, release.BuiltAt.Local().Format("2006-01-02 15:04:05 MST"), statuses[release.ID])
	}
	if !ui.Interactive() {
		ui.Info("Using local release " + options[0] + ".")
		return releases[0].ID, nil
	}
	choice, err := ui.Select("Choose a local build to upload (newest build first)", options)
	if errors.Is(err, io.EOF) || choice == 0 && err == nil {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read local release choice: %w", err)
	}
	if choice < 1 || choice > len(releases) {
		return "", fmt.Errorf("setup UI returned an invalid local release choice")
	}
	return releases[choice-1].ID, nil
}

func builtReleaseTargetStatuses(ctx context.Context, project ProjectContext, client AdapterClient, releases []BuiltReleaseRecord) (map[string]string, error) {
	installed := make(map[string]bool)
	staged := make(map[string]bool)
	installedKnown, stagedKnown := false, false
	if inventory, ok := client.(ReleaseManagementClient); ok {
		records, err := inventory.ListReleases(ctx, project)
		if err != nil {
			return nil, fmt.Errorf("check installed target releases before upload: %w", err)
		}
		for _, record := range records {
			if !safeReleaseIDPattern.MatchString(record.ID) {
				return nil, fmt.Errorf("target release inventory contains an invalid release ID")
			}
			installed[record.ID] = true
		}
		installedKnown = true
	}
	if inventory, ok := client.(StagedReleaseClient); ok {
		records, err := inventory.ListStagedReleases(ctx, project)
		if err != nil {
			return nil, fmt.Errorf("check staged target releases before upload: %w", err)
		}
		for _, record := range records {
			if !safeReleaseIDPattern.MatchString(record.ID) {
				return nil, fmt.Errorf("target staged inventory contains an invalid release ID")
			}
			staged[record.ID] = true
		}
		stagedKnown = true
	}
	statuses := make(map[string]string, len(releases))
	for _, release := range releases {
		isInstalled, isStaged := installed[release.ID], staged[release.ID]
		switch {
		case installedKnown && stagedKnown:
			switch {
			case isInstalled && isStaged:
				statuses[release.ID] = "installed and staged on target"
			case isInstalled:
				statuses[release.ID] = "already installed on target"
			case isStaged:
				statuses[release.ID] = "already staged on target"
			default:
				statuses[release.ID] = "not on target"
			}
		case installedKnown && isInstalled:
			statuses[release.ID] = "already installed on target"
		case installedKnown:
			statuses[release.ID] = "not installed; staged status unavailable"
		case stagedKnown && isStaged:
			statuses[release.ID] = "already staged on target"
		case stagedKnown:
			statuses[release.ID] = "not staged; installed status unavailable"
		default:
			statuses[release.ID] = "target status unavailable"
		}
	}
	return statuses, nil
}

// RunActivate switches to one already uploaded release after an explicit confirmation.
func RunActivate(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI) error {
	return runActivate(ctx, project, client, releaseID, ui, nil)
}

func runActivate(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI, targetSnapshot *releaseTargetSnapshot) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if releaseID == "" {
		return RunActivateStaged(ctx, project, client, ui)
	}
	phases, ok := client.(ReleasePhasesClient)
	if !ok {
		return fmt.Errorf("the selected project adapter does not support selected-release activation")
	}
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("activate requires a valid release identifier")
	}
	var err error
	var preflightProject ProjectContext
	preflightProjectLoaded := false
	if targetSnapshot == nil {
		if preflight, ok := client.(ReleaseActivationPreflightClient); ok {
			preflightProject, err = LoadContext(project.Dir)
			if err != nil {
				return fmt.Errorf("reload project manifest before activation preflight: %w", err)
			}
			preflightProjectLoaded = true
			if err := preflight.PreflightActivation(ctx, preflightProject); err != nil {
				return fmt.Errorf("activation preflight failed: %w", err)
			}
		}
		if targetClient, ok := client.(releaseTargetSnapshotClient); ok {
			snapshot, err := targetClient.resolveReleaseTarget(project)
			if err != nil {
				return fmt.Errorf("resolve activation target: %w", err)
			}
			targetSnapshot = &snapshot
		}
	}
	if targetSnapshot != nil {
		targetClient, ok := client.(releaseTargetSnapshotClient)
		if !ok {
			return fmt.Errorf("the selected project adapter cannot preflight the displayed activation target")
		}
		if !preflightProjectLoaded {
			preflightProject, err = LoadContext(project.Dir)
			if err != nil {
				return fmt.Errorf("reload project manifest before activation preflight: %w", err)
			}
		}
		if err := targetClient.preflightActivationOnTarget(ctx, preflightProject, *targetSnapshot); err != nil {
			return fmt.Errorf("activation preflight failed: %w", err)
		}
	}
	confirmation := "Activate release " + releaseID + "? This applies its declared backup, environment, runtime, and health-check steps."
	if targetSnapshot != nil {
		confirmation = "Activate release " + releaseID + " on " + targetSnapshot.display + "? This applies its declared backup, environment, runtime, and health-check steps."
	}
	confirmed, err := ui.Confirm(confirmation)
	if err != nil {
		return fmt.Errorf("read activation confirmation: %w", err)
	}
	if !confirmed {
		ui.Info("Activation cancelled.")
		return nil
	}
	currentProject, err := LoadContext(project.Dir)
	if err != nil {
		return fmt.Errorf("reload project manifest before activation: %w", err)
	}
	var activationErr error
	if targetSnapshot != nil {
		targetClient, ok := client.(releaseTargetSnapshotClient)
		if !ok {
			return fmt.Errorf("the selected project adapter cannot activate on the displayed target")
		}
		activationErr = targetClient.activateReleaseOnTarget(ctx, currentProject, releaseID, *targetSnapshot)
	} else {
		activationErr = phases.ActivateRelease(ctx, currentProject, releaseID)
	}
	if activationErr != nil {
		return fmt.Errorf("activation failed: %w", activationErr)
	}
	ui.Success("Release " + releaseID + " is active and passed its configured health check.")
	ui.Info("Next: nexssops status")
	return nil
}

// RunStatus prints the adapter's declared readiness checks without changing state.
func RunStatus(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	showChecks(ui, project.Manifest, checks)
	if hasBlockingChecks(checks) {
		return ErrReadinessBlocked
	}
	ui.Success("Project readiness checks passed.")
	return nil
}
