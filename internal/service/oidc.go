package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/federationhttp"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/oidcrp"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Multi-provider OIDC (#54, human-auth ADR - Login methods, Identity linking,
// The OIDC transaction). The relying-party wire mechanics live behind
// internal/oidcrp; every product decision the library does not make - mix-up
// defence, byte-exact linking, purpose walls, the browser binding, assurance
// evaluation - lives here.

const (
	// OIDCKind and OAuth2Kind are the identity-key discriminators, spelled once
	// in domain.ProviderKind.
	OIDCKind   = string(domain.ProviderOIDC)
	OAuth2Kind = string(domain.ProviderOAuth2)
	// oidcTxLifetime is the transaction's single-use window.
	oidcTxLifetime = 10 * time.Minute
	// oidcAuthTimeBound is the reauth freshness bound on the provider-asserted
	// auth_time (A7): older than this is a stale re-login, refused.
	oidcAuthTimeBound = 5 * time.Minute
	// oidcAuthTimeSkew is the provider-clock tolerance on auth_time, both ways.
	oidcAuthTimeSkew = time.Minute
	// bindingSession and bindingBrowserCookie are the transaction binding kinds
	// (A2). No default callback branch exists: exactly one is set.
	bindingSession       = "session"
	bindingBrowserCookie = "browser-cookie"
	// OIDC transaction purposes. A response obtained for one cannot complete
	// another (purpose walls).
	purposeLogin  = "login"
	purposeLink   = "link"
	purposeReauth = "reauth"
	// purposeClaim spends a credential-establishment authority through a
	// federated round-trip (#610); shared by the oidc and oauth2 kinds.
	purposeClaim = "claim"
)

// OIDC refusal causes: the closed enum recorded on auth.oidc_refused. By class,
// never by detail, so the trail is not the oracle the uniform response is not.
const (
	causeMixup           = "mixup"
	causeNonce           = "nonce"
	causePurpose         = "purpose"
	causeState           = "state"
	causeIssuer          = "issuer"
	causeAudience        = "audience"
	causeSignature       = "signature"
	causeEpoch           = "epoch"
	causeIDPError        = "idp-error"
	causeExpired         = "expired"
	causeUnknownIdentity = "unknown-identity"
	causeNoPolicy        = "no-assurance-policy"
	causeNoAuthTime      = "no-auth-time"
	causeBinding         = "binding"
	causeReconciliation  = "reconciliation"
	causeWindowClosed    = "window-zero"
	causeNoPossession    = "no-possession"
	causeDowngrade       = "downgrade"
	// causeIdentityExists refuses a claim whose (kind, issuer, subject) is
	// already bound to an account; the authority stays unspent (#610).
	causeIdentityExists = "identity-exists"
)

// possessionAMR is the closed set of RFC 8176 amr values hikyo accepts as
// evidence of a possession factor for a reauth: a hardware key, a software key,
// or a one-time password. "pwd"/"pin" (knowledge) and biometric-only values are
// deliberately excluded, so a password-only token can never open a reveal reauth
// window even when it satisfies a policy that keyed on acr alone. "mfa" is
// excluded too: RFC 8176 "mfa" only asserts that multiple factors were used, it
// does NOT prove any of them was a possession factor, so a token asserting only
// amr=["mfa"] carries no possession evidence and is refused (cause=no-possession).
var possessionAMR = map[string]bool{"hwk": true, "swk": true, "otp": true}

// hasPossessionAMR reports whether the token asserted a recognized possession
// factor, INDEPENDENTLY of policy satisfaction. Policy satisfaction (an acr
// match or an amr set) alone must not imply possession.
func hasPossessionAMR(amr []string) bool {
	for _, m := range amr {
		if possessionAMR[m] {
			return true
		}
	}
	return false
}

// Loud, structural OIDC refusals for callers acting on their own instance
// config or account - not the uniform pre-auth mask.
var (
	// ErrProviderExists reports a slug already in use.
	ErrProviderExists = errors.New("service: an OIDC provider with that slug already exists")
	// ErrProviderNotFound reports an unknown provider slug.
	ErrProviderNotFound = errors.New("service: no such OIDC provider")
	// ErrIssuerImmutable reports an attempt to change a provider's issuer (A3).
	ErrIssuerImmutable = errors.New("service: a provider issuer is immutable; delete and recreate")
	// ErrProviderRace reports a lost CAS on a provider reconfigure.
	ErrProviderRace = errors.New("service: provider row changed underneath this write")
	// ErrProviderDiscovery reports a discovery failure at provider write time.
	ErrProviderDiscovery = errors.New("service: provider discovery failed")
	// ErrPairwiseClientID refuses a client_id change on a provider whose
	// discovery advertises pairwise subjects only while identities are linked
	// under its issuer (#588 d2): every linked subject is bound to the old
	// client registration. Remedy: delete and recreate the provider, which
	// strands them explicitly. The ErrIssuerImmutable shape.
	ErrPairwiseClientID error = pairwiseClientIDError{}
	// ErrLastCredential refuses unlinking the last remaining credential.
	ErrLastCredential = errors.New("service: cannot unlink the last remaining credential")
	// ErrIdentityNotFound reports an unknown identity id on unlink.
	ErrIdentityNotFound = errors.New("service: no such linked identity")
	// ErrReauthWindowClosed refuses OIDC reauth where the effective window is 0
	// (a 0-window gate needs WebAuthn, which alone can bind the enumerated unit).
	ErrReauthWindowClosed = errors.New("service: reauthentication window is 0; a WebAuthn ceremony is required here")
)

type pairwiseClientIDError struct{}

func (pairwiseClientIDError) Error() string {
	return "service: " + pairwiseClientIDError{}.SafeDetail()
}
func (pairwiseClientIDError) SafeDetail() string {
	return "client_id: this provider issues pairwise subjects and has linked identities, so its client_id cannot change; delete and recreate the provider instead"
}

// providerIssuerMismatch is ErrProviderDiscovery naming the issuer the
// discovery document carries (a 400 whose detail is the remedy). It is
// reached only after instance-config authorization, and names only what the
// operator's own issuer URL published.
type providerIssuerMismatch struct{ discovered string }

func (e providerIssuerMismatch) Error() string {
	return "service: provider discovery failed: " + e.SafeDetail()
}
func (e providerIssuerMismatch) Unwrap() error { return ErrProviderDiscovery }
func (e providerIssuerMismatch) SafeDetail() string {
	return "issuer: the discovery document names issuer " + strconv.Quote(e.discovered) + "; configure that issuer instead"
}

// LifecycleProfileClerk is the v1 member of the closed directory-lifecycle
// profile enum (human-auth ADR, 2026-11-17 amendment, a). The profile names the
// directory's webhook dialect; today that is Svix's `svix-*` header names and
// Clerk's event payloads.
const LifecycleProfileClerk = "clerk"

// providerLifecycleAAD binds a sealed lifecycle signing secret to its provider
// row under its own field tag, so it cannot be swapped with the client secret.
func providerLifecycleAAD(providerID string) crypto.InstanceFieldAAD {
	return crypto.InstanceFieldAAD{OwnerTable: "oidc_providers", OwnerRowID: providerID, FieldTag: "lifecycle_secret"}
}

// providerSecretAAD binds a sealed client secret to the provider row that owns
// it, so a secret lifted from one row cannot be replayed into another's.
func providerSecretAAD(providerID string) crypto.InstanceFieldAAD {
	return crypto.InstanceFieldAAD{OwnerTable: "oidc_providers", OwnerRowID: providerID, FieldTag: "client_secret"}
}

// randToken is a high-entropy URL-safe value for a nonce or PKCE verifier. Both
// cross the IdP redirect; the nonce is stored hashed (A19), the PKCE verifier
// raw (it is sent at exchange).
func randToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("service: random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// discover reconstructs a provider from its issuer. The test seam
// OIDCDiscover, when set, replaces go-oidc discovery so a fixture can drive an
// httptest IdP whose discovery URL differs from a byte-variant issuer.
func (s *Auth) discover(ctx context.Context, issuer string) (*oidcrp.Provider, error) {
	if s.OIDCDiscover != nil {
		return s.OIDCDiscover(ctx, issuer)
	}
	return oidcrp.DiscoverWithPolicy(ctx, issuer, s.FederationPolicy)
}

// assurancePolicy is the parsed per-provider MFA policy (A12): a session gains
// multi-factor assurance only when the ID token carries an accepted acr or a
// required amr combination. Absent policy = single-factor (login yes, reveal no).
type assurancePolicy struct {
	ACRValues []string   `json:"acr_values"`
	AMRSets   [][]string `json:"amr_sets"`
}

const maxAssurancePolicyItems = 32

func validateAssurancePolicy(policy *string) (*string, error) {
	if policy == nil {
		return nil, nil
	}
	decoder := jsontext.NewDecoder(strings.NewReader(*policy))
	var p assurancePolicy
	if err := json.UnmarshalDecode(decoder, &p, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%w: invalid assurance_policy", domain.ErrInvalid)
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: assurance_policy carries trailing content", domain.ErrInvalid)
	}
	if len(p.ACRValues) > maxAssurancePolicyItems || len(p.AMRSets) > maxAssurancePolicyItems {
		return nil, fmt.Errorf("%w: assurance_policy has too many entries", domain.ErrInvalid)
	}
	for _, value := range p.ACRValues {
		if value == "" || strings.TrimSpace(value) != value {
			return nil, fmt.Errorf("%w: assurance_policy values must be non-empty and trimmed", domain.ErrInvalid)
		}
	}
	for _, set := range p.AMRSets {
		if len(set) == 0 || len(set) > maxAssurancePolicyItems {
			return nil, fmt.Errorf("%w: assurance_policy AMR sets must be non-empty and bounded", domain.ErrInvalid)
		}
		for _, value := range set {
			if value == "" || strings.TrimSpace(value) != value {
				return nil, fmt.Errorf("%w: assurance_policy values must be non-empty and trimmed", domain.ErrInvalid)
			}
		}
	}
	canonical, err := json.Marshal(p, jsonwire.Stable)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid assurance_policy", domain.ErrInvalid)
	}
	value := string(canonical)
	return &value, nil
}

// evaluateAssurance reports whether the provider's policy was satisfied by the
// token's acr/amr. Absent policy is never multi-factor.
func evaluateAssurance(policy *string, acr string, amr []string) (bool, error) {
	validated, err := validateAssurancePolicy(policy)
	if err != nil {
		return false, err
	}
	if validated == nil {
		return false, nil
	}
	var p assurancePolicy
	if err := json.Unmarshal([]byte(*validated), &p); err != nil {
		return false, fmt.Errorf("service: parsing a provider assurance policy: %w", err)
	}
	for _, v := range p.ACRValues {
		if acr != "" && acr == v {
			return true, nil
		}
	}
	have := map[string]bool{}
	for _, m := range amr {
		have[m] = true
	}
	for _, set := range p.AMRSets {
		if len(set) == 0 {
			continue
		}
		all := true
		for _, need := range set {
			if !have[need] {
				all = false
				break
			}
		}
		if all {
			return true, nil
		}
	}
	return false, nil
}

// oidcMethod is the assurance-record method for a federated session.
func oidcMethod(issuer string) string { return "oidc:" + issuer }

// oidcFactors encodes the session factor classes. When the provider policy was
// satisfied the record carries two distinct classes so AdequateAssurance treats
// it as multi-factor; otherwise one, single-factor (login yes, reveal no).
func oidcFactors(mfa bool) []string {
	if mfa {
		return []string{"oidc", "oidc-mfa"}
	}
	return []string{"oidc"}
}

// ---------------------------------------------------------------------------
// Provider administration (proof-bound, instance-config)
// ---------------------------------------------------------------------------

// Providers is the OIDC provider administration service. Configuration is an
// instance-config operation authorized at the chokepoint; a security-material
// change (issuer is immutable, so client, secret, assurance policy, or disable)
// sweeps every session authenticated through the provider in the same tx (A4).
type Providers struct {
	DB      *store.DB
	Keyring *crypto.Keyring
	// ExternalOrigin is the instance's public origin, used to build the
	// per-provider redirect URI (A1). Never derived from a request header.
	ExternalOrigin   string
	FederationPolicy federationhttp.Policy
	Now              func() time.Time
	Log              *slog.Logger
}

func (s *Providers) now() time.Time {
	return nowOr(s.Now)
}

// ProviderView is a provider as returned to an administrator. The client secret
// never leaves the server, so it is absent here.
type ProviderView struct {
	Slug            string
	DisplayName     string
	Issuer          string
	ClientID        string
	Scopes          string
	RedirectURI     string
	AssurancePolicy *string
	Enabled         bool
	RowVersion      int64
	// LifecycleProfile is nil when the provider takes no directory lifecycle
	// events. The signing secret is write-only: only whether one is set shows.
	LifecycleProfile   *string
	LifecycleSecretSet bool
	// LifecycleURI is the endpoint to register at the directory.
	LifecycleURI string
}

func (s *Providers) view(p authz.OIDCProvider) ProviderView {
	return ProviderView{
		Slug: p.Slug, DisplayName: p.DisplayName, Issuer: p.Issuer, ClientID: p.ClientID,
		Scopes: p.Scopes, RedirectURI: p.RedirectURI,
		AssurancePolicy: p.AssurancePolicy, Enabled: p.Enabled,
		RowVersion:       p.RowVersion,
		LifecycleProfile: p.LifecycleProfile, LifecycleSecretSet: len(p.LifecycleSecret) > 0,
		LifecycleURI: s.lifecycleURI(p.Slug),
	}
}

// ProviderInput is a create-or-update request body.
type ProviderInput struct {
	DisplayName     string
	Issuer          string
	ClientID        string
	ClientSecret    string
	Scopes          string
	AssurancePolicy *string
	Enabled         bool
	// LifecycleProfile selects the directory lifecycle dialect (nil: none).
	// LifecycleSecret is the directory's webhook signing secret; empty keeps the
	// stored one when the profile stays set, and is refused when none is stored.
	LifecycleProfile *string
	LifecycleSecret  string
	// CreateOnly distinguishes an API create from legacy internal upsert calls.
	// ExpectedRowVersion pins an API reconfiguration to the displayed row.
	CreateOnly         bool
	ExpectedRowVersion *int64
}

func (s *Providers) redirectURI(slug string) string {
	return strings.TrimRight(s.ExternalOrigin, "/") + "/api/v1/auth/oidc/" + slug + "/callback"
}

func (s *Providers) lifecycleURI(slug string) string {
	return strings.TrimRight(s.ExternalOrigin, "/") + "/api/v1/auth/oidc/" + slug + "/lifecycle"
}

// validateLifecycle checks the closed profile enum and the secret's shape. A
// secret without a profile, or a malformed secret, is refused before anything
// is written. Whether a profile with no secret is acceptable depends on the
// stored row, so that half is decided in create and update.
func validateLifecycle(in ProviderInput) error {
	if in.LifecycleProfile == nil {
		if in.LifecycleSecret != "" {
			return fmt.Errorf("%w: lifecycle_secret needs a lifecycle_profile", domain.ErrInvalid)
		}
		return nil
	}
	if *in.LifecycleProfile != LifecycleProfileClerk {
		return fmt.Errorf("%w: unknown lifecycle_profile", domain.ErrInvalid)
	}
	if in.LifecycleSecret == "" {
		return nil
	}
	wh, err := standardwebhooks.NewWebhook(in.LifecycleSecret)
	if err != nil || wh == nil {
		return fmt.Errorf("%w: lifecycle_secret is not a Standard Webhooks signing secret", domain.ErrInvalid)
	}
	return nil
}

// sealLifecycle seals the lifecycle signing secret under its own AAD. Like
// sealSecret it returns the instance DEK version, which the caller fences on.
//
// fence:delegated: returns the sealed secret and its instance DEK version to
// the Put transaction, which fences before writing.
func (s *Providers) sealLifecycle(providerID, secret string) ([]byte, uint32, error) {
	sealer := s.Keyring.ForInstance()
	sealed, err := sealer.SealField(providerLifecycleAAD(providerID), []byte(secret))
	if err != nil {
		return nil, 0, err
	}
	return sealed, sealer.Version(), nil
}

// Put creates a provider or reconfigures an existing one. The issuer is
// immutable on update (A3): a changed issuer is refused by name. Discovery is
// re-run at write time and the document's issuer must byte-equal the configured
// one. A reconfigure that changes security material sweeps federated sessions.
// Changing the client ID is refused with ErrPairwiseClientID when discovery
// advertises only pairwise subjects and identities remain linked under the
// issuer. Discovery failures return ErrProviderDiscovery, with the discovered
// issuer named when it differs. Authorization, storage and sealing errors
// propagate.
func (s *Providers) Put(ctx context.Context, actor Actor, slug string, in ProviderInput) (ProviderView, error) {
	var out ProviderView
	validatedPolicy, err := validateAssurancePolicy(in.AssurancePolicy)
	if err != nil {
		return ProviderView{}, err
	}
	in.AssurancePolicy = validatedPolicy
	if err := validateLifecycle(in); err != nil {
		return ProviderView{}, err
	}
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		// Authorize BEFORE discovery closes an SSRF: only an instance-config
		// holder may make the server fetch an arbitrary issuer URL. Discovery
		// then validates the issuer (byte-exact) before anything is written.
		//
		// ponytail: the discovery fetch runs inside the write transaction, so it
		// holds sqlite's single writer for the length of a network round trip.
		// Acceptable here where login is not: provider configuration is a rare
		// operator action, not a hot path. If provider churn ever matters, split
		// it read/discover/write like the login path.
		caller, p, err := authorize(ctx, az, actor, authz.OpProviderPut, domain.Scope{}, s.now())
		if err != nil {
			return err
		}
		rp, derr := oidcrp.DiscoverWithPolicy(ctx, in.Issuer, s.FederationPolicy)
		if derr != nil {
			if s.Log != nil {
				s.Log.WarnContext(ctx, "oidc provider discovery failed", "slug", slug, "err", derr)
			}
			// A document naming another issuer names the remedy (#588 d1):
			// an Entra `common`, `organizations` or domain-name authority
			// discovers to the tenant GUID issuer the row must carry.
			var mismatch *oidcrp.IssuerMismatchError
			if errors.As(derr, &mismatch) {
				return providerIssuerMismatch{discovered: mismatch.Discovered}
			}
			return ErrProviderDiscovery
		}
		existing, err := az.ProviderBySlug(ctx, slug)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			if in.ExpectedRowVersion != nil {
				return ErrProviderRace
			}
			return s.create(ctx, r, az, p, caller.Principal, slug, in, &out)
		case err != nil:
			return err
		}
		if in.CreateOnly {
			return ErrProviderExists
		}
		if in.ExpectedRowVersion != nil && *in.ExpectedRowVersion != existing.RowVersion {
			return ErrProviderRace
		}
		if existing.Issuer != in.Issuer {
			return ErrIssuerImmutable
		}
		if existing.ClientID != in.ClientID && rp.PairwiseSubjectsOnly() {
			linked, err := az.CountExternalIdentitiesForIssuer(ctx, OIDCKind, existing.Issuer)
			if err != nil {
				return err
			}
			if linked > 0 {
				return ErrPairwiseClientID
			}
		}
		return s.update(ctx, r, az, p, caller.Principal, existing, in, &out)
	})
	if err != nil {
		return ProviderView{}, err
	}
	return out, nil
}

// fence:delegated — returns the sealed secret and its instance DEK version to
// create/update, which fence on that version (fenceInstanceVersion) in the
// write transaction before the provider row is written.
func (s *Providers) sealSecret(providerID, secret string) ([]byte, int64, error) {
	sealer := s.Keyring.ForInstance()
	sealed, err := sealer.SealField(providerSecretAAD(providerID), []byte(secret))
	if err != nil {
		return nil, 0, err
	}
	return sealed, int64(sealer.Version()), nil
}

func (s *Providers) create(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, p authz.Proof, principal domain.PrincipalID, slug string, in ProviderInput, out *ProviderView) error {
	id, err := newID("oidcp")
	if err != nil {
		return err
	}
	sealed, dek, err := s.sealSecret(id, in.ClientSecret)
	if err != nil {
		return err
	}
	var lifecycleSealed []byte
	if in.LifecycleProfile != nil {
		if in.LifecycleSecret == "" {
			return fmt.Errorf("%w: lifecycle_profile needs a lifecycle_secret", domain.ErrInvalid)
		}
		var lifecycleDEK uint32
		lifecycleSealed, lifecycleDEK, err = s.sealLifecycle(id, in.LifecycleSecret)
		if err != nil {
			return err
		}
		if err := fenceInstanceVersion(ctx, r, p, lifecycleDEK); err != nil {
			return err
		}
	}
	now := s.now()
	prov := authz.NewProvider{
		ID: id, Slug: slug, DisplayName: in.DisplayName, Kind: OIDCKind, Issuer: in.Issuer,
		ClientID: in.ClientID, ClientSecret: sealed, Scopes: in.Scopes, RedirectURI: s.redirectURI(slug),
		AssurancePolicy: in.AssurancePolicy, Enabled: in.Enabled,
		DEKVersion: dek, CreatedAt: now, UpdatedAt: now,
		LifecycleProfile: in.LifecycleProfile, LifecycleSecret: lifecycleSealed,
	}
	// Writer fence (invariant 7): refuse if a rotate-dek --instance retired the
	// version the secret was sealed under since sealSecret snapshotted it.
	if err := fenceInstanceVersion(ctx, r, p, uint32(dek)); err != nil {
		return err
	}
	if err := az.CreateProvider(ctx, prov); err != nil {
		return err
	}
	if err := s.auditChanged(ctx, r, p, principal, id, "created", 0); err != nil {
		return err
	}
	*out = s.view(authz.OIDCProvider{
		Slug: slug, DisplayName: in.DisplayName, Issuer: in.Issuer, ClientID: in.ClientID,
		Scopes: in.Scopes, RedirectURI: prov.RedirectURI,
		AssurancePolicy: in.AssurancePolicy, Enabled: in.Enabled,
		RowVersion:       1,
		LifecycleProfile: in.LifecycleProfile, LifecycleSecret: lifecycleSealed,
	})
	return nil
}

func (s *Providers) update(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, p authz.Proof, principal domain.PrincipalID, existing authz.OIDCProvider, in ProviderInput, out *ProviderView) error {
	sealed, dek, err := s.sealSecret(existing.ID, in.ClientSecret)
	if err != nil {
		return err
	}
	lifecycleSealed, lifecycleChanged, err := s.lifecycleForUpdate(ctx, r, p, existing, in)
	if err != nil {
		return err
	}
	// Lifecycle fields are not login-path material (ADR 2026-11-17 a): a write
	// that changes only them sweeps nothing. Anything else keeps sweeping.
	sweep := !lifecycleChanged || !s.loginPathUnchanged(existing, in)
	upd := authz.ProviderUpdate{
		ID: existing.ID, DisplayName: in.DisplayName, ClientID: in.ClientID, ClientSecret: sealed,
		Scopes: in.Scopes, RedirectURI: s.redirectURI(existing.Slug),
		AssurancePolicy: in.AssurancePolicy, Enabled: in.Enabled,
		DEKVersion: dek, RowVersion: existing.RowVersion, UpdatedAt: s.now(),
		LifecycleProfile: in.LifecycleProfile, LifecycleSecret: lifecycleSealed,
	}
	// Writer fence (invariant 7): refuse a secret sealed under a version a
	// concurrent rotate-dek --instance retired.
	if err := fenceInstanceVersion(ctx, r, p, uint32(dek)); err != nil {
		return err
	}
	swapped, err := az.UpdateProvider(ctx, upd)
	if err != nil {
		return err
	}
	if !swapped {
		return ErrProviderRace
	}
	// Any reconfigure changes security material (client, secret, assurance
	// policy, or enabled state; the issuer cannot change), so every session
	// authenticated through this provider is swept in the same tx (A4).
	var swept int64
	if sweep {
		if err := revokeDeveloperProvenance(ctx, az, principal, "provider", existing.ID, s.now()); err != nil {
			return err
		}
		swept, err = az.SweepSessionsForProvider(ctx, existing.ID)
		if err != nil {
			return err
		}
	}
	if err := s.auditChanged(ctx, r, p, principal, existing.ID, "updated", swept); err != nil {
		return err
	}
	*out = s.view(authz.OIDCProvider{
		Slug: existing.Slug, DisplayName: in.DisplayName, Issuer: existing.Issuer, ClientID: in.ClientID,
		Scopes: in.Scopes, RedirectURI: upd.RedirectURI,
		AssurancePolicy: in.AssurancePolicy, Enabled: in.Enabled,
		RowVersion:       existing.RowVersion + 1,
		LifecycleProfile: in.LifecycleProfile, LifecycleSecret: lifecycleSealed,
	})
	return nil
}

// lifecycleForUpdate resolves the sealed lifecycle secret an update writes and
// whether the lifecycle configuration changed at all. A cleared profile clears
// the secret; a kept profile with no new secret keeps the stored record.
func (s *Providers) lifecycleForUpdate(ctx context.Context, r store.Repos, p authz.Proof, existing authz.OIDCProvider, in ProviderInput) ([]byte, bool, error) {
	if in.LifecycleProfile == nil {
		return nil, existing.LifecycleProfile != nil, nil
	}
	if in.LifecycleSecret == "" {
		if existing.LifecycleProfile == nil || len(existing.LifecycleSecret) == 0 {
			return nil, false, fmt.Errorf("%w: lifecycle_profile needs a lifecycle_secret", domain.ErrInvalid)
		}
		return existing.LifecycleSecret, *existing.LifecycleProfile != *in.LifecycleProfile, nil
	}
	sealed, dek, err := s.sealLifecycle(existing.ID, in.LifecycleSecret)
	if err != nil {
		return nil, false, err
	}
	if err := fenceInstanceVersion(ctx, r, p, dek); err != nil {
		return nil, false, err
	}
	return sealed, true, nil
}

// loginPathUnchanged reports whether a reconfigure leaves everything but the
// lifecycle fields as stored, comparing the client secret by its plaintext (a
// reseal never reproduces the stored record). An unreadable stored secret counts
// as changed.
func (s *Providers) loginPathUnchanged(existing authz.OIDCProvider, in ProviderInput) bool {
	same := existing.DisplayName == in.DisplayName && existing.ClientID == in.ClientID &&
		existing.Scopes == in.Scopes && existing.Enabled == in.Enabled &&
		(existing.AssurancePolicy == nil) == (in.AssurancePolicy == nil) &&
		(existing.AssurancePolicy == nil || *existing.AssurancePolicy == *in.AssurancePolicy)
	if !same {
		return false
	}
	plain, err := s.Keyring.ForInstance().OpenField(providerSecretAAD(existing.ID), existing.ClientSecret)
	if err != nil {
		return false
	}
	defer crypto.Zero(plain)
	return subtle.ConstantTimeCompare(plain, []byte(in.ClientSecret)) == 1
}

// Get returns one provider by slug.
func (s *Providers) Get(ctx context.Context, actor Actor, slug string) (ProviderView, error) {
	var out ProviderView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpProviderGet, domain.Scope{}, s.now())
		if err != nil {
			return err
		}
		prov, err := az.ProviderBySlug(ctx, slug)
		if errors.Is(err, domain.ErrNotFound) {
			return ErrProviderNotFound
		}
		if err != nil {
			return err
		}
		out = s.view(prov)
		return s.auditRead(ctx, r, p, caller.Principal, "get", 1)
	})
	return out, err
}

// List returns every configured provider.
func (s *Providers) List(ctx context.Context, actor Actor) ([]ProviderView, error) {
	var out []ProviderView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpProviderList, domain.Scope{}, s.now())
		if err != nil {
			return err
		}
		rows, err := az.ListProviders(ctx)
		if err != nil {
			return err
		}
		out = make([]ProviderView, 0, len(rows))
		for _, row := range rows {
			out = append(out, s.view(row))
		}
		return s.auditRead(ctx, r, p, caller.Principal, "list", len(rows))
	})
	return out, err
}

// Delete removes a provider and sweeps its federated sessions (A4). Its
// transaction rows and federated sessions cascade on the FK (A14); the sweep
// runs after the provider row is locked so the count is accurate and no mint
// can race the delete.
func (s *Providers) Delete(ctx context.Context, actor Actor, slug string) error {
	return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpProviderDelete, domain.Scope{}, s.now())
		if err != nil {
			return err
		}
		prov, err := az.ProviderBySlug(ctx, slug)
		if errors.Is(err, domain.ErrNotFound) {
			return ErrProviderNotFound
		}
		if err != nil {
			return err
		}
		// Lock the provider row BEFORE sweeping, so the sweep runs with the row
		// held: a concurrent Phase-C mint guard either already committed (the
		// sweep then catches its session) or blocks on this lock and finds the
		// row gone once we commit (mint refused). The FK cascade (A14) is the
		// atomic backstop; this ordering keeps the sweep count accurate and is
		// race-safe even if FK enforcement were off.
		if err := az.LockProviderForDelete(ctx, prov.ID); errors.Is(err, domain.ErrNotFound) {
			return ErrProviderNotFound
		} else if err != nil {
			return err
		}
		swept, err := az.SweepSessionsForProvider(ctx, prov.ID)
		if err != nil {
			return err
		}
		if err := revokeDeveloperProvenance(ctx, az, caller.Principal, "provider", prov.ID, s.now()); err != nil {
			return err
		}
		if err := az.DeleteProvider(ctx, prov.ID); err != nil {
			return err
		}
		return s.auditChanged(ctx, r, p, caller.Principal, prov.ID, "deleted", swept)
	})
}

func (s *Providers) auditChanged(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID, providerID, change string, swept int64) error {
	e, err := newAuditEvent(ctx, audit.EventOIDCProviderChanged, principal,
		audit.Object{Type: "oidc_provider", ID: providerID}, audit.OutcomeSuccess, "",
		audit.Payload{"kind": OIDCKind, "provider_id": providerID, "change": change, "sessions_swept": int(swept)})
	if err != nil {
		return err
	}
	return r.Audit().InsertInstance(ctx, p, e)
}

func (s *Providers) auditRead(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID, query string, count int) error {
	e, err := newAuditEvent(ctx, audit.EventOIDCProviderRead, principal,
		audit.Object{Type: "oidc_provider"}, audit.OutcomeSuccess, "",
		audit.Payload{"kind": OIDCKind, "query": query, "row_count": count})
	if err != nil {
		return err
	}
	return r.Audit().InsertInstance(ctx, p, e)
}
