package project

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
)

type environmentExampleEntry struct {
	name     string
	value    string
	note     string
	example  string
	enum     []string
	required bool
}

// RenderEnvironmentExample renders only manifest-declared runtime environment
// values. Secret setup values are always blank and no secret store is read.
func RenderEnvironmentExample(manifest Manifest) ([]byte, error) {
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		return nil, fmt.Errorf("normalize project manifest: %w", err)
	}
	if err := Validate(normalized); err != nil {
		return nil, fmt.Errorf("validate project manifest: %w", err)
	}
	deployment := normalized.OPS.Deployment
	if deployment == nil {
		return nil, fmt.Errorf("project manifest does not declare ops.deployment runtime environment bindings")
	}

	settings := make(map[string]Setting, len(normalized.OPS.Setup.Settings))
	for _, setting := range normalized.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	providerSections := make(map[string]string, len(normalized.OPS.Setup.Providers))
	providerCategories := make([]string, 0, len(normalized.OPS.Setup.Providers))
	seenCategories := make(map[string]struct{}, len(normalized.OPS.Setup.Providers))
	for _, provider := range normalized.OPS.Setup.Providers {
		section := environmentExampleSection(provider.Category)
		providerSections[provider.ID] = section
		if _, exists := seenCategories[section]; !exists {
			providerCategories = append(providerCategories, section)
			seenCategories[section] = struct{}{}
		}
	}

	providerEntries := make(map[string][]environmentExampleEntry, len(providerCategories))
	appEntries := make(map[string][]environmentExampleEntry, len(normalized.OPS.Setup.Settings))
	firstEntries := make([]environmentExampleEntry, 0, 1)
	firstEntryIndex := -1
	addFirstEntry := func(entry environmentExampleEntry) {
		if firstEntryIndex >= 0 {
			firstEntries[firstEntryIndex] = entry
			return
		}
		firstEntryIndex = len(firstEntries)
		firstEntries = append(firstEntries, entry)
	}
	for _, binding := range deployment.Environment {
		setting, exists := settings[binding.Setting]
		if !exists {
			return nil, fmt.Errorf("runtime environment binding %q references an unknown setup setting", binding.Name)
		}
		entry := environmentExampleEntry{name: binding.Name, enum: setting.Enum, example: setting.Example}
		switch {
		case setting.DefaultTemplate != "":
			entry.note = "Target-specific default is resolved by OPS for the selected profile."
		case !setting.Secret:
			entry.value = setting.Default
		}
		entry.required = setting.Required && entry.value == ""

		if binding.Name == "APP_ENV" {
			addFirstEntry(entry)
			continue
		}
		if section := providerSections[setting.Provider]; section != "" {
			providerEntries[section] = append(providerEntries[section], entry)
		} else {
			appEntries[binding.Setting] = append(appEntries[binding.Setting], entry)
		}
	}

	if len(providerEntries) == 0 && len(appEntries) == 0 && len(deployment.EnvironmentValues) == 0 && deployment.RedisACL == nil {
		return nil, fmt.Errorf("project manifest declares no runtime environment variables")
	}

	var output bytes.Buffer
	output.WriteString("# Generated from nexss.ops.yml by nexssops env example.\n")
	output.WriteString("# Build-only environment values are not included.\n\n")
	wroteEntries := false
	writeEntries := func(entries []environmentExampleEntry) error {
		for _, entry := range entries {
			if entry.note != "" {
				fmt.Fprintf(&output, "# %s\n", entry.note)
			}
			if entry.example != "" && entry.value == "" && entry.note == "" {
				fmt.Fprintf(&output, "# Example placeholder (replace placeholders; not active): %s\n", entry.example)
			}
			line, err := environmentFile(map[string]string{entry.name: entry.value})
			if err != nil {
				return fmt.Errorf("render runtime environment variable %q: %w", entry.name, err)
			}
			line = bytes.TrimSuffix(line, []byte("\n"))
			output.Write(line)
			if entry.required || len(entry.enum) > 0 {
				output.WriteString(" # ")
				if entry.required {
					output.WriteString("required")
				}
				if len(entry.enum) > 0 {
					if entry.required {
						output.WriteString("; ")
					}
					output.WriteString(strings.Join(entry.enum, ", "))
				}
			}
			output.WriteByte('\n')
		}
		return nil
	}
	for _, name := range environmentValueNames(deployment) {
		if name == "APP_ENV" {
			addFirstEntry(environmentExampleEntry{name: name})
		}
	}
	if deployment.RedisACL != nil && deployment.RedisACL.ConnectionEnv == "APP_ENV" {
		addFirstEntry(environmentExampleEntry{name: deployment.RedisACL.ConnectionEnv})
	}
	if len(firstEntries) > 0 {
		if err := writeEntries(firstEntries); err != nil {
			return nil, err
		}
		wroteEntries = true
	}

	appSettings := make([]environmentExampleEntry, 0, len(appEntries))
	for _, setting := range normalized.OPS.Setup.Settings {
		if setting.Provider != "" {
			continue
		}
		appSettings = append(appSettings, appEntries[setting.ID]...)
	}
	if len(appSettings) > 0 {
		if wroteEntries {
			output.WriteByte('\n')
		}
		if err := writeEntries(appSettings); err != nil {
			return nil, err
		}
		wroteEntries = true
	}
	for _, category := range providerCategories {
		entries := providerEntries[category]
		if len(entries) == 0 {
			continue
		}
		if wroteEntries {
			output.WriteByte('\n')
		}
		fmt.Fprintf(&output, "# %s\n", category)
		if err := writeEntries(entries); err != nil {
			return nil, err
		}
		wroteEntries = true
	}

	otherEntries := make([]environmentExampleEntry, 0, len(deployment.EnvironmentValues)+1)
	for _, name := range environmentValueNames(deployment) {
		if name != "APP_ENV" {
			otherEntries = append(otherEntries, environmentExampleEntry{name: name})
		}
	}
	if deployment.RedisACL != nil && deployment.RedisACL.ConnectionEnv != "APP_ENV" {
		otherEntries = append(otherEntries, environmentExampleEntry{name: deployment.RedisACL.ConnectionEnv})
	}
	if len(otherEntries) > 0 {
		if wroteEntries {
			output.WriteByte('\n')
		}
		if err := writeEntries(otherEntries); err != nil {
			return nil, err
		}
	}
	return output.Bytes(), nil
}

func environmentValueNames(deployment *DeploymentSpec) []string {
	names := make([]string, 0, len(deployment.EnvironmentValues))
	seen := make(map[string]struct{}, len(deployment.EnvironmentValues))
	for _, name := range deployment.environmentValuesOrder {
		if _, exists := deployment.EnvironmentValues[name]; !exists {
			continue
		}
		names = append(names, name)
		seen[name] = struct{}{}
	}

	// A programmatically constructed Manifest has no declaration order for map
	// keys. Keep that fallback deterministic; decoded manifests use source order.
	remaining := make([]string, 0, len(deployment.EnvironmentValues)-len(names))
	for name := range deployment.EnvironmentValues {
		if _, exists := seen[name]; !exists {
			remaining = append(remaining, name)
		}
	}
	sort.Strings(remaining)
	return append(names, remaining...)
}

func environmentExampleSection(category string) string {
	if category == "" {
		return ""
	}
	if strings.EqualFold(category, "ai") {
		return "AI"
	}
	words := strings.Fields(strings.ReplaceAll(category, "-", " "))
	for index, word := range words {
		words[index] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}
