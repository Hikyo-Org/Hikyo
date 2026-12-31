package service

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

type DeveloperCredential = authz.DeveloperCredential

// NamedDeveloperCredential names the human delegator of a credential row the
// caller may already read. The credential's own devp_ principal is synthetic and
// has no name. Empty when the delegator has no account name.
type NamedDeveloperCredential struct {
	DeveloperCredential
	AuthorityPrincipalName string
}
type MintDeveloperCredentialRequest struct {
	Lifetime                time.Duration
	ConsentCurrentAndFuture bool
	// PersonalConsent opts this credential into delivering the minting
	// person's personal values (#1235). Never inferred; defaults to false.
	PersonalConsent bool
	KeyIDs          []string
}
type MintedDeveloperCredential struct {
	Credential DeveloperCredential
	Value      string
}
type DeveloperCredentials struct {
	DB   *store.DB
	Auth *Auth
	Now  func() time.Time
}

func (s *DeveloperCredentials) now() time.Time { return nowOr(s.Now) }

const MaxLiveDeveloperCredentials = 4

func (s *DeveloperCredentials) Mint(ctx context.Context, actor Actor, scope domain.Scope, request MintDeveloperCredentialRequest) (MintedDeveloperCredential, error) {
	if !request.ConsentCurrentAndFuture || request.Lifetime <= 0 || request.Lifetime%time.Second != 0 {
		return MintedDeveloperCredential{}, domain.ErrInvalid
	}
	intent, err := NewPersonalDeveloperCredentialReauthIntent(string(scope.Env), request.KeyIDs, request.Lifetime, request.ConsentCurrentAndFuture, request.PersonalConsent)
	if err != nil {
		return MintedDeveloperCredential{}, err
	}
	var out MintedDeveloperCredential
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		out = MintedDeveloperCredential{}
		now := s.now()
		caller, p, err := authorize(ctx, az, actor, authz.OpDeveloperCredentialMint, scope, now)
		if err != nil {
			return err
		}
		refuse := func(cause string, failure error) error {
			e, err := newAuditEvent(ctx, audit.EventDeveloperCredentialMintRefused, caller.Principal, audit.Object{Type: "developer-credential"}, audit.OutcomeFailure, "", audit.Payload{"cause": cause, "scope": renderScope(scope)})
			if err != nil {
				return err
			}
			e.Actor.CredentialID = caller.SessionID
			e.AuthorityID = string(caller.Principal)
			az.CaptureAudit(audit.TrailInstance, domain.Scope{}, e)
			return failure
		}
		if caller.Class != domain.ClassHuman || caller.SessionID == "" || caller.Artifact == authz.WorkspaceArtifact {
			return refuse("human-session-required", domain.ErrNotFound)
		}
		settings, err := az.EnvironmentReauthSettings(ctx, string(scope.Env))
		if err != nil {
			return err
		}
		if settings.Protected {
			return refuse("protected-environment", domain.ErrNotFound)
		}
		if err := refuseUnderIncident(ctx, az, caller.Principal, caller.Principal, scope); errors.Is(err, ErrIncidentHold) {
			return refuse("incident-hold", err)
		} else if err != nil {
			return err
		}
		ceiling, err := az.DeveloperCredentialPolicy(ctx)
		if err != nil {
			return err
		}
		ttl := request.Lifetime
		if ttl <= 0 || ttl > ceiling {
			return refuse("lifetime-ceiling", invalidDetail("developer credential lifetime exceeds the instance ceiling"))
		}
		if s.Auth == nil {
			return refuse("missing-ceremony", ErrNoReauthWindow)
		}
		if err := s.Auth.ConsumeDeveloperCredentialReauth(ctx, az, caller, intent, now); err != nil {
			return refuse("reauth-required", err)
		}
		snapshot, err := r.Snapshots().Latest(ctx, p)
		if errors.Is(err, store.ErrNotFound) {
			return refuse("not-materialized", ErrNotMaterialized)
		}
		if err != nil {
			return err
		}
		entries, err := r.Snapshots().Entries(ctx, p, snapshot)
		if err != nil {
			return err
		}
		current := make([]string, 0, len(entries))
		for _, entry := range entries {
			current = append(current, entry.KeyID)
		}
		if !slices.Equal(canonicalSet(current), canonicalSet(request.KeyIDs)) {
			return refuse("changed-key-set", ErrReauthUnitMismatch)
		}
		// No scope: the cap counts the caller's delegations across the instance.
		rows, err := az.DeveloperCredentials(ctx, caller.Principal, domain.Scope{})
		if err != nil {
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		generation, err := az.PrincipalGeneration(ctx, caller.Principal)
		if err != nil {
			return err
		}
		count := 0
		for _, c := range rows {
			if c.AuthorityPrincipal == caller.Principal && c.AuthorityGeneration == generation && c.Live(now, epoch) {
				count++
			}
		}
		if count >= MaxLiveDeveloperCredentials {
			return refuse("live-credential-cap", invalidDetail("four live developer credentials already exist; list and revoke one before minting"))
		}
		id, err := newID("devc")
		if err != nil {
			return err
		}
		principal, err := newID("devp")
		if err != nil {
			return err
		}
		value, verifier, err := crypto.NewArtifact(crypto.ArtifactDeveloper)
		if err != nil {
			return err
		}
		c := DeveloperCredential{ID: id, PrincipalID: domain.PrincipalID(principal), AuthorityPrincipal: caller.Principal, Scope: scope, PrefixHint: value[:15], ParentSessionID: caller.SessionID, ProviderID: caller.ProviderID, OAuth2ProviderID: caller.OAuth2ProviderID, SAMLProviderID: caller.SAMLProviderID, AuthMethod: caller.Assurance.Method, AuthorityGeneration: generation, CredentialEpoch: epoch, CreatedAt: now, ExpiresAt: now.Add(ttl), PersonalConsent: request.PersonalConsent}
		if err := az.CreateDeveloperCredential(ctx, c, verifier); err != nil {
			return err
		}
		e, err := domainEvent(ctx, audit.EventDeveloperCredentialMinted, caller.Principal, audit.Object{Type: "developer-credential", ID: id}, audit.Payload{"credential_id": id, "target_principal": principal, "human_authority": string(c.AuthorityPrincipal), "lifetime_seconds": int64(ttl / time.Second), "consent_current_and_future": true, "expires_at": c.ExpiresAt.Format(time.RFC3339Nano)})
		if err != nil {
			return err
		}
		e.AuthorityID = string(c.AuthorityPrincipal)
		if err := r.Audit().InsertTenant(ctx, p, e); err != nil {
			return err
		}
		out = MintedDeveloperCredential{c, value}
		return nil
	})
	if err != nil {
		return MintedDeveloperCredential{}, err
	}
	return out, nil
}

// List returns every credential still in force and the most recently ended ones,
// oldest first: the caller's own, or a whole project's. The bool reports that
// older ended credentials exist.
func (s *DeveloperCredentials) List(ctx context.Context, actor Actor, scope domain.Scope) ([]NamedDeveloperCredential, bool, error) {
	var out []NamedDeveloperCredential
	var truncated bool
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := s.now()
		var caller authz.Identity
		var p authz.Proof
		var err error
		if scope == (domain.Scope{}) {
			caller, err = actor.resolveSelf(ctx, az, now)
		} else {
			caller, p, err = authorize(ctx, az, actor, authz.OpDeveloperCredentialListProject, scope, now)
		}
		if err != nil {
			return err
		}
		if caller.SessionID == "" || caller.Class != domain.ClassHuman || caller.Artifact == authz.WorkspaceArtifact {
			return domain.ErrNotFound
		}
		var authority domain.PrincipalID
		if scope == (domain.Scope{}) {
			authority = caller.Principal
		}
		rows, err := az.DeveloperCredentials(ctx, authority, scope)
		if err != nil {
			return err
		}
		var kept, ended []DeveloperCredential
		for _, c := range rows {
			if scope == (domain.Scope{}) {
				if c.AuthorityPrincipal != caller.Principal {
					continue
				}
			} else if c.Scope.Org != scope.Org || c.Scope.Project != scope.Project {
				continue
			}
			if c.RevokedAt.IsZero() && now.Before(c.ExpiresAt) {
				kept = append(kept, c)
			} else {
				ended = append(ended, c)
			}
		}
		slices.SortFunc(ended, func(a, b DeveloperCredential) int {
			return cmp.Or(endedAt(b).Compare(endedAt(a)), strings.Compare(b.ID, a.ID))
		})
		ended, truncated = store.TrimFinishedHistory(ended)
		kept = append(kept, ended...)
		slices.SortFunc(kept, func(a, b DeveloperCredential) int {
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
		})
		out = make([]NamedDeveloperCredential, 0, len(kept))
		names := newPrincipalNames()
		for _, c := range kept {
			named := NamedDeveloperCredential{DeveloperCredential: c}
			if named.AuthorityPrincipalName, err = names.label(ctx, az, c.AuthorityPrincipal); err != nil {
				return err
			}
			out = append(out, named)
		}
		e, err := domainEvent(ctx, audit.EventDeveloperCredentialsListed, caller.Principal, audit.Object{Type: "developer-credential"}, audit.Payload{"row_count": len(out)})
		if err != nil {
			return err
		}
		if p != nil {
			return r.Audit().InsertTenant(ctx, p, e)
		}
		return az.RecordAuthEvent(ctx, e)
	})
	return out, truncated, err
}

// endedAt is when a revoked or expired credential stopped working. A bulk
// revocation also stamps credentials that expired long before it, so the
// revocation time counts only when it came first.
func endedAt(c DeveloperCredential) time.Time {
	if !c.RevokedAt.IsZero() && c.RevokedAt.Before(c.ExpiresAt) {
		return c.RevokedAt
	}
	return c.ExpiresAt
}

func (s *DeveloperCredentials) Revoke(ctx context.Context, actor Actor, scope domain.Scope, id string, all bool) error {
	if id == "" && !all || id != "" && all {
		return domain.ErrInvalid
	}
	return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := s.now()
		var caller authz.Identity
		var p authz.Proof
		var err error
		var authority domain.PrincipalID
		if scope == (domain.Scope{}) {
			caller, err = actor.resolveSelf(ctx, az, now)
			authority = caller.Principal
		} else {
			caller, p, err = authorize(ctx, az, actor, authz.OpDeveloperCredentialRevokeProject, scope, now)
		}
		if err != nil {
			return err
		}
		if caller.SessionID == "" || caller.Class != domain.ClassHuman || caller.Artifact == authz.WorkspaceArtifact {
			return domain.ErrNotFound
		}
		if id != "" {
			rows, err := az.DeveloperCredentials(ctx, authority, scope)
			if err != nil {
				return err
			}
			found := false
			for _, c := range rows {
				if c.ID == id && (authority == "" || c.AuthorityPrincipal == authority) && (scope.Org == "" || c.Scope.Org == scope.Org) && (scope.Project == "" || c.Scope.Project == scope.Project) {
					found = true
				}
			}
			if !found {
				return domain.ErrNotFound
			}
		}
		rows, err := az.RevokeDeveloperCredentials(ctx, authority, scope, id, now)
		if err != nil {
			return err
		}
		for _, c := range rows {
			e, err := developerRevocationEvent(ctx, caller.Principal, c, "explicit-revocation")
			if err != nil {
				return err
			}
			if p != nil {
				err = r.Audit().InsertTenant(ctx, p, e)
			} else {
				err = az.RecordAuthEvent(ctx, e)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}
func developerRevocationEvent(ctx context.Context, actor domain.PrincipalID, c DeveloperCredential, cause string) (audit.Event, error) {
	e, err := domainEvent(ctx, audit.EventDeveloperCredentialRevoked, actor, audit.Object{Type: "developer-credential", ID: c.ID}, audit.Payload{"credential_id": c.ID, "target_principal": string(c.PrincipalID), "human_authority": string(c.AuthorityPrincipal), "cause": cause, "scope": renderScope(c.Scope)})
	if err == nil {
		e.AuthorityID = string(c.AuthorityPrincipal)
	}
	return e, err
}
func (s *DeveloperCredentials) Policy(ctx context.Context, actor Actor) (time.Duration, error) {
	var out time.Duration
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpDeveloperCredentialPolicyRead, domain.Scope{}, s.now())
		if err != nil {
			return err
		}
		out, err = az.DeveloperCredentialPolicy(ctx)
		if err != nil {
			return err
		}
		e, err := domainEvent(ctx, audit.EventDeveloperCredentialPolicyRead, caller.Principal, audit.Object{Type: "developer-credential-policy"}, audit.Payload{})
		if err != nil {
			return err
		}
		return r.Audit().InsertInstance(ctx, p, e)
	})
	return out, err
}
func (s *DeveloperCredentials) SetPolicy(ctx context.Context, actor Actor, ceiling time.Duration) (time.Duration, error) {
	if ceiling < time.Second || ceiling > 8*time.Hour || ceiling%time.Second != 0 {
		return 0, domain.ErrInvalid
	}
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpDeveloperCredentialPolicyUpdate, domain.Scope{}, s.now())
		if err != nil {
			return err
		}
		old, err := az.DeveloperCredentialPolicy(ctx)
		if err != nil {
			return err
		}
		count := 0
		if ceiling < old {
			rows, err := az.ListDeveloperCredentials(ctx)
			if err != nil {
				return err
			}
			epoch, err := az.CredentialEpoch(ctx)
			if err != nil {
				return err
			}
			for _, c := range rows {
				if !c.Live(s.now(), epoch) {
					continue
				}
				generation, err := az.PrincipalGeneration(ctx, c.AuthorityPrincipal)
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if generation != c.AuthorityGeneration {
					continue
				}
				target := c.CreatedAt.Add(ceiling)
				if target.Before(c.ExpiresAt) {
					if err := az.ClampDeveloperCredentialExpiry(ctx, c.ID, target); err != nil {
						return err
					}
					count++
				}
			}
		}
		if err := az.SetDeveloperCredentialPolicy(ctx, ceiling); err != nil {
			return err
		}
		e, err := domainEvent(ctx, audit.EventDeveloperCredentialPolicyChanged, caller.Principal, audit.Object{Type: "developer-credential-policy"}, audit.Payload{"max_lifetime_seconds": int64(ceiling / time.Second), "clamped_count": count})
		if err != nil {
			return err
		}
		return r.Audit().InsertInstance(ctx, p, e)
	})
	return ceiling, err
}
