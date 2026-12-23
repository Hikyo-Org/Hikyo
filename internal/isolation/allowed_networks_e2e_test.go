package isolation

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/mcpserver"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Allowed networks for service accounts (machine-identities ADR, amendment
// "allowed networks"), on both engines.

const (
	insideAddr  = "192.0.2.14:4000"
	outsideAddr = "203.0.113.9:4000"
	proxyAddr   = "10.1.2.3:4000"
)

func eventCount(t *testing.T, db *store.DB, kind string) int64 {
	t.Helper()
	return queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = '"+kind+"'")
}

func setNetworks(t *testing.T, ident *service.Identities, actor service.Actor, saID string, confirm bool, networks ...string) error {
	t.Helper()
	_, err := ident.SetAllowedNetworks(t.Context(), actor, prjScope(), saID, networks, confirm)
	return err
}

func TestAllowedNetworksAuthentication(t *testing.T) {
	forEngines(t, runAllowedNetworksAuthentication)
}

func runAllowedNetworksAuthentication(t *testing.T, db *store.DB) {
	rig := newFedRig(t, db)
	shape := oidctest.KubernetesShape("prod", "deployer", "uid-9f2c", "https://kubernetes.default.svc")
	rig.configureIssuer(t, domain.IssuerKubernetes, []string{shape.DefaultAudience})
	sa, _ := rig.bindShape(t, "wl-networks", shape, hikyoAudience)
	admin := service.LocalPrincipal(identAdmin)
	minted, err := rig.ident.MintCredential(t.Context(), admin, prjScope(), sa.ID, service.MintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	federated, err := rig.idp.MintShape(shape, hikyoAudience, rig.clk.Now(), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, proxies, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	auth := authService(t, db)
	signals := service.NewRefusalSignals(db)
	signals.Deadline = 10 * time.Second
	handler := server.New(&server.API{
		Auth: auth, Delivery: rig.del, Refusals: signals, TrustedProxies: []*net.IPNet{proxies},
	}, nil)
	// A well-formed address of nothing: authentication runs first, so a caller
	// that passes it gets the uniform 404 and one that does not gets 401. The
	// fixtures' short ids would be refused by the contract before either.
	path := api.PathPrefix + "/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fee/projects/prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fdd/environments/env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fcc/delivery"
	fetch := func(token, remote string, forwarded ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = remote
		r.Header.Set("Authorization", "Bearer "+token)
		for _, value := range forwarded {
			r.Header.Add("X-Forwarded-For", value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	want := func(name string, w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("%s: status %d, want %d: %s", name, w.Code, status, w.Body.String())
		}
	}
	lastUsed := func(kind string) string {
		return queryString(t, db, "SELECT last_used_ip FROM machine_credentials WHERE kind = '"+kind+"' AND service_account_id = '"+sa.ID+"'")
	}

	// Neither credential has a known address yet, so a first list asks.
	err = setNetworks(t, rig.ident, admin, sa.ID, false, "192.0.2.0/24")
	var detail interface{ SafeDetail() string }
	if !errors.Is(err, domain.ErrConflict) || !errors.As(err, &detail) || !strings.Contains(detail.SafeDetail(), minted.Credential.ID) {
		t.Fatalf("unknown address not named: %v", err)
	}
	// Without a list every address works, a proxy's included, and both
	// credential kinds record where they were used from.
	want("bearer, no list", fetch(minted.Value, insideAddr), http.StatusNotFound)
	want("federated, no list", fetch(federated, insideAddr), http.StatusNotFound)
	want("proxy, no list", fetch(minted.Value, proxyAddr), http.StatusNotFound)
	for _, kind := range []string{"hikyo-token", "oidc-federation"} {
		if got := lastUsed(kind); got != "192.0.2.14" {
			t.Fatalf("%s last used from %q", kind, got)
		}
	}
	// A list that would refuse a last working address asks too.
	if err := setNetworks(t, rig.ident, admin, sa.ID, false, "198.51.100.0/24"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("lockout not asked: %v", err)
	}
	if err := setNetworks(t, rig.ident, admin, sa.ID, false, "192.0.2.0/24"); err != nil {
		t.Fatalf("a list covering every known address asked anyway: %v", err)
	}

	want("bearer inside", fetch(minted.Value, insideAddr), http.StatusNotFound)
	want("federated inside", fetch(federated, insideAddr), http.StatusNotFound)
	want("mapped address", fetch(minted.Value, "[::ffff:192.0.2.20]:1"), http.StatusNotFound)
	want("forwarded inside", fetch(minted.Value, proxyAddr, "192.0.2.7"), http.StatusNotFound)

	unknown := fetch("hik_1_wl_"+strings.Repeat("a", 43), outsideAddr)
	unbound := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='identity.federation_refused'")
	for name, w := range map[string]*httptest.ResponseRecorder{
		"bearer outside":    fetch(minted.Value, outsideAddr),
		"federated outside": fetch(federated, outsideAddr),
		"proxy itself":      fetch(minted.Value, proxyAddr),
		"all hops trusted":  fetch(minted.Value, proxyAddr, "10.9.9.9"),
		"malformed chain":   fetch(minted.Value, proxyAddr, "not-an-address"),
		"no address":        fetch(minted.Value, "@"),
		"forwarded outside": fetch(minted.Value, proxyAddr, "192.0.2.7, 203.0.113.9"),
	} {
		want(name, w, http.StatusUnauthorized)
		if w.Body.String() != unknown.Body.String() {
			t.Fatalf("%s: refusal body %q differs from an unknown credential's %q", name, w.Body.String(), unknown.Body.String())
		}
	}
	if got := eventCount(t, db, "identity.network_refused"); got != 7 {
		t.Fatalf("network refusal events = %d, want 7", got)
	}
	if got := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='identity.federation_refused'"); got != unbound {
		t.Fatalf("a network refusal also recorded federation_refused: %d -> %d", unbound, got)
	}
	if got := queryString(t, db, "SELECT last_refused_ip FROM machine_credentials WHERE kind = 'oidc-federation' AND service_account_id = '"+sa.ID+"'"); got != "203.0.113.9" {
		t.Fatalf("last refused address = %q", got)
	}

	// A revoked credential outside the list is only a revoked credential.
	extra, err := rig.ident.MintCredential(t.Context(), admin, prjScope(), sa.ID, service.MintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.ident.RevokeCredential(t.Context(), admin, prjScope(), sa.ID, extra.Credential.ID); err != nil {
		t.Fatal(err)
	}
	before := eventCount(t, db, "identity.network_refused")
	want("revoked outside", fetch(extra.Value, outsideAddr), http.StatusUnauthorized)
	if eventCount(t, db, "identity.network_refused") != before {
		t.Fatal("a revoked credential was reported as a network refusal")
	}

	// A trail that cannot be written is a loud fault, not a quiet 401.
	execRaw(t, db, "ALTER TABLE audit_tenant_events RENAME TO audit_tenant_events_away")
	broken := fetch(minted.Value, outsideAddr)
	execRaw(t, db, "ALTER TABLE audit_tenant_events_away RENAME TO audit_tenant_events")
	want("audit write failure", broken, http.StatusInternalServerError)

	// Above 30 a minute per account the refusals are counted, not written one
	// by one. 70 concurrent refusals put at least 35 in one window whichever
	// minute boundary they straddle.
	execRaw(t, db, "UPDATE machine_credentials SET refusal_window_start = 0, refusal_window_events = 0, refusal_window_total = 0, refusal_window_addresses = ''")
	before = eventCount(t, db, "identity.network_refused")
	const flood = 70
	var wg sync.WaitGroup
	codes := make(chan int, flood)
	slots := make(chan struct{}, 4)
	for i := range flood {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			token := minted.Value
			if i%2 == 1 {
				token = federated
			}
			codes <- fetch(token, "203.0.113.50:1").Code
		})
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusUnauthorized {
			t.Fatalf("flooded refusal answered %d", code)
		}
	}
	// The flood stops. Age the windows out, as a quiet minute would, and let
	// the periodic sweep seal what no later refusal will.
	execRaw(t, db, "UPDATE machine_credentials SET refusal_window_start = refusal_window_start - 120 WHERE refusal_window_start > 0")
	if err := signals.SealNetworkRefusals(t.Context()); err != nil {
		t.Fatal(err)
	}
	separate := eventCount(t, db, "identity.network_refused") - before
	if separate > 2*30 || separate >= flood {
		t.Fatalf("%d separate events for %d refusals", separate, flood)
	}
	summarised := queryInt(t, db, "SELECT COALESCE(SUM(refusal_window_total), 0) FROM machine_credentials WHERE refusal_window_total <> refusal_window_events")
	if summarised != 0 {
		t.Fatalf("%d refusals left unsealed", summarised)
	}
	if eventCount(t, db, "identity.network_refusals_summarized") == 0 {
		t.Fatal("no summary after the flood stopped")
	}
	if got := summarisedRefusals(t, db) + separate; got != flood {
		t.Fatalf("events and summaries account for %d of %d refusals", got, flood)
	}

	// Deleting the account seals what it still holds.
	summaries := eventCount(t, db, "identity.network_refusals_summarized")
	execRaw(t, db, "UPDATE machine_credentials SET refusal_window_total = refusal_window_events + 3 WHERE kind = 'hikyo-token' AND revoked_at IS NULL")
	if err := rig.ident.DeleteServiceAccount(t.Context(), admin, prjScope(), sa.ID); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, db, "identity.network_refusals_summarized"); got != summaries+1 {
		t.Fatalf("summaries after delete = %d, want %d", got, summaries+1)
	}
}

// summarisedRefusals is how many refusals the summaries stand for that have no
// event of their own.
func summarisedRefusals(t *testing.T, db *store.DB) int64 {
	t.Helper()
	var total int64
	for payload := range strings.SplitSeq(queryStrings(t, db, "SELECT payload FROM audit_tenant_events WHERE type = 'identity.network_refusals_summarized'"), "}") {
		count, ok1 := jsonInt(payload, `"count":`)
		separate, ok2 := jsonInt(payload, `"separate_count":`)
		if ok1 && ok2 {
			total += count - separate
		}
	}
	return total
}

func jsonInt(document, key string) (int64, bool) {
	_, rest, found := strings.Cut(document, key)
	if !found {
		return 0, false
	}
	var n int64
	for _, r := range strings.TrimSpace(rest) {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int64(r-'0')
	}
	return n, true
}

func TestAllowedNetworksAuthority(t *testing.T) { forEngines(t, runAllowedNetworksAuthority) }

func runAllowedNetworksAuthority(t *testing.T, db *store.DB) {
	identityFixtures(t, db)
	ident := identitySvc(db)
	sa, err := ident.CreateServiceAccount(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), "wl-reach", domain.ClassWorkload)
	if err != nil {
		t.Fatal(err)
	}
	seedMachineReveal(t, db, "g_an_rd", sa.Principal, domain.CapRead, envA1)
	seedMachineReveal(t, db, "g_an_rv", sa.Principal, domain.CapReveal, envA1)
	noReveal := service.Bearer(sessionWithWindows(t, db, identAdmin, envA1))
	revealerUnproven := service.Bearer(sessionWithWindows(t, db, revealOnly))

	// Adding the first entry narrows: manage-identities is enough.
	if err := setNetworks(t, ident, noReveal, sa.ID, true, "192.0.2.0/24"); err != nil {
		t.Fatalf("narrow from any: %v", err)
	}
	if err := setNetworks(t, ident, noReveal, sa.ID, true, "192.0.2.0/25"); err != nil {
		t.Fatalf("narrow: %v", err)
	}
	// Widening, emptying included, takes reveal over what the account reaches.
	for _, wider := range [][]string{{"192.0.2.0/24"}, {"192.0.2.0/25", "2001:db8::/64"}, {}} {
		if err := setNetworks(t, ident, noReveal, sa.ID, true, wider...); !errors.Is(err, service.ErrDisclosureAuthority) {
			t.Fatalf("widen to %v without reveal: %v", wider, err)
		}
		if err := setNetworks(t, ident, revealerUnproven, sa.ID, true, wider...); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("widen to %v without reauthentication: %v", wider, err)
		}
	}
	revealer := service.Bearer(sessionWithWindows(t, db, identRevatr, envA1))
	if err := setNetworks(t, ident, revealer, sa.ID, true); err != nil {
		t.Fatalf("widen with the mint formula: %v", err)
	}
	if got := eventCount(t, db, "identity.service_account_networks_changed"); got != 3 {
		t.Fatalf("change events = %d, want 3", got)
	}
	last := queryString(t, db, "SELECT payload FROM audit_tenant_events WHERE type = 'identity.service_account_networks_changed' ORDER BY seq DESC LIMIT 1")
	for _, part := range []string{`192.0.2.0/25`, `widened`, `true`} {
		if !strings.Contains(last, part) {
			t.Fatalf("change payload %s lacks %q", last, part)
		}
	}

	// The list is visible on the account.
	if err := setNetworks(t, ident, noReveal, sa.ID, true, "2001:db8::/64"); err != nil {
		t.Fatal(err)
	}
	accounts, err := ident.ListServiceAccounts(t.Context(), noReveal, prjScope())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(accounts, func(a service.ServiceAccountView) bool { return a.ID == sa.ID })
	if i < 0 || !slices.Equal(accounts[i].AllowedNetworks, []string{"2001:db8::/64"}) {
		t.Fatalf("listed networks = %+v", accounts)
	}

	// Another project's account answers exactly like one that does not exist.
	other, err := ident.CreateServiceAccount(t.Context(), service.LocalPrincipal(identAdmin), scopeProject(orgA, prjA2), "wl-other", domain.ClassWorkload)
	if err != nil {
		t.Fatal(err)
	}
	foreign := setNetworks(t, ident, noReveal, other.ID, true, "192.0.2.0/24")
	absent := setNetworks(t, ident, noReveal, "msa_00000000-0000-0000-0000-000000000000", true, "192.0.2.0/24")
	if !errors.Is(foreign, domain.ErrNotFound) || !errors.Is(absent, domain.ErrNotFound) || foreign.Error() != absent.Error() {
		t.Fatalf("foreign %v, absent %v", foreign, absent)
	}
}

func TestAllowedNetworksOverMCP(t *testing.T) { forEngines(t, runAllowedNetworksOverMCP) }

func runAllowedNetworksOverMCP(t *testing.T, db *store.DB) {
	auth := authService(t, db)
	kr := probeKeyring(t, db)
	sealer, err := kr.MCPCursorSealer()
	if err != nil {
		t.Fatal(err)
	}
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES (`+
		`'g_an_mcp', 'usr_custodian', 'manage-identities', 'org_a', NULL, NULL, `+ts+`)`)
	cred := mintMCPAutomation(t, db, auth, scopeProject(orgA, prjA1), "au-networks", true)
	registry := mcpserver.NewRegistry()
	if err := mcpserver.RegisterProductionTools(registry, mcpserver.ProductionServices{
		Admission:     &service.MCPAdmission{DB: db},
		Environments:  &service.Environments{DB: db, Keyring: kr},
		Definitions:   &service.Keys{DB: db, Keyring: kr},
		Configuration: &service.Values{DB: db, Keyring: kr, Auth: auth},
		Pending:       &service.Revisions{DB: db, Keyring: kr, Auth: auth},
		Revisions:     &service.Revisions{DB: db, Keyring: kr, Auth: auth},
	}); err != nil {
		t.Fatal(err)
	}
	handler, err := mcpserver.New(mcpserver.Options{
		Registry: registry, ExternalOrigin: "https://hikyo.example.com", Version: "networks",
		CursorSealer: sealer,
		RecordMachineUse: func(ctx context.Context, presented string, activity service.CallerActivity) {
			if err := auth.SlideIdleClock(ctx, presented, activity); err != nil {
				t.Errorf("record use: %v", err)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func() *httptest.ResponseRecorder {
		return mcpCall(t, handler, cred.token, "hikyo_list_environments",
			`{"org_id":"`+string(orgA)+`","project_id":"`+string(prjA1)+`"}`)
	}
	ident := identitySvc(db)
	custodianActor := service.LocalPrincipal(custodian)
	set := func(network string) {
		t.Helper()
		if _, err := ident.SetAllowedNetworks(t.Context(), custodianActor, scopeProject(orgA, prjA1), cred.AccountID, []string{network}, true); err != nil {
			t.Fatal(err)
		}
	}
	// httptest.NewRequest presents 192.0.2.1.
	set("192.0.2.0/24")
	if w := call(); w.Code != http.StatusOK {
		t.Fatalf("inside: %d %s", w.Code, w.Body.String())
	}
	if got := queryString(t, db, "SELECT last_used_ip FROM machine_credentials WHERE id = '"+cred.CredentialID+"'"); got != "192.0.2.1" {
		t.Fatalf("mcp use recorded from %q", got)
	}
	set("192.0.2.1/32")
	execRaw(t, db, "UPDATE service_accounts SET allowed_networks = '198.51.100.0/24' WHERE id = '"+cred.AccountID+"'")
	if w := call(); w.Code != http.StatusUnauthorized {
		t.Fatalf("outside: %d %s", w.Code, w.Body.String())
	}
	if got := eventCount(t, db, "identity.network_refused"); got != 1 {
		t.Fatalf("network refusal events = %d, want 1", got)
	}
}
