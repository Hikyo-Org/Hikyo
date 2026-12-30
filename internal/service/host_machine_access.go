package service

import (
	"context"
	"errors"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// hostMachineAccessRows caps each kind the host command reads for one account.
// Past it the command fails instead of showing, or halting, a part.
const hostMachineAccessRows = 10_000

// MachineAccess is what one account left behind that acts without it: ids, names
// and states only, never a value, a token or a part of one.
type MachineAccess struct {
	ServiceAccounts      []HostServiceAccount
	DeveloperCredentials []HostDeveloperCredential
	Rotations            []HostRotation
	// Halted counts the rotations this call halted.
	Halted int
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
}

// BreakGlassMachineAccess lists one account's machine access under local host
// authority, and with halt also stops its scheduled rotations. It changes
// nothing else: no principal is contained, no credential or session is revoked
// (incident-containment ADR O3, tenant-isolation ADR break-glass set).
func (s *Auth) BreakGlassMachineAccess(ctx context.Context, principal domain.PrincipalID, halt bool) (MachineAccess, error) {
	var out MachineAccess
	now := s.now()
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		out = MachineAccess{}
		// Refuses a mistyped id, and holds off a concurrent grant writer.
		if err := az.LockTargetPrincipal(ctx, principal); err != nil {
			return err
		}
		if err := hostServiceAccounts(ctx, az, principal, now, &out); err != nil {
			return err
		}
		if err := hostDeveloperCredentials(ctx, az, principal, now, &out); err != nil {
			return err
		}
		if err := hostRotations(ctx, r, az, principal, halt, now, &out); err != nil {
			return err
		}
		credentials := 0
		for _, account := range out.ServiceAccounts {
			credentials += len(account.Credentials)
		}
		e, err := newAuditEvent(ctx, audit.EventIncidentHostMachineAccess, "",
			audit.Object{Type: "principal", ID: string(principal)}, audit.OutcomeSuccess, "",
			audit.Payload{
				"service_accounts": len(out.ServiceAccounts), "machine_credentials": credentials,
				"developer_credentials": len(out.DeveloperCredentials),
				"rotations":             len(out.Rotations), "rotations_halted": out.Halted, "halt": halt,
			})
		if err != nil {
			return err
		}
		e.Actor.Class = audit.ActorBreakGlass
		e.Origin = audit.OriginCLI
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		return MachineAccess{}, err
	}
	return out, nil
}

var errHostMachineAccessTooLarge = errors.New("service: the account has more machine access than one command lists; nothing was changed")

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
		if len(out.ServiceAccounts) > hostMachineAccessRows {
			return errHostMachineAccessTooLarge
		}
		if len(page) < authz.MaxIncidentPage {
			return nil
		}
		after = page[len(page)-1].ID
	}
}

// A delegation lives only while its account holds a grant in the org, so the
// orgs of the account's footprint are all that can hold a live one.
func hostDeveloperCredentials(ctx context.Context, az *authz.TxAuthorizer, principal domain.PrincipalID, now time.Time, out *MachineAccess) error {
	orgs, err := az.PrincipalFootprintOrgs(ctx, principal)
	if err != nil {
		return err
	}
	for _, org := range orgs {
		after := ""
		for {
			page, err := az.LiveDeveloperCredentialsInOrg(ctx, org, principal, after, authz.MaxIncidentPage, now)
			if err != nil {
				return err
			}
			for _, c := range page {
				out.DeveloperCredentials = append(out.DeveloperCredentials, HostDeveloperCredential{ID: c.ID, Scope: c.Scope, ExpiresAt: c.ExpiresAt})
			}
			if len(out.DeveloperCredentials) > hostMachineAccessRows {
				return errHostMachineAccessTooLarge
			}
			if len(page) < authz.MaxIncidentPage {
				break
			}
			after = page[len(page)-1].ID
		}
	}
	return nil
}

func hostRotations(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, principal domain.PrincipalID, halt bool, now time.Time, out *MachineAccess) error {
	listProof, err := authz.SystemAuthority(authz.SiteBreakGlass, az.Token())
	if err != nil {
		return err
	}
	after := ""
	for {
		page, err := r.Rotations().ListByAuthorityInInstance(ctx, listProof, principal, after, authz.MaxIncidentPage)
		if err != nil {
			return err
		}
		for _, ref := range page {
			scope := domain.Scope{Org: domain.OrgID(ref.OrgID), Project: domain.ProjectID(ref.ProjectID), Env: domain.EnvID(ref.EnvironmentID)}
			proof, err := az.ScopedSystemAuthority(ctx, authz.SiteBreakGlass, scope)
			if err != nil {
				return err
			}
			record, err := r.Rotations().Get(ctx, proof, ref.ID)
			if err != nil {
				return err
			}
			if halt {
				halted, err := r.Rotations().HaltForIncident(ctx, proof, ref.ID, rotHaltIncident, now)
				if err != nil {
					return err
				}
				if halted {
					out.Halted++
					record.State, record.Generation = store.RotationStateHalted, record.Generation+1
					e, err := rotationConfiguredEvent(ctx, "", rotationActionHalted, rotHaltIncident, record)
					if err != nil {
						return err
					}
					e.Actor.Class = audit.ActorBreakGlass
					e.Origin = audit.OriginCLI
					if err := r.Audit().InsertTenant(ctx, proof, e); err != nil {
						return err
					}
				}
			}
			out.Rotations = append(out.Rotations, HostRotation{ID: ref.ID, State: record.State, Scope: scope})
		}
		if len(out.Rotations) > hostMachineAccessRows {
			return errHostMachineAccessTooLarge
		}
		if len(page) < authz.MaxIncidentPage {
			return nil
		}
		after = page[len(page)-1].ID
	}
}
