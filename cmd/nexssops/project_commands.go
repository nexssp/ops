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
	ProjectDir    string
	Help          bool
	ChooseProfile bool
	EditSSH       bool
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
		case argument == "--choose-profile":
			options.ChooseProfile = true
		case argument == "--edit-ssh":
			options.EditSSH = true
		default:
			return projectCommandOptions{}, fmt.Errorf("unknown argument %q", argument)
		}
	}
	return options, nil
}

func handleProjectSetup(args []string) error {
	return runProjectCommand("setup", args)
}

func handleProjectBuild(args []string) error {
	return runProjectCommand("build", args)
}

func handleProjectUpload(args []string) error {
	releaseID, args := takeOptionalReleaseID(args)
	return runProjectCommandWithRelease("upload", releaseID, args)
}

func handleProjectActivate(args []string) error {
	releaseID, args := takeOptionalReleaseID(args)
	return runProjectCommandWithRelease("activate", releaseID, args)
}

func handleProjectSettings(args []string) error {
	return runProjectCommand("settings", args)
}

func takeOptionalReleaseID(args []string) (string, []string) {
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--help" || argument == "-h" {
			return "", args
		}
		if argument == "--project" {
			if index+1 < len(args) {
				index++
			}
			continue
		}
		if strings.HasPrefix(argument, "--project=") || strings.HasPrefix(argument, "-") {
			continue
		}
		remaining := append([]string(nil), args[:index]...)
		remaining = append(remaining, args[index+1:]...)
		return argument, remaining
	}
	return "", args
}

func handleProjectDeploy(args []string) error {
	releaseID, args := takeOptionalReleaseID(args)
	return runProjectCommandWithRelease("deploy", releaseID, args)
}

func handleProjectBackup(args []string) error {
	action := "create"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	switch action {
	case "create":
		return runProjectCommand("backup", args)
	case "list":
		return runProjectCommand("backup:list", args)
	case "download":
		destination := ""
		remaining := make([]string, 0, len(args))
		for index := 0; index < len(args); index++ {
			argument := args[index]
			switch {
			case argument == "--destination":
				if destination != "" || index+1 >= len(args) || args[index+1] == "" || strings.HasPrefix(args[index+1], "--") {
					return fmt.Errorf("backup download: --destination requires one local folder path and may be specified once")
				}
				index++
				destination = args[index]
			case strings.HasPrefix(argument, "--destination="):
				if destination != "" || strings.TrimPrefix(argument, "--destination=") == "" {
					return fmt.Errorf("backup download: --destination requires one local folder path and may be specified once")
				}
				destination = strings.TrimPrefix(argument, "--destination=")
			default:
				remaining = append(remaining, argument)
			}
		}
		releaseID, remaining := takeOptionalReleaseID(remaining)
		return runProjectCommandWithLocalDestination("backup:download", releaseID, destination, remaining)
	case "restore":
		return fmt.Errorf("database restore is not implemented as a generic OPS lifecycle operation; no database changes were made")
	default:
		return fmt.Errorf("backup action must be create, list, download, or restore")
	}
}

func handleProjectReleases(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Print("Usage: nexssops releases list [--project <folder>] | cleanup [--project <folder>]\n")
		return nil
	}
	if len(args) == 0 {
		return fmt.Errorf("releases: action must be list or cleanup")
	}
	action := args[0]
	if action != "list" && action != "cleanup" {
		return fmt.Errorf("releases: action must be list or cleanup")
	}
	return runProjectCommand("releases:"+action, args[1:])
}

func handleProjectCleanup(args []string) error {
	preview := false
	remaining := make([]string, 0, len(args))
	for _, argument := range args {
		if argument == "--preview" {
			if preview {
				return fmt.Errorf("cleanup: --preview may be specified only once")
			}
			preview = true
			continue
		}
		remaining = append(remaining, argument)
	}
	if !preview {
		if len(remaining) == 1 && (remaining[0] == "--help" || remaining[0] == "-h") {
			printProjectCommandHelp("cleanup")
			return nil
		}
		return fmt.Errorf("usage: nexssops cleanup --preview [--project <folder>]")
	}
	return runProjectCommand("releases:cleanup", remaining)
}

func handleProjectRollback(args []string) error {
	return runProjectCommand("rollback", args)
}

func handleProjectEnv(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Print("Usage: nexssops env <example|review|edit|import|apply|undo> [--project <folder>]\nFor env example, add --write to create a new .env without overwriting an existing file.\n")
		return nil
	}
	if len(args) == 0 {
		return fmt.Errorf("env: action must be example, review, edit, import, apply, or undo")
	}
	action := args[0]
	switch action {
	case "example":
		return handleProjectEnvExample(args[1:])
	case "review":
		return runProjectCommand("env:review", args[1:])
	case "import":
		return runProjectCommand("env:import", args[1:])
	case "edit":
		return runProjectCommand("settings", args[1:])
	case "apply", "update":
		return runProjectCommand("env:update", args[1:])
	case "undo":
		return runProjectCommand("env:undo", args[1:])
	default:
		return fmt.Errorf("env: action must be example, review, edit, import, apply, or undo")
	}
}

func handleProjectEnvExample(args []string) error {
	return handleProjectEnvExampleWithIO(args, os.Stdout, os.Stderr)
}

type projectEnvExampleOptions struct {
	ProjectDir string
	Help       bool
	Write      bool
}

func parseProjectEnvExampleArgs(args []string) (projectEnvExampleOptions, error) {
	remaining := make([]string, 0, len(args))
	write := false
	for _, argument := range args {
		if argument != "--write" {
			remaining = append(remaining, argument)
			continue
		}
		if write {
			return projectEnvExampleOptions{}, fmt.Errorf("--write may be specified only once")
		}
		write = true
	}
	projectOptions, err := parseProjectCommandArgs(remaining)
	if err != nil {
		return projectEnvExampleOptions{}, err
	}
	return projectEnvExampleOptions{ProjectDir: projectOptions.ProjectDir, Help: projectOptions.Help, Write: write}, nil
}

func handleProjectEnvExampleWithIO(args []string, stdout, stderr io.Writer) error {
	options, err := parseProjectEnvExampleArgs(args)
	if err != nil {
		return fmt.Errorf("env example: %w", err)
	}
	if options.Help {
		fmt.Fprint(stdout, "Usage: nexssops env example [--write] [--project <folder>]\nRender a safe runtime environment template from nexss.ops.yml. Secret values are always blank.\nBy default the template is written to stdout; --write creates a new .env only if it does not already exist.\n")
		return nil
	}

	var projectContext project.ProjectContext
	var diagnostics []project.ManifestDiagnostic
	if options.ProjectDir == "" {
		projectContext, diagnostics, err = project.DiscoverContextWithDiagnostics()
		if err != nil {
			return fmt.Errorf("env example: discover project: %w", err)
		}
	} else {
		projectDir, err := filepath.Abs(options.ProjectDir)
		if err != nil {
			return fmt.Errorf("env example: resolve project directory: %w", err)
		}
		projectContext, diagnostics, err = project.LoadContextWithDiagnostics(projectDir)
		if err != nil {
			return fmt.Errorf("env example: %w", err)
		}
	}
	for _, diagnostic := range diagnostics {
		if _, err := fmt.Fprintf(stderr, "warning: %s\n", diagnostic); err != nil {
			return fmt.Errorf("env example: write manifest diagnostic: %w", err)
		}
	}

	example, err := project.RenderEnvironmentExample(projectContext.Manifest)
	if err != nil {
		return fmt.Errorf("env example: %w", err)
	}
	if options.Write {
		environmentPath := filepath.Join(projectContext.Dir, ".env")
		if err := writeNewEnvironmentFile(environmentPath, example); err != nil {
			return fmt.Errorf("env example: %w", err)
		}
		if _, err := fmt.Fprintf(stderr, "Created new %s (mode 0600 where Unix permissions apply).\n", environmentPath); err != nil {
			return fmt.Errorf("env example: write status: %w", err)
		}
	} else if _, err := stdout.Write(example); err != nil {
		return fmt.Errorf("env example: write output: %w", err)
	}
	if err := writeEnvironmentExampleNextSteps(stderr, projectContext, options.Write); err != nil {
		return fmt.Errorf("env example: write next steps: %w", err)
	}
	return nil
}

func writeNewEnvironmentFile(path string, contents []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%s already exists; refusing to overwrite", filepath.Base(path))
		}
		return fmt.Errorf("create %s: %w", filepath.Base(path), err)
	}
	written, writeErr := file.Write(contents)
	if writeErr == nil && written != len(contents) {
		writeErr = io.ErrShortWrite
	}
	if writeErr != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write %s: %w", filepath.Base(path), writeErr)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("sync %s: %w", filepath.Base(path), err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close %s: %w", filepath.Base(path), err)
	}
	return nil
}

func writeEnvironmentExampleNextSteps(output io.Writer, projectContext project.ProjectContext, wroteFile bool) error {
	if !wroteFile {
		if _, err := fmt.Fprintln(output, "Use `nexssops env example --write` to create a new `.env`, or redirect stdout to `.env.example`."); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(output, "Next steps (run from this project folder):"); err != nil {
		return err
	}
	step := 1
	artifact := "generated template"
	if wroteFile {
		artifact = "local `.env`"
	}
	if _, err := fmt.Fprintf(output, "%d. Review the %s and fill in blank application values. Keep `.env` out of version control; this command does not load it into OPS settings or send it anywhere.\n", step, artifact); err != nil {
		return err
	}
	step++
	if projectContext.Manifest.OPS.NativeMenu != nil {
		if _, err := fmt.Fprintf(output, "%d. Run `nexssops project` to open this project's declared native workflow; it replaces the generic lifecycle commands.\n", step); err != nil {
			return err
		}
		step++
	} else {
		if projectContext.Manifest.OPS.Adapter == "vps" {
			if _, err := fmt.Fprintf(output, "%d. Run `nexssops target` to configure the private VPS connection and project paths.\n", step); err != nil {
				return err
			}
			step++
		}
		if _, err := fmt.Fprintf(output, "%d. Run `nexssops setup` to enter declared settings and check readiness.\n", step); err != nil {
			return err
		}
		step++
	}
	if development := projectContext.Manifest.OPS.Development; development != nil {
		if len(development.Setup) > 0 {
			if _, err := fmt.Fprintf(output, "%d. Optionally run `nexssops dev setup` for local development dependencies.\n", step); err != nil {
				return err
			}
			step++
		}
		if _, err := fmt.Fprintf(output, "%d. Optionally run `nexssops dev` to start the local project.\n", step); err != nil {
			return err
		}
		step++
	}
	if projectContext.Manifest.OPS.NativeMenu == nil {
		deployGuidance := "run `nexssops deploy` to execute this project's deployment adapter."
		if projectContext.Manifest.OPS.Adapter == "vps" {
			deployGuidance = "run `nexssops deploy` to build, upload, and activate the release."
		}
		if _, err := fmt.Fprintf(output, "%d. When ready, %s\n", step, deployGuidance); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(output, "Add `--project <folder>` to commands when running outside this project folder.")
	return err
}

func handleProjectDatabase(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Print("Usage: nexssops db <init|update|provision>\n")
		return nil
	}
	if len(args) == 0 {
		return fmt.Errorf("db: action must be init, update, or provision")
	}
	action := args[0]
	if action != "init" && action != "update" && action != "provision" {
		return fmt.Errorf("db: action must be init, update, or provision")
	}
	return fmt.Errorf("db %s is project-specific and has no declared shared OPS lifecycle hook; no database operation was run", action)
}

func handleProjectProviders(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Print("Usage: nexssops providers list [--project <folder>] | info <category>/<id> | configure | disable\nThe built-in catalog is metadata; runtime behavior remains project-owned.\n")
		return nil
	}
	if len(args) == 0 {
		return fmt.Errorf("providers: action must be list, info, configure, or disable")
	}
	action := args[0]
	if action == "info" {
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
			fmt.Print("Usage: nexssops providers info <category>/<id>\nShow the OPS-owned provider definition and standard environment fields.\n")
			return nil
		}
		if len(args) != 2 {
			return fmt.Errorf("usage: nexssops providers info <category>/<id>")
		}
		category, id, found := strings.Cut(args[1], "/")
		if !found || category == "" || id == "" || strings.Contains(id, "/") {
			return fmt.Errorf("providers info: provider must be written as <category>/<id>")
		}
		entry, err := project.LookupProviderCatalog(category, id)
		if err != nil {
			return fmt.Errorf("providers info: %w", err)
		}
		fmt.Printf("%s/%s — %s\n", entry.Category, entry.ID, entry.Name)
		fmt.Printf("Purpose: %s\n", entry.Purpose)
		fmt.Printf("Documentation: %s\n", entry.DocsURL)
		fmt.Println("OPS catalog metadata only; this does not claim the project implements this provider at runtime.")
		if len(entry.Fields) == 0 {
			fmt.Println("Standard environment fields: none")
			return nil
		}
		fmt.Println("Standard environment fields:")
		for _, field := range entry.Fields {
			requirement := "optional"
			if field.Required {
				requirement = "required"
			}
			secret := "ordinary"
			if field.Secret {
				secret = "secret"
			}
			fmt.Printf("  %s (%s; %s; %s", field.Name, field.Type, requirement, secret)
			if field.Default != "" {
				fmt.Printf("; default=%s", field.Default)
			}
			fmt.Println(")")
			if field.ConditionalNotes != "" {
				fmt.Printf("    Notes: %s\n", field.ConditionalNotes)
			}
			if field.Example != "" {
				fmt.Printf("    Example placeholder (not active): %s\n", field.Example)
			}
		}
		return nil
	}
	if action != "list" && action != "configure" && action != "disable" {
		return fmt.Errorf("providers: action must be list, info, configure, or disable")
	}
	options, err := parseProjectCommandArgs(args[1:])
	if err != nil {
		return fmt.Errorf("providers: %w", err)
	}
	if options.Help {
		fmt.Print("Usage: nexssops providers list [--project <folder>] | info <category>/<id> | configure | disable\nThe built-in catalog is metadata; runtime behavior remains project-owned.\n")
		return nil
	}
	if action != "list" {
		return fmt.Errorf("providers %s is not a generic runtime operation; use project settings only for provider behavior supported by the application", action)
	}
	if options.ProjectDir == "" {
		hasSelection, err := hasCurrentProjectSelection()
		if err != nil {
			return fmt.Errorf("providers: %w", err)
		}
		if hasSelection {
			projectContext, err := project.DiscoverContext()
			if err != nil {
				return fmt.Errorf("providers: discover project: %w", err)
			}
			printProjectProviders(projectContext)
			return nil
		}
		return printProviderCatalog()
	}
	projectDir := options.ProjectDir
	projectDir, err = filepath.Abs(projectDir)
	if err != nil {
		return fmt.Errorf("providers: resolve project directory: %w", err)
	}
	projectContext, err := project.LoadContext(projectDir)
	if err != nil {
		return fmt.Errorf("providers: %w", err)
	}
	printProjectProviders(projectContext)
	return nil
}

func hasCurrentProjectSelection() (bool, error) {
	for _, name := range []string{project.ManifestFileName, project.ProjectSelectorFileName} {
		if _, err := os.Lstat(name); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

func printProviderCatalog() error {
	entries, err := project.ListProviderCatalog()
	if err != nil {
		return fmt.Errorf("providers: %w", err)
	}
	fmt.Println("OPS built-in provider catalog (metadata only; runtime support is project-owned):")
	for _, entry := range entries {
		fmt.Printf("%s/%s — %s — %s (%d standard fields)\n", entry.Category, entry.ID, entry.Name, entry.Purpose, len(entry.Fields))
	}
	return nil
}

func printProjectProviders(projectContext project.ProjectContext) {
	providers := projectContext.Manifest.OPS.Setup.Providers
	if len(providers) == 0 {
		fmt.Println("No providers are selected in this project manifest.")
		return
	}
	fmt.Println("Selected provider metadata from the OPS catalog (not proof of application runtime support):")
	for _, provider := range providers {
		fmt.Printf("%s/%s — %s — %s — %s\n", provider.Category, provider.ID, provider.Name, provider.Purpose, provider.URL)
	}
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
	if len(args) > 0 && args[0] == "trust-host-key" {
		return runProjectCommand("target:trust-host-key", args[1:])
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		args = append([]string{"--project", args[0]}, args[1:]...)
	}
	return runProjectCommand("target", args)
}

func runProjectCommand(command string, args []string) error {
	return runProjectCommandWithRelease(command, "", args)
}

func runProjectCommandWithRelease(command, releaseID string, args []string) error {
	return runProjectCommandWithLocalDestination(command, releaseID, "", args)
}

func runProjectCommandWithLocalDestination(command, releaseID, destination string, args []string) error {
	options, err := parseProjectCommandArgs(args)
	if err != nil {
		return fmt.Errorf("%s: %w", command, err)
	}
	if options.Help {
		printProjectCommandHelp(command)
		return nil
	}
	if command != "target" && (options.ChooseProfile || options.EditSSH) {
		return fmt.Errorf("%s: --choose-profile and --edit-ssh are only valid for target", command)
	}

	var projectContext project.ProjectContext
	if options.ProjectDir == "" {
		projectContext, err = project.DiscoverContext()
		if err != nil {
			return fmt.Errorf("%s: discover project: %w", command, err)
		}
	} else {
		projectDir, err := filepath.Abs(options.ProjectDir)
		if err != nil {
			return fmt.Errorf("%s: resolve project directory: %w", command, err)
		}
		projectContext, err = project.LoadContext(projectDir)
		if err != nil {
			return fmt.Errorf("%s: %w", command, err)
		}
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
	case "settings":
		return project.RunSetup(ctx, projectContext, client, ui)
	case "status", "check":
		return project.RunStatus(ctx, projectContext, client, ui)
	case "build":
		return project.RunBuild(ctx, projectContext, client, ui)
	case "upload":
		return project.RunUpload(ctx, projectContext, client, releaseID, ui)
	case "activate":
		return project.RunActivate(ctx, projectContext, client, releaseID, ui)
	case "deploy":
		if releaseID != "" {
			return project.RunDeployRelease(ctx, projectContext, client, releaseID, ui)
		}
		return project.RunDeploy(ctx, projectContext, client, ui)
	case "backup":
		return project.RunBackup(ctx, projectContext, client, ui)
	case "backup:list":
		return project.RunPostgresBackupList(ctx, projectContext, client, ui)
	case "backup:download":
		return project.RunPostgresBackupDownload(ctx, projectContext, client, ui, releaseID, destination)
	case "releases:list":
		return project.RunReleaseList(ctx, projectContext, client, ui)
	case "releases:cleanup":
		return project.RunReleaseCleanup(ctx, projectContext, client, ui)
	case "rollback":
		return project.RunRollbackToRelease(ctx, projectContext, client, ui)
	case "env:update":
		return project.RunEnvironmentUpdate(ctx, projectContext, client, ui)
	case "env:review":
		return project.RunEnvironmentReview(ctx, projectContext, client, ui)
	case "env:import":
		return project.RunEnvironmentImport(ctx, projectContext, client, ui)
	case "env:undo":
		return project.RunEnvironmentUndo(ctx, projectContext, client, ui)
	case "project":
		return project.RunProjectMenu(ctx, projectContext, client, ui)
	case "target":
		return project.RunTargetSetupWithOptions(ctx, projectContext, targetProfilesPath, project.TargetSetupOptions{
			ChooseProfile: options.ChooseProfile,
			EditSSH:       options.EditSSH,
		}, ui)
	case "target:trust-host-key":
		return project.RunProjectHostKeyTrust(ctx, projectContext, targetProfilesPath, ui)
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
	case "setup", "settings", "build", "upload", "activate", "deploy", "backup", "backup:list", "backup:download", "releases:list", "releases:cleanup", "rollback", "env:update", "env:review", "env:import", "env:undo", "target", "target:trust-host-key":
		return true, fmt.Errorf("this project keeps lifecycle actions in its native workflow; run nexssops project --project %q", projectContext.Dir)
	default:
		return false, nil
	}
}

func printProjectCommandHelp(command string) {
	switch command {
	case "build":
		fmt.Print(`Usage: nexssops build [--project <folder>]

Run declared local build steps and save a private checksummed release artifact.
This command does not contact a deployment target.
`)
	case "upload":
		fmt.Print(`Usage: nexssops upload [<release>] [--project <folder>]

Upload a local release artifact with resumable offset checks and target checksum
verification. If <release> is omitted, choose a verified local build from a
newest-first numbered list that shows installed and staged target presence.
`)
	case "activate":
		fmt.Print(`Usage: nexssops activate [<release>] [--project <folder>]

Activate one uploaded release, applying declared backup, environment, runtime,
and health-check steps after confirmation. With no ID, choose a verified staged
upload. Does not rebuild or re-upload.
`)
	case "settings":
		fmt.Print(`Usage: nexssops settings [--project <folder>]

Open the project settings and readiness workflow.
`)
	case "status", "check":
		fmt.Printf(`Usage: nexssops %s [--project <folder>]

Show declared project readiness checks without changing state.
`, command)
	case "setup":
		fmt.Print(`Usage: nexssops setup [--project <folder>]

Collect project settings, validate them, and show readiness before applying.
With no --project, use nexss.ops.yml here or nexss.ops.config.yml's project_dir.
Values are applied only after explicit confirmation.
`)
	case "dev:start", "dev:setup":
		fmt.Print(`Usage: nexssops dev [setup|start] [--project <folder>]

Run the project's local development setup commands or start command.
With no action, 'start' is used. This does not contact a deployment target.
`)
	case "deploy":
		fmt.Print(`Usage: nexssops deploy [<release>] [--project <folder>]

Without <release>, check readiness and build, upload, and activate a new release.
With <release>, upload/resume an existing local release to the displayed target,
then ask separately before activation after upload verification. Rebinding a
release saved for another target requires its own explicit confirmation.
With no --project, use nexss.ops.yml here or nexss.ops.config.yml's project_dir.
`)
	case "backup":
		fmt.Print(`Usage: nexssops backup create [--project <folder>]

Run the configured backup: a verified PostgreSQL snapshot or project hook.
`)
	case "backup:list":
		fmt.Print(`Usage: nexssops backup list [--project <folder>]

List complete checksum-verified OPS PostgreSQL snapshot bundles.
`)
	case "backup:download":
		fmt.Print(`Usage: nexssops backup download [<backup-id>] [--destination <folder>] [--project <folder>]

Download a complete verified snapshot bundle into the private target-profile
folder, or the explicit local destination. No restore is performed.
`)
	case "releases:list":
		fmt.Print(`Usage: nexssops releases list [--project <folder>]

List OPS-managed immutable code releases and mark the active and previous ones.
`)
	case "releases:cleanup":
		fmt.Print(`Usage: nexssops releases cleanup [--project <folder>]

			Preview inactive releases and, after confirmation, remove only the exact listed
			directories. Active, previous, and the three newest other releases are retained.
			`)
	case "cleanup":
		fmt.Print(`Usage: nexssops cleanup --preview [--project <folder>]

Preview inactive releases and ask for explicit confirmation before removing only
the exact listed directories. Active, previous, and the three newest other
releases are retained.
`)
	case "rollback":
		fmt.Print(`Usage: nexssops rollback [--project <folder>]

Choose an installed inactive retained code release, confirm the selection, and verify its configured HTTP endpoint.
This does not restore a database or application data.
`)
	case "env:update":
		fmt.Print(`Usage: nexssops env update [--project <folder>]

Apply configured settings to the external runtime environment file and restart
the existing systemd runtime after confirmation and verify health. Does not
build or switch code; static build settings require a new release.
`)
	case "env:review":
		fmt.Print(`Usage: nexssops env review [--project <folder>]

Read the bounded external runtime environment over strict-host SSH and show
declared settings. Secret values and undeclared runtime values are hidden.
`)
	case "env:import":
		fmt.Print(`Usage: nexssops env import [--project <folder>]

Import declared values from the external runtime environment into local OPS
settings after preview and confirmation. Matching local values are replaced;
absent settings, other local settings, and the VPS file are unchanged.
`)
	case "env:undo":
		fmt.Print(`Usage: nexssops env undo [--project <folder>]

Restore the one-step previous runtime environment file after confirmation,
restart the existing systemd runtime, and verify health. Does not change code.
`)
	case "project":
		fmt.Print(`Usage: nexssops project [--project <folder>]

Open the guided setup, local development, deploy, backup, environment update/
undo, and code rollback menu when those actions apply to the manifest. If the
manifest declares ops.native_menu, launch that project-owned workflow instead.
`)
	case "target":
		fmt.Print(`Usage: nexssops target [<project-folder> | --project <folder>] [--choose-profile] [--edit-ssh]

Configure this project's private VPS target profile outside its repository.
Uses the current project selection by default; pass a project folder directly or with --project.
Selects an existing target profile or creates a new one. SSH alias or host/user/port
details are display-only, not a command. It inspects remote folders read-only when reachable,
derives safe path suggestions for the chosen SSH account, checks paths before saving, and asks for explicit
approval before creating any missing remote folder.
Use --choose-profile to open the profile chooser even with no saved profiles, and --edit-ssh to
jump directly to changing the selected profile's SSH target.
`)
	case "target:trust-host-key":
		fmt.Print(`Usage: nexssops target trust-host-key [--project <folder>]

Show scanned SHA-256 host-key fingerprints and save a key only after you type
the exact fingerprint you independently compared and explicitly accept it.
`)
	}
}
