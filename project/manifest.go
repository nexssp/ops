package project

import (
	"bytes"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// ManifestFileName is the canonical project manifest used by nexssops setup and deploy.
	ManifestFileName = "nexss.ops.yml"
	// ProjectSelectorFileName optionally selects a project from a workspace directory.
	ProjectSelectorFileName = "nexss.ops.config.yml"

	// ManifestVersion is the current version of the OPS project-setup contract.
	ManifestVersion = 1

	maxManifestSize = 1 << 20
	maxProviders    = 64
	maxSettings     = 256
)

// SettingType controls validation performed by the shared setup experience.
type SettingType string

const (
	SettingString  SettingType = "string"
	SettingURL     SettingType = "url"
	SettingEmail   SettingType = "email"
	SettingInteger SettingType = "integer"
	SettingBoolean SettingType = "boolean"
)

// Manifest is the complete OPS project manifest. Nexss Programmer configuration
// remains in its separate _nexss.yml file.
type Manifest struct {
	Project ProjectMetadata `yaml:"project" json:"project"`
	OPS     OPSMetadata     `yaml:"ops" json:"ops"`
}

// ProjectMetadata identifies the project to the shared setup and adapter APIs.
type ProjectMetadata struct {
	Name            string `yaml:"name" json:"name"`
	SecretNamespace string `yaml:"secret_namespace,omitempty" json:"secret_namespace,omitempty"`
}

// OPSMetadata opts a workspace into the versioned setup and adapter contract.
type OPSMetadata struct {
	Version     int                     `yaml:"version" json:"version"`
	Adapter     string                  `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Setup       SetupSpec               `yaml:"setup" json:"setup"`
	Development *DevelopmentSpec        `yaml:"development,omitempty" json:"development,omitempty"`
	NativeMenu  *NativeMenuSpec         `yaml:"native_menu,omitempty" json:"native_menu,omitempty"`
	MenuActions *ProjectMenuActionsSpec `yaml:"menu_actions,omitempty" json:"menu_actions,omitempty"`
	Deployment  *DeploymentSpec         `yaml:"deployment,omitempty" json:"deployment,omitempty"`
}

// NativeMenuSpec declares an existing project-owned interactive workflow.
// Commands run directly, without a shell, from the project directory.
type NativeMenuSpec struct {
	Run []string `yaml:"run" json:"run"`
}

// SetupSpec describes provider links and settings shown by the generic UX.
type SetupSpec struct {
	Providers    []Provider          `yaml:"-" json:"providers,omitempty"`
	Catalog      ProviderCatalogSpec `yaml:"catalog,omitempty" json:"catalog,omitempty"`
	Defaults     map[string]string   `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Settings     []Setting           `yaml:"settings" json:"settings"`
	catalogOrder []string
}

// ProviderCatalogSpec selects OPS-owned reusable definitions by extensible category.
type ProviderCatalogSpec map[string][]ProviderCatalogSelection

// ProviderCatalogSelection selects one provider and optionally prefixes all of
// its generated setting IDs and default environment names.
type ProviderCatalogSelection struct {
	Provider string `yaml:"provider" json:"provider"`
	Prefix   string `yaml:"prefix,omitempty" json:"prefix,omitempty"`
}

// Provider is a typed provider instance presented by the generic setup UX. A
// type may appear more than once with distinct IDs, for example multiple
// OpenAI-compatible endpoints. Provider behavior remains project-owned.
type Provider struct {
	ID       string `yaml:"id" json:"id"`
	Name     string `yaml:"name" json:"name"`
	Purpose  string `yaml:"purpose" json:"purpose"`
	URL      string `yaml:"url" json:"url"`
	Category string `yaml:"category,omitempty" json:"category,omitempty"`
	Type     string `yaml:"type,omitempty" json:"type,omitempty"`
}

// Setting describes one required or optional value collected during setup.
// Label may be omitted and is then inferred from ID. Secret values must never
// be placed in the manifest; Secret only marks how the value should be collected.
// DefaultTemplate supports the VPS {remote_base_path} placeholder for target-specific paths.
type Setting struct {
	ID              string            `yaml:"id" json:"id"`
	Label           string            `yaml:"label,omitempty" json:"label,omitempty"`
	Description     string            `yaml:"description,omitempty" json:"description,omitempty"`
	Example         string            `yaml:"example,omitempty" json:"example,omitempty"`
	Format          string            `yaml:"format,omitempty" json:"format,omitempty"`
	Pattern         string            `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	Type            SettingType       `yaml:"type" json:"type"`
	Required        bool              `yaml:"required" json:"required"`
	Default         string            `yaml:"default,omitempty" json:"default,omitempty"`
	DefaultTemplate string            `yaml:"default_template,omitempty" json:"default_template,omitempty"`
	Enum            []string          `yaml:"enum,omitempty" json:"enum,omitempty"`
	RequiredWhen    *SettingCondition `yaml:"required_when,omitempty" json:"required_when,omitempty"`
	Secret          bool              `yaml:"secret,omitempty" json:"secret,omitempty"`
	Provider        string            `yaml:"provider,omitempty" json:"provider,omitempty"`
	Generate        *SettingGenerator `yaml:"generate,omitempty" json:"generate,omitempty"`
}

// SettingGenerator opts a secret string setting into on-demand random generation.
// Bytes counts source entropy bytes; hex encoding produces twice that many characters.
type SettingGenerator struct {
	Encoding string `yaml:"encoding" json:"encoding"`
	Bytes    int    `yaml:"bytes" json:"bytes"`
}

// SettingCondition makes an otherwise optional setting required when a
// non-secret boolean setup setting has the declared value.
type SettingCondition struct {
	Setting string `yaml:"setting" json:"setting"`
	Equals  string `yaml:"equals" json:"equals"`
}

var (
	manifestIDPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
	adapterIDPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Load reads and validates the canonical manifest in projectDir. It does not
// walk parent directories, so --project always has an unambiguous meaning.
func Load(projectDir string) (Manifest, error) {
	project, err := LoadContext(projectDir)
	if err != nil {
		return Manifest{}, err
	}
	return project.Manifest, nil
}

// LoadContext resolves projectDir to an absolute path and loads its manifest.
func LoadContext(projectDir string) (ProjectContext, error) {
	if strings.TrimSpace(projectDir) == "" {
		return ProjectContext{}, fmt.Errorf("project directory is empty")
	}

	absoluteDir, err := filepath.Abs(projectDir)
	if err != nil {
		return ProjectContext{}, fmt.Errorf("resolve project directory %q: %w", projectDir, err)
	}
	info, err := os.Stat(absoluteDir)
	if err != nil {
		return ProjectContext{}, fmt.Errorf("inspect project directory %q: %w", absoluteDir, err)
	}
	if !info.IsDir() {
		return ProjectContext{}, fmt.Errorf("project path %q is not a directory", absoluteDir)
	}

	manifestPath := filepath.Join(absoluteDir, ManifestFileName)
	file, err := os.Open(manifestPath)
	if err != nil {
		return ProjectContext{}, fmt.Errorf("open project manifest %q: %w", manifestPath, err)
	}
	defer file.Close()

	info, err = file.Stat()
	if err != nil {
		return ProjectContext{}, fmt.Errorf("inspect project manifest %q: %w", manifestPath, err)
	}
	if info.Size() > maxManifestSize {
		return ProjectContext{}, fmt.Errorf("project manifest %q exceeds the %d-byte size limit", manifestPath, maxManifestSize)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxManifestSize+1))
	if err != nil {
		return ProjectContext{}, fmt.Errorf("read project manifest %q: %w", manifestPath, err)
	}
	if len(data) > maxManifestSize {
		return ProjectContext{}, fmt.Errorf("project manifest %q exceeds the %d-byte size limit", manifestPath, maxManifestSize)
	}

	manifest, err := decodeManifest(data)
	if err != nil {
		return ProjectContext{}, fmt.Errorf("parse project manifest %q: %w", manifestPath, err)
	}
	if err := Validate(manifest); err != nil {
		return ProjectContext{}, fmt.Errorf("validate project manifest %q: %w", manifestPath, err)
	}
	return ProjectContext{Dir: absoluteDir, Manifest: manifest}, nil
}

// Discover loads the project manifest from the current working directory only.
func Discover() (Manifest, error) {
	project, err := DiscoverContext()
	if err != nil {
		return Manifest{}, err
	}
	return project.Manifest, nil
}

// DiscoverContext loads a project from the current folder or its optional selector.
// It never searches parent directories. A project manifest in the current folder
// takes precedence over a selector beside it.
func DiscoverContext() (ProjectContext, error) {
	workingDir, err := os.Getwd()
	if err != nil {
		return ProjectContext{}, fmt.Errorf("get current directory: %w", err)
	}
	manifestPath := filepath.Join(workingDir, ManifestFileName)
	if _, err := os.Lstat(manifestPath); err == nil {
		return LoadContext(workingDir)
	} else if !os.IsNotExist(err) {
		return ProjectContext{}, fmt.Errorf("inspect project manifest %q: %w", manifestPath, err)
	}
	selectorPath := filepath.Join(workingDir, ProjectSelectorFileName)
	if _, err := os.Lstat(selectorPath); err == nil {
		return loadSelectedProject(workingDir, selectorPath)
	} else if !os.IsNotExist(err) {
		return ProjectContext{}, fmt.Errorf("inspect project selector %q: %w", selectorPath, err)
	}
	return LoadContext(workingDir)
}

func loadSelectedProject(workspaceDir, selectorPath string) (ProjectContext, error) {
	file, err := os.Open(selectorPath)
	if err != nil {
		return ProjectContext{}, fmt.Errorf("open project selector %q: %w", selectorPath, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return ProjectContext{}, fmt.Errorf("inspect project selector %q: %w", selectorPath, err)
	}
	if !info.Mode().IsRegular() {
		return ProjectContext{}, fmt.Errorf("project selector %q must be a regular file", selectorPath)
	}
	if info.Size() > maxManifestSize {
		return ProjectContext{}, fmt.Errorf("project selector %q exceeds the %d-byte size limit", selectorPath, maxManifestSize)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxManifestSize+1))
	if err != nil {
		return ProjectContext{}, fmt.Errorf("read project selector %q: %w", selectorPath, err)
	}
	if len(data) > maxManifestSize {
		return ProjectContext{}, fmt.Errorf("project selector %q exceeds the %d-byte size limit", selectorPath, maxManifestSize)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var selector struct {
		ProjectDir string `yaml:"project_dir"`
	}
	if err := decoder.Decode(&selector); err != nil {
		return ProjectContext{}, fmt.Errorf("parse project selector %q: %w", selectorPath, err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return ProjectContext{}, fmt.Errorf("project selector %q contains multiple YAML documents", selectorPath)
		}
		return ProjectContext{}, fmt.Errorf("parse project selector %q: %w", selectorPath, err)
	}
	if strings.TrimSpace(selector.ProjectDir) == "" || hasControlCharacters(selector.ProjectDir) {
		return ProjectContext{}, fmt.Errorf("project selector %q requires a non-empty project_dir without control characters", selectorPath)
	}
	projectDir := selector.ProjectDir
	if !filepath.IsAbs(projectDir) {
		projectDir = filepath.Join(workspaceDir, projectDir)
	}
	selected, err := LoadContext(projectDir)
	if err != nil {
		return ProjectContext{}, fmt.Errorf("load selected project from %q: %w", projectDir, err)
	}
	return selected, nil
}

func decodeManifest(data []byte) (Manifest, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return Manifest{}, err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Manifest{}, fmt.Errorf("multiple YAML documents are not supported")
		}
		return Manifest{}, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return Manifest{}, fmt.Errorf("manifest root must be a mapping")
	}

	root := document.Content[0]
	seenTopLevel := make(map[string]struct{}, 2)
	for index := 0; index+1 < len(root.Content); index += 2 {
		key := root.Content[index]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return Manifest{}, fmt.Errorf("manifest top-level keys must be strings")
		}
		if _, exists := seenTopLevel[key.Value]; exists {
			return Manifest{}, fmt.Errorf("duplicate top-level manifest field %q", key.Value)
		}
		seenTopLevel[key.Value] = struct{}{}
		if key.Value != "project" && key.Value != "ops" {
			return Manifest{}, fmt.Errorf("unknown top-level manifest field %q; only project and ops are supported", key.Value)
		}
	}
	projectNode, hasProject := mappingValue(root, "project")
	opsNode, hasOPS := mappingValue(root, "ops")
	if !hasProject {
		return Manifest{}, fmt.Errorf("project section is required")
	}
	if !hasOPS {
		return Manifest{}, fmt.Errorf("ops section is required")
	}

	var manifest Manifest
	projectYAML, err := yaml.Marshal(projectNode)
	if err != nil {
		return Manifest{}, fmt.Errorf("encode project section: %w", err)
	}
	projectDecoder := yaml.NewDecoder(bytes.NewReader(projectYAML))
	projectDecoder.KnownFields(true)
	if err := projectDecoder.Decode(&manifest.Project); err != nil {
		return Manifest{}, fmt.Errorf("decode project section: %w", err)
	}
	opsYAML, err := yaml.Marshal(opsNode)
	if err != nil {
		return Manifest{}, fmt.Errorf("encode ops section: %w", err)
	}
	opsDecoder := yaml.NewDecoder(bytes.NewReader(opsYAML))
	opsDecoder.KnownFields(true)
	if err := opsDecoder.Decode(&manifest.OPS); err != nil {
		return Manifest{}, fmt.Errorf("decode ops section: %w", err)
	}
	if manifest.OPS.Deployment != nil {
		deploymentNode, hasDeployment := mappingValue(opsNode, "deployment")
		if environmentValuesNode, hasValues := mappingValue(deploymentNode, "environment_values"); hasDeployment && hasValues {
			manifest.OPS.Deployment.environmentValuesOrder = mappingKeys(environmentValuesNode)
		}
	}
	if setupNode, hasSetup := mappingValue(opsNode, "setup"); hasSetup {
		if catalogNode, hasCatalog := mappingValue(setupNode, "catalog"); hasCatalog {
			manifest.OPS.Setup.catalogOrder = mappingKeys(catalogNode)
		}
	}
	applyOmittedSettingDefaults(&manifest.OPS, opsNode)
	manifest, err = normalizeManifest(manifest)
	if err != nil {
		return Manifest{}, fmt.Errorf("normalize OPS manifest: %w", err)
	}
	return manifest, nil
}

func mappingValue(node *yaml.Node, key string) (*yaml.Node, bool) {
	node = yamlAliasTarget(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, false
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1], true
		}
	}
	return nil, false
}

func mappingKeys(node *yaml.Node) []string {
	node = yamlAliasTarget(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(node.Content)/2)
	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index]
		if key.Kind == yaml.ScalarNode && key.Tag == "!!str" {
			keys = append(keys, key.Value)
		}
	}
	return keys
}

func yamlAliasTarget(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

func applyOmittedSettingDefaults(ops *OPSMetadata, opsNode *yaml.Node) {
	if ops == nil {
		return
	}
	setupNode, hasSetup := mappingValue(opsNode, "setup")
	if !hasSetup {
		return
	}
	settingsNode, hasSettings := mappingValue(setupNode, "settings")
	if !hasSettings {
		return
	}
	settingsNode = yamlAliasTarget(settingsNode)
	if settingsNode == nil || settingsNode.Kind != yaml.SequenceNode {
		return
	}
	for index, settingNode := range settingsNode.Content {
		if index >= len(ops.Setup.Settings) {
			return
		}
		if _, hasType := mappingValue(settingNode, "type"); !hasType {
			ops.Setup.Settings[index].Type = SettingString
		}
		if _, hasRequired := mappingValue(settingNode, "required"); !hasRequired {
			ops.Setup.Settings[index].Required = true
		}
	}
}

func normalizeManifest(manifest Manifest) (Manifest, error) {
	manifest.OPS.Setup.catalogOrder = append([]string(nil), manifest.OPS.Setup.catalogOrder...)
	manifest.OPS.Setup.Settings = append([]Setting(nil), manifest.OPS.Setup.Settings...)
	for index := range manifest.OPS.Setup.Settings {
		setting := &manifest.OPS.Setup.Settings[index]
		if strings.TrimSpace(setting.Label) == "" {
			setting.Label = setting.ID
		}
	}
	if manifest.OPS.Deployment != nil {
		deployment := *manifest.OPS.Deployment
		deployment.Environment = append([]EnvironmentBinding(nil), deployment.Environment...)
		deployment.environmentValuesOrder = append([]string(nil), deployment.environmentValuesOrder...)
		for index := range deployment.Environment {
			binding := &deployment.Environment[index]
			if binding.Name == "" {
				binding.Name = binding.Setting
			}
			if binding.Setting == "" {
				binding.Setting = binding.Name
			}
		}
		deployment.BuildEnvironment = append([]BuildEnvironmentBinding(nil), deployment.BuildEnvironment...)
		for index := range deployment.BuildEnvironment {
			binding := &deployment.BuildEnvironment[index]
			if binding.Name == "" {
				binding.Name = binding.Setting
			}
			if binding.Setting == "" {
				binding.Setting = binding.Name
			}
		}
		manifest.OPS.Deployment = &deployment
	}
	normalized, err := normalizeBuiltinProviders(manifest)
	if err != nil {
		return Manifest{}, err
	}
	return normalizeEnvironmentFromSettings(normalized)
}

func normalizeEnvironmentFromSettings(manifest Manifest) (Manifest, error) {
	if manifest.OPS.Deployment == nil {
		return manifest, nil
	}
	deployment := *manifest.OPS.Deployment
	deployment.EnvironmentExclude = append([]string(nil), deployment.EnvironmentExclude...)
	if !deployment.EnvironmentFromSettings {
		if len(deployment.EnvironmentExclude) > 0 {
			return Manifest{}, fmt.Errorf("ops.deployment.environment_exclude requires environment_from_settings: true")
		}
		return manifest, nil
	}

	settings := make(map[string]struct{}, len(manifest.OPS.Setup.Settings))
	for _, setting := range manifest.OPS.Setup.Settings {
		settings[setting.ID] = struct{}{}
	}
	excluded := make(map[string]struct{}, len(deployment.EnvironmentExclude))
	for _, settingID := range deployment.EnvironmentExclude {
		if _, exists := settings[settingID]; !exists {
			return Manifest{}, fmt.Errorf("ops.deployment.environment_exclude references unknown setup setting %q", settingID)
		}
		if _, exists := excluded[settingID]; exists {
			return Manifest{}, fmt.Errorf("ops.deployment.environment_exclude contains duplicate setting %q", settingID)
		}
		excluded[settingID] = struct{}{}
	}

	bindings := make([]EnvironmentBinding, 0, len(deployment.Environment)+len(manifest.OPS.Setup.Settings))
	bindingSettings := make(map[string]struct{}, len(deployment.Environment)+len(manifest.OPS.Setup.Settings))
	for _, binding := range deployment.Environment {
		if isSetupOnlySecretSetting(manifest, binding.Setting) {
			return Manifest{}, fmt.Errorf("setup-only secret setting %q must not be bound to the runtime environment", binding.Setting)
		}
		if _, skip := excluded[binding.Setting]; skip {
			continue
		}
		bindings = append(bindings, binding)
		bindingSettings[binding.Setting] = struct{}{}
	}
	for _, setting := range manifest.OPS.Setup.Settings {
		if isSetupOnlySecretSetting(manifest, setting.ID) {
			continue
		}
		if _, skip := excluded[setting.ID]; skip {
			continue
		}
		if _, exists := bindingSettings[setting.ID]; exists {
			continue
		}
		bindings = append(bindings, EnvironmentBinding{Name: setting.ID, Setting: setting.ID})
		bindingSettings[setting.ID] = struct{}{}
	}
	deployment.Environment = bindings
	manifest.OPS.Deployment = &deployment
	return manifest, nil
}

// Validate checks the versioned OPS metadata and its cross-references. Manifest
// decoding accepts only the project and ops top-level sections.
func Validate(manifest Manifest) error {
	var err error
	manifest, err = normalizeManifest(manifest)
	if err != nil {
		return err
	}
	if strings.TrimSpace(manifest.Project.Name) == "" {
		return fmt.Errorf("project.name is required")
	}
	if hasControlCharacters(manifest.Project.Name) {
		return fmt.Errorf("project.name must not contain control characters")
	}
	if manifest.Project.SecretNamespace != "" && !manifestIDPattern.MatchString(manifest.Project.SecretNamespace) {
		return fmt.Errorf("project.secret_namespace must be a valid identifier")
	}
	if manifest.OPS.Version != ManifestVersion {
		return fmt.Errorf("ops.version must be %d, got %d", ManifestVersion, manifest.OPS.Version)
	}
	if manifest.OPS.NativeMenu == nil {
		if !adapterIDPattern.MatchString(manifest.OPS.Adapter) {
			return fmt.Errorf("ops.adapter is required and must be a lowercase identifier using letters, numbers, and hyphens")
		}
	} else if manifest.OPS.Adapter != "" {
		return fmt.Errorf("omit ops.adapter when ops.native_menu is configured; the native menu is a launcher, not an adapter")
	}
	if err := ValidateNativeMenu(manifest); err != nil {
		return err
	}
	if err := ValidateProjectMenuActions(manifest); err != nil {
		return err
	}
	if len(manifest.OPS.Setup.Providers) > maxProviders {
		return fmt.Errorf("ops.setup.providers exceeds the %d-item limit", maxProviders)
	}
	if len(manifest.OPS.Setup.Settings) > maxSettings {
		return fmt.Errorf("ops.setup.settings exceeds the %d-item limit", maxSettings)
	}

	allIDs := make(map[string]string, len(manifest.OPS.Setup.Providers)+len(manifest.OPS.Setup.Settings))
	providerIDs := make(map[string]struct{}, len(manifest.OPS.Setup.Providers))
	for i, provider := range manifest.OPS.Setup.Providers {
		if !manifestIDPattern.MatchString(provider.ID) {
			return fmt.Errorf("ops.setup.providers[%d].id is missing or invalid", i)
		}
		if previous, exists := allIDs[provider.ID]; exists {
			return fmt.Errorf("duplicate manifest id %q (%s and provider)", provider.ID, previous)
		}
		allIDs[provider.ID] = "provider"
		providerIDs[provider.ID] = struct{}{}
		if strings.TrimSpace(provider.Name) == "" {
			return fmt.Errorf("provider %q requires a name", provider.ID)
		}
		if len(provider.Name) > 200 || hasControlCharacters(provider.Name) {
			return fmt.Errorf("provider %q name must be at most 200 characters and contain no control characters", provider.ID)
		}
		if provider.Category != "" && !adapterIDPattern.MatchString(provider.Category) {
			return fmt.Errorf("provider %q category must be a lowercase identifier", provider.ID)
		}
		if provider.Type != "" && !adapterIDPattern.MatchString(provider.Type) {
			return fmt.Errorf("provider %q type must be a lowercase identifier", provider.ID)
		}
		if err := validateHTTPURL(provider.URL); err != nil {
			return fmt.Errorf("provider %q URL: %w", provider.ID, err)
		}
	}

	settingsByID := make(map[string]Setting, len(manifest.OPS.Setup.Settings))
	for i, setting := range manifest.OPS.Setup.Settings {
		if !manifestIDPattern.MatchString(setting.ID) {
			return fmt.Errorf("ops.setup.settings[%d].id is missing or invalid", i)
		}
		if previous, exists := allIDs[setting.ID]; exists {
			return fmt.Errorf("duplicate manifest id %q (%s and setting)", setting.ID, previous)
		}
		allIDs[setting.ID] = "setting"
		settingsByID[setting.ID] = setting
		if strings.TrimSpace(setting.Label) == "" {
			return fmt.Errorf("setting %q requires a label", setting.ID)
		}
		if len(setting.Label) > 200 || hasControlCharacters(setting.Label) {
			return fmt.Errorf("setting %q label must be at most 200 characters and contain no control characters", setting.ID)
		}
		if len(setting.Description) > 4096 || hasControlCharacters(setting.Description) {
			return fmt.Errorf("setting %q description must be at most 4096 characters and contain no control characters", setting.ID)
		}
		if len(setting.Example) > 4096 || hasControlCharacters(setting.Example) {
			return fmt.Errorf("setting %q example must be at most 4096 characters and contain no control characters", setting.ID)
		}
		if (setting.Format == "") != (setting.Pattern == "") {
			return fmt.Errorf("setting %q must declare both format and pattern, or neither", setting.ID)
		}
		if len(setting.Format) > 256 || hasControlCharacters(setting.Format) {
			return fmt.Errorf("setting %q format must be at most 256 characters and contain no control characters", setting.ID)
		}
		if len(setting.Pattern) > 1024 || hasControlCharacters(setting.Pattern) {
			return fmt.Errorf("setting %q pattern must be at most 1024 characters and contain no control characters", setting.ID)
		}
		if setting.Generate != nil {
			if !setting.Secret || setting.Type != SettingString {
				return fmt.Errorf("setting %q generate requires a secret string setting", setting.ID)
			}
			if setting.Generate.Encoding != "hex" {
				return fmt.Errorf("setting %q generate encoding must be hex", setting.ID)
			}
			if setting.Generate.Bytes < 16 || setting.Generate.Bytes > 1024 {
				return fmt.Errorf("setting %q generate bytes must be between 16 and 1024", setting.ID)
			}
		}
		if !validSettingType(setting.Type) {
			return fmt.Errorf("setting %q has unsupported type %q", setting.ID, setting.Type)
		}
		if setting.Pattern != "" {
			if setting.Type != SettingString {
				return fmt.Errorf("setting %q pattern is only supported for string settings", setting.ID)
			}
			if _, err := compileSettingPattern(setting.Pattern); err != nil {
				return fmt.Errorf("setting %q has an invalid format pattern: %w", setting.ID, err)
			}
		}
		if len(setting.Enum) > 0 && setting.Type != SettingString {
			return fmt.Errorf("setting %q enum is only supported for string settings", setting.ID)
		}
		if setting.Enum != nil {
			if len(setting.Enum) == 0 {
				return fmt.Errorf("setting %q enum must not be empty", setting.ID)
			}
			enumValues := make(map[string]struct{}, len(setting.Enum))
			for _, member := range setting.Enum {
				if strings.TrimSpace(member) == "" || hasControlCharacters(member) {
					return fmt.Errorf("setting %q enum members must be non-blank and contain no control characters", setting.ID)
				}
				if _, exists := enumValues[member]; exists {
					return fmt.Errorf("setting %q enum contains duplicate member", setting.ID)
				}
				enumValues[member] = struct{}{}
			}
		}
		if setting.Provider != "" {
			if _, exists := providerIDs[setting.Provider]; !exists {
				return fmt.Errorf("setting %q references unknown provider %q", setting.ID, setting.Provider)
			}
		}
		if setting.DefaultTemplate != "" {
			if setting.Default != "" {
				return fmt.Errorf("setting %q must declare either default or default_template, not both", setting.ID)
			}
			if setting.Secret || setting.Type != SettingString || setting.Enum != nil {
				return fmt.Errorf("setting %q default_template requires a non-secret string setting without enum values", setting.ID)
			}
			if manifest.OPS.Adapter != "vps" || manifest.OPS.Deployment == nil {
				return fmt.Errorf("setting %q default_template requires ops.adapter: vps and ops.deployment", setting.ID)
			}
			if _, err := resolveRemoteBasePathDefaultTemplate(setting.DefaultTemplate, "/ops-base"); err != nil {
				return fmt.Errorf("setting %q has an invalid default_template", setting.ID)
			}
		}
		if setting.Default != "" {
			if setting.Secret {
				return fmt.Errorf("setting %q must not declare a default because it is secret", setting.ID)
			}
			defaultSetting := setting
			defaultSetting.Required = false
			if err := ValidateValue(defaultSetting, setting.Default); err != nil {
				return fmt.Errorf("setting %q has an invalid default value", setting.ID)
			}
		}
	}
	for _, setting := range manifest.OPS.Setup.Settings {
		if setting.RequiredWhen == nil {
			continue
		}
		condition := setting.RequiredWhen
		controller, exists := settingsByID[condition.Setting]
		if !exists || condition.Setting == setting.ID {
			return fmt.Errorf("setting %q required_when must reference a different declared setting", setting.ID)
		}
		if controller.Secret || controller.Type != SettingBoolean {
			return fmt.Errorf("setting %q required_when must reference a non-secret boolean setting", setting.ID)
		}
		if err := ValidateValue(controller, condition.Equals); err != nil {
			return fmt.Errorf("setting %q required_when.equals must match its boolean setting", setting.ID)
		}
	}
	if err := ValidateDevelopment(manifest); err != nil {
		return err
	}
	if err := ValidateDeployment(manifest); err != nil {
		return err
	}
	return nil
}

// ValidateNativeMenu checks the optional argument-array entrypoint for an
// existing project-owned interactive operations menu.
func ValidateNativeMenu(manifest Manifest) error {
	nativeMenu := manifest.OPS.NativeMenu
	if nativeMenu == nil {
		return nil
	}
	if len(nativeMenu.Run) == 0 || len(nativeMenu.Run) > 64 {
		return fmt.Errorf("ops.native_menu.run must contain between 1 and 64 arguments")
	}
	if strings.TrimSpace(nativeMenu.Run[0]) == "" {
		return fmt.Errorf("ops.native_menu.run executable is required")
	}
	for index, argument := range nativeMenu.Run {
		if len(argument) > 4096 || hasControlCharacters(argument) {
			return fmt.Errorf("ops.native_menu.run[%d] must be at most 4096 characters and contain no control characters", index)
		}
	}
	return nil
}

// ValidateValue applies the generic type and required-field rules to one value.
// It never includes the value in an error message.
func ValidateValue(setting Setting, value string) error {
	if hasControlCharacters(value) {
		return fmt.Errorf("%s must be a single-line value without control characters", setting.Label)
	}
	if strings.TrimSpace(value) == "" {
		if setting.Required {
			return fmt.Errorf("%s is required", setting.Label)
		}
		return nil
	}
	if setting.Pattern != "" {
		pattern, err := compileSettingPattern(setting.Pattern)
		if err != nil {
			return fmt.Errorf("%s has an invalid format constraint: %w", setting.Label, err)
		}
		if !pattern.MatchString(value) {
			if setting.Format != "" {
				return fmt.Errorf("%s must use this format: %s", setting.Label, setting.Format)
			}
			return fmt.Errorf("%s does not match its configured format", setting.Label)
		}
	}
	if setting.Enum != nil {
		for _, member := range setting.Enum {
			if value == member {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of the declared values", setting.Label)
	}
	switch setting.Type {
	case SettingString:
		return nil
	case SettingURL:
		if err := validateHTTPURL(value); err != nil {
			return fmt.Errorf("%s must be an absolute http or https URL", setting.Label)
		}
		return nil
	case SettingEmail:
		address, err := mail.ParseAddress(value)
		if err != nil || address.Address != value {
			return fmt.Errorf("%s must be a valid email address", setting.Label)
		}
		return nil
	case SettingInteger:
		if _, err := strconv.Atoi(value); err != nil {
			return fmt.Errorf("%s must be an integer", setting.Label)
		}
		return nil
	case SettingBoolean:
		if !strings.EqualFold(value, "true") && !strings.EqualFold(value, "false") {
			return fmt.Errorf("%s must be true or false", setting.Label)
		}
		return nil
	default:
		return fmt.Errorf("setting %q has unsupported type %q", setting.ID, setting.Type)
	}
}

func compileSettingPattern(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile("^(?:" + pattern + ")$")
}

func validSettingType(settingType SettingType) bool {
	switch settingType {
	case SettingString, SettingURL, SettingEmail, SettingInteger, SettingBoolean:
		return true
	default:
		return false
	}
}

func validateHTTPURL(raw string) error {
	if hasControlCharacters(raw) {
		return fmt.Errorf("must not contain control characters")
	}
	parsed, err := url.ParseRequestURI(raw)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		return fmt.Errorf("must be an absolute http or https URL without embedded credentials")
	}
	return nil
}

func hasControlCharacters(value string) bool {
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return true
		}
	}
	return false
}
