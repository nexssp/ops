package core

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAnalyzeRequireAnyRoleBuilderMetadata(t *testing.T) {
	root := t.TempDir()
	source := `package api

import (
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/transport/thttp"
)

func Register() {
	_ = action.New[struct{}, struct{}]("admin.list", nil).
		RequireAnyRole("admin", "operator").
		Route(thttp.GET("/admin")).Build()
}
`
	if err := os.WriteFile(filepath.Join(root, "actions.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := AnalyzeGo(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Actions) != 1 {
		t.Fatalf("got %d actions, want 1: %#v", len(report.Actions), report.Actions)
	}
	if got, want := report.Actions[0].Roles, []string{"admin", "operator"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("roles = %#v, want %#v", got, want)
	}
}
