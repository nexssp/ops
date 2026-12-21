package project

import (
	"bytes"
	_ "embed"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

//go:embed providers.yml
var providerCatalogYAML []byte

const (
	providerCatalogVersion = 1
)

type providerCatalogFile struct {
	Version   int                                  `yaml:"version"`
	Providers map[string]catalogProviderDefinition `yaml:"providers"`
}

type catalogProviderDefinition struct {
	Name     string                     `yaml:"name"`
	Purpose  string                     `yaml:"purpose"`
	DocsURL  string                     `yaml:"docs_url"`
	Category string                     `yaml:"category"`
	Type     string                     `yaml:"type"`
	Fields   []catalogSettingDefinition `yaml:"fields,omitempty"`
}

type catalogSettingDefinition struct {
	Name             string      `yaml:"name"`
	ConditionalNotes string      `yaml:"conditional_notes,omitempty"`
	Example          string      `yaml:"example,omitempty"`
	Type             SettingType `yaml:"type"`
	Required         bool        `yaml:"required,omitempty"`
	Default          string      `yaml:"default,omitempty"`
	Secret           bool        `yaml:"secret,omitempty"`
}

// ProviderCatalogEntry is an OPS-owned reusable provider definition returned by
// the catalog inspection API. It describes setup fields, not runtime support.
type ProviderCatalogEntry struct {
	ID       string
	Name     string
	Purpose  string
	DocsURL  string
	Category string
	Type     string
	Fields   []ProviderCatalogField
}

// ProviderCatalogField describes one standard environment setting owned by a
// provider definition. ConditionalNotes are guidance, not runtime integration.
type ProviderCatalogField struct {
	Name             string
	Type             SettingType
	Required         bool
	Default          string
	Secret           bool
	ConditionalNotes string
	Example          string
}

// UnmarshalYAML accepts a legacy scalar provider ID or a provider/prefix mapping.
func (selection *ProviderCatalogSelection) UnmarshalYAML(node *yaml.Node) error {
	if selection == nil {
		return fmt.Errorf("provider catalog selection is nil")
	}
	node = yamlAliasTarget(node)
	if node == nil {
		return fmt.Errorf("provider catalog selection must be a string or mapping")
	}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return fmt.Errorf("provider catalog selection must be a string or mapping")
		}
		selection.Provider = node.Value
		selection.Prefix = ""
		return nil
	case yaml.MappingNode:
		seen := make(map[string]struct{}, len(node.Content)/2)
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index]
			value := node.Content[index+1]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("provider catalog selection keys must be strings")
			}
			if _, exists := seen[key.Value]; exists {
				return fmt.Errorf("provider catalog selection repeats field %q", key.Value)
			}
			seen[key.Value] = struct{}{}
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("provider catalog selection field %q must be a string", key.Value)
			}
			switch key.Value {
			case "provider":
				selection.Provider = value.Value
			case "prefix":
				selection.Prefix = value.Value
			default:
				return fmt.Errorf("unknown provider catalog selection field %q", key.Value)
			}
		}
		if _, exists := seen["provider"]; !exists {
			return fmt.Errorf("provider catalog selection requires provider")
		}
		return nil
	default:
		return fmt.Errorf("provider catalog selection must be a string or mapping")
	}
}

// MarshalYAML preserves scalar shorthand when a selection has no prefix.
func (selection ProviderCatalogSelection) MarshalYAML() (any, error) {
	if selection.Prefix == "" {
		return selection.Provider, nil
	}
	return struct {
		Provider string `yaml:"provider"`
		Prefix   string `yaml:"prefix"`
	}{Provider: selection.Provider, Prefix: selection.Prefix}, nil
}

var (
	providerCatalogOnce sync.Once
	providerCatalog     map[string]catalogProviderDefinition
	providerCatalogErr  error
)

func builtinProviderCatalog() (map[string]catalogProviderDefinition, error) {
	providerCatalogOnce.Do(func() {
		providerCatalog, providerCatalogErr = decodeProviderCatalog(providerCatalogYAML)
	})
	return providerCatalog, providerCatalogErr
}

// ListProviderCatalog returns the embedded OPS provider definitions sorted by
// category and ID. It does not require a project manifest or network access.
func ListProviderCatalog() ([]ProviderCatalogEntry, error) {
	definitions, err := builtinProviderCatalog()
	if err != nil {
		return nil, err
	}
	entries := make([]ProviderCatalogEntry, 0, len(definitions))
	for id, definition := range definitions {
		entries = append(entries, exportedProviderCatalogEntry(id, definition))
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].Category != entries[right].Category {
			return entries[left].Category < entries[right].Category
		}
		return entries[left].ID < entries[right].ID
	})
	return entries, nil
}

// LookupProviderCatalog returns one embedded OPS definition by category and ID.
func LookupProviderCatalog(category, id string) (ProviderCatalogEntry, error) {
	definitions, err := builtinProviderCatalog()
	if err != nil {
		return ProviderCatalogEntry{}, err
	}
	definition, exists := definitions[id]
	if !exists || definition.Category != category {
		return ProviderCatalogEntry{}, fmt.Errorf("unknown provider %q in category %q", id, category)
	}
	return exportedProviderCatalogEntry(id, definition), nil
}

func exportedProviderCatalogEntry(id string, definition catalogProviderDefinition) ProviderCatalogEntry {
	entry := ProviderCatalogEntry{
		ID:       id,
		Name:     definition.Name,
		Purpose:  definition.Purpose,
		DocsURL:  definition.DocsURL,
		Category: definition.Category,
		Type:     definition.Type,
		Fields:   make([]ProviderCatalogField, 0, len(definition.Fields)),
	}
	for _, field := range definition.Fields {
		entry.Fields = append(entry.Fields, ProviderCatalogField{
			Name:             field.Name,
			Type:             field.Type,
			Required:         field.Required,
			Default:          field.Default,
			Secret:           field.Secret,
			ConditionalNotes: field.ConditionalNotes,
			Example:          field.Example,
		})
	}
	return entry
}

func decodeProviderCatalog(data []byte) (map[string]catalogProviderDefinition, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var catalog providerCatalogFile
	if err := decoder.Decode(&catalog); err != nil {
		return nil, fmt.Errorf("decode OPS provider catalog: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("OPS provider catalog must contain one YAML document")
		}
		return nil, fmt.Errorf("decode trailing OPS provider catalog data: %w", err)
	}
	if catalog.Version != providerCatalogVersion {
		return nil, fmt.Errorf("OPS provider catalog version must be %d", providerCatalogVersion)
	}
	if len(catalog.Providers) == 0 {
		return nil, fmt.Errorf("OPS provider catalog must define at least one provider")
	}

	seenFields := make(map[string]string)
	for id, definition := range catalog.Providers {
		if !manifestIDPattern.MatchString(id) {
			return nil, fmt.Errorf("OPS provider catalog contains invalid provider ID %q", id)
		}
		if strings.TrimSpace(definition.Name) == "" || len(definition.Name) > 200 || hasControlCharacters(definition.Name) {
			return nil, fmt.Errorf("OPS provider catalog provider %q has an invalid name", id)
		}
		if strings.TrimSpace(definition.Purpose) == "" || len(definition.Purpose) > 500 || hasControlCharacters(definition.Purpose) {
			return nil, fmt.Errorf("OPS provider catalog provider %q has an invalid purpose", id)
		}
		if !adapterIDPattern.MatchString(definition.Category) || !adapterIDPattern.MatchString(definition.Type) {
			return nil, fmt.Errorf("OPS provider catalog provider %q requires lowercase category and type identifiers", id)
		}
		if err := validateHTTPURL(definition.DocsURL); err != nil {
			return nil, fmt.Errorf("OPS provider catalog provider %q has an invalid documentation URL: %w", id, err)
		}
		if err := validateCatalogFields(id, definition.Fields, seenFields); err != nil {
			return nil, err
		}
	}
	return catalog.Providers, nil
}

func validateCatalogFields(providerID string, definitions []catalogSettingDefinition, seen map[string]string) error {
	for index, definition := range definitions {
		name := definition.Name
		if !manifestIDPattern.MatchString(name) {
			return fmt.Errorf("OPS provider catalog provider %q field %d has an invalid name", providerID, index)
		}
		if !validSettingType(definition.Type) {
			return fmt.Errorf("OPS provider catalog provider %q field %q has unsupported type %q", providerID, name, definition.Type)
		}
		if len(definition.ConditionalNotes) > 4096 || hasControlCharacters(definition.ConditionalNotes) {
			return fmt.Errorf("OPS provider catalog provider %q field %q has invalid conditional notes", providerID, name)
		}
		if len(definition.Example) > 4096 || hasControlCharacters(definition.Example) {
			return fmt.Errorf("OPS provider catalog provider %q field %q has an invalid example placeholder", providerID, name)
		}
		if definition.Secret && definition.Default != "" {
			return fmt.Errorf("OPS provider catalog provider %q secret field %q must not have a default", providerID, name)
		}
		if definition.Default != "" {
			setting := Setting{ID: name, Label: name, Type: definition.Type, Default: definition.Default}
			if err := ValidateValue(setting, definition.Default); err != nil {
				return fmt.Errorf("OPS provider catalog provider %q field %q has an invalid default", providerID, name)
			}
		}
		if previous, exists := seen[name]; exists {
			return fmt.Errorf("OPS provider catalog field %q is declared by both %q and %q", name, previous, providerID)
		}
		seen[name] = providerID
	}
	return nil
}

func normalizeBuiltinProviders(manifest Manifest) (Manifest, error) {
	definitions, err := builtinProviderCatalog()
	if err != nil {
		return Manifest{}, err
	}
	setup := &manifest.OPS.Setup
	setup.Providers = nil
	setup.Settings = append([]Setting(nil), setup.Settings...)
	setup.Defaults = cloneProviderDefaults(setup.Defaults)
	catalog := make(ProviderCatalogSpec, len(setup.Catalog))
	for category, selections := range setup.Catalog {
		catalog[category] = append([]ProviderCatalogSelection(nil), selections...)
	}
	setup.Catalog = catalog

	unprefixedCounts := make(map[string]int)
	for _, selections := range setup.Catalog {
		for _, selection := range selections {
			if selection.Prefix == "" {
				unprefixedCounts[selection.Provider]++
			}
		}
	}
	providerOccurrences := make(map[string]int)
	providerIndexes := make(map[string]struct{})
	settingIndexes := make(map[string]int, len(setup.Settings))
	for index, setting := range setup.Settings {
		if _, exists := settingIndexes[setting.ID]; !exists {
			settingIndexes[setting.ID] = index
		}
	}
	bindingIndexes := make(map[string]EnvironmentBinding)
	bindingSettings := make(map[string]struct{})
	if manifest.OPS.Deployment != nil {
		deployment := *manifest.OPS.Deployment
		deployment.Environment = append([]EnvironmentBinding(nil), deployment.Environment...)
		manifest.OPS.Deployment = &deployment
		for _, binding := range deployment.Environment {
			if _, exists := bindingIndexes[binding.Name]; !exists {
				bindingIndexes[binding.Name] = binding
			}
			bindingSettings[binding.Setting] = struct{}{}
		}
	}

	categories := make([]string, 0, len(setup.Catalog))
	seenCategories := make(map[string]struct{}, len(setup.Catalog))
	for _, category := range setup.catalogOrder {
		if _, exists := setup.Catalog[category]; !exists {
			continue
		}
		if _, exists := seenCategories[category]; exists {
			continue
		}
		categories = append(categories, category)
		seenCategories[category] = struct{}{}
	}
	unlistedCategories := make([]string, 0, len(setup.Catalog)-len(categories))
	for category := range setup.Catalog {
		if _, exists := seenCategories[category]; exists {
			continue
		}
		unlistedCategories = append(unlistedCategories, category)
	}
	sort.Strings(unlistedCategories)
	categories = append(categories, unlistedCategories...)
	for _, category := range categories {
		if !adapterIDPattern.MatchString(category) {
			return Manifest{}, fmt.Errorf("ops.setup.catalog category %q must be a lowercase identifier", category)
		}
		for _, selection := range setup.Catalog[category] {
			catalogID := selection.Provider
			definition, exists := definitions[catalogID]
			if !exists || definition.Category != category {
				return Manifest{}, fmt.Errorf("ops.setup.catalog.%s references unknown provider %q", category, catalogID)
			}
			occurrence := 0
			if selection.Prefix == "" {
				providerOccurrences[catalogID]++
				occurrence = providerOccurrences[catalogID]
			}
			providerID, environmentPrefix, instanceLabel, err := catalogInstance(catalogID, selection, unprefixedCounts[catalogID], occurrence)
			if err != nil {
				return Manifest{}, err
			}
			if _, exists := providerIndexes[providerID]; exists {
				return Manifest{}, fmt.Errorf("ops.setup.catalog.%s contains duplicate provider instance %q", category, providerID)
			}
			providerIndexes[providerID] = struct{}{}
			providerName := definition.Name
			if instanceLabel != "" {
				providerName += " (" + instanceLabel + ")"
			}
			setup.Providers = append(setup.Providers, Provider{
				ID:       providerID,
				Name:     providerName,
				Purpose:  definition.Purpose,
				URL:      definition.DocsURL,
				Category: definition.Category,
				Type:     definition.Type,
			})

			for _, field := range definition.Fields {
				settingID, err := catalogSettingID(field, selection, catalogID, unprefixedCounts[catalogID], environmentPrefix)
				if err != nil {
					return Manifest{}, fmt.Errorf("provider %q: %w", providerID, err)
				}
				setting := Setting{
					ID:          settingID,
					Label:       settingID,
					Description: field.ConditionalNotes,
					Type:        field.Type,
					Required:    field.Required,
					Default:     field.Default,
					Secret:      field.Secret,
					Example:     field.Example,
					Provider:    providerID,
				}
				if defaultValue, exists := setup.Defaults[setting.ID]; exists {
					if setting.Secret {
						return Manifest{}, fmt.Errorf("ops.setup.defaults cannot set secret setting %q", setting.ID)
					}
					setting.Default = defaultValue
					if err := ValidateValue(setting, defaultValue); err != nil {
						return Manifest{}, fmt.Errorf("ops.setup.defaults value for %q is invalid: %w", setting.ID, err)
					}
				}
				if index, exists := settingIndexes[setting.ID]; exists {
					if !sameSetting(setup.Settings[index], setting) {
						return Manifest{}, fmt.Errorf("provider %q conflicts with project setting %q", providerID, setting.ID)
					}
					// The provider owns the non-secret example placeholder. Preserve an
					// explicit project example, otherwise fill it from the catalog.
					if setup.Settings[index].Example == "" {
						setup.Settings[index].Example = setting.Example
					}
				} else {
					settingIndexes[setting.ID] = len(setup.Settings)
					setup.Settings = append(setup.Settings, setting)
				}
				if manifest.OPS.Deployment == nil {
					continue
				}
				if manifest.OPS.Deployment.EnvironmentFromCatalog != nil && !*manifest.OPS.Deployment.EnvironmentFromCatalog {
					continue
				}
				if isSetupOnlySecretSetting(manifest, settingID) {
					continue
				}
				if _, exists := bindingSettings[setting.ID]; exists {
					continue
				}
				binding := EnvironmentBinding{Name: setting.ID, Setting: setting.ID}
				if existing, exists := bindingIndexes[binding.Name]; exists {
					if existing != binding {
						return Manifest{}, fmt.Errorf("provider %q conflicts with runtime environment binding %q", providerID, binding.Name)
					}
					continue
				}
				bindingIndexes[binding.Name] = binding
				bindingSettings[setting.ID] = struct{}{}
				manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment, binding)
			}
		}
	}

	for settingID, defaultValue := range setup.Defaults {
		index, exists := settingIndexes[settingID]
		if !exists {
			return Manifest{}, fmt.Errorf("ops.setup.defaults references unknown setting %q", settingID)
		}
		setting := setup.Settings[index]
		if setting.Secret {
			return Manifest{}, fmt.Errorf("ops.setup.defaults cannot set secret setting %q", settingID)
		}
		setting.Default = defaultValue
		if err := ValidateValue(setting, defaultValue); err != nil {
			return Manifest{}, fmt.Errorf("ops.setup.defaults value for %q is invalid: %w", settingID, err)
		}
		setup.Settings[index] = setting
	}
	return manifest, nil
}

func isObservabilityAuthSetting(manifest Manifest, settingID string) bool {
	if settingID == "" {
		return false
	}
	if manifest.OPS.Deployment != nil && manifest.OPS.Deployment.Observability.AuthSecretSetting == settingID {
		return true
	}
	if settingID != "OTEL_AUTH" {
		return false
	}
	for _, provider := range manifest.OPS.Setup.Providers {
		if provider.Category != "observability" {
			continue
		}
		for _, setting := range manifest.OPS.Setup.Settings {
			if setting.ID == settingID && setting.Provider == provider.ID {
				return true
			}
		}
	}
	return false
}

func isSetupOnlySecretSetting(manifest Manifest, settingID string) bool {
	if settingID == "" {
		return false
	}
	if isObservabilityAuthSetting(manifest, settingID) {
		return true
	}
	deployment := manifest.OPS.Deployment
	if deployment == nil {
		return false
	}
	if deployment.RedisACL != nil && deployment.RedisACL.AdminSecretSetting == settingID {
		return true
	}
	return deployment.Artifact.GitHubRelease != nil && deployment.Artifact.GitHubRelease.TokenSetting == settingID
}

func catalogInstance(catalogID string, selection ProviderCatalogSelection, total, occurrence int) (string, string, string, error) {
	providerPrefix := strings.ReplaceAll(catalogID, "-", "_")
	if selection.Prefix != "" {
		prefix, suffix, err := normalizeCatalogPrefix(selection.Prefix)
		if err != nil {
			return "", "", "", err
		}
		providerID := providerPrefix + "_" + suffix
		if !manifestIDPattern.MatchString(providerID) {
			return "", "", "", fmt.Errorf("provider %q creates an invalid prefixed ID", catalogID)
		}
		return providerID, strings.TrimSuffix(prefix, "_"), strings.ReplaceAll(suffix, "_", "-"), nil
	}
	if total > 1 {
		providerID := fmt.Sprintf("%s_%d", providerPrefix, occurrence)
		if !manifestIDPattern.MatchString(providerID) {
			return "", "", "", fmt.Errorf("provider %q creates an invalid instance ID", catalogID)
		}
		return providerID, strings.ToUpper(providerID), fmt.Sprintf("instance %d", occurrence), nil
	}
	return catalogID, strings.ToUpper(providerPrefix), "", nil
}

func normalizeCatalogPrefix(prefix string) (string, string, error) {
	normalized := strings.ToUpper(prefix)
	if !strings.HasSuffix(normalized, "_") {
		return "", "", fmt.Errorf("provider prefix %q must end with an underscore", prefix)
	}
	name := strings.TrimSuffix(normalized, "_")
	if name == "" || name[0] == '_' || strings.HasSuffix(name, "_") || strings.Contains(name, "__") || strings.Contains(name, "-") || !manifestIDPattern.MatchString(name) {
		return "", "", fmt.Errorf("provider prefix %q is not a valid environment-name prefix", prefix)
	}
	return normalized, strings.ToLower(name), nil
}

func catalogSettingID(field catalogSettingDefinition, selection ProviderCatalogSelection, catalogID string, total int, environmentPrefix string) (string, error) {
	settingID := field.Name
	if selection.Prefix != "" {
		prefix, _, err := normalizeCatalogPrefix(selection.Prefix)
		if err != nil {
			return "", err
		}
		settingID = prefix + settingID
	} else if total > 1 {
		fieldPrefix := strings.ToUpper(strings.ReplaceAll(catalogID, "-", "_")) + "_"
		settingName := strings.TrimPrefix(field.Name, fieldPrefix)
		settingID = environmentPrefix + "_" + settingName
	}
	if !manifestIDPattern.MatchString(settingID) {
		return "", fmt.Errorf("field name %q is invalid after prefix expansion", settingID)
	}
	return settingID, nil
}

func cloneProviderDefaults(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func sameSetting(left, right Setting) bool {
	if left.ID != right.ID || left.Label != right.Label || left.Description != right.Description || left.Type != right.Type || left.Required != right.Required || left.Default != right.Default || left.Secret != right.Secret || left.Provider != right.Provider {
		return false
	}
	if left.RequiredWhen == nil || right.RequiredWhen == nil {
		return left.RequiredWhen == nil && right.RequiredWhen == nil
	}
	return *left.RequiredWhen == *right.RequiredWhen
}
