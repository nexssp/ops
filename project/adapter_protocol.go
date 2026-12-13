package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
)

const (
	AdapterProtocolVersion = 1
	maxAdapterRequestSize  = 4 << 20
	maxAdapterResponseSize = 1 << 20
)

// AdapterAction selects one explicit adapter operation.
type AdapterAction string

const (
	AdapterReadiness         AdapterAction = "readiness"
	AdapterConfigure         AdapterAction = "configure"
	AdapterDeploy            AdapterAction = "deploy"
	AdapterBackup            AdapterAction = "backup"
	AdapterRollback          AdapterAction = "rollback"
	AdapterEnvironmentUpdate AdapterAction = "environment_update"
	AdapterEnvironmentUndo   AdapterAction = "environment_undo"
)

// AdapterRequest is the single JSON message sent to an adapter process.
type AdapterRequest struct {
	Version int            `json:"version"`
	Action  AdapterAction  `json:"action"`
	Project ProjectContext `json:"project"`
	Values  SetupValues    `json:"values,omitempty"`
}

// AdapterResponse is the single JSON message returned by an adapter process.
// ErrorCode is deliberately a stable code, never an error string or secret.
type AdapterResponse struct {
	Version   int     `json:"version"`
	Checks    []Check `json:"checks,omitempty"`
	ErrorCode string  `json:"error_code,omitempty"`
}

// AdapterClient invokes a selected project adapter.
type AdapterClient interface {
	Call(ctx context.Context, request AdapterRequest) (AdapterResponse, error)
}

// CommandAdapterClient invokes a fixed executable name derived from the
// validated adapter ID. It never invokes a shell or a manifest-provided path.
type CommandAdapterClient struct {
	LookPath func(file string) (string, error)
}

var adapterErrorCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Call invokes nexssp-adapter-<id> from PATH with one bounded JSON request.
func (client CommandAdapterClient) Call(ctx context.Context, request AdapterRequest) (AdapterResponse, error) {
	if err := validateAdapterRequest(request); err != nil {
		return AdapterResponse{}, err
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return AdapterResponse{}, fmt.Errorf("encode adapter request: %w", err)
	}
	defer clear(payload)
	if len(payload) > maxAdapterRequestSize {
		return AdapterResponse{}, fmt.Errorf("adapter request exceeds the %d-byte limit", maxAdapterRequestSize)
	}

	lookup := client.LookPath
	if lookup == nil {
		lookup = exec.LookPath
	}
	name := "nexssp-adapter-" + request.Project.Manifest.OPS.Adapter
	path, err := lookup(name)
	if err != nil {
		return AdapterResponse{}, fmt.Errorf("no executable adapter found for %q (expected %s on PATH)", request.Project.Manifest.OPS.Adapter, name)
	}

	command := exec.CommandContext(ctx, path)
	command.Stdin = bytes.NewReader(payload)
	command.Stderr = io.Discard
	output := &limitedBuffer{limit: maxAdapterResponseSize}
	command.Stdout = output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return AdapterResponse{}, ctx.Err()
		}
		return AdapterResponse{}, fmt.Errorf("adapter %q process failed", request.Project.Manifest.OPS.Adapter)
	}
	response, err := decodeAdapterResponse(output.Bytes())
	if err != nil {
		return AdapterResponse{}, err
	}
	if response.Version != AdapterProtocolVersion {
		return AdapterResponse{}, fmt.Errorf("adapter %q returned unsupported protocol version %d", request.Project.Manifest.OPS.Adapter, response.Version)
	}
	if response.ErrorCode != "" {
		if !adapterErrorCodePattern.MatchString(response.ErrorCode) {
			return AdapterResponse{}, fmt.Errorf("adapter %q returned an invalid error code", request.Project.Manifest.OPS.Adapter)
		}
		return AdapterResponse{}, AdapterError{Code: response.ErrorCode}
	}
	if request.Action == AdapterReadiness {
		if err := ValidateChecks(request.Project.Manifest, response.Checks); err != nil {
			return AdapterResponse{}, fmt.Errorf("adapter %q returned invalid readiness data: %w", request.Project.Manifest.OPS.Adapter, err)
		}
	} else if len(response.Checks) != 0 {
		return AdapterResponse{}, fmt.Errorf("adapter %q returned unexpected checks for %s", request.Project.Manifest.OPS.Adapter, request.Action)
	}
	return response, nil
}

// SecretStoreFactory creates the platform store for a validated project.
type SecretStoreFactory func(ProjectContext) (SecretStore, error)

// NativeSecretStoreFactory is the default factory for adapter executables.
func NativeSecretStoreFactory(project ProjectContext) (SecretStore, error) {
	return NewNativeSecretStore(project)
}

// ServeAdapter reads one request, invokes adapter, and emits one bounded JSON
// response. Operation errors are mapped to stable codes; raw errors are never
// serialized or printed by this package.
func ServeAdapter(ctx context.Context, adapter Adapter, newSecretStore SecretStoreFactory, input io.Reader, output io.Writer) error {
	if adapter == nil {
		return fmt.Errorf("adapter is nil")
	}
	if newSecretStore == nil {
		newSecretStore = NativeSecretStoreFactory
	}
	request, err := decodeAdapterRequest(input)
	if err != nil {
		return writeAdapterResponse(output, AdapterResponse{Version: AdapterProtocolVersion, ErrorCode: "invalid_request"})
	}
	if err := validateAdapterRequest(request); err != nil {
		return writeAdapterResponse(output, AdapterResponse{Version: AdapterProtocolVersion, ErrorCode: "invalid_request"})
	}
	if adapter.ID() != request.Project.Manifest.OPS.Adapter {
		return writeAdapterResponse(output, AdapterResponse{Version: AdapterProtocolVersion, ErrorCode: "adapter_id_mismatch"})
	}
	secrets, err := newSecretStore(request.Project)
	if err != nil {
		return writeAdapterResponse(output, AdapterResponse{Version: AdapterProtocolVersion, ErrorCode: "secret_store_unavailable"})
	}

	response := AdapterResponse{Version: AdapterProtocolVersion}
	switch request.Action {
	case AdapterReadiness:
		response.Checks, err = adapter.Readiness(ctx, request.Project, secrets)
		if err == nil {
			err = ValidateChecks(request.Project.Manifest, response.Checks)
		}
	case AdapterConfigure:
		var checks []Check
		checks, err = adapter.Readiness(ctx, request.Project, secrets)
		if err == nil {
			err = ValidateSetupValues(request.Project.Manifest, request.Values, checks)
		}
		if err == nil {
			err = adapter.Configure(ctx, request.Project, request.Values, secrets)
		}
	case AdapterDeploy:
		var checks []Check
		checks, err = adapter.Readiness(ctx, request.Project, secrets)
		if err == nil {
			err = ValidateChecks(request.Project.Manifest, checks)
		}
		if err == nil && hasBlockingChecks(checks) {
			err = AdapterError{Code: "readiness_blocked"}
		}
		if err == nil {
			err = adapter.Deploy(ctx, request.Project, secrets)
		}
	case AdapterBackup, AdapterRollback:
		lifecycle, ok := adapter.(LifecycleAdapter)
		if err == nil && !ok {
			err = AdapterError{Code: "unsupported_action"}
		}
		if err == nil {
			if request.Action == AdapterBackup {
				err = lifecycle.Backup(ctx, request.Project, secrets)
			} else {
				err = lifecycle.Rollback(ctx, request.Project, secrets)
			}
		}
	case AdapterEnvironmentUpdate:
		var checks []Check
		checks, err = adapter.Readiness(ctx, request.Project, secrets)
		if err == nil {
			err = ValidateChecks(request.Project.Manifest, checks)
		}
		if err == nil && hasBlockingChecks(checks) {
			err = AdapterError{Code: "readiness_blocked"}
		}
		if err == nil {
			environment, supported := adapter.(EnvironmentAdapter)
			if !supported {
				err = AdapterError{Code: "unsupported_action"}
			} else {
				err = environment.UpdateEnvironment(ctx, request.Project, secrets)
			}
		}
	case AdapterEnvironmentUndo:
		environment, supported := adapter.(EnvironmentAdapter)
		if !supported {
			err = AdapterError{Code: "unsupported_action"}
		} else {
			err = environment.UndoEnvironment(ctx, request.Project, secrets)
		}
	default:
		err = AdapterError{Code: "unsupported_action"}
	}
	if err != nil {
		response.Checks = nil
		response.ErrorCode = publicAdapterErrorCode(err)
	}
	return writeAdapterResponse(output, response)
}

func validateAdapterRequest(request AdapterRequest) error {
	if request.Version != AdapterProtocolVersion {
		return fmt.Errorf("unsupported adapter protocol version %d", request.Version)
	}
	if err := request.Project.Validate(); err != nil {
		return err
	}
	if !adapterIDPattern.MatchString(request.Project.Manifest.OPS.Adapter) {
		return fmt.Errorf("invalid adapter id")
	}
	switch request.Action {
	case AdapterReadiness, AdapterDeploy, AdapterBackup, AdapterRollback, AdapterEnvironmentUpdate, AdapterEnvironmentUndo:
		if len(request.Values) != 0 {
			return fmt.Errorf("values are not allowed for %s", request.Action)
		}
	case AdapterConfigure:
		return ValidateSetupValues(request.Project.Manifest, request.Values, checksForKeepValidation(request.Project.Manifest))
	default:
		return fmt.Errorf("unsupported adapter action %q", request.Action)
	}
	return nil
}

// Checks used only to validate Configure request shape without asserting the
// current state. The server obtains and validates actual readiness before apply.
func checksForKeepValidation(manifest Manifest) []Check {
	checks := make([]Check, 0, len(manifest.OPS.Setup.Settings))
	for _, setting := range manifest.OPS.Setup.Settings {
		if setting.Required {
			checks = append(checks, Check{ID: setting.ID, Status: CheckReady, Required: true})
		}
	}
	return checks
}

func decodeAdapterRequest(input io.Reader) (AdapterRequest, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxAdapterRequestSize+1))
	if err != nil {
		return AdapterRequest{}, err
	}
	if len(data) > maxAdapterRequestSize {
		return AdapterRequest{}, fmt.Errorf("adapter request exceeds size limit")
	}
	defer clear(data)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var request AdapterRequest
	if err := decoder.Decode(&request); err != nil {
		return AdapterRequest{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return AdapterRequest{}, fmt.Errorf("multiple JSON messages are not supported")
		}
		return AdapterRequest{}, err
	}
	return request, nil
}

func decodeAdapterResponse(data []byte) (AdapterResponse, error) {
	if len(data) > maxAdapterResponseSize {
		return AdapterResponse{}, fmt.Errorf("adapter response exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var response AdapterResponse
	if err := decoder.Decode(&response); err != nil {
		return AdapterResponse{}, fmt.Errorf("decode adapter response")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return AdapterResponse{}, fmt.Errorf("adapter returned multiple or trailing JSON values")
	}
	return response, nil
}

func writeAdapterResponse(output io.Writer, response AdapterResponse) error {
	payload, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("encode adapter response: %w", err)
	}
	if len(payload)+1 > maxAdapterResponseSize {
		clear(payload)
		payload, err = json.Marshal(AdapterResponse{Version: AdapterProtocolVersion, ErrorCode: "response_too_large"})
		if err != nil {
			return fmt.Errorf("encode bounded adapter response: %w", err)
		}
	}
	payload = append(payload, '\n')
	defer clear(payload)
	written, err := output.Write(payload)
	if err != nil {
		return fmt.Errorf("write adapter response: %w", err)
	}
	if written != len(payload) {
		return io.ErrShortWrite
	}
	return nil
}

func publicAdapterErrorCode(err error) string {
	var adapterErr AdapterError
	if errors.As(err, &adapterErr) && adapterErrorCodePattern.MatchString(adapterErr.Code) {
		return adapterErr.Code
	}
	return "operation_failed"
}

func hasBlockingChecks(checks []Check) bool {
	for _, check := range checks {
		if check.Required && check.Status != CheckReady {
			return true
		}
	}
	return false
}

type limitedBuffer struct {
	data  []byte
	limit int
}

func (buffer *limitedBuffer) Write(data []byte) (int, error) {
	if len(buffer.data)+len(data) > buffer.limit {
		return 0, fmt.Errorf("buffer limit exceeded")
	}
	buffer.data = append(buffer.data, data...)
	return len(data), nil
}

func (buffer *limitedBuffer) Bytes() []byte {
	return buffer.data
}
