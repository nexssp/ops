package analyzer_test

import (
	"strings"
	"testing"

	"github.com/nexssp/ops/analyzer"
	"github.com/nexssp/ops/analyzer/core"
)

func TestNFlowBoundarySchemasDrivePublicTypesWithoutGoFallback(t *testing.T) {
	root := t.TempDir()
	writeGo(t, root, "catalog/actions.go", `package catalog
import (
  "context"
  "github.com/nexssp/kernel/action"
)
type GoCreateRequest struct { Legacy string `+"`json:\"legacy\"`"+` }
type GoCreateResponse struct { LegacyID string `+"`json:\"legacy_id\"`"+` }
type GoListRequest struct { LegacyFilter string `+"`json:\"legacy_filter\"`"+` }
type GoListResponse struct { LegacyItems []string `+"`json:\"legacy_items\"`"+` }
func Create() action.AnyAction {
  return action.New("catalog.create", func(context.Context, GoCreateRequest) (GoCreateResponse, error) {
    return GoCreateResponse{}, nil
  }).Build()
}
func List() action.AnyAction {
  return action.New("catalog.list", func(context.Context, GoListRequest) (GoListResponse, error) {
    return GoListResponse{}, nil
  }).Build()
}
`)
	writeFlow(t, root, "routes.nflow", `@schema PublicDetail {
  Score int `+"`json:\"score\" validate:\"gte=0\"`"+`
}
@schema PublicCreateRequest {
  Name string `+"`json:\"name\" validate:\"required\"`"+`
  Detail PublicDetail `+"`json:\"detail\" validate:\"required\"`"+`
  Note *string `+"`json:\"note,omitempty\"`"+`
}
@schema PublicCreateResponse {
  ID string `+"`json:\"id\" validate:\"required\"`"+`
  Detail PublicDetail `+"`json:\"detail\" validate:\"required\"`"+`
}
@schema PublicListResponse {
  Items []PublicDetail `+"`json:\"items\" validate:\"required,dive\"`"+`
}
@pipeline catalog_create :route="POST /api/catalog" :request-schema=PublicCreateRequest :response-schema=PublicCreateResponse
  { name: .name, detail: .detail } -> catalog.create
@end
@pipeline catalog_list :route="GET /api/catalog" :response-schema=PublicListResponse
  {} -> catalog.list
@end
`)

	report, err := analyzer.Analyze(root)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Stats.ErrorCount != 0 {
		t.Fatalf("unexpected analyzer diagnostics: %+v", report.Diagnostics)
	}
	var create, list *analyzer.ActionContract
	for i := range report.Actions {
		switch report.Actions[i].Name {
		case "catalog.create":
			create = &report.Actions[i]
		case "catalog.list":
			list = &report.Actions[i]
		}
	}
	if create == nil || list == nil {
		t.Fatalf("NFlow route actions missing: %+v", report.Actions)
	}
	if !create.FlowSchemaDriven || create.ReqSchemaName != "PublicCreateRequest" || create.ResSchemaName != "PublicCreateResponse" {
		t.Errorf("create boundary schema binding = %+v", create)
	}
	if create.ReqTypeName != "PublicCreateRequest" || create.ResTypeName != "PublicCreateResponse" {
		t.Errorf("create Go types were not replaced by NFlow schemas: req=%q res=%q", create.ReqTypeName, create.ResTypeName)
	}
	if !list.FlowSchemaDriven || list.ReqSchemaName != "" || list.ReqTypeName != "" || len(list.ReqFields) != 0 {
		t.Errorf("schema-less GET request was inferred from its Go action: %+v", list)
	}
	if list.ResTypeName != "PublicListResponse" {
		t.Errorf("list response schema = %q, want PublicListResponse", list.ResTypeName)
	}
	if _, ok := report.Structs["nflow.PublicCreateRequest"]; !ok {
		t.Fatal("Flow request schema is missing from the returned report's Structs")
	}
	if len(create.ReqFields) != 3 || len(create.ResFields) != 2 {
		t.Errorf("Flow request/response fields were not correlated: request=%+v response=%+v", create.ReqFields, create.ResFields)
	}

	files := generatedByName(analyzer.GenerateTypeScriptAPISDK(report))
	types := string(files["_gen/api/types.ts"])
	endpoints := string(files["_gen/api/endpoints.ts"])
	if !strings.Contains(types, "export interface PublicCreateRequest") || !strings.Contains(types, "name: string;") {
		t.Errorf("NFlow request schema missing from generated types:\n%s", types)
	}
	if !strings.Contains(types, "detail: PublicDetail;") || !strings.Contains(types, "export interface PublicDetail") {
		t.Errorf("nested NFlow schema was not emitted recursively:\n%s", types)
	}
	if !strings.Contains(types, "note?: string | null;") {
		t.Errorf("NFlow pointer optionality/nullability was lost:\n%s", types)
	}
	if strings.Contains(types, "GoCreateRequest") || strings.Contains(types, "GoCreateResponse") || strings.Contains(types, "GoListRequest") || strings.Contains(types, "GoListResponse") {
		t.Errorf("Go-AST DTO leaked into schema-driven public types:\n%s", types)
	}
	if strings.Contains(types, "unknown") || strings.Contains(types, "z.unknown()") {
		t.Errorf("generated schema types contain an unknown fallback:\n%s", types)
	}
	if !strings.Contains(endpoints, "catalogCreate: (req: Types.PublicCreateRequest): Promise<Types.PublicCreateResponse>") {
		t.Errorf("create endpoint signature is not strongly schema-typed:\n%s", endpoints)
	}
	if !strings.Contains(endpoints, "catalogList: (): Promise<Types.PublicListResponse>") {
		t.Errorf("request-none GET endpoint did not retain its no-argument semantics:\n%s", endpoints)
	}
	if strings.Contains(endpoints, "Types.GoListRequest") || strings.Contains(endpoints, "Types.GoListResponse") {
		t.Errorf("Go DTO fallback leaked into NFlow endpoint signatures:\n%s", endpoints)
	}
	directCoreFiles := generatedByName(core.GenerateTypeScriptSDK(report))
	directCoreTypes := string(directCoreFiles["_gen/api/types.ts"])
	directCoreEndpoints := string(directCoreFiles["_gen/api/endpoints.ts"])
	if !strings.Contains(directCoreTypes, "export interface PublicCreateRequest") || !strings.Contains(directCoreEndpoints, "Types.PublicCreateRequest") {
		t.Errorf("direct core SDK generation dropped Flow DTOs or action types:\ntypes:\n%s\nendpoints:\n%s", directCoreTypes, directCoreEndpoints)
	}
	second := generatedByName(analyzer.GenerateTypeScriptAPISDK(report))
	for path, content := range files {
		if string(second[path]) != string(content) {
			t.Errorf("repeated generation changed %s", path)
		}
	}
}

func TestNFlowBoundarySchemaRejectsUntypedPublicField(t *testing.T) {
	root := t.TempDir()
	writeFlow(t, root, "routes.nflow", `@schema BadPublicResponse {
  Payload any `+"`json:\"payload\"`"+`
}
@pipeline bad :route="GET /api/bad" :response-schema=BadPublicResponse
  runtime.noop
@end
`)
	report, err := analyzer.Analyze(root)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Stats.ErrorCount == 0 {
		t.Fatalf("an untyped public field was silently accepted: %+v", report.FlowSchemas)
	}
	found := false
	for _, diagnostic := range report.Diagnostics {
		found = found || strings.Contains(diagnostic.Message, "untyped schema value")
	}
	if !found {
		t.Fatalf("diagnostics = %+v; want an explicit untyped-field error", report.Diagnostics)
	}
}

func TestNFlowSchemaRequiredMarkerDrivesGeneratedTypeScriptAndZod(t *testing.T) {
	root := t.TempDir()
	writeFlow(t, root, "requiredness.nflow", `@schema RequestRequiredness {
	Title! string `+"`json:\"title\"`"+`
	Enabled! bool `+"`json:\"enabled\"`"+`
	Optional bool `+"`json:\"optional\"`"+`
}
@schema ResponseRequiredness {
	Explicit! bool `+"`json:\"explicit,omitempty\"`"+`
}
@pipeline requiredness :route="POST /api/requiredness" :request-schema=RequestRequiredness :response-schema=ResponseRequiredness
	runtime.noop
@end
`)

	report, err := analyzer.Analyze(root)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Stats.ErrorCount != 0 {
		t.Fatalf("unexpected analyzer diagnostics: %+v", report.Diagnostics)
	}

	request, ok := report.Structs["nflow.RequestRequiredness"]
	if !ok {
		t.Fatal("NFlow request schema is missing from the returned report's Structs")
	}
	if len(request.Fields) != 3 || !request.Fields[0].Required || !request.Fields[1].Required || request.Fields[2].Required {
		t.Fatalf("request schema requiredness = %+v; want title/enabled required and optional optional", request.Fields)
	}
	response, ok := report.Structs["nflow.ResponseRequiredness"]
	if !ok {
		t.Fatal("NFlow response schema is missing from the returned report's Structs")
	}
	if len(response.Fields) != 1 || !response.Fields[0].Required {
		t.Fatalf("response schema requiredness = %+v; want explicit required despite omitempty", response.Fields)
	}

	types := string(generatedByName(analyzer.GenerateTypeScriptAPISDK(report))["_gen/api/types.ts"])
	for _, want := range []string{
		"export interface RequestRequiredness {",
		"export interface ResponseRequiredness {",
		"title: string;",
		"enabled: boolean;",
		"optional?: boolean;",
		"explicit: boolean;",
		"title: z.string(),",
		"enabled: z.boolean(),",
		"optional: z.boolean().optional(),",
		"explicit: z.boolean(),",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("generated types.ts missing %q:\n%s", want, types)
		}
	}
}

func TestNFlowRequiredGETAndDELETEQueryArgumentsStayRequiredInGeneratedSDK(t *testing.T) {
	root := t.TempDir()
	writeFlow(t, root, "query-requiredness.nflow", `@schema WidgetListQuery {
	Status! string `+"`json:\"status\"`"+`
	Page int `+"`json:\"page\"`"+`
	Limit int `+"`json:\"limit\"`"+`
}
@schema WidgetDeleteQuery {
	Confirmed! bool `+"`json:\"confirmed\"`"+`
	Reason! string `+"`json:\"reason\"`"+`
	Limit int `+"`json:\"limit\"`"+`
}
@pipeline widgets_list :route="GET /api/widgets" :request-schema=WidgetListQuery :response-schema=string
	runtime.noop
@end
@pipeline widgets_delete :route="DELETE /api/widgets" :request-schema=WidgetDeleteQuery :response-schema=string
	runtime.noop
@end
`)

	report, err := analyzer.Analyze(root)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Stats.ErrorCount != 0 {
		t.Fatalf("unexpected analyzer diagnostics: %+v", report.Diagnostics)
	}

	for _, want := range []struct {
		name     string
		required []string
		optional []string
	}{
		{name: "widgets.list", required: []string{"status"}, optional: []string{"page", "limit"}},
		{name: "widgets.delete", required: []string{"confirmed", "reason"}, optional: []string{"limit"}},
	} {
		var action *analyzer.ActionContract
		for i := range report.Actions {
			if report.Actions[i].Name == want.name {
				action = &report.Actions[i]
				break
			}
		}
		if action == nil {
			t.Fatalf("missing scanned action %q in %+v", want.name, report.Actions)
		}
		fields := make(map[string]bool, len(action.ReqFields))
		for _, field := range action.ReqFields {
			fields[field.Key] = field.Required
		}
		if len(fields) != len(want.required)+len(want.optional) {
			t.Fatalf("%s request fields = %+v", want.name, action.ReqFields)
		}
		for _, key := range want.required {
			if required, ok := fields[key]; !ok || !required {
				t.Errorf("%s query field %q required = %t (present=%t); want required", want.name, key, required, ok)
			}
		}
		for _, key := range want.optional {
			if required, ok := fields[key]; !ok || required {
				t.Errorf("%s query field %q required = %t (present=%t); want optional", want.name, key, required, ok)
			}
		}
	}

	files := generatedByName(analyzer.GenerateTypeScriptAPISDK(report))
	types := string(files["_gen/api/types.ts"])
	endpoints := string(files["_gen/api/endpoints.ts"])
	for _, want := range []string{
		`widgetsList: {"name":"widgets.list","methodName":"widgetsList","description":"","method":"GET","path":"/api/widgets","reqType":"WidgetListQuery","resType":"string"`,
		`widgetsDelete: {"name":"widgets.delete","methodName":"widgetsDelete","description":"","method":"DELETE","path":"/api/widgets","reqType":"WidgetDeleteQuery","resType":"string"`,
		`"key":"status","type":"string","required":true,"label":"Status"`,
		`"key":"page","type":"number","required":false,"label":"Page"`,
		`"key":"limit","type":"number","required":false,"label":"Limit"`,
		`"key":"confirmed","type":"boolean","required":true,"label":"Confirmed"`,
		`"key":"reason","type":"string","required":true,"label":"Reason"`,
		`widgetsList: (req: Types.WidgetListQuery): Promise<string>`,
		`widgetsDelete: (req: Types.WidgetDeleteQuery): Promise<string>`,
	} {
		if !strings.Contains(endpoints, want) {
			t.Errorf("generated endpoints missing %q:\n%s", want, endpoints)
		}
	}
	for _, want := range []string{
		"export interface WidgetListQuery {",
		"status: string;",
		"page?: number;",
		"limit?: number;",
		"export interface WidgetDeleteQuery {",
		"confirmed: boolean;",
		"reason: string;",
		"limit?: number;",
		"status: z.string(),",
		"page: z.number().optional(),",
		"limit: z.number().optional(),",
		"confirmed: z.boolean(),",
		"reason: z.string(),",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("generated types missing %q:\n%s", want, types)
		}
	}
	for _, unwanted := range []string{
		`widgetsList: (req?: Types.WidgetListQuery)`,
		`widgetsDelete: (req?: Types.WidgetDeleteQuery)`,
		"status?: string;",
		"confirmed?: boolean;",
		"reason?: string;",
	} {
		if strings.Contains(endpoints, unwanted) || strings.Contains(types, unwanted) {
			t.Errorf("generated output incorrectly marks a required query argument optional (%q):\nendpoints:\n%s\ntypes:\n%s", unwanted, endpoints, types)
		}
	}
}

func TestNFlowPointerCollectionElementsRemainNullableInTypesAndSchemas(t *testing.T) {
	root := t.TempDir()
	writeFlow(t, root, "pointer-collections.nflow", `@schema Item {
	Name! string `+"`json:\"name\"`"+`
}
@schema Request {
	Items! []*Item `+"`json:\"items\" validate:\"required,dive\"`"+`
	ByID map[string]*Item `+"`json:\"by_id\"`"+`
	Names []*string `+"`json:\"names\"`"+`
}
@schema Response {
	OK! bool `+"`json:\"ok\"`"+`
}
@pipeline pointer_collections :route="POST /api/pointer-collections" :request-schema=Request :response-schema=Response
	runtime.noop
@end
`)

	report, err := analyzer.Analyze(root)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Stats.ErrorCount != 0 {
		t.Fatalf("unexpected analyzer diagnostics: %+v", report.Diagnostics)
	}
	types := string(generatedByName(analyzer.GenerateTypeScriptAPISDK(report))["_gen/api/types.ts"])
	for _, want := range []string{
		"items: (Item | null)[];",
		"by_id?: Record<string, Item | null>;",
		"names?: (string | null)[];",
		"items: z.array(z.lazy(() => ItemSchema).nullable()),",
		"by_id: z.record(z.string(), z.lazy(() => ItemSchema).nullable()).optional(),",
		"names: z.array(z.string().nullable()).optional(),",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("generated pointer collection contract is missing %q:\n%s", want, types)
		}
	}
}
