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
	providerCatalogVersion    = 1
	instancePrefixPlaceholder = "{{PREFIX}}"
)

type providerCatalogFile struct {
	Version   int                                  `yaml:"version"`
	Providers map[string]catalogProviderDefinition `yaml:"providers"`
}

type catalogProviderDefinition struct {
	Name                   string                     `yaml:"name"`
	Purpose                string                     `yaml:"purpose"`
	DocsURL                string                     `yaml:"docs_url"`
	Category               string                     `yaml:"category"`
	Type                   string                     `yaml:"type"`
	AllowMultipleInstances bool                       `yaml:"allow_multiple_instances,omitempty"`
	Fields                 []catalogSettingDefinition `yaml:"fields,omitempty"`
}

type catalogSettingDefinition struct {
	Name             string      `yaml:"name,omitempty"`
	NameTemplate     string      `yaml:"name_template,omitempty"`
	ConditionalNotes string      `yaml:"conditional_notes,omitempty"`
	Type             SettingType `yaml:"type"`
	Required         bool        `yaml:"required,omitempty"`
	Default          string      `yaml:"default,omitempty"`
	Secret           bool        `yaml:"secret,omitempty"`
}

// ProviderCatalogEntry is an OPS-owned reusable provider definition returned by
// the catalog inspection API. It describes setup fields, not runtime support.
type ProviderCatalogEntry struct {
	ID                     string
	Name                   string
	Purpose                string
	DocsURL                string
	Category               string
	Type                   string
	AllowMultipleInstances bool
	Fields                 []ProviderCatalogField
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
	InstanceTemplate bool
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
		ID:                     id,
		Name:                   definition.Name,
		Purpose:                definition.Purpose,
		DocsURL:                definition.DocsURL,
		Category:               definition.Category,
		Type:                   definition.Type,
		AllowMultipleInstances: definition.AllowMultipleInstances,
		Fields:                 make([]ProviderCatalogField, 0, len(definition.Fields)),
	}
	for _, field := range definition.Fields {
		name := field.Name
		if name == "" {
			name = field.NameTemplate
		}
		entry.Fields = append(entry.Fields, ProviderCatalogField{
			Name:             name,
			Type:             field.Type,
			Required:         field.Required,
			Default:          field.Default,
			Secret:           field.Secret,
			ConditionalNotes: field.ConditionalNotes,
			InstanceTemplate: field.NameTemplate != "",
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
		if (definition.Name == "") == (definition.NameTemplate == "") {
			return fmt.Errorf("OPS provider catalog provider %q field %d must define exactly one of name or name_template", providerID, index)
		}
		name := definition.Name
		if definition.NameTemplate != "" {
			if strings.Count(definition.NameTemplate, instancePrefixPlaceholder) != 1 {
				return fmt.Errorf("OPS provider catalog provider %q field %d must use exactly one %s placeholder", providerID, index, instancePrefixPlaceholder)
			}
			name = strings.Replace(definition.NameTemplate, instancePrefixPlaceholder, "OPENAI_COMPATIBLE_1", 1)
		}
		if !manifestIDPattern.MatchString(name) {
			return fmt.Errorf("OPS provider catalog provider %q field %d has an invalid name or template", providerID, index)
		}
		if !validSettingType(definition.Type) {
			return fmt.Errorf("OPS provider catalog provider %q field %q has unsupported type %q", providerID, name, definition.Type)
		}
		if len(definition.ConditionalNotes) > 4096 || hasControlCharacters(definition.ConditionalNotes) {
			return fmt.Errorf("OPS provider catalog provider %q field %q has invalid conditional notes", providerID, name)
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
		if definition.Name != "" {
			if previous, exists := seen[name]; exists {
				return fmt.Errorf("OPS provider catalog field %q is declared by both %q and %q", name, previous, providerID)
			}
			seen[name] = providerID
		}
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
		catalog[category] = append([]string(nil), selections...)
	}
	setup.Catalog = catalog

	selectedCounts := make(map[string]int)
	for _, selections := range setup.Catalog {
		for _, id := range selections {
			selectedCounts[id]++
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
		for _, catalogID := range setup.Catalog[category] {
			definition, exists := definitions[catalogID]
			if !exists || definition.Category != category {
				return Manifest{}, fmt.Errorf("ops.setup.catalog.%s references unknown provider %q", category, catalogID)
			}
			providerOccurrences[catalogID]++
			providerID, environmentPrefix, instanceLabel, err := catalogInstance(catalogID, definition, selectedCounts[catalogID], providerOccurrences[catalogID])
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
				settingID := field.Name
				if field.NameTemplate != "" {
					settingID = strings.Replace(field.NameTemplate, instancePrefixPlaceholder, environmentPrefix, 1)
				}
				setting := Setting{
					ID:          settingID,
					Label:       settingID,
					Description: field.ConditionalNotes,
					Type:        field.Type,
					Required:    field.Required,
					Default:     field.Default,
					Secret:      field.Secret,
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

func catalogInstance(catalogID string, definition catalogProviderDefinition, total, occurrence int) (string, string, string, error) {
	if total > 1 {
		if !definition.AllowMultipleInstances {
			return "", "", "", fmt.Errorf("duplicate provider instance %q is not allowed", catalogID)
		}
		providerID := fmt.Sprintf("%s_%d", strings.ReplaceAll(catalogID, "-", "_"), occurrence)
		if !manifestIDPattern.MatchString(providerID) {
			return "", "", "", fmt.Errorf("provider %q creates an invalid instance ID", catalogID)
		}
		return providerID, strings.ToUpper(providerID), fmt.Sprintf("instance %d", occurrence), nil
	}
	return catalogID, strings.ToUpper(strings.ReplaceAll(catalogID, "-", "_")), "", nil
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
