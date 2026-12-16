package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type setupDisplayedValue struct {
	value   string
	found   bool
	isDraft bool
}

type setupState struct {
	values   SetupValues
	current  map[string]setupDisplayedValue
	draftSet bool
}

type setupStateStore interface {
	load(context.Context, []Setting) (setupState, error)
	save(context.Context, []Setting, SetupValues) error
	reset(context.Context, []Setting) (setupState, error)
	clear(context.Context, []Setting) error
}

type setupDraftRecord struct {
	Action SetupAction `json:"action"`
	Value  string      `json:"value,omitempty"`
}

type projectSetupStateStore struct {
	applied      SecretStore
	secretDrafts SecretStore
	draftFile    *ReadableSettingsStore
}

func newProjectSetupStateStore(project ProjectContext) (*projectSetupStateStore, error) {
	settingsPath, err := DefaultReadableSettingsPath(project)
	if err != nil {
		return nil, err
	}
	return newProjectSetupStateStoreWithBackend(project, newSystemKeyring(), settingsPath)
}

func newProjectSetupStateStoreForProfile(project ProjectContext, profile string) (*projectSetupStateStore, error) {
	settingsPath, err := DefaultReadableSettingsPathForProfile(project, profile)
	if err != nil {
		return nil, err
	}
	return newProjectSetupStateStoreWithBackendAndProfile(project, profile, newSystemKeyring(), settingsPath)
}

func newProjectSetupStateStoreWithBackend(project ProjectContext, backend keyringBackend, settingsPath string) (*projectSetupStateStore, error) {
	return newProjectSetupStateStoreWithBackendAndProfile(project, "", backend, settingsPath)
}

func newProjectSetupStateStoreWithBackendAndProfile(project ProjectContext, profile string, backend keyringBackend, settingsPath string) (*projectSetupStateStore, error) {
	var applied SecretStore
	var err error
	if profile == "" {
		applied, err = newNativeSettingsStoreWithBackend(project, backend, settingsPath)
	} else {
		applied, err = newProfiledNativeSettingsStoreWithBackend(project, profile, backend, settingsPath)
	}
	if err != nil {
		return nil, err
	}
	draftFile, err := NewReadableSettingsStore(filepath.Clean(settingsPath) + ".draft")
	if err != nil {
		return nil, err
	}
	store := &projectSetupStateStore{applied: applied, draftFile: draftFile}
	if hasSetupSettingClass(project.Manifest.OPS.Setup.Settings, true) {
		store.secretDrafts, err = newSetupDraftSecretStore(project, profile, backend)
		if err != nil {
			return nil, err
		}
	}
	return store, nil
}

func newSetupDraftSecretStore(project ProjectContext, profile string, backend keyringBackend) (SecretStore, error) {
	service := keyringServiceName(project)
	if profile != "" {
		service += "/profile/" + profile
	}
	service += "/setup-draft"
	store, err := newKeyringSecretStore(service, backend)
	if err != nil {
		return nil, err
	}
	if _, err := backend.Get(service, keyringProbeKey); err != nil && !errors.Is(err, errSecretNotFound) {
		return nil, fmt.Errorf("native secret store is unavailable for setup drafts: %w", err)
	}
	return store, nil
}

func (store *projectSetupStateStore) load(ctx context.Context, settings []Setting) (setupState, error) {
	if err := ctx.Err(); err != nil {
		return setupState{}, err
	}
	records, err := store.draftFile.getAll(ctx)
	if err != nil {
		return setupState{}, err
	}
	state := setupState{
		values:  make(SetupValues, len(settings)),
		current: make(map[string]setupDisplayedValue, len(settings)),
	}
	for _, setting := range settings {
		state.values[setting.ID] = SettingInput{Action: SetupKeep}
		current, found, err := store.applied.Get(ctx, setting.ID)
		if err != nil {
			return setupState{}, fmt.Errorf("read saved setting %q: %w", setting.ID, err)
		}
		if !found && setting.Default != "" {
			current, found = setting.Default, true
		}
		state.current[setting.ID] = setupDisplayedValue{value: current, found: found}

		recordText, found := records[setting.ID]
		if !found {
			continue
		}
		var record setupDraftRecord
		if err := json.Unmarshal([]byte(recordText), &record); err != nil {
			return setupState{}, fmt.Errorf("setup draft for %q is invalid", setting.ID)
		}
		switch record.Action {
		case SetupSet:
			if setting.Secret {
				if record.Value != "" {
					return setupState{}, fmt.Errorf("secret setup draft for %q contains an invalid value", setting.ID)
				}
				if store.secretDrafts == nil {
					return setupState{}, fmt.Errorf("native secret store is unavailable for setup draft %q", setting.ID)
				}
				record.Value, found, err = store.secretDrafts.Get(ctx, setupDraftSecretKey(setting.ID))
				if err != nil {
					return setupState{}, fmt.Errorf("read secret setup draft %q: %w", setting.ID, err)
				}
				if !found {
					return setupState{}, fmt.Errorf("secret setup draft %q is missing from the OS credential service", setting.ID)
				}
			} else if record.Value == "" {
				return setupState{}, fmt.Errorf("ordinary setup draft %q has no value", setting.ID)
			}
			state.values[setting.ID] = SettingInput{Action: SetupSet, Value: record.Value}
			state.current[setting.ID] = setupDisplayedValue{value: record.Value, found: true, isDraft: true}
			state.draftSet = true
		case SetupClear:
			if record.Value != "" {
				return setupState{}, fmt.Errorf("clear setup draft %q contains a value", setting.ID)
			}
			state.values[setting.ID] = SettingInput{Action: SetupClear}
			state.current[setting.ID] = setupDisplayedValue{isDraft: true}
			state.draftSet = true
		default:
			return setupState{}, fmt.Errorf("setup draft for %q has an unsupported action", setting.ID)
		}
	}
	return state, nil
}

func (store *projectSetupStateStore) save(ctx context.Context, settings []Setting, values SetupValues) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	records := make(map[string]string)
	secretValues := make(map[string]string)
	for _, setting := range settings {
		input := values[setting.ID]
		switch input.Action {
		case SetupKeep:
			if input.Value != "" {
				return fmt.Errorf("kept setup value %q unexpectedly contains a value", setting.ID)
			}
		case SetupSet:
			record := setupDraftRecord{Action: SetupSet}
			if setting.Secret {
				if store.secretDrafts == nil {
					return fmt.Errorf("native secret store is unavailable for setup draft %q", setting.ID)
				}
				secretValues[setting.ID] = input.Value
			} else {
				record.Value = input.Value
			}
			encoded, err := json.Marshal(record)
			if err != nil {
				return fmt.Errorf("encode setup draft %q", setting.ID)
			}
			records[setting.ID] = string(encoded)
		case SetupClear:
			if input.Value != "" || setting.Required {
				return fmt.Errorf("setup draft %q cannot be cleared", setting.ID)
			}
			record, err := json.Marshal(setupDraftRecord{Action: SetupClear})
			if err != nil {
				return fmt.Errorf("encode setup draft %q", setting.ID)
			}
			records[setting.ID] = string(record)
		default:
			return fmt.Errorf("setup draft %q has an unsupported action", setting.ID)
		}
	}

	previous := make(map[string]setupDraftValue, len(settings))
	changed := make([]Setting, 0, len(settings))
	rollback := func() {
		for index := len(changed) - 1; index >= 0; index-- {
			setting := changed[index]
			old := previous[setting.ID]
			key := setupDraftSecretKey(setting.ID)
			if old.found {
				_ = store.secretDrafts.Set(context.Background(), key, old.value)
			} else {
				_ = store.secretDrafts.Delete(context.Background(), key)
			}
		}
	}
	for _, setting := range settings {
		if !setting.Secret {
			continue
		}
		key := setupDraftSecretKey(setting.ID)
		oldValue, found, err := store.secretDrafts.Get(ctx, key)
		if err != nil {
			rollback()
			return fmt.Errorf("read previous secret setup draft %q: %w", setting.ID, err)
		}
		previous[setting.ID] = setupDraftValue{value: oldValue, found: found}
		nextValue, shouldSet := secretValues[setting.ID]
		if shouldSet && found && oldValue == nextValue || !shouldSet && !found {
			continue
		}
		if shouldSet {
			err = store.secretDrafts.Set(ctx, key, nextValue)
		} else {
			err = store.secretDrafts.Delete(ctx, key)
		}
		if err != nil {
			rollback()
			return fmt.Errorf("save secret setup draft %q: %w", setting.ID, err)
		}
		changed = append(changed, setting)
	}
	if err := store.draftFile.replace(ctx, records); err != nil {
		rollback()
		return err
	}
	return nil
}

type setupDraftValue struct {
	value string
	found bool
}

func (store *projectSetupStateStore) reset(ctx context.Context, settings []Setting) (setupState, error) {
	previous := make(map[string]setupDraftValue)
	changed := make([]Setting, 0, len(settings))
	rollback := func() {
		for index := len(changed) - 1; index >= 0; index-- {
			setting := changed[index]
			old := previous[setting.ID]
			if old.found {
				_ = store.secretDrafts.Set(context.Background(), setupDraftSecretKey(setting.ID), old.value)
			}
		}
	}
	for _, setting := range settings {
		if !setting.Secret {
			continue
		}
		key := setupDraftSecretKey(setting.ID)
		value, found, err := store.secretDrafts.Get(ctx, key)
		if err != nil {
			rollback()
			return setupState{}, fmt.Errorf("read secret setup draft %q: %w", setting.ID, err)
		}
		previous[setting.ID] = setupDraftValue{value: value, found: found}
		if !found {
			continue
		}
		if err := store.secretDrafts.Delete(ctx, key); err != nil {
			rollback()
			return setupState{}, fmt.Errorf("reset secret setup draft %q: %w", setting.ID, err)
		}
		changed = append(changed, setting)
	}
	if err := store.draftFile.replace(ctx, nil); err != nil {
		rollback()
		return setupState{}, err
	}
	return store.load(ctx, settings)
}

func (store *projectSetupStateStore) clear(ctx context.Context, settings []Setting) error {
	_, err := store.reset(ctx, settings)
	return err
}

func setupDraftSecretKey(settingID string) string {
	return "NEXSS_OPS_SETUP_DRAFT_" + settingID
}

func (store *ReadableSettingsStore) getAll(ctx context.Context) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values, err := store.load()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return values, nil
}

func (store *ReadableSettingsStore) replace(ctx context.Context, values map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for key, value := range values {
		if err := validateSecretKey(key); err != nil || hasControlCharacters(value) {
			return fmt.Errorf("setup draft contains an invalid setting")
		}
	}
	if len(values) == 0 {
		if err := osRemoveIfExists(store.filePath); err != nil {
			return fmt.Errorf("remove setup draft file")
		}
		return ctx.Err()
	}
	if err := store.write(values); err != nil {
		return err
	}
	return ctx.Err()
}

func osRemoveIfExists(path string) error {
	err := os.Remove(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
