package oidcrp

import (
	"context"

	"github.com/Hikyo-Org/hikyo/internal/federationhttp"
)

// Discover reconstructs a provider via go-oidc NewProvider, which re-asserts
// the byte-exact issuer against the discovery document (A20): every refresh
// rebuilds from the document, never patches a cached endpoint set. The issuer
// passed here is the byte-exact string; NewProvider returns IssuerMismatchError
// when the document disagrees.
func Discover(ctx context.Context, issuer string) (*Provider, error) {
	return DiscoverWithPolicy(ctx, issuer, federationhttp.Policy{})
}
