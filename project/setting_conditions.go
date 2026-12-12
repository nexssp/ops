package project

import (
	"context"
	"strings"
)

func readSettingValue(ctx context.Context, store SecretStore, setting Setting) (string, bool, error) {
	if store != nil {
		value, found, err := store.Get(ctx, setting.ID)
		if err != nil {
			return "", false, err
		}
		if found {
			return value, true, nil
		}
	}
	if setting.Default != "" {
		return setting.Default, true, nil
	}
	return "", false, nil
}

func settingRequiredFromStore(ctx context.Context, store SecretStore, setting Setting, settings map[string]Setting) (bool, error) {
	if setting.Required {
		return true, nil
	}
	if setting.RequiredWhen == nil {
		return false, nil
	}
	controller := settings[setting.RequiredWhen.Setting]
	value, found, err := readSettingValue(ctx, store, controller)
	if err != nil {
		return true, err
	}
	return found && strings.EqualFold(value, setting.RequiredWhen.Equals), nil
}

func settingRequiredForSetup(setting Setting, settings map[string]Setting, values SetupValues, readiness map[string]Check) bool {
	if setting.Required {
		return true
	}
	if setting.RequiredWhen == nil {
		return false
	}
	input := values[setting.RequiredWhen.Setting]
	controller := settings[setting.RequiredWhen.Setting]
	switch input.Action {
	case SetupSet:
		return strings.EqualFold(input.Value, setting.RequiredWhen.Equals)
	case SetupClear:
		return controller.Default != "" && strings.EqualFold(controller.Default, setting.RequiredWhen.Equals)
	default:
		return readiness[setting.ID].Required
	}
}

func settingsByID(settings []Setting) map[string]Setting {
	result := make(map[string]Setting, len(settings))
	for _, setting := range settings {
		result[setting.ID] = setting
	}
	return result
}

func checksByID(checks []Check) map[string]Check {
	result := make(map[string]Check, len(checks))
	for _, check := range checks {
		result[check.ID] = check
	}
	return result
}
