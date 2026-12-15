package core

import (
	"strings"
	"testing"
	"time"
)

func TestGenerateTypeScriptAPIEmitsFlatFilesAndTypedArrayResponses(t *testing.T) {
	report := &Report{
		Actions: []ActionContract{{
			Name:        "widgets.list",
			Scope:       "public",
			Method:      "GET",
			Path:        "/api/widgets",
			ResTypeName: "[]Widget",
			ResType:     TypeRef{Domain: "nflow", Package: "nflow", Name: "Widget"},
		}},
		Structs: map[string]StructDefinition{
			"nflow.Widget": {
				Name: "Widget", Package: "nflow", Domain: "nflow", Qualified: "nflow.Widget",
				Fields: []FieldContract{{Name: "Name", Key: "name", Type: "string", Required: true}},
			},
		},
	}

	files := GenerateTypeScriptAPI(report)
	if len(files) != 4 {
		t.Fatalf("generated %d API files, want 4", len(files))
	}
	contents := make(map[string]string, len(files))
	for _, file := range files {
		contents[file.Path] = string(file.Content)
	}
	for _, name := range []string{"client.ts", "types.ts", "endpoints.ts", "index.ts"} {
		if _, ok := contents[name]; !ok {
			t.Errorf("missing flat API output %q", name)
		}
	}
	for _, name := range []string{"_gen/api/endpoints.ts", "stores/index.ts", "api.ts"} {
		if _, ok := contents[name]; ok {
			t.Errorf("API-only output unexpectedly contains %q", name)
		}
	}
	if !strings.Contains(contents["endpoints.ts"], "widgetsList: (): Promise<Types.Widget[]> ") {
		t.Errorf("DTO array response was not emitted with a Types reference:\n%s", contents["endpoints.ts"])
	}
	if !strings.Contains(contents["types.ts"], "export interface Widget {") {
		t.Errorf("array element DTO was not included in types.ts:\n%s", contents["types.ts"])
	}
}

func TestGenerateEndpointsFileEmitsInspectorMetadata(t *testing.T) {
	report := &Report{Actions: []ActionContract{{
		Name:             "users.create",
		Description:      "Create a user",
		ReqTypeName:      "CreateUserReq",
		ResTypeName:      "User",
		Method:           "POST",
		Path:             "/api/users",
		Scope:            "public",
		RequiresAuth:     true,
		Roles:            []string{"admin"},
		Permissions:      []string{"users:create"},
		Features:         []string{"billing"},
		Tags:             []string{"users"},
		SDKMethodName:    "createUser",
		Node:             "users",
		RetryMax:         2,
		Timeout:          1500 * time.Millisecond,
		ConcurrencyLimit: 4,
		RateLimit:        "per-minute",
		CacheTTL:         30 * time.Second,
		Idempotent:       true,
		Deduplicated:     true,
		Coalesced:        true,
		SuccessStatus:    201,
		ReqFields: []FieldContract{{
			Name: "Email", Key: "email", Type: "string", Required: true,
			Validation: "required,email", RawTags: `json:"email" validate:"required,email"`,
		}},
		ResFields: []FieldContract{{Name: "ID", Key: "id", Type: "string", Required: true}},
	}}}
	generated := string(generateEndpointsFile(report, map[string]StructDefinition{}, map[string]bool{}))
	for _, want := range []string{
		`createUser: {"name":"users.create","methodName":"createUser"`,
		`"description":"Create a user"`,
		`"reqType":"CreateUserReq","resType":"User"`,
		`"requiresAuth":true,"requiredRoles":["admin"],"requiredPermissions":["users:create"],"requiredFeatures":["billing"],"tags":["users"]`,
		`"fields":[{"key":"email","type":"string","required":true,"label":"Email","validation":"required,email","raw_tags":"json:\"email\" validate:\"required,email\""}]`,
		`"resFields":[{"key":"id","type":"string","required":true,"label":"ID"}]`,
		`"retryMax":2,"timeoutMs":1500,"concurrencyLimit":4,"rateLimit":"per-minute","cacheTtlMs":30000,"idempotent":true`,
		`"node":"users","deduplicated":true,"coalesced":true,"successStatus":201`,
	} {
		if !strings.Contains(generated, want) {
			t.Errorf("generated endpoint metadata is missing %q:\n%s", want, generated)
		}
	}
}

func TestGenerateTypesFileEmitsSafeManifestZodContracts(t *testing.T) {
	fields := []FieldContract{
		{Key: "amount", Type: "number | string", Required: true, Zod: &ZodFieldConfig{Base: "number-or-string", Refinements: []ZodRefinement{{Kind: "min", Value: "1", Message: "minimum \"one\""}}}},
		{Key: "date", Type: "IsoDateTimeString", Required: true, Zod: &ZodFieldConfig{Base: "iso-datetime"}},
		{Key: "email", Type: "string", Nullable: true, Required: false, Zod: &ZodFieldConfig{AcceptEmptyString: true, Refinements: []ZodRefinement{{Kind: "email", Message: "valid email"}}}},
		{Key: "pattern", Type: "string", Required: true, Zod: &ZodFieldConfig{Refinements: []ZodRefinement{{Kind: "regex", Value: `a'); evil()//`, Message: `bad "value"`}}}},
		{Key: "optionalPattern", Type: "string", Required: false, Zod: &ZodFieldConfig{AcceptEmptyString: true, Refinements: []ZodRefinement{{Kind: "regex", Value: `^[a-z]+$`, Message: "valid slug"}}}},
	}
	reachable := map[string]StructDefinition{"x.Payload": {Name: "Payload", Package: "x", Qualified: "x.Payload", Fields: fields}}
	report := &Report{APIClientConfig: &APIClientConfig{ScalarAliases: []APIScalarAlias{{Name: "IsoDateTimeString", Type: "string"}}}}
	got := string(generateTypesFile(report, reachable, reachable, map[string]bool{}))
	for _, want := range []string{
		"export type IsoDateTimeString = string;",
		"z.union([z.number(), z.string()])",
		"z.string().refine(v => z.iso.datetime().safeParse(v).success)",
		`email: z.string().refine(v => z.email().safeParse(v).success, { message: "valid email" }).or(z.literal('')).nullable().optional()`,
		`optionalPattern: z.string().regex(new RegExp("^[a-z]+$"), { message: "valid slug" }).or(z.literal('')).optional()`,
		".nullable().optional()",
		"new RegExp(\"a'); evil()//\")",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("generated types missing %q:\n%s", want, got)
		}
	}
	for _, invalid := range []string{
		`z.string().or(z.literal('')).email(`,
		`z.string().or(z.literal('')).regex(`,
	} {
		if strings.Contains(got, invalid) {
			t.Errorf("generated types apply a refinement after the accept-empty union %q:\n%s", invalid, got)
		}
	}
	if strings.HasSuffix(got, "\n\n") {
		t.Error("generated types file has a trailing blank line")
	}
}

func TestGenerateTypesFileEmitsMercuryChatContractMetadata(t *testing.T) {
	modeDefault := "tool"
	reachable := map[string]StructDefinition{
		"manifest.MercuryTask": {
			Name: "MercuryTask", Package: "manifest", Qualified: "manifest.MercuryTask",
			Fields: []FieldContract{
				{Key: "mode", Type: "string", Required: true, Default: &modeDefault, Validation: "required,oneof=ask tool"},
				{Key: "active_tools", Type: "ToolCandidate[]", Required: false, Validation: "max=5,dive"},
			},
		},
		"manifest.ToolCandidate": {
			Name: "ToolCandidate", Package: "manifest", Qualified: "manifest.ToolCandidate",
			Fields: []FieldContract{{Key: "name", Type: "string", Required: true}},
		},
		"manifest.ChatStreamError": {
			Name: "ChatStreamError", Package: "manifest", Qualified: "manifest.ChatStreamError",
			Fields: []FieldContract{{Key: "error", Type: "ErrorKind", Required: true}},
		},
		"manifest.ChatStreamEvent": {
			Name: "ChatStreamEvent", Package: "manifest", Qualified: "manifest.ChatStreamEvent",
			Fields: []FieldContract{{Key: "type", Type: "string", Required: true, Validation: "oneof=activity token.delta done error"}},
		},
	}
	report := &Report{Structs: reachable}
	colliding, tsStructs := analyzeCollisions(reachable)
	got := string(generateTypesFile(report, reachable, tsStructs, colliding))
	for _, want := range []string{
		`import { ErrorKind } from './client';`,
		`mode?: "ask" | "tool";`,
		`mode: z.enum(["ask", "tool"]).default("tool"),`,
		`active_tools: z.array(z.lazy(() => ToolCandidateSchema)).max(5).optional(),`,
		`error: ErrorKind;`,
		`error: z.enum(ErrorKind),`,
		`type: "activity" | "token.delta" | "done" | "error";`,
		`type: z.enum(["activity", "token.delta", "done", "error"]),`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("generated contract types are missing %q:\n%s", want, got)
		}
	}
}

func TestGenerateTypesFileEmitsOneofForNamedStringEnums(t *testing.T) {
	reachable := map[string]StructDefinition{
		"core.ProductInput": {
			Name: "ProductInput", Package: "core", Domain: "core", Qualified: "core.ProductInput",
			Fields: []FieldContract{{
				Key: "annex15_status", Type: "Annex15Status", Required: false,
				Validation: "omitempty,oneof=UNKNOWN ANNEX_15 NOT_ANNEX_15",
			}},
		},
	}
	report := &Report{
		Structs: reachable,
		Enums: map[string]EnumDefinition{
			"core.Annex15Status": {
				TypeName: "Annex15Status", Package: "core", Domain: "core", Qualified: "core.Annex15Status",
				Values: []EnumValue{
					{ConstName: "Annex15Unknown", Value: "UNKNOWN"},
					{ConstName: "Annex15Included", Value: "ANNEX_15"},
					{ConstName: "Annex15NotIncluded", Value: "NOT_ANNEX_15"},
				},
			},
		},
	}
	colliding, tsStructs := analyzeCollisions(reachable)
	got := string(generateTypesFile(report, reachable, tsStructs, colliding))
	for _, want := range []string{
		`annex15_status?: "" | "UNKNOWN" | "ANNEX_15" | "NOT_ANNEX_15";`,
		`annex15_status: z.enum(["UNKNOWN", "ANNEX_15", "NOT_ANNEX_15"]).or(z.literal('')).optional(),`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("generated named-enum contract is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "unmapped validator rules on \"annex15_status\"") {
		t.Errorf("named string enum's oneof rule remained unmapped:\n%s", got)
	}
}

func TestGenerateEndpointsFileEmitsTypedNDJSONStreamingMethod(t *testing.T) {
	report := &Report{
		Actions: []ActionContract{{
			Name: "chat.stream", SDKMethodName: "streamChat", Scope: "public", Method: "POST",
			Path: "/api/chat", ReqTypeName: "ChatRequest", ResTypeName: "ChatStreamEvent", Streaming: true,
			ReqType: TypeRef{Package: "chat", Name: "ChatRequest"}, ResType: TypeRef{Package: "chat", Name: "ChatStreamEvent"},
		}},
		Structs: map[string]StructDefinition{
			"chat.ChatRequest": {
				Name: "ChatRequest", Package: "chat", Qualified: "chat.ChatRequest",
				Fields: []FieldContract{{Key: "task", Type: "string", Required: true}, {Key: "stream", Type: "boolean"}},
			},
			"chat.ChatStreamEvent": {
				Name: "ChatStreamEvent", Package: "chat", Qualified: "chat.ChatStreamEvent",
				Fields: []FieldContract{{Key: "type", Type: "string", Required: true}, {Key: "delta", Type: "string"}},
			},
		},
	}
	colliding, tsStructs := analyzeCollisions(report.Structs)
	generated := string(generateEndpointsFile(report, tsStructs, colliding))
	for _, want := range []string{
		"_streamFetcher",
		"import type { NDJSONStreamOptions } from './client';",
		`"streaming":true`,
		"streamChat: (req: Types.ChatRequestInput, options?: NDJSONStreamOptions<Types.ChatStreamEvent>): Promise<void>",
		"Types.ChatRequestInputSchema.parse(req ?? {});",
		`_streamFetcher<Types.ChatStreamEvent>({ method: 'POST', path: resolvePathOnly("/api/chat", req), body: req, ...(options ?? {}) });`,
	} {
		if !strings.Contains(generated, want) {
			t.Errorf("generated stream endpoint is missing %q:\n%s", want, generated)
		}
	}
}

func TestGenerateEndpointsFileEscapesRoutePathLiteralsAcrossTransports(t *testing.T) {
	const routePath = "/api/it's/\"quoted"
	report := &Report{Actions: []ActionContract{
		{Name: "widgets.list", Scope: "public", Method: "GET", Path: routePath, ResTypeName: "string"},
		{Name: "files.download", Scope: "public", Method: "GET", Path: routePath, ReqTypeName: "DownloadRequest", ResTypeName: "[]byte", BlobResponse: true},
		{Name: "files.upload", Scope: "public", Method: "POST", Path: routePath, ReqTypeName: "UploadRequest", ResTypeName: "string", Multipart: true},
		{Name: "chat.stream", Scope: "public", Method: "POST", Path: routePath, ReqTypeName: "ChatRequest", ResTypeName: "ChatEvent", Streaming: true},
	}}

	generated := string(generateEndpointsFile(report, map[string]StructDefinition{}, map[string]bool{}))
	quotedPath := `"/api/it's/\"quoted"`
	for _, want := range []string{
		"path: " + quotedPath,
		"resolvePath(" + quotedPath + ", req)",
		"resolvePathOnly(" + quotedPath + ", req)",
	} {
		if !strings.Contains(generated, want) {
			t.Errorf("generated endpoints are missing safely quoted route literal %q:\n%s", want, generated)
		}
	}
	if strings.Contains(generated, `'/api/it's/`) {
		t.Fatalf("generated endpoints contain an unsafe single-quoted route literal:\n%s", generated)
	}
}

func TestEmitStreamStoreEscapesRoutePathLiteral(t *testing.T) {
	const routePath = "/api/it's/\"quoted"
	generated := string(emitStreamStore(
		ActionContract{Name: "events.stream", Path: routePath, ResTypeName: "Event"},
		&Report{Structs: map[string]StructDefinition{}},
		map[string]bool{},
	))
	if !strings.Contains(generated, `url: "/api/it's/\"quoted",`) {
		t.Fatalf("stream store URL is not safely quoted:\n%s", generated)
	}
}

func TestGenerateClientFileSupportsCatchAllPathParameters(t *testing.T) {
	generated := string(generateClientFile())
	for _, want := range []string{
		`const wildcardPlaceholder = "{" + key + "...}";`,
		`rawValue.split("/").map(encodeURIComponent).join("/")`,
		`resolvePathParameter(resolved, key, val, encode)`,
		`function resolvePathOnlyWithEncoding(pattern: string, params: unknown, encode: boolean): string`,
	} {
		if !strings.Contains(generated, want) {
			t.Errorf("generated client is missing catch-all path support %q", want)
		}
	}
	if got := strings.Count(generated, `resolvePathParameter(resolved, key, val, encode)`); got != 2 {
		t.Errorf("catch-all resolver is used %d times, want query and body resolver use", got)
	}
}

func TestGenerateTypeScriptAPIMapsDurationScalarToNumber(t *testing.T) {
	report := &Report{Actions: []ActionContract{{
		Name: "timers.create", Scope: "public", Method: "POST", Path: "/api/timers",
		ReqTypeName: "duration", ResTypeName: "duration",
	}}}
	var endpoints string
	for _, file := range GenerateTypeScriptAPI(report) {
		if file.Path == "endpoints.ts" {
			endpoints = string(file.Content)
			break
		}
	}
	if !strings.Contains(endpoints, "timersCreate: (req: number): Promise<number>") {
		t.Fatalf("duration scalar was not emitted as number:\n%s", endpoints)
	}
}
