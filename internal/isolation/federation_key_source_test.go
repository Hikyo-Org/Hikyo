package isolation

import (
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jwkssource"
	"github.com/Hikyo-Org/hikyo/internal/oidcfed"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A change to an issuer's key source or CA bundle ends trust in the keys cached
// before it, even when a later change restores the earlier settings.
func TestFederationKeySourceChangeEndsCachedTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		viaCA    bool
		age      time.Duration
		offline  bool
		noChange bool
	}{
		{name: "control: no change, issuer reachable", noChange: true},
		{name: "static round trip"},
		{name: "static round trip, near staleness bound", age: oidcfed.StalenessBound - time.Minute, offline: true},
		{name: "ca bundle round trip", viaCA: true},
		{name: "ca bundle round trip, issuer unreachable", viaCA: true, age: oidcfed.RefreshInterval + time.Minute, offline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				r := newFedRig(t, db)
				shape := oidctest.KubernetesShape("prod", "key-src", "uid-ks", "https://kubernetes.default.svc")
				refused := []string{shape.DefaultAudience}
				iss := r.configureIssuer(t, domain.IssuerKubernetes, refused)
				r.bindShape(t, "wl-key-src", shape, hikyoAudience)
				fetch := func(token string) error {
					_, err := r.del.Fetch(t.Context(), token, scopeEnv(orgA, prjA1, envA1), "", service.FetchOptions{})
					return err
				}
				update := func(source jwkssource.KeySource, bundle *string) {
					t.Helper()
					if _, err := r.fed.UpdateIssuer(t.Context(), service.LocalPrincipal(root), iss.ID, source, refused, bundle); err != nil {
						t.Fatal(err)
					}
				}

				warm, err := r.idp.MintShape(shape, hikyoAudience, r.clk.Now(), 30*time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if err := fetch(warm); err != nil {
					t.Fatalf("warm the cache: %v", err)
				}

				// Signed by the key the issuer is about to withdraw.
				withdrawn, err := r.idp.MintShape(shape, hikyoAudience, r.clk.Now().Add(tc.age), 30*time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				r.idp.PublishRetired = false
				if err := r.idp.Rotate(); err != nil {
					t.Fatal(err)
				}
				document, err := r.idp.JWKSDocument()
				if err != nil {
					t.Fatal(err)
				}

				switch {
				case tc.noChange:
					if err := fetch(withdrawn); err != nil {
						t.Fatalf("inside the refresh interval the cached key is expected to verify: %v", err)
					}
					return
				case tc.viaCA:
					other := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.idp.Server.Certificate().Raw}))
					update(jwkssource.RemoteDiscovery(), &other)
					empty := ""
					update(jwkssource.RemoteDiscovery(), &empty)
				default:
					update(staticKeySource(t, document), nil)
					if err := fetch(withdrawn); !errors.Is(err, domain.ErrUnauthenticated) {
						t.Fatalf("static mode admitted the withdrawn key: %v", err)
					}
					update(jwkssource.RemoteDiscovery(), nil)
				}
				r.idp.SetOffline(tc.offline)
				r.clk.advance(tc.age)

				if err := fetch(withdrawn); !errors.Is(err, domain.ErrUnauthenticated) {
					t.Fatalf("fetch with the withdrawn key = %v, want the uniform refusal", err)
				}
				r.idp.SetOffline(false)
				r.clk.advance(oidcfed.RefreshBackoff + time.Second)
				current, err := r.idp.MintShape(shape, hikyoAudience, r.clk.Now(), 30*time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if err := fetch(current); err != nil {
					t.Fatalf("fetch with the published key = %v, want acceptance", err)
				}
			})
		})
	}
}

// An edit undone while a request is in flight leaves equal settings, and the
// request must still be refused.
func TestFederationEditUndoneMidFlightIsRefused(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		shape := oidctest.KubernetesShape("prod", "key-src-race", "uid-ksr", "https://kubernetes.default.svc")
		refused := []string{shape.DefaultAudience}
		iss := r.configureIssuer(t, domain.IssuerKubernetes, refused)
		r.bindShape(t, "wl-key-src-race", shape, hikyoAudience)
		token, err := r.idp.MintShape(shape, hikyoAudience, r.clk.Now(), 30*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		document, err := r.idp.JWKSDocument()
		if err != nil {
			t.Fatal(err)
		}
		validated := false
		r.fed.OnValidated = func() {
			validated = true
			r.fed.OnValidated = nil
			for _, source := range []jwkssource.KeySource{staticKeySource(t, document), jwkssource.RemoteDiscovery()} {
				if _, err := r.fed.UpdateIssuer(t.Context(), service.LocalPrincipal(root), iss.ID, source, refused, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := r.del.Fetch(t.Context(), token, scopeEnv(orgA, prjA1, envA1), "", service.FetchOptions{}); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("edit undone mid-flight: %v, want the uniform refusal", err)
		}
		if !validated {
			t.Fatal("OnValidated was not called; the edit was not mid-flight")
		}
	})
}
