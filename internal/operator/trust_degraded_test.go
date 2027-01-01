package operator

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/deliverytarget"
	hikyov1 "github.com/Hikyo-Org/hikyo/internal/operator/api/v1alpha1"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// postQuantumURL names the instance whose client reports an ML-DSA-65 chain;
// the harness instance is classical.
const postQuantumURL = "https://pq.invalid"

func trustHarness(t *testing.T) (*harness, *bool) {
	t.Helper()
	pqInstance := makeInstance("")
	pqInstance.Name, pqInstance.UID, pqInstance.Spec.URL = "pq", "inst-uid-pq", postQuantumURL
	pqCR := makeCR("pq-app")
	pqCR.Spec.InstanceRef.Name, pqCR.Spec.Target.Name = "pq", "pq-target"
	pqCR.Spec.Auth.SecretRef.Name = "boot-pq"
	h := newHarness(t, interceptor.Funcs{},
		makeInstance(""), makeBootstrapSecret("boot", testInstance, "tok", true), makeCR("app"),
		pqInstance, makeBootstrapSecret("boot-pq", "pq", "tok", true), pqCR)
	h.stub.set(200, deliveryJSON(false, "v1:c", "v1:t", []deliveredKey{secretVal("API_KEY", "v")}, nil))
	allPQ := false
	build := h.r.NewClientForURL
	h.r.NewClientForURL = func(rawURL string, ca []byte, profile tlspolicy.Profile) (deliveryClient, error) {
		dc, err := build(rawURL, ca, profile)
		return authenticatedBy{deliveryClient: dc, pq: allPQ || rawURL == postQuantumURL}, err
	}
	return h, &allPQ
}

func (h *harness) mustReconcile(name string) *hikyov1.HikyoSecret {
	h.t.Helper()
	if _, err := h.reconcile(name); err != nil {
		h.t.Fatalf("reconcile %s: %v", name, err)
	}
	return h.getCR(name)
}

func reportsFor(t *testing.T, h *harness, name string) []apigen.DeliveryTargetReportRequest {
	t.Helper()
	return slices.DeleteFunc(decodeReports(t, h), func(r apigen.DeliveryTargetReportRequest) bool { return r.Target.Name != name })
}

func carriesTrustDegraded(r apigen.DeliveryTargetReportRequest) bool {
	return slices.ContainsFunc(r.Conditions, func(c apigen.DeliveryTargetCondition) bool { return c.Type == hikyov1.ConditionTrustDegraded })
}

func TestTrustDegradedConditionFollowsInstanceTrust(t *testing.T) {
	h, allPQ := trustHarness(t)
	first := h.mustReconcile("app")
	requireCond(t, first, hikyov1.ConditionTrustDegraded, metav1.ConditionTrue, hikyov1.ReasonClassicalTrust)
	requireCond(t, first, hikyov1.ConditionReady, metav1.ConditionTrue, hikyov1.ReasonReconciled)
	before := *meta.FindStatusCondition(first.Status.Conditions, hikyov1.ConditionTrustDegraded)

	h.clock = h.clock.Add(time.Minute)
	after := *meta.FindStatusCondition(h.mustReconcile("app").Status.Conditions, hikyov1.ConditionTrustDegraded)
	if after != before {
		t.Fatalf("unchanged trust rewrote the condition: %+v then %+v", before, after)
	}
	if got := reportsFor(t, h, "app"); len(got) != 1 || got[0].Vocabulary != 2 || !carriesTrustDegraded(got[0]) {
		t.Fatalf("reports = %+v, want one vocabulary 2 report with TrustDegraded", got)
	}

	if c := meta.FindStatusCondition(h.mustReconcile("pq-app").Status.Conditions, hikyov1.ConditionTrustDegraded); c != nil {
		t.Fatalf("post-quantum instance carries %+v", c)
	}

	*allPQ = true
	if c := meta.FindStatusCondition(h.mustReconcile("app").Status.Conditions, hikyov1.ConditionTrustDegraded); c != nil {
		t.Fatalf("condition not cleared once trust is post-quantum: %+v", c)
	}
}

// An older server offers vocabulary 1 only. It must never receive
// TrustDegraded, so the affected resource skips its whole report (ADR D4).
func TestOlderServerSkipsOnlyClassicalReportsUntilUpgraded(t *testing.T) {
	h, _ := trustHarness(t)
	h.stub.meta = vocabulary1Meta
	var events []string
	for range 3 {
		requireCond(t, h.mustReconcile("app"), hikyov1.ConditionReady, metav1.ConditionTrue, hikyov1.ReasonReconciled)
		h.mustReconcile("pq-app")
		events = append(events, h.drainEvents()...)
		h.clock = h.clock.Add(time.Minute)
	}
	if got := reportsFor(t, h, "app"); len(got) != 0 {
		t.Fatalf("older server received %+v", got)
	}
	if got := reportsFor(t, h, "pq-app"); len(got) == 0 || got[0].Vocabulary != 1 || carriesTrustDegraded(got[0]) {
		t.Fatalf("post-quantum reports = %+v, want vocabulary 1", got)
	}
	skipped := slices.DeleteFunc(events, func(e string) bool { return !strings.Contains(e, ReasonStatusReportSkipped) })
	if len(skipped) != 1 || !strings.Contains(skipped[0], "until the Hikyo server is upgraded") {
		t.Fatalf("skip events = %q, want one naming the remedy", skipped)
	}

	h.stub.meta = advertisingMeta
	h.clock = h.clock.Add(capabilityCacheTTL)
	h.mustReconcile("app")
	if got := reportsFor(t, h, "app"); len(got) != 1 || got[0].Vocabulary != 2 || !carriesTrustDegraded(got[0]) {
		t.Fatalf("reports after the server upgrade = %+v", got)
	}
}

// The fullest report there can be: every condition is stored, and the reconcile
// loses access right after it acquired its credential. Acquiring it cleared
// Designation, so the other ten fit the bound the API contract froze.
func TestFullestReportFitsTheFrozenBound(t *testing.T) {
	cr := makeCR("app")
	for _, typ := range deliverytarget.ConditionTypes(deliverytarget.Vocabulary) {
		meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type: typ, Status: metav1.ConditionTrue, Reason: deliverytarget.Reasons(deliverytarget.Vocabulary, typ)[0], Message: "stored",
		})
	}
	h := newHarness(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*hikyov1.HikyoSecretList); ok {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "hikyosecrets"}, "", context.DeadlineExceeded)
			}
			return c.List(ctx, list, opts...)
		},
	}, makeInstance(""), makeBootstrapSecret("boot", testInstance, "tok", true), cr)
	if _, err := h.reconcile("app"); err == nil {
		t.Fatal("a forbidden list should surface an error")
	}
	got := reportsFor(t, h, "app")
	if len(got) != 1 || len(got[0].Conditions) != deliverytarget.MaxConditions || !carriesTrustDegraded(got[0]) {
		t.Fatalf("reports = %+v, want one with %d conditions and TrustDegraded", got, deliverytarget.MaxConditions)
	}
	for _, c := range got[0].Conditions {
		if c.Type == hikyov1.ConditionDesignation {
			t.Fatalf("a report carries Designation: %+v", got[0].Conditions)
		}
	}
}

// The production factory on a bundle NewClient rejects: refused, not a panic.
func TestRejectedCABundleRetainsWithoutTrustCondition(t *testing.T) {
	inst := makeInstance("")
	inst.Spec.CABundle = base64.StdEncoding.EncodeToString([]byte("not PEM"))
	h := newHarness(t, interceptor.Funcs{}, inst, makeBootstrapSecret("boot", testInstance, "tok", true), makeCR("app"))
	h.r.NewClientForURL = nil
	if _, err := h.reconcile("app"); err == nil {
		t.Fatal("a rejected caBundle must fail the reconcile")
	}
	got := h.getCR("app")
	requireCond(t, got, hikyov1.ConditionSynced, metav1.ConditionFalse, hikyov1.ReasonFetchFailed)
	if c := meta.FindStatusCondition(got.Status.Conditions, hikyov1.ConditionTrustDegraded); c != nil {
		t.Fatalf("no client was built, yet %+v", c)
	}
}

// A refusal that never reaches the fetch still carries the current trust.
func TestTrustFollowsInstanceOnRefusals(t *testing.T) {
	h, allPQ := trustHarness(t)
	cr := h.mustReconcile("app")
	cr.Spec.ResyncInterval = "0s"
	if err := h.cl.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	*allPQ = true
	if _, err := h.reconcile("app"); err == nil {
		t.Fatal("0s must be refused")
	}
	if c := meta.FindStatusCondition(h.getCR("app").Status.Conditions, hikyov1.ConditionTrustDegraded); c != nil {
		t.Fatalf("stale condition on a refusal: %+v", c)
	}
}

// A server rolled back inside the capability cache window refuses vocabulary 2;
// the operator negotiates again instead of waiting the window out.
func TestRefusedVocabularyIsNegotiatedAgain(t *testing.T) {
	h, _ := trustHarness(t)
	h.stub.reportStatus = func(r apigen.DeliveryTargetReportRequest) int {
		if r.Vocabulary == 2 {
			return 422
		}
		return 204
	}
	h.mustReconcile("pq-app")
	h.stub.meta = vocabulary1Meta
	h.clock = h.clock.Add(time.Minute)
	h.mustReconcile("pq-app")
	got := reportsFor(t, h, "pq-app")
	if len(got) != 2 || got[1].Vocabulary != 1 {
		t.Fatalf("reports = %+v, want vocabulary 2 refused, then 1", got)
	}
}
