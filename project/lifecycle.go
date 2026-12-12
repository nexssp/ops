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
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	showChecks(ui, project.Manifest, checks)
	if hasBlockingChecks(checks) {
		return ErrReadinessBlocked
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
	checks, err := fetchReadiness(ctx, project, client)
	if err != nil {
		return err
	}
	showChecks(ui, project.Manifest, checks)
	if hasBlockingChecks(checks) {
		return ErrReadinessBlocked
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
		options := make([]string, 0, 6)
		if isVPS {
			options = append(options, "Configure private VPS target profile")
		}
		options = append(options,
			"Set up project secrets and settings",
			"Deploy a new code release",
			"Run configured backup hook",
			"Roll back the previous code release (data unchanged)",
			"Exit",
		)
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
		if isVPS && choice == 1 {
			if operationErr := RunTargetSetup(ctx, project, "", ui); operationErr != nil {
				ui.Error(operationErr.Error())
			}
			continue
		}
		if isVPS {
			choice--
		}
		var operationErr error
		switch choice {
		case 1:
			operationErr = RunSetup(ctx, project, client, ui)
		case 2:
			operationErr = RunDeploy(ctx, project, client, ui)
		case 3:
			operationErr = RunBackup(ctx, project, client, ui)
		case 4:
			operationErr = RunRollback(ctx, project, client, ui)
		case 5:
			return nil
		default:
			return fmt.Errorf("lifecycle menu returned an invalid choice")
		}
		if operationErr != nil {
			ui.Error(operationErr.Error())
		}
	}
}
