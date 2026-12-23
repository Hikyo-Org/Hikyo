package isolation

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/oidcfed"
	"github.com/Hikyo-Org/hikyo/internal/scimproto"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

const (
	fencedEnvironment = "/orgs/" + cOrg + "/projects/" + cPrj + "/environments/" + cEnv
	fencedDelivery    = fencedEnvironment + "/delivery"
	// strictOperation is a business operation that checks the generation up front.
	strictOperation = fencedEnvironment + "/settings"
)

// configFenceRig serves the real HTTP stack with a workload credential that may
// fetch. A managed instance is at configuration generation 1.
type configFenceRig struct {
	db              *store.DB
	managed         *service.SelfConfig
	scim            *service.SCIM
	api             *server.API
	url             string
	admin, workload string
}

type fencedAnswer struct {
	status      int
	retryAfter  string
	contentType string
	body        []byte
}

func newConfigFenceRig(t *testing.T, db *store.DB, adopt bool) *configFenceRig {
	t.Helper()
	auth := authService(t, db)
	managed := &service.SelfConfig{DB: db, Keyring: auth.Keyring, Auth: auth, NodeID: "local", Seed: func() (map[string]string, error) {
		return map[string]string{"HIKYO_UPDATE_CHANNEL": "off"}, nil
	}}
	if adopt {
		auth.SelfConfig = managed // setup then creates the managed binding
	}
	admin := bootstrapAdmin(t, db, adminOpts{username: "fence-admin", displayName: "Fence Admin", password: "correct horse battery staple fence", auth: auth, login: true})
	if err := managed.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedComposeCatalogue(t, db)
	_, tokenFile := (&composeRig{db: db}).mintWorkload(t)
	workload, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := &configFenceRig{db: db, managed: managed, scim: &service.SCIM{DB: db, Auth: auth}, admin: admin.token, workload: strings.TrimSpace(string(workload))}
	r.api = &server.API{
		Auth: auth, SelfConfig: managed, Delivery: deliverySvc(t, db),
		Settings: &service.ProjectSettings{DB: db, Auth: auth}, SCIM: r.scim, SCIMWire: r.scim,
	}
	r.url = r.serve(t, r.api)
	return r
}

func (r *configFenceRig) serve(t *testing.T, a *server.API) string {
	t.Helper()
	srv := httptest.NewServer(server.New(a, nil))
	t.Cleanup(srv.Close)
	return srv.URL
}

func fenceGet(t *testing.T, base, path, token string) fencedAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+api.PathPrefix+path, nil)
	if err != nil {
		t.Error(err) // t.Fatal is not allowed: worker goroutines call this too
		return fencedAnswer{}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return fencedAnswer{}
	}
	body, err := io.ReadAll(resp.Body)
	if err := errors.Join(err, resp.Body.Close()); err != nil {
		t.Error(err)
	}
	if err := api.ValidateResponse(req, resp.StatusCode, resp.Header, body); err != nil {
		t.Errorf("GET %s violates the contract: %v", path, err)
	}
	return fencedAnswer{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), contentType: resp.Header.Get("Content-Type"), body: body}
}

func (r *configFenceRig) get(t *testing.T, path, token string) fencedAnswer {
	t.Helper()
	return fenceGet(t, r.url, path, token)
}

// installRollout records an applied rollout at the current generation.
func installRollout(t *testing.T, db *store.DB, command, stamp string) {
	t.Helper()
	execRaw(t, db, `INSERT INTO self_config_jobs(id,idempotency_key,principal_id,snapshot_id,revision,schema_version,expected_generation,generation,status,created_at,updated_at) SELECT 'job-fence','job-fence','fence-admin',desired_snapshot_id,desired_revision,schema_version,1,generation,'applied',`+ts+`,`+ts+` FROM self_config_binding`)
	execRaw(t, db, `INSERT INTO self_config_rollouts(job_id,enrollment_id,incarnation,command_json,response_json,sequence) SELECT 'job-fence','fence',incarnation,'{"command":`+command+`}','{"template_stamp":"`+stamp+`"}',1 FROM self_config_binding`)
}

func removeRollout(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, `DELETE FROM self_config_rollouts WHERE job_id='job-fence'`)
	execRaw(t, db, `DELETE FROM self_config_jobs WHERE id='job-fence'`)
}

func topologyCommand(node string) string {
	return `{"action":"submit","topology":{"before":{"ha":false,"node_id":"local"},"after":{"ha":false,"node_id":"` + node + `"}}}`
}

// TestConfigFenceRefusesStaleRuntimes drives every state another node, host
// process or restore can commit. Delivery checks the generation in its own
// transaction, so it must answer each state exactly as an operation that checks
// up front does: before authentication and without a trace of the fetch.
func TestConfigFenceRefusesStaleRuntimes(t *testing.T) {
	binding := func(set string) func(*testing.T, *store.DB) {
		return func(t *testing.T, db *store.DB) {
			t.Helper()
			execRaw(t, db, `UPDATE self_config_binding SET `+set)
		}
	}
	states := []struct {
		name         string
		commit, undo func(*testing.T, *store.DB)
	}{
		{"newer generation", binding(`generation=generation+1`), binding(`generation=generation-1`)},
		{"suspended", binding(`suspended=TRUE`), binding(`suspended=FALSE`)},
		{"other owner", binding(`owner_instance_id='restored-'||owner_instance_id`), binding(`owner_instance_id=substr(owner_instance_id,10)`)},
		{"other incarnation", binding(`incarnation='restored-'||incarnation`), binding(`incarnation=substr(incarnation,10)`)},
		{"deployment restore", func(t *testing.T, db *store.DB) { installRollout(t, db, `{"action":"restore"}`, "") }, removeRollout},
		{"other topology", func(t *testing.T, db *store.DB) {
			installRollout(t, db, topologyCommand("replacement"), "original-template")
		}, removeRollout},
		{"other template", func(t *testing.T, db *store.DB) {
			installRollout(t, db, topologyCommand("local"), "replacement-template")
		}, removeRollout},
	}
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newConfigFenceRig(t, db, true)
		owner, incarnation, err := db.RecoveryIdentity()
		if err != nil {
			t.Fatal(err)
		}
		r.managed.Deployment = newAuditDeployment(owner, incarnation)
		scimBase, scimToken := r.scimBinding(t)
		served := func(t *testing.T) {
			t.Helper()
			if got := r.get(t, fencedDelivery, r.workload); got.status != http.StatusOK {
				t.Fatalf("current runtime answered %d %s", got.status, got.body)
			}
			if got := r.get(t, fencedDelivery, ""); got.status != http.StatusUnauthorized {
				t.Fatalf("current runtime answered an unauthenticated fetch %d", got.status)
			}
			if got := r.get(t, scimBase, scimToken); got.status != http.StatusOK {
				t.Fatalf("current runtime answered SCIM %d %s", got.status, got.body)
			}
		}
		served(t)
		for _, state := range states {
			t.Run(state.name, func(t *testing.T) {
				state.commit(t, db)
				events := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`) + queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events`)
				want := r.get(t, strictOperation, r.admin)
				if want.status != http.StatusServiceUnavailable || want.retryAfter != "2" {
					t.Fatalf("strict operation answered %d, retry %q", want.status, want.retryAfter)
				}
				for name, request := range map[string]struct{ path, token string }{
					"fetch":                          {fencedDelivery, r.workload},
					"unauthenticated":                {fencedDelivery, ""},
					"unknown credential":             {fencedDelivery, "hik_unknown"},
					"refused before any transaction": {fencedDelivery + "?parameters=not-json", r.workload},
					"federated without federation":   {fencedDelivery, "header.payload.signature"},
				} {
					got := r.get(t, request.path, request.token)
					if got.status != want.status || got.retryAfter != want.retryAfter || got.contentType != want.contentType || !bytes.Equal(got.body, want.body) {
						t.Errorf("%s answered %d (retry %q) %s, want %d %s", name, got.status, got.retryAfter, got.body, want.status, want.body)
					}
				}
				if now := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`) + queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events`); now != events {
					t.Errorf("refused requests wrote %d audit events", now-events)
				}
				if got := r.get(t, "/auth/whoami", r.admin); got.status != http.StatusOK {
					t.Errorf("recovery operation answered %d %s", got.status, got.body)
				}
				// SCIM ranks authentication before the refusal, in its own shape.
				if got := r.get(t, scimBase, "hik_unknown"); got.status != http.StatusUnauthorized {
					t.Errorf("unauthenticated SCIM answered %d %s", got.status, got.body)
				}
				if got := r.get(t, scimBase, scimToken); got.status != http.StatusServiceUnavailable || got.retryAfter != "2" || got.contentType != scimproto.MediaType {
					t.Errorf("SCIM answered %d, retry %q, type %q", got.status, got.retryAfter, got.contentType)
				}
				state.undo(t, db)
				served(t)
			})
		}
		// The matching topology is not a stale state.
		installRollout(t, db, topologyCommand("local"), "original-template")
		served(t)
	})
}

func (r *configFenceRig) scimBinding(t *testing.T) (path, token string) {
	t.Helper()
	execRaw(t, r.db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) `+
		`VALUES ('g_oa_mm_fence', 'usr_orgadmin', 'manage-members', '`+cOrg+`', NULL, NULL, `+ts+`)`)
	seedOrigins(t, r.db)
	seedSCIMProvider(t, r.db, "fence", "https://fence.example.test", true)
	binding, err := r.scim.CreateBinding(t.Context(), service.LocalPrincipal(orgAdmin), cOrg,
		service.SCIMBindingInput{ProviderKind: domain.ProviderOIDC, ProviderSlug: "fence", SubjectSource: domain.SubjectSourceExternalID})
	if err != nil {
		t.Fatal(err)
	}
	mint, err := r.scim.MintCredential(t.Context(), service.LocalPrincipal(orgAdmin), cOrg, binding.ID, false, "")
	if err != nil {
		t.Fatal(err)
	}
	return "/orgs/" + cOrg + "/scim/v2/" + binding.ID + "/ServiceProviderConfig", mint.Token
}

// TestConfigFencePrecedesFederatedValidation covers a fetch with an ID token,
// whose validation charges the per-IP login limiter before any transaction. A
// stale runtime must not spend the allowance that administrators log in with.
func TestConfigFencePrecedesFederatedValidation(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newConfigFenceRig(t, db, true)
		limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB, PerIPPerMinute: 1})
		if err != nil {
			t.Fatal(err)
		}
		delivery := deliverySvc(t, db)
		delivery.Federation = &service.Federation{DB: db, Auth: authWithWindow(db), Admission: limiter, Cache: &oidcfed.Cache{Limiter: limiter}}
		federated := *r.api
		federated.Delivery = delivery
		base := r.serve(t, &federated)
		fetch := func() int { return fenceGet(t, base, fencedDelivery, "header.payload.signature").status }

		execRaw(t, db, `UPDATE self_config_binding SET generation=generation+1`)
		for range 3 {
			if got := fetch(); got != http.StatusServiceUnavailable {
				t.Fatalf("stale runtime answered %d", got)
			}
		}
		execRaw(t, db, `UPDATE self_config_binding SET generation=generation-1`)
		if got := fetch(); got != http.StatusUnauthorized {
			t.Fatalf("first validated fetch answered %d, want 401: refused fetches spent the allowance", got)
		}
		if got := fetch(); got != http.StatusTooManyRequests {
			t.Fatalf("second validated fetch answered %d, want 429 from an allowance of one", got)
		}
	})
}

// TestConfigFenceReadFailureStaysUnavailable fails only the read that the
// request makes. The answer is the retryable refusal, not a fault.
func TestConfigFenceReadFailureStaysUnavailable(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newConfigFenceRig(t, db, true)
		for name, settle := range map[string]func(context.Context) error{
			"first transaction": func(ctx context.Context) error {
				return tx.Read(ctx, db, func(context.Context, store.ReadRepos, *authz.TxAuthorizer) error {
					t.Error("domain work ran without a generation")
					return nil
				})
			},
			"separate transaction": db.SettleGeneration,
			"separate transaction that cannot begin": func(ctx context.Context) error {
				ctx, cancel := context.WithCancel(ctx)
				cancel()
				return db.SettleGeneration(ctx)
			},
		} {
			err := r.managed.Fenced(t.Context(), func(ctx context.Context) error {
				execRaw(t, db, `ALTER TABLE self_config_binding RENAME TO self_config_binding_gone`)
				err := settle(ctx)
				execRaw(t, db, `ALTER TABLE self_config_binding_gone RENAME TO self_config_binding`)
				return err
			})
			if !errors.Is(err, service.ErrSelfConfigUnavailable) || errors.Is(err, service.ErrSelfConfigFenced) {
				t.Errorf("%s: got %v, want unavailable, not fenced", name, err)
			}
		}
	})
}

// TestConfigFenceUnderConcurrentCommit commits a generation from another
// process while workloads poll. A poll that starts after the commit returned is
// refused until this node installs the generation, and served afterwards.
func TestConfigFenceUnderConcurrentCommit(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newConfigFenceRig(t, db, true)
		const (
			before int32 = iota
			committed
			installing
			installed
		)
		var phase atomic.Int32
		var polls [installed + 1]atomic.Int64
		stop := make(chan struct{})
		var workers sync.WaitGroup
		for range 4 {
			workers.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					start := phase.Load()
					got := r.get(t, fencedDelivery, r.workload)
					end := phase.Load()
					refused := got.status == http.StatusServiceUnavailable
					switch {
					case !refused && got.status != http.StatusOK:
						t.Errorf("poll answered %d %s", got.status, got.body)
					case start == committed && end == committed && !refused:
						t.Error("a poll that started after the commit ran on the replaced runtime")
					case start == installed && refused:
						t.Error("a poll that started after installation was refused")
					}
					if start == end {
						polls[start].Add(1)
					}
				}
			})
		}
		defer workers.Wait()
		defer close(stop)
		await := func(p int32) {
			t.Helper()
			deadline := time.Now().Add(time.Minute)
			for polls[p].Load() < 8 && !t.Failed() {
				if time.Now().After(deadline) {
					t.Errorf("phase %d saw %d polls", p, polls[p].Load())
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		await(before)
		// Host recovery is a real commit by another process. It requires this
		// node's heartbeat to be old, and the runtime here is not running.
		execRaw(t, db, `UPDATE self_config_nodes SET updated_at=`+ts)
		host := &service.SelfConfig{DB: db, Keyring: r.managed.Keyring, NodeID: "host"}
		status, err := host.Recover(t.Context(), 1)
		if err != nil {
			t.Error(err)
		}
		if status.Generation != 2 {
			t.Errorf("host recovery committed generation %d", status.Generation)
		}
		phase.Store(committed)
		await(committed)
		phase.Store(installing)
		if err := r.managed.ReconcileRuntime(t.Context()); err != nil {
			t.Error(err)
		}
		phase.Store(installed)
		await(installed)
	})
}

// TestConfigFenceCost compares each request with the same request on a server
// without a fence, so it states only what the fence adds.
func TestConfigFenceCost(t *testing.T) {
	wire := startPostgresWire(t)
	for _, runtime := range []string{"unmanaged", "managed", "managed with topology"} {
		t.Run(runtime, func(t *testing.T) {
			r := newConfigFenceRig(t, openPostgres(t), runtime != "unmanaged")
			if runtime == "managed with topology" {
				owner, incarnation, err := r.db.RecoveryIdentity()
				if err != nil {
					t.Fatal(err)
				}
				r.managed.Deployment = newAuditDeployment(owner, incarnation)
				installRollout(t, r.db, topologyCommand("local"), "original-template")
			}
			unfenced := *r.api
			unfenced.SelfConfig = nil
			unfencedURL := r.serve(t, &unfenced)
			var fetched struct {
				Cursor string `json:"cursor"`
			}
			delivered := r.get(t, fencedDelivery, r.workload).body
			if err := json.Unmarshal(delivered, &fetched); err != nil {
				t.Fatal(err)
			}
			cost := func(base, path, token string) wireCost {
				get := func() { fenceGet(t, base, path, token) }
				for range 6 { // prepare the statements on the pooled connection first
					get()
				}
				return wire.measure(get)
			}
			for _, tc := range []struct {
				name, path, token        string
				transactions, roundTrips int
			}{
				{"whoami", "/auth/whoami", r.admin, 0, 0},
				{"delivery", fencedDelivery, r.workload, 0, 1},
				{"unchanged delivery", fencedDelivery + "?cursor=" + url.QueryEscape(fetched.Cursor), r.workload, 0, 1},
				{"checked up front", strictOperation, r.admin, 1, -1},
			} {
				with, without := cost(r.url, tc.path, tc.token), cost(unfencedURL, tc.path, tc.token)
				transactions, roundTrips := with.transactions-without.transactions, with.roundTrips-without.roundTrips
				t.Logf("%s: %d transactions, %d round trips; the fence adds %d and %d", tc.name, with.transactions, with.roundTrips, transactions, roundTrips)
				if transactions != tc.transactions || (tc.roundTrips >= 0 && roundTrips != tc.roundTrips) {
					t.Errorf("%s: the fence adds %d transactions and %d round trips, want %d and %d\n%s", tc.name, transactions, roundTrips, tc.transactions, tc.roundTrips, strings.Join(with.statements, "\n"))
				}
				// Admission sets the round trips of a separate check; the
				// generation and topology are one of them.
				reads := 0
				for _, statement := range with.statements {
					if strings.HasPrefix(statement, "-- name: Coordination") {
						reads++
					}
				}
				if want := min(1, transactions+roundTrips); reads != want {
					t.Errorf("%s: reads the generation in %d statements, want %d", tc.name, reads, want)
				}
			}
		})
	}
}
