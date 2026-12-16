package project

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// ManifestDiagnostic is a non-blocking style finding in a project manifest.
type ManifestDiagnostic struct {
	Line      int
	SettingID string
	Field     string
	Value     string
}

// LoadContextWithDiagnostics loads a validated project and reports non-blocking
// style findings in its manifest.
func LoadContextWithDiagnostics(projectDir string) (ProjectContext, []ManifestDiagnostic, error) {
	projectContext, err := LoadContext(projectDir)
	if err != nil {
		return ProjectContext{}, nil, err
	}
	manifestPath := filepath.Join(projectContext.Dir, ManifestFileName)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return ProjectContext{}, nil, fmt.Errorf("read project manifest %q for diagnostics: %w", manifestPath, err)
	}
	return projectContext, diagnoseRedundantSettingDefaults(data), nil
}

// DiscoverContextWithDiagnostics discovers a project and reports non-blocking
// style findings in the selected project's manifest.
func DiscoverContextWithDiagnostics() (ProjectContext, []ManifestDiagnostic, error) {
	projectContext, err := DiscoverContext()
	if err != nil {
		return ProjectContext{}, nil, err
	}
	return LoadContextWithDiagnostics(projectContext.Dir)
}

func (diagnostic ManifestDiagnostic) String() string {
	return fmt.Sprintf("%s:%d: setup.settings[%s].%s: %s is the default; omit %s",
		ManifestFileName, diagnostic.Line, diagnostic.SettingID, diagnostic.Field, diagnostic.Value, diagnostic.Field)
}

func diagnoseRedundantSettingDefaults(data []byte) []ManifestDiagnostic {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil || len(document.Content) != 1 {
		return nil
	}
	root := document.Content[0]
	opsNode, hasOPS := mappingValue(root, "ops")
	if !hasOPS {
		return nil
	}
	setupNode, hasSetup := mappingValue(opsNode, "setup")
	if !hasSetup {
		return nil
	}
	settingsNode, hasSettings := mappingValue(setupNode, "settings")
	settingsNode = yamlAliasTarget(settingsNode)
	if !hasSettings || settingsNode == nil || settingsNode.Kind != yaml.SequenceNode {
		return nil
	}

	diagnostics := make([]ManifestDiagnostic, 0)
	for _, settingNode := range settingsNode.Content {
		idNode, hasID := mappingValue(settingNode, "id")
		if !hasID || idNode.Kind != yaml.ScalarNode {
			continue
		}
		settingID := idNode.Value
		if typeNode, hasType := mappingValue(settingNode, "type"); hasType && typeNode.Kind == yaml.ScalarNode && typeNode.Tag == "!!str" && typeNode.Value == string(SettingString) {
			diagnostics = append(diagnostics, ManifestDiagnostic{
				Line: typeNode.Line, SettingID: settingID, Field: "type", Value: "string",
			})
		}
		if requiredNode, hasRequired := mappingValue(settingNode, "required"); hasRequired && requiredNode.Kind == yaml.ScalarNode && requiredNode.Tag == "!!bool" && requiredNode.Value == "true" {
			diagnostics = append(diagnostics, ManifestDiagnostic{
				Line: requiredNode.Line, SettingID: settingID, Field: "required", Value: "true",
			})
		}
	}
	return diagnostics
}
