package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nexssp/ops/project"
)

type projectCommandOptions struct {
	ProjectDir string
	Help       bool
}

func parseProjectCommandArgs(args []string) (projectCommandOptions, error) {
	var options projectCommandOptions
	seenProject := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch {
		case argument == "--help" || argument == "-h":
			options.Help = true
		case argument == "--project":
			if seenProject {
				return projectCommandOptions{}, fmt.Errorf("--project may be specified only once")
			}
			if index+1 >= len(args) || args[index+1] == "" || strings.HasPrefix(args[index+1], "--") {
				return projectCommandOptions{}, fmt.Errorf("--project requires a folder path")
			}
			index++
			options.ProjectDir = args[index]
			seenProject = true
		case strings.HasPrefix(argument, "--project="):
			if seenProject {
				return projectCommandOptions{}, fmt.Errorf("--project may be specified only once")
			}
			options.ProjectDir = strings.TrimPrefix(argument, "--project=")
			if options.ProjectDir == "" {
				return projectCommandOptions{}, fmt.Errorf("--project requires a folder path")
			}
			seenProject = true
		default:
			return projectCommandOptions{}, fmt.Errorf("unknown argument %q", argument)
		}
	}
	return options, nil
}

func handleProjectSetup(args []string) error {
	return runProjectCommand("setup", args)
}

func handleProjectDeploy(args []string) error {
	return runProjectCommand("deploy", args)
}

func handleProjectBackup(args []string) error {
	return runProjectCommand("backup", args)
}

func handleProjectRollback(args []string) error {
	return runProjectCommand("rollback", args)
}

func handleProjectEnv(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("env: action must be update or undo")
	}
	action := args[0]
	if action != "update" && action != "undo" {
		return fmt.Errorf("env: action must be update or undo")
	}
	return runProjectCommand("env:"+action, args[1:])
}

func handleProjectDev(args []string) error {
	action := "start"
	if len(args) > 0 && (args[0] == "setup" || args[0] == "start") {
		action, args = args[0], args[1:]
	} else if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("dev: action must be setup or start")
	}
	return runProjectCommand("dev:"+action, args)
}

func handleProjectMenu(args []string) error {
	return runProjectCommand("project", args)
}

func handleTargetSetup(args []string) error {
	return runProjectCommand("target", args)
}

func runProjectCommand(command string, args []string) error {
	options, err := parseProjectCommandArgs(args)
	if err != nil {
		return fmt.Errorf("%s: %w", command, err)
	}
	if options.Help {
		printProjectCommandHelp(command)
		return nil
	}

	projectDir := options.ProjectDir
	if projectDir == "" {
		projectDir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("%s: determine current project directory: %w", command, err)
		}
	}
	projectDir, err = filepath.Abs(projectDir)
	if err != nil {
		return fmt.Errorf("%s: resolve project directory: %w", command, err)
	}
	projectContext, err := project.LoadContext(projectDir)
	if err != nil {
		return fmt.Errorf("%s: %w", command, err)
	}

	ui := project.NewTerminalUI(os.Stdin, os.Stdout)
	ctx := context.Background()
	if handled, err := runNativeMenuCommand(ctx, command, projectContext, ui.Interactive(), os.Stdin, os.Stdout, os.Stderr); handled {
		return err
	}
	if strings.HasPrefix(command, "dev:") {
		return project.RunDevelopment(ctx, projectContext, strings.TrimPrefix(command, "dev:"), ui)
	}
	var client project.AdapterClient = project.CommandAdapterClient{}
	targetProfilesPath := ""
	if projectContext.Manifest.OPS.Adapter == "vps" {
		profilesPath, err := project.DefaultTargetProfilesPath()
		if err != nil {
			return fmt.Errorf("%s: resolve private VPS target profile path: %w", command, err)
		}
		targetProfilesPath = profilesPath
		client = project.VPSAdapterClient{ProfilesPath: profilesPath}
	}
	switch command {
	case "setup":
		return project.RunSetup(ctx, projectContext, client, ui)
	case "deploy":
		return project.RunDeploy(ctx, projectContext, client, ui)
	case "backup":
		return project.RunBackup(ctx, projectContext, client, ui)
	case "rollback":
		return project.RunRollback(ctx, projectContext, client, ui)
	case "env:update":
		return project.RunEnvironmentUpdate(ctx, projectContext, client, ui)
	case "env:undo":
		return project.RunEnvironmentUndo(ctx, projectContext, client, ui)
	case "project":
		return project.RunProjectMenu(ctx, projectContext, client, ui)
	case "target":
		return project.RunTargetSetup(ctx, projectContext, targetProfilesPath, ui)
	default:
		return fmt.Errorf("unsupported project command %q", command)
	}
}

func runNativeMenuCommand(ctx context.Context, command string, projectContext project.ProjectContext, interactive bool, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	if projectContext.Manifest.OPS.NativeMenu == nil {
		return false, nil
	}
	if command == "project" {
		if !interactive {
			return true, fmt.Errorf("native project operations menu requires an interactive terminal")
		}
		return true, project.RunNativeMenu(ctx, projectContext, stdin, stdout, stderr)
	}
	switch command {
	case "setup", "deploy", "backup", "rollback", "env:update", "env:undo", "target":
		return true, fmt.Errorf("this project keeps lifecycle actions in its native workflow; run nexssp project --project %q", projectContext.Dir)
	default:
		return false, nil
	}
}

func printProjectCommandHelp(command string) {
	switch command {
	case "setup":
		fmt.Print(`Usage: nexssp setup [--project <folder>]

Collect project settings, validate them, and show readiness before applying.
With no --project, _nexss.yml is read from the current folder only.
Values are applied only after explicit confirmation.
`)
	case "dev:start", "dev:setup":
		fmt.Print(`Usage: nexssp dev [setup|start] [--project <folder>]

Run the project's local development setup commands or start command.
With no action, 'start' is used. This does not contact a deployment target.
`)
	case "deploy":
		fmt.Print(`Usage: nexssp deploy [--project <folder>]

Check required readiness and run the selected project's deploy adapter.
With no --project, _nexss.yml is read from the current folder only.
`)
	case "backup":
		fmt.Print(`Usage: nexssp backup [--project <folder>]

Run the configured backup: a verified PostgreSQL snapshot or project hook.
Backup does not imply database restore.
`)
	case "rollback":
		fmt.Print(`Usage: nexssp rollback [--project <folder>]

Switch to the previous code release and verify its configured HTTP endpoint.
This does not restore a database or application data.
`)
	case "env:update":
		fmt.Print(`Usage: nexssp env update [--project <folder>]

Apply configured settings to the external runtime environment file and restart
the existing systemd runtime after confirmation and verify health. Does not
build or switch code; static build settings require a new release.
`)
	case "env:undo":
		fmt.Print(`Usage: nexssp env undo [--project <folder>]

Restore the one-step previous runtime environment file after confirmation,
restart the existing systemd runtime, and verify health. Does not change code.
`)
	case "project":
		fmt.Print(`Usage: nexssp project [--project <folder>]

Open the guided setup, local development, deploy, backup, environment update/
undo, and code rollback menu when those actions apply to the manifest. If the
manifest declares ops.native_menu, launch that project-owned workflow instead.
`)
	case "target":
		fmt.Print(`Usage: nexssp target [--project <folder>]

Configure this project's private VPS target profile outside its repository.
`)
	}
}
