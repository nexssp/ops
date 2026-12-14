package project

import (
	"fmt"
	"path"
	"strings"
)

const remoteBasePathPlaceholder = "{remote_base_path}"

func resolveRemoteBasePathDefaultTemplate(template, remoteBasePath string) (string, error) {
	if hasControlCharacters(template) || !strings.HasPrefix(template, remoteBasePathPlaceholder) || strings.Count(template, remoteBasePathPlaceholder) != 1 {
		return "", fmt.Errorf("must start with exactly one %s placeholder", remoteBasePathPlaceholder)
	}
	suffix := strings.TrimPrefix(template, remoteBasePathPlaceholder)
	if strings.ContainsAny(suffix, "{}") {
		return "", fmt.Errorf("contains an unsupported placeholder")
	}
	if suffix != "" {
		if !strings.HasPrefix(suffix, "/") {
			return "", fmt.Errorf("path after %s must start with a slash", remoteBasePathPlaceholder)
		}
		relative := strings.TrimPrefix(suffix, "/")
		if err := validateProjectRelativePath(relative, false); err != nil {
			return "", fmt.Errorf("path after %s: %w", remoteBasePathPlaceholder, err)
		}
	}
	if err := validateRemoteAbsolutePath(remoteBasePath); err != nil {
		return "", fmt.Errorf("remote base path must be an absolute normalized path")
	}

	resolved := remoteBasePath
	if suffix != "" {
		resolved = path.Join(remoteBasePath, strings.TrimPrefix(suffix, "/"))
	}
	if err := validateRemoteAbsolutePath(resolved); err != nil {
		return "", fmt.Errorf("must resolve to a normalized absolute remote path")
	}
	return resolved, nil
}

func resolveRemoteSettingDefaults(settings []Setting, remoteBasePath string) ([]Setting, error) {
	resolved := append([]Setting(nil), settings...)
	if remoteBasePath == "" {
		return resolved, nil
	}
	for index := range resolved {
		if resolved[index].DefaultTemplate == "" {
			continue
		}
		value, err := resolveRemoteBasePathDefaultTemplate(resolved[index].DefaultTemplate, remoteBasePath)
		if err != nil {
			return nil, fmt.Errorf("resolve setting %q default template: %w", resolved[index].ID, err)
		}
		resolved[index].Default = value
		resolved[index].DefaultTemplate = ""
	}
	return resolved, nil
}
