package core

import (
	"strings"
	"testing"
)

func TestPublicAPIDetectsDuplicateEnumTypeNamesAndStopsGeneration(t *testing.T) {
	report := &Report{Enums: map[string]EnumDefinition{
		"alpha.Status": {
			TypeName: "Status", Package: "alpha", Qualified: "alpha.Status",
			Values: []EnumValue{{ConstName: "AlphaReady", Value: "ready"}},
		},
		"beta.Status": {
			TypeName: "Status", Package: "beta", Qualified: "beta.Status",
			Values: []EnumValue{{ConstName: "BetaReady", Value: "ready"}},
		},
	}}

	var found bool
	for _, diagnostic := range ValidatePublicAPI(report) {
		if diagnostic.Rule == "sdk/public-contract" && strings.Contains(diagnostic.Message, "enum type name is shared") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ValidatePublicAPI() did not report the enum collision: %+v", ValidatePublicAPI(report))
	}
	if files := GenerateTypeScriptAPI(report); len(files) != 0 {
		t.Fatalf("GenerateTypeScriptAPI() emitted %d files with colliding enum declarations", len(files))
	}
}

func TestCollidingEnumTypeNamesAreSortedAndIgnoreSameQualifiedDefinition(t *testing.T) {
	names := collidingEnumTypeNames(map[string]EnumDefinition{
		"a.Status": {TypeName: "Status", Qualified: "a.Status", Values: []EnumValue{{Value: "a"}}},
		"b.Status": {TypeName: "Status", Qualified: "b.Status", Values: []EnumValue{{Value: "b"}}},
		"c.State":  {TypeName: "State", Qualified: "c.State", Values: []EnumValue{{Value: "c"}}},
		"State":    {TypeName: "State", Qualified: "c.State", Values: []EnumValue{{Value: "c"}}},
	})
	if len(names) != 1 || names[0] != "Status" {
		t.Fatalf("collidingEnumTypeNames() = %v, want [Status]", names)
	}
}
