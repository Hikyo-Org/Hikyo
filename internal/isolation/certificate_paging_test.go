package isolation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/sshca"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The certificate lists hold every valid certificate across their pages and the
// 200 most recently ended ones (#2179).
const (
	seededValid = 650
	seededTied  = 30 // of the valid ones, created in one instant
	seededEnded = 150
	seededGone  = 100 // past expiry, not marked by anything
)

type seededCertificate struct {
	id                  string
	created, validUntil time.Time
	revoked             bool
}

func seededCertificates(now time.Time) []seededCertificate {
	base := now.Add(-48 * time.Hour)
	var out []seededCertificate
	for i := range seededValid {
		row := seededCertificate{id: fmt.Sprintf("seed_valid_%04d", i), created: base.Add(time.Duration(i) * time.Second), validUntil: now.Add(time.Hour)}
		if i < seededTied {
			row.created = base
		}
		out = append(out, row)
	}
	for i := range seededEnded {
		out = append(out, seededCertificate{id: fmt.Sprintf("seed_revoked_%04d", i), created: base.Add(time.Duration(i) * time.Second), validUntil: now.Add(time.Hour), revoked: true})
	}
	for i := range seededGone {
		out = append(out, seededCertificate{id: fmt.Sprintf("seed_gone_%04d", i), created: base.Add(time.Duration(i) * time.Second), validUntil: now.Add(-time.Hour + time.Duration(i)*time.Second)})
	}
	return out
}

// Ended rows finish when they were revoked or expired, so of the 250 the 100
// lapsed and the newest 100 revoked are kept.
const (
	seededKept    = "seed_revoked_0149"
	seededDropped = "seed_revoked_0000"
)

// checkCertificatePages reads every page at limit and checks what they hold.
func checkCertificatePages(t *testing.T, limit int, read func(after string, limit int) (ids []string, next string, truncated bool)) {
	t.Helper()
	seen := map[string]int{}
	after, pages, cut := "", 0, 0
	for {
		ids, next, truncated := read(after, limit)
		if len(ids) > service.CertificatePageLimit {
			t.Fatalf("limit %d: a page of %d certificates", limit, len(ids))
		}
		validHere := 0
		for _, id := range ids {
			// The certificate issued before seeding is valid too.
			if !strings.HasPrefix(id, "seed_gone_") && !strings.HasPrefix(id, "seed_revoked_") {
				validHere++
			}
		}
		if validHere > limit {
			t.Fatalf("limit %d: a page of %d valid certificates", limit, validHere)
		}
		if truncated {
			cut++
		}
		for _, id := range ids {
			seen[id]++
		}
		pages++
		if next == "" {
			break
		}
		after = next
	}
	if cut != 1 || seen[seededKept] != 1 || seen[seededDropped] != 0 {
		t.Fatalf("limit %d: history_truncated on %d pages, kept %d, dropped %d", limit, cut, seen[seededKept], seen[seededDropped])
	}
	// Each caller issues one certificate of its own before seeding.
	issued := 0
	for id, n := range seen {
		if !strings.HasPrefix(id, "seed_") {
			issued += n
		}
	}
	if issued != 1 {
		t.Fatalf("limit %d: the issued certificate listed %d times", limit, issued)
	}
	valid, ended := 0, 0
	for _, row := range seededCertificates(time.Now()) {
		switch {
		case seen[row.id] > 1:
			t.Fatalf("limit %d: %s listed %d times", limit, row.id, seen[row.id])
		case row.revoked || row.validUntil.Before(time.Now()):
			ended += seen[row.id]
			// Ordered by when they ended: every lapsed one and revoked 50 to 149.
			if want := strings.HasPrefix(row.id, "seed_gone_") || row.id >= "seed_revoked_0050"; want != (seen[row.id] == 1) {
				t.Fatalf("limit %d: %s retained = %v, want %v", limit, row.id, seen[row.id] == 1, want)
			}
		default:
			valid += seen[row.id]
		}
	}
	if valid != seededValid || ended != store.FinishedHistoryLimit {
		t.Fatalf("limit %d: listed %d valid and %d ended over %d pages", limit, valid, ended, pages)
	}
}

func TestCertificateListPagesEveryValidCertificate(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		svc := pkiSvc(t, db, &pkiClock{now: now})
		actor := service.LocalPrincipal(root)
		env := domain.Scope{Org: orgA, Project: prjA1, Env: envA1}
		if _, err := svc.CreateIssuer(ctx, actor, service.PKIIssuerRequest{Mode: "root", Name: "issuing", CommonName: "Paging CA", TTL: 365 * 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateProfile(ctx, actor, "web", pkiWebPolicy()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.BindProfile(ctx, actor, "web", string(orgA), string(prjA1), string(envA1)); err != nil {
			t.Fatal(err)
		}
		pkiGrant(t, db, "g_pki_page_issue", alice, domain.CapIssueCertificate, envA1)
		human := service.LocalPrincipal(alice)
		csr, _ := pkiCSR(t)
		issued, err := svc.IssueCertificate(ctx, human, env, service.CertificateIssueRequest{Profile: "web", CSRPEM: csr, DNSNames: []string{"api.svc.example.com"}})
		if err != nil {
			t.Fatal(err)
		}
		for i, row := range seededCertificates(now) {
			live := []string{"'issued'", "'renewed'", "'unknown'", "'issuing'"}
			state, revokedAt, reason := live[i%len(live)], "NULL", "NULL"
			if row.validUntil.Before(now) && i%2 == 0 {
				state = "'expired'"
			}
			if row.revoked {
				state, revokedAt, reason = "'revoked'", pkiStamp(db, row.created), "'unspecified'"
			}
			execRaw(t, db, `INSERT INTO pki_certificates (id,org_id,project_id,environment_id,profile_id,profile_name,issuer_id,serial,state,key_source,key_algorithm,key_fingerprint,common_name,sans,not_before,not_after,certificate_der,principal_id,principal_class,revoked_at,revocation_reason,issuing_deadline,created_at,updated_at)
SELECT '`+row.id+`',org_id,project_id,environment_id,profile_id,profile_name,issuer_id,'`+row.id+`',`+state+`,key_source,key_algorithm,key_fingerprint,common_name,sans,not_before,`+pkiStamp(db, row.validUntil)+`,certificate_der,principal_id,principal_class,`+revokedAt+`,`+reason+`,issuing_deadline,`+pkiStamp(db, row.created)+`,updated_at FROM pki_certificates WHERE id='`+issued.Certificate.ID+`'`)
		}
		for _, limit := range []int{7, service.CertificatePageLimit} {
			checkCertificatePages(t, limit, func(after string, limit int) ([]string, string, bool) {
				page, err := svc.ListCertificates(ctx, human, env, after, limit)
				if err != nil {
					t.Fatal(err)
				}
				ids := make([]string, len(page.Items))
				for i, item := range page.Items {
					ids[i] = item.ID
				}
				return ids, page.NextAfter, page.HistoryTruncated
			})
		}
		// An old client reads one page: it holds 500 valid rows, no ended one
		// taking a place.
		first, err := svc.ListCertificates(ctx, human, env, "", service.CertificatePageLimit)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range first.Items {
			if item.State == "revoked" || item.NotAfter.Before(now) {
				t.Fatalf("first page of more valid rows than it holds lists an ended one: %s", item.ID)
			}
		}
		for _, bad := range []string{"not-a-cursor", "1.\x00"} {
			if _, err := svc.ListCertificates(ctx, human, env, bad, 10); !errors.Is(err, domain.ErrInvalid) {
				t.Fatalf("bad cursor %q = %v", bad, err)
			}
		}
	})
}

func TestSSHCertificateListPagesEveryValidCertificate(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := context.WithoutCancel(tctx(t))
		env := domain.Scope{Org: orgA, Project: prjA1, Env: envA1}
		admin := service.LocalPrincipal(alice)
		execRaw(t, db, `INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('g_ssh_page_manage','usr_alice','manage-identities','org_a','prj_a1',NULL,`+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('g_ssh_page_read','usr_alice','read','org_a','prj_a1','env_a1',`+ts+`)`)
		ident := identitySvc(db)
		sa, err := ident.CreateServiceAccount(ctx, admin, prjScope(), "ssh-paging", domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		minted, err := ident.MintCredential(ctx, admin, prjScope(), sa.ID, service.MintRequest{})
		if err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('g_ssh_page_sa','`+string(sa.Principal)+`','read','org_a','prj_a1','env_a1',`+ts+`)`)
		node := newSSHNode(t, db)
		ca, err := node.svc.CreateCA(ctx, admin, env, service.CreateSSHCARequest{Name: "paging"})
		if err != nil {
			t.Fatal(err)
		}
		profile, err := node.svc.CreateProfile(ctx, admin, env, service.SSHProfileRequest{
			CAID: ca.ID, Name: "paging", Principals: []string{"deploy"}, KeyAlgorithms: []string{"ed25519"},
			DefaultTTLSeconds: 3600, MaxTTLSeconds: 3600, Enabled: true, Requesters: []string{string(sa.Principal)},
		})
		if err != nil {
			t.Fatal(err)
		}
		key, err := sshca.GenerateKey(sshca.AlgorithmEd25519)
		if err != nil {
			t.Fatal(err)
		}
		pub, err := sshca.PublicKeyOf(key)
		if err != nil {
			t.Fatal(err)
		}
		issued, err := node.svc.Issue(ctx, service.Bearer(minted.Value), env, service.IssueSSHCertificateRequest{
			ProfileID: profile.ID, PublicKey: sshca.AuthorizedKey(pub, "paging"), Principals: []string{"deploy"},
		})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		for i, row := range seededCertificates(now) {
			state, revokedAt, reason := "'issued'", "NULL", "NULL"
			if row.revoked {
				state, revokedAt, reason = "'revoked'", pkiStamp(db, row.created), "'explicit'"
			}
			execRaw(t, db, fmt.Sprintf(`INSERT INTO ssh_certificates (id,org_id,project_id,environment_id,ca_id,ca_key_id,profile_id,serial,key_id,principals,public_key_fingerprint,key_algorithm,key_origin,valid_after,valid_before,requester_principal_id,requester_class,state,revoked_at,revocation_reason,created_at)
SELECT '%s',org_id,project_id,environment_id,ca_id,ca_key_id,profile_id,%d,key_id,principals,public_key_fingerprint,key_algorithm,key_origin,valid_after,%s,requester_principal_id,requester_class,%s,%s,%s,%s FROM ssh_certificates WHERE id='%s'`,
				row.id, 1_000_000+i, pkiStamp(db, row.validUntil), state, revokedAt, reason, pkiStamp(db, row.created), issued.Certificate.ID))
		}
		for _, limit := range []int{7, service.CertificatePageLimit} {
			checkCertificatePages(t, limit, func(after string, limit int) ([]string, string, bool) {
				page, err := node.svc.ListCertificates(ctx, admin, env, after, limit)
				if err != nil {
					t.Fatal(err)
				}
				ids := make([]string, len(page.Items))
				for i, item := range page.Items {
					ids[i] = item.ID
				}
				return ids, page.NextAfter, page.HistoryTruncated
			})
		}
	})
}
