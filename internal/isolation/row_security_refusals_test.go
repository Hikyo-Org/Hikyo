package isolation

import (
	"context"
	"crypto/rand"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// runtimeLogin opens the server's database as HIKYO_DB_RUNTIME does: as a new login
// that does not own the tables, so row-level security binds it.
func runtimeLogin(t *testing.T, owner *store.DB) *store.DB {
	t.Helper()
	ctx := t.Context()
	ownerDSN := owner.PG().Config().ConnString()
	name := "hikyo_runtime_" + rand.Text()
	quoted := pgx.Identifier{name}.Sanitize()
	execRaw(t, owner, "CREATE ROLE "+quoted+" LOGIN PASSWORD 'pw'")
	t.Cleanup(func() {
		_, _ = owner.PG().Exec(context.Background(), "DROP OWNED BY "+quoted)
		_, _ = owner.PG().Exec(context.Background(), "DROP ROLE "+quoted)
	})
	login, err := url.Parse(ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	login.User = url.UserPassword(name, "pw")
	if err := upgrade.GrantRuntimeRole(ctx, upgrade.Config{Engine: "postgres", DSN: ownerDSN}, upgrade.RuntimeRole{DSN: login.String(), AccessDays: 90, SecurityDays: 365, AccessTypes: "[]"}); err != nil {
		t.Fatal(err)
	}
	runtime, err := store.Open(ctx, store.Config{Engine: store.EnginePostgres, DSN: login.String(), PostgresPoolMax: 1}, isolationAdmission(t, owner))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return runtime
}

// Network refusals of several orgs share one transaction, in the batch and in the sweep.
func TestRowSecurityKeepsRefusalBatchesApart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := seededDB(t, openPostgres)
	runtime := runtimeLogin(t, owner)
	var denials []authn.CapturedDenial
	for range authn.NetworkRefusalEventLimit + 1 {
		for _, org := range []string{"org_a", "org_b"} {
			id, err := audit.NewEventID()
			if err != nil {
				t.Fatal(err)
			}
			denials = append(denials, authn.CapturedDenial{
				Trail: audit.TrailTenant, Scope: domain.Scope{Org: domain.OrgID(org), Project: "prj"},
				Network: &authn.NetworkRefusal{ServiceAccountID: "sa_" + org, CredentialID: "cred_" + org, Address: "192.0.2.1"},
				Event: audit.Event{
					ID: id, Type: audit.EventNetworkRefused, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
					Actor: audit.Actor{Class: audit.ActorUnauthenticated}, Object: audit.Object{Type: "machine_credential", ID: "cred_" + org},
					Outcome: audit.OutcomeFailure, Origin: audit.OriginAPI,
					Payload: audit.Payload{"service_account_id": "sa_" + org, "credential_id": "cred_" + org, "credential_kind": "static", "address": "192.0.2.1"},
				},
			})
		}
	}
	write := func(run func(*authn.Resolver) error) {
		t.Helper()
		tx, err := runtime.BeginPostgres(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := run(authn.NewPG(tx)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	write(func(r *authn.Resolver) error { return r.RecordDenials(ctx, denials) })
	// Put everything in one window that has ended, also when the batch crossed a minute.
	execRaw(t, owner, "UPDATE network_refusals SET window_start = 0, window_events = 30, window_total = 31")
	write(func(r *authn.Resolver) error { return r.SealNetworkRefusals(ctx) })
	for _, org := range []string{"org_a", "org_b"} {
		var refused, summaries, foreign int
		if err := owner.PG().QueryRow(ctx, `SELECT count(*) FILTER (WHERE type = 'identity.network_refused'), count(*) FILTER (WHERE type = 'identity.network_refusals_summarized'),
 count(*) FILTER (WHERE payload::jsonb->>'credential_id' <> 'cred_' || org_id) FROM audit_tenant_events WHERE org_id = $1 AND type LIKE 'identity.network_refus%'`, org).Scan(&refused, &summaries, &foreign); err != nil {
			t.Fatal(err)
		}
		if refused != authn.NetworkRefusalEventLimit || summaries != 1 || foreign != 0 {
			t.Fatalf("%s: %d refusals, %d summaries, %d of another org", org, refused, summaries, foreign)
		}
	}
}
