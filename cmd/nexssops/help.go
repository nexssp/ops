package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"golang.org/x/term"
)

type helpCommand struct {
	usage       string
	description string
	color       string
}

type helpCommandGroup struct {
	title    string
	commands []helpCommand
}

type helpItem struct {
	label       string
	description string
}

type helpItemGroup struct {
	title string
	items []helpItem
}

func printHelp() {
	fmt.Print(renderHelp(helpColorEnabled(os.Stdout)))
}

func helpColorEnabled(output *os.File) bool {
	isTerminal := output != nil && term.IsTerminal(int(output.Fd()))
	_, noColor := os.LookupEnv("NO_COLOR")
	return shouldColorizeHelp(isTerminal, noColor, os.Getenv("TERM"), runtime.GOOS, windowsANSIAvailable(os.Getenv))
}

func shouldColorizeHelp(isTerminal, noColor bool, termType, platform string, windowsANSI bool) bool {
	if !isTerminal || noColor || strings.EqualFold(termType, "dumb") {
		return false
	}
	return platform != "windows" || windowsANSI
}

func windowsANSIAvailable(getenv func(string) string) bool {
	return getenv("WT_SESSION") != "" ||
		getenv("ANSICON") != "" ||
		strings.EqualFold(getenv("ConEmuANSI"), "ON") ||
		strings.EqualFold(getenv("TERM_PROGRAM"), "vscode")
}

func renderHelp(color bool) string {
	var output strings.Builder
	fmt.Fprintf(&output, "%s  Operations CLI\n\n", helpStyle("90", "nexssops", color))

	writeHelpHeading(&output, "USAGE", color)
	fmt.Fprintf(&output, "  %s %s [arguments]\n", helpStyle("90", "nexssops", color), helpStyle("36", "<command>", color))
	fmt.Fprintf(&output, "  %s %s\n\n", helpStyle("90", "nexssops", color), helpStyle("37", "help", color))

	groups := cliHelpCommandGroups()
	commandWidth := maxHelpCommandWidth(groups)
	writeHelpHeading(&output, "COMMANDS", color)
	output.WriteByte('\n')
	for _, group := range groups {
		writeHelpHeading(&output, group.title, color)
		writeHelpTableHeader(&output, commandWidth, "COMMAND", "DESCRIPTION", color)
		for _, command := range group.commands {
			writeAlignedHelpItem(&output, commandWidth, helpItem{label: command.usage, description: command.description}, command.color, color)
		}
		output.WriteByte('\n')
	}

	for _, group := range cliHelpOptionGroups() {
		writeHelpHeading(&output, group.title, color)
		labelWidth := maxHelpItemLabelWidth(group.items)
		writeHelpTableHeader(&output, labelWidth, "FLAG / VALUE", "MEANING", color)
		for _, item := range group.items {
			writeAlignedHelpItem(&output, labelWidth, item, "", color)
		}
		output.WriteByte('\n')
	}

	writeHelpHeading(&output, "EXAMPLES", color)
	for _, example := range []string{
		"nexssops setup",
		"nexssops target",
		"nexssops backend --scan . --out app/backend_server_gen.go --package app",
		"nexssops sdk api ./src/lib/_gen/api",
		"nexssops sdk --scan . --scan ../ai/agent/docker",
		"nexssops actions --enhanced .",
		"nexssops analyze -q --scan . --scan ../ai/agent/docker",
		"nexssops flow ./app.nflow '{\"name\":\"demo\"}'",
	} {
		fmt.Fprintf(&output, "  %s\n", example)
	}

	output.WriteByte('\n')
	writeHelpHeading(&output, "CONTRACT RULE", color)
	writeAlignedHelpItem(&output, len("Rule"), helpItem{label: "Rule", description: "A struct crossing a module boundary into a wire format must be declared in exactly one module; elsewhere use a type alias, for example: type Foo = otherpkg.Foo."}, "", color)
	return output.String()
}

func cliHelpCommandGroups() []helpCommandGroup {
	return []helpCommandGroup{
		{title: "PROJECT SETUP", commands: []helpCommand{
			{usage: "ui:init [--force]", description: "Scaffold SvelteKit 3 + Svelte 5 and generate its API client.", color: "36"},
			{usage: "vps:init", description: "Create or extend a project-specific VPS manifest.", color: "34"},
			{usage: "setup", description: "Collect project settings and validate readiness.", color: "32"},
			{usage: "settings", description: "Open project settings and readiness.", color: "96"},
			{usage: "status|check", description: "Show readiness checks without changing state.", color: "94"},
			{usage: "project", description: "Open the guided or native project menu.", color: "35"},
		}},
		{title: "DEVELOPMENT & RELEASES", commands: []helpCommand{
			{usage: "dev setup|start", description: "Prepare or start local development.", color: "33"},
			{usage: "build", description: "Build a private local release artifact.", color: "32"},
			{usage: "upload [<release>]", description: "Resume upload of a built artifact.", color: "36"},
			{usage: "activate <release>", description: "Activate a selected uploaded release.", color: "92"},
			{usage: "deploy", description: "For release-capable adapters, build, upload, then activate.", color: "32"},
			{usage: "rollback", description: "Roll back code only; application data is unchanged.", color: "31"},
		}},
		{title: "DATA & MAINTENANCE", commands: []helpCommand{
			{usage: "backup create|list|download", description: "Create, list, or download verified PostgreSQL snapshots.", color: "36"},
			{usage: "log [list|latest|show <log-id>|<log-id>]", description: "List or inspect recent sanitized failed-command diagnostics.", color: "93"},
			{usage: "env example|review|edit|import|apply|undo", description: "Generate a safe runtime .env example, optionally create a new .env, or manage project environment values.", color: "35"},
			{usage: "releases list|cleanup", description: "List immutable releases or preview cleanup candidates.", color: "34"},
			{usage: "cleanup --preview", description: "Preview cleanup candidates, then request confirmation.", color: "33"},
			{usage: "db init|update|provision", description: "Project-specific database operations; no shared DB hook yet.", color: "93"},
		}},
		{title: "TARGETS & PROVIDERS", commands: []helpCommand{
			{usage: "target", description: "Configure a private VPS target profile.", color: "96"},
			{usage: "target trust-host-key", description: "Verify and explicitly trust one SSH host key.", color: "94"},
			{usage: "providers list", description: "List the embedded OPS provider catalog or selected providers.", color: "36"},
			{usage: "providers info <category>/<id>", description: "Show provider fields from the embedded catalog.", color: "34"},
			{usage: "providers configure|disable", description: "Configure or disable project providers.", color: "33"},
		}},
		{title: "CODE GENERATION & ANALYSIS", commands: []helpCommand{
			{usage: "backend [flags] [root...]", description: "Generate a Flow/Kernel HTTP backend from action routes.", color: "35"},
			{usage: "sdk [flags] [root...]", description: "Generate TypeScript + Zod SDK from action contracts.", color: "36"},
			{usage: "sdk api [apiDir]", description: "Generate API modules and optional surface/contract manifest or facade.", color: "96"},
			{usage: "actions [--enhanced] [filter]", description: "List registered actions and HTTP routes.", color: "94"},
			{usage: "analyze [filter]", description: "Run static AST analysis and contract diagnostics.", color: "93"},
		}},
		{title: "FLOW & STUDIO", commands: []helpCommand{
			{usage: "flow <path.nflow> [payload] [flags]", description: "Run an NFlow file with an optional JSON payload.", color: "36"},
			{usage: "studio [file.nflow]", description: "Open a local Svelte Studio for a Flow file.", color: "35"},
			{usage: "ui:studio [--force]", description: "Emit the app-embedded Studio SPA route.", color: "96"},
			{usage: "help", description: "Show this command guide.", color: "37"},
			{usage: "version|--version", description: "Show the installed NexssOps version.", color: "90"},
		}},
	}
}

func cliHelpOptionGroups() []helpItemGroup {
	return []helpItemGroup{
		{title: "PROJECT SELECTION", items: []helpItem{
			{label: "--project <folder>", description: "Select a project folder; an explicit value always takes precedence."},
			{label: "Automatic", description: "Use nexss.ops.yml in the current folder first; otherwise use relative project_dir from nexss.ops.config.yml. Parent folders are not searched."},
		}},
		{title: "SCANNING & OUTPUT", items: []helpItem{
			{label: "--scan <dir>", description: "Add an AST source root; repeatable."},
			{label: "--scan=<dir>", description: "Equivalent single-token form; repeatable."},
			{label: "<dir> / <file.go>", description: "Positional scan root or a single Go-file root."},
			{label: "--quiet / -q", description: "Suppress output except diagnostics and errors."},
		}},
		{title: "BACKEND OPTIONS", items: []helpItem{
			{label: "--out <file.go>", description: "Set the generated backend output file."},
			{label: "--package <name>", description: "Set the generated Go package name."},
			{label: "--function <name>", description: "Set the generated selector function name."},
			{label: "--exclude-pipeline <name>", description: "Omit a pipeline from the generated backend; repeatable."},
			{label: "--exclude-action <name>", description: "Omit an action from the generated backend; repeatable."},
			{label: "--force", description: "Overwrite existing generated output files."},
		}},
		{title: "SDK OPTIONS", items: []helpItem{
			{label: "--force / -f", description: "Bypass regular diagnostics and overwrite write-once files; unsafe public TypeScript contracts are never force-generated."},
			{label: "--prune-generated", description: "Remove stale files only under _gen/stores/{entities,forms,streams,system}."},
			{label: "--exclude-pipeline <name>", description: "Omit an NFlow pipeline from SDK output; repeatable."},
			{label: "--contract-manifest <file>", description: "Supply explicit request/response wire types by action name."},
			{label: "--api-manifest <file>", description: "For sdk api, select public routes and supply complete API contracts."},
			{label: "--api-facade <file.ts>", description: "For sdk api, emit a stable single-file re-export facade."},
			{label: "--api-only", description: "Legacy full-SDK mode: limit DTOs to routed public actions."},
		}},
		{title: "SDK OUTPUT PATHS", items: []helpItem{
			{label: "sdk api [apiDir]", description: "Write only API client files here; default: ui/src/lib/_gen/api."},
			{label: "<uiLibDir>", description: "SDK output root; default: ui/src/lib."},
			{label: "<out.ts>", description: "Legacy form: use its containing directory as the output root."},
		}},
		{title: "GENERATED FILES", items: []helpItem{
			{label: "Always overwritten", description: "_gen/api/, _gen/stores/, and _gen/index.ts."},
			{label: "Write-once", description: "_gen/stores/runtime, api.ts, custom/, and stores/index.ts; edits are preserved on later runs."},
			{label: "sdk --force", description: "Overrides write-once preservation and rewrites those files."},
		}},
	}
}

func maxHelpCommandWidth(groups []helpCommandGroup) int {
	width := len("COMMAND")
	for _, group := range groups {
		for _, command := range group.commands {
			if len(command.usage) > width {
				width = len(command.usage)
			}
		}
	}
	return width
}

func maxHelpItemLabelWidth(items []helpItem) int {
	width := len("FLAG / VALUE")
	for _, item := range items {
		if len(item.label) > width {
			width = len(item.label)
		}
	}
	return width
}

func writeHelpHeading(output *strings.Builder, heading string, color bool) {
	fmt.Fprintf(output, "%s\n", helpStyle("1;37", heading, color))
}

func writeHelpTableHeader(output *strings.Builder, labelWidth int, label, description string, color bool) {
	fmt.Fprintf(output, "  %s%s  %s\n", helpStyle("1", label, color), strings.Repeat(" ", max(0, labelWidth-len(label))), helpStyle("1", description, color))
}

func writeAlignedHelpItem(output *strings.Builder, labelWidth int, item helpItem, labelColor string, color bool) {
	descriptionWidth := min(42, max(28, 80-labelWidth-4))
	wrapped := wrapHelpText(item.description, descriptionWidth)
	label := helpStyle(labelColor, item.label, color)
	indent := "  " + strings.Repeat(" ", labelWidth+2)
	fmt.Fprintf(output, "  %s%s  %s\n", label, strings.Repeat(" ", max(0, labelWidth-len(item.label))), wrapped[0])
	for _, line := range wrapped[1:] {
		fmt.Fprintf(output, "%s%s\n", indent, line)
	}
}

func wrapHelpText(text string, width int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{""}
	}
	lines := make([]string, 0, 2)
	line := words[0]
	for _, word := range words[1:] {
		if len(line)+1+len(word) > width {
			lines = append(lines, line)
			line = word
			continue
		}
		line += " " + word
	}
	return append(lines, line)
}

func helpStyle(code, value string, color bool) string {
	if !color || code == "" {
		return value
	}
	return "\x1b[" + code + "m" + value + "\x1b[0m"
}
