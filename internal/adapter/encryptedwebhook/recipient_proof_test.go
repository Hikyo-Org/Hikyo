package encryptedwebhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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

// proofHarness has a sender and a receiver of one protocol that share a binding.
func proofHarness(t *testing.T, protocol int, secret string) *harness {
	t.Helper()
	var h *harness
	which := servesV2
	switch protocol {
	case 1:
		h, which = newHarness(t), servesV1
	case 2:
		h = newHarnessV2(t, servesV2)
	case 3:
		h = newHarnessV3(t)
	}
	h.receiver = h.newReceiver(which, func(c *encryptedreceiver.Config) {
		c.Bindings = map[string]string{namespace: secret}
		if protocol == 3 {
			c.PreSharedKeys = []webhookenvelope.PinnedPSK{{PSK: h.k.psk}}
		}
	})
	h.module.Binding = secret
	return h
}

func TestANewTargetProvesTheRecipientKey(t *testing.T) {
	for _, protocol := range []int{1, 2, 3} {
		// The size of an envelope must not show which binding it holds, also when JSON escapes it.
		for _, secret := range []string{binding, "x", "a<b>&c", "quote\"\\and\nline", "größe-é"} {
			t.Run(fmt.Sprintf("protocol %d %q", protocol, secret), func(t *testing.T) {
				h := proofHarness(t, protocol, secret)
				if _, err := h.module.TestConnection(t.Context(), unbound(h)); err != nil {
					t.Fatal(err)
				}
				if len(h.log) != 17 {
					t.Fatalf("%d requests, want one probe and a proof of 16", len(h.log))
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
				if len(h.log) != 18 {
					t.Fatalf("a bound target got %d probes, want 1", len(h.log)-17)
				}
			})
		}
	}
}

// A responder could learn an order that stays the same, or guess one with few wrong bindings.
// Four random orders hold fewer than three different ones once in 600 million. Fewer than 10
// or more than 54 wrong bindings in 64 come once in 280 million.
func TestEachProofHasItsOwnOrder(t *testing.T) {
	h := proofHarness(t, 2, binding)
	orders, wrong := map[string]bool{}, 0
	for range 4 {
		h.log = nil
		if _, err := h.module.TestConnection(t.Context(), unbound(h)); err != nil {
			t.Fatal(err)
		}
		order := ""
		for _, request := range h.log[1:] {
			ack, err := webhookenvelope.ParseAckV2(request.resp)
			if err != nil {
				t.Fatal(err)
			}
			order += string(ack.Status) + " "
			if ack.Status == webhookenvelope.AckRejected {
				wrong++
			}
		}
		orders[order] = true
	}
	if len(orders) < 3 || wrong < 10 || wrong > 54 {
		t.Fatalf("%d of 64 bindings were wrong, in the orders %v", wrong, orders)
	}
}

// A receiver knows the binding and could send it back as a reason, which the server log
// would then hold.
func TestARefusalHidesAReasonThatIsUnknown(t *testing.T) {
	for status, kind := range map[webhookenvelope.AckStatus]error{webhookenvelope.AckConflict: adapter.ErrConflict, webhookenvelope.AckRejected: adapter.ErrRejected} {
		for reason, want := range map[string]string{binding: ": probe (another reason)", "generation_mismatch": ": probe (generation_mismatch)"} {
			if err := ackError(webhookenvelope.Ack{Status: status, Reason: reason}, "probe"); !errors.Is(err, kind) || err.Error() != kind.Error()+want {
				t.Errorf("%s with the reason %q = %v, want %v: %s", status, reason, err, kind, want)
			}
		}
	}
}

func TestTheWrongBindingIsNeverTheRightOne(t *testing.T) {
	for range 1000 {
		if other := otherBinding("A", 1); len(other) != 1 || other == "A" {
			t.Fatalf("the wrong binding is %q", other)
		}
	}
}

// A responder with every key but the identity can sign, and can only guess what to sign.
func TestAResponderWithoutTheRecipientKeyIsRefused(t *testing.T) {
	for _, protocol := range []int{1, 2, 3} {
		t.Run(fmt.Sprint("protocol ", protocol), func(t *testing.T) {
			h := proofHarness(t, protocol, binding)
			h.override = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				digest, kind := webhookenvelope.Digest(body), webhookenvelope.AckContentType
				var ack []byte
				var err error
				switch protocol {
				case 1:
					envelope, parseErr := webhookenvelope.ParseEnvelope(body)
					if parseErr != nil {
						t.Error(parseErr)
					}
					ack, err = h.ackKey.SignAck(digest, envelope.IdempotencyKey, webhookenvelope.AckApplied, "")
				case 2:
					kind = webhookenvelope.AckContentTypeV2
					ack, err = h.k.acker.SignAck(digest, idemOfV2(t, body), webhookenvelope.AckApplied, "")
				case 3:
					// The package offers no signature without the identity. The answer ignores what it opens.
					kind = webhookenvelope.AckContentTypeV3
					senders := []webhookenvelope.PinnedSenderV2{{Ed: h.signer.Public(), PQ: h.k.senderPQ.Public()}}
					opener, openErr := webhookenvelope.NewOpenerV3(h.k.identity, []webhookenvelope.PinnedPSK{{PSK: h.k.psk}}, senders, time.Now())
					if openErr != nil {
						t.Error(openErr)
						return
					}
					opened, openErr := opener.Open(body, time.Now())
					if openErr != nil {
						t.Error(openErr)
					}
					ack, err = opener.SignAck(h.k.acker, opened, webhookenvelope.AckApplied, "")
				}
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", kind)
				_, _ = w.Write(ack)
			})
			err := refusedOnce(t, h, func() {})
			if want := `the answer was "applied" "", want "rejected" "unauthorized"`; !strings.HasSuffix(err.Error(), want) {
				t.Fatalf("the operator reads %q, want the end %q", err, want)
			}
		})
	}
}

// The faults of a receiver that does decrypt, with what the server log says about each.
func TestAReceiverThatFailsTheProofIsRefused(t *testing.T) {
	for fault, want := range map[string]string{
		"locks after a wrong binding": `the answer was "rejected" "unauthorized", want "applied" ""`,
		"refuses for a known reason":  `the answer was "rejected" "stale_revision", want "rejected" "unauthorized"`,
		// It knows the binding, which must not reach the log.
		"refuses with the binding": `the answer was "rejected" "another reason", want "rejected" "unauthorized"`,
		"applied it before":        `the answer was "already_applied" "", want "applied" ""`,
		"signs with another key":   webhookenvelope.ErrUnknownKey.Error(),
		"stops answering":          "it gave no valid answer: " + ErrNoAck.Error() + ": provider transport request failed",
		"answers 503":              "it gave no valid answer: " + ErrNoAck.Error() + ": encrypted-webhook: receiver answered status 503 without an acknowledgement",
	} {
		t.Run(fault, func(t *testing.T) {
			const secret = "a_binding_that_fits_a_reason"
			h := proofHarness(t, 2, secret)
			stranger, err := webhookenvelope.NewSignerV2(h.signer, mustMLDSA(t))
			if err != nil {
				t.Fatal(err)
			}
			wrongSeen := false
			h.override = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				ack, after, signer := answerOf(t, h, body), wrongSeen, h.k.acker
				right := ack.Status == webhookenvelope.AckApplied
				wrongSeen = wrongSeen || !right
				switch {
				case fault == "locks after a wrong binding" && after:
					ack.Status, ack.Reason = webhookenvelope.AckRejected, ReasonUnauthorized
				case fault == "refuses for a known reason" && !right:
					ack.Reason = "stale_revision"
				case fault == "refuses with the binding" && !right:
					ack.Reason = secret
				case fault == "applied it before" && right:
					ack.Status = webhookenvelope.AckAlreadyApplied
				case fault == "signs with another key" && !right:
					signer = stranger
				case fault == "stops answering" && after:
					panic(http.ErrAbortHandler)
				case fault == "answers 503" && after:
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				signed, err := signer.SignAck(webhookenvelope.Digest(body), idemOfV2(t, body), ack.Status, ack.Reason)
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", webhookenvelope.AckContentTypeV2)
				_, _ = w.Write(signed)
			})
			err = refusedOnce(t, h, func() { wrongSeen = false })
			if !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), secret) {
				t.Fatalf("the operator reads %q, want the end %q and no binding", err, want)
			}
			if errors.Is(err, adapter.ErrReceiverUnreachable) != strings.Contains(want, ErrNoAck.Error()) {
				t.Fatalf("%q does not say whether an answer came", err)
			}
		})
	}
}

// answerOf is what the reference receiver answers to a request of protocol 2.
func answerOf(t *testing.T, h *harness, body []byte) webhookenvelope.Ack {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, webhookenvelope.SyncPathV2, bytes.NewReader(body))
	request.Header.Set("Content-Type", webhookenvelope.ContentTypeV2)
	answer := httptest.NewRecorder()
	h.receiver.ServeHTTP(answer, request)
	ack, err := webhookenvelope.ParseAckV2(answer.Body.Bytes())
	if err != nil {
		t.Error(err)
	}
	return webhookenvelope.Ack{Status: ack.Status, Reason: ack.Reason}
}

// refusedOnce allows for the chance that the random probes hide the fault: at most 17 in
// 65,536 for one proof. Before each proof the receiver starts again.
func refusedOnce(t *testing.T, h *harness, restart func()) error {
	t.Helper()
	for range 2 {
		restart()
		h.log = nil
		_, err := h.module.TestConnection(t.Context(), unbound(h))
		if err == nil {
			continue
		}
		// The worker does not repeat a forged acknowledgement, so wrong bindings go out once.
		if !errors.Is(err, adapter.ErrRecipientProof) || !errors.Is(err, adapter.ErrAckForged) {
			t.Fatal(err)
		}
		const refusal = "connection test refused: the receiver did not prove that it holds the recipient key: it must answer every test message in time, refuse a wrong binding, and not lock after one"
		if got := adapter.ConnectionRefusal(adapter.EncryptedWebhookProvider, err).Error(); got != refusal {
			t.Fatalf("the user reads %q, want %q", got, refusal)
		}
		// Nothing follows the message that failed.
		if last := fmt.Sprintf(": test message %d of 16: ", len(h.log)-1); !strings.Contains(err.Error(), last) {
			t.Fatalf("the operator reads %q after %d requests, want %q", err, len(h.log), last)
		}
		return err
	}
	t.Fatal("the target was accepted twice")
	return nil
}

// timedReceiver answers correctly after a time, in the process, so a test clock can move.
type timedReceiver struct {
	t     *testing.T
	h     *harness
	takes time.Duration
	calls int
}

func (r *timedReceiver) Deliver(ctx context.Context, d Delivery) (webhookenvelope.Ack, error) {
	r.calls++
	select {
	case <-ctx.Done():
		return webhookenvelope.Ack{}, fmt.Errorf("%w: %w", ErrNoAck, adapter.SafeTransportError(ctx.Err()))
	case <-time.After(r.takes):
		return answerOf(r.t, r.h, d.Body), nil
	}
}

func TestTheProofHasATimeLimit(t *testing.T) {
	for _, tt := range []struct {
		name                string
		answer, gate, total time.Duration
		calls               int
		want                string
		unreachable         bool
	}{
		// The proof starts after the first gate and probe and may take 15 seconds.
		{name: "slow receiver", answer: 2 * time.Second, total: 17 * time.Second, calls: 9, unreachable: true,
			want: "test message 8 of 16: " + adapter.ErrReceiverUnreachable.Error() + ": it did not answer in time"},
		{name: "slow gate", gate: 4 * time.Second, total: 20 * time.Second, calls: 4,
			want: "the time limit had passed before test message 4 of 16 was sent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := proofHarness(t, 2, binding)
			synctest.Test(t, func(t *testing.T) {
				receiver := &timedReceiver{t: t, h: h, takes: tt.answer}
				module := *h.module
				module.API = receiver
				request, start := unbound(h), time.Now()
				request.Gate = func(context.Context) error {
					time.Sleep(tt.gate)
					return nil
				}
				_, err := module.TestConnection(t.Context(), request)
				if !errors.Is(err, adapter.ErrRecipientProof) || errors.Is(err, adapter.ErrReceiverUnreachable) != tt.unreachable || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("the operator reads %q, want %q", err, tt.want)
				}
				if took := time.Since(start); took != tt.total || receiver.calls != tt.calls {
					t.Fatalf("%d requests in %s, want %d in %s", receiver.calls, took, tt.calls, tt.total)
				}
			})
		})
	}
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
