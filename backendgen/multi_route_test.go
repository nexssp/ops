package backendgen

import (
	"strings"
	"testing"

	"github.com/nexssp/ops/analyzer"
)

func TestGenerateFromActionsRejectsMultipleHTTPTransports(t *testing.T) {
	actions := []analyzer.ActionContract{{
		Name: "items.multi", Method: "POST", Path: "/second", RouteSource: "go",
		Transports: []analyzer.TransportBinding{
			{Kind: "http", Method: "GET", Path: "/first"},
			{Kind: "http", Method: "POST", Path: "/second"},
		},
	}}
	if _, err := GenerateFromActions(actions, nil, Config{}); err == nil || !strings.Contains(err.Error(), "multiple distinct HTTP routes") {
		t.Fatalf("GenerateFromActions() error = %v, want explicit multiple-route rejection", err)
	}
}

func TestGenerateFromActionsAllowsOneHTTPAndOtherTransport(t *testing.T) {
	actions := []analyzer.ActionContract{{
		Name: "items.get", Method: "GET", Path: "/items", RouteSource: "go",
		Transports: []analyzer.TransportBinding{
			{Kind: "http", Method: "GET", Path: "/items"},
			{Kind: "nats-rpc", Subject: "items.get"},
		},
	}}
	if _, err := GenerateFromActions(actions, nil, Config{}); err != nil {
		t.Fatalf("GenerateFromActions() rejected a legitimate non-HTTP multi-transport action: %v", err)
	}
}

func TestGenerateFromActionsSkipsMultiplicityGuardForExcludedActions(t *testing.T) {
	actions := []analyzer.ActionContract{
		{
			Name: "system.health", Method: "GET", Path: "/health", RouteSource: "go",
			Transports: []analyzer.TransportBinding{
				{Kind: "http", Method: "GET", Path: "/health"},
				{Kind: "http", Method: "HEAD", Path: "/health"},
			},
		},
		{Name: "items.get", Method: "GET", Path: "/items", RouteSource: "go"},
	}
	if _, err := GenerateFromActions(actions, nil, Config{ExcludeActions: []string{"system.health"}}); err != nil {
		t.Fatalf("GenerateFromActions() rejected excluded multi-route action: %v", err)
	}
}

func TestGenerateFromActionsSkipsNFlowActionsBeforeMultiplicityGuard(t *testing.T) {
	actions := []analyzer.ActionContract{{
		Name: "items.nflow", RouteSource: "nflow",
		Transports: []analyzer.TransportBinding{
			{Kind: "http", Method: "GET", Path: "/stale"},
			{Kind: "http", Method: "POST", Path: "/stale"},
		},
	}}
	flowRoutes := []analyzer.FlowHTTPRoute{{Pipeline: "items.nflow", Method: "GET", Path: "/items"}}
	if _, err := GenerateFromActions(actions, flowRoutes, Config{}); err != nil {
		t.Fatalf("GenerateFromActions() rejected routes handled by flowRoutes: %v", err)
	}
}
