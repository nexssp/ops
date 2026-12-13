package core

import (
	"strings"
	"testing"
)

func TestValidatePublicAPIAllowsSafeRecordAndRejectsOtherUntypedFields(t *testing.T) {
	report := &Report{
		Actions: []ActionContract{{
			Name: "records.create", Scope: "public", Method: "POST", Path: "/records",
			ReqTypeName: "CreateRequest", ResTypeName: "CreateResponse",
		}},
		Structs: map[string]StructDefinition{
			"records.CreateRequest": {
				Name: "CreateRequest", Package: "records", Qualified: "records.CreateRequest", SourceFile: "records/types.go",
				Fields: []FieldContract{
					{Key: "metadata", Type: "Record<string, unknown>"},
					{Key: "metadataList", Type: "Record<string, unknown>[]"},
					{Key: "nestedMetadata", Type: "Record<string, Record<string, unknown>>"},
					{Key: "metadataOrName", Type: "Record<string, unknown> | string"},
					{Key: "unsafe", Type: "unknown"},
				},
			},
			"records.CreateResponse": {
				Name: "CreateResponse", Package: "records", Qualified: "records.CreateResponse",
				Fields: []FieldContract{{Key: "id", Type: "string"}},
			},
		},
	}

	diagnostics := ValidatePublicAPI(report)
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Message, "records.CreateRequest.unsafe") {
		t.Fatalf("diagnostics = %+v; want only arbitrary unknown rejected", diagnostics)
	}
	if diagnostics[0].Rule != "sdk/public-contract" || diagnostics[0].File != "records/types.go" {
		t.Fatalf("diagnostic = %+v; want public-contract rule and source file", diagnostics[0])
	}
}

func TestValidatePublicAPIRejectsMissingResponseEvenWhenForced(t *testing.T) {
	// Force is deliberately not an input to this validator: it cannot make an
	// absent public response contract safe to publish.
	report := &Report{Actions: []ActionContract{{
		Name: "records.list", Scope: "public", Method: "GET", Path: "/records",
		ReqTypeName: "", ResTypeName: "",
	}}, Structs: map[string]StructDefinition{}}

	diagnostics := ValidatePublicAPI(report)
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Message, "untyped response contract") {
		t.Fatalf("diagnostics = %+v; want a non-bypassable response contract error", diagnostics)
	}
}

func TestValidatePublicAPIAllowsArgumentFreeQueryRequest(t *testing.T) {
	report := &Report{
		Actions: []ActionContract{{
			Name: "records.list", Scope: "public", Method: "GET", Path: "/records",
			ReqTypeName: "", ResTypeName: "ListResponse",
		}},
		Structs: map[string]StructDefinition{
			"records.ListResponse": {
				Name: "ListResponse", Package: "records", Qualified: "records.ListResponse",
				Fields: []FieldContract{{Key: "items", Type: "string[]"}},
			},
		},
	}

	if diagnostics := ValidatePublicAPI(report); len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics for a bodyless GET: %+v", diagnostics)
	}
}

func TestValidatePublicAPIStillChecksRawBlobRequestDTO(t *testing.T) {
	report := &Report{
		Actions: []ActionContract{{
			Name: "reports.download", Scope: "public", Method: "GET", Path: "/reports/{id}/pdf",
			ReqTypeName: "DownloadRequest", ResTypeName: "[]byte", Raw: true, BlobResponse: true,
		}},
		Structs: map[string]StructDefinition{
			"reports.DownloadRequest": {
				Name: "DownloadRequest", Package: "reports", Qualified: "reports.DownloadRequest",
				Fields: []FieldContract{{Key: "filter", Type: "Record<string, unknown>"}},
			},
		},
	}

	diagnostics := ValidatePublicAPI(report)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; safe Record should be accepted for a raw blob request", diagnostics)
	}
}

func TestValidatePublicAPIChecksStreamingRequestAndEventDTOs(t *testing.T) {
	report := &Report{
		Actions: []ActionContract{{
			Name: "chat.stream", Scope: "public", Method: "POST", Path: "/api/chat",
			ReqTypeName: "ChatRequest", ResTypeName: "ChatEvent", Streaming: true,
		}},
		Structs: map[string]StructDefinition{
			"chat.ChatRequest": {
				Name: "ChatRequest", Package: "chat", Qualified: "chat.ChatRequest",
				Fields: []FieldContract{{Key: "task", Type: "string"}},
			},
			"chat.ChatEvent": {
				Name: "ChatEvent", Package: "chat", Qualified: "chat.ChatEvent",
				Fields: []FieldContract{{Key: "type", Type: "string"}},
			},
		},
	}
	if diagnostics := ValidatePublicAPI(report); len(diagnostics) != 0 {
		t.Fatalf("valid streaming contracts produced diagnostics: %+v", diagnostics)
	}

	report.Structs["chat.ChatEvent"] = StructDefinition{
		Name: "ChatEvent", Package: "chat", Qualified: "chat.ChatEvent",
		Fields: []FieldContract{{Key: "extension", Type: "unknown"}},
	}
	diagnostics := ValidatePublicAPI(report)
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Message, "ChatEvent.extension") {
		t.Fatalf("diagnostics = %+v; want streaming event DTO's unsupported field rejected", diagnostics)
	}
}

func TestValidatePublicAPIRejectsDuplicateGeneratedMethodNames(t *testing.T) {
	report := &Report{Actions: []ActionContract{
		{Name: "records.get", SDKMethodName: "fetchRecord", Scope: "public", Method: "GET", Path: "/records/{id}", ResTypeName: "string"},
		{Name: "records.fetch", SDKMethodName: "fetchRecord", Scope: "public", Method: "GET", Path: "/records/search", ResTypeName: "string"},
	}}
	diagnostics := ValidatePublicAPI(report)
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Message, "SDK method name fetchRecord is also used by records.get") {
		t.Fatalf("diagnostics = %+v; want a public SDK name collision", diagnostics)
	}
}
