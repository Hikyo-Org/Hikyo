package authn

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// Refusals by a service account's allowed networks (machine-identities ADR,
// amendment "allowed networks"). Up to NetworkRefusalEventLimit a minute per
// account each get their own event; the rest are counted on the credential row
// and sealed into one summary event per credential, by the next refusal in a
// later window or by the periodic sweep when none comes.
const (
	NetworkRefusalEventLimit = 30
	networkRefusalWindow     = 60
	// NetworkRefusalAddressLimit bounds a summary's address list. One more is
	// stored, to tell a full list from a truncated one.
	NetworkRefusalAddressLimit = 32
	// networkRefusalSealPage is the LIMIT of ListUnsealedNetworkRefusals.
	networkRefusalSealPage = 100
)

// NetworkRefusal is one presentation refused for its caller address.
type NetworkRefusal struct {
	ServiceAccountID string
	CredentialID     string
	Address          string // "" when Hikyo saw none
}

type refusalWindow struct {
	start, events, total int64
	addresses            []string
}

// RecordNetworkRefusal writes one refusal's event or counts it, and records
// the refused address on the credential. The caller owns a write transaction
// that reads committed data: the account lock is what serializes the counting.
func (r *Resolver) RecordNetworkRefusal(ctx context.Context, e audit.Event, scope domain.Scope, n NetworkRefusal) error {
	// An account deleted since the refusal still gets its event.
	if err := r.lockServiceAccount(ctx, n.ServiceAccountID); errors.Is(err, domain.ErrNotFound) {
		return r.WriteDenial(ctx, e, audit.TrailTenant, scope)
	} else if err != nil {
		return err
	}
	now, err := r.networkRefusalClock(ctx)
	if err != nil {
		return err
	}
	start := now / networkRefusalWindow * networkRefusalWindow
	w, err := r.refusalWindowOf(ctx, n.ServiceAccountID, n.CredentialID)
	if errors.Is(err, domain.ErrNotFound) {
		return r.WriteDenial(ctx, e, audit.TrailTenant, scope)
	}
	if err != nil {
		return err
	}
	if w.start != start {
		if w.total > w.events {
			if err := r.writeRefusalSummary(ctx, scope, n.ServiceAccountID, n.CredentialID, w, now); err != nil {
				return err
			}
		}
		w = refusalWindow{start: start}
	}
	separate, err := r.separateRefusals(ctx, n.ServiceAccountID, start)
	if err != nil {
		return err
	}
	w.total++
	if separate < NetworkRefusalEventLimit {
		if err := r.WriteDenial(ctx, e, audit.TrailTenant, scope); err != nil {
			return err
		}
		w.events++
	} else if n.Address != "" && len(w.addresses) <= NetworkRefusalAddressLimit && !slices.Contains(w.addresses, n.Address) {
		w.addresses = append(w.addresses, n.Address)
	}
	if err := r.saveRefusalWindow(ctx, n.CredentialID, w); err != nil {
		return err
	}
	return r.setLastRefused(ctx, n.CredentialID, n.Address, e.OccurredAt)
}

// SealNetworkRefusals writes the summaries that are due. With an empty account
// it seals up to 100 windows that have aged out, and the next sweep takes the
// rest; with one, everything that account still holds, because its rows are
// about to go.
func (r *Resolver) SealNetworkRefusals(ctx context.Context, serviceAccountID string) error {
	// The upgrade drill deletes its account on a source schema without the columns.
	if r.historicalRecoveryBeforeNetworks {
		return nil
	}
	for {
		n, err := r.sealNetworkRefusalPage(ctx, serviceAccountID)
		// A sealed window leaves the listing, so each page is new rows.
		if err != nil || serviceAccountID == "" || n < networkRefusalSealPage {
			return err
		}
	}
}

// sealNetworkRefusalPage seals one listing and reports how many rows it held.
func (r *Resolver) sealNetworkRefusalPage(ctx context.Context, serviceAccountID string) (int, error) {
	now, err := r.networkRefusalClock(ctx)
	if err != nil {
		return 0, err
	}
	cutoff := now - networkRefusalWindow
	if serviceAccountID != "" {
		cutoff = math.MaxInt64
	}
	var rows []sqlitegen.ListUnsealedNetworkRefusalsRow
	if r.sq != nil {
		rows, err = r.sq.ListUnsealedNetworkRefusals(ctx, sqlitegen.ListUnsealedNetworkRefusalsParams{
			StartedBefore: cutoff, ServiceAccountID: serviceAccountID,
		})
	} else {
		var pgRows []pggen.ListUnsealedNetworkRefusalsRow
		pgRows, err = r.pg.ListUnsealedNetworkRefusals(ctx, pggen.ListUnsealedNetworkRefusalsParams{
			StartedBefore: cutoff, ServiceAccountID: serviceAccountID,
		})
		for _, row := range pgRows {
			rows = append(rows, sqlitegen.ListUnsealedNetworkRefusalsRow(row))
		}
	}
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if err := r.lockServiceAccount(ctx, row.ServiceAccountID); err != nil {
			return 0, err
		}
		// Read again under the lock: another node may have sealed it.
		w, err := r.refusalWindowOf(ctx, row.ServiceAccountID, row.ID)
		if err != nil {
			return 0, err
		}
		if w.total <= w.events || w.start > cutoff {
			continue
		}
		scope := domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID)}
		if err := r.writeRefusalSummary(ctx, scope, row.ServiceAccountID, row.ID, w, now); err != nil {
			return 0, err
		}
		w.events, w.addresses = w.total, nil
		if err := r.saveRefusalWindow(ctx, row.ID, w); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

func (r *Resolver) writeRefusalSummary(ctx context.Context, scope domain.Scope, serviceAccountID, credentialID string, w refusalWindow, now int64) error {
	id, err := audit.NewEventID()
	if err != nil {
		return err
	}
	addresses := w.addresses
	if len(addresses) > NetworkRefusalAddressLimit {
		addresses = addresses[:NetworkRefusalAddressLimit]
	}
	return r.WriteDenial(ctx, audit.Event{
		ID: id, Type: audit.EventNetworkRefusalsSummarized, SchemaVersion: 1,
		OccurredAt: time.Unix(min(now, w.start+networkRefusalWindow), 0).UTC(),
		Actor:      audit.Actor{Class: audit.ActorUnauthenticated},
		Object:     audit.Object{Type: "machine_credential", ID: credentialID},
		Outcome:    audit.OutcomeFailure, Origin: audit.OriginSystem,
		Payload: audit.Payload{
			"service_account_id": serviceAccountID,
			"credential_id":      credentialID,
			"window_start":       w.start,
			"window_end":         w.start + networkRefusalWindow,
			"count":              w.total,
			"separate_count":     w.events,
			"addresses":          append([]string{}, addresses...),
			"addresses_complete": len(w.addresses) <= NetworkRefusalAddressLimit,
		},
	}, audit.TrailTenant, scope)
}

func (r *Resolver) lockServiceAccount(ctx context.Context, id string) error {
	var err error
	if r.sq != nil {
		_, err = r.sq.LockServiceAccount(ctx, id)
	} else {
		_, err = r.pg.LockServiceAccount(ctx, id)
	}
	if err != nil {
		return notFoundOr(err)
	}
	return nil
}

func (r *Resolver) networkRefusalClock(ctx context.Context) (int64, error) {
	if r.sq != nil {
		return r.sq.NetworkRefusalClock(ctx)
	}
	return r.pg.NetworkRefusalClock(ctx)
}

func (r *Resolver) separateRefusals(ctx context.Context, serviceAccountID string, start int64) (int64, error) {
	if r.sq != nil {
		return r.sq.CountSeparateNetworkRefusals(ctx, sqlitegen.CountSeparateNetworkRefusalsParams{
			ServiceAccountID: serviceAccountID, WindowStart: start,
		})
	}
	return r.pg.CountSeparateNetworkRefusals(ctx, pggen.CountSeparateNetworkRefusalsParams{
		ServiceAccountID: serviceAccountID, WindowStart: start,
	})
}

func (r *Resolver) refusalWindowOf(ctx context.Context, serviceAccountID, credentialID string) (refusalWindow, error) {
	var row sqlitegen.GetNetworkRefusalWindowRow
	var err error
	if r.sq != nil {
		row, err = r.sq.GetNetworkRefusalWindow(ctx, sqlitegen.GetNetworkRefusalWindowParams{
			ID: credentialID, ServiceAccountID: serviceAccountID,
		})
	} else {
		var pgRow pggen.GetNetworkRefusalWindowRow
		pgRow, err = r.pg.GetNetworkRefusalWindow(ctx, pggen.GetNetworkRefusalWindowParams{
			ID: credentialID, ServiceAccountID: serviceAccountID,
		})
		row = sqlitegen.GetNetworkRefusalWindowRow(pgRow)
	}
	if err != nil {
		return refusalWindow{}, notFoundOr(err)
	}
	return refusalWindow{
		start: row.RefusalWindowStart, events: row.RefusalWindowEvents, total: row.RefusalWindowTotal,
		addresses: strings.Fields(row.RefusalWindowAddresses),
	}, nil
}

func (r *Resolver) saveRefusalWindow(ctx context.Context, credentialID string, w refusalWindow) error {
	params := sqlitegen.SetNetworkRefusalWindowParams{
		WindowStart: w.start, Events: w.events, Total: w.total,
		Addresses: strings.Join(w.addresses, " "), ID: credentialID,
	}
	var err error
	if r.sq != nil {
		err = r.sq.SetNetworkRefusalWindow(ctx, params)
	} else {
		err = r.pg.SetNetworkRefusalWindow(ctx, pggen.SetNetworkRefusalWindowParams(params))
	}
	if err != nil {
		return fmt.Errorf("authn: save refusal window: %w", err)
	}
	return nil
}

func (r *Resolver) setLastRefused(ctx context.Context, credentialID, address string, at time.Time) error {
	if r.sq != nil {
		return r.sq.SetCredentialLastRefused(ctx, sqlitegen.SetCredentialLastRefusedParams{
			LastRefusedIp: address, LastRefusedAt: sql.NullString{String: encodeTime(at), Valid: true}, ID: credentialID,
		})
	}
	return r.pg.SetCredentialLastRefused(ctx, pggen.SetCredentialLastRefusedParams{
		LastRefusedIp: address, LastRefusedAt: pgTimestamp(at), ID: credentialID,
	})
}
