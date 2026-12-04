package localsocket

import (
	"context"
	"net/http"
)

type channelKey struct{}

// channel is what a boundary established about how a request arrived. host is
// local host access; refused is the operator's choice to withhold instance
// authority from everything else (DEC-24, exception E-23).
type channel struct{ host, refused bool }

// Mark records local host access. Only the server that serves the CLI socket,
// and Classify for an opted-in loopback connection, call it.
func Mark(ctx context.Context) context.Context {
	return context.WithValue(ctx, channelKey{}, channel{host: true})
}

// WithPublic marks a request that did not arrive from local host access.
func WithPublic(ctx context.Context, refused bool) context.Context {
	return context.WithValue(ctx, channelKey{}, channel{refused: refused})
}

// Public reports whether ctx is anything other than local host access, and
// whether the operator refuses instance authority to it. A context nobody
// marked is public: host access is only ever claimed explicitly. The refusal
// is installed by the network listener and by Classify.
func Public(ctx context.Context) (public, refused bool) {
	c, marked := ctx.Value(channelKey{}).(channel)
	if !marked {
		return true, false
	}
	return !c.host, !c.host && c.refused
}

// Policy is the operator's channel configuration.
type Policy struct {
	// LoopbackIsHost also counts a direct loopback connection as host access
	// (HIKYO_ADMIN_LOOPBACK_IS_HOST).
	LoopbackIsHost bool
	// Refuse withholds instance authority from every other channel
	// (HIKYO_ADMIN_PUBLIC_CHANNEL=refuse).
	Refuse bool
}

// Classify returns ctx marked with the channel the request arrived on. Only
// the HTTP boundaries call it.
func Classify(ctx context.Context, r *http.Request, proxy func(addr string) bool, p Policy) context.Context {
	if public, _ := Public(r.Context()); !public {
		return Mark(ctx)
	}
	if p.LoopbackIsHost && directLoopback(r, proxy) {
		return Mark(ctx)
	}
	return WithPublic(ctx, p.Refuse)
}
