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
// caller's authority and input failures pass through unchanged. An audit failure
// passes through only where the refusal may say why: it runs only after a
// "not found", which a project-chosen origin must not show (#2333).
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
	chosen := adapter.Config{Origin: "https://ghes.internal/api/v3"}
	fixed := adapter.Config{Origin: "https://api.github.com"}
	with := func(cfg adapter.Config, req adapter.ConnectionRequest) adapter.ConnectionRequest {
		req.Config = cfg
		return req
	}
	for name, c := range map[string]struct {
		ctx     context.Context
		req     adapter.ConnectionRequest
		test    func(context.Context, adapter.ConnectionRequest) error
		refused bool
	}{
		"provider":            {t.Context(), with(chosen, adapter.ConnectionRequest{Gate: pass}), dial, true},
		"input":               {t.Context(), with(chosen, adapter.ConnectionRequest{Gate: pass}), func(context.Context, adapter.ConnectionRequest) error { return failure }, false},
		"authority":           {t.Context(), with(chosen, adapter.ConnectionRequest{Gate: deny}), dial, false},
		"caller gone":         {cancelled, with(chosen, adapter.ConnectionRequest{Gate: pass}), dial, false},
		"audit before":        {t.Context(), with(chosen, auditFails), before, true},
		"audit after":         {t.Context(), with(chosen, auditFails), after, true},
		"audit before, fixed": {t.Context(), with(fixed, auditFails), before, false},
		"audit after, fixed":  {t.Context(), with(fixed, auditFails), after, false},
	} {
		_, err := testConnection(c.ctx, adapter.GitHubActionsProvider, connectionModule{test: c.test}, c.req)
		refused := errors.Is(err, adapter.ErrReceiverUnreachable) || errors.Is(err, adapter.ErrConnectionRefused)
		if !errors.Is(err, failure) || refused != c.refused {
			t.Errorf("%s: error = %v, refused want %t", name, err, c.refused)
		}
	}

	// A rotated encrypted-webhook endpoint is named without a request.
	rotated := func(context.Context, adapter.ConnectionRequest) error { return adapter.ErrDestinationID }
	for provider, refused := range map[adapter.Provider]bool{adapter.EncryptedWebhookProvider: true, adapter.ForgejoProvider: false} {
		_, err := testConnection(t.Context(), provider, connectionModule{test: rotated}, adapter.ConnectionRequest{Gate: pass})
		if errors.Is(err, adapter.ErrConnectionRefused) != refused || errors.Is(err, adapter.ErrReceiverUnreachable) {
			t.Errorf("%s: error = %v, refused want %t", provider, err, refused)
		}
	}
}
