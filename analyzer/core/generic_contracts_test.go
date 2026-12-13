package core

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAnalyzeGenericActionContractsAndRoleAuthMetadata(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "go.mod", "module example.test/fixture\n\ngo 1.23\n")
	writeFixtureFile(t, root, "models/types.go", `package models

type Empty struct{}

type Customer struct {
	Name   string `+"`json:\"name\" validate:\"required\"`"+`
	Active bool   `+"`json:\"active,omitempty\"`"+`
}

type Profile struct {
	DisplayName string `+"`json:\"display_name\"`"+`
}
`)
	writeFixtureFile(t, root, "ports/types.go", `package ports

type Page[T any] struct {
	Data  []T   `+"`json:\"data\"`"+`
	Total int64 `+"`json:\"total\"`"+`
}
`)
	writeFixtureFile(t, root, "resource/types.go", `package resource

type UpdateReq[T any] struct {
	RawID string `+"`path:\"id\"`"+`
	Body  T      `+"`json:\"body\" validate:\"required\"`"+`
}
`)
	writeFixtureFile(t, root, "store/types.go", `package store

type DeleteResult[ID any] struct {
	DeletedID ID   `+"`json:\"deleted_id\"`"+`
	Success   bool `+"`json:\"success\"`"+`
}
`)
	writeFixtureFile(t, root, "actions/actions.go", `package actions

import (
	"example.test/fixture/models"
	"example.test/fixture/ports"
	"example.test/fixture/resource"
	"example.test/fixture/store"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/transport/thttp"
)

type resetReq struct {
	Token        string `+"`json:\"token\" validate:\"required\"`"+`
	Password     string `+"`json:\"password\" validate:\"required,min=8,max=72\"`"+`
	Confirmation string `+"`json:\"confirmation\" validate:\"required\"`"+`
}

func Register() {
	_ = action.New[models.Empty, ports.Page[models.Customer]]("customers.list", nil).
		Route(thttp.GET("/customers")).Build()
	_ = action.New[resource.UpdateReq[models.Customer], models.Customer]("customers.update", nil).
		Route(thttp.PUT("/customers/{id}")).RequireRole("admin").
		RequireAnyRole("operator", "auditor").Build()
	_ = action.New[models.Empty, store.DeleteResult[uint]]("customers.delete", nil).
		Route(thttp.DELETE("/customers/{id}")).Build()
	_ = action.New[models.Customer, models.Customer]("customers.create", nil).
		Route(thttp.POST("/customers")).Build()
	_ = action.New[models.Profile, models.Profile]("profiles.create", nil).
		Route(thttp.POST("/profiles")).Build()
	_ = action.New[resetReq, models.Empty]("auth.reset-password", nil).
		Route(thttp.POST("/auth/reset-password")).Build()
}
`)

	report, err := AnalyzeGo(root)
	if err != nil {
		t.Fatalf("AnalyzeGo() error = %v", err)
	}
	actions := make(map[string]ActionContract, len(report.Actions))
	for _, action := range report.Actions {
		actions[action.Name] = action
	}

	list := actions["customers.list"]
	if list.Name == "" {
		t.Fatal("missing customers.list action")
	}
	assertFieldContract(t, list.ResFields, "data", "Customer[]", true)
	assertFieldContract(t, list.ResFields, "total", "number", true)

	update := actions["customers.update"]
	if update.Name == "" {
		t.Fatal("missing customers.update action")
	}
	assertFieldContract(t, update.ReqFields, "id", "string | number", true)
	assertFieldContract(t, update.ReqFields, "body", "Customer", true)
	if update.Scope != "public" || !update.RequiresAuth {
		t.Fatalf("role-protected update metadata: scope=%q requiresAuth=%v", update.Scope, update.RequiresAuth)
	}
	if got, want := update.Roles, []string{"operator", "auditor", "admin"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("update roles = %#v, want %#v", got, want)
	}

	deleteAction := actions["customers.delete"]
	if deleteAction.Name == "" {
		t.Fatal("missing customers.delete action")
	}
	assertFieldContract(t, deleteAction.ResFields, "deleted_id", "number", true)
	assertFieldContract(t, deleteAction.ResFields, "success", "boolean", true)

	create := actions["customers.create"]
	if create.Name == "" {
		t.Fatal("missing customers.create action")
	}
	if create.RequiresAuth || len(create.Roles) != 0 || create.Scope != "public" {
		t.Fatalf("role-free action metadata changed: scope=%q requiresAuth=%v roles=%#v", create.Scope, create.RequiresAuth, create.Roles)
	}

	reset := actions["auth.reset-password"]
	if reset.Name == "" {
		t.Fatal("private reset request DTO was not discovered through its routed action")
	}
	assertFieldContract(t, reset.ReqFields, "confirmation", "string", true)

	generated := make(map[string]string)
	for _, file := range GenerateTypeScriptAPI(report) {
		generated[file.Path] = string(file.Content)
	}
	types := generated["types.ts"]
	if !strings.Contains(types, "export interface Page_Customer") || !strings.Contains(types, "data: Customer[]") {
		t.Fatalf("generated concrete generic response types missing: %s", types)
	}
	if !strings.Contains(types, "export interface UpdateReq_CustomerInput") || !strings.Contains(types, "body: CustomerInput") {
		t.Fatalf("generated concrete generic request missing: %s", types)
	}
	if !strings.Contains(types, "export interface UpdateReq_Customer {") || !strings.Contains(types, "body: Customer;") {
		t.Fatalf("generated concrete generic response DTO missing: %s", types)
	}
	if !strings.Contains(types, "export const CustomerSchema = z.object({\n  name: z.string().min(1),\n  active: z.boolean().optional(),") {
		t.Fatalf("strict Customer response schema missing its required and optional fields: %s", types)
	}
	if !strings.Contains(types, "export const CustomerInputSchema = z.object({\n  name: z.string().min(1),\n  active: z.boolean().optional(),") {
		t.Fatalf("Customer request schema did not preserve field validation: %s", types)
	}
	if !strings.Contains(types, "export const ProfileSchema = z.object({\n  display_name: z.string(),") || !strings.Contains(types, "export const ProfileInputSchema = z.object({\n  display_name: z.string().optional(),") {
		t.Fatalf("request-vs-response requiredness was not preserved: %s", types)
	}
	if !strings.Contains(types, "export const resetReqInputSchema = z.object({") || !strings.Contains(types, "confirmation: z.string().min(1),") {
		t.Fatalf("private routed reset DTO confirmation was not generated: %s", types)
	}
	if !strings.Contains(generated["endpoints.ts"], `"requiresAuth":true`) || !strings.Contains(generated["endpoints.ts"], `"requiredRoles":["operator","auditor","admin"]`) {
		t.Fatalf("generated endpoint auth metadata missing: %s", generated["endpoints.ts"])
	}
}

func assertFieldContract(t *testing.T, fields []FieldContract, key, typeName string, required bool) {
	t.Helper()
	for _, field := range fields {
		if field.Key == key {
			if field.Type != typeName || field.Required != required {
				t.Fatalf("field %q = type %q required %v, want type %q required %v", key, field.Type, field.Required, typeName, required)
			}
			return
		}
	}
	t.Fatalf("field %q is missing from %#v", key, fields)
}

func writeFixtureFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
