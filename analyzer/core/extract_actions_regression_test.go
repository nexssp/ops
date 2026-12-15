package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAnalyzeActionParsesTimeoutExpressionAndRejectsMultipleHTTPRoutes(t *testing.T) {
	root := t.TempDir()
	source := `package api

import (
	"time"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/transport/thttp"
)

func Register() {
	_ = action.New("routes.multi", nil).
		Timeout(5 * time.Second).
		Route(thttp.GET("/first"), thttp.POST("/second")).
		Build()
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
		t.Fatalf("AnalyzeGo() found %d actions, want 1", len(report.Actions))
	}
	action := report.Actions[0]
	if action.Timeout != 5*time.Second {
		t.Fatalf("Timeout = %s, want 5s", action.Timeout)
	}
	if len(action.Transports) != 2 {
		t.Fatalf("route transports = %+v, want both declared HTTP bindings retained", action.Transports)
	}

	var foundMultiplicity bool
	for _, diagnostic := range ValidatePublicAPI(report) {
		if strings.Contains(diagnostic.Message, "multiple distinct HTTP routes") {
			foundMultiplicity = true
			break
		}
	}
	if !foundMultiplicity {
		t.Fatalf("ValidatePublicAPI() did not reject the multi-route action: %+v", ValidatePublicAPI(report))
	}
	if files := GenerateTypeScriptAPI(report); len(files) != 0 {
		t.Fatalf("GenerateTypeScriptAPI() emitted %d files for an unsupported multi-route action", len(files))
	}
}

func TestHasMultipleHTTPRouteBindingsIgnoresNonHTTPTransportsAndDuplicates(t *testing.T) {
	if hasMultipleHTTPRouteBindings([]TransportBinding{
		{Kind: "http", Method: "GET", Path: "/items"},
		{Kind: "http", Method: "GET", Path: "/items"},
		{Kind: "nats-rpc", Subject: "items.get"},
	}) {
		t.Fatal("duplicate route metadata and a non-HTTP transport should not count as multiple HTTP routes")
	}
	if !hasMultipleHTTPRouteBindings([]TransportBinding{
		{Kind: "http", Method: "GET", Path: "/items"},
		{Kind: "http", Method: "POST", Path: "/items"},
	}) {
		t.Fatal("distinct HTTP routes were not detected")
	}
}
