package isolation

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A record that names a service account refuses its deletion before the first
// write. Revoking the credential works separately, and the account can be
// deleted once the record is gone.
func TestServiceAccountDeletionRefusesRetainedRecords(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		human := service.LocalPrincipal(alice)
		execRaw(t, db, `INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('g_retained_manage','usr_alice','manage-identities','org_a','prj_a1',NULL,`+ts+`)`)
		execRaw(t, db, `INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_retained','org_a','prj_a1','postgres','postgres://retained.example/db','verify-full','reader','usr_alice','active',`+ts+`)`)
		execRaw(t, db, `INSERT INTO approval_policies (id,org_id,project_id,min_approvals,request_ttl_seconds,created_by,created_at,updated_at) VALUES ('apol_retained','org_a','prj_a1',1,60,'usr_alice',`+ts+`,`+ts+`)`)
		execRaw(t, db, `INSERT INTO access_policies (id,org_id,project_id,capabilities,max_duration_seconds,min_approvals,request_ttl_seconds,created_by,created_at,updated_at) VALUES ('acp_retained','org_a','prj_a1','["reveal"]',60,1,60,'usr_alice',`+ts+`,`+ts+`)`)
		ident := identitySvc(db)
		for table, insert := range map[string]string{
			"dynamic_leases":            `INSERT INTO dynamic_leases (id,org_id,project_id,environment_id,provider_id,principal_id,principal_class,provider_handle,state,max_ttl_seconds,last_transition_at,next_attempt_at,created_at) VALUES ('rec_retained','org_a','prj_a1','env_a1','dpr_retained','PRINCIPAL','workload','role-retained','revoked',60,` + ts + `,` + ts + `,` + ts + `)`,
			"pending_changes":           `INSERT INTO pending_changes (id,org_id,project_id,environment_id,key_id,owner_id,operation,staged_from_revision,staged_from_entry,created_at) VALUES ('rec_retained','org_a','prj_a1','env_a1','key_a1','PRINCIPAL','unset',0,'',` + ts + `)`,
			"definitions_plans":         `INSERT INTO definitions_plans (id,org_id,project_id,created_by,created_at,expires_at,bundle,digest,base_schema_revision,env_revisions,protected_envs,diff,additive) VALUES ('rec_retained','org_a','prj_a1','PRINCIPAL',` + ts + `,` + ts + `,'','',0,'{}','[]','{}',TRUE)`,
			"approval_requests":         `INSERT INTO approval_requests (id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,version_ids,closed_version_ids,key_ids,preview_token_digest,base_revision,state,created_at,expires_at) VALUES ('rec_retained','org_a','prj_a1','env_a1','apol_retained',1,'PRINCIPAL','[]','[]','[]','',0,'merged',` + ts + `,` + ts + `)`,
			"approval_policy_bypassers": `INSERT INTO approval_policy_bypassers (id,org_id,project_id,policy_id,principal_id) VALUES ('rec_retained','org_a','prj_a1','apol_retained','PRINCIPAL')`,
			"access_policy_bypassers":   `INSERT INTO access_policy_bypassers (id,org_id,project_id,policy_id,principal_id) VALUES ('rec_retained','org_a','prj_a1','acp_retained','PRINCIPAL')`,
		} {
			sa, err := ident.CreateServiceAccount(ctx, human, prjScope(), "retained-"+table, domain.ClassAutomation)
			if err != nil {
				t.Fatal(err)
			}
			credential, err := ident.MintCredential(ctx, human, prjScope(), sa.ID, service.MintRequest{})
			if err != nil {
				t.Fatal(err)
			}
			execRaw(t, db, strings.ReplaceAll(insert, "PRINCIPAL", string(sa.Principal)))
			before := rowCounts(t, db)
			refused := func(when string) {
				t.Helper()
				err := ident.DeleteServiceAccount(ctx, human, prjScope(), sa.ID)
				if !errors.Is(err, domain.ErrServiceAccountRetention) || !errors.Is(err, domain.ErrConflict) {
					t.Fatalf("%s: deletion %s: %v", table, when, err)
				}
				var detail interface{ SafeDetail() string }
				if !errors.As(err, &detail) || !strings.Contains(detail.SafeDetail(), "Revoke its credentials") {
					t.Fatalf("%s: no operator guidance: %v", table, err)
				}
				assertRowCountsEqual(t, db, before)
			}
			refused("with a live credential")
			if got := authenticate(t, db, credential.Value); got.Principal != sa.Principal {
				t.Fatalf("%s: refused deletion changed the credential", table)
			}
			if err := ident.RevokeCredential(ctx, human, prjScope(), sa.ID, credential.Credential.ID); err != nil {
				t.Fatalf("%s: separate revocation: %v", table, err)
			}
			before = rowCounts(t, db)
			refused("after revocation")
			execRaw(t, db, "DELETE FROM "+table+" WHERE id='rec_retained'")
			if err := ident.DeleteServiceAccount(ctx, human, prjScope(), sa.ID); err != nil {
				t.Fatalf("%s: deletion without the record: %v", table, err)
			}
		}
	})
}

// Every reference to a principal or service account that does not cascade is either handled by
// service-account deletion or never names a service account. A new one fails
// here until it is placed.
func TestServiceAccountDeletionCoversEveryPrincipalReference(t *testing.T) {
	const (
		removed = "removed with the account"
		refuses = "refuses the deletion"
		people  = "no operation writes a service account here"
	)
	want := map[string]string{
		"grants.principal_id":                    removed,
		"pin_generations.principal_id":           removed,
		"rules.principal_id":                     removed,
		"service_accounts.principal_id":          removed,
		"machine_credentials.service_account_id": removed,

		"approval_requests.requester_principal_id": refuses,
		"definitions_plans.created_by":             refuses,
		"dynamic_leases.principal_id":              refuses,
		"pending_changes.owner_id":                 refuses,
		"pki_certificates.principal_id":            refuses,

		"access_policies.created_by":                   people,
		"access_policy_bypassers.principal_id":         refuses,
		"access_requests.requester_principal_id":       people,
		"access_votes.principal_id":                    people,
		"accounts.principal_id":                        people,
		"adapter_outbox.authority_principal_id":        people,
		"adapter_route_moves.authority_principal_id":   people,
		"adapters.authority_principal_id":              people,
		"approval_policies.created_by":                 people,
		"approval_policy_bypassers.principal_id":       refuses,
		"approval_votes.principal_id":                  people,
		"cli_reauth_handoffs.principal_id":             people,
		"developer_credentials.principal_id":           people,
		"dynamic_providers.authority_principal_id":     people,
		"instance_connections.principal_id":            people,
		"personal_value_notices.owner_principal_id":    people,
		"personal_values.owner_principal_id":           people,
		"pki_issuers.created_by":                       people,
		"pki_profile_bindings.created_by":              people,
		"pki_profiles.created_by":                      people,
		"registration_policies.authority_principal_id": people,
		"revision_pins.authority_principal_id":         people,
		"rotations.authority_principal_id":             people,
		"rotations.created_by":                         people,
		"scim_bindings.connection_principal_id":        people,
		"scim_credentials.principal_id":                people,
		"sessions.principal_id":                        people,
		"workspace_handoffs.principal_id":              people,
	}
	// The PostgreSQL backstop in DeleteServiceAccountAggregate matches these names.
	constraints := []string{
		"access_policy_bypassers_principal_id_fkey", "approval_policy_bypassers_principal_id_fkey",
		"approval_requests_requester_principal_id_fkey", "definitions_plans_created_by_fkey",
		"dynamic_leases_principal_id_fkey", "pending_changes_owner_id_fkey", "pki_certificates_principal_id_fkey",
	}
	forEngines(t, func(t *testing.T, db *store.DB) {
		// DISTINCT: one column can carry more than one foreign key.
		query := `SELECT DISTINCT m.name || '.' || f."from" || ' ' FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
			WHERE m.type = 'table' AND f."table" IN ('principals', 'service_accounts') AND f.seq = 0 AND f.on_delete <> 'CASCADE'`
		if db.Engine() == store.EnginePostgres {
			query = `SELECT DISTINCT c.conrelid::regclass::text || '.' || a.attname || ' ' FROM pg_constraint c
				JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
				WHERE c.contype = 'f' AND c.confrelid IN ('principals'::regclass, 'service_accounts'::regclass) AND c.confdeltype <> 'c'`
			for _, name := range constraints {
				if queryInt(t, db, "SELECT COUNT(*) FROM pg_constraint WHERE contype='f' AND conname='"+name+"'") != 1 {
					t.Errorf("no foreign key is named %s", name)
				}
			}
		}
		got := strings.Fields(queryStrings(t, db, query))
		slices.Sort(got)
		if expected := slices.Sorted(maps.Keys(want)); !slices.Equal(got, expected) {
			t.Fatalf("references without a cascade:\n got %v\nwant %v", got, expected)
		}
	})
}
