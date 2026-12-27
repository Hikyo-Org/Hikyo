package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

type connectionModule struct {
	adapter.Module
	test func(context.Context, adapter.ConnectionRequest) error
}

func (m connectionModule) TestConnection(ctx context.Context, req adapter.ConnectionRequest) (adapter.Connection, error) {
	return adapter.Connection{}, m.test(ctx, req)
}

// Only a failure after the module passed its gate is the provider's; the
// caller's authority, audit and input failures, and errors the server already
// names, pass through unchanged (#2333).
func TestConnectionTestRefusesOnlyProviderFailures(t *testing.T) {
	failure := errors.New("failure")
	pass := func(context.Context) error { return nil }
	deny := func(context.Context) error { return failure }
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	dialAnd := func(result error) func(context.Context, adapter.ConnectionRequest) error {
		return func(ctx context.Context, req adapter.ConnectionRequest) error {
			if err := req.Gate(ctx); err != nil {
				return err
			}
			return result
		}
	}
	dial := dialAnd(failure)
	before := func(ctx context.Context, req adapter.ConnectionRequest) error {
		if err := req.Gate(ctx); err != nil {
			return err
		}
		return req.BeforeEnvironmentCreate(ctx)
	}
	after := func(ctx context.Context, req adapter.ConnectionRequest) error {
		if err := req.Gate(ctx); err != nil {
			return err
		}
		return req.AfterEnvironmentCreate(ctx, nil)
	}
	auditFails := adapter.ConnectionRequest{Gate: pass, BeforeEnvironmentCreate: deny, AfterEnvironmentCreate: func(context.Context, error) error { return failure }}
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
		"audit before": {t.Context(), auditFails, before, false},
		"audit after":  {t.Context(), auditFails, after, false},
	} {
		_, err := testConnection(c.ctx, adapter.ForgejoProvider, connectionModule{test: c.test}, c.req)
		if !errors.Is(err, failure) || errors.Is(err, adapter.ErrConnectionRefused) != c.refused {
			t.Errorf("%s: error = %v, refused want %t", name, err, c.refused)
		}
	}

	// What the server already names keeps its own answer.
	for _, named := range []error{domain.ErrInvalid, domain.ErrConflict, domain.ErrNotFound, adapter.ErrSuperseded, adapter.ErrProviderBusy} {
		_, err := testConnection(t.Context(), adapter.ForgejoProvider, connectionModule{test: dialAnd(named)}, adapter.ConnectionRequest{Gate: pass})
		if !errors.Is(err, named) || errors.Is(err, adapter.ErrConnectionRefused) {
			t.Errorf("%v: error = %v, want unchanged", named, err)
		}
	}

	// A rotated encrypted-webhook endpoint is named without a request.
	rotated := func(context.Context, adapter.ConnectionRequest) error { return adapter.ErrDestinationID }
	_, err := testConnection(t.Context(), adapter.EncryptedWebhookProvider, connectionModule{test: rotated}, adapter.ConnectionRequest{Gate: pass})
	if !errors.Is(err, adapter.ErrConnectionRefused) {
		t.Errorf("rotated endpoint: error = %v", err)
	}
}
