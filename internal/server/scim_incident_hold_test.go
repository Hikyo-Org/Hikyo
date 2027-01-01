package server

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/scimproto"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// A push that an incident holds is a conflict without a scimType: `uniqueness` would tell
// the identity provider that a value is taken.
func TestSCIMErrorForAnIncidentHoldIsNoUniquenessViolation(t *testing.T) {
	held := scimError(fmt.Errorf("group update: %w", service.ErrIncidentHold))
	if held.Status != http.StatusConflict || held.SCIMType != "" || held.Detail == "" {
		t.Errorf("held push = %+v, want a 409 with a detail and no scimType", held)
	}
	if taken := scimError(service.ErrSCIMUniqueness); taken.Status != http.StatusConflict || taken.SCIMType != scimproto.TypeUniqueness {
		t.Errorf("duplicate value = %+v, want a 409 with uniqueness", taken)
	}
}
