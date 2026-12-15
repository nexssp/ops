package core

import (
	"strings"
	"testing"
)

func TestMapFieldToZodNormalizesNumericValidatorValues(t *testing.T) {
	tests := []struct {
		name  string
		field FieldContract
		want  string
	}{
		{
			name:  "scalar number",
			field: FieldContract{Type: "number", Required: true, Validation: "min=1.50,max=1e2"},
			want:  "z.number().gte(1.5).lte(100)",
		},
		{
			name:  "optional zero number",
			field: FieldContract{Type: "number", Validation: "omitempty,min=2"},
			want:  "z.number().refine(v => v === 0 || v >= 2).optional()",
		},
		{
			name:  "array and element lengths",
			field: FieldContract{Type: "string[]", Required: true, Validation: "min=2,max=5,dive,min=1"},
			want:  "z.array(z.string().min(1)).min(2).max(5)",
		},
		{
			name:  "string lengths",
			field: FieldContract{Type: "string", Required: true, Validation: "min=2,max=5"},
			want:  "z.string().min(2).max(5)",
		},
		{
			name:  "manifest refinement",
			field: FieldContract{Type: "string", Required: true, Zod: &ZodFieldConfig{Refinements: []ZodRefinement{{Kind: "min", Value: "3.5"}}}},
			want:  "z.string().refine(v => typeof v === 'number' ? v >= 3.5 : v.length >= 3.5)",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, unknown := mapFieldToZod(test.field, nil, nil, nil, nil)
			if got != test.want {
				t.Fatalf("mapFieldToZod() = %q, want %q", got, test.want)
			}
			if len(unknown) != 0 {
				t.Fatalf("mapFieldToZod() unknown rules = %v, want none", unknown)
			}
		})
	}
}

func TestMapFieldToZodRejectsUnsafeOrNonFiniteNumericValues(t *testing.T) {
	for _, field := range []FieldContract{
		{Type: "number", Required: true, Validation: "min=1);evil()"},
		{Type: "number", Required: true, Validation: "max=NaN"},
		{Type: "string[]", Required: true, Validation: "min=1.5"},
		{Type: "string", Required: true, Validation: "len=-1"},
		{Type: "string", Required: true, Zod: &ZodFieldConfig{Refinements: []ZodRefinement{{Kind: "max", Value: "1e309"}}}},
	} {
		generated, unknown := mapFieldToZod(field, nil, nil, nil, nil)
		if len(unknown) == 0 {
			t.Errorf("mapFieldToZod(%+v) reported no unsupported numeric rule; generated %q", field, generated)
		}
		for _, unsafe := range []string{"evil", "NaN", "1e309", "1.5", "-1"} {
			if strings.Contains(generated, unsafe) {
				t.Errorf("generated Zod source %q contains rejected numeric value %q", generated, unsafe)
			}
		}
	}
}
