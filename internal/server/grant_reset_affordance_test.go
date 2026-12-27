package server_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

type brokenResetGrants struct{ stubGrants }

func (brokenResetGrants) List(context.Context, service.Actor, domain.Scope) ([]service.Membership, error) {
	return []service.Membership{{GrantID: "grn_1", Principal: "usr_1", Capability: domain.CapRead}}, nil
}

func (brokenResetGrants) CanResetCredential(context.Context, service.Actor, domain.Scope) (bool, error) {
	return false, errors.New("authorization read failed")
}

// The reset button's check must not cost the caller a listing they may read.
func TestGrantListSurvivesAFailedResetCheck(t *testing.T) {
	api := &server.API{Grants: brokenResetGrants{}}
	response, err := api.ListOrgGrants(t.Context(), apigen.ListOrgGrantsRequestObject{Org: "org_1"})
	if err != nil {
		t.Fatal(err)
	}
	list, ok := response.(apigen.ListOrgGrants200JSONResponse)
	if !ok || len(list.Items) != 1 || list.CanResetCredential == nil || *list.CanResetCredential {
		t.Fatalf("listing = %+v, want the row and can_reset_credential false", response)
	}
}
