package project

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// RunBackup checks configuration and requires explicit confirmation before the
// project's narrowly scoped backup hook runs. It does not infer DB semantics.
func RunBackup(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if project.Manifest.OPS.Deployment != nil && !hasConfiguredBackup(project.Manifest.OPS.Deployment) {
		return fmt.Errorf("no data backup is configured for this deployment")
	}
	if checks, err := fetchReadiness(ctx, project, client); err != nil {
		ui.Warn("Readiness could not be verified; the backup adapter will validate its own target.")
	} else {
		showChecks(ui, project.Manifest, checks)
	}
	confirmed, err := ui.Confirm("Run this project's configured backup hook now?")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read backup confirmation: %w", err)
	}
	if _, err := client.Call(ctx, AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterBackup, Project: project}); err != nil {
		return fmt.Errorf("backup failed: %w", err)
	}
	ui.Success("Project backup hook completed.")
	return nil
}

// RunRollback switches the code release only. Data restore remains a separate,
// application-specific operation and is never implied by this action.
func RunRollback(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if checks, err := fetchReadiness(ctx, project, client); err != nil {
		ui.Warn("Readiness could not be verified; the rollback adapter will validate its own target.")
	} else {
		showChecks(ui, project.Manifest, checks)
	}
	confirmed, err := ui.Confirm("Roll back the code release to the previous version? This does not restore a database or application data.")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read rollback confirmation: %w", err)
	}
	if _, err := client.Call(ctx, AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterRollback, Project: project}); err != nil {
		return fmt.Errorf("code rollback failed: %w", err)
	}
	ui.Success("Code release rolled back; data was left unchanged.")
	return nil
}

// RunEnvironmentUpdate applies the configured environment to the external
// runtime file, then restarts and health-checks the existing runtime only.
func RunEnvironmentUpdate(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if project.Manifest.OPS.Deployment != nil && !hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		return fmt.Errorf("this deployment has no external systemd runtime environment; static build settings require a new release")
	}
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	showChecks(ui, project.Manifest, checks)
	if hasBlockingChecks(checks) {
		ui.Warn("Environment was not changed because required settings are not ready.")
		return ErrReadinessBlocked
	}
	confirmed, err := ui.Confirm("Apply the configured values to the external runtime environment file and restart the existing runtime? This will not build or switch code.")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read environment update confirmation: %w", err)
	}
	if _, err := client.Call(ctx, AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterEnvironmentUpdate, Project: project}); err != nil {
		return fmt.Errorf("environment update failed: %w", err)
	}
	ui.Success("Runtime environment updated and health-checked; code was not changed.")
	return nil
}

// RunEnvironmentUndo restores the one-step runtime environment snapshot without
// changing the active code release.
func RunEnvironmentUndo(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if project.Manifest.OPS.Deployment != nil && !hasRuntimeEnvironment(project.Manifest.OPS.Deployment) {
		return fmt.Errorf("this deployment has no external systemd runtime environment to undo")
	}
	confirmed, err := ui.Confirm("Restore the previous external runtime environment file and restart the existing runtime? This will not change code.")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read environment undo confirmation: %w", err)
	}
	if _, err := client.Call(ctx, AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterEnvironmentUndo, Project: project}); err != nil {
		return fmt.Errorf("environment undo failed: %w", err)
	}
	ui.Success("Previous runtime environment restored and health-checked; code was not changed.")
	return nil
}

// RunProjectMenu provides the same guided lifecycle entry point for all
// manifest-driven projects. Each operation retains its readiness and
// confirmation gates.
func RunProjectMenu(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	if !ui.Interactive() {
		return fmt.Errorf("project lifecycle menu requires an interactive terminal")
	}
	isVPS := project.Manifest.OPS.Adapter == "vps"
	for {
		options := make([]string, 0, 10)
		actions := make([]string, 0, 9)
		if isVPS {
			options = append(options, "Configure private VPS target profile")
			actions = append(actions, "target")
		}
		if project.Manifest.OPS.Development != nil {
			options = append(options, "Prepare local development environment", "Start local development")
			actions = append(actions, "dev:setup", "dev:start")
		}
		deployment := project.Manifest.OPS.Deployment
		if hasRuntimeEnvironment(deployment) {
			options = append(options, "Update runtime environment only", "Undo the previous runtime environment change")
			actions = append(actions, "env:update", "env:undo")
		}
		options = append(options, "Set up project secrets and settings", "Deploy a new code release")
		actions = append(actions, "setup", "deploy")
		if deployment == nil || hasConfiguredBackup(deployment) {
			options = append(options, "Run configured backup")
			actions = append(actions, "backup")
		}
		options = append(options, "Roll back the previous code release (data unchanged)", "Exit")
		actions = append(actions, "rollback", "exit")
		choice, err := ui.Select("Project lifecycle — "+project.Manifest.Project.Name, options)
		if errors.Is(err, io.EOF) || choice == 0 && err == nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read lifecycle menu choice: %w", err)
		}
		if choice < 1 || choice > len(options) {
			return fmt.Errorf("lifecycle menu returned an invalid choice")
		}
		action := actions[choice-1]
		if action == "target" {
			if operationErr := RunTargetSetup(ctx, project, "", ui); operationErr != nil {
				ui.Error(operationErr.Error())
			}
			continue
		}
		var operationErr error
		switch action {
		case "dev:setup":
			operationErr = RunDevelopment(ctx, project, "setup", ui)
		case "dev:start":
			operationErr = RunDevelopment(ctx, project, "start", ui)
		case "setup":
			operationErr = RunSetup(ctx, project, client, ui)
		case "deploy":
			operationErr = RunDeploy(ctx, project, client, ui)
		case "backup":
			operationErr = RunBackup(ctx, project, client, ui)
		case "rollback":
			operationErr = RunRollback(ctx, project, client, ui)
		case "env:update":
			operationErr = RunEnvironmentUpdate(ctx, project, client, ui)
		case "env:undo":
			operationErr = RunEnvironmentUndo(ctx, project, client, ui)
		case "exit":
			return nil
		default:
			return fmt.Errorf("lifecycle menu returned an invalid choice")
		}
		if operationErr != nil {
			ui.Error(operationErr.Error())
		}
	}
}
