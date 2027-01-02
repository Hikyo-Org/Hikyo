package service

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// SessionCompletion is the closed input to the transaction-local session
// completion module. Creation and rotation are separate variants: creation
// owns a new row and clocks, while rotation preserves the live row's identity
// and clocks. A caller cannot select one behaviour with a Boolean flag.
type SessionCompletion interface {
	sessionCompletion()
}

// sessionCompletionAttempt carries refusal beside a display-once result so
// callers can commit required refusal audits without publishing values from a
// rolled-back transaction attempt.
type sessionCompletionAttempt struct {
	result  LoginResult
	refused sessionRefusal
	// retryAfter is the refusing budget window's wait when refused is
	// sessionRefusedOverloaded, so the committed 429 advertises it (#806).
	retryAfter time.Duration
	// cloned reports a committed clone response. The caller records the account
	// failure after the transaction: the shared limiter takes its own connection.
	cloned bool
}

// refusal is the committed refusal as the error returned to the caller. A
// budget overflow keeps the wait its window reported.
func (a sessionCompletionAttempt) refusal() error {
	if a.refused == sessionRefusedOverloaded && a.retryAfter > 0 {
		return &admission.RateLimitedError{Cause: admission.ErrOverloaded, Wait: a.retryAfter}
	}
	return a.refused.err()
}

type sessionRefusal uint8

const (
	sessionNotRefused sessionRefusal = iota
	sessionRefusedUnauthenticated
	sessionRefusedWindowClosed
	sessionRefusedAlreadyLinked
	// sessionRefusedOverloaded is a refusal whose audit event commits but
	// whose answer is the shared pre-auth 429: the `signup` budget overflow
	// of a federated sign-up (#607).
	sessionRefusedOverloaded
	sessionRefusedCLIFactorRequired
	sessionRefusedCLIPasskeyRequired
	sessionRefusedCodeReplayed
)

// err turns a committed refusal into the error returned to the caller. A
// sign-up budget refusal becomes admission.ErrOverloaded; no refusal is nil.
func (r sessionRefusal) err() error {
	switch r {
	case sessionNotRefused:
		return nil
	case sessionRefusedUnauthenticated:
		return domain.ErrUnauthenticated
	case sessionRefusedWindowClosed:
		return ErrReauthWindowClosed
	case sessionRefusedAlreadyLinked:
		return ErrAlreadyLinked
	case sessionRefusedOverloaded:
		return admission.ErrOverloaded
	case sessionRefusedCLIFactorRequired:
		return ErrCLILoginCodeRequired
	case sessionRefusedCLIPasskeyRequired:
		return errCLILoginPasskeyOnly
	case sessionRefusedCodeReplayed:
		return totpStepAlreadyUsed()
	default:
		return fmt.Errorf("%w: unknown committed session refusal", domain.ErrInvalid)
	}
}

func writeCommittedLoginResult(ctx context.Context, db *store.DB, fn func(context.Context, store.Repos, *authz.TxAuthorizer, *LoginResult) error) (LoginResult, error) {
	return tx.WriteResult(ctx, db, func(ctx context.Context, repos store.Repos, az *authz.TxAuthorizer) (LoginResult, error) {
		var result LoginResult
		err := fn(ctx, repos, az, &result)
		return result, err
	})
}

func writeCommittedSessionAttempt(ctx context.Context, db *store.DB, fn func(context.Context, store.Repos, *authz.TxAuthorizer, *sessionCompletionAttempt) error) (sessionCompletionAttempt, error) {
	return tx.WriteResult(ctx, db, func(ctx context.Context, repos store.Repos, az *authz.TxAuthorizer) (sessionCompletionAttempt, error) {
		var attempt sessionCompletionAttempt
		err := fn(ctx, repos, az, &attempt)
		return attempt, err
	})
}

func writeCommittedReauthResults(ctx context.Context, db *store.DB, fn func(context.Context, store.Repos, *authz.TxAuthorizer, *[]ReauthResult) error) ([]ReauthResult, error) {
	return tx.WriteResult(ctx, db, func(ctx context.Context, repos store.Repos, az *authz.TxAuthorizer) ([]ReauthResult, error) {
		var results []ReauthResult
		err := fn(ctx, repos, az, &results)
		return results, err
	})
}

func writeCommittedCLIReauth(ctx context.Context, db *store.DB, fn func(context.Context, store.Repos, *authz.TxAuthorizer, *CLIReauthRedeemed) error) (CLIReauthRedeemed, error) {
	return tx.WriteResult(ctx, db, func(ctx context.Context, repos store.Repos, az *authz.TxAuthorizer) (CLIReauthRedeemed, error) {
		var result CLIReauthRedeemed
		err := fn(ctx, repos, az, &result)
		return result, err
	})
}

// CreateSession describes a newly authenticated session. Factor verification,
// audit events and any provider-specific binding stay with the caller.
type CreateSession struct {
	account      authz.Account
	artifact     Artifact
	assurance    Assurance
	csrf         sessionCSRF
	providerID   string
	cliHandoffID string
}

func (CreateSession) sessionCompletion() {}

// RotateSession describes a live session whose bearer and factor projection
// are replaced in place. The caller must authenticate session inside the same
// transaction immediately before completion.
type RotateSession struct {
	session authz.Identity
	account authz.Account
	factors []string
	// verifiedStepUp is set only by a step-up ceremony that has just verified
	// a qualifying factor; it restarts the instance-admin window (DEC-24).
	verifiedStepUp bool
}

func (RotateSession) sessionCompletion() {}

// sessionCSRF keeps browser-only CSRF creation caller-explicit without a
// Boolean option on the completion module.
type sessionCSRF uint8

const (
	sessionWithoutCSRF sessionCSRF = iota + 1
	sessionWithCSRF
)

// completeSession owns display-once artifact creation, verifier persistence,
// factor serialization and LoginResult projection. It must run inside the
// caller's write transaction, whose tx.WriteResult return publishes only the
// attempt that committed.
func (s *Auth) completeSession(ctx context.Context, az *authz.TxAuthorizer, completion SessionCompletion, now time.Time) (LoginResult, error) {
	var result LoginResult
	var err error
	switch value := completion.(type) {
	case CreateSession:
		result, err = s.createCompletedSession(ctx, az, value, now)
	case RotateSession:
		result, err = s.rotateCompletedSession(ctx, az, value, now)
	default:
		err = fmt.Errorf("%w: unknown session completion variant", domain.ErrInvalid)
	}
	if err == nil {
		err = s.auditPublicAdminStepUp(ctx, az, result)
	}
	if err != nil {
		return LoginResult{}, err
	}
	return result, nil
}

func (s *Auth) createCompletedSession(ctx context.Context, az *authz.TxAuthorizer, completion CreateSession, now time.Time) (LoginResult, error) {
	if !completion.artifact.Valid() {
		return LoginResult{}, fmt.Errorf("%w: unknown session artifact %q", domain.ErrInvalid, completion.artifact)
	}
	if completion.account.ID == "" || completion.account.PrincipalID == "" {
		return LoginResult{}, fmt.Errorf("%w: session creation requires an account", domain.ErrInvalid)
	}
	switch {
	case completion.artifact == ArtifactBrowser && completion.csrf != sessionWithCSRF:
		return LoginResult{}, fmt.Errorf("%w: browser session requires CSRF creation", domain.ErrInvalid)
	case completion.artifact == ArtifactCLI && completion.csrf != sessionWithoutCSRF:
		return LoginResult{}, fmt.Errorf("%w: CLI session cannot create a CSRF token", domain.ErrInvalid)
	}

	value, verifier, err := crypto.NewArtifact(completion.artifact.bearerKind())
	if err != nil {
		return LoginResult{}, err
	}
	var csrfValue string
	var csrfVerifier []byte
	if completion.csrf == sessionWithCSRF {
		csrfValue, csrfVerifier, err = crypto.NewArtifact(crypto.ArtifactCSRF)
		if err != nil {
			return LoginResult{}, err
		}
	}
	sessionID, err := newID("ses")
	if err != nil {
		return LoginResult{}, err
	}
	generation, err := az.PrincipalGeneration(ctx, completion.account.PrincipalID)
	if err != nil {
		return LoginResult{}, err
	}
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return LoginResult{}, err
	}
	factors := append([]string(nil), completion.assurance.Factors...)
	factorsJSON, err := json.Marshal(factors, jsonwire.Stable)
	if err != nil {
		return LoginResult{}, err
	}
	// The enrolment gate (#760) is stamped from LIVE state, not a caller flag, so
	// every password mint — the login itself and every reissue after a
	// confirm/remove/regenerate — is judged the same way and a new credential can
	// never mint itself an ungated session. It restricts only a local-password
	// session (the store column "confines a password-assured session") on a
	// `required` instance whose account still holds no factor; a factor then
	// standing (or an OIDC/SAML/passkey method) reads as false.
	enrolmentRequired, err := s.computeEnrolmentRequired(ctx, az, completion.assurance.Method, completion.account.ID)
	if err != nil {
		return LoginResult{}, err
	}
	wire := audit.FromContext(ctx)
	session := authz.NewSession{
		ID: sessionID, PrincipalID: completion.account.PrincipalID, Verifier: verifier,
		Artifact: completion.artifact.String(), SessionGeneration: generation, CredentialEpoch: epoch,
		AuthMethod: completion.assurance.Method, Factors: string(factorsJSON),
		AuthenticatedAt: completion.assurance.AuthenticatedAt, CeremonyID: completion.assurance.CeremonyID,
		CreatedAt: now, IdleExpiresAt: now.Add(completion.artifact.idle()),
		AbsoluteExpiresAt: now.Add(completion.artifact.absolute()),
		SourceIP:          wire.SourceIP, UserAgent: wire.UserAgent,
		ProviderID: completion.providerID, CSRFVerifier: csrfVerifier,
		CLIHandoffID:      completion.cliHandoffID,
		EnrolmentRequired: enrolmentRequired,
	}
	// A handoff mint (CLI login) carries another session's proof, so it never
	// starts a step-up window.
	if completion.cliHandoffID == "" && authz.QualifyingFactor(factors) {
		session.SteppedUpAt = now
	}
	if err := az.MintSession(ctx, session); err != nil {
		return LoginResult{}, err
	}
	return LoginResult{
		SessionToken: value, SessionID: sessionID, Artifact: completion.artifact,
		CreatedAt: now, IdleExpires: session.IdleExpiresAt, AbsExpires: session.AbsoluteExpiresAt,
		Principal: completion.account.PrincipalID, AccountID: completion.account.ID,
		DisplayName: completion.account.DisplayName,
		Assurance: Assurance{
			Method: completion.assurance.Method, Factors: factors,
			AuthenticatedAt: completion.assurance.AuthenticatedAt, CeremonyID: completion.assurance.CeremonyID,
		},
		CSRFToken: csrfValue,
		SteppedUp: !session.SteppedUpAt.IsZero(),
	}, nil
}

func (s *Auth) rotateCompletedSession(ctx context.Context, az *authz.TxAuthorizer, completion RotateSession, now time.Time) (LoginResult, error) {
	artifact := Artifact(completion.session.Artifact)
	if !artifact.Valid() || completion.session.SessionID == "" {
		return LoginResult{}, fmt.Errorf("%w: rotation requires a live browser or CLI session", domain.ErrInvalid)
	}
	if completion.account.ID == "" || completion.account.PrincipalID == "" {
		return LoginResult{}, fmt.Errorf("%w: session rotation requires an account", domain.ErrInvalid)
	}
	if completion.account.PrincipalID != completion.session.Principal {
		return LoginResult{}, fmt.Errorf("%w: rotation account does not own session", domain.ErrInvalid)
	}
	value, verifier, err := crypto.NewArtifact(artifact.bearerKind())
	if err != nil {
		return LoginResult{}, err
	}
	factors := append([]string(nil), completion.factors...)
	factorsJSON, err := json.Marshal(factors, jsonwire.Stable)
	if err != nil {
		return LoginResult{}, err
	}
	if err := az.RotateSessionFactors(ctx, completion.session.SessionID, verifier, string(factorsJSON)); err != nil {
		return LoginResult{}, err
	}
	if completion.verifiedStepUp {
		if err := az.StampSessionStepUp(ctx, completion.session.SessionID, now); err != nil {
			return LoginResult{}, err
		}
	}
	return LoginResult{
		SteppedUp:    completion.verifiedStepUp || completion.session.SteppedUp,
		SessionToken: value, SessionID: completion.session.SessionID, Artifact: artifact,
		CreatedAt: completion.session.CreatedAt, IdleExpires: completion.session.IdleExpiresAt,
		AbsExpires: completion.session.AbsoluteExpiresAt, Principal: completion.session.Principal,
		AccountID: completion.account.ID, DisplayName: completion.account.DisplayName,
		Assurance: Assurance{
			Method: completion.session.Assurance.Method, Factors: factors,
			AuthenticatedAt: completion.session.Assurance.AuthenticatedAt,
			CeremonyID:      completion.session.Assurance.CeremonyID,
		},
	}, nil
}

// derivedFactors is the factor set a session derived from another one may
// carry. The ML-DSA marker records that this session's own ceremony verified
// such a key, so it is not copied. The step-up window is never copied either.
func derivedFactors(factors []string) []string {
	return slices.DeleteFunc(slices.Clone(factors), func(f string) bool { return f == authz.FactorWebAuthnMLDSA })
}

// derivedFactorsJSON is derivedFactors over a stored factor record.
func derivedFactorsJSON(raw string) (string, error) {
	var factors []string
	if err := json.Unmarshal([]byte(raw), &factors); err != nil {
		return "", fmt.Errorf("service: stored session factors are unparseable: %w", err)
	}
	out, err := json.Marshal(derivedFactors(factors), jsonwire.Stable)
	return string(out), err
}
