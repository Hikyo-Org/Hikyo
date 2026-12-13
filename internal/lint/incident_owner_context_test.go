package lint

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestIncidentOwnerContextsRepo(t *testing.T) {
	findings, err := CheckIncidentOwnerContexts(moduleRoot())
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}

func TestIncidentOwnerContextsCatchesDetachedContexts(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "service")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("incident_owners.go", `package service

import "context"

func a(ctx context.Context) {
	_ = context.Background()
	_ = context.TODO()
	_ = context.WithoutCancel(ctx)
	_ = context.WithValue(ctx, 1, 2)
}
`)
	write("incident_owners_tenant.go", `package service

import stdctx "context"

func b() { _ = stdctx.Background() }
`)
	write("incident_owners_dot.go", `package service

import . "context"

var _ Context
`)
	// Not an owner file: outside the guarded set.
	write("incident.go", `package service

import "context"

var _ = context.Background()
`)
	findings, err := CheckIncidentOwnerContexts(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/service/incident_owners.go:6: incident owner uses context.Background; pass the owner transaction's context instead",
		"internal/service/incident_owners.go:7: incident owner uses context.TODO; pass the owner transaction's context instead",
		"internal/service/incident_owners.go:8: incident owner uses context.WithoutCancel; pass the owner transaction's context instead",
		"internal/service/incident_owners_dot.go:3: incident owner files must not dot-import context",
		"internal/service/incident_owners_tenant.go:5: incident owner uses context.Background; pass the owner transaction's context instead",
	}
	slices.Sort(findings)
	if !slices.Equal(findings, want) {
		t.Errorf("findings:\n%q\nwant:\n%q", findings, want)
	}
}

func TestIncidentOwnerContextsRefusesAnEmptyMatch(t *testing.T) {
	if _, err := CheckIncidentOwnerContexts(t.TempDir()); err == nil {
		t.Fatal("no owner files matched, want an error so a rename cannot silently disable the guard")
	}
}
