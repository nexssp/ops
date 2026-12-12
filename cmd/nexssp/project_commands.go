package main

import (
	"context"
	"fmt"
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
	client := project.CommandAdapterClient{}
	switch command {
	case "setup":
		return project.RunSetup(ctx, projectContext, client, ui)
	case "deploy":
		return project.RunDeploy(ctx, projectContext, client, ui)
	default:
		return fmt.Errorf("unsupported project command %q", command)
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
	case "deploy":
		fmt.Print(`Usage: nexssp deploy [--project <folder>]

Check required readiness and run the selected project's deploy adapter.
With no --project, _nexss.yml is read from the current folder only.
`)
	}
}
