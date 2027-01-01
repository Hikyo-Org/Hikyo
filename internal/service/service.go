// Package service is the domain layer. Handlers cannot reach the datastore
// directly: internal/store is importable only by this package (and its own
// subpackages) — enforced by the import-boundary test. Every data-touching
// method takes the acting principal, opens a transaction, authorizes inside
// it (single chokepoint, no cache), and only then calls the store with the
// minted proof. Middleware extracts artifacts only; there is no
// authenticated principal outside a transaction.
package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// newAuditEvent is the one event constructor for every service emitter —
// domain events (committed in-transaction with their write, per the
// audit-model ADR's durability discipline), the audit.query event, and the
// export INTENT/OUTCOME pair. It mints the id, stamps occurred_at, and
// carries the request's wire metadata; the actor class is resolved
// server-side at the store boundary.
func newAuditEvent(ctx context.Context, typ audit.EventType, principal domain.PrincipalID, obj audit.Object, outcome audit.Outcome, correlationID string, payload audit.Payload) (audit.Event, error) {
	id, err := audit.NewEventID()
	if err != nil {
		return audit.Event{}, err
	}
	wire := audit.FromContext(ctx)
	correlationID = cmp.Or(correlationID, wire.CorrelationID)
	return audit.Event{
		ID: id, Type: typ, SchemaVersion: 1,
		OccurredAt:    time.Now().UTC(),
		Actor:         audit.Actor{ID: string(principal)},
		AuthorityID:   wire.AuthorityID,
		Object:        obj,
		Outcome:       outcome,
		CorrelationID: correlationID,
		SourceIP:      wire.SourceIP, UserAgent: wire.UserAgent, Origin: wire.Origin,
		Payload: payload,
	}, nil
}

// domainEvent is newAuditEvent for the common success-outcome domain event.
func domainEvent(ctx context.Context, typ audit.EventType, principal domain.PrincipalID, obj audit.Object, payload audit.Payload) (audit.Event, error) {
	return newAuditEvent(ctx, typ, principal, obj, audit.OutcomeSuccess, "", payload)
}

// System answers operational questions for the HTTP layer.
type System struct {
	DB    *store.DB
	Store store.Config
}

// Ready verifies this process still owns runtime admission in a read-only
// transaction. Missing/corrupt state, maintenance or stale identity refuse;
// readiness never creates migration bookkeeping or performs schema writes.
func (s *System) Ready(ctx context.Context) error { return s.DB.CheckAdmission(ctx) }

// Actor is who is asking, resolved INSIDE the operation's own transaction.
//
// This type exists because of a real defect two reviewers found
// independently: the transport used to resolve the session in one
// transaction and then hand a bare principal id to a service that opened
// another. Between them a session could be revoked, expire, have its
// generation advanced or its credential epoch bumped — and the operation
// would still authorize against the principal that resolution had already
// decided on. A principal id crossing a transaction boundary IS the
// cross-request authorization cache the permission model forbids; it just
// looks like an argument.
//
// The zero value resolves to nothing, so a caller that forgets to set one
// gets a refusal rather than an anonymous success.
type Actor struct {
	bearer    string
	paired    *PairedRequest
	principal domain.PrincipalID
	federated *FederatedCaller
	// addressed is the scope the operation names. authorize sets it, and a
	// federated caller resolves only inside that project.
	addressed domain.Scope
	// scimToken and scimBinding are the SCIM wire's own authentication (#73
	// §7-8). The credential presented must match the binding IN THE PATH —
	// mismatch is a named authentication failure, audited, and there is no
	// ambient routing by credential.
	scimToken   string
	scimBinding string
}

// CallerActivity is an opaque post-response slide hint. Its authz payload is
// deliberately hidden from transport: server code may pass it back to Auth,
// but cannot turn it into a principal or an authorization decision.
type CallerActivity struct {
	resolved authz.CallerActivity
}

// TrackCallerActivity prepares a request context to receive the narrow result
// of successful in-transaction authentication.
func TrackCallerActivity(ctx context.Context) context.Context {
	return authz.TrackCallerActivity(ctx)
}

// Machine reports whether the caller was a service-account credential.
func (a CallerActivity) Machine() bool {
	_, _, ok := a.resolved.MachineUse()
	return ok
}

// ResolvedCallerActivity returns the request's authentication result as an
// opaque slide hint. Fabricated bearers and public handlers return no value.
func ResolvedCallerActivity(ctx context.Context) (CallerActivity, bool) {
	resolved, ok := authz.ResolvedCallerActivity(ctx)
	return CallerActivity{resolved: resolved}, ok
}

// Bearer is the network path: a presented session artifact, resolved at the
// chokepoint inside whichever transaction the operation opens.
func Bearer(artifact string) Actor { return Actor{bearer: artifact} }

// PairedRequest is one paired directory request's proof of possession.
type PairedRequest = authz.PairedRequest

// PairedConnectionActor requires a fresh request proof at the transaction chokepoint.
func PairedConnectionActor(token string, request *PairedRequest) Actor {
	return Actor{bearer: token, paired: request}
}

// LocalPrincipal is the below-the-network path: a principal the caller
// already established by other means — the isolation harness, and local
// authority verbs that run on the server's own host.
//
// It bypasses session resolution by construction, which is exactly why the
// import-boundary test refuses internal/server the right to name it. A
// transport that could build one could authorize as anybody.
func LocalPrincipal(p domain.PrincipalID) Actor { return Actor{principal: p} }

// FederatedActor is the machine federation path (#62): an externally issued OIDC
// ID token whose signature, issuer, audience-independent timing and Hikyo caps
// have ALREADY been validated, outside any transaction, because validating them
// needs the network and a JWKS fetch inside a write transaction would stall
// every writer on sqlite.
//
// What has NOT happened yet is the part that must not be cached: resolving which
// service account the `(issuer, subject)` pair names, checking the binding is
// live under the current credential epoch, and evaluating the binding's own
// predicate — audience, every pinned claim, the CI event rule, the post-restore
// `iat` floor. All of that happens at the chokepoint inside the operation's
// transaction, which is what makes revocation bite at the next fetch.
//
// It is therefore NOT the cross-transaction authorization cache the permission
// model forbids: what crosses the boundary is a validated set of external claims,
// not a resolved principal, and no Hikyo state was read to produce it.
func FederatedActor(c FederatedCaller) Actor { return Actor{federated: &c} }

// SCIMCredentialActor is the SCIM wire path: a presented provisioning
// credential plus the binding the request addressed. Both are resolved inside
// the operation's own transaction, exactly like a session bearer, so a
// credential revoked between resolution and authorization cannot still
// authorize the operation.
func SCIMCredentialActor(presented, bindingID string) Actor {
	return Actor{scimToken: presented, scimBinding: bindingID}
}

// resolve returns the caller's live Identity. A LocalPrincipal actor is local
// host authority: it carries no session, so its Identity has an empty SessionID
// and is exempt from the MFA-mandatory assurance check at authorize(). A bearer
// actor resolves to the full session assurance the chokepoint enforces.
func (a Actor) resolve(ctx context.Context, az *authz.TxAuthorizer, now time.Time) (authz.Identity, error) {
	var (
		identity authz.Identity
		err      error
	)
	if a.principal != "" {
		identity = authz.Identity{Principal: a.principal}
	} else if a.federated != nil {
		identity, err = az.AuthenticateFederated(ctx, a.addressed, a.federated.IssuerID, a.federated.Subject, a.federated.Check, now)
	} else if a.scimToken != "" {
		if crypto.ParseArtifact(a.scimToken, crypto.ArtifactSCIM) == nil {
			identity, err = resolveSCIMCredential(ctx, az, a, now)
		} else if operation.IsNetwork(ctx) {
			// A valid bearer of another class must reach the exact SCIM
			// operation's admission row, not fail early on SCIM grammar.
			identity, err = az.AuthenticateCaller(ctx, a.scimToken, now)
		} else {
			identity, err = resolveSCIMCredential(ctx, az, a, now)
		}
	} else if a.paired != nil {
		identity, err = az.AuthenticatePairedConnection(ctx, a.bearer, a.paired, now)
		if errors.Is(err, domain.ErrUnauthenticated) {
			audit.NoteRefusal(ctx, audit.RefusalProof)
		}
	} else if a.bearer != "" {
		identity, err = az.AuthenticateCaller(ctx, a.bearer, now)
	} else {
		err = domain.ErrUnauthenticated
	}
	if err != nil {
		if errors.Is(err, domain.ErrUnauthenticated) {
			audit.NoteRefusal(ctx, audit.RefusalArtifact)
		}
		return authz.Identity{}, err
	}
	if err := az.AdmitOperation(ctx, identity); err != nil {
		return authz.Identity{}, err
	}
	return identity, nil
}

// insertInspected records a read/inspect audit event carrying a row_count
// payload and inserts it under the caller's proof. It is the shared tail of the
// adapter and dynamic-provider read methods.
func insertInspected(ctx context.Context, r store.Repos, proof authz.Proof, principal domain.PrincipalID, typ audit.EventType, obj audit.Object, rowCount int64) error {
	ev, err := domainEvent(ctx, typ, principal, obj, audit.Payload{"row_count": rowCount})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, proof, ev)
}

// nowOr returns fn().UTC(), or time.Now().UTC() when fn is nil. It is the shared
// body of every service's now() clock accessor: an injected clock in tests, the
// real UTC wall clock in production.
func nowOr(fn func() time.Time) time.Time {
	if fn == nil {
		return time.Now().UTC()
	}
	return fn().UTC()
}

// authorize is the resolve->Authorize prelude every tenant operation runs at
// the top of its transaction: resolve the caller's live Identity, then mint an
// operation-bound Proof for the addressed scope. It sets the authorizer's
// temporary-grant evaluation clock to now before authorizing. Caller resolution
// and authorization errors propagate; no authorization result is cached.
// Named results + bare returns keep any nil out of the authz.Proof position:
// the proof-forgery analyzer bans a nil literal there, and a bare return yields
// the zero interface without writing one.
func authorize(ctx context.Context, az *authz.TxAuthorizer, actor Actor, op authz.Operation, scope domain.Scope, now time.Time) (caller authz.Identity, proof authz.Proof, err error) {
	actor.addressed = scope
	caller, err = actor.resolve(ctx, az, now)
	if err != nil {
		return
	}
	// Time-bound grants (#152) are judged against this operation's clock, so an
	// expired temporary grant refuses on the very next protected operation.
	az.SetClock(now)
	proof, err = az.Authorize(ctx, caller, op, scope)
	return
}

// preflightAuthorize authorizes op for scope in a bare read transaction, ahead
// of work done outside one (key generation, provider calls): a refused caller
// never makes the keyring or a provider mint material. The real transaction
// re-authorizes; nothing but the refusal crosses over.
func preflightAuthorize(ctx context.Context, db *store.DB, actor Actor, op authz.Operation, scope domain.Scope, now func() time.Time) error {
	return tx.Read(ctx, db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		_, _, err := authorize(ctx, az, actor, op, scope, now())
		return err
	})
}

// authorizeKey is authorize for an operation acting on exactly one key: the
// key lets a key-narrowed member access rule take part (member-access-rules
// ADR). The formula and every other rule of authorize() are unchanged.
func authorizeKey(ctx context.Context, az *authz.TxAuthorizer, actor Actor, op authz.Operation, scope domain.Scope, key authz.KeyTarget, now time.Time) (caller authz.Identity, proof authz.Proof, err error) {
	actor.addressed = scope
	caller, err = actor.resolve(ctx, az, now)
	if err != nil {
		return
	}
	az.SetClock(now)
	proof, err = az.AuthorizeKey(ctx, caller, op, scope, key)
	return
}

// resolveSelf is resolve for the SELF-SCOPED surface (the caller's own session
// listing and revoke). AuthenticateSelfSurface resolves every HTTP bearer class
// and applies the request's OpenAPI artifact declaration before narrowing the
// admitted human-session variants to this surface.
func (a Actor) resolveSelf(ctx context.Context, az *authz.TxAuthorizer, now time.Time) (authz.Identity, error) {
	if a.principal != "" {
		return authz.Identity{Principal: a.principal}, nil
	}
	if a.bearer == "" {
		audit.NoteRefusal(ctx, audit.RefusalArtifact)
		return authz.Identity{}, domain.ErrUnauthenticated
	}
	return az.AuthenticateSelfSurface(ctx, a.bearer, now)
}

func newID(prefix string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("service: generate %s id: %w", prefix, err)
	}
	return prefix + "_" + id.String(), nil
}
