package operator

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hikyov1 "github.com/Hikyo-Org/hikyo/internal/operator/api/v1alpha1"
	opclient "github.com/Hikyo-Org/hikyo/internal/operator/client"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// Each failed fetch keeps the retain-and-backoff behavior (the error is
// returned) and the retained Secret, but reports its own Synced reason.
func TestFetchFailureReasons(t *testing.T) {
	unrelatedCA := selfSignedCAPEM(t)
	cases := []struct {
		name       string
		status     int
		untrusted  bool
		wantReason string
		wantText   string
	}{
		{"401", http.StatusUnauthorized, false, hikyov1.ReasonUnauthenticated, "sa credential mint --sa <id>"},
		{"untrusted certificate", http.StatusOK, true, hikyov1.ReasonTrustFailed, "spec.caBundle"},
		{"5xx", http.StatusServiceUnavailable, false, hikyov1.ReasonFetchFailed, "status 503"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cr := makeCR("app")
			owned := makeOwnedSecret(t, testScheme(t), cr, map[string][]byte{"API_KEY": []byte("stale")})
			h := newHarness(t, interceptor.Funcs{}, makeInstance(""), makeBootstrapSecret("boot", testInstance, "tok", true), owned, cr)
			h.stub.set(tc.status, "")
			if tc.untrusted {
				h.r.NewClientForURL = func(rawURL string, _ []byte, _ tlspolicy.Profile) (deliveryClient, error) {
					return opclient.NewClient(h.server.URL, unrelatedCA, "hikyo-operator/test")
				}
			}
			if _, err := h.reconcile("app"); err == nil {
				t.Fatal("a failed fetch must return the error so the controller backs off")
			}
			got := h.getCR("app")
			requireCond(t, got, hikyov1.ConditionSynced, metav1.ConditionFalse, tc.wantReason)
			if msg := meta.FindStatusCondition(got.Status.Conditions, hikyov1.ConditionSynced).Message; !strings.Contains(msg, tc.wantText) {
				t.Fatalf("message = %q, want it to contain %q", msg, tc.wantText)
			}
			if !hasEventReason(h.drainEvents(), tc.wantReason) {
				t.Fatalf("no %s Event emitted", tc.wantReason)
			}
			if got.Status.Lifecycle != hikyov1.LifecycleRetained {
				t.Fatalf("lifecycle = %q, want Retained", got.Status.Lifecycle)
			}
			if sec, _ := h.getSecret(testNS, testTarget); string(sec.Data["API_KEY"]) != "stale" {
				t.Fatal("a failed fetch changed the retained Secret")
			}
		})
	}
}

// Server vocabulary 1 is closed, so the operator-local reasons are reported
// as FetchFailed rather than skipping the whole report.
func TestReportFoldsLocalReasonsIntoVocabulary1(t *testing.T) {
	for _, reason := range []string{hikyov1.ReasonUnauthenticated, hikyov1.ReasonTrustFailed} {
		cr := makeCR("app")
		cr.Status.Conditions = []metav1.Condition{{Type: hikyov1.ConditionSynced, Status: metav1.ConditionFalse, Reason: reason}}
		if got := reportConditions(cr)[0].Reason; got != hikyov1.ReasonFetchFailed {
			t.Fatalf("%s reported as %q, want FetchFailed", reason, got)
		}
	}
}

// selfSignedCAPEM is a CA that signed nothing the harness server presents
// (httptest servers share one built-in certificate).
func selfSignedCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "unrelated CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
