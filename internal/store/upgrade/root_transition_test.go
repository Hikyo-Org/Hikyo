package upgrade

import (
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

var otherRoot = releaseidentity.Hash([]byte("new root"))

// transitionOperation moves a completed release to otherRoot.
func transitionOperation(state State) Operation {
	op := nextOperation(state)
	op.PreviousRootDigest, op.Acceptance.ReleaseRootDigest = state.ReleaseRootDigest, otherRoot
	op.Acceptance.Attestation = fixtureAttestation(state, op)
	return op
}

// The recorded root changes only in the transaction that records a new upgrade from a
// completed release, and only when the operation names the root it leaves (#2006).
func TestRootChangesOnlyWithANamedTransitionFromACompletedRelease(t *testing.T) {
	both(t, func(t *testing.T, cfg Config) {
		state := bootstrap(t, cfg)
		err := WithLock(t.Context(), cfg, func(s *Session) error {
			// Not completed yet: nothing may start a transition.
			if _, err := s.Prepare(t.Context(), state, transitionOperation(state)); err == nil {
				t.Fatal("an unfinished upgrade changed the root")
			}
			state = healthy(t, s, state)
			for name, change := range map[string]func(*Operation){
				"another root, not named":        func(op *Operation) { op.PreviousRootDigest = "" },
				"wrong previous root":            func(op *Operation) { op.PreviousRootDigest = releaseidentity.Hash([]byte("third root")) },
				"named, but the root is kept":    func(op *Operation) { op.Acceptance.ReleaseRootDigest = state.ReleaseRootDigest },
				"malformed previous root":        func(op *Operation) { op.PreviousRootDigest = "ABC" },
				"later step":                     func(op *Operation) { op.Hop, op.RouteLength = 1, 2 },
				"trust floor below the recorded": func(op *Operation) { op.Acceptance.Floor.HighestReleaseSequence-- },
			} {
				op := transitionOperation(state)
				change(&op)
				if op.Acceptance.Attestation != nil {
					op.Acceptance.Attestation = fixtureAttestation(state, op)
				}
				if _, err := s.Prepare(t.Context(), state, op); err == nil {
					t.Fatalf("%s: the root changed", name)
				}
				if read, err := s.Read(t.Context()); err != nil || !read.Equal(state) {
					t.Fatalf("%s: the refusal changed the row: %v", name, err)
				}
			}
			if _, err := s.RefreshTrust(t.Context(), state, state.Floor, otherRoot); err == nil {
				t.Fatal("a trust refresh changed the root")
			}

			fault := errors.New("before commit")
			s.beforeCommit = func() error { return fault }
			if _, err := s.Prepare(t.Context(), state, transitionOperation(state)); !errors.Is(err, fault) {
				t.Fatal(err)
			}
			s.beforeCommit = nil
			if read, err := s.Read(t.Context()); err != nil || !read.Equal(state) {
				t.Fatalf("a rolled back transition changed the row: %v", err)
			}

			old := state.ReleaseRootDigest
			next, err := s.Prepare(t.Context(), state, transitionOperation(state))
			if err != nil {
				return err
			}
			read, err := s.Read(t.Context())
			if err != nil || !read.Equal(next) || read.ReleaseRootDigest != otherRoot || read.Pending.PreviousRootDigest != old {
				t.Fatalf("the root must change with the prepared operation: %+v %v", read, err)
			}
			// It stays: no second transition starts before this one completes.
			back := transitionOperation(next)
			back.PreviousRootDigest, back.Acceptance.ReleaseRootDigest = otherRoot, old
			if _, err := s.Prepare(t.Context(), next, back); err == nil {
				t.Fatal("the old root came back during the transition")
			}
			if done := healthy(t, s, next); done.ReleaseRootDigest != otherRoot {
				t.Fatal("completing the transition lost the root")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

// A first installation has no root to leave, and other rows keep their encoding: an older
// binary refuses a row with the new member, so it must appear on a transition only.
func TestPreviousRootIsRecordedOnATransitionOnly(t *testing.T) {
	both(t, func(t *testing.T, cfg Config) {
		op := operation(Source{Genesis: FreshGenesis}, emptyManifest(cfg.Engine))
		op.PreviousRootDigest = otherRoot
		if err := WithLock(t.Context(), cfg, func(s *Session) error {
			_, err := s.Bootstrap(t.Context(), emptyManifest(cfg.Engine), op, Production)
			return err
		}); err == nil {
			t.Fatal("a first installation claimed a previous root")
		}
		raw, err := json.Marshal(bootstrap(t, cfg), jsonwire.Stable)
		if err != nil || strings.Contains(string(raw), "previous_root_digest") {
			t.Fatalf("an ordinary row carries the transition member: %v", err)
		}
	})
}

// Only a completed release outside maintenance may start a transition (#2006).
func TestOnlyACompletedReleaseMayStartARootTransition(t *testing.T) {
	for name, test := range map[string]struct {
		state State
		want  bool
	}{
		"completed":                   {State{Pending: &Operation{Phase: Healthy}}, true},
		"no operation":                {State{}, false},
		"unfinished":                  {State{Pending: &Operation{Phase: SchemaApplied}}, false},
		"between steps of a route":    {State{Pending: &Operation{Phase: Healthy}, Maintenance: true}, false},
		"restored, not yet recovered": {State{Pending: &Operation{Phase: Healthy, Invalidated: true}}, false},
	} {
		if got := test.state.RootTransitionSource(); got != test.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestRootTransitionCrashChild(t *testing.T) {
	path := os.Getenv("HIKYO_LEDGER_TEST_ROOT_CRASH_CONFIG")
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	err = WithLock(t.Context(), cfg, func(s *Session) error {
		state, err := s.Read(t.Context())
		if err != nil {
			return err
		}
		crash := func() error { os.Exit(73); return nil }
		if os.Getenv("HIKYO_LEDGER_TEST_CRASH_PHASE") == "after" {
			s.afterCommit = crash
		} else {
			s.beforeCommit = crash
		}
		_, err = s.Prepare(t.Context(), state, transitionOperation(state))
		return err
	})
	t.Fatalf("crash point not reached: %v", err)
}

// A process that dies around the commit leaves the old root with no operation, or the new
// root with its prepared operation. There is no state in between.
func TestAbruptExitLeavesTheOldRootOrTheRecordedTransition(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			both(t, func(t *testing.T, cfg Config) {
				state := bootstrap(t, cfg)
				if err := WithLock(t.Context(), cfg, func(s *Session) error { state = healthy(t, s, state); return nil }); err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(cfg, jsonwire.Stable)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(t.TempDir(), "owned-test-config.json")
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRootTransitionCrashChild$")
				command.Env = append(os.Environ(), "HIKYO_LEDGER_TEST_ROOT_CRASH_CONFIG="+path, "HIKYO_LEDGER_TEST_CRASH_PHASE="+phase)
				output, err := command.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 73 {
					t.Fatalf("child did not hit abrupt boundary: %v %s", err, output)
				}
				if err := WithLock(t.Context(), cfg, func(s *Session) error {
					read, err := s.Read(t.Context())
					if err != nil {
						return err
					}
					if phase == "before" && !read.Equal(state) {
						t.Fatal("an uncommitted transition left a trace")
					}
					if phase == "after" && (read.ReleaseRootDigest != otherRoot || read.Pending.Phase != Prepared || read.Pending.PreviousRootDigest != state.ReleaseRootDigest) {
						t.Fatalf("the committed transition is incomplete: %+v", read)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
