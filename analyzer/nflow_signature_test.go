package analyzer_test

import (
	"strings"
	"testing"

	"github.com/nexssp/ops/analyzer"
)

func TestNFlowTypedPipelineSignaturesDrivePublicSDKWithoutSchemaModifiers(t *testing.T) {
	root := t.TempDir()
	writeGo(t, root, "catalog/actions.go", `package catalog
import (
  "context"
  "github.com/nexssp/kernel/action"
)
type LegacyRequest struct { Legacy string `+"`json:\"legacy\"`"+` }
type LegacyResponse struct { LegacyID string `+"`json:\"legacy_id\"`"+` }
func Create() action.AnyAction {
  return action.New("catalog.create", func(context.Context, LegacyRequest) (LegacyResponse, error) {
    return LegacyResponse{}, nil
  }).Build()
}
`)
	writeFlow(t, root, "routes.nflow", `@schema PublicCreateRequest {
  Name! string `+"`json:\"name\" validate:\"min=1\"`"+`
}
@schema PublicCreateResponse {
  ID! string `+"`json:\"id\"`"+`
}
@schema PublicItem {
  ID! string `+"`json:\"id\"`"+`
}
@pipeline catalog_create(request: PublicCreateRequest): PublicCreateResponse :route="POST /api/catalog"
  { name: request.name } -> catalog.create
@end
@pipeline catalog_list(): []PublicItem :route="GET /api/catalog"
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
		t.Fatalf("signature-backed routes are missing: %+v", report.Actions)
	}
	if !create.FlowSchemaDriven || create.TypeSource != "nflow-signature" || create.ReqSchemaName != "PublicCreateRequest" || create.ResSchemaName != "PublicCreateResponse" {
		t.Errorf("typed signature contract = %+v", create)
	}
	if create.ReqTypeName != "PublicCreateRequest" || create.ResTypeName != "PublicCreateResponse" {
		t.Errorf("signature did not replace conflicting Go DTOs: request=%q response=%q", create.ReqTypeName, create.ResTypeName)
	}
	if len(create.ReqFields) != 1 || create.ReqFields[0].Key != "name" || !create.ReqFields[0].Required {
		t.Errorf("request fields were not derived from the signature schema: %+v", create.ReqFields)
	}
	if !list.FlowSchemaDriven || list.ReqTypeName != "" || list.ResTypeName != "[]PublicItem" {
		t.Errorf("bodyless typed-array contract = %+v", list)
	}

	files := generatedByName(analyzer.GenerateTypeScriptAPISDK(report))
	types := string(files["_gen/api/types.ts"])
	endpoints := string(files["_gen/api/endpoints.ts"])
	for _, want := range []string{
		"export interface PublicCreateRequest {",
		"name: string;",
		"export interface PublicCreateResponse {",
		"export interface PublicItem {",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("generated types.ts missing %q:\n%s", want, types)
		}
	}
	for _, want := range []string{
		"catalogCreate: (req: Types.PublicCreateRequest): Promise<Types.PublicCreateResponse>",
		"catalogList: (): Promise<Types.PublicItem[]>",
	} {
		if !strings.Contains(endpoints, want) {
			t.Errorf("generated endpoints missing %q:\n%s", want, endpoints)
		}
	}
	for _, unwanted := range []string{"LegacyRequest", "LegacyResponse", "legacy_id"} {
		if strings.Contains(types+endpoints, unwanted) {
			t.Errorf("Go DTO leaked into the signature-driven SDK (%q):\ntypes:\n%s\nendpoints:\n%s", unwanted, types, endpoints)
		}
	}
}

func TestNFlowSignatureAndSchemaModifiersMustAgree(t *testing.T) {
	root := t.TempDir()
	writeFlow(t, root, "routes.nflow", `@schema SignatureRequest {
  Name! string `+"`json:\"name\"`"+`
}
@schema ModifierRequest {
  Legacy! string `+"`json:\"legacy\"`"+`
}
@schema Response {
  OK! bool `+"`json:\"ok\"`"+`
}
@pipeline conflicting(request: SignatureRequest): Response :route="POST /api/conflicting" :request-schema=ModifierRequest :response-schema=Response
  runtime.noop
@end
`)

	report, err := analyzer.Analyze(root)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	found := false
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Rule == "nflow/signature-schema-conflict" && strings.Contains(diagnostic.Message, "SignatureRequest") && strings.Contains(diagnostic.Message, "ModifierRequest") {
			found = true
		}
	}
	if !found {
		t.Fatalf("diagnostics = %+v; want a clear conflict for duplicate route contracts", report.Diagnostics)
	}
}

func TestNFlowSignatureAndSchemaModifiersMustAgreeOnStrictness(t *testing.T) {
	tests := []struct {
		name          string
		pipeline      string
		wantSignature string
		wantModifier  string
	}{
		{
			name:          "request",
			pipeline:      `@pipeline strict_request(request: !Request): Response :route="POST /api/strict-request" :request-schema=Request :response-schema=Response`,
			wantSignature: `"!Request"`,
			wantModifier:  `"Request"`,
		},
		{
			name:          "response",
			pipeline:      `@pipeline strict_response(request: Request): !Response :route="POST /api/strict-response" :request-schema=Request :response-schema=Response`,
			wantSignature: `"!Response"`,
			wantModifier:  `"Response"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeFlow(t, root, "routes.nflow", `@schema Request {
  Name! string `+"`json:\"name\"`"+`
}
@schema Response {
  OK! bool `+"`json:\"ok\"`"+`
}
`+test.pipeline+`
  runtime.noop
@end
`)

			report, err := analyzer.Analyze(root)
			if err != nil {
				t.Fatalf("Analyze: %v", err)
			}
			for _, diagnostic := range report.Diagnostics {
				if diagnostic.Rule == "nflow/signature-schema-conflict" &&
					strings.Contains(diagnostic.Message, test.wantSignature) &&
					strings.Contains(diagnostic.Message, test.wantModifier) {
					return
				}
			}
			t.Fatalf("diagnostics = %+v; want a strictness conflict showing %s and %s", report.Diagnostics, test.wantSignature, test.wantModifier)
		})
	}
}
