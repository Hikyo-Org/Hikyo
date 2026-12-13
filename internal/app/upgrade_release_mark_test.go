package app

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// upgradeMarkFixture points root's state directory at a temporary one and
// approves, by digest, the two releases of a signed two-hop bundle.
func upgradeMarkFixture(t *testing.T) (automaticRoute, releasetrust.ReleaseTrustSettings, []releaseidentity.Identity, string) {
	t.Helper()
	previous := releasetrust.RootStateDirectory
	t.Cleanup(func() { releasetrust.RootStateDirectory = previous })
	releasetrust.RootStateDirectory = filepath.Join(t.TempDir(), "root", "hikyo")
	route, _, _, _ := automaticApplyFixture(t, 2)
	var releases []releaseidentity.Identity
	var digests []string
	for _, step := range route.Plan.Steps() {
		releases = append(releases, step.Target)
		digests = append(digests, string(step.Target.ManifestSHA256))
	}
	strict := releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict, ApprovedSHA256: strings.Join(digests, ",")}
	return route, strict, releases, filepath.Join(releasetrust.RootStateDirectory, "release-trust-installed.json")
}

func TestRecordUpgradeInstall(t *testing.T) {
	route, strict, releases, mark := upgradeMarkFixture(t)
	if err := recordUpgradeInstall(releasetrust.ReleaseTrustSettings{}, route.Bundle, releases[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("compat trust wrote a mark: %v", err)
	}
	unlock, err := lockAndRecord(strict, func() error { return recordUpgradeInstall(strict, route.Bundle, releases[1]) })
	if err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(mark)
	if want := `{"sequence":2,"manifest_sha256":"` + string(releases[1].ManifestSHA256) + `"}` + "\n"; err != nil || string(raw) != want {
		t.Fatalf("mark = %q, %v", raw, err)
	}
	if err := recordUpgradeInstall(strict, route.Bundle, releases[0]); !errors.Is(err, releasetrust.ErrPQRollback) {
		t.Fatalf("older release recorded: %v", err)
	}
}

// The mark only protects the host if the nightly bridge reads the same file.
func TestRecordUpgradeInstallPathIsReadByNightlyBridge(t *testing.T) {
	bridge, err := os.ReadFile("../../install/upgrade-nightly.sh")
	if err != nil {
		t.Fatal(err)
	}
	if want := `installed_marks="` + releasetrust.RootStateDirectory + "/release-trust-installed.json\n"; !strings.Contains(string(bridge), want) {
		t.Fatalf("upgrade-nightly.sh does not read %q", want)
	}
}

// A host already at the target still records it. Read from the source, as
// RunAutomaticUpgrade needs Linux, root and systemd.
func TestAlreadyInstalledUpgradeRecordsTheRelease(t *testing.T) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "automatic_upgrade.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	recorded := false
	ast.Inspect(parsed, func(node ast.Node) bool {
		branch, ok := node.(*ast.IfStmt)
		if !ok || types.ExprString(branch.Cond) != "len(route.Plan.Steps()) == 0" {
			return true
		}
		ast.Inspect(branch.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && types.ExprString(call) == "lockAndRecord(trust, record)" {
				recorded = true
			}
			return true
		})
		return false
	})
	if !recorded {
		t.Fatal("RunAutomaticUpgrade no longer records an already installed release")
	}
}

type lockProbeHost struct {
	*automaticTestHost
	probe func(step string)
}

func (h lockProbeHost) FenceAndStop(ctx context.Context) error {
	h.probe("fence")
	return h.automaticTestHost.FenceAndStop(ctx)
}

func (h lockProbeHost) InstallBinary(ctx context.Context, candidate, digest string) error {
	h.probe("install")
	return h.automaticTestHost.InstallBinary(ctx, candidate, digest)
}

func TestLockRecordAndFence(t *testing.T) {
	_, strict, _, mark := upgradeMarkFixture(t)
	route, journal, fixture, staged := automaticApplyFixture(t, 1)
	target := route.Plan.Steps()[0].Target
	strict.ApprovedSHA256 = string(target.ManifestSHA256)
	policy, statePath, err := upgradeInstallTrust(strict)
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	host := lockProbeHost{fixture, func(step string) {
		steps = append(steps, step)
		if _, err := os.Stat(mark); err != nil {
			t.Errorf("%s before the release was recorded: %v", step, err)
		}
		if _, err := policy.LockInstall(statePath); err == nil {
			t.Errorf("%s without the install lock", step)
		}
	}}
	unlock, err := lockRecordAndFence(t.Context(), host, strict, func() error {
		steps = append(steps, "record")
		return recordUpgradeInstall(strict, route.Bundle, target)
	}, func() error { steps = append(steps, "prepare"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := applyAutomaticRoute(t.Context(), host, fixture.db, route, staged, journal, fixture.path, io.Discard); err != nil {
		t.Fatal(err)
	}
	if want := []string{"record", "prepare", "fence", "install"}; !slices.Equal(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestLockRecordAndFenceKeepsTheServiceRunningOnRefusal(t *testing.T) {
	refused := errors.New("refused")
	ok := func() error { return nil }
	for name, steps := range map[string]struct{ record, prepare func() error }{
		"record":  {func() error { return refused }, ok},
		"prepare": {ok, func() error { return refused }},
	} {
		t.Run(name, func(t *testing.T) {
			_, strict, _, _ := upgradeMarkFixture(t)
			_, _, fixture, _ := automaticApplyFixture(t, 1)
			host := lockProbeHost{fixture, func(step string) { t.Errorf("service stopped after a refused %s", name) }}
			refusedUnlock, err := lockRecordAndFence(t.Context(), host, strict, steps.record, steps.prepare)
			if !errors.Is(err, refused) {
				t.Fatalf("error = %v", err)
			}
			// RunAutomaticUpgrade has already deferred this call.
			if err := refusedUnlock(); err != nil {
				t.Fatal(err)
			}
			policy, statePath, err := upgradeInstallTrust(strict)
			if err != nil {
				t.Fatal(err)
			}
			unlock, err := policy.LockInstall(statePath)
			if err != nil {
				t.Fatalf("lock kept after a refusal: %v", err)
			}
			if err := unlock(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type refusingFenceHost struct{ err error }

func (h refusingFenceHost) FenceAndStop(context.Context) error { return h.err }

// RunAutomaticUpgrade defers the install unlock before it takes the lock, so a
// refused lock, record, preparation or fence must leave a callable unlock. It
// needs Linux, root and systemd, so its wiring is read from the source and its
// deferred shape is run here against the same helpers.
func TestRunAutomaticUpgradeRefusedInstallLockDoesNotPanic(t *testing.T) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "automatic_upgrade.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var assigned []string
	var deferredAt token.Pos
	var fenced []*ast.CallExpr
	var mutations []token.Pos
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "RunAutomaticUpgrade" {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				if types.ExprString(node.Fun) == "lockRecordAndFence" {
					fenced = append(fenced, node)
				}
			case *ast.AssignStmt:
				switch types.ExprString(node.Lhs[0]) {
				case "unlockInstall":
					source := types.ExprString(node.Rhs[0])
					if call, ok := node.Rhs[0].(*ast.CallExpr); ok {
						source = types.ExprString(call.Fun)
					}
					if source == "noUnlock" {
						deferredAt = node.Pos()
					}
					assigned = append(assigned, source)
				case "maintenanceStarted":
					if types.ExprString(node.Rhs[0]) == "true" {
						mutations = append(mutations, node.Pos())
					}
				}
			}
			return true
		})
	}
	if want := []string{"noUnlock", "lockAndRecord", "lockRecordAndFence", "lockRecordAndFence"}; !slices.Equal(assigned, want) {
		t.Fatalf("unlockInstall is assigned from %v, want %v", assigned, want)
	}
	// Past the deferred unlock, only a prepare step that lockRecordAndFence runs
	// may end the "nothing was changed" classification.
	for _, at := range mutations {
		inside := slices.ContainsFunc(fenced, func(call *ast.CallExpr) bool { return call.Pos() < at && at < call.End() })
		if at > deferredAt && !inside {
			t.Errorf("maintenanceStarted is set at offset %d, outside the install lock's prepare step", at)
		}
	}

	refused := errors.New("refused")
	succeed := func() error { return nil }
	refuse := func() error { return refused }
	for name, test := range map[string]struct {
		record      func() error
		fence       error
		held        bool
		wantPrepare bool
	}{
		"lock":    {record: succeed, held: true},
		"record":  {record: refuse},
		"prepare": {record: succeed, wantPrepare: true},
		"fence":   {record: succeed, fence: refused, wantPrepare: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, strict, _, _ := upgradeMarkFixture(t)
			if test.held {
				policy, statePath, err := upgradeInstallTrust(strict)
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := policy.LockInstall(statePath)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := unlock(); err != nil {
						t.Error(err)
					}
				}()
			}
			prepared := false
			prepare := func() error {
				prepared = true
				if name == "prepare" {
					return refused
				}
				return nil
			}
			upgrade := func() (err error) {
				unlockInstall := noUnlock
				defer func() {
					if unlockErr := unlockInstall(); unlockErr != nil {
						err = errors.Join(err, unlockErr)
					}
				}()
				unlockInstall, err = lockRecordAndFence(t.Context(), refusingFenceHost{test.fence}, strict, test.record, prepare)
				return err
			}
			defer func() {
				if panicked := recover(); panicked != nil {
					t.Fatalf("deferred unlock panicked: %v", panicked)
				}
			}()
			err := upgrade()
			if test.held && (err == nil || !strings.Contains(err.Error(), "another Hikyo process is installing a release")) {
				t.Fatalf("error = %v", err)
			}
			if !test.held && !errors.Is(err, refused) {
				t.Fatalf("error = %v", err)
			}
			if prepared != test.wantPrepare {
				t.Fatalf("prepare ran = %v, want %v", prepared, test.wantPrepare)
			}
		})
	}
}
