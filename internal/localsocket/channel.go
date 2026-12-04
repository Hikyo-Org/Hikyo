package localsocket

import (
	"context"
	"net/http"
)

type publicKey struct{}

// WithPublic marks a request that did not arrive from local host access
// (DEC-24 exception E-23). refused reports the operator's choice to withhold
// instance authority from it.
func WithPublic(ctx context.Context, refused bool) context.Context {
	return context.WithValue(ctx, publicKey{}, refused)
}

// Public reports the mark WithPublic left.
func Public(ctx context.Context) (public, refused bool) {
	refused, public = ctx.Value(publicKey{}).(bool)
	return public, refused
}

// Classify returns ctx, marked public unless the request is from the host. Only
// the HTTP boundaries call it.
func Classify(ctx context.Context, r *http.Request, proxy func(addr string) bool, refuse bool) context.Context {
	if FromHost(r, proxy) {
		return ctx
	}
	return WithPublic(ctx, refuse)
}
