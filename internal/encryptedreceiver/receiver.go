// Package encryptedreceiver is the reference implementation of the receiver side
// of the encrypted webhook protocol (docs/spec/encrypted-webhook.md). It exists for
// documentation, interoperability, and adversarial tests; it is not shipped
// in the Hikyo release binary.
//
// It verifies the envelope signature against pinned sender keys before
// decrypting, authorizes the namespace with the binding carried inside the
// ciphertext, keeps an idempotency store so at-least-once delivery is safe,
// tracks which route owns each name so it never overwrites an unowned value,
// and signs every acknowledgement bound to the exact envelope digest.
package encryptedreceiver

import (
	"crypto/subtle"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// Config is the receiver's pinned trust material and tenant bindings. A
// receiver serves protocol version 1 when Identity is set and version 2 when
// HybridIdentity is set. Setting PreSharedKeys serves version 3, which uses the
// version 2 identity, sender pairs and acknowledgement signer; versions 1 and 2
// are then answered 404 unless AllowEarlierProtocols keeps the configured ones
// open during a migration. The Ed25519 keys may be shared between the
// versions (the reference receiver builds the version 2 signer from the
// version 1 Ed25519 acknowledgement key), but a shared Ed25519 key never
// authorizes version 2 alone because both signatures are required. A
// PQ-required receiver sets only the version 2 fields and answers 404 on the
// version 1 path.
type Config struct {
	Identity   string
	AckSigner  *webhookenvelope.Signer
	Senders    []webhookenvelope.PinnedKey
	TargetID   string
	InstanceID string
	Generation int64
	// Bindings maps a namespace to the binding credential the tenant set as
	// its Hikyo adapter credential.
	Bindings map[string]string
	// Version 2 trust material.
	HybridIdentity string
	AckSignerV2    *webhookenvelope.SignerV2
	SendersV2      []webhookenvelope.PinnedSenderV2
	// PreSharedKeys is the version 3 pre-shared key, or two during a rotation.
	PreSharedKeys         []webhookenvelope.PinnedPSK
	AllowEarlierProtocols bool
	Now                   func() time.Time
	// AfterApply runs after a mutation is durably applied and before the
	// acknowledgement is written. Tests use it to simulate a crash window.
	AfterApply func(w http.ResponseWriter) bool
}

// Entry is one applied value and the route that owns it. An empty Route
// marks a pre-existing value Hikyo does not own.
type Entry struct {
	Value    string `json:"value"`
	Route    string `json:"route"`
	Revision int64  `json:"revision"`
}

type outcome struct {
	Status webhookenvelope.AckStatus `json:"status"`
	Reason string                    `json:"reason,omitempty"`
}

// State is the receiver's durable state.
type State struct {
	Values map[string]map[string]Entry `json:"values"`
	Seen   map[string]outcome          `json:"seen"`
}

// Receiver is an http.Handler serving webhookenvelope.SyncPath.
type Receiver struct {
	cfg      Config
	opener   *webhookenvelope.Opener
	openerV2 *webhookenvelope.OpenerV2
	openerV3 *webhookenvelope.OpenerV3
	mu       sync.Mutex
	state    State
	// Persist, when set, is called with the new state after every mutation.
	Persist func(State) error
}

// New validates the configuration.
func New(cfg Config) (*Receiver, error) {
	r := &Receiver{cfg: cfg, state: State{Values: map[string]map[string]Entry{}, Seen: map[string]outcome{}}}
	if cfg.Identity == "" && cfg.HybridIdentity == "" {
		return nil, errors.New("encryptedreceiver: at least one of a version 1 or version 2 identity is required")
	}
	if cfg.Identity != "" {
		opener, err := webhookenvelope.NewOpener(cfg.Identity, cfg.Senders)
		if err != nil {
			return nil, err
		}
		if cfg.AckSigner == nil {
			return nil, errors.New("encryptedreceiver: a version 1 acknowledgement key is required")
		}
		r.opener = opener
	}
	if cfg.HybridIdentity != "" {
		opener, err := webhookenvelope.NewOpenerV2(cfg.HybridIdentity, cfg.SendersV2)
		if err != nil {
			return nil, err
		}
		if cfg.AckSignerV2 == nil {
			return nil, errors.New("encryptedreceiver: a version 2 acknowledgement key pair is required")
		}
		r.openerV2 = opener
	}
	if len(cfg.PreSharedKeys) != 0 {
		if r.openerV2 == nil {
			return nil, errors.New("encryptedreceiver: version 3 needs the version 2 identity, sender pairs and acknowledgement keys")
		}
		now := cfg.Now
		if now == nil {
			now = time.Now
		}
		opener, err := webhookenvelope.NewOpenerV3(cfg.HybridIdentity, cfg.PreSharedKeys, cfg.SendersV2, now())
		if err != nil {
			return nil, err
		}
		r.openerV3 = opener
		if !cfg.AllowEarlierProtocols {
			r.opener, r.openerV2 = nil, nil
		}
	} else if cfg.AllowEarlierProtocols {
		return nil, errors.New("encryptedreceiver: AllowEarlierProtocols only applies to a receiver with a pre-shared key")
	}
	if !webhookenvelope.ValidID(cfg.TargetID) || !webhookenvelope.ValidID(cfg.InstanceID) || cfg.Generation < 1 {
		return nil, errors.New("encryptedreceiver: target id, instance id, and generation are required")
	}
	if r.cfg.Now == nil {
		r.cfg.Now = time.Now
	}
	return r, nil
}

// SetAfterApply installs the crash-window hook (tests only).
func (r *Receiver) SetAfterApply(fn func(http.ResponseWriter) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg.AfterApply = fn
}

// SetPersist installs the persistence hook while the receiver may be serving.
func (r *Receiver) SetPersist(fn func(State) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Persist = fn
}

// Restore replaces the state (for example from a state file after restart).
func (r *Receiver) Restore(s State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.Values == nil {
		s.Values = map[string]map[string]Entry{}
	}
	if s.Seen == nil {
		s.Seen = map[string]outcome{}
	}
	r.state = s
}

// State returns a copy of the durable state, for tests and for moving state to
// a replacement receiver (a restart or a rotated configuration).
func (r *Receiver) State() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := State{Values: make(map[string]map[string]Entry, len(r.state.Values)), Seen: maps.Clone(r.state.Seen)}
	for ns, b := range r.state.Values {
		out.Values[ns] = maps.Clone(b)
	}
	return out
}

// Seed installs a pre-existing, unowned value.
func (r *Receiver) Seed(namespace, surface, name, value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bucket(namespace)[surface+"/"+name] = Entry{Value: value}
}

// Snapshot returns a copy of one namespace, keyed "surface/NAME".
func (r *Receiver) Snapshot(namespace string) map[string]Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]Entry{}
	for k, v := range r.state.Values[namespace] {
		out[k] = v
	}
	return out
}

// Keys lists a namespace's keys in order.
func (r *Receiver) Keys(namespace string) []string {
	snap := r.Snapshot(namespace)
	out := make([]string, 0, len(snap))
	for k := range snap {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (r *Receiver) bucket(namespace string) map[string]Entry {
	b := r.state.Values[namespace]
	if b == nil {
		b = map[string]Entry{}
		r.state.Values[namespace] = b
	}
	return b
}

func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	version := 0
	switch {
	case req.URL.Path == webhookenvelope.SyncPath && r.opener != nil:
		version = 1
	case req.URL.Path == webhookenvelope.SyncPathV2 && r.openerV2 != nil:
		version = 2
	case req.URL.Path == webhookenvelope.SyncPathV3 && r.openerV3 != nil:
		version = 3
	}
	if req.Method != http.MethodPost || version == 0 || req.URL.RawQuery != "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	wantType, ackType, limit := webhookenvelope.ContentType, webhookenvelope.AckContentType, int64(webhookenvelope.MaxEnvelope)
	switch version {
	case 2:
		wantType, ackType, limit = webhookenvelope.ContentTypeV2, webhookenvelope.AckContentTypeV2, webhookenvelope.MaxEnvelopeV2
	case 3:
		wantType, ackType, limit = webhookenvelope.ContentTypeV3, webhookenvelope.AckContentTypeV3, webhookenvelope.MaxEnvelopeV3
	}
	if media, _, err := mime.ParseMediaType(req.Header.Get("Content-Type")); err != nil || media != wantType {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	// A declared length over the bound is refused before any read.
	if req.ContentLength > limit {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	var opened webhookenvelope.Opened
	switch version {
	case 3:
		opened, err = r.openerV3.Open(body, r.cfg.Now())
	case 2:
		opened, err = r.openerV2.Open(body, r.cfg.Now())
	default:
		opened, err = r.opener.Open(body, r.cfg.Now())
	}
	if err != nil {
		// No acknowledgement: an unauthenticated or expired envelope earns
		// nothing signed. The sender records the outcome as unknown.
		http.Error(w, "envelope refused", http.StatusBadRequest)
		return
	}
	status, reason, applied, err := r.apply(opened)
	if err != nil {
		// Not durably applied: no acknowledgement, so the sender records the
		// outcome as unknown and retries under the same idempotency key.
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	r.mu.Lock()
	after := r.cfg.AfterApply
	r.mu.Unlock()
	if applied && after != nil && !after(w) {
		return
	}
	var ack []byte
	switch version {
	case 3:
		ack, err = r.openerV3.SignAck(r.cfg.AckSignerV2, opened, status, reason)
	case 2:
		ack, err = r.cfg.AckSignerV2.SignAck(opened.Digest, opened.Envelope.IdempotencyKey, status, reason)
	default:
		ack, err = r.cfg.AckSigner.SignAck(opened.Digest, opened.Envelope.IdempotencyKey, status, reason)
	}
	if err != nil {
		http.Error(w, "ack", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ackType)
	_, _ = w.Write(ack)
}

func (r *Receiver) apply(o webhookenvelope.Opened) (webhookenvelope.AckStatus, string, bool, error) {
	e := o.Envelope
	if e.TargetID != r.cfg.TargetID || e.InstanceID != r.cfg.InstanceID {
		return webhookenvelope.AckRejected, "wrong_target", false, nil
	}
	if e.Generation != r.cfg.Generation {
		return webhookenvelope.AckRejected, "generation_mismatch", false, nil
	}
	want, ok := r.cfg.Bindings[e.Namespace]
	if !ok || subtle.ConstantTimeCompare([]byte(want), []byte(o.Payload.Binding)) != 1 {
		return webhookenvelope.AckRejected, "unauthorized", false, nil
	}
	if e.Op == webhookenvelope.OpProbe {
		return webhookenvelope.AckApplied, "", false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if prior, seen := r.state.Seen[e.IdempotencyKey]; seen {
		if prior.Status == webhookenvelope.AckApplied {
			return webhookenvelope.AckAlreadyApplied, "", false, nil
		}
		return prior.Status, prior.Reason, false, nil
	}
	before, hadBucket := r.state.Values[e.Namespace]
	before = maps.Clone(before)
	result := r.mutate(e, o.Payload)
	r.state.Seen[e.IdempotencyKey] = result
	if r.Persist != nil {
		if err := r.Persist(r.state); err != nil {
			// Roll memory back so the next apply starts from the last state
			// Persist reported as stored. Persist can fail after the new state
			// reached disk (the reference tool's directory fsync runs after
			// the rename), so memory can then trail disk until restart.
			delete(r.state.Seen, e.IdempotencyKey)
			if hadBucket {
				r.state.Values[e.Namespace] = before
			} else {
				delete(r.state.Values, e.Namespace)
			}
			return "", "", false, err
		}
	}
	return result.Status, result.Reason, result.Status == webhookenvelope.AckApplied, nil
}

func (r *Receiver) mutate(e webhookenvelope.Envelope, p webhookenvelope.Payload) outcome {
	b := r.bucket(e.Namespace)
	for _, n := range e.Names {
		cur, exists := b[n.Surface+"/"+n.Name]
		if exists && cur.Route != e.Route {
			return outcome{Status: webhookenvelope.AckConflict, Reason: "exists_unowned"}
		}
		if exists && cur.Revision > e.Source.Revision {
			return outcome{Status: webhookenvelope.AckRejected, Reason: "stale_revision"}
		}
	}
	switch e.Op {
	case webhookenvelope.OpUpsert:
		for _, v := range p.Values {
			b[v.Surface+"/"+v.Name] = Entry{Value: v.Value, Route: e.Route, Revision: e.Source.Revision}
		}
	case webhookenvelope.OpPrune:
		for _, n := range e.Names {
			delete(b, n.Surface+"/"+n.Name)
		}
	}
	return outcome{Status: webhookenvelope.AckApplied}
}

// MarshalState encodes the state for a state file.
func MarshalState(s State) ([]byte, error) {
	return json.Marshal(s, jsonwire.Stable, jsontext.WithIndent("  "))
}
