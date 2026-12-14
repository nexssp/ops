package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/nexssp/ops/project"
)

const maxVPSScaffoldManifestSize = 1 << 20

type vpsScaffoldState struct {
	path         string
	document     *yaml.Node
	root         *yaml.Node
	projectNode  *yaml.Node
	opsNode      *yaml.Node
	deployNode   *yaml.Node
	artifactNode *yaml.Node
	runtimeNode  *yaml.Node
	healthNode   *yaml.Node
	manifest     project.Manifest
	existed      bool
	original     []byte
	originalInfo os.FileInfo
	changed      bool
}

func handleVPSScaffold(args []string) error {
	for _, argument := range args {
		if argument == "--help" || argument == "-h" {
			fmt.Print("Usage: nexssops vps:init\nAdd missing project-specific VPS settings to nexss.ops.yml, or create it if absent. This writes configuration only; it does not provision or deploy a VPS.\n")
			return nil
		}
	}
	if len(args) != 0 {
		return fmt.Errorf("usage: nexssops vps:init")
	}

	projectDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get project directory: %w", err)
	}
	err = runVPSScaffold(projectDir, project.NewTerminalUI(os.Stdin, os.Stdout))
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func runVPSScaffold(projectDir string, ui project.SetupUI) error {
	if !ui.Interactive() {
		return fmt.Errorf("vps:init requires an interactive terminal")
	}
	absoluteDir, err := filepath.Abs(projectDir)
	if err != nil {
		return fmt.Errorf("resolve project directory")
	}
	info, err := os.Stat(absoluteDir)
	if err != nil {
		return fmt.Errorf("inspect project directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("project path %q is not a directory", absoluteDir)
	}

	state, err := loadVPSScaffoldState(absoluteDir)
	if err != nil {
		return err
	}
	if strings.TrimSpace(state.manifest.OPS.Adapter) != "" && state.manifest.OPS.Adapter != "vps" {
		return fmt.Errorf("ops.adapter is %q; vps:init will not replace it", state.manifest.OPS.Adapter)
	}
	if state.manifest.OPS.NativeMenu != nil {
		return fmt.Errorf("ops.native_menu is configured and cannot be combined with the VPS adapter; no changes were made")
	}
	if state.manifest.OPS.Deployment != nil && strings.TrimSpace(state.manifest.OPS.Deployment.Driver) != "" && state.manifest.OPS.Deployment.Driver != "vps" {
		return fmt.Errorf("ops.deployment.driver is %q; vps:init will not replace it", state.manifest.OPS.Deployment.Driver)
	}

	if state.existed {
		ui.Info("Existing manifest found. The scaffold fills only missing or blank VPS fields; other settings, comments and YAML entries are preserved.")
	} else {
		ui.Info("This creates only nexss.ops.yml. It will not connect to, provision, or deploy a VPS, and it leaves _nexss.yml unchanged.")
	}
	if strings.TrimSpace(state.manifest.Project.Name) == "" {
		state.manifest.Project.Name = scaffoldServiceName(absoluteDir)
		if err := state.setString(state.projectNode, "name", state.manifest.Project.Name); err != nil {
			return err
		}
	}
	if state.manifest.OPS.Version == 0 {
		state.manifest.OPS.Version = project.ManifestVersion
		if err := state.setInt(state.opsNode, "version", state.manifest.OPS.Version); err != nil {
			return err
		}
	}
	if strings.TrimSpace(state.manifest.OPS.Adapter) == "" {
		state.manifest.OPS.Adapter = "vps"
		if err := state.setString(state.opsNode, "adapter", "vps"); err != nil {
			return err
		}
	}
	if state.manifest.OPS.Deployment == nil {
		state.manifest.OPS.Deployment = &project.DeploymentSpec{}
	}
	deployment := state.manifest.OPS.Deployment
	state.deployNode, err = state.ensureMapping(state.opsNode, "deployment")
	if err != nil {
		return err
	}
	state.artifactNode, err = state.ensureMapping(state.deployNode, "artifact")
	if err != nil {
		return err
	}
	state.runtimeNode, err = state.ensureMapping(state.deployNode, "runtime")
	if err != nil {
		return err
	}
	state.healthNode, err = state.ensureMapping(state.deployNode, "health")
	if err != nil {
		return err
	}

	if deployment.Version == 0 {
		deployment.Version = project.DeploymentSchemaVersion
		if err := state.setInt(state.deployNode, "version", deployment.Version); err != nil {
			return err
		}
	}
	if strings.TrimSpace(deployment.Driver) == "" {
		deployment.Driver = "vps"
		if err := state.setString(state.deployNode, "driver", "vps"); err != nil {
			return err
		}
	}
	if strings.TrimSpace(deployment.RootTemplate) == "" {
		deployment.RootTemplate = project.DefaultVPSRootTemplate
		if err := state.setString(state.deployNode, "root_template", deployment.RootTemplate); err != nil {
			return err
		}
	}
	if strings.TrimSpace(deployment.Profile) == "" {
		deployment.Profile, err = promptVPSScaffoldValue(ui, "Target profile name", "Lowercase identifier for this project's private target profile, such as staging or production.", true)
		if err != nil {
			return err
		}
		if err := state.setString(state.deployNode, "profile", deployment.Profile); err != nil {
			return err
		}
	}
	if strings.TrimSpace(deployment.Artifact.Path) == "" {
		deployment.Artifact.Path, err = promptVPSScaffoldValue(ui, "Release artifact directory", "Project-relative folder containing the files to package for each release.", true)
		if err != nil {
			return err
		}
		if err := state.setString(state.artifactNode, "path", deployment.Artifact.Path); err != nil {
			return err
		}
	}
	_, _, hasBuild, err := yamlMapValue(state.deployNode, "build")
	if err != nil {
		return err
	}
	if !hasBuild {
		buildText, promptErr := promptVPSScaffoldValue(ui, "Build steps", "Optional JSON array of command objects, for example [{\"run\":[\"bun\",\"run\",\"build\"]}]. Leave blank if the artifact is already prepared. Commands run as argv, not through a shell.", false)
		if promptErr != nil {
			return promptErr
		}
		if buildText != "" {
			var build []project.CommandSpec
			if err := json.Unmarshal([]byte(buildText), &build); err != nil {
				return fmt.Errorf("build steps must be a JSON array of command objects: %w", err)
			}
			deployment.Build = build
			if err := state.setBuild(build); err != nil {
				return err
			}
		}
	}
	if strings.TrimSpace(deployment.Runtime.Kind) == "" {
		runtimeChoice, choiceErr := selectVPSScaffoldOption(ui, "Choose this project's release runtime", []string{
			"systemd — activate code and restart an existing service",
			"static — serve a project directory through an existing web server",
		})
		if choiceErr != nil {
			return choiceErr
		}
		deployment.Runtime.Kind = "systemd"
		if runtimeChoice == 2 {
			deployment.Runtime.Kind = "static"
		}
		if err := state.setString(state.runtimeNode, "kind", deployment.Runtime.Kind); err != nil {
			return err
		}
	}
	if deployment.Runtime.Kind == "static" && strings.TrimSpace(deployment.Runtime.PublicDirectory) == "" {
		deployment.Runtime.PublicDirectory, err = promptVPSScaffoldValue(ui, "Public directory", "Project-relative directory inside each release that the existing web server should serve.", true)
		if err != nil {
			return err
		}
		if err := state.setString(state.runtimeNode, "public_directory", deployment.Runtime.PublicDirectory); err != nil {
			return err
		}
	}
	if strings.TrimSpace(deployment.Health.Kind) == "" {
		healthChoice, choiceErr := selectVPSScaffoldOption(ui, "Choose the health check this project actually supports", []string{
			"liveness — confirms the process responds",
			"readiness — confirms the service can handle requests",
		})
		if choiceErr != nil {
			return choiceErr
		}
		deployment.Health.Kind = "liveness"
		if healthChoice == 2 {
			deployment.Health.Kind = "readiness"
		}
		if err := state.setString(state.healthNode, "kind", deployment.Health.Kind); err != nil {
			return err
		}
	}
	if strings.TrimSpace(deployment.Health.Path) == "" {
		deployment.Health.Path, err = promptVPSScaffoldValue(ui, "Health endpoint path", "Absolute HTTP path implemented by this project, for example /health/ready.", true)
		if err != nil {
			return err
		}
		if err := state.setString(state.healthNode, "path", deployment.Health.Path); err != nil {
			return err
		}
	}
	if deployment.Health.TimeoutSeconds == 0 {
		timeoutText, promptErr := promptVPSScaffoldValue(ui, "Health-check timeout in seconds", "Choose a timeout between 1 and 300 seconds for this project's endpoint.", true)
		if promptErr != nil {
			return promptErr
		}
		timeout, parseErr := strconv.Atoi(timeoutText)
		if parseErr != nil {
			return fmt.Errorf("health-check timeout must be an integer")
		}
		deployment.Health.TimeoutSeconds = timeout
		if err := state.setInt(state.healthNode, "timeout_seconds", timeout); err != nil {
			return err
		}
	}

	if err := project.Validate(state.manifest); err != nil {
		return fmt.Errorf("VPS scaffold values do not form a valid manifest: %w", err)
	}
	if !state.changed {
		ui.Info("This project already has a complete VPS deployment configuration; no file changes were made.")
		return nil
	}
	ui.Info(fmt.Sprintf("VPS manifest summary: profile %q, artifact %q, runtime %q, health check %s.", deployment.Profile, deployment.Artifact.Path, deployment.Runtime.Kind, deployment.Health.Path))
	confirmed, err := ui.Confirm("Merge these VPS settings into nexss.ops.yml? Existing non-blank values will not be replaced, and no VPS connection or deployment will occur.")
	if err != nil {
		return err
	}
	if !confirmed {
		return nil
	}
	data, err := yaml.Marshal(state.document)
	if err != nil {
		return fmt.Errorf("encode VPS manifest: %w", err)
	}
	if len(data) > maxVPSScaffoldManifestSize {
		return fmt.Errorf("merged %s would exceed the %d-byte size limit", project.ManifestFileName, maxVPSScaffoldManifestSize)
	}
	if err := writeVPSScaffoldManifest(state, data); err != nil {
		return err
	}
	if state.existed {
		ui.Success("Updated " + state.path)
	} else {
		ui.Success("Created " + state.path)
	}
	ui.Info("Next: review the manifest, then run nexssops target to enter private SSH/service details outside the repository.")
	return nil
}

func loadVPSScaffoldState(projectDir string) (*vpsScaffoldState, error) {
	path := filepath.Join(projectDir, project.ManifestFileName)
	state := &vpsScaffoldState{
		path:     path,
		document: &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}},
	}
	state.root = state.document.Content[0]
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		state.existed = false
	} else if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", project.ManifestFileName, err)
	} else {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s must be a regular, non-symlink file", project.ManifestFileName)
		}
		if info.Size() > maxVPSScaffoldManifestSize {
			return nil, fmt.Errorf("%s exceeds the %d-byte size limit", project.ManifestFileName, maxVPSScaffoldManifestSize)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", project.ManifestFileName, err)
		}
		state.document = &yaml.Node{}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(state.document); err != nil {
			return nil, fmt.Errorf("parse %s: %w", project.ManifestFileName, err)
		}
		var extra yaml.Node
		if err := decoder.Decode(&extra); err != io.EOF {
			if err == nil {
				return nil, fmt.Errorf("%s contains multiple YAML documents", project.ManifestFileName)
			}
			return nil, fmt.Errorf("parse trailing data in %s: %w", project.ManifestFileName, err)
		}
		if len(state.document.Content) != 1 || state.document.Content[0].Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s root must be a YAML mapping", project.ManifestFileName)
		}
		state.root = state.document.Content[0]
		if err := validateVPSScaffoldYAML(state.root); err != nil {
			return nil, fmt.Errorf("inspect %s: %w", project.ManifestFileName, err)
		}
		if err := state.root.Decode(&state.manifest); err != nil {
			return nil, fmt.Errorf("decode known fields in %s: %w", project.ManifestFileName, err)
		}
		state.existed = true
		state.original = data
		state.originalInfo = info
	}

	var errEnsure error
	state.projectNode, errEnsure = state.ensureMapping(state.root, "project")
	if errEnsure != nil {
		return nil, errEnsure
	}
	state.opsNode, errEnsure = state.ensureMapping(state.root, "ops")
	if errEnsure != nil {
		return nil, errEnsure
	}
	if err := state.root.Decode(&state.manifest); err != nil {
		return nil, fmt.Errorf("decode known manifest fields: %w", err)
	}
	return state, nil
}

func validateVPSScaffoldYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.MappingNode:
		if len(node.Content)%2 != 0 {
			return fmt.Errorf("mapping has an unmatched key")
		}
		seen := make(map[string]struct{}, len(node.Content)/2)
		for index := 0; index < len(node.Content); index += 2 {
			key := node.Content[index]
			if key.Kind == yaml.ScalarNode && key.Tag == "!!str" {
				if _, exists := seen[key.Value]; exists {
					return fmt.Errorf("duplicate YAML key %q", key.Value)
				}
				seen[key.Value] = struct{}{}
			}
			if err := validateVPSScaffoldYAML(key); err != nil {
				return err
			}
			if err := validateVPSScaffoldYAML(node.Content[index+1]); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if err := validateVPSScaffoldYAML(child); err != nil {
				return err
			}
		}
	case yaml.AliasNode:
		// Alias targets are visited at their anchor; avoid revisiting cyclic graphs.
	}
	return nil
}

func (state *vpsScaffoldState) ensureMapping(parent *yaml.Node, key string) (*yaml.Node, error) {
	value, index, exists, err := yamlMapValue(parent, key)
	if err != nil {
		return nil, err
	}
	if exists {
		if value.Kind == yaml.MappingNode {
			return value, nil
		}
		if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
			mapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			copyYAMLComments(mapping, value)
			parent.Content[index+1] = mapping
			state.changed = true
			return mapping, nil
		}
		return nil, fmt.Errorf("cannot add VPS settings: %s is not a mapping", key)
	}
	mapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapValue(parent, key, mapping)
	state.changed = true
	return mapping, nil
}

func yamlMapValue(parent *yaml.Node, key string) (*yaml.Node, int, bool, error) {
	if parent == nil || parent.Kind != yaml.MappingNode {
		return nil, -1, false, fmt.Errorf("expected a YAML mapping while reading %q", key)
	}
	var value *yaml.Node
	valueIndex := -1
	for index := 0; index+1 < len(parent.Content); index += 2 {
		keyNode := parent.Content[index]
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" || keyNode.Value != key {
			continue
		}
		if value != nil {
			return nil, -1, false, fmt.Errorf("duplicate YAML key %q", key)
		}
		value = parent.Content[index+1]
		valueIndex = index + 1
	}
	return value, valueIndex, value != nil, nil
}

func (state *vpsScaffoldState) setString(parent *yaml.Node, key, value string) error {
	existing, index, found, err := yamlMapValue(parent, key)
	if err != nil {
		return err
	}
	if found {
		if !isMissingYAMLString(existing) {
			return nil
		}
		replacement := newYAMLString(value)
		copyYAMLComments(replacement, existing)
		parent.Content[index] = replacement
		state.changed = true
		return nil
	}
	appendYAMLMapValue(parent, key, newYAMLString(value))
	state.changed = true
	return nil
}

func (state *vpsScaffoldState) setInt(parent *yaml.Node, key string, value int) error {
	existing, index, found, err := yamlMapValue(parent, key)
	if err != nil {
		return err
	}
	if found {
		if !isMissingYAMLInt(existing) {
			return nil
		}
		replacement := newYAMLInt(value)
		copyYAMLComments(replacement, existing)
		parent.Content[index] = replacement
		state.changed = true
		return nil
	}
	appendYAMLMapValue(parent, key, newYAMLInt(value))
	state.changed = true
	return nil
}

func (state *vpsScaffoldState) setBuild(build []project.CommandSpec) error {
	if len(build) == 0 {
		return nil
	}
	value, err := yamlNodeFor(build)
	if err != nil {
		return fmt.Errorf("encode build steps: %w", err)
	}
	appendYAMLMapValue(state.deployNode, "build", value)
	state.changed = true
	return nil
}

func yamlNodeFor(value any) (*yaml.Node, error) {
	data, err := yaml.Marshal(value)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("expected one YAML value")
	}
	return document.Content[0], nil
}

func appendYAMLMapValue(parent *yaml.Node, key string, value *yaml.Node) {
	parent.Content = append(parent.Content,
		newYAMLString(key),
		value,
	)
}

func newYAMLString(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func newYAMLInt(value int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(value)}
}

func copyYAMLComments(destination, source *yaml.Node) {
	destination.HeadComment = source.HeadComment
	destination.LineComment = source.LineComment
	destination.FootComment = source.FootComment
}

func isMissingYAMLString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && (node.Tag == "!!null" || node.Tag == "!!str" && strings.TrimSpace(node.Value) == "")
}

func isMissingYAMLInt(node *yaml.Node) bool {
	if node.Kind != yaml.ScalarNode {
		return false
	}
	if node.Tag == "!!null" {
		return true
	}
	if node.Tag != "!!int" {
		return false
	}
	value, err := strconv.ParseInt(node.Value, 0, 64)
	return err == nil && value == 0
}

func promptVPSScaffoldValue(ui project.SetupUI, label, description string, required bool) (string, error) {
	value, err := ui.Prompt(project.Setting{
		ID:          "vps_scaffold_" + strings.ToLower(strings.ReplaceAll(label, " ", "_")),
		Label:       label,
		Description: description,
		Type:        project.SettingString,
		Required:    required,
	})
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if required && value == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	return value, nil
}

func selectVPSScaffoldOption(ui project.SetupUI, title string, options []string) (int, error) {
	choice, err := ui.Select(title, options)
	if err != nil {
		return 0, err
	}
	if choice == 0 {
		return 0, io.EOF
	}
	if choice < 1 || choice > len(options) {
		return 0, fmt.Errorf("%s returned an invalid selection", title)
	}
	return choice, nil
}

func writeVPSScaffoldManifest(state *vpsScaffoldState, data []byte) error {
	if !state.existed {
		file, err := os.OpenFile(state.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%s appeared while scaffolding; it was not overwritten", filepath.Base(state.path))
			}
			return fmt.Errorf("create %s: %w", filepath.Base(state.path), err)
		}
		if err := writeAndCloseVPSScaffoldFile(file, data); err != nil {
			_ = os.Remove(state.path)
			return fmt.Errorf("write %s: %w", filepath.Base(state.path), err)
		}
		return nil
	}

	if err := verifyVPSScaffoldSource(state); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(state.path), ".nexss.ops.yml-*.tmp")
	if err != nil {
		return fmt.Errorf("stage %s update: %w", filepath.Base(state.path), err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write staged %s: %w", filepath.Base(state.path), err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync staged %s: %w", filepath.Base(state.path), err)
	}
	if err := temporary.Chmod(state.originalInfo.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("preserve %s permissions: %w", filepath.Base(state.path), err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync staged %s permissions: %w", filepath.Base(state.path), err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close staged %s: %w", filepath.Base(state.path), err)
	}
	if err := verifyVPSScaffoldSource(state); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, state.path); err != nil {
		return fmt.Errorf("install merged %s: %w", filepath.Base(state.path), err)
	}
	return nil
}

func writeAndCloseVPSScaffoldFile(file *os.File, data []byte) error {
	written, err := file.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func verifyVPSScaffoldSource(state *vpsScaffoldState) error {
	info, err := os.Lstat(state.path)
	if err != nil {
		return fmt.Errorf("recheck %s before update: %w", filepath.Base(state.path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !os.SameFile(state.originalInfo, info) {
		return fmt.Errorf("%s changed while scaffolding; no update was installed", filepath.Base(state.path))
	}
	current, err := os.ReadFile(state.path)
	if err != nil {
		return fmt.Errorf("recheck %s before update: %w", filepath.Base(state.path), err)
	}
	if !bytes.Equal(current, state.original) {
		return fmt.Errorf("%s contents changed while scaffolding; no update was installed", filepath.Base(state.path))
	}
	return nil
}
