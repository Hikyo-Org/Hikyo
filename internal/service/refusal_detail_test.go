package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
)

func safeDetail(t *testing.T, err error) string {
	t.Helper()
	var sd interface{ SafeDetail() string }
	if !errors.As(err, &sd) {
		t.Fatalf("%v carries no SafeDetail", err)
	}
	return sd.SafeDetail()
}

func TestRefusalsCarryTheirReason(t *testing.T) {
	approval := errApprovalRequiredFor("env_prod")
	if !errors.Is(approval, ErrApprovalRequired) || !errors.Is(approval, domain.ErrConflict) {
		t.Fatalf("approval refusal lost its sentinel: %v", approval)
	}
	if d := safeDetail(t, approval); !strings.Contains(d, "env_prod requires an approved change request") {
		t.Errorf("approval detail = %q", d)
	}

	stale := errStalePreviewDetail()
	if !errors.Is(stale, ErrStalePreview) {
		t.Fatalf("stale preview lost its sentinel: %v", stale)
	}
	if d := safeDetail(t, stale); !strings.Contains(d, "--preview-token") || !strings.Contains(d, "hikyo revision rollback") {
		t.Errorf("stale preview detail = %q", d)
	}

	gh := authz.FederationIssuer{Type: domain.IssuerGitHubActions}
	err := checkBindingAgainstIssuer(gh, "hikyo://x", `{"event_name":"push"}`)
	if !errors.Is(err, ErrBindingImmutableID) || !strings.Contains(safeDetail(t, err), "github-actions requires job_workflow_ref") {
		t.Errorf("missing pins = %v", err)
	}
	err = checkBindingAgainstIssuer(authz.FederationIssuer{Type: domain.IssuerForgejo}, "hikyo://x", `{"event_name":"push"}`)
	if !errors.Is(err, ErrBindingImmutableID) || !strings.Contains(safeDetail(t, err), "Forgejo") {
		t.Errorf("forgejo binding = %v", err)
	}

	_, err = sanitizeProvenance("commit", strings.Repeat("a", 40)+strings.Repeat("b", 40))
	if !errors.Is(err, domain.ErrInvalid) || safeDetail(t, err) == "" {
		t.Errorf("provenance refusal = %v", err)
	}
}

func TestUnknownRuleTypeCarriesItsReason(t *testing.T) {
	_, err := checkClassifiedDeclaration("secret", schema.Declaration{Rule: &schema.Rule{Type: "strin"}}, schema.DefaultPresenceRules())
	if !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if d := safeDetail(t, err); !strings.Contains(d, `"strin"`) || !strings.Contains(d, "string, integer") {
		t.Errorf("detail = %q", d)
	}
}

func TestKeyCapacityRefusalNamesTheSetting(t *testing.T) {
	err := checkProjectKeyGrowth(2, 3, 2)
	if !errors.Is(err, ErrKeyCapacity) || !strings.Contains(safeDetail(t, err), "at most 2 keys") || !strings.Contains(safeDetail(t, err), "hikyo project capacity set") {
		t.Errorf("key capacity refusal = %v", err)
	}
}
