package operator

import (
	"crypto/tls"
	"encoding/base64"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hikyov1 "github.com/Hikyo-Org/hikyo/internal/operator/api/v1alpha1"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// spec.tlsProfile reaches the real client: strict refuses a classical server
// before the credential is sent, and an instance without the field, as stored
// before it existed, is served as before.
func TestInstanceTLSProfileDecidesTheHandshake(t *testing.T) {
	classical := tlstest.PeerOptions{MinVersion: tls.VersionTLS13, Curves: []tls.CurveID{tls.X25519}}
	for _, tc := range []struct {
		name, profile string
		peer          tlstest.PeerOptions
		served        bool
	}{
		{"absent, classical server", "", classical, true},
		{"compat, classical server", "compat", classical, true},
		{"strict, classical server", "strict", classical, false},
		{"strict, hybrid server", "strict", tlstest.PeerOptions{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const bearer = "canary-bearer-1127-instance"
			peer := tlstest.StartPeer(t, tc.peer)
			inst := makeInstance("")
			inst.Spec.URL, inst.Spec.TLSProfile = peer.URL, tc.profile
			inst.Spec.CABundle = base64.StdEncoding.EncodeToString(peer.CertPEM)
			cr := makeCR("app")
			owned := makeOwnedSecret(t, testScheme(t), cr, map[string][]byte{"API_KEY": []byte("delivered")})
			h := newHarness(t, interceptor.Funcs{}, inst, makeBootstrapSecret("boot", testInstance, bearer, true), owned, cr)
			h.r.NewClientForURL = nil
			var logs strings.Builder
			h.r.Log = slog.New(slog.NewTextHandler(&logs, nil))
			// The peer answers no valid delivery, so the reconcile fails either way.
			if _, err := h.reconcile("app"); err == nil {
				t.Fatal("the reconcile accepted an invalid delivery")
			}
			if warned := strings.Contains(logs.String(), "compat TLS profile"); warned != (tc.profile != "strict") {
				t.Fatalf("compat warning = %v:\n%s", warned, logs.String())
			}
			if tc.served {
				if !slices.Contains(peer.Authorizations(), "Bearer "+bearer) {
					t.Fatalf("credential not delivered, got %q", peer.Authorizations())
				}
				return
			}
			if peer.Hits() != 0 || peer.RawContains(bearer) {
				t.Fatalf("a refused server received %d requests", peer.Hits())
			}
			got := h.getCR("app")
			requireCond(t, got, hikyov1.ConditionSynced, metav1.ConditionFalse, hikyov1.ReasonFetchFailed)
			if message := meta.FindStatusCondition(got.Status.Conditions, hikyov1.ConditionSynced).Message; !strings.Contains(message, "tls:") {
				t.Fatalf("condition message = %q, want the TLS error", message)
			}
			if secret, _ := h.getSecret(testNS, testTarget); string(secret.Data["API_KEY"]) != "delivered" {
				t.Fatal("a refused handshake changed the delivered Secret")
			}
		})
	}
}

// DEC-05: an instance that allows a classical key exchange is named once in the
// log, each instance on its own, and a strict one is not.
func TestCompatInstanceIsWarnedOnce(t *testing.T) {
	var out strings.Builder
	r := &HikyoSecretReconciler{Log: slog.New(slog.NewTextHandler(&out, nil))}
	for _, tc := range []struct{ name, profile string }{{"absent", ""}, {"explicit", "compat"}, {"hybrid", "strict"}} {
		inst := &hikyov1.HikyoInstance{
			ObjectMeta: metav1.ObjectMeta{Name: tc.name, UID: types.UID("uid-" + tc.name)},
			Spec:       hikyov1.HikyoInstanceSpec{TLSProfile: tc.profile},
		}
		r.warnCompat(inst)
		r.warnCompat(inst)
		want := 1
		if tc.profile == "strict" {
			want = 0
		}
		if got := strings.Count(out.String(), "instance="+tc.name); got != want {
			t.Fatalf("%s: warnings = %d, want %d:\n%s", tc.name, got, want, out.String())
		}
	}
}
