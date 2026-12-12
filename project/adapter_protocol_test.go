package project

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestServeAdapterConfiguresAndDeploysWithReadinessGate(t *testing.T) {
	project := testProjectContext(t, validManifest())
	adapter := &testAdapter{}
	secrets := newMemorySecretStore()
	factory := func(ProjectContext) (SecretStore, error) { return secrets, nil }

	setupRequest := AdapterRequest{
		Version: AdapterProtocolVersion,
		Action:  AdapterConfigure,
		Project: project,
		Values: SetupValues{
			"DATABASE_URL": {Action: SetupSet, Value: "protocol-secret"},
		},
	}
	setupOutput := serveRequest(t, context.Background(), adapter, factory, setupRequest)
	if setupOutput.ErrorCode != "" {
		t.Fatalf("setup response error_code = %q", setupOutput.ErrorCode)
	}
	if got, found, err := secrets.Get(context.Background(), "DATABASE_URL"); err != nil || !found || got != "protocol-secret" {
		t.Fatalf("secret store after configure = (%q, %t, %v)", got, found, err)
	}
	if adapter.configureCalls != 1 {
		t.Fatalf("Configure calls = %d, want 1", adapter.configureCalls)
	}

	deployResponse := serveRequest(t, context.Background(), adapter, factory, AdapterRequest{
		Version: AdapterProtocolVersion,
		Action:  AdapterDeploy,
		Project: project,
	})
	if deployResponse.ErrorCode != "" || adapter.deployCalls != 1 {
		t.Fatalf("deploy response = %+v, deploy calls = %d", deployResponse, adapter.deployCalls)
	}
}

func TestServeAdapterBlocksDeployWhenRequiredSettingMissing(t *testing.T) {
	project := testProjectContext(t, validManifest())
	adapter := &testAdapter{}
	factory := func(ProjectContext) (SecretStore, error) { return newMemorySecretStore(), nil }

	response := serveRequest(t, context.Background(), adapter, factory, AdapterRequest{
		Version: AdapterProtocolVersion,
		Action:  AdapterDeploy,
		Project: project,
	})
	if response.ErrorCode != "readiness_blocked" {
		t.Fatalf("deploy error_code = %q, want readiness_blocked", response.ErrorCode)
	}
	if adapter.deployCalls != 0 {
		t.Fatalf("Deploy calls = %d, want 0", adapter.deployCalls)
	}
}

func TestServeAdapterAllowsRecoveryActionsWhenRequiredSettingIsMissing(t *testing.T) {
	for _, action := range []AdapterAction{AdapterBackup, AdapterRollback} {
		t.Run(string(action), func(t *testing.T) {
			project := testProjectContext(t, validManifest())
			adapter := &lifecycleTestAdapter{testAdapter: &testAdapter{}}
			factory := func(ProjectContext) (SecretStore, error) { return newMemorySecretStore(), nil }
			response := serveRequest(t, context.Background(), adapter, factory, AdapterRequest{
				Version: AdapterProtocolVersion,
				Action:  action,
				Project: project,
			})
			if response.ErrorCode != "" {
				t.Fatalf("recovery response error_code = %q", response.ErrorCode)
			}
			if action == AdapterBackup && adapter.backupCalls != 1 || action == AdapterRollback && adapter.rollbackCalls != 1 {
				t.Fatalf("backup calls = %d, rollback calls = %d", adapter.backupCalls, adapter.rollbackCalls)
			}
		})
	}
}

func TestServeAdapterMapsRawErrorsToSafeCodes(t *testing.T) {
	project := testProjectContext(t, validManifest())
	adapter := &testAdapter{configureErr: errors.New("failed while handling private-secret-value")}
	factory := func(ProjectContext) (SecretStore, error) { return newMemorySecretStore(), nil }
	response := serveRequest(t, context.Background(), adapter, factory, AdapterRequest{
		Version: AdapterProtocolVersion,
		Action:  AdapterConfigure,
		Project: project,
		Values:  SetupValues{"DATABASE_URL": {Action: SetupSet, Value: "private-secret-value"}},
	})
	if response.ErrorCode != "operation_failed" {
		t.Fatalf("response error_code = %q, want operation_failed", response.ErrorCode)
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-secret-value") || strings.Contains(string(encoded), "failed while handling") {
		t.Fatalf("adapter response leaked raw error or value: %s", encoded)
	}
}

func TestServeAdapterRejectsMismatchedAdapterAndMalformedRequest(t *testing.T) {
	project := testProjectContext(t, validManifest())
	adapter := &testAdapter{adapterID: "different"}
	factory := func(ProjectContext) (SecretStore, error) { return newMemorySecretStore(), nil }
	response := serveRequest(t, context.Background(), adapter, factory, AdapterRequest{
		Version: AdapterProtocolVersion,
		Action:  AdapterReadiness,
		Project: project,
	})
	if response.ErrorCode != "adapter_id_mismatch" {
		t.Fatalf("mismatched adapter error_code = %q", response.ErrorCode)
	}

	var output strings.Builder
	if err := ServeAdapter(context.Background(), adapter, factory, strings.NewReader("not json"), &output); err != nil {
		t.Fatalf("ServeAdapter() error = %v", err)
	}
	malformed, err := decodeAdapterResponse([]byte(output.String()))
	if err != nil || malformed.ErrorCode != "invalid_request" {
		t.Fatalf("malformed request response = %+v, error = %v", malformed, err)
	}
}

func TestCommandAdapterClientUsesFixedAdapterNameAndReportsMissingAdapter(t *testing.T) {
	project := testProjectContext(t, validManifest())
	var lookedUp string
	client := CommandAdapterClient{LookPath: func(name string) (string, error) {
		lookedUp = name
		return "", errors.New("not found")
	}}
	_, err := client.Call(context.Background(), AdapterRequest{Version: AdapterProtocolVersion, Action: AdapterReadiness, Project: project})
	if err == nil || lookedUp != "nexssp-adapter-sample" || !strings.Contains(err.Error(), "expected nexssp-adapter-sample") {
		t.Fatalf("Call() lookup=%q error=%v", lookedUp, err)
	}
}

func serveRequest(t *testing.T, ctx context.Context, adapter Adapter, factory SecretStoreFactory, request AdapterRequest) AdapterResponse {
	t.Helper()
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if err := ServeAdapter(ctx, adapter, factory, strings.NewReader(string(encoded)), &output); err != nil {
		t.Fatalf("ServeAdapter() error = %v", err)
	}
	response, err := decodeAdapterResponse([]byte(output.String()))
	if err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	return response
}

type testAdapter struct {
	adapterID      string
	configured     bool
	configureErr   error
	configureCalls int
	deployCalls    int
}

type lifecycleTestAdapter struct {
	*testAdapter
	backupCalls   int
	rollbackCalls int
}

func (adapter *lifecycleTestAdapter) Backup(context.Context, ProjectContext, SecretStore) error {
	adapter.backupCalls++
	return nil
}

func (adapter *lifecycleTestAdapter) Rollback(context.Context, ProjectContext, SecretStore) error {
	adapter.rollbackCalls++
	return nil
}

func (adapter *testAdapter) ID() string {
	if adapter.adapterID != "" {
		return adapter.adapterID
	}
	return "sample"
}

func (adapter *testAdapter) Configure(ctx context.Context, _ ProjectContext, values SetupValues, secrets SecretStore) error {
	adapter.configureCalls++
	if adapter.configureErr != nil {
		return adapter.configureErr
	}
	input := values["DATABASE_URL"]
	switch input.Action {
	case SetupSet:
		if err := secrets.Set(ctx, "DATABASE_URL", input.Value); err != nil {
			return err
		}
	case SetupClear:
		if err := secrets.Delete(ctx, "DATABASE_URL"); err != nil {
			return err
		}
	}
	adapter.configured = true
	return nil
}

func (adapter *testAdapter) Readiness(_ context.Context, _ ProjectContext, _ SecretStore) ([]Check, error) {
	status := CheckMissing
	if adapter.configured {
		status = CheckReady
	}
	return []Check{{ID: "DATABASE_URL", Status: status, Required: true}}, nil
}

func (adapter *testAdapter) Deploy(context.Context, ProjectContext, SecretStore) error {
	adapter.deployCalls++
	return nil
}

type memorySecretStore struct {
	values map[string]string
}

func newMemorySecretStore() *memorySecretStore {
	return &memorySecretStore{values: make(map[string]string)}
}

func (store *memorySecretStore) Get(_ context.Context, key string) (string, bool, error) {
	value, found := store.values[key]
	return value, found, nil
}

func (store *memorySecretStore) Set(_ context.Context, key, value string) error {
	store.values[key] = value
	return nil
}

func (store *memorySecretStore) Delete(_ context.Context, key string) error {
	delete(store.values, key)
	return nil
}

func TestAdapterResponseIsBounded(t *testing.T) {
	var output strings.Builder
	err := writeAdapterResponse(&output, AdapterResponse{
		Version:   AdapterProtocolVersion,
		ErrorCode: strings.Repeat("x", maxAdapterResponseSize),
	})
	if err != nil {
		t.Fatalf("writeAdapterResponse() error = %v", err)
	}
	if output.Len() > maxAdapterResponseSize {
		t.Fatalf("response size = %d, exceeds limit %d", output.Len(), maxAdapterResponseSize)
	}
	response, err := decodeAdapterResponse([]byte(output.String()))
	if err != nil || response.ErrorCode != "response_too_large" {
		t.Fatalf("bounded response = %+v, error = %v", response, err)
	}
}
