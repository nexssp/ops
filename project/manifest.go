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
	// ManifestFileName is the canonical project manifest used by nexssp setup and deploy.
	ManifestFileName = "_nexss.yml"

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

// Manifest contains the portion of _nexss.yml owned by the OPS setup contract.
// Other existing workspace sections, such as sdk and deploy, are intentionally
// left to their current consumers.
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
	Version     int              `yaml:"version" json:"version"`
	Adapter     string           `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Setup       SetupSpec        `yaml:"setup" json:"setup"`
	Development *DevelopmentSpec `yaml:"development,omitempty" json:"development,omitempty"`
	NativeMenu  *NativeMenuSpec  `yaml:"native_menu,omitempty" json:"native_menu,omitempty"`
	Deployment  *DeploymentSpec  `yaml:"deployment,omitempty" json:"deployment,omitempty"`
}

// NativeMenuSpec declares an existing project-owned interactive workflow.
// Commands run directly, without a shell, from the project directory.
type NativeMenuSpec struct {
	Run []string `yaml:"run" json:"run"`
}

// SetupSpec describes provider links and settings shown by the generic UX.
type SetupSpec struct {
	Providers []Provider `yaml:"providers" json:"providers"`
	Settings  []Setting  `yaml:"settings" json:"settings"`
}

// Provider is a documentation or account-setup link presented by the generic UX.
type Provider struct {
	ID   string `yaml:"id" json:"id"`
	Name string `yaml:"name" json:"name"`
	URL  string `yaml:"url" json:"url"`
}

// Setting describes one required or optional value collected during setup.
// Secret values must never be placed in the manifest; Secret only marks how the
// value should be collected and handed to the project adapter.
type Setting struct {
	ID           string            `yaml:"id" json:"id"`
	Label        string            `yaml:"label" json:"label"`
	Description  string            `yaml:"description,omitempty" json:"description,omitempty"`
	Type         SettingType       `yaml:"type" json:"type"`
	Required     bool              `yaml:"required" json:"required"`
	Default      string            `yaml:"default,omitempty" json:"default,omitempty"`
	RequiredWhen *SettingCondition `yaml:"required_when,omitempty" json:"required_when,omitempty"`
	Secret       bool              `yaml:"secret,omitempty" json:"secret,omitempty"`
	Provider     string            `yaml:"provider,omitempty" json:"provider,omitempty"`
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

// DiscoverContext loads the current folder without searching parent directories.
func DiscoverContext() (ProjectContext, error) {
	workingDir, err := os.Getwd()
	if err != nil {
		return ProjectContext{}, fmt.Errorf("get current directory: %w", err)
	}
	return LoadContext(workingDir)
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
	projectNode, hasProject := mappingValue(root, "project")
	opsNode, hasOPS := mappingValue(root, "ops")
	if !hasProject {
		return Manifest{}, fmt.Errorf("project section is required")
	}
	if !hasOPS {
		return Manifest{}, fmt.Errorf("ops section is required")
	}

	var manifest Manifest
	if err := projectNode.Decode(&manifest.Project); err != nil {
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
	return manifest, nil
}

func mappingValue(node *yaml.Node, key string) (*yaml.Node, bool) {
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

// Validate checks the versioned OPS section without rejecting unrelated
// sections in the existing workspace manifest.
func Validate(manifest Manifest) error {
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
		if !validSettingType(setting.Type) {
			return fmt.Errorf("setting %q has unsupported type %q", setting.ID, setting.Type)
		}
		if setting.Provider != "" {
			if _, exists := providerIDs[setting.Provider]; !exists {
				return fmt.Errorf("setting %q references unknown provider %q", setting.ID, setting.Provider)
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
	if setting.Required && strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", setting.Label)
	}
	if strings.TrimSpace(value) == "" {
		return nil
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
