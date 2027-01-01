package operation

import (
	"context"
	"sync"

	"github.com/Hikyo-Org/hikyo/internal/audit"
)

type machineRefusalsKey struct{}

// MachineRefusals bounds the audit rows that refusals of one sessionless
// principal (service account, developer or provisioning credential) can write.
type MachineRefusals interface {
	// AdmitMachineRequest refuses a principal whose recent refusals spent its
	// allowance.
	AdmitMachineRequest(principal string) error
	// ChargeMachineRefusal spends one unit for one recorded refusal.
	ChargeMachineRefusal(principal string)
}

type machineRequest struct {
	refusals  MachineRefusals
	mu        sync.Mutex
	principal string
	err       error
}

// WithMachineRefusals attaches the refusal allowance to one network request.
func WithMachineRefusals(ctx context.Context, refusals MachineRefusals) context.Context {
	return context.WithValue(ctx, machineRefusalsKey{}, &machineRequest{refusals: refusals})
}

// AdmitMachine runs after the credential proved its principal and before any
// refusal of it can be recorded. A principal with nothing left is refused
// whatever it asked for, so the answer says nothing about the target. The
// charge falls on the caller alone, never on the organization it addressed.
// Later transactions of the request share the first outcome.
func AdmitMachine(ctx context.Context, principal string) error {
	r, _ := ctx.Value(machineRefusalsKey{}).(*machineRequest)
	if r == nil || principal == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.principal == "" {
		r.principal, r.err = principal, r.refusals.AdmitMachineRequest(principal)
	}
	if r.err != nil {
		audit.NoteRefusal(ctx, audit.RefusalAdmission)
	}
	return r.err
}

// ChargeRefusal charges the request's machine principal for one refusal that
// became durable. Other callers have their own limits.
func ChargeRefusal(ctx context.Context) {
	r, _ := ctx.Value(machineRefusalsKey{}).(*machineRequest)
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.principal != "" {
		r.refusals.ChargeMachineRefusal(r.principal)
	}
}
