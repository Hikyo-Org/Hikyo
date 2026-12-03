package isolation

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/compose"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestComposeOfflineRecoverySQLite(t *testing.T) {
	runComposeOfflineRecovery(t, store.EngineSQLite)
}

func TestComposeOfflineRecoveryPostgres(t *testing.T) {
	runComposeOfflineRecovery(t, store.EnginePostgres)
}

// A client with offline records the server will never accept, or more records
// than one upload holds, must still be able to fetch again.
func runComposeOfflineRecovery(t *testing.T, engine store.Engine) {
	type rig struct {
		*composeRig
		state  string
		render func(skew time.Duration) (int, string)
		outage func(down bool)
	}
	boot := func(t *testing.T) rig {
		t.Helper()
		r := bootComposeRig(t, engine)
		_, tokenFile := r.mintWorkload(t)
		work := t.TempDir()
		writeRenderConfig(t, work, r.origin, tmpfsRuntimeDir(t))
		path := filepath.Join(work, "hikyo-compose.yaml")
		config, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(config, []byte("\nsnapshot:\n  offline_serve: true\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
		down := false
		outage := func(next bool) {
			t.Helper()
			from, to := r.cliSocket, r.cliSocket+".offline"
			if !next {
				from, to = to, from
			}
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
			down = next
		}
		t.Cleanup(func() {
			if down {
				_ = os.Rename(r.cliSocket+".offline", r.cliSocket)
			}
		})
		return rig{r, filepath.Join(r.stateDir, "compose", "acme"), func(skew time.Duration) (int, string) {
			var stdout, stderr strings.Builder
			code := cli.Run(t.Context(), cli.IO{Stdout: &stdout, Stderr: &stderr, Workdir: work,
				Now: func() time.Time { return time.Now().Add(skew) },
				Env: cli.Env{Getenv: func(k string) string {
					if k == "HIKYO_STATE_DIR" {
						return r.stateDir
					}
					return ""
				}}}, []string{"compose", "render", "--token-file", tokenFile})
			return code, stderr.String()
		}, outage}
	}
	offline := func(t *testing.T, r rig, skew time.Duration, times int) {
		t.Helper()
		r.outage(true)
		for range times {
			if code, stderr := r.render(skew); code != cli.ExitOK || !strings.Contains(stderr, "serving stale") {
				t.Fatalf("offline render exit=%d; stderr=%s", code, stderr)
			}
		}
		r.outage(false)
	}
	mustRender := func(t *testing.T, r rig, skew time.Duration) string {
		t.Helper()
		code, stderr := r.render(skew)
		if code != cli.ExitOK {
			t.Fatalf("render exit=%d; stderr=%s", code, stderr)
		}
		return stderr
	}
	reconciled := func(t *testing.T, r rig) int64 {
		t.Helper()
		return queryInt(t, r.db, `SELECT COUNT(*) FROM audit_tenant_events WHERE origin = 'offline-reconciled' AND type = 'disclosure.value_revealed'`)
	}
	pending := func(t *testing.T, r rig) int {
		t.Helper()
		records, _, err := compose.Pending(r.state)
		if err != nil {
			t.Fatal(err)
		}
		return len(records)
	}
	// wantRecovered asserts one refused record was kept, the fetch went through,
	// and the state that fetch left behind reconciles after the next outage.
	wantRecovered := func(t *testing.T, r rig, stderr string) {
		t.Helper()
		if !strings.Contains(stderr, "WARNING: the server refused 1 offline audit record") {
			t.Fatalf("no loud warning: %s", stderr)
		}
		if kept, err := filepath.Glob(filepath.Join(r.state, compose.KeptOfflineDir, "*.json")); err != nil || len(kept) != 1 {
			t.Fatalf("kept files = %v, %v, want 1", kept, err)
		}
		if n := pending(t, r); n != 0 {
			t.Fatalf("%d records still pending", n)
		}
		if n := reconciled(t, r); n != 0 {
			t.Fatalf("%d unproven disclosures committed", n)
		}
		offline(t, r, 0, 1)
		mustRender(t, r, 0)
		if n := reconciled(t, r); n != 1 {
			t.Fatalf("next outage reconciled %d records, want 1", n)
		}
	}

	t.Run("token_key_rotation", func(t *testing.T) {
		r := boot(t)
		mustRender(t, r, 0)
		offline(t, r, 0, 1)
		execRaw(t, r.db, fmt.Sprintf(`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_c_rotate', '%s', 'rotate-dek', NULL, NULL, NULL, %s)`, cAdmin, ts))
		seedOrigins(t, r.db)
		if _, err := revisionSvc(t, r.db).RotateTokenKey(t.Context(), service.LocalPrincipal(domain.PrincipalID(cAdmin))); err != nil {
			t.Fatal(err)
		}
		// The Date header has whole seconds, so a record from this same second
		// still looks ahead of the server and is correctly retried, not set aside.
		time.Sleep(1100 * time.Millisecond)
		wantRecovered(t, r, mustRender(t, r, 0))
	})

	t.Run("slow_client_clock", func(t *testing.T) {
		r := boot(t)
		mustRender(t, r, -10*time.Minute)
		offline(t, r, -10*time.Minute, 1)
		wantRecovered(t, r, mustRender(t, r, 0))
	})

	// One over the API's upload bound, which is also the per-minute budget: the
	// first pass must make durable progress even though the rest is throttled.
	t.Run("more_records_than_one_upload", func(t *testing.T) {
		r := boot(t)
		mustRender(t, r, 0)
		offline(t, r, 0, 61)
		code, stderr := r.render(0)
		if strings.Contains(stderr, "WARNING") {
			t.Fatalf("good records were set aside: %s", stderr)
		}
		if n := reconciled(t, r); n < 60 {
			t.Fatalf("first pass (exit %d) reconciled %d records, want at least 60; stderr=%s", code, n, stderr)
		}
	})
}
