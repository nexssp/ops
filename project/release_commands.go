package project

import (
	"context"
	"fmt"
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
	releaseID, err := phases.BuildRelease(ctx, project)
	if err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	ui.Success("Built local release " + releaseID + ".")
	return nil
}

// RunUpload resumes the newest local build unless a release ID is supplied.
func RunUpload(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	phases, ok := client.(ReleasePhasesClient)
	if !ok {
		return fmt.Errorf("the selected project adapter does not support separate release uploads")
	}
	if releaseID == "" {
		var err error
		releaseID, err = LatestBuiltRelease(project)
		if err != nil {
			return err
		}
	}
	if !safeReleaseIDPattern.MatchString(releaseID) {
		return fmt.Errorf("invalid release identifier")
	}
	confirmed, err := ui.Confirm("Upload release " + releaseID + " to the configured target?")
	if err != nil {
		return fmt.Errorf("read upload confirmation: %w", err)
	}
	if !confirmed {
		ui.Info("Upload cancelled.")
		return nil
	}
	if err := phases.UploadRelease(ctx, project, releaseID); err != nil {
		return fmt.Errorf("upload failed: %w", err)
	}
	ui.Success("Release " + releaseID + " is verified in the target staging area.")
	return nil
}

// RunActivate switches to one already uploaded release after an explicit confirmation.
func RunActivate(ctx context.Context, project ProjectContext, client AdapterClient, releaseID string, ui SetupUI) error {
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
	confirmed, err := ui.Confirm("Activate release " + releaseID + "? This applies its declared backup, environment, runtime, and health-check steps.")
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
	if err := phases.ActivateRelease(ctx, currentProject, releaseID); err != nil {
		return fmt.Errorf("activation failed: %w", err)
	}
	ui.Success("Release " + releaseID + " is active and passed its configured health check.")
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
