package app

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// The coordinator resumes, and rolls back, along the route it saved, where the search cannot find it:
// more paths than a search examines come before the direct one. Without a usable file the search and
// its bound are what is left.
func TestCoordinatorFollowsTheRouteItSaved(t *testing.T) {
	drill := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	source := upgradecompat.InstalledSource{Identity: drill.source.Source, Migrations: migrations, SchemaSHA256: drill.source.SchemaDigest}
	f := trustfixture.New(t)
	releases := []trustfixture.SignedRelease{}
	add := func(sources []upgradecompat.SourceEdge) upgradecompat.SourceEdge {
		sequence := len(releases) + 1
		version, commit := fmt.Sprintf("1.%d.0", sequence), strings.Repeat("a", 40)
		release := f.AddStable(t, version, int64(sequence), commit, trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit,
			Engines: []upgradecompat.EngineDeclaration{{Migrations: migrations.Clone(), SchemaSHA256: source.SchemaSHA256, Sources: sources}}}))
		releases = append(releases, release)
		return upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: release.Identity}, Migrations: migrations.Clone(), SchemaSHA256: source.SchemaSHA256, Mode: upgradecompat.Maintenance}
	}
	installed := upgradecompat.SourceEdge{Source: source.Identity, Migrations: migrations.Clone(), SchemaSHA256: source.SchemaSHA256, Mode: upgradecompat.Maintenance}
	layer := []upgradecompat.SourceEdge{installed}
	for range 15 {
		layer = []upgradecompat.SourceEdge{add(layer), add(layer)}
	}
	target := add(append(layer, installed)).Source.Release
	directory, _ := writeSignedBundle(t, f, releases, []releaseidentity.Digest{})
	bundle, err := upgradebundle.Load(t.Context(), directory, f.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := bundle.Plan(source, target)
	if err != nil || len(plan.Steps()) != 1 {
		t.Fatalf("direct route: %v", err)
	}
	journalPath := filepath.Join(t.TempDir(), "operation.json")
	routePath := filepath.Join(filepath.Dir(journalPath), "operation-route.json")
	digest, err := migrations.Digest()
	if err != nil {
		t.Fatal(err)
	}
	inspection := &automaticTestInspection{state: upgrade.State{ReleaseRootDigest: releaseidentity.Hash(f.Pinned.Root), Applied: source.Identity}, installed: upgrade.InstalledSource{Source: source.Identity, MigrationDigest: digest, SchemaDigest: source.SchemaSHA256, InstanceID: "actual-installation"}}
	journal := &automaticJournal{Format: hostJournalFormat, Phase: "write-intent", Target: target, Source: source, Instance: "actual-installation", Route: plan.Digest(), Runtime: hostupgrade.RuntimeEvidence{BundleDirectory: directory, EvidenceDirectory: t.TempDir()}}
	resume := func() error {
		t.Helper()
		if err := writeAutomaticJournal(journalPath, journal); err != nil {
			t.Fatal(err)
		}
		previous, err := readAutomaticJournal(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		previous.readSavedRoute(t.Context(), journalPath)
		result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), noReleases{}, noReleases{}, selfupdate.PreparedNightly{Identity: target, BundleDirectory: directory}, f.Pinned, inspection, releaseidentity.SQLite, previous)
		if err == nil && result.Plan.Digest() != plan.Digest() {
			t.Errorf("resumed along another route")
		}
		return err
	}
	rollback := func() error {
		_, err := rollbackFencedSnapshot(t.Context(), &config.Config{}, securityRollbackRun{database: upgrade.Config{Engine: releaseidentity.SQLite, Path: drill.cfg.Path}, scratch: t.TempDir(), journal: journal, journalPath: journalPath, trust: f.Pinned})
		return err
	}
	var log bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	// No file: an upgrade that an older program admitted. After the search, discovery looks for more
	// releases, and there are none.
	if err := resume(); err == nil || log.Len() != 0 {
		t.Errorf("resume without the file: %v %s", err, log.String())
	}
	if err := saveOperationRoute(journalPath, plan); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(routePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := resume(); err != nil {
		t.Errorf("resume along the saved route: %v", err)
	}
	// The journal names no receipt, so the rollback stops after its route check.
	if err := rollback(); err == nil || strings.Contains(err.Error(), "journaled route differs") {
		t.Errorf("rollback along the saved route: %v", err)
	}
	if log.Len() != 0 {
		t.Errorf("a good file is no warning: %s", log.String())
	}
	// A broken file: a warning and the search.
	if err := os.WriteFile(routePath, good[:len(good)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err == nil || !strings.Contains(err.Error(), "exceeds its path bound") {
		t.Errorf("rollback with a broken file: %v", err)
	}
	if strings.Count(log.String(), "cannot use the saved upgrade route") != 1 {
		t.Errorf("a broken file is worth one warning: %s", log.String())
	}
	// The file only says which path to try: with the journal of another route it decides nothing.
	if err := os.WriteFile(routePath, good, 0o600); err != nil {
		t.Fatal(err)
	}
	journal.Route = releaseidentity.Hash([]byte("another route"))
	if err := resume(); err == nil {
		t.Error("resumed a route the journal does not name")
	}
	// A finished upgrade holds no route: the next one plans, whatever the file says.
	finished := &automaticJournal{Phase: "complete", Route: plan.Digest()}
	finished.readSavedRoute(t.Context(), journalPath)
	(*automaticJournal)(nil).readSavedRoute(t.Context(), journalPath)
	if finished.saved != nil {
		t.Error("a finished upgrade took the saved route")
	}
}

// Older programs read the journal strictly, so the route never becomes part of it.
func TestSavedRouteIsNotInTheJournal(t *testing.T) {
	journal := automaticJournal{Format: hostJournalFormat, Phase: "preparing", Route: releaseidentity.Hash([]byte("route"))}
	without, err := json.Marshal(journal, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	journal.saved = &upgradecompat.SavedRoute{Route: journal.Route}
	with, err := json.Marshal(journal, jsonwire.Stable)
	if err != nil || !bytes.Equal(with, without) {
		t.Fatalf("%s\n%s %v", with, without, err)
	}
}

// Both coordinators read the saved route before they look a route up, save it before anything
// changes, and refuse when they cannot. This reads their source: the host upgrade needs Linux, root
// and systemd.
func TestCoordinatorsSaveTheRouteBeforeAnythingChanges(t *testing.T) {
	for _, tc := range []struct {
		file, function string
		after          []string
	}{
		{"automatic_upgrade.go", "RunAutomaticUpgrade", []string{"recordNativeSource", "writeAutomaticJournal", "removeNativeSourceRecord", "authorizeMutation", "lockRecordAndFence"}},
		{"unattended_upgrade.go", "runPreparedUnattended", []string{"retainLastBackup", "writeAutomaticJournal"}},
	} {
		parsed, err := parser.ParseFile(token.NewFileSet(), tc.file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found, read := false, false
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Name.Name != tc.function {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				block, ok := node.(*ast.BlockStmt)
				if !ok {
					return true
				}
				// The read comes right before the route is looked up.
				for i, statement := range block.List {
					lookup := false
					switch statement := statement.(type) {
					case *ast.DeclStmt:
						spec, ok := statement.Decl.(*ast.GenDecl).Specs[0].(*ast.ValueSpec)
						lookup = ok && types.ExprString(spec.Type) == "automaticRoute"
					case *ast.AssignStmt:
						lookup = types.ExprString(statement.Lhs[0]) == "route"
					}
					if lookup && i > 0 {
						if call, ok := block.List[i-1].(*ast.ExprStmt); ok && types.ExprString(call.X) == "previous.readSavedRoute(ctx, journalPath)" {
							read = true
						}
					}
				}
				at := slices.IndexFunc(block.List, func(statement ast.Stmt) bool {
					check, ok := statement.(*ast.IfStmt)
					if !ok {
						return false
					}
					assign, ok := check.Init.(*ast.AssignStmt)
					return ok && types.ExprString(assign.Rhs[0]) == "saveOperationRoute(journalPath, route.Plan)" &&
						types.ExprString(check.Cond) == "err != nil" && len(check.Body.List) == 1 && returnsErr(check.Body.List[0])
				})
				if at < 0 {
					return true
				}
				found = true
				calls := func(statements []ast.Stmt) (names []string) {
					for _, statement := range statements {
						ast.Inspect(statement, func(node ast.Node) bool {
							if call, ok := node.(*ast.CallExpr); ok {
								names = append(names, types.ExprString(call.Fun))
							}
							return true
						})
					}
					return names
				}
				before, after := calls(block.List[:at]), calls(block.List[at:])
				for _, name := range tc.after {
					if slices.Contains(before, name) || !slices.Contains(after, name) {
						t.Errorf("%s: %s must come after the saved route", tc.function, name)
					}
				}
				return true
			})
		}
		if !found || !read {
			t.Errorf("%s: saves the route %t, reads it %t", tc.function, found, read)
		}
	}
}

func returnsErr(statement ast.Stmt) bool {
	result, ok := statement.(*ast.ReturnStmt)
	return ok && len(result.Results) == 1 && types.ExprString(result.Results[0]) == "err"
}
