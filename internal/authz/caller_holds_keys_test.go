package authz

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// The affordances answer at the listing's own proof, so any other proof is
// refused before a grant is read (the authorizer here has no resolver).
func TestCallerHoldsKeysRefusesOtherProofs(t *testing.T) {
	env := domain.Scope{Org: "org", Project: "prj", Env: "env"}
	tok, ended := NewTxToken(), NewTxToken()
	ended.Invalidate()
	caller := Identity{Principal: "usr"}
	for _, tc := range []struct {
		name string
		p    Proof
		tok  *TxToken
	}{
		{"nil", nil, tok},
		{"system", &proof{kind: kindSystem, chain: env, tok: tok}, tok},
		{"other transaction", &proof{kind: kindTenant, chain: env, tok: NewTxToken()}, tok},
		{"ended transaction", &proof{kind: kindTenant, chain: env, tok: ended}, ended},
	} {
		if _, err := NewTxAuthorizer(nil, tc.tok).CallerHoldsKeys(t.Context(), caller, tc.p, nil, OpValueStage); err == nil {
			t.Errorf("%s proof was accepted", tc.name)
		}
	}
	project := domain.Scope{Org: env.Org, Project: env.Project}
	if _, err := NewTxAuthorizer(nil, tok).holdsKeys(t.Context(), caller, OpValueStage, project, nil, nil); err == nil {
		t.Error("a project proof answered an environment operation")
	}
}
