package operator

import (
	"strings"
	"testing"

	hikyov1 "github.com/Hikyo-Org/hikyo/internal/operator/api/v1alpha1"
	opclient "github.com/Hikyo-Org/hikyo/internal/operator/client"
)

func TestUnauthorizedRemedyFitsTheCredentialMode(t *testing.T) {
	bootstrap := &hikyov1.HikyoSecret{}
	federated := &hikyov1.HikyoSecret{}
	federated.Spec.Auth.ServiceAccountRef = &hikyov1.LocalObjectRef{Name: "sa"}
	if got := withUnauthorizedRemedy(bootstrap, opclient.ErrUnauthorized).Error(); !strings.Contains(got, "bootstrap Secret") || !strings.Contains(got, "sa credential mint --sa <id>") {
		t.Fatalf("bootstrap remedy = %q", got)
	}
	got := withUnauthorizedRemedy(federated, opclient.ErrUnauthorized).Error()
	if strings.Contains(got, "bootstrap") || strings.Contains(got, "mint") || !strings.Contains(got, "federation") || !strings.Contains(got, "project") {
		t.Fatalf("federation remedy = %q", got)
	}
}
