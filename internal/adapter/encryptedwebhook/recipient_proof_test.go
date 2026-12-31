package encryptedwebhook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/encryptedreceiver"
)

// unbound is the destination of a target that is new or got new keys.
func unbound(h *harness) adapter.ConnectionRequest {
	destination := h.target().Destination
	destination.NumericID = 0
	return adapter.ConnectionRequest{Destination: destination, Gate: gate}
}

func TestANewTargetProvesTheRecipientKey(t *testing.T) {
	// The size of an envelope must not show which binding it holds, also when JSON escapes it.
	for _, secret := range []string{binding, "x", "quote\"\\and\nline", "größe-é"} {
		t.Run(secret, func(t *testing.T) {
			h := newHarnessV2(t, servesV2)
			h.receiver = h.newReceiver(servesV2, func(c *encryptedreceiver.Config) { c.Bindings = map[string]string{namespace: secret} })
			h.module.Binding = secret
			if _, err := h.module.TestConnection(t.Context(), unbound(h)); err != nil {
				t.Fatal(err)
			}
			if len(h.log) != 1+recipientProofs {
				t.Fatalf("%d requests, want %d", len(h.log), 1+recipientProofs)
			}
			for i, request := range h.log {
				if len(request.body) != len(h.log[0].body) {
					t.Fatalf("request %d has %d bytes, the first one %d", i, len(request.body), len(h.log[0].body))
				}
			}
			if h.module.Binding != secret {
				t.Fatal("the proof changed the binding")
			}
			// A target that is bound already gets one probe.
			if _, err := h.module.TestConnection(t.Context(), adapter.ConnectionRequest{Destination: h.target().Destination, Gate: gate}); err != nil {
				t.Fatal(err)
			}
			if len(h.log) != 2+recipientProofs {
				t.Fatalf("a bound target got %d probes, want 1", len(h.log)-1-recipientProofs)
			}
		})
	}
}

// A responder with both acknowledgement keys but without the identity can only guess.
func TestAResponderWithoutTheRecipientKeyIsRefused(t *testing.T) {
	h := newHarnessV2(t, servesV2)
	h.override = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ack, err := h.k.acker.SignAck(webhookenvelope.Digest(body), idemOfV2(t, body), webhookenvelope.AckApplied, "")
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", webhookenvelope.AckContentTypeV2)
		_, _ = w.Write(ack)
	})
	_ = refusedOnce(t, h, func() {})
}

// The faults of a receiver that does decrypt. Each starts with the first wrong binding.
func TestAReceiverThatFailsTheProofIsRefused(t *testing.T) {
	for _, fault := range []string{"locks", "stops answering", "refuses for another reason"} {
		t.Run(fault, func(t *testing.T) {
			h := newHarnessV2(t, servesV2)
			locking := h.newReceiver(servesV2, func(c *encryptedreceiver.Config) { c.Bindings = map[string]string{namespace: "locked"} })
			refused := false
			h.override = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if refused && fault == "locks" {
					locking.ServeHTTP(w, r)
					return
				}
				if refused && fault == "stops answering" {
					panic(http.ErrAbortHandler)
				}
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				answer := httptest.NewRecorder()
				h.receiver.ServeHTTP(answer, r)
				signed := answer.Body.Bytes()
				ack, err := webhookenvelope.ParseAckV2(signed)
				if err != nil {
					t.Error(err)
				}
				refused = refused || ack.Status == webhookenvelope.AckRejected
				if ack.Status == webhookenvelope.AckRejected && fault == "refuses for another reason" {
					if signed, err = h.k.acker.SignAck(webhookenvelope.Digest(body), idemOfV2(t, body), webhookenvelope.AckRejected, "expired"); err != nil {
						t.Error(err)
					}
				}
				w.Header().Set("Content-Type", webhookenvelope.AckContentTypeV2)
				_, _ = w.Write(signed)
			})
			err := refusedOnce(t, h, func() { refused = false })
			// The server log names a network failure, as for the first probe.
			if errors.Is(err, adapter.ErrReceiverUnreachable) != (fault == "stops answering") {
				t.Fatalf("the operator reads %q", err)
			}
		})
	}
}

// refusedOnce allows for the chance that the random probes hide the fault: at most 17 in
// 65,536 for one proof. Before each proof the receiver starts again.
func refusedOnce(t *testing.T, h *harness, restart func()) error {
	t.Helper()
	for range 2 {
		restart()
		_, err := h.module.TestConnection(t.Context(), unbound(h))
		// The worker does not repeat a forged acknowledgement, so wrong bindings go out once.
		if errors.Is(err, adapter.ErrRecipientProof) && errors.Is(err, adapter.ErrAckForged) {
			if refusal := adapter.ConnectionRefusal(adapter.EncryptedWebhookProvider, err).Error(); !strings.HasPrefix(refusal, "connection test refused: the receiver did not prove that it holds the recipient key") {
				t.Fatalf("the user reads %q", refusal)
			}
			return err
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("the target was accepted twice")
	return nil
}

// deadlines records which deliveries have a time limit.
type deadlines struct {
	API
	set []bool
}

func (d *deadlines) Deliver(ctx context.Context, delivery Delivery) (webhookenvelope.Ack, error) {
	_, ok := ctx.Deadline()
	d.set = append(d.set, ok)
	return d.API.Deliver(ctx, delivery)
}

func TestTheProofStopsForItsCaller(t *testing.T) {
	const allowed = 5
	for _, stop := range []string{"gate", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			h := newHarnessV2(t, servesV2)
			api := &deadlines{API: h.module.API}
			h.module.API = api
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request, gates := unbound(h), 0
			request.Gate = func(ctx context.Context) error {
				if _, ok := ctx.Deadline(); ok {
					t.Error("the time limit of the proof reaches the gate")
				}
				if gates++; gates <= allowed {
					return nil
				}
				if stop == "cancel" {
					cancel()
					return nil
				}
				return adapter.ErrUnauthorized
			}
			_, err := h.module.TestConnection(ctx, request)
			want := adapter.ErrUnauthorized
			if stop == "cancel" {
				want = context.Canceled
			}
			if !errors.Is(err, want) || errors.Is(err, adapter.ErrRecipientProof) {
				t.Fatalf("error = %v, want %v and no failed proof", err, want)
			}
			if len(h.log) != allowed {
				t.Fatalf("%d requests, want %d", len(h.log), allowed)
			}
			if api.set[0] || slices.Contains(api.set[1:], false) {
				t.Fatalf("deliveries with a time limit: %v, want all but the first", api.set)
			}
		})
	}
}
