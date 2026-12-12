package project

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DevelopmentSpec keeps local dependency setup and the project start command
// in the same manifest, without mixing either into production deployment.
type DevelopmentSpec struct {
	Setup []CommandSpec `yaml:"setup,omitempty" json:"setup,omitempty"`
	Start CommandSpec   `yaml:"start" json:"start"`
}

// ValidateDevelopment validates the optional local development commands.
func ValidateDevelopment(manifest Manifest) error {
	development := manifest.OPS.Development
	if development == nil {
		return nil
	}
	if len(development.Setup) > 16 {
		return fmt.Errorf("ops.development.setup exceeds the 16-command limit")
	}
	if err := validateCommands(development.Setup, "ops.development.setup"); err != nil {
		return err
	}
	if len(development.Start.Run) == 0 {
		return fmt.Errorf("ops.development.start.run is required")
	}
	return validateCommands([]CommandSpec{development.Start}, "ops.development.start")
}

// RunDevelopment executes the declared local setup or start command. Commands
// are argument vectors (not shell strings), run from the project tree, and do
// not call the deployment adapter or access a remote target.
func RunDevelopment(ctx context.Context, project ProjectContext, action string, ui SetupUI) error {
	if err := project.Validate(); err != nil {
		return err
	}
	if ui == nil {
		return fmt.Errorf("development UI is nil")
	}
	if err := ValidateDevelopment(project.Manifest); err != nil {
		return err
	}
	development := project.Manifest.OPS.Development
	if development == nil {
		return fmt.Errorf("ops.development is not configured")
	}

	var commands []CommandSpec
	var label string
	switch action {
	case "setup":
		commands = development.Setup
		label = "setup"
		if len(commands) == 0 {
			return fmt.Errorf("ops.development.setup has no commands")
		}
	case "start":
		commands = []CommandSpec{development.Start}
		label = "start"
	default:
		return fmt.Errorf("development action must be setup or start")
	}

	ui.Info(fmt.Sprintf("Running local development %s for %s; no deployment target will be contacted.", label, project.Manifest.Project.Name))
	for index, spec := range commands {
		if err := ctx.Err(); err != nil {
			return err
		}
		workingDir, err := resolveDevelopmentDir(project.Dir, spec.Dir)
		if err != nil {
			return fmt.Errorf("development %s step %d: %w", label, index+1, err)
		}
		ui.Info(fmt.Sprintf("Development %s step %d of %d.", label, index+1, len(commands)))
		command := exec.CommandContext(ctx, spec.Run[0], spec.Run[1:]...)
		command.Dir = workingDir
		command.Stdin = os.Stdin
		command.Stdout = os.Stdout
		command.Stderr = os.Stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("development %s step %d failed: %w", label, index+1, err)
		}
	}
	ui.Success(fmt.Sprintf("Local development %s completed.", label))
	return nil
}

func resolveDevelopmentDir(projectDir, relative string) (string, error) {
	root, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return "", fmt.Errorf("resolve project directory")
	}
	if relative == "" {
		return root, nil
	}
	candidate := filepath.Join(root, filepath.FromSlash(relative))
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve command directory")
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("command directory must stay inside the project")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("command directory must be an existing project folder")
	}
	return resolved, nil
}
