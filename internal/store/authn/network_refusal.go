package authn

import (
	"context"
	"errors"
	"fmt"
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
// account each get their own event; the rest are counted per credential and
// sealed into one summary event per credential, by the next refusal in a later
// window or by the periodic sweep when none comes.
//
// They are stored in a table of their own that revocation and account deletion
// never touch, so a flood of refusals cannot fail either.
const (
	NetworkRefusalEventLimit = 30
	networkRefusalWindow     = 60
	// NetworkRefusalAddressLimit bounds a summary's address list. One more is
	// stored, to tell a full list from a truncated one.
	NetworkRefusalAddressLimit = 32
)

// NetworkRefusal is one presentation refused for its caller address.
type NetworkRefusal struct {
	ServiceAccountID string
	CredentialID     string
	Address          string // "" when Hikyo saw none
}

// CapturedDenial is one denial to make durable. With Network set, Event counts
// against the account's limit and may be summarised instead of written.
type CapturedDenial struct {
	Event   audit.Event
	Trail   audit.Trail
	Scope   domain.Scope
	Network *NetworkRefusal
}

type refusalWindow struct {
	scope                          domain.Scope
	serviceAccountID, credentialID string
	lastAddress                    string
	lastAt                         time.Time
	start, events, total           int64
	addresses                      []string
}

// refusedAt keeps the latest refusal: concurrent ones reach the batch in any order.
func (w *refusalWindow) refusedAt(address string, at time.Time) {
	if !at.Before(w.lastAt) {
		w.lastAddress, w.lastAt = address, at
	}
}

// RecordDenials writes the captured denials of one or more requests, counting
// the network refusals among them. The caller owns a write transaction that
// reads committed data: the lock is what serializes the counting.
func (r *Resolver) RecordDenials(ctx context.Context, denials []CapturedDenial) error {
	now, err := r.lockNetworkRefusals(ctx)
	if err != nil {
		return err
	}
	start := now / networkRefusalWindow * networkRefusalWindow
	windows := map[string]*refusalWindow{}
	separate := map[string]int64{}
	for _, d := range denials {
		n := d.Network
		if n == nil {
			if err := r.WriteDenial(ctx, d.Event, d.Trail, d.Scope); err != nil {
				return err
			}
			continue
		}
		w := windows[n.CredentialID]
		if w == nil {
			if w, err = r.refusalWindowOf(ctx, n.CredentialID); err != nil && !errors.Is(err, domain.ErrNotFound) {
				return err
			}
			// Ahead of the clock (it stepped back) and owing a summary: move it
			// here, as SealNetworkRefusals does.
			if w != nil && w.start > start && w.total > w.events {
				w.start = start
				// Saved now, so that the account's count below includes it.
				if err := r.saveRefusalWindow(ctx, w); err != nil {
					return err
				}
				if _, counted := separate[n.ServiceAccountID]; counted {
					separate[n.ServiceAccountID] += w.events
				}
			}
			if w != nil && w.start != start && w.total > w.events {
				if err := r.writeRefusalSummary(ctx, w, now); err != nil {
					return err
				}
			}
			if w == nil || w.start != start {
				fresh := &refusalWindow{scope: d.Scope, serviceAccountID: n.ServiceAccountID, credentialID: n.CredentialID, start: start}
				if w != nil {
					fresh.lastAddress, fresh.lastAt = w.lastAddress, w.lastAt
				}
				w = fresh
			}
			windows[n.CredentialID] = w
		}
		events, counted := separate[n.ServiceAccountID]
		if !counted {
			if events, err = r.separateRefusals(ctx, n.ServiceAccountID, start); err != nil {
				return err
			}
		}
		w.total++
		w.refusedAt(n.Address, d.Event.OccurredAt)
		if events < NetworkRefusalEventLimit {
			if err := r.WriteDenial(ctx, d.Event, d.Trail, d.Scope); err != nil {
				return err
			}
			w.events++
			events++
		} else if n.Address != "" && len(w.addresses) <= NetworkRefusalAddressLimit && !slices.Contains(w.addresses, n.Address) {
			w.addresses = append(w.addresses, n.Address)
		}
		separate[n.ServiceAccountID] = events
	}
	for _, w := range windows {
		if err := r.saveRefusalWindow(ctx, w); err != nil {
			return err
		}
	}
	return nil
}

// SealNetworkRefusals writes the summaries of up to 100 windows that have aged
// out, and drops the counters of deleted credentials that owe none. The next
// sweep takes the rest. The transaction is of RecordDenials' kind.
func (r *Resolver) SealNetworkRefusals(ctx context.Context) error {
	now, err := r.lockNetworkRefusals(ctx)
	if err != nil {
		return err
	}
	ended := now - networkRefusalWindow
	due, err := r.unsealedRefusals(ctx, ended)
	if err != nil {
		return err
	}
	for _, w := range due {
		// A window ahead of the clock keeps its counts and moves to the current
		// minute, to be summarised when that ends. Summarised now, it would go on
		// counting once the clock reached it, and count the same refusals again.
		if w.start > now {
			w.start = now / networkRefusalWindow * networkRefusalWindow
			if err := r.saveRefusalWindow(ctx, w); err != nil {
				return err
			}
			continue
		}
		if err := r.writeRefusalSummary(ctx, w, now); err != nil {
			return err
		}
		// Nothing of a summarised window is counted again, also when the clock
		// steps back into its minute.
		w.events, w.total, w.addresses = 0, 0, nil
		if err := r.saveRefusalWindow(ctx, w); err != nil {
			return err
		}
	}
	if r.sq != nil {
		return r.sq.DeleteOrphanedNetworkRefusals(ctx, ended)
	}
	return r.pg.DeleteOrphanedNetworkRefusals(ctx, ended)
}

func (r *Resolver) writeRefusalSummary(ctx context.Context, w *refusalWindow, now int64) error {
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
		Object:     audit.Object{Type: "machine_credential", ID: w.credentialID},
		Outcome:    audit.OutcomeFailure, Origin: audit.OriginSystem,
		Payload: audit.Payload{
			"service_account_id": w.serviceAccountID,
			"credential_id":      w.credentialID,
			"window_start":       w.start,
			"window_end":         w.start + networkRefusalWindow,
			"count":              w.total,
			"separate_count":     w.events,
			"addresses":          append([]string{}, addresses...),
			"addresses_complete": len(w.addresses) <= NetworkRefusalAddressLimit,
		},
	}, audit.TrailTenant, w.scope)
}

// lockNetworkRefusals makes this transaction the only refusal writer and
// returns the database clock read under the lock.
func (r *Resolver) lockNetworkRefusals(ctx context.Context) (int64, error) {
	if r.sq != nil {
		if err := r.sq.LockNetworkRefusals(ctx); err != nil {
			return 0, err
		}
		return r.sq.NetworkRefusalClock(ctx)
	}
	if err := r.pg.LockNetworkRefusals(ctx); err != nil {
		return 0, err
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

func (r *Resolver) refusalWindowOf(ctx context.Context, credentialID string) (*refusalWindow, error) {
	if r.sq != nil {
		row, err := r.sq.GetNetworkRefusal(ctx, credentialID)
		if err != nil {
			return nil, notFoundOr(err)
		}
		return refusalWindowFromSQLite(row)
	}
	row, err := r.pg.GetNetworkRefusal(ctx, credentialID)
	if err != nil {
		return nil, notFoundOr(err)
	}
	return refusalWindowFromPG(row), nil
}

func (r *Resolver) unsealedRefusals(ctx context.Context, startedBefore int64) ([]*refusalWindow, error) {
	var out []*refusalWindow
	if r.sq != nil {
		rows, err := r.sq.ListUnsealedNetworkRefusals(ctx, startedBefore)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			w, err := refusalWindowFromSQLite(row)
			if err != nil {
				return nil, err
			}
			out = append(out, w)
		}
		return out, nil
	}
	rows, err := r.pg.ListUnsealedNetworkRefusals(ctx, startedBefore)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out = append(out, refusalWindowFromPG(row))
	}
	return out, nil
}

func refusalWindowFromSQLite(row sqlitegen.NetworkRefusal) (*refusalWindow, error) {
	at, err := decodeTime(row.LastRefusedAt)
	if err != nil {
		return nil, err
	}
	return &refusalWindow{
		scope:            domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID)},
		serviceAccountID: row.ServiceAccountID, credentialID: row.CredentialID,
		lastAddress: row.LastRefusedIp, lastAt: at,
		start: row.WindowStart, events: row.WindowEvents, total: row.WindowTotal,
		addresses: strings.Fields(row.WindowAddresses),
	}, nil
}

func refusalWindowFromPG(row pggen.NetworkRefusal) *refusalWindow {
	return &refusalWindow{
		scope:            domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID)},
		serviceAccountID: row.ServiceAccountID, credentialID: row.CredentialID,
		lastAddress: row.LastRefusedIp, lastAt: row.LastRefusedAt.Time,
		start: row.WindowStart, events: row.WindowEvents, total: row.WindowTotal,
		addresses: strings.Fields(row.WindowAddresses),
	}
}

func (r *Resolver) saveRefusalWindow(ctx context.Context, w *refusalWindow) error {
	params := sqlitegen.SaveNetworkRefusalParams{
		CredentialID: w.credentialID, ServiceAccountID: w.serviceAccountID,
		OrgID: string(w.scope.Org), ProjectID: string(w.scope.Project),
		LastRefusedIp: w.lastAddress, LastRefusedAt: encodeTime(w.lastAt),
		WindowStart: w.start, WindowEvents: w.events, WindowTotal: w.total,
		WindowAddresses: strings.Join(w.addresses, " "),
	}
	var err error
	if r.sq != nil {
		err = r.sq.SaveNetworkRefusal(ctx, params)
	} else {
		err = r.pg.SaveNetworkRefusal(ctx, pggen.SaveNetworkRefusalParams{
			CredentialID: params.CredentialID, ServiceAccountID: params.ServiceAccountID,
			OrgID: params.OrgID, ProjectID: params.ProjectID,
			LastRefusedIp: params.LastRefusedIp, LastRefusedAt: pgTimestamp(w.lastAt),
			WindowStart: params.WindowStart, WindowEvents: params.WindowEvents, WindowTotal: params.WindowTotal,
			WindowAddresses: params.WindowAddresses,
		})
	}
	if err != nil {
		return fmt.Errorf("authn: save network refusal: %w", err)
	}
	return nil
}
