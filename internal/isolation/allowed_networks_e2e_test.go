package isolation

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/mcpserver"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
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
	forEnginesSequential(t, runAllowedNetworksAuthentication)
}

func runAllowedNetworksAuthentication(t *testing.T, db *store.DB) {
	rig := newFedRig(t, db)
	seedSecondOrg(t, db)
	shape := oidctest.KubernetesShape("prod", "deployer", "uid-9f2c", "https://kubernetes.default.svc")
	rig.configureIssuer(t, domain.IssuerKubernetes, []string{shape.DefaultAudience})
	// The project with wire-shaped ids: a federated caller authenticates only in
	// the project that binds it, so the request must name that one.
	admin, project := service.LocalPrincipal(scopeAdmin), scopeProject(scopeOrg, scopeProj)
	sa, _ := rig.bindShapeIn(t, admin, project, "wl-networks", shape, hikyoAudience)
	setNetworks := func(confirm bool, networks ...string) error {
		t.Helper()
		_, err := rig.ident.SetAllowedNetworks(t.Context(), admin, project, sa.ID, networks, confirm)
		return err
	}
	minted, err := rig.ident.MintCredential(t.Context(), admin, project, sa.ID, service.MintRequest{})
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
	// An environment the account may not read: authentication runs first, so a
	// caller that passes it gets the uniform 404 and one that does not gets 401.
	path := fmt.Sprintf("%s/orgs/%s/projects/%s/environments/%s/delivery", api.PathPrefix, scopeOrg, scopeProj, scopeEnvID)
	fetch := func(token, remote string, forwarded ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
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
	err = setNetworks(false, "192.0.2.0/24")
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
	if err := setNetworks(false, "198.51.100.0/24"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("lockout not asked: %v", err)
	}
	if err := setNetworks(false, "192.0.2.0/24"); err != nil {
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
	if got := queryString(t, db, "SELECT nr.last_refused_ip FROM network_refusals nr JOIN machine_credentials mc ON mc.id = nr.credential_id WHERE mc.kind = 'oidc-federation' AND nr.service_account_id = '"+sa.ID+"'"); got != "203.0.113.9" {
		t.Fatalf("last refused address = %q", got)
	}

	// A revoked credential outside the list is only a revoked credential.
	extra, err := rig.ident.MintCredential(t.Context(), admin, project, sa.ID, service.MintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.ident.RevokeCredential(t.Context(), admin, project, sa.ID, extra.Credential.ID); err != nil {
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
	execRaw(t, db, "DELETE FROM network_refusals")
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
	execRaw(t, db, "UPDATE network_refusals SET window_start = window_start - 120")
	if err := signals.SealNetworkRefusals(t.Context()); err != nil {
		t.Fatal(err)
	}
	separate := eventCount(t, db, "identity.network_refused") - before
	if separate > 2*30 || separate >= flood {
		t.Fatalf("%d separate events for %d refusals", separate, flood)
	}
	summarised := queryInt(t, db, "SELECT COALESCE(SUM(window_total), 0) FROM network_refusals WHERE window_total <> window_events")
	if summarised != 0 {
		t.Fatalf("%d refusals left unsealed", summarised)
	}
	if eventCount(t, db, "identity.network_refusals_summarized") == 0 {
		t.Fatal("no summary after the flood stopped")
	}
	if got := summarisedRefusals(t, db) + separate; got != flood {
		t.Fatalf("events and summaries account for %d of %d refusals", got, flood)
	}

	// Counts outlive a deleted account until their summary is written, and are
	// gone after it.
	summaries := eventCount(t, db, "identity.network_refusals_summarized")
	execRaw(t, db, "UPDATE network_refusals SET window_total = window_events + 3 WHERE credential_id = '"+minted.Credential.ID+"'")
	if err := rig.ident.DeleteServiceAccount(t.Context(), admin, project, sa.ID); err != nil {
		t.Fatal(err)
	}
	// The account's current minute still counts against its limit. The sweep must
	// run in the minute the row belongs to, so one that crossed over repeats.
	clock := "SELECT unixepoch('now') / 60 * 60"
	if db.Engine() == store.EnginePostgres {
		clock = "SELECT floor(extract(epoch FROM clock_timestamp()) / 60)::bigint * 60"
	}
	for minute := int64(0); minute != queryInt(t, db, clock); {
		minute = queryInt(t, db, clock)
		execRaw(t, db, "DELETE FROM network_refusals WHERE credential_id = 'mcr_current'")
		execRaw(t, db, fmt.Sprintf("INSERT INTO network_refusals VALUES ('mcr_current', '%s', '%s', '%s', '', %s, %d, 1, 1, '')", sa.ID, scopeOrg, scopeProj, ts, minute))
		if err := signals.SealNetworkRefusals(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals WHERE credential_id = 'mcr_current'"); got != 1 {
		t.Fatal("the sweep dropped a counter of the current minute")
	}
	execRaw(t, db, "UPDATE network_refusals SET window_start = 0")
	if err := signals.SealNetworkRefusals(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, db, "identity.network_refusals_summarized"); got != summaries+1 {
		t.Fatalf("summaries after delete = %d, want %d", got, summaries+1)
	}
	if got := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals"); got != 0 {
		t.Fatalf("%d refusal rows outlive their credentials", got)
	}
}

// networksRig is one account with one token, behind the REST handler.
type networksRig struct {
	ident   *service.Identities
	signals *service.RefusalSignals
	sa      service.ServiceAccountView
	fetch   func(token, remote string, forwarded ...string) *httptest.ResponseRecorder
}

func newNetworksRig(t *testing.T, db *store.DB, trusted ...string) networksRig {
	t.Helper()
	identityFixtures(t, db)
	ident := identitySvc(db)
	sa, err := ident.CreateServiceAccount(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), "wl-flood", domain.ClassWorkload)
	if err != nil {
		t.Fatal(err)
	}
	var proxies []*net.IPNet
	for _, cidr := range trusted {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		proxies = append(proxies, network)
	}
	signals := service.NewRefusalSignals(db)
	signals.Deadline = 10 * time.Second
	handler := server.New(&server.API{
		Auth: authService(t, db), Environments: &service.Environments{DB: db}, Refusals: signals, TrustedProxies: proxies,
	}, nil)
	const path = api.PathPrefix + "/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fee/projects/prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fdd/environments"
	return networksRig{ident: ident, signals: signals, sa: sa, fetch: func(token, remote string, forwarded ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		r.RemoteAddr = remote
		r.Header.Set("Authorization", "Bearer "+token)
		for _, value := range forwarded {
			r.Header.Add("X-Forwarded-For", value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}}
}

func (r networksRig) mint(t *testing.T) service.MintResult {
	t.Helper()
	minted, err := r.ident.MintCredential(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), r.sa.ID, service.MintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return minted
}

// A thief who keeps presenting a refused token must not be able to stop the
// admin from revoking it or deleting its account.
func TestAllowedNetworksFloodDoesNotBlockRevocation(t *testing.T) {
	forEngines(t, runAllowedNetworksFloodDoesNotBlockRevocation)
}

func runAllowedNetworksFloodDoesNotBlockRevocation(t *testing.T, db *store.DB) {
	rig := newNetworksRig(t, db)
	admin := service.LocalPrincipal(identAdmin)
	stolen := rig.mint(t)
	others := []service.MintResult{rig.mint(t), rig.mint(t), rig.mint(t)}
	if err := setNetworks(t, rig.ident, admin, rig.sa.ID, true, "192.0.2.0/24"); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var refused atomic.Int64
	for range 16 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				token := stolen.Value
				if i%2 == 1 {
					token = others[i%len(others)].Value
				}
				if code := rig.fetch(token, outsideAddr).Code; code != http.StatusUnauthorized {
					t.Errorf("flooded refusal answered %d", code)
					return
				}
				refused.Add(1)
			}
		})
	}
	defer func() { close(stop); wg.Wait() }()
	for refused.Load() < 50 {
		if t.Failed() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, credential := range others {
		if err := rig.ident.RevokeCredential(t.Context(), admin, prjScope(), rig.sa.ID, credential.Credential.ID); err != nil {
			t.Errorf("revoke during a flood: %v", err)
		}
	}
	if err := rig.signals.SealNetworkRefusals(t.Context()); err != nil {
		t.Errorf("sweep during a flood: %v", err)
	}
	if err := rig.ident.DeleteServiceAccount(t.Context(), admin, prjScope(), rig.sa.ID); err != nil {
		t.Errorf("delete during a flood: %v", err)
	}
}

// Working requests write their last use on the row revocation writes. Requests
// in flight together must produce one write, however their addresses differ:
// a burst of writes fails a revocation on postgres.
func TestMachineCredentialUseIsWrittenOncePerInterval(t *testing.T) {
	forEngines(t, runMachineCredentialUseIsWrittenOncePerInterval)
}

func runMachineCredentialUseIsWrittenOncePerInterval(t *testing.T, db *store.DB) {
	rig := newNetworksRig(t, db)
	token := rig.mint(t)
	auth := authService(t, db)
	now := time.Now().UTC()
	auth.Now = func() time.Time { return now }
	resolve := func(address string) service.CallerActivity {
		t.Helper()
		ctx := service.TrackCallerActivity(audit.WithContext(t.Context(), audit.Context{
			SourceIP: address, CallerAddr: netip.MustParseAddr(address),
		}))
		if err := tx.Read(ctx, db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			_, err := az.AuthenticateCaller(ctx, token.Value, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		activity, ok := service.ResolvedCallerActivity(ctx)
		if !ok {
			t.Fatal("the token did not authenticate")
		}
		return activity
	}
	// Every activity is resolved before the first of its group is written, as
	// requests in flight together are.
	use := func(step string, after time.Duration, want string, addresses ...string) {
		t.Helper()
		now = now.Add(after)
		var inFlight []service.CallerActivity
		for _, address := range addresses {
			inFlight = append(inFlight, resolve(address))
		}
		for _, activity := range inFlight {
			now = now.Add(time.Millisecond)
			if err := auth.SlideIdleClock(t.Context(), token.Value, activity); err != nil {
				t.Fatal(err)
			}
		}
		if got := queryString(t, db, "SELECT last_used_ip FROM machine_credentials WHERE id = '"+token.Credential.ID+"'"); got != want {
			t.Fatalf("%s: last used from %q, want %q", step, got, want)
		}
	}
	use("first uses", 0, "192.0.2.1", "192.0.2.1", "192.0.2.2")
	use("new address too soon", 4*time.Second, "192.0.2.1", "192.0.2.3")
	use("new addresses after the interval", 2*time.Second, "192.0.2.4", "192.0.2.4", "192.0.2.5")

	stamp := func() string {
		return queryString(t, db, "SELECT CAST(last_used_at AS TEXT) FROM machine_credentials WHERE id = '"+token.Credential.ID+"'")
	}
	before := stamp()
	use("same address within the minute", 30*time.Second, "192.0.2.4", "192.0.2.4")
	if stamp() != before {
		t.Fatal("the same address was written again within the minute")
	}
	use("same address after the minute", 31*time.Second, "192.0.2.4", "192.0.2.4")
	if stamp() == before {
		t.Fatal("the same address was not written after the minute")
	}

	// A request that ends long after it authenticated is no later use than it
	// was, so it does not replace the address of a newer one.
	slow := resolve("192.0.2.6")
	use("newer use", 10*time.Second, "192.0.2.7", "192.0.2.7")
	now = now.Add(time.Hour)
	if err := auth.SlideIdleClock(t.Context(), token.Value, slow); err != nil {
		t.Fatal(err)
	}
	use("slow request ending late", 0, "192.0.2.7")
	// Nor does one that ends after the revocation look like a use after it.
	late := resolve("192.0.2.8")
	if err := rig.ident.RevokeCredential(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), rig.sa.ID, token.Credential.ID); err != nil {
		t.Fatal(err)
	}
	if err := auth.SlideIdleClock(t.Context(), token.Value, late); err != nil {
		t.Fatal(err)
	}
	use("request ending after the revocation", 0, "192.0.2.7")
}

func TestAllowedNetworksRefusalSummaryBounds(t *testing.T) {
	forEnginesSequential(t, runAllowedNetworksRefusalSummaryBounds)
}

func runAllowedNetworksRefusalSummaryBounds(t *testing.T, db *store.DB) {
	rig := newNetworksRig(t, db)
	token := rig.mint(t)
	if err := setNetworks(t, rig.ident, service.LocalPrincipal(identAdmin), rig.sa.ID, true, "192.0.2.0/24"); err != nil {
		t.Fatal(err)
	}
	// 2*30 separate events at most over one minute boundary, so at least one
	// window here sees more than 32 further addresses.
	for i := range 140 {
		if code := rig.fetch(token.Value, fmt.Sprintf("203.0.113.%d:1", i)).Code; code != http.StatusUnauthorized {
			t.Fatalf("refusal %d answered %d", i, code)
		}
	}
	execRaw(t, db, "UPDATE network_refusals SET window_start = window_start - 120")
	// More unsealed windows than one sweep takes: the next one finishes.
	execRaw(t, db, `INSERT INTO network_refusals SELECT 'mcr_gone_' || e.id, 'msa_gone', 'org_a', 'prj_a1', '', `+ts+`, 0, 0, 2, '' FROM (`+manyRows(120)+`) e`)
	for range 2 {
		if err := rig.signals.SealNetworkRefusals(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals WHERE window_total > window_events OR service_account_id = 'msa_gone'"); got != 0 {
		t.Fatalf("%d windows left after two sweeps", got)
	}
	if got := eventCount(t, db, "identity.network_refusals_summarized"); got < 121 {
		t.Fatalf("summaries = %d, want one per window", got)
	}
	payloads := queryStrings(t, db, "SELECT payload FROM audit_tenant_events WHERE type = 'identity.network_refusals_summarized' AND object_id = '"+token.Credential.ID+"'")
	truncated := false
	for payload := range strings.SplitSeq(payloads, "}") {
		addresses := strings.Count(payload, "203.0.113.")
		if addresses > 32 {
			t.Fatalf("summary lists %d addresses: %s", addresses, payload)
		}
		truncated = truncated || addresses == 32 && strings.Contains(strings.ReplaceAll(payload, " ", ""), `"addresses_complete":false`)
	}
	if !truncated {
		t.Fatalf("no summary says its address list is cut off: %s", payloads)
	}

	// A summarised window keeps no count, so a clock that steps back into its
	// minute cannot summarise the same refusals again.
	if got := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals WHERE credential_id = '"+token.Credential.ID+"' AND window_total = 0 AND window_events = 0"); got != 1 {
		t.Fatal("a summarised window kept its counts")
	}

	// A window ahead of the clock (it stepped back) moves to the current minute
	// with its counts, by the sweep or by the credential's next refusal, and is
	// summarised once, when that minute ends.
	const ahead = "4102444800"
	summaries := func(credential string) int64 {
		return queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.network_refusals_summarized' AND object_id = '"+credential+"'")
	}
	sweep := func() {
		t.Helper()
		if err := rig.signals.SealNetworkRefusals(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	execRaw(t, db, `INSERT INTO network_refusals VALUES ('mcr_ahead', 'msa_gone', 'org_a', 'prj_a1', '', `+ts+`, `+ahead+`, 0, 2, '')`)
	sweep()
	if got := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals WHERE credential_id = 'mcr_ahead' AND window_start < "+ahead+" AND window_total = 2 AND window_events = 0"); got != 1 || summaries("mcr_ahead") != 0 {
		t.Fatalf("ahead window: moved %d, summaries %d; want it moved and not yet summarised", got, summaries("mcr_ahead"))
	}
	execRaw(t, db, "UPDATE network_refusals SET window_start = window_start - 120 WHERE credential_id = 'mcr_ahead'")
	sweep()
	if got := summaries("mcr_ahead"); got != 1 {
		t.Fatalf("summaries of the moved window = %d, want 1", got)
	}
	own := " WHERE credential_id = '" + token.Credential.ID + "'"
	execRaw(t, db, "UPDATE network_refusals SET window_start = "+ahead+", window_total = window_events + 5"+own)
	total, before := queryInt(t, db, "SELECT window_total FROM network_refusals"+own), summaries(token.Credential.ID)
	rig.fetch(token.Value, "203.0.113.1:1")
	if got := queryInt(t, db, "SELECT window_total FROM network_refusals"+own+" AND window_start < "+ahead); got != total+1 || summaries(token.Credential.ID) != before {
		t.Fatalf("next refusal: total %d, summaries %d; want %d and %d", got, summaries(token.Credential.ID), total+1, before)
	}

	// A sweep that cannot run is unhealthy, whatever the other sweep says.
	execRaw(t, db, "DROP TABLE network_refusals")
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	rig.signals.Run(ctx)
	if health := rig.signals.RefusalHealth(); health.Healthy || health.Failures == 0 {
		t.Fatalf("a failing sweep reports %+v", health)
	}
}

// manyRows is a portable list of n distinct ids.
func manyRows(n int) string {
	return fmt.Sprintf("WITH RECURSIVE n(id) AS (SELECT 1 UNION ALL SELECT id + 1 FROM n WHERE id < %d) SELECT id FROM n", n)
}

func TestAllowedNetworksCallerAddress(t *testing.T) {
	forEngines(t, runAllowedNetworksCallerAddress)
}

func runAllowedNetworksCallerAddress(t *testing.T, db *store.DB) {
	rig := newNetworksRig(t, db, "fe80::/10")
	admin := service.LocalPrincipal(identAdmin)
	token := rig.mint(t)
	lastUsed := func() string {
		return queryString(t, db, "SELECT last_used_ip FROM machine_credentials WHERE id = '"+token.Credential.ID+"'")
	}
	stampAge := func(seconds int) {
		t.Helper()
		execRaw(t, db, "UPDATE machine_credentials SET last_used_at = '"+
			time.Now().UTC().Add(-time.Duration(seconds)*time.Second).Format("2006-01-02T15:04:05.000000Z")+"'")
	}

	// A new address is recorded well before the minute the same one waits, so
	// the lockout warning knows it.
	rig.fetch(token.Value, "192.0.2.1:1")
	rig.fetch(token.Value, "203.0.113.77:1")
	if got := lastUsed(); got != "192.0.2.1" {
		t.Fatalf("two hosts taking turns write on every request: %q", got)
	}
	stampAge(6)
	rig.fetch(token.Value, "203.0.113.77:1")
	if got := lastUsed(); got != "203.0.113.77" {
		t.Fatalf("new address not recorded within the minute: %q", got)
	}
	if err := setNetworks(t, rig.ident, admin, rig.sa.ID, false, "192.0.2.0/24"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("lockout of the newer address not asked: %v", err)
	}
	stamp := queryString(t, db, "SELECT CAST(last_used_at AS TEXT) FROM machine_credentials WHERE id = '"+token.Credential.ID+"'")
	rig.fetch(token.Value, "203.0.113.77:1")
	if got := queryString(t, db, "SELECT CAST(last_used_at AS TEXT) FROM machine_credentials WHERE id = '"+token.Credential.ID+"'"); got != stamp {
		t.Fatalf("the same address was written again within the minute: %s -> %s", stamp, got)
	}

	// A trusted proxy is itself no caller, with an IPv6 zone too.
	if err := setNetworks(t, rig.ident, admin, rig.sa.ID, true, "fe80::/64", "192.0.2.0/24"); err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{"[fe80::1]:1", "[fe80::1%eth0]:1"} {
		if code := rig.fetch(token.Value, remote).Code; code != http.StatusUnauthorized {
			t.Errorf("trusted proxy %s: %d", remote, code)
		}
		if code := rig.fetch(token.Value, remote, "192.0.2.9").Code; code != http.StatusNotFound {
			t.Errorf("caller behind %s: %d", remote, code)
		}
	}
	// A refused address is stored in the form a working one has.
	rig.fetch(token.Value, "[::ffff:203.0.113.9]:1")
	if got := queryString(t, db, "SELECT last_refused_ip FROM network_refusals WHERE credential_id = '"+token.Credential.ID+"'"); got != "203.0.113.9" {
		t.Errorf("refused mapped address stored as %q", got)
	}
	// A refusal that is counted late opens a new minute without replacing the
	// later one shown.
	execRaw(t, db, "UPDATE network_refusals SET window_start = 0, last_refused_ip = '198.51.100.9', last_refused_at = '2999-01-01T00:00:00.000000Z'")
	rig.fetch(token.Value, "203.0.113.10:1")
	if got := queryString(t, db, "SELECT last_refused_ip FROM network_refusals WHERE window_start > 0"); got != "198.51.100.9" {
		t.Errorf("an earlier refusal in a new minute replaced the latest one with %q", got)
	}
}

// Two saves at once: the direction of each is decided against the list the
// other left, so no interleaving widens under narrowing rights.
func TestAllowedNetworksConcurrentChanges(t *testing.T) {
	forEngines(t, runAllowedNetworksConcurrentChanges)
}

func runAllowedNetworksConcurrentChanges(t *testing.T, db *store.DB) {
	identityFixtures(t, db)
	ident := identitySvc(db)
	noReveal := service.Bearer(sessionWithWindows(t, db, identAdmin, envA1))
	sa, err := ident.CreateServiceAccount(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), "wl-race", domain.ClassWorkload)
	if err != nil {
		t.Fatal(err)
	}
	seedMachineReveal(t, db, "g_race_rd", sa.Principal, domain.CapRead, envA1)
	seedMachineReveal(t, db, "g_race_rv", sa.Principal, domain.CapReveal, envA1)
	for range 5 {
		execRaw(t, db, "UPDATE service_accounts SET allowed_networks = '192.0.2.0/24' WHERE id = '"+sa.ID+"'")
		halves := []string{"192.0.2.0/25", "192.0.2.128/25"}
		errs := make([]error, len(halves))
		var wg sync.WaitGroup
		for i, half := range halves {
			wg.Go(func() { errs[i] = setNetworks(t, ident, noReveal, sa.ID, true, half) })
		}
		wg.Wait()
		// Each half narrows the original, and widens what the other half left.
		first, second := errs[0], errs[1]
		if first != nil {
			first, second = second, first
		}
		if first != nil || !errors.Is(second, service.ErrDisclosureAuthority) {
			t.Fatalf("want one save and one refusal, got %v", errs)
		}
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

func TestAllowedNetworksOverMCP(t *testing.T) { forEnginesSequential(t, runAllowedNetworksOverMCP) }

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
	outside := call()
	unknown := mcpCall(t, handler, "hik_1_au_"+strings.Repeat("a", 43), "hikyo_list_environments",
		`{"org_id":"`+string(orgA)+`","project_id":"`+string(prjA1)+`"}`)
	if outside.Code != http.StatusUnauthorized || outside.Code != unknown.Code || outside.Body.String() != unknown.Body.String() {
		t.Fatalf("outside: %d %s, unknown token: %d %s", outside.Code, outside.Body.String(), unknown.Code, unknown.Body.String())
	}
	if got := eventCount(t, db, "identity.network_refused"); got != 1 {
		t.Fatalf("network refusal events = %d, want 1", got)
	}
}
