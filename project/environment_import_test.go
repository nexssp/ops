package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseRuntimeEnvironmentSupportsOPSAndKSeFValues(t *testing.T) {
	data := []byte("# comment\r\nPUBLIC_URL = 'https://example.invalid/path'\r\nDATABASE_URL=postgres://db.example.invalid/app\r\nESCAPED=\"left\\\\right\\\"end\"\r\nEMPTY=\"\"\r\n")
	values, err := parseRuntimeEnvironment(data)
	if err != nil {
		t.Fatalf("parseRuntimeEnvironment() error = %v", err)
	}
	want := map[string]string{
		"PUBLIC_URL":   "https://example.invalid/path",
		"DATABASE_URL": "postgres://db.example.invalid/app",
		"ESCAPED":      "left\\right\"end",
		"EMPTY":        "",
	}
	for key, expected := range want {
		if values[key] != expected {
			t.Errorf("values[%q] = %q, want %q", key, values[key], expected)
		}
	}
}

func TestParseRuntimeEnvironmentRejectsMalformedOrAmbiguousFiles(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{name: "duplicate exact", data: []byte("TOKEN=one\nTOKEN=two\n")},
		{name: "duplicate case insensitive", data: []byte("Token=one\nTOKEN=two\n")},
		{name: "malformed line", data: []byte("TOKEN=one\nexport OTHER=two\n")},
		{name: "unbalanced quote", data: []byte("TOKEN=\"open\n")},
		{name: "control character", data: []byte("TOKEN=\"a\x00b\"\n")},
		{name: "invalid utf8", data: []byte{'T', 'O', 'K', 'E', 'N', '=', 0xff}},
		{name: "oversized line", data: []byte("TOKEN=" + strings.Repeat("x", maxRuntimeEnvironmentLineBytes))},
		{name: "oversized file", data: bytes.Repeat([]byte{'x'}, maxRuntimeEnvironmentFileBytes+1)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseRuntimeEnvironment(test.data); err == nil {
				t.Fatal("parseRuntimeEnvironment() succeeded for invalid input")
			}
		})
	}
}

func TestParseRuntimeEnvironmentRejectsTooManyEntriesWithoutPartialResult(t *testing.T) {
	var data strings.Builder
	for index := 0; index <= maxRuntimeEnvironmentEntries; index++ {
		fmt.Fprintf(&data, "K%d=value\n", index)
	}
	values, err := parseRuntimeEnvironment([]byte(data.String()))
	if err == nil {
		t.Fatal("parseRuntimeEnvironment() succeeded with too many entries")
	}
	if values != nil {
		t.Fatal("invalid parse returned partial values")
	}
}

func TestRuntimeSettingBindingsRespectManifestMappingAndExclusions(t *testing.T) {
	project := environmentImportProject(t)
	bindings, err := runtimeSettingBindings(project.Manifest)
	if err != nil {
		t.Fatalf("runtimeSettingBindings() error = %v", err)
	}
	if len(bindings) != 2 {
		t.Fatalf("runtime setting bindings = %+v, want only two declared runtime settings", bindings)
	}
	for _, binding := range bindings {
		if binding.setting.ID == "INVOICERX_BOOTSTRAP_ADMIN_PASSWORD" || binding.binding.Name == "ENV" {
			t.Fatalf("excluded or OPS-managed value was mapped: %+v", binding)
		}
	}
}

func TestRunEnvironmentReviewRedactsSecretsAndUndeclaredValues(t *testing.T) {
	project := environmentImportProject(t)
	reader := &fakeRuntimeEnvironmentReader{data: []byte("DATABASE_URL=postgres://secret-marker@db.invalid/app\nPUBLIC_URL=https://public.example\nINVOICERX_BOOTSTRAP_ADMIN_PASSWORD=bootstrap-marker\nENV=production\n")}
	ui := &fakeSetupUI{}
	if err := RunEnvironmentReview(context.Background(), project, &fakeEnvironmentAdapterClient{fakeAdapterClient: &fakeAdapterClient{}, reader: reader}, ui); err != nil {
		t.Fatalf("RunEnvironmentReview() error = %v", err)
	}
	output := strings.Join(ui.messages, "\n")
	for _, forbidden := range []string{"secret-marker", "bootstrap-marker", "INVOICERX_BOOTSTRAP_ADMIN_PASSWORD"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("review output leaked %q: %s", forbidden, output)
		}
	}
	for _, expected := range []string{"DATABASE_URL: configured (secret value hidden)", "PUBLIC_URL: https://public.example", "undeclared or OPS-managed"} {
		if !strings.Contains(output, expected) {
			t.Fatalf("review output missing %q: %s", expected, output)
		}
	}
}

func TestRunEnvironmentImportRequiresConfirmationBeforeReplacingLocalSettings(t *testing.T) {
	project := environmentImportProject(t)
	reader := &fakeRuntimeEnvironmentReader{data: []byte("DATABASE_URL=postgres://secret-marker@db.invalid/app\nPUBLIC_URL=https://public.example\nINVOICERX_BOOTSTRAP_ADMIN_PASSWORD=bootstrap-marker\n")}
	client := &fakeEnvironmentAdapterClient{
		fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
			{ID: "DATABASE_URL", Status: CheckReady, Required: true},
			{ID: "PUBLIC_URL", Status: CheckReady},
		}}},
		reader: reader,
	}
	ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}
	if err := RunEnvironmentImport(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunEnvironmentImport() error = %v", err)
	}
	if len(client.calls) != 2 || client.calls[0].Action != AdapterReadiness || client.calls[1].Action != AdapterConfigure {
		t.Fatalf("adapter actions = %v, want readiness then configure", actions(client.calls))
	}
	values := client.calls[1].Values
	if got := values["DATABASE_URL"]; got.Action != SetupSet || got.Value != "postgres://secret-marker@db.invalid/app" {
		t.Fatalf("secret import operation = %+v", got)
	}
	if got := values["PUBLIC_URL"]; got.Action != SetupSet || got.Value != "https://public.example" {
		t.Fatalf("ordinary import operation = %+v", got)
	}
	if _, found := values["INVOICERX_BOOTSTRAP_ADMIN_PASSWORD"]; found {
		t.Fatal("excluded bootstrap password was included in import")
	}
	output := strings.Join(ui.messages, "\n")
	for _, forbidden := range []string{"secret-marker", "bootstrap-marker"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("import preview leaked %q: %s", forbidden, output)
		}
	}
}

func TestKSeFBootstrapAdminSettingsAreNeverReviewedOrImported(t *testing.T) {
	project := environmentImportProject(t)
	remote := []byte("DATABASE_URL=postgres://db.invalid/app\nPUBLIC_URL=https://public.example\n" +
		"INVOICERX_BOOTSTRAP_ADMIN_EMAIL=bootstrap-admin@example.invalid\n" +
		"INVOICERX_BOOTSTRAP_ADMIN_PASSWORD=bootstrap-password-marker\n")
	for _, action := range []struct {
		name string
		run  func() ([]string, SetupValues)
	}{
		{
			name: "review",
			run: func() ([]string, SetupValues) {
				ui := &fakeSetupUI{}
				client := &fakeEnvironmentAdapterClient{
					fakeAdapterClient: &fakeAdapterClient{},
					reader:            &fakeRuntimeEnvironmentReader{data: remote},
				}
				if err := RunEnvironmentReview(context.Background(), project, client, ui); err != nil {
					t.Fatalf("RunEnvironmentReview() error = %v", err)
				}
				return ui.messages, nil
			},
		},
		{
			name: "import",
			run: func() ([]string, SetupValues) {
				client := &fakeEnvironmentAdapterClient{
					fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
						{ID: "DATABASE_URL", Status: CheckReady, Required: true},
						{ID: "PUBLIC_URL", Status: CheckReady},
					}}},
					reader: &fakeRuntimeEnvironmentReader{data: remote},
				}
				ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}
				if err := RunEnvironmentImport(context.Background(), project, client, ui); err != nil {
					t.Fatalf("RunEnvironmentImport() error = %v", err)
				}
				if len(client.calls) != 2 || client.calls[1].Action != AdapterConfigure {
					t.Fatalf("adapter actions = %v, want readiness then ordinary settings import", actions(client.calls))
				}
				return ui.messages, client.calls[1].Values
			},
		},
	} {
		t.Run(action.name, func(t *testing.T) {
			messages, values := action.run()
			output := strings.Join(messages, "\n")
			for _, forbidden := range []string{
				"INVOICERX_BOOTSTRAP_ADMIN_EMAIL",
				"INVOICERX_BOOTSTRAP_ADMIN_PASSWORD",
				"bootstrap-admin@example.invalid",
				"bootstrap-password-marker",
			} {
				if strings.Contains(output, forbidden) {
					t.Errorf("%s output exposed excluded bootstrap value %q: %s", action.name, forbidden, output)
				}
				if _, found := values[forbidden]; found {
					t.Errorf("%s included excluded bootstrap setting %q", action.name, forbidden)
				}
			}
			if action.name == "import" && len(values) != 2 {
				t.Errorf("imported settings = %v, want only DATABASE_URL and PUBLIC_URL", values)
			}
		})
	}
}

func TestRunEnvironmentImportDeclineDoesNotConfigure(t *testing.T) {
	project := environmentImportProject(t)
	client := &fakeEnvironmentAdapterClient{
		fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
			{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		}}},
		reader: &fakeRuntimeEnvironmentReader{data: []byte("DATABASE_URL=postgres://secret-marker@db.invalid/app\n")},
	}
	ui := &fakeSetupUI{interactive: true, confirms: []bool{false}}
	if err := RunEnvironmentImport(context.Background(), project, client, ui); err != nil {
		t.Fatalf("RunEnvironmentImport() error = %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].Action != AdapterReadiness {
		t.Fatalf("adapter actions = %v, want readiness only after decline", actions(client.calls))
	}
}

func TestRunEnvironmentImportInvalidValueDoesNotConfigure(t *testing.T) {
	project := environmentImportProject(t)
	client := &fakeEnvironmentAdapterClient{
		fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
			{ID: "DATABASE_URL", Status: CheckReady, Required: true},
		}}},
		reader: &fakeRuntimeEnvironmentReader{data: []byte("DATABASE_URL=postgres://db.invalid/app\nPUBLIC_URL=not-a-url\n")},
	}
	ui := &fakeSetupUI{interactive: true, confirms: []bool{true}}
	if err := RunEnvironmentImport(context.Background(), project, client, ui); err == nil || !strings.Contains(err.Error(), "does not match its declared type") {
		t.Fatalf("RunEnvironmentImport() error = %v, want validation failure", err)
	}
	if len(client.calls) != 0 {
		t.Fatalf("invalid environment reached adapter: %v", actions(client.calls))
	}
}

func TestSharedVPSConfigureRollsBackImportAfterStoreFailure(t *testing.T) {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "FIRST_VALUE", Label: "First value", Type: SettingString, Required: false},
		{ID: "SECOND_VALUE", Label: "Second value", Type: SettingString, Required: false, Secret: true},
	}
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "FIRST_VALUE", Setting: "FIRST_VALUE"}, {Name: "SECOND_VALUE", Setting: "SECOND_VALUE"}}
	manifest.OPS.Deployment.EnvironmentFromSettings = false
	manifest.OPS.Deployment.EnvironmentExclude = nil
	manifest.OPS.Deployment.RedisACL = nil
	project := normalizeProjectForImportTest(t, manifest)

	profiles := testTargetProfiles()
	profile := profiles.Profiles["production"]
	profile.OpenObserve = nil
	profile.Redis = nil
	profiles.Profiles["production"] = profile
	profilePath := filepath.Join(t.TempDir(), "targets.yml")
	data, err := yaml.Marshal(profiles)
	if err != nil {
		t.Fatalf("marshal target profile: %v", err)
	}
	if err := os.WriteFile(profilePath, data, 0o600); err != nil {
		t.Fatalf("write target profile: %v", err)
	}

	store := &failOnceSecretStore{values: map[string]string{"FIRST_VALUE": "old-first", "SECOND_VALUE": "old-second"}, failKey: "SECOND_VALUE"}
	adapter := SharedVPSAdapter{ProfilesPath: profilePath}
	err = adapter.Configure(context.Background(), project, SetupValues{
		"FIRST_VALUE":  {Action: SetupSet, Value: "new-first"},
		"SECOND_VALUE": {Action: SetupSet, Value: "new-second"},
	}, store)
	if err == nil {
		t.Fatal("Configure() succeeded despite injected store failure")
	}
	if store.values["FIRST_VALUE"] != "old-first" || store.values["SECOND_VALUE"] != "old-second" {
		t.Fatalf("settings were not rolled back: %+v", store.values)
	}
}

func environmentImportProject(t *testing.T) ProjectContext {
	t.Helper()
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = []Setting{
		{ID: "DATABASE_URL", Label: "Database URL", Type: SettingString, Required: true, Secret: true},
		{ID: "PUBLIC_URL", Label: "Public URL", Type: SettingURL, Required: false},
		{ID: "INVOICERX_BOOTSTRAP_ADMIN_EMAIL", Label: "Bootstrap email", Type: SettingEmail, Required: false},
		{ID: "INVOICERX_BOOTSTRAP_ADMIN_PASSWORD", Label: "Bootstrap password", Type: SettingString, Required: false, Secret: true},
	}
	manifest.OPS.Deployment.RedisACL = nil
	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "DATABASE_URL", Setting: "DATABASE_URL"}, {Name: "PUBLIC_URL", Setting: "PUBLIC_URL"}}
	manifest.OPS.Deployment.EnvironmentFromSettings = true
	manifest.OPS.Deployment.EnvironmentExclude = []string{"INVOICERX_BOOTSTRAP_ADMIN_EMAIL", "INVOICERX_BOOTSTRAP_ADMIN_PASSWORD"}
	return testProjectContext(t, manifest)
}

func normalizeProjectForImportTest(t *testing.T, manifest Manifest) ProjectContext {
	t.Helper()
	project := testProjectContext(t, manifest)
	return project
}

type fakeRuntimeEnvironmentReader struct {
	data []byte
	err  error
}

func (reader *fakeRuntimeEnvironmentReader) ReadRuntimeEnvironment(context.Context, ProjectContext) ([]byte, error) {
	if reader.err != nil {
		return nil, reader.err
	}
	return append([]byte(nil), reader.data...), nil
}

type fakeEnvironmentAdapterClient struct {
	*fakeAdapterClient
	reader *fakeRuntimeEnvironmentReader
}

func (client *fakeEnvironmentAdapterClient) ReadRuntimeEnvironment(ctx context.Context, project ProjectContext) ([]byte, error) {
	return client.reader.ReadRuntimeEnvironment(ctx, project)
}

type failOnceSecretStore struct {
	values  map[string]string
	failKey string
	failed  bool
}

func (store *failOnceSecretStore) Get(_ context.Context, key string) (string, bool, error) {
	value, found := store.values[key]
	return value, found, nil
}

func (store *failOnceSecretStore) Set(_ context.Context, key, value string) error {
	if key == store.failKey && !store.failed {
		store.failed = true
		return errors.New("injected secret store failure")
	}
	store.values[key] = value
	return nil
}

func (store *failOnceSecretStore) Delete(_ context.Context, key string) error {
	delete(store.values, key)
	return nil
}
