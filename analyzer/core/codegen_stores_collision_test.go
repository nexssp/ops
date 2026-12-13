package core

import (
	"strings"
	"testing"
)

func TestGeneratedFormAndStreamStoresUseCollisionAwareTypeNames(t *testing.T) {
	requestA := StructDefinition{
		Name: "CreateRequest", Package: "alpha", Domain: "alpha", Qualified: "alpha.CreateRequest",
		Fields: []FieldContract{{Key: "name", Type: "string", Required: true}},
	}
	requestB := StructDefinition{
		Name: "CreateRequest", Package: "beta", Domain: "beta", Qualified: "beta.CreateRequest",
		Fields: []FieldContract{{Key: "title", Type: "string", Required: true}},
	}
	eventA := StructDefinition{
		Name: "StreamEvent", Package: "gamma", Domain: "gamma", Qualified: "gamma.StreamEvent",
		Fields: []FieldContract{{Key: "kind", Type: "string", Required: true}},
	}
	eventB := StructDefinition{
		Name: "StreamEvent", Package: "delta", Domain: "delta", Qualified: "delta.StreamEvent",
		Fields: []FieldContract{{Key: "data", Type: "string", Required: true}},
	}
	report := &Report{
		Actions: []ActionContract{
			{
				Name: "uploads.submit", Scope: "public", Method: "POST", Path: "/uploads",
				ReqTypeName: "CreateRequest", ReqType: TypeRef{Package: "alpha", Name: "CreateRequest"}, ResTypeName: "string",
			},
			{
				Name: "events.stream", Scope: "public", Method: "GET", Path: "/events",
				ResTypeName: "StreamEvent", ResType: TypeRef{Package: "gamma", Name: "StreamEvent"}, Streaming: true,
			},
		},
		Structs: map[string]StructDefinition{
			"alpha.CreateRequest": requestA,
			"beta.CreateRequest":  requestB,
			"gamma.StreamEvent":   eventA,
			"delta.StreamEvent":   eventB,
		},
	}
	colliding, _ := analyzeCollisions(report.Structs)

	var form, stream string
	for _, file := range generateStoreFiles(report, colliding) {
		switch file.Path {
		case "_gen/stores/forms/uploads-submit.svelte.ts":
			form = string(file.Content)
		case "_gen/stores/streams/events-stream.svelte.ts":
			stream = string(file.Content)
		}
	}
	for _, want := range []string{
		"const initialUploadsSubmit: Types.AlphaCreateRequest = {",
		"schema:  Types.AlphaCreateRequestSchema,",
	} {
		if !strings.Contains(form, want) {
			t.Errorf("form store is missing collision-aware type %q:\n%s", want, form)
		}
	}
	for _, want := range []string{
		"import type { GammaStreamEvent } from '#lib/_gen/api/types.js';",
		"createStreamStore<GammaStreamEvent>",
	} {
		if !strings.Contains(stream, want) {
			t.Errorf("stream store is missing collision-aware type %q:\n%s", want, stream)
		}
	}
}
