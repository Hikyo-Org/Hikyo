package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// hostMachineAccessRows caps each kind the listing shows. Past it the listing
// says which kind is cut; the halt has no cap.
const hostMachineAccessRows = 1_000

// hostHaltPage is how many rotations one halt transaction covers.
const hostHaltPage = 100

// ErrHostPrincipalUnknown refuses an id that is not a person's account; a rerun
// cannot help.
var ErrHostPrincipalUnknown = fmt.Errorf("%w: no account has this principal id", domain.ErrNotFound)

// errHostRowsFull stops a walk at hostMachineAccessRows.
var errHostRowsFull = errors.New("service: host listing is full")

// MachineAccess is what one account left behind that acts without it: ids, names
// and states only, never a value, a token or a part of one.
type MachineAccess struct {
	ServiceAccounts      []HostServiceAccount
	DeveloperCredentials []HostDeveloperCredential
	Rotations            []HostRotation
	// Halted counts the rotations this call halted.
	Halted int
	// Held counts the rotations a halt passed over because a restore holds them.
	Held int
	// More* is set when that kind has more rows than the listing shows.
	MoreServiceAccounts, MoreDeveloperCredentials, MoreRotations bool
}

// Partial reports whether any kind has more rows than the listing shows.
func (m MachineAccess) Partial() bool {
	return m.MoreServiceAccounts || m.MoreDeveloperCredentials || m.MoreRotations
}

// HostServiceAccount is a service account the account created, with its live
// credentials.
type HostServiceAccount struct {
	ID, Name    string
	Scope       domain.Scope
	Credentials []HostCredential
}

// HostCredential is one live machine credential. A zero ExpiresAt never expires.
type HostCredential struct {
	ID        string
	Kind      domain.CredentialKind
	ExpiresAt time.Time
}

// HostDeveloperCredential is one live developer delegation of the account.
type HostDeveloperCredential struct {
	ID        string
	Scope     domain.Scope
	ExpiresAt time.Time
}

// HostRotation is one scheduled rotation that runs under the account's
// authority, with its state after this call.
type HostRotation struct {
	ID, State string
	Scope     domain.Scope
	// RestoreHeld rotations cannot be halted while the restore holds them. An
	// active one can run again once the hold is released.
	RestoreHeld bool
	// CredentialExpiresAt is when the last delivered credential expires, empty
	// when none was delivered. CredentialPossiblyUntil is set while an unsettled
	// extend may have moved it as far as that.
	CredentialExpiresAt     string
	CredentialPossiblyUntil string
}

// BreakGlassMachineAccess lists one account's machine access under local host
// authority, and with halt also stops its scheduled rotations. It changes
// nothing else: no principal is contained, no credential or session is revoked
// (incident-containment ADR O3, tenant-isolation ADR break-glass set).
//
// The halt runs first, a page of rotations per transaction, so nothing the
// listing reads can stop it. On an error the result still carries what was
// halted at least: a page whose commit was not confirmed is not counted.
func (s *Auth) BreakGlassMachineAccess(ctx context.Context, principal domain.PrincipalID, halt bool) (MachineAccess, error) {
	if operation.IsNetwork(ctx) {
		return MachineAccess{}, errors.New("service: machine access is a host command only")
	}
	run, err := newID("hma")
	if err != nil {
		return MachineAccess{}, err
	}
	halted, held := 0, 0
	if halt {
		if halted, held, err = s.haltRotationsOf(ctx, principal, run); err != nil {
			if !errors.Is(err, ErrHostPrincipalUnknown) {
				err = fmt.Errorf("halting stopped; run it again: %w", err)
			}
			return MachineAccess{Halted: halted, Held: held}, err
		}
	}
	var out MachineAccess
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		out = MachineAccess{Halted: halted, Held: held}
		if err := lockHostPrincipal(ctx, az, principal); err != nil {
			return err
		}
		now := s.now()
		if err := hostServiceAccounts(ctx, az, principal, now, &out); err != nil {
			return err
		}
		if err := hostDeveloperCredentials(ctx, az, principal, now, &out); err != nil {
			return err
		}
		if err := hostRotations(ctx, r, az, principal, &out); err != nil {
			return err
		}
		credentials := 0
		for _, account := range out.ServiceAccounts {
			credentials += len(account.Credentials)
		}
		e, err := newAuditEvent(ctx, audit.EventIncidentHostMachineAccess, "",
			audit.Object{Type: "principal", ID: string(principal)}, audit.OutcomeSuccess, run,
			audit.Payload{
				"service_accounts": len(out.ServiceAccounts), "machine_credentials": credentials,
				"developer_credentials": len(out.DeveloperCredentials),
				"rotations":             len(out.Rotations), "rotations_halted": out.Halted, "halt": halt,
				"partial": out.Partial(),
			})
		if err != nil {
			return err
		}
		e.Actor.Class = audit.ActorBreakGlass
		e.Origin = audit.OriginCLI
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		return MachineAccess{Halted: halted, Held: held}, fmt.Errorf("listing failed: %w", err)
	}
	return out, nil
}

// lockHostPrincipal takes the target's row lock and refuses an id that is not a
// person's. A machine can neither create a service account nor own a rotation, so
// its listing would read as "no access" while its own credential is live.
func lockHostPrincipal(ctx context.Context, az *authz.TxAuthorizer, principal domain.PrincipalID) error {
	err := az.LockTargetPrincipal(ctx, principal)
	if errors.Is(err, domain.ErrNotFound) {
		return ErrHostPrincipalUnknown
	}
	if err != nil {
		return err
	}
	class, err := az.PrincipalClass(ctx, principal)
	if err != nil {
		return err
	}
	if class != domain.ClassHuman {
		return fmt.Errorf("%w; it belongs to a machine identity", ErrHostPrincipalUnknown)
	}
	return nil
}

// rotationPage walks one page of the principal's rotations, giving each the
// break-glass proof of its own environment.
func rotationPage(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, principal domain.PrincipalID, after string, limit int,
	each func(authz.Proof, domain.Scope, store.RotationRecord) error) (next string, err error) {
	listProof, err := authz.SystemAuthority(authz.SiteBreakGlass, az.Token())
	if err != nil {
		return "", err
	}
	page, err := r.Rotations().ListByAuthorityInInstance(ctx, listProof, principal, after, limit)
	if err != nil {
		return "", err
	}
	for _, ref := range page {
		scope := domain.Scope{Org: domain.OrgID(ref.OrgID), Project: domain.ProjectID(ref.ProjectID), Env: domain.EnvID(ref.EnvironmentID)}
		proof, err := az.ScopedSystemAuthority(ctx, authz.SiteBreakGlass, scope)
		if err != nil {
			return "", err
		}
		record, err := r.Rotations().Get(ctx, proof, ref.ID)
		if err != nil {
			return "", err
		}
		if err := each(proof, scope, record); err != nil {
			return "", err
		}
	}
	if len(page) < limit {
		return "", nil
	}
	return page[len(page)-1].ID, nil
}

// haltRotationsOf halts every rotation under the principal's authority that a
// restore does not hold. Each page commits with its tenant events and one
// instance record, so a run that fails later has recorded what it halted.
func (s *Auth) haltRotationsOf(ctx context.Context, principal domain.PrincipalID, run string) (total, heldTotal int, err error) {
	after := ""
	for {
		halted, held, next := 0, 0, ""
		err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			halted, held = 0, 0
			if err := lockHostPrincipal(ctx, az, principal); err != nil {
				return err
			}
			now := s.now()
			var err error
			next, err = rotationPage(ctx, r, az, principal, after, hostHaltPage, func(proof authz.Proof, _ domain.Scope, record store.RotationRecord) error {
				// A restore holds halted rotations too; only one this halt would
				// still have changed counts as passed over.
				if record.RestoreHold && record.State != store.RotationStateHalted {
					held++
					return nil
				}
				ok, err := r.Rotations().HaltForIncident(ctx, proof, record.ID, rotHaltIncident, now)
				if err != nil || !ok {
					return err
				}
				halted++
				record.State, record.Generation = store.RotationStateHalted, record.Generation+1
				e, err := rotationConfiguredEvent(ctx, "", rotationActionHalted, rotHaltIncident, record)
				if err != nil {
					return err
				}
				e.Actor.Class = audit.ActorBreakGlass
				e.Origin, e.CorrelationID = audit.OriginCLI, run
				return r.Audit().InsertTenant(ctx, proof, e)
			})
			if err != nil || halted+held == 0 {
				return err
			}
			e, err := newAuditEvent(ctx, audit.EventIncidentHostRotationsHalted, "",
				audit.Object{Type: "principal", ID: string(principal)}, audit.OutcomeSuccess, run,
				audit.Payload{"rotations_halted": halted, "rotations_held": held})
			if err != nil {
				return err
			}
			e.Actor.Class = audit.ActorBreakGlass
			e.Origin = audit.OriginCLI
			return az.RecordAuthEvent(ctx, e)
		})
		if err != nil {
			return total, heldTotal, err
		}
		total, heldTotal = total+halted, heldTotal+held
		if next == "" {
			return total, heldTotal, nil
		}
		after = next
	}
}

func hostServiceAccounts(ctx context.Context, az *authz.TxAuthorizer, principal domain.PrincipalID, now time.Time, out *MachineAccess) error {
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return err
	}
	after := ""
	for {
		page, err := az.ServiceAccountsCreatedBy(ctx, principal, "", after, authz.MaxIncidentPage)
		if err != nil {
			return err
		}
		for _, sa := range page {
			if len(out.ServiceAccounts) == hostMachineAccessRows {
				out.MoreServiceAccounts = true
				return nil
			}
			account := HostServiceAccount{ID: sa.ID, Name: sa.Name, Scope: domain.Scope{Org: sa.Org, Project: sa.Project}}
			credentials, err := az.MachineCredentialsFor(ctx, sa.ID)
			if err != nil {
				return err
			}
			for _, c := range credentials {
				if c.Live(now, epoch) {
					account.Credentials = append(account.Credentials, HostCredential{ID: c.ID, Kind: c.Kind, ExpiresAt: c.ExpiresAt})
				}
			}
			out.ServiceAccounts = append(out.ServiceAccounts, account)
		}
		if len(page) < authz.MaxIncidentPage {
			return nil
		}
		after = page[len(page)-1].ID
	}
}

// Delegations are read by the account that made them, not through its orgs: an
// instance grant reaches every org, and removed grants leave the rows behind.
func hostDeveloperCredentials(ctx context.Context, az *authz.TxAuthorizer, principal domain.PrincipalID, now time.Time, out *MachineAccess) error {
	// One row more than fits tells whether the listing is partial.
	live, err := az.LiveDeveloperCredentialsByAuthority(ctx, principal, hostMachineAccessRows+1, now)
	if err != nil {
		return err
	}
	if len(live) > hostMachineAccessRows {
		out.MoreDeveloperCredentials, live = true, live[:hostMachineAccessRows]
	}
	for _, c := range live {
		out.DeveloperCredentials = append(out.DeveloperCredentials, HostDeveloperCredential{ID: c.ID, Scope: c.Scope, ExpiresAt: c.ExpiresAt})
	}
	return nil
}

func hostRotations(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, principal domain.PrincipalID, out *MachineAccess) error {
	after := ""
	for {
		next, err := rotationPage(ctx, r, az, principal, after, authz.MaxIncidentPage, func(_ authz.Proof, scope domain.Scope, record store.RotationRecord) error {
			if len(out.Rotations) == hostMachineAccessRows {
				out.MoreRotations = true
				return errHostRowsFull
			}
			possibly, err := credentialPossiblyUntil(record)
			if err != nil {
				return err
			}
			out.Rotations = append(out.Rotations, HostRotation{
				ID: record.ID, State: record.State, Scope: scope, RestoreHeld: record.RestoreHold,
				CredentialExpiresAt: record.CredentialExpiresAt, CredentialPossiblyUntil: possibly,
			})
			return nil
		})
		if errors.Is(err, errHostRowsFull) {
			return nil
		}
		if err != nil || next == "" {
			return err
		}
		after = next
	}
}
