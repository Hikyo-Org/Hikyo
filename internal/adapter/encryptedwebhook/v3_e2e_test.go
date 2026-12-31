package encryptedwebhook

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/encryptedreceiver"
)

// Protocol 3 (docs/spec/encrypted-webhook.md section 12) end to end, on the
// protocol 2 harness plus a pre-shared key.

func newPSK(t *testing.T) (string, webhookenvelope.PSK) {
	t.Helper()
	text, err := webhookenvelope.GeneratePSK()
	if err != nil {
		t.Fatal(err)
	}
	psk, err := webhookenvelope.ParsePSK([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return text, psk
}

func v3Config(h *harness, text string) EndpointConfig {
	fp, err := webhookenvelope.FingerprintV3(h.origin, h.k.recip, h.ackPub, h.k.ackPQPub, 1)
	if err != nil {
		h.t.Fatal(err)
	}
	return EndpointConfig{
		ID: "payments", InstanceID: "hikyo-test", Origin: h.origin, RecipientKey: h.k.recip, AckKey: h.ackPub.String(),
		AckKeyMLDSA65: h.k.ackPQPub.String(), Generation: 1, Timeout: 5 * time.Second, MaxResponseBytes: 8192,
		ConfirmedFingerprint: fp, Signer: h.signer, SignerPQ: h.k.senderPQ, Protocol: 3, PreSharedKey: []byte(text),
	}
}

// newHarnessV3 builds a protocol 3 sender against a receiver holding the given
// keys, or the sender's own key when none are given.
func newHarnessV3(t *testing.T, receiverKeys ...webhookenvelope.PinnedPSK) *harness {
	t.Helper()
	h := newHarnessV2(t, servesV2)
	text, psk := newPSK(t)
	h.k.psk = psk
	if receiverKeys == nil {
		receiverKeys = []webhookenvelope.PinnedPSK{{PSK: psk}}
	}
	h.receiver = h.newReceiver(servesV2, func(c *encryptedreceiver.Config) { c.PreSharedKeys = receiverKeys })
	e, err := NewEndpoint(v3Config(h, text))
	if err != nil {
		t.Fatal(err)
	}
	h.endpoint = e
	h.module = h.newModule(e, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, staticResolver{netip.MustParseAddr("127.0.0.1")})
	return h
}

func TestV3EndToEndConvergeAndTeardown(t *testing.T) {
	h := newHarnessV3(t)
	conn, err := h.module.TestConnection(t.Context(), adapter.ConnectionRequest{Destination: h.target().Destination, Gate: gate})
	if err != nil || conn.Version != "sealed-webhook/v3" {
		t.Fatalf("TestConnection = %+v, %v", conn, err)
	}
	j := newJournal()
	result, err := h.sync(j, 1, manifest(marker), false)
	if err != nil || h.receiver.Snapshot(namespace)["secret/DB_PASSWORD"].Value != marker {
		t.Fatalf("sync = %v", err)
	}
	h.mu.Lock()
	for _, r := range h.log {
		if r.url != webhookenvelope.SyncPathV3 || r.header.Get("Content-Type") != webhookenvelope.ContentTypeV3 || r.header.Get("Accept") != webhookenvelope.AckContentTypeV3 {
			t.Fatalf("request = %s %v", r.url, r.header)
		}
		if strings.Contains(string(r.resp), "sig_mldsa65") {
			t.Fatalf("unexpected acknowledgement shape: %.80s", r.resp)
		}
	}
	h.mu.Unlock()
	teardown, err := h.sync(j, 1, nil, true)
	if err != nil || len(h.receiver.Keys(namespace)) != 0 {
		t.Fatalf("teardown = %v", err)
	}
	h.assertNoPlaintext(j, result, teardown)
}

// A key mismatch, a receiver without protocol 3 and a protocol 2 answer all
// leave the effect unknown, and the sender never leaves the version 3 route.
func TestV3NeverDowngrades(t *testing.T) {
	_, otherKey := newPSK(t)
	for name, build := range map[string]func(t *testing.T) *harness{
		"receiver holds another key": func(t *testing.T) *harness { return newHarnessV3(t, webhookenvelope.PinnedPSK{PSK: otherKey}) },
		"receiver without protocol 3": func(t *testing.T) *harness {
			h := newHarnessV3(t)
			h.override = h.newReceiver(servesBoth, nil)
			return h
		},
		"unauthenticated protocol 2 acknowledgement": func(t *testing.T) *harness {
			h := newHarnessV3(t)
			h.override = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				ack, err := h.k.acker.SignAck(webhookenvelope.Digest(body), webhookenvelope.IdempotencyKeyV3(webhookenvelope.IdempotencyParts{}), webhookenvelope.AckApplied, "")
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", webhookenvelope.AckContentTypeV3)
				_, _ = w.Write(ack)
			})
			return h
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := build(t)
			j := newJournal()
			if _, err := h.sync(j, 1, manifest(marker), false); !errors.Is(err, adapter.ErrIndeterminate) || !errors.Is(err, ErrNoAck) {
				t.Fatalf("error = %v, want indeterminate no-ack", err)
			}
			if got := h.paths(); len(got) != 1 || got[0] != webhookenvelope.SyncPathV3 {
				t.Fatalf("requests = %v", got)
			}
			if len(h.receiver.Keys(namespace)) != 0 {
				t.Fatal("the receiver applied something")
			}
		})
	}
}

// h.sync checks the protocol floor of every completion. A signed refusal of the first
// delivery, and a teardown without a confirmation, leave the way back open.
func TestPostQuantumProtocolsSetNoFloorWithoutAConfirmation(t *testing.T) {
	builds := map[string]func(*testing.T) *harness{
		"protocol 2": func(t *testing.T) *harness { return newHarnessV2(t, servesV2) },
		"protocol 3": func(t *testing.T) *harness { return newHarnessV3(t) },
	}
	refuseBinding := func(h *harness) { h.module.Binding = "not-the-binding" }
	for name, build := range builds {
		t.Run(name+"/refused delivery", func(t *testing.T) {
			h := build(t)
			refuseBinding(h)
			j := newJournal()
			if _, err := h.sync(j, 1, manifest(marker), false); !errors.Is(err, adapter.ErrProviderAuth) || len(j.completions) != 1 || j.last().Outcome != adapter.OutcomeFailure {
				t.Fatalf("sync = %v, completions %+v, want one refused delivery", err, j.completions)
			}
		})
	}
	for name, test := range map[string]struct {
		breaks  func(*harness)
		want    error
		outcome adapter.Outcome
	}{
		"refused": {refuseBinding, adapter.ErrProviderAuth, adapter.OutcomeFailure},
		"forged": {func(h *harness) {
			h.override = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := httptest.NewRecorder()
				h.receiver.ServeHTTP(answer, r)
				forged := bytes.Replace(answer.Body.Bytes(), []byte(`"status":"applied"`), []byte(`"status":"already_applied"`), 1)
				// Protocol 3 wraps the status, so there one letter of the authentication code changes.
				if mac := bytes.Index(forged, []byte(`"mac":"`)); mac >= 0 {
					if letter := &forged[mac+len(`"mac":"`)]; *letter == 'A' {
						*letter = 'B'
					} else {
						*letter = 'A'
					}
				}
				w.Header().Set("Content-Type", answer.Header().Get("Content-Type"))
				_, _ = w.Write(forged)
			})
		}, adapter.ErrAckForged, adapter.OutcomeFailure},
		"missing": {func(h *harness) {
			h.override = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
		}, adapter.ErrIndeterminate, adapter.OutcomeUnknown},
	} {
		for protocol, build := range builds {
			t.Run(protocol+"/teardown "+name, func(t *testing.T) {
				h := build(t)
				j := newJournal()
				if _, err := h.sync(j, 1, manifest(marker), false); err != nil {
					t.Fatal(err)
				}
				delivered := len(j.completions)
				test.breaks(h)
				if _, err := h.sync(j, 1, nil, true); !errors.Is(err, test.want) || len(j.completions) != delivered+1 || j.last().Outcome != test.outcome {
					t.Fatalf("teardown = %v, completions %+v, want one more with outcome %s", err, j.completions[delivered:], test.outcome)
				}
			})
		}
	}
}

// A receiver with a pre-shared key serves no earlier protocol, whatever other
// key material it is configured with, unless the migration flag says so.
func TestV3ReceiverClosesEarlierProtocolsUnlessAllowed(t *testing.T) {
	for _, allow := range []bool{false, true} {
		for version := 1; version <= 2; version++ {
			h := newHarnessV3(t)
			_, psk := newPSK(t)
			h.receiver = h.newReceiver(servesBoth, func(c *encryptedreceiver.Config) {
				c.PreSharedKeys, c.AllowEarlierProtocols = []webhookenvelope.PinnedPSK{{PSK: psk}}, allow
			})
			if version == 1 {
				h.endpoint = h.newEndpoint(1, h.signer)
			} else {
				h.endpoint = h.newEndpointV2(1, h.signer, h.k.senderPQ)
			}
			h.module = h.newModule(h.endpoint, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, staticResolver{netip.MustParseAddr("127.0.0.1")})
			_, err := h.sync(newJournal(), 1, manifest(marker), false)
			if allow != (err == nil) {
				t.Fatalf("AllowEarlierProtocols=%v: protocol %d sync = %v", allow, version, err)
			}
		}
	}
}

func TestV3EndpointActivationFailsClosed(t *testing.T) {
	h := newHarnessV3(t)
	text, _ := newPSK(t)
	base := v3Config(h, text)
	if _, err := NewEndpoint(base); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*EndpointConfig){
		"no key":            func(c *EndpointConfig) { c.PreSharedKey = nil },
		"short key":         func(c *EndpointConfig) { c.PreSharedKey = c.PreSharedKey[:len(c.PreSharedKey)-2] },
		"long key":          func(c *EndpointConfig) { c.PreSharedKey = append([]byte(text), "00"...) },
		"key on protocol 2": func(c *EndpointConfig) { c.Protocol = 2 },
		"protocol 2 confirmed": func(c *EndpointConfig) {
			c.ConfirmedFingerprint = h.newEndpointV2(1, h.signer, h.k.senderPQ).Fingerprint()
		},
		"small response bound": func(c *EndpointConfig) { c.MaxResponseBytes = webhookenvelope.MinResponseBytesV3 - 1 },
		"ml-dsa signer":        func(c *EndpointConfig) { c.SignerPQ = nil },
	} {
		c := base
		mutate(&c)
		if _, err := NewEndpoint(c); err == nil {
			t.Errorf("%s: endpoint activated", name)
		} else if strings.Contains(err.Error(), text[len("psk256:"):][:16]) {
			t.Errorf("%s: error repeats key material: %v", name, err)
		}
	}
}
