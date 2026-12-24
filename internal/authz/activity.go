package authz

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// CallerActivity is the narrow, non-authorizing result the transport may
// retain until its handler returns. It contains no principal, proof, scope or
// transaction token: it can decide only whether the post-response idle-clock
// write is worth attempting. A session write still re-authenticates inside its
// own transaction, so revocation remains authoritative. A service-account
// credential's last-used stamp is observability that nothing authorizes on, so
// it is written by credential id: a federated token cannot be re-resolved.
type CallerActivity struct {
	lastSeenAt time.Time
	slideable  bool
	// machineCredential and address are set for a service-account credential.
	machineCredential string
	address           netip.Addr
	// usedAt is when it authenticated. The write comes after the response, so
	// a slow request would otherwise pass for a later use than it was.
	usedAt time.Time
	// lastAddress is the caller address stored for its last recorded use.
	lastAddress string
}

// MachineUse is the credential to stamp and the caller address it came from
// ("" when the transport saw no usable one); ok is false for any other caller.
func (a CallerActivity) MachineUse() (credentialID, address string, ok bool) {
	if a.address.IsValid() {
		address = a.address.String()
	}
	return a.machineCredential, address, a.machineCredential != ""
}

// NewAddress reports a machine use from another address than the stored one.
func (a CallerActivity) NewAddress() bool {
	_, address, ok := a.MachineUse()
	return ok && address != a.lastAddress
}

// UsedAt is when a machine credential authenticated this request.
func (a CallerActivity) UsedAt() time.Time { return a.usedAt }

// LastSeenAt is the timestamp the request's own authentication read resolved.
func (a CallerActivity) LastSeenAt() time.Time { return a.lastSeenAt }

// Slideable reports whether the resolved identity owns a session idle clock
// or service-account credential last-used stamp. Provisioning and instance
// connections own separate touch paths and preserve the old generic no-op.
func (a CallerActivity) Slideable() bool { return a.slideable }

type callerActivityKey struct{}

type callerActivityState struct {
	mu       sync.Mutex
	activity CallerActivity
	resolved bool
}

// TrackCallerActivity installs request-local storage for the authentication
// result. Authentication remains inside the operation transaction; only the
// non-authorizing slide hint survives until the response has been written.
func TrackCallerActivity(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerActivityKey{}, &callerActivityState{})
}

// ResolvedCallerActivity returns the most recent successful caller resolution
// observed in this request. Fabricated and otherwise refused bearers leave it
// empty, so post-response work can stop before opening any transaction.
func ResolvedCallerActivity(ctx context.Context) (CallerActivity, bool) {
	state, _ := ctx.Value(callerActivityKey{}).(*callerActivityState)
	if state == nil {
		return CallerActivity{}, false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.activity, state.resolved
}

func recordCallerActivity(ctx context.Context, identity Identity, now time.Time) {
	state, _ := ctx.Value(callerActivityKey{}).(*callerActivityState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.activity = CallerActivity{
		lastSeenAt: identity.LastSeenAt,
		slideable:  identity.SessionID != "" || domain.IsServiceAccountKind(identity.Class),
	}
	if domain.IsServiceAccountKind(identity.Class) {
		state.activity.machineCredential = identity.CredentialID
		state.activity.usedAt = now
		state.activity.lastAddress = identity.lastUsedAddress
		state.activity.address = audit.FromContext(ctx).CallerAddr
	}
	state.resolved = true
}
