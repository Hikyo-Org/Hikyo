package authn

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// DeveloperCredential is immutable delegation metadata; verifier never leaves authn.
type DeveloperCredential struct {
	ID                  string
	PrincipalID         domain.PrincipalID
	AuthorityPrincipal  domain.PrincipalID
	Scope               domain.Scope
	PrefixHint          string
	ParentSessionID     string
	ProviderID          string
	OAuth2ProviderID    string
	SAMLProviderID      string
	AuthMethod          string
	AuthorityGeneration int64
	CredentialEpoch     int64
	CreatedAt           time.Time
	ExpiresAt           time.Time
	RevokedAt           time.Time
	// PersonalConsent is the minting human's explicit opt-in to receive their personal values through this credential.
	PersonalConsent bool
}

func (c DeveloperCredential) Live(now time.Time, epoch int64) bool {
	return c.RevokedAt.IsZero() && c.CredentialEpoch == epoch && now.Before(c.ExpiresAt)
}
func (r *Resolver) DeveloperCredentialByVerifier(ctx context.Context, v []byte) (DeveloperCredential, error) {
	if r.sq != nil {
		row, err := r.sq.DeveloperCredentialByVerifier(ctx, v)
		if err != nil {
			return DeveloperCredential{}, notFoundOr(err)
		}
		if subtle.ConstantTimeCompare(v, row.Verifier) != 1 {
			return DeveloperCredential{}, domain.ErrNotFound
		}
		return sqliteDeveloper(row)
	}
	row, err := r.pg.DeveloperCredentialByVerifier(ctx, v)
	if err != nil {
		return DeveloperCredential{}, notFoundOr(err)
	}
	if subtle.ConstantTimeCompare(v, row.Verifier) != 1 {
		return DeveloperCredential{}, domain.ErrNotFound
	}
	return pgDeveloper(row)
}
func (r *Resolver) ListDeveloperCredentials(ctx context.Context) ([]DeveloperCredential, error) {
	return r.listDeveloperCredentials(ctx, "", "", "")
}

// DeveloperCredentialsByProject reads one project's delegations, revoked and
// expired included.
func (r *Resolver) DeveloperCredentialsByProject(ctx context.Context, org domain.OrgID, project domain.ProjectID) ([]DeveloperCredential, error) {
	if org == "" || project == "" {
		return nil, domain.ErrInvalid
	}
	return r.listDeveloperCredentials(ctx, "", org, project)
}

// DeveloperCredentialsByAuthority reads one authority's delegations, revoked and
// expired included, by the developer_credentials_authority index.
func (r *Resolver) DeveloperCredentialsByAuthority(ctx context.Context, authority domain.PrincipalID) ([]DeveloperCredential, error) {
	if authority == "" {
		return nil, domain.ErrInvalid
	}
	return r.listDeveloperCredentials(ctx, authority, "", "")
}

// listDeveloperCredentials reads one authority's delegations when given, else
// one project's when given, else every delegation.
func (r *Resolver) listDeveloperCredentials(ctx context.Context, authority domain.PrincipalID, org domain.OrgID, project domain.ProjectID) ([]DeveloperCredential, error) {
	out := []DeveloperCredential{}
	if r.sq != nil {
		var rows []sqlitegen.DeveloperCredential
		var err error
		switch {
		case authority != "":
			rows, err = r.sq.ListDeveloperCredentialsByAuthority(ctx, string(authority))
		case project != "":
			rows, err = r.sq.ListDeveloperCredentialsByProject(ctx, sqlitegen.ListDeveloperCredentialsByProjectParams{OrgID: string(org), ProjectID: string(project)})
		default:
			rows, err = r.sq.ListDeveloperCredentials(ctx)
		}
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			c, err := sqliteDeveloper(row)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
	} else {
		var rows []pggen.DeveloperCredential
		var err error
		switch {
		case authority != "":
			rows, err = r.pg.ListDeveloperCredentialsByAuthority(ctx, string(authority))
		case project != "":
			rows, err = r.pg.ListDeveloperCredentialsByProject(ctx, pggen.ListDeveloperCredentialsByProjectParams{OrgID: string(org), ProjectID: string(project)})
		default:
			rows, err = r.pg.ListDeveloperCredentials(ctx)
		}
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			c, err := pgDeveloper(row)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
	}
	return out, nil
}
func (r *Resolver) DeveloperCredentialPolicy(ctx context.Context) (time.Duration, error) {
	var seconds int64
	var err error
	if r.sq != nil {
		seconds, err = r.sq.GetDeveloperCredentialPolicy(ctx)
	} else {
		seconds, err = r.pg.GetDeveloperCredentialPolicy(ctx)
	}
	if err != nil {
		return 0, err
	}
	if seconds < 1 || seconds > 28800 {
		return 0, fmt.Errorf("authn: corrupt developer credential ceiling")
	}
	return time.Duration(seconds) * time.Second, nil
}
func (r *Resolver) PeekDeveloperCredentialPolicy(ctx context.Context) (time.Duration, error) {
	var seconds int64
	var err error
	if r.sq != nil {
		seconds, err = r.sq.PeekDeveloperCredentialPolicy(ctx)
	} else {
		seconds, err = r.pg.PeekDeveloperCredentialPolicy(ctx)
	}
	if err != nil {
		return 0, err
	}
	if seconds < 1 || seconds > 28800 {
		return 0, fmt.Errorf("authn: corrupt developer credential ceiling")
	}
	return time.Duration(seconds) * time.Second, nil
}
func (r *Resolver) SetDeveloperCredentialPolicy(ctx context.Context, d time.Duration) error {
	if d < time.Second || d > 8*time.Hour || d%time.Second != 0 {
		return domain.ErrInvalid
	}
	if r.sq != nil {
		return r.sq.SetDeveloperCredentialPolicy(ctx, int64(d/time.Second))
	}
	return r.pg.SetDeveloperCredentialPolicy(ctx, int64(d/time.Second))
}
func (r *Resolver) RevokeDeveloperCredential(ctx context.Context, id string, at time.Time) error {
	if r.sq != nil {
		return r.sq.RevokeDeveloperCredential(ctx, sqlitegen.RevokeDeveloperCredentialParams{ID: id, RevokedAt: nullString(encodeTime(at))})
	}
	return r.pg.RevokeDeveloperCredential(ctx, pggen.RevokeDeveloperCredentialParams{ID: id, RevokedAt: pgTimestamp(at)})
}
func (r *Resolver) ClampDeveloperCredentialExpiry(ctx context.Context, id string, at time.Time) error {
	if r.sq != nil {
		return r.sq.ClampDeveloperCredentialExpiry(ctx, sqlitegen.ClampDeveloperCredentialExpiryParams{ID: id, Ceiling: encodeTime(at)})
	}
	return r.pg.ClampDeveloperCredentialExpiry(ctx, pggen.ClampDeveloperCredentialExpiryParams{ID: id, Ceiling: pgTimestamp(at)})
}
func (r *Resolver) InsertDeveloperCredential(ctx context.Context, c DeveloperCredential, verifier []byte) error {
	if r.sq != nil {
		return r.sq.InsertDeveloperCredential(ctx, sqlitegen.InsertDeveloperCredentialParams{ID: c.ID, PrincipalID: string(c.PrincipalID), AuthorityPrincipalID: string(c.AuthorityPrincipal), OrgID: string(c.Scope.Org), ProjectID: string(c.Scope.Project), EnvID: string(c.Scope.Env), Verifier: verifier, PrefixHint: c.PrefixHint, ParentSessionID: c.ParentSessionID, ProviderID: c.ProviderID, Oauth2ProviderID: c.OAuth2ProviderID, SamlProviderID: c.SAMLProviderID, AuthMethod: c.AuthMethod, AuthorityGeneration: c.AuthorityGeneration, CredentialEpoch: c.CredentialEpoch, CreatedAt: encodeTime(c.CreatedAt), ExpiresAt: encodeTime(c.ExpiresAt), PersonalConsent: boolInt(c.PersonalConsent)})
	}
	return r.pg.InsertDeveloperCredential(ctx, pggen.InsertDeveloperCredentialParams{ID: c.ID, PrincipalID: string(c.PrincipalID), AuthorityPrincipalID: string(c.AuthorityPrincipal), OrgID: string(c.Scope.Org), ProjectID: string(c.Scope.Project), EnvID: string(c.Scope.Env), Verifier: verifier, PrefixHint: c.PrefixHint, ParentSessionID: c.ParentSessionID, ProviderID: c.ProviderID, Oauth2ProviderID: c.OAuth2ProviderID, SamlProviderID: c.SAMLProviderID, AuthMethod: c.AuthMethod, AuthorityGeneration: c.AuthorityGeneration, CredentialEpoch: c.CredentialEpoch, CreatedAt: pgTimestamp(c.CreatedAt), ExpiresAt: pgTimestamp(c.ExpiresAt), PersonalConsent: int32(boolInt(c.PersonalConsent))})
}
func sqliteDeveloper(row sqlitegen.DeveloperCredential) (DeveloperCredential, error) {
	c := DeveloperCredential{ID: row.ID, PrincipalID: domain.PrincipalID(row.PrincipalID), AuthorityPrincipal: domain.PrincipalID(row.AuthorityPrincipalID), Scope: domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID), Env: domain.EnvID(row.EnvID)}, PrefixHint: row.PrefixHint, ParentSessionID: row.ParentSessionID, ProviderID: row.ProviderID, OAuth2ProviderID: row.Oauth2ProviderID, SAMLProviderID: row.SamlProviderID, AuthMethod: row.AuthMethod, AuthorityGeneration: row.AuthorityGeneration, CredentialEpoch: row.CredentialEpoch, PersonalConsent: row.PersonalConsent == 1}
	var err error
	c.CreatedAt, err = decodeTime(row.CreatedAt)
	if err != nil {
		return c, err
	}
	c.ExpiresAt, err = decodeTime(row.ExpiresAt)
	if err != nil {
		return c, err
	}
	if row.RevokedAt.Valid {
		c.RevokedAt, err = decodeTime(row.RevokedAt.String)
		if err != nil {
			return c, err
		}
	}
	return c, nil
}
func pgDeveloper(row pggen.DeveloperCredential) (DeveloperCredential, error) {
	c := DeveloperCredential{ID: row.ID, PrincipalID: domain.PrincipalID(row.PrincipalID), AuthorityPrincipal: domain.PrincipalID(row.AuthorityPrincipalID), Scope: domain.Scope{Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID), Env: domain.EnvID(row.EnvID)}, PrefixHint: row.PrefixHint, ParentSessionID: row.ParentSessionID, ProviderID: row.ProviderID, OAuth2ProviderID: row.Oauth2ProviderID, SAMLProviderID: row.SamlProviderID, AuthMethod: row.AuthMethod, AuthorityGeneration: row.AuthorityGeneration, CredentialEpoch: row.CredentialEpoch, PersonalConsent: row.PersonalConsent == 1}
	if !row.CreatedAt.Valid || !row.ExpiresAt.Valid {
		return c, fmt.Errorf("authn: missing developer timestamps")
	}
	c.CreatedAt = row.CreatedAt.Time
	c.ExpiresAt = row.ExpiresAt.Time
	if row.RevokedAt.Valid {
		c.RevokedAt = row.RevokedAt.Time
	}
	return c, nil
}

// LiveDeveloperCredentialsInOrg pages the live delegations minted inside one
// org in id order. Live means what DeveloperCredential.Live means: not revoked,
// not expired and minted under the instance's current credential epoch. A
// non-empty authority narrows the page to one human. The caller authorized
// credential-reset at the org first; the page is bounded so a large org cannot
// make the enumeration unbounded.
func (r *Resolver) LiveDeveloperCredentialsInOrg(ctx context.Context, org domain.OrgID, authority domain.PrincipalID, afterID string, limit int, now time.Time) ([]DeveloperCredential, error) {
	if org == "" || limit < 1 || limit > domain.MaxIncidentPage {
		return nil, domain.ErrInvalid
	}
	epoch, err := r.CredentialEpoch(ctx)
	if err != nil {
		return nil, err
	}
	out := []DeveloperCredential{}
	if r.sq != nil {
		rows, err := r.sq.ListLiveDeveloperCredentialsInOrg(ctx, sqlitegen.ListLiveDeveloperCredentialsInOrgParams{
			OrgID: string(org), Now: encodeTime(now), Epoch: epoch, AfterID: afterID, Authority: string(authority), RowLimit: int64(limit),
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			c, err := sqliteDeveloper(row)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, nil
	}
	rows, err := r.pg.ListLiveDeveloperCredentialsInOrg(ctx, pggen.ListLiveDeveloperCredentialsInOrgParams{
		OrgID: string(org), Now: pgTimestamp(now), Epoch: epoch, AfterID: afterID, Authority: string(authority), RowLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		c, err := pgDeveloper(row)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// LiveDeveloperCredentialsByAuthority reads at most limit live delegations of one
// person (not revoked, not expired, current epoch and authority generation), in
// every org. A contained, privacy-restricted or erased person has none: admission
// refuses every delegation of theirs. So has an unknown id: check that it exists first.
func (r *Resolver) LiveDeveloperCredentialsByAuthority(ctx context.Context, authority domain.PrincipalID, limit int, now time.Time) ([]DeveloperCredential, error) {
	if authority == "" || limit < 1 || limit > math.MaxInt32 {
		return nil, domain.ErrInvalid
	}
	epoch, err := r.CredentialEpoch(ctx)
	if err != nil {
		return nil, err
	}
	generation, err := r.PrincipalGeneration(ctx, authority)
	if errors.Is(err, domain.ErrNotFound) {
		return []DeveloperCredential{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []DeveloperCredential{}
	if r.sq != nil {
		rows, err := r.sq.ListLiveDeveloperCredentialsByAuthority(ctx, sqlitegen.ListLiveDeveloperCredentialsByAuthorityParams{
			Authority: string(authority), Generation: generation, Now: encodeTime(now), Epoch: epoch, RowLimit: int64(limit),
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			c, err := sqliteDeveloper(row)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, nil
	}
	rows, err := r.pg.ListLiveDeveloperCredentialsByAuthority(ctx, pggen.ListLiveDeveloperCredentialsByAuthorityParams{
		Authority: string(authority), Generation: generation, Now: pgTimestamp(now), Epoch: epoch, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		c, err := pgDeveloper(row)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// LiveDeveloperCredentialInOrg reads one live delegation of the org by id (and,
// when given, authority), so the cost does not depend on how many the org holds.
// An absent or no longer live one is ErrNotFound.
func (r *Resolver) LiveDeveloperCredentialInOrg(ctx context.Context, org domain.OrgID, authority domain.PrincipalID, id string, now time.Time) (DeveloperCredential, error) {
	if org == "" || id == "" {
		return DeveloperCredential{}, domain.ErrInvalid
	}
	epoch, err := r.CredentialEpoch(ctx)
	if err != nil {
		return DeveloperCredential{}, err
	}
	if r.sq != nil {
		row, err := r.sq.GetLiveDeveloperCredentialInOrg(ctx, sqlitegen.GetLiveDeveloperCredentialInOrgParams{
			OrgID: string(org), ID: id, Now: encodeTime(now), Epoch: epoch, Authority: string(authority),
		})
		if err != nil {
			return DeveloperCredential{}, notFoundOr(err)
		}
		return sqliteDeveloper(row)
	}
	row, err := r.pg.GetLiveDeveloperCredentialInOrg(ctx, pggen.GetLiveDeveloperCredentialInOrgParams{
		OrgID: string(org), ID: id, Now: pgTimestamp(now), Epoch: epoch, Authority: string(authority),
	})
	if err != nil {
		return DeveloperCredential{}, notFoundOr(err)
	}
	return pgDeveloper(row)
}

// DeveloperCredentialInScope reads one delegation by id at its exact org, project
// and env placement (and, when given, authority), revoked or expired included, so
// its cost does not depend on the table size. None there is ErrNotFound.
func (r *Resolver) DeveloperCredentialInScope(ctx context.Context, scope domain.Scope, authority domain.PrincipalID, id string) (DeveloperCredential, error) {
	if scope.Org == "" || id == "" {
		return DeveloperCredential{}, domain.ErrInvalid
	}
	if r.sq != nil {
		row, err := r.sq.GetDeveloperCredentialInScope(ctx, sqlitegen.GetDeveloperCredentialInScopeParams{
			ID: id, OrgID: string(scope.Org), ProjectID: string(scope.Project), EnvID: string(scope.Env), Authority: string(authority),
		})
		if err != nil {
			return DeveloperCredential{}, notFoundOr(err)
		}
		return sqliteDeveloper(row)
	}
	row, err := r.pg.GetDeveloperCredentialInScope(ctx, pggen.GetDeveloperCredentialInScopeParams{
		ID: id, OrgID: string(scope.Org), ProjectID: string(scope.Project), EnvID: string(scope.Env), Authority: string(authority),
	})
	if err != nil {
		return DeveloperCredential{}, notFoundOr(err)
	}
	return pgDeveloper(row)
}
