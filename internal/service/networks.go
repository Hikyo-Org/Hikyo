package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// SetAllowedNetworks replaces one service account's list of allowed networks
// (machine-identities ADR, amendment "allowed networks").
//
// Narrowing takes plain manage-identities, the same as revoking. Widening takes
// the whole mint formula: disclosure over every environment the account
// reaches, per class, and reauthentication, because it opens a working path
// from a machine credential to plaintext. Which it is comes from
// domain.NetworksNarrow against the list read under the mint's lock.
//
// A list that would refuse a live credential's last working address, or that
// meets a live credential with no known address, is refused without confirm.
func (s *Identities) SetAllowedNetworks(ctx context.Context, actor Actor, scope domain.Scope, saID string, entries []string, confirm bool) (ServiceAccountView, error) {
	next, err := domain.ParseAllowedNetworks(entries)
	if err != nil {
		return ServiceAccountView{}, err
	}
	now := s.now()
	var out ServiceAccountView
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpServiceAccountNetworksSet, scope, now)
		if err != nil {
			return err
		}
		sa, err := az.ServiceAccountAt(ctx, scope, saID)
		if err != nil {
			return err
		}
		if err := az.LockMachinePrincipal(ctx, sa.PrincipalID); err != nil {
			return err
		}
		if sa, err = az.ServiceAccountAt(ctx, scope, saID); err != nil {
			return err
		}
		widened := !domain.NetworksNarrow(sa.AllowedNetworks, next)
		if widened {
			if err := refuseUnderIncident(ctx, az, caller, sa.PrincipalID, scope); err != nil {
				return err
			}
			if err := s.requireWideningAuthority(ctx, az, caller, scope, sa, now); err != nil {
				return err
			}
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		live, err := az.LiveMachineCredentialCount(ctx, sa.ID, epoch, now)
		if err != nil {
			return err
		}
		if len(next) > 0 && !confirm && live > 0 {
			if err := refuseLockout(ctx, az, sa.ID, next, epoch, now); err != nil {
				return err
			}
		}
		if err := az.SetServiceAccountNetworks(ctx, scope, sa.ID, next); err != nil {
			return err
		}
		out = ServiceAccountView{
			ID: sa.ID, Principal: sa.PrincipalID, Name: sa.Name, Kind: sa.Kind,
			CreatedAt: sa.CreatedAt, CreatedBy: sa.CreatedBy, LiveCredentials: live,
			AllowedNetworks: domain.NetworkStrings(next),
		}
		e, err := domainEvent(ctx, audit.EventServiceAccountNetworksChanged, caller.Principal,
			audit.Object{Type: "service_account", ID: sa.ID}, audit.Payload{
				"service_account_id": sa.ID,
				"target_principal":   string(sa.PrincipalID),
				"principal_class":    string(sa.Kind),
				"old_networks":       domain.NetworkStrings(sa.AllowedNetworks),
				"new_networks":       domain.NetworkStrings(next),
				"widened":            widened,
			})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, e)
	})
	if err != nil {
		return ServiceAccountView{}, err
	}
	return out, nil
}

// requireWideningAuthority is the mint's disclosure and reauthentication
// conjuncts over the account's whole post-state.
func (s *Identities) requireWideningAuthority(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, scope domain.Scope, sa authz.ServiceAccount, now time.Time) error {
	reach, err := postStateReach(ctx, az, scope, sa)
	if err != nil {
		return err
	}
	actorGrants, err := az.CallerGrantRows(ctx, caller)
	if err != nil {
		return err
	}
	if s.Auth == nil {
		return errors.New("service: the identity surface has no reauthentication seam wired")
	}
	return s.Auth.RequireDisclosureAuthority(ctx, az, caller, actorGrants, scope, nil,
		slices.Sorted(maps.Keys(reach.Current)), slices.Sorted(maps.Keys(reach.Historical)), now)
}

// refuseLockout names the live credentials a new list would stop, and those it
// cannot tell about.
func refuseLockout(ctx context.Context, az *authz.TxAuthorizer, saID string, next []netip.Prefix, epoch int64, now time.Time) error {
	creds, err := az.MachineCredentialsFor(ctx, saID)
	if err != nil {
		return err
	}
	var refused, unknown []string
	for _, c := range creds {
		if !c.Live(now, epoch) {
			continue
		}
		address, err := netip.ParseAddr(c.LastUsedIP)
		switch {
		case err != nil:
			unknown = append(unknown, c.ID)
		case !domain.NetworksAllow(next, address):
			refused = append(refused, fmt.Sprintf("%s (%s)", c.ID, c.LastUsedIP))
		}
	}
	var parts []string
	if len(refused) > 0 {
		parts = append(parts, "it would refuse the last working address of "+strings.Join(refused, ", "))
	}
	if len(unknown) > 0 {
		parts = append(parts, "no working address is known yet for "+strings.Join(unknown, ", "))
	}
	if len(parts) == 0 {
		return nil
	}
	return &detailErr{
		detail: "confirm this change: " + strings.Join(parts, "; "),
		err:    fmt.Errorf("%w: service: the allowed networks change may lock out a live credential", domain.ErrConflict),
	}
}
