package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

type connectionModule struct {
	adapter.Module
	test func(context.Context, adapter.ConnectionRequest) error
}

func (m connectionModule) TestConnection(ctx context.Context, req adapter.ConnectionRequest) (adapter.Connection, error) {
	return adapter.Connection{}, m.test(ctx, req)
}

// Only a failure after the module passed its gate is the provider's; the
// caller's authority, audit and input failures pass through unchanged (#2333).
func TestConnectionTestRefusesOnlyProviderFailures(t *testing.T) {
	failure := errors.New("failure")
	pass := func(context.Context) error { return nil }
	deny := func(context.Context) error { return failure }
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	dial := func(ctx context.Context, req adapter.ConnectionRequest) error {
		if err := req.Gate(ctx); err != nil {
			return err
		}
		return failure
	}
	for name, c := range map[string]struct {
		ctx     context.Context
		req     adapter.ConnectionRequest
		test    func(context.Context, adapter.ConnectionRequest) error
		refused bool
	}{
		"provider":     {t.Context(), adapter.ConnectionRequest{Gate: pass}, dial, true},
		"input":        {t.Context(), adapter.ConnectionRequest{Gate: pass}, func(context.Context, adapter.ConnectionRequest) error { return failure }, false},
		"authority":    {t.Context(), adapter.ConnectionRequest{Gate: deny}, dial, false},
		"caller gone":  {cancelled, adapter.ConnectionRequest{Gate: pass}, dial, false},
		"audit before": {t.Context(), adapter.ConnectionRequest{Gate: pass, BeforeEnvironmentCreate: deny}, func(ctx context.Context, req adapter.ConnectionRequest) error {
			if err := req.Gate(ctx); err != nil {
				return err
			}
			return req.BeforeEnvironmentCreate(ctx)
		}, false},
		"audit after": {t.Context(), adapter.ConnectionRequest{Gate: pass, AfterEnvironmentCreate: func(context.Context, error) error { return failure }}, func(ctx context.Context, req adapter.ConnectionRequest) error {
			if err := req.Gate(ctx); err != nil {
				return err
			}
			return req.AfterEnvironmentCreate(ctx, nil)
		}, false},
	} {
		_, err := testConnection(c.ctx, adapter.ForgejoProvider, connectionModule{test: c.test}, c.req)
		if !errors.Is(err, failure) || errors.Is(err, adapter.ErrReceiverUnreachable) != c.refused {
			t.Errorf("%s: error = %v, refused want %t", name, err, c.refused)
		}
	}
}
