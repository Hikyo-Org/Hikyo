package service

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/federationhttp"
	"github.com/Hikyo-Org/hikyo/internal/oidcrp"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/webauthnrp"
)

// Human authentication: the local floor and credential establishment (#47,
// human-auth ADR). OIDC, WebAuthn, TOTP, recovery codes, the loopback and
// device-code transports and the full assurance check are #54, which this
// slice is explicitly the foundation for.

// Ops-spec session lifetimes (§ 3). CLI sessions may run longer than browser
// sessions because a session lifetime is not a plaintext-exposure window —
// disclosure is independently gated by the reveal ceremony and assurance.
const (
	CLISessionIdle     = 7 * 24 * time.Hour
	CLISessionAbsolute = 30 * 24 * time.Hour
	// BrowserSessionIdle/Absolute are the browser artifact's clocks. Recorded
	// here beside their sibling so the two are read together; the browser
	// artifact itself is minted by #54's login page.
	BrowserSessionIdle     = 24 * time.Hour
	BrowserSessionAbsolute = 7 * 24 * time.Hour
	// SlideGranularity bounds how often a read request rewrites the idle
	// clock. Without it every authenticated GET would issue a write; with it
	// the clock is accurate to the minute, which is three orders of magnitude
	// finer than the one-day window it governs.
	SlideGranularity = time.Minute
	// NewAddressGranularity bounds the same write when a machine credential is
	// used from another address than its stored one. The warning before an
	// allowed-networks change reads that address, so it may not lag a minute;
	// two hosts taking turns still cost one write per interval.
	NewAddressGranularity = 5 * time.Second
	// PasswordMinLength is the ADR's length floor: no composition rules, no
	// forced rotation. Composition rules produce `Password1!`.
	PasswordMinLength = 12
	// AuthorityLifetime is the credential-establishment window — the
	// no-session, no-assurance enrolment authority, and the tightest of the
	// one-shot token expiries.
	AuthorityLifetime = 15 * time.Minute
	// BootstrapLifetime is the first-administrator token's expiry. If it
	// lapses a new one is minted from the CLI on the host; it is never
	// re-displayed.
	BootstrapLifetime = 24 * time.Hour
)

// Artifact is a session artifact kind: the closed set of client classes this
// instance mints sessions for. It is a type rather than a bare string because
// it threads through login, minting and the audit trail, and each of those is
// a place a typo would otherwise become a silently different session class —
// a browser session with the CLI's lifetime, say, or a cookie leg with no CSRF
// contract.
type Artifact string

const (
	// ArtifactCLI is a terminal session: a replayable bearer token, no cookie
	// channel, and therefore no CSRF contract.
	ArtifactCLI Artifact = "cli"
	// ArtifactBrowser is a cookie session: HttpOnly token, shorter clocks, and
	// a synchronizer token the client must echo.
	ArtifactBrowser Artifact = "browser"
)

// Valid reports whether a names a kind this instance mints. The wire enum is
// closed, so anything else is a caller error rather than a future value.
func (a Artifact) Valid() bool { return a == ArtifactCLI || a == ArtifactBrowser }

func (a Artifact) String() string { return string(a) }

// idle is the clock this artifact slides on. Sliding a browser session by the
// CLI window would silently hand a cookie session the CLI's far longer life,
// which is the opposite of what two artifact kinds are for.
func (a Artifact) idle() time.Duration {
	if a == ArtifactBrowser {
		return BrowserSessionIdle
	}
	return CLISessionIdle
}

// absolute is the lifetime activity never extends.
func (a Artifact) absolute() time.Duration {
	if a == ArtifactBrowser {
		return BrowserSessionAbsolute
	}
	return CLISessionAbsolute
}

// bearerKind is the token grammar this artifact's value carries.
func (a Artifact) bearerKind() crypto.ArtifactType {
	if a == ArtifactBrowser {
		return crypto.ArtifactBrowserSession
	}
	return crypto.ArtifactCLISession
}

// Authentication methods, matching the wire enum.
const (
	MethodLocalPassword = "local-password"
	// MethodLocalPasskey is a discoverable WebAuthn login: user-verifying and
	// inherently multi-factor.
	MethodLocalPasskey = "local-passkey"
)

// ErrWeakPassword is a loud, specific refusal — password policy is evaluated
// at set time, where naming the rule helps the human and reveals nothing.
var ErrWeakPassword = passwordPolicyError(fmt.Sprintf("password must be at least %d characters", PasswordMinLength))

// ErrCredentialRace reports a verifier row that moved underneath a
// compare-and-swap. It is loud rather than retried-into-silence: the caller
// decides, and a pass that cannot converge fails rather than skipping.
var ErrCredentialRace = errors.New("service: credential row changed underneath this write")

// Auth is the human-authentication service.
type Auth struct {
	// OAuth2HTTPClient is a test transport seam; production uses bounded federation HTTP.
	OAuth2HTTPClient *http.Client
	// SelfConfig is the setup coordinator, wired by both server and host admin
	// composition roots. Its provisioning shares the first-admin transaction.
	SelfConfig *SelfConfig
	DB         *store.DB
	Keyring    *crypto.Keyring
	// KDF is the instance's configured Argon2id cost. Boot has already
	// verified it against the floor; this is the value new verifiers use.
	KDF crypto.PasswordParams
	// Admission is the instance-wide pre-authentication budget. Every path
	// that can run Argon2id — including the dummy-verifier path — passes
	// through it, or the budget is decorative.
	Admission *admission.Limiter
	// Now is injectable for tests; nil means time.Now.
	Now func() time.Time
	// ExternalOrigin is the instance's public origin; the OIDC callback validates
	// the redirect it replays against the per-provider registered URI (A1).
	ExternalOrigin   string
	FederationPolicy federationhttp.Policy
	// OIDCDiscover replaces go-oidc discovery in tests, so a fixture can point an
	// httptest IdP's discovery at a byte-variant issuer. Nil means oidcrp.Discover.
	OIDCDiscover func(ctx context.Context, issuer string) (*oidcrp.Provider, error)
	// WebAuthn is the relying party: RP ID + expected origins are instance config
	// derived from ExternalOrigin, never a request header (§5). They do not change
	// here: a managed apply that changes the origin builds a new Auth.
	// Nil means WebAuthn routes refuse (the RP could not be configured at boot).
	WebAuthn *webauthnrp.RP
	// ReauthWindow is the effective reauthentication window (default 0). OIDC
	// reauth opens a window only where it is > 0; a 0-window gate needs WebAuthn
	// (finding B18). #55's project-settings knob sets it per environment.
	ReauthWindow time.Duration
	// ReauthHardCap bounds the absolute age of a reauth window, never extended by
	// activity. Zero means the idle window value.
	ReauthHardCap time.Duration
	// Log records server-side faults that must not reach the caller — an
	// unreadable verifier answers the uniform refusal, and the reason it was
	// unreadable belongs in the process log and nowhere else.
	Log *slog.Logger

	// SecondFactorRequired is the instance's second-factor policy (#760): true
	// when HIKYO_SECOND_FACTOR is `required`, so a password login on an account
	// with no factor mints a session confined to enrolment. The composition root
	// wires it from config; the isolation harness leaves it false (optional),
	// today's local floor.
	SecondFactorRequired bool

	// registration is the policy surface a sign-up-intent OIDC login consults
	// for an unknown identity (#607), and signupBudget the instance-wide
	// `signup` category it charges (#579 d7 as amended). EnableSignup sets
	// both or neither; with neither, every sign-up door is closed and the
	// callback refuses `closed`, uncharged.
	registration *Registration
	MailFailed   func()
	signupBudget *Budget
	signupMail   func(context.Context) (*runtimeconfig.Bundle, error)

	// dummyRecoverySealed is a batch sealed once and opened on every
	// non-matching recovery path, so a miss costs the same envelope decrypt +
	// JSON decode + set scan as a hit — the recovery analogue of the login
	// dummy verifier, closing the account/batch existence timing oracle.
	dummyRecoveryOnce   sync.Once
	dummyRecoverySealed []byte
}

// EnableSignup wires the federated sign-up leg. Both halves are required: a
// policy without a budget would admit sign-ups unbudgeted (fail-open), so a
// nil budget is refused here, at construction, not discovered at a callback.
func (s *Auth) EnableSignup(registration *Registration, budget *Budget) error {
	if registration == nil || budget == nil {
		return errors.New("service: federated sign-up needs both the registration policy and the signup budget")
	}
	s.registration, s.signupBudget = registration, budget
	return nil
}

func (s *Auth) now() time.Time {
	return nowOr(s.Now)
}

// verifierAAD binds a sealed verifier to the row that owns it, so a verifier
// lifted from one account's row cannot be replayed into another's.
func verifierAAD(accountID string) crypto.InstanceFieldAAD {
	return crypto.InstanceFieldAAD{
		OwnerTable: "password_credentials", OwnerRowID: accountID, FieldTag: "verifier",
	}
}

// Assurance and Identity are the service layer's own shapes for what the
// chokepoint resolved. They are restated here rather than re-exported from
// internal/authz because the transport must not import the authorization
// package at all - the boundary test enforces that edge, and it is what keeps
// "handlers extract artifacts, they never evaluate policy" structural.
type Assurance struct {
	Method          string
	Provider        string
	Factors         []string
	AuthenticatedAt time.Time
	CeremonyID      string
}

// Identity is a live, resolved caller.
type Identity struct {
	Principal         domain.PrincipalID
	SessionID         string
	Artifact          Artifact
	Assurance         Assurance
	CreatedAt         time.Time
	IdleExpiresAt     time.Time
	AbsoluteExpiresAt time.Time
	// EnrolmentRequired mirrors the session flag (#760): whoami surfaces it so
	// the SPA renders the enrolment gate a flagged session is confined to.
	EnrolmentRequired bool
	// InstanceAuthorityWithheld names why this session cannot use the
	// instance-admin authority its principal holds (DEC-24), or "".
	InstanceAuthorityWithheld string
	// InstanceStepUpPasskey reports that a passkey step-up would restore it.
	InstanceStepUpPasskey bool
	// InstanceOperator is a disclosure-safe UI hint: the session can exercise the
	// instance-config authority the operator-only reads (retention health, update
	// status) require, the grant and its second factor. It is not an
	// authorization: every one of those reads is still judged per request.
	InstanceOperator bool
	// InstanceAuditRead gates audit navigation independently of instance-config.
	// It reflects what this session can exercise (the grant and its second
	// factor, so a password-only session reads false); every read still
	// authorizes normally.
	InstanceAuditRead bool
	// InstanceDirectory gates the Remotes navigation row for a directory-only
	// reader. It reflects what this session can exercise under the operation
	// behind GET /api/v1/instance/remotes (the instance-directory grant and its
	// second factor, so a password-only session reads false); every read still
	// authorizes normally.
	InstanceDirectory bool
	// DeliveryReportGrant is a disclosure-safe UI hint: where the caller may
	// grant `report-delivery-status`. No human holds that atom, so every grant
	// of it is an unheld grant, and this is exactly the grant-unheld rule's
	// reach (mayGrantUnheld). A hint, not an authorization.
	DeliveryReportGrant UnheldGrantReach
	// DisplayName is the human account's chosen name, the same value login
	// returns, so a reloaded SPA can name its holder instead of showing a
	// principal id. Empty for principals that have no account row (a machine
	// bearer resolving its own identity).
	DisplayName string
}

func identityOf(i authz.Identity) Identity {
	return Identity{
		Principal: i.Principal, SessionID: i.SessionID, Artifact: Artifact(i.Artifact),
		Assurance: Assurance{
			Method: i.Assurance.Method, Factors: i.Assurance.Factors,
			AuthenticatedAt: i.Assurance.AuthenticatedAt, CeremonyID: i.Assurance.CeremonyID,
		},
		CreatedAt: i.CreatedAt, IdleExpiresAt: i.IdleExpiresAt, AbsoluteExpiresAt: i.AbsoluteExpiresAt,
		EnrolmentRequired: i.EnrolmentRequired,
	}
}

// LoginResult is a freshly minted session. SessionToken is returned exactly
// once, to exactly one caller.
type LoginResult struct {
	SessionToken string
	SessionID    string
	Artifact     Artifact
	CreatedAt    time.Time
	IdleExpires  time.Time
	AbsExpires   time.Time
	Principal    domain.PrincipalID
	AccountID    string
	DisplayName  string
	Assurance    Assurance
	// CSRFToken is the synchronizer token for a browser session, returned once
	// at mint (A9). Empty for CLI sessions.
	CSRFToken string
	// SteppedUp reports that the session's instance-admin step-up window is open.
	SteppedUp bool
	// Challenge is set instead of a session when a browser password login lands
	// on an account with an enrolled factor (#760): no session and no cookie
	// exist until a finish op consumes the challenge. When it is non-nil every
	// session field above is empty.
	Challenge *LoginChallengeIssued
}

// LoginChallengeIssued is the 202 outcome of a browser password login on an
// account with an enrolled factor: the continuation handle, its expiry, and the
// factor classes that can satisfy it. No session exists yet (#760).
type LoginChallengeIssued struct {
	ID        string
	ExpiresAt time.Time
	Factors   []string
}

// LocalLogin is the local floor: password verification against an
// envelope-encrypted Argon2id verifier, minting the session artifact the
// caller asked for — a CLI session, or the browser session #56's login page
// establishes.
//
// The shape is dictated by the enumeration rule. An unknown account traverses
// the same admission budget, the same per-account backoff bucket and a
// bounded dummy-verifier derivation, so neither the response nor the timing
// distinguishes it from a wrong password on a real account. Credential refusals
// answer domain.ErrUnauthenticated. A verified password on an enrolled account
// requesting a CLI artifact is refused with guidance; LocalLoginWithCode is the
// terminal path that presents the authenticator code.
func (s *Auth) LocalLogin(ctx context.Context, username, password string, artifact Artifact) (LoginResult, error) {
	return s.LocalLoginWithCode(ctx, username, password, artifact, "")
}

// LocalLoginWithCode is LocalLogin carrying an authenticator code for a CLI
// session (`hikyo login --local`, #1783). On an account with a confirmed TOTP
// factor a correct, unused code mints a session with password+totp assurance.
// A browser artifact keeps its login challenge and refuses a code.
func (s *Auth) LocalLoginWithCode(ctx context.Context, username, password string, artifact Artifact, totpCode string) (LoginResult, error) {
	// The caller states which artifact it wants; the server never infers it
	// from a header. An unrecognised value is a caller error, refused before
	// any credential work happens rather than silently downgraded to CLI — a
	// browser that got a CLI session would receive its token in the body,
	// which is exactly the disclosure the browser artifact exists to prevent.
	artifact = cmp.Or(artifact, ArtifactCLI)
	if !artifact.Valid() {
		return LoginResult{}, fmt.Errorf("%w: unknown session artifact %q", domain.ErrInvalid, artifact)
	}
	if totpCode != "" && artifact != ArtifactCLI {
		return LoginResult{}, invalidDetail("totp_code is accepted for the cli artifact only")
	}

	// Email login and its failure bucket use the same canonical identifier.
	username = canonicalIdentifier(username)

	// The per-account delay is evaluated BEFORE the semaphore, not after.
	// Sleeping while holding an expensive-work slot would let an attacker put
	// a handful of identifiers into backoff and then occupy every slot doing
	// no work at all, denying logins to everyone else — the throttle becoming
	// the outage. An account in backoff is refused outright with the same
	// uniform overload answer every other pre-auth path gives.
	identifier := identifierBucket(username)
	if s.Admission.AccountInBackoff(ctx, identifier) {
		return LoginResult{}, admission.ErrOverloaded
	}

	release, err := s.Admission.Enter(ctx, audit.FromContext(ctx).SourceIP)
	if err != nil {
		return LoginResult{}, err // admission.ErrOverloaded — uniform on every pre-auth path
	}
	defer release()

	var throttle attemptThrottle
	out, err := s.attemptLogin(ctx, username, password, artifact, totpCode, &throttle)
	switch {
	case err == nil:
		s.recordAttemptSuccess(identifier, throttle)
		return out, nil
	case errors.Is(err, domain.ErrUnauthenticated):
		if crossed := s.recordAttemptFailure(identifier, throttle); crossed {
			// Threshold crossing is its own audit event: a distributed
			// attempt should be visible, not merely slowed.
			s.recordThrottleCrossing(ctx, throttle.accountID)
		}
		return LoginResult{}, err
	default:
		// The refusal itself was not written. A budget reports its crossing only
		// once, so it is recorded here or never.
		if throttle.factorCrossed {
			detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			s.recordThrottleCrossing(detached, throttle.accountID)
		}
		return LoginResult{}, err
	}
}

// accountByIdentifier resolves the sign-in identifier an account uses: an email
// address when it contains "@", otherwise a username. Login and recovery share
// it so the two flows can never disagree on which accounts an identifier
// reaches. A malformed address is ErrNotFound, the same shape as an unknown one.
func accountByIdentifier(ctx context.Context, engine store.Engine, az interface {
	AccountByEmail(context.Context, string) (authz.Account, error)
	AccountByUsername(context.Context, string) (authz.Account, error)
}, identifier string) (authz.Account, error) {
	// PostgreSQL text cannot hold a NUL and its driver errors on one, so no
	// account can match: resolve it as unknown and answer the uniform 401 rather
	// than a 500. SQLite stores a NUL in text, so an existing username with one
	// still resolves there.
	if engine == store.EnginePostgres && strings.ContainsRune(identifier, 0) {
		return authz.Account{}, domain.ErrNotFound
	}
	if strings.Contains(identifier, "@") {
		address, err := domain.CanonicalEmail(identifier)
		if err != nil {
			return authz.Account{}, domain.ErrNotFound
		}
		return az.AccountByEmail(ctx, address)
	}
	return az.AccountByUsername(ctx, identifier)
}

// canonicalIdentifier folds an email identifier to its canonical form so login
// and recovery key their failure buckets on one spelling: domain case variants
// must not buy separate guesses against one verifier. A malformed address or a
// username is returned unchanged.
func canonicalIdentifier(identifier string) string {
	if strings.Contains(identifier, "@") {
		if canonical, err := domain.CanonicalEmail(identifier); err == nil {
			return canonical
		}
	}
	return identifier
}

// throttleKey frames a limiter bucket key as kind NUL payload. The kinds
// below contain no NUL, so the prefix up to the first NUL fixes the kind and
// distinct (kind, payload) pairs never collide: a presented identifier, however
// crafted, only ever lands in the "identifier" kind and cannot name an account
// or stand-in bucket (nor the bare account-ID keys other flows use, which have
// no framing).
func throttleKey(kind, payload string) string { return "\x00" + kind + "\x00" + payload }

// identifierBucket is the failure bucket of a presented sign-in identifier.
func identifierBucket(identifier string) string { return throttleKey("identifier", identifier) }

// attemptBucket is the second failure bucket every attempt checks and charges,
// beside the presented identifier's own. An identifier that resolved to an
// account shares that account's bucket, so alternating username and email buys
// no extra guesses. One that did not resolve gets a stand-in bucket of its
// own, so an unknown identifier costs the same limiter reads and writes as a
// real one (in HA mode each is a shared-store round trip) and the work does
// not reveal existence.
func attemptBucket(resolved bool, accountID, identifier string) string {
	if resolved {
		return throttleKey("account", accountID)
	}
	return throttleKey("unresolved", identifier)
}

// attemptThrottle is what an attempt learned about its second bucket (see
// attemptBucket). held means that bucket was already in backoff: the attempt
// then answers the uniform 401 without testing the proof, and must not renew
// the hold (an unauthenticated refusal that tested no guess would otherwise let
// anyone keep the account owner locked out).
type attemptThrottle struct {
	bucket string
	held   bool
	// accountID is the account the attempt resolved, "" when it did not. It is
	// the one subject every record of the attempt names, the crossing audit
	// included, so none of them re-resolves the identifier.
	accountID string
	// factorCrossed means that a wrong authenticator code in this attempt took the
	// account's factor budget over its threshold.
	factorCrossed bool
}

// recordAttemptFailure charges a refused attempt: the account (or stand-in)
// bucket first, so its backoff deadline never ends after the identifier's, then
// the presented identifier's own. A held attempt tested no guess, so it only
// touches the bucket: the same shared-store write as a tested failure, so its
// timing does not reveal the hold, but no renewal of it. The result reports
// whether the identifier's own bucket crossed the audit threshold, so for a wrong
// password the response work depends on this identifier's history alone and not on
// failures through another sign-in name of the same account. A wrong authenticator
// code, which needs the right password first, also reports the crossing of the
// account's factor budget.
func (s *Auth) recordAttemptFailure(identifier string, t attemptThrottle) bool {
	if t.held {
		s.Admission.RecordHeldFailure(t.bucket)
	} else {
		s.Admission.RecordFailure(t.bucket)
	}
	return s.Admission.RecordFailure(identifier) || t.factorCrossed
}

// recordAttemptSuccess resets exactly the two buckets the attempt used: the
// presented identifier's and the account's. Another identifier's own bucket for
// the same account is not cleared; it only ever delays its own spelling.
func (s *Auth) recordAttemptSuccess(identifier string, t attemptThrottle) {
	s.Admission.RecordSuccess(t.bucket)
	s.Admission.RecordSuccess(identifier)
}

// attemptLogin runs the three phases in the order their costs demand: read,
// verify, write.
//
// The Argon2id derivation deliberately happens BETWEEN two transactions
// rather than inside one. At the locked floor it costs 64 MiB and hundreds of
// milliseconds, and sqlite has a single write connection — so verifying
// inside a write transaction would hold a global write lock for the whole
// derivation, letting a handful of concurrent logins (the admission budget
// allows four) stall every other write on the instance. That is a denial of
// service reachable by anyone who can reach the login endpoint, which is
// everyone.
//
// Splitting it introduces one thing to be careful about: the credential can
// change between the read and the write. The write phase therefore re-reads
// the row and refuses if its version counter or the instance epoch moved,
// so a password changed mid-login cannot be used to mint a session.
func (s *Auth) attemptLogin(ctx context.Context, username, password string, artifact Artifact, totpCode string, throttle *attemptThrottle) (LoginResult, error) {
	// Phase 1 — read. A read transaction, so it does not queue behind the
	// single writer.
	var (
		account   authz.Account
		cred      authz.PasswordCredential
		epoch     int64
		resolved  bool
		haveCred  bool
		epochGood bool
	)
	err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		var err error
		if epoch, err = az.CredentialEpoch(ctx); err != nil {
			return err
		}
		account, err = accountByIdentifier(ctx, s.DB.Engine(), az, username)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		resolved = true
		cred, err = az.PasswordCredentialFor(ctx, account.ID)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		haveCred = true
		epochGood = cred.CredentialEpoch == epoch
		return nil
	})
	if err != nil {
		return LoginResult{}, err
	}
	// The second bucket spans every identifier of one account (see
	// attemptBucket). An identifier in account-wide backoff, resolved or not,
	// must answer like any unknown one: 401 after the same dummy work, never the
	// 429 the identifier's own bucket gives, which would reveal that this
	// identifier belongs to a throttled account. The real proof is never verified
	// while held. AccountDelay, not AccountInBackoff, so both subject types make
	// the same limiter read and neither attaches an admission-refusal note to a
	// credential refusal.
	throttle.bucket = attemptBucket(resolved, account.ID, username)
	throttle.held = s.Admission.AccountDelay(throttle.bucket) > 0
	if resolved {
		throttle.accountID = account.ID
	}

	// Phase 2 — verify, outside any transaction. Every non-verifying path
	// burns an equivalent derivation: returning early on an unknown account,
	// a missing credential, a superseded epoch or an unreadable verifier
	// would make each of them observably faster than a wrong password, which
	// is exactly the oracle this path exists to close.
	cause := ""
	configuredKDF := authz.KDFParams{
		MemoryKiB: s.KDF.MemoryKiB, Time: s.KDF.Time, Parallelism: s.KDF.Parallelism,
	}
	switch {
	case !resolved:
		crypto.BurnDummyVerification([]byte(password), s.KDF)
		cause = "unknown-subject"
	case throttle.held:
		crypto.BurnDummyVerification([]byte(password), s.KDF)
		cause = "account-backoff"
	case !haveCred:
		crypto.BurnDummyVerification([]byte(password), s.KDF)
		cause = "no-credential"
	case !epochGood:
		// A restored verifier is inert until the operator re-establishes it.
		crypto.BurnDummyVerification([]byte(password), s.KDF)
		cause = "epoch-superseded"
	case cred.KDF != configuredKDF:
		// A verifier with a different work factor cannot share a uniform public
		// login path with unknown accounts, and may exceed the memory reserved by
		// admission. Refuse it behind current-cost dummy work; recovery or
		// credential re-establishment writes a verifier at the active cost.
		crypto.BurnDummyVerification([]byte(password), s.KDF)
		cause = "kdf-superseded"
	default:
		plain, err := s.Keyring.ForInstance().OpenField(verifierAAD(account.ID), cred.Verifier)
		if err != nil {
			// A verifier we cannot open is not a verifier we may accept. It is
			// a real fault — wrong key, tampered row — and it is logged as
			// one, but it must NOT reach the caller as a 500 while a missing
			// account answers 401: that difference is an account-existence
			// oracle for anyone who can provoke it. Burn the work and refuse
			// uniformly.
			s.logFault(ctx, "opening a password verifier failed", err, account.ID)
			crypto.BurnDummyVerification([]byte(password), s.KDF)
			cause = "verifier-unreadable"
			break
		}
		ok := crypto.VerifyPassword([]byte(password), plain, crypto.PasswordParams(cred.KDF))
		crypto.Zero(plain)
		if !ok {
			cause = "bad-password"
		}
	}

	// The code is checked only once the password has verified, so it discloses
	// nothing to a caller without it. A wrong one counts against the account's
	// factor backoff, the same budget as the browser challenge.
	var factor authz.TOTPCredential
	var step int64
	if cause == "" && totpCode != "" {
		factor, step, err = s.checkCLILoginCode(ctx, account, totpCode, throttle)
		switch {
		case errors.Is(err, errTOTPSeedUnreadable):
			cause = "second-factor-unreadable"
		case errors.Is(err, domain.ErrUnauthenticated):
			cause = "bad-second-factor"
		case err != nil:
			return LoginResult{}, err
		}
	}

	// Phase 3 — write. The refusal travels out of the closure beside the
	// return value, because returning it would roll the transaction back —
	// and the transaction is what makes the failure event durable.
	committed, err := writeCommittedSessionAttempt(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer, attempt *sessionCompletionAttempt) error {
		now := s.now()
		if cause != "" {
			if ferr := s.failLogin(ctx, az, now, accountIDOf(resolved, account), resolved, artifact, cause); ferr != nil {
				return ferr // audit not durable: roll back and fail loud
			}
			attempt.refused = sessionRefusedUnauthenticated
			return nil
		}
		// Re-read under the write transaction: the credential must not have
		// moved while we were deriving.
		if err := az.LockTargetPrincipal(ctx, account.PrincipalID); err != nil {
			return err
		}
		current, err := az.PasswordCredentialFor(ctx, account.ID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				if ferr := s.failLogin(ctx, az, now, account.ID, true, artifact, "credential-removed"); ferr != nil {
					return ferr
				}
				attempt.refused = sessionRefusedUnauthenticated
				return nil
			}
			return err
		}
		liveEpoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		// The verifier too: a password removed and set again restarts its row
		// version.
		if current.RowVersion != cred.RowVersion || current.CredentialEpoch != liveEpoch || !bytes.Equal(current.Verifier, cred.Verifier) {
			if ferr := s.failLogin(ctx, az, now, account.ID, true, artifact, "credential-changed"); ferr != nil {
				return ferr
			}
			attempt.refused = sessionRefusedUnauthenticated
			return nil
		}
		// A standing local factor is required at sign-in for both artifacts.
		// Browser challenges remain browser-bound. A CLI sign-in presents an
		// authenticator code here, or completes the browser ceremonies through
		// the loopback or device handoff (the only path for a passkey).
		factors, err := enrolledFactors(ctx, az, account.ID)
		if err != nil {
			return err
		}
		if len(factors) > 0 {
			if artifact == ArtifactCLI {
				switch {
				case !slices.Contains(factors, "totp"):
					attempt.refused = sessionRefusedCLIPasskeyRequired
				case factor.ID == "":
					attempt.refused = sessionRefusedCLIFactorRequired
				default:
					// Single use, on the very row whose seed was verified.
					consumed, err := az.AdvanceTOTPStep(ctx, factor.ID, factor.RowVersion, step)
					if err != nil {
						return err
					}
					if !consumed {
						// Refused outside the closure, so the failure row commits.
						cause, refused := "second-factor-changed", sessionRefusedUnauthenticated
						if s.totpStepConsumed(ctx, az, account.ID, factor.ID, step) {
							cause, refused = "second-factor-replayed", sessionRefusedCodeReplayed
						}
						attempt.refused = refused
						return s.failLogin(ctx, az, now, account.ID, true, artifact, cause)
					}
					attempt.result, err = s.mintSession(ctx, az, account, artifact, []string{"password", "totp"}, "", now)
					return err
				}
				return s.failLogin(ctx, az, now, account.ID, true, artifact, "second-factor-required")
			}
			issued, err := s.issueLoginChallenge(ctx, az, account, factors, now)
			if err != nil {
				return err
			}
			attempt.result = LoginResult{Challenge: issued}
			return nil
		}
		attempt.result, err = s.mintSession(ctx, az, account, artifact, []string{"password"}, "", now)
		return err
	})
	if err != nil {
		return LoginResult{}, err
	}
	if refused := committed.refusal(); refused != nil {
		return LoginResult{}, refused
	}
	if factor.ID != "" {
		s.Admission.RecordSuccess(account.ID)
	}
	return committed.result, nil
}

// checkCLILoginCode verifies an authenticator code against the account's
// confirmed factor at the live epoch. With no such factor it returns a zero
// credential and no error: the write phase decides what the account needs.
func (s *Auth) checkCLILoginCode(ctx context.Context, account authz.Account, code string, throttle *attemptThrottle) (authz.TOTPCredential, int64, error) {
	var factor authz.TOTPCredential
	err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		confirmed, err := az.ConfirmedTOTP(ctx, account.ID)
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		if confirmed.CredentialEpoch == epoch {
			factor = confirmed
		}
		return nil
	})
	if err != nil || factor.ID == "" {
		return authz.TOTPCredential{}, 0, err
	}
	if s.Admission.AccountInBackoff(ctx, account.ID) {
		return authz.TOTPCredential{}, 0, admission.ErrOverloaded
	}
	step, err := s.matchTOTP(ctx, account, factor.ID, factor.Seed, code)
	if errors.Is(err, errWrongTOTP) {
		// The refused sign-in records its own crossing: one attempt, one event.
		throttle.factorCrossed = s.Admission.RecordFailure(account.ID)
	}
	if err != nil {
		return authz.TOTPCredential{}, 0, err
	}
	return factor, step, nil
}

// logFault records a server-side fault. Nothing about it reaches the caller.
func (s *Auth) logFault(ctx context.Context, what string, err error, accountID string) {
	if s.Log == nil {
		return
	}
	s.Log.ErrorContext(ctx, what, "err", err, "account_id", accountID)
}

func accountIDOf(resolved bool, a authz.Account) string {
	if resolved {
		return a.ID
	}
	return ""
}

// secondFactorRequired reports the instance's second-factor policy: true means
// HIKYO_SECOND_FACTOR is `required`, so an unenrolled password login is gated
// into enrolment (#760).
func (s *Auth) secondFactorRequired() bool { return s.SecondFactorRequired }

// mintSession creates a local-password session artifact and its two audit
// events, carrying the factor set the caller proved. LocalLogin mints
// `[password]`, or `[password, totp]` when a CLI sign-in presented its code; a
// login-challenge finish mints `[password, totp]` or `[password, webauthn]`. The
// assurance method is always local-password: the factors, not the method, record
// what was presented. The assurance label follows the factor count, truthfully,
// because the chokepoint later acts on it.
func (s *Auth) mintSession(ctx context.Context, az *authz.TxAuthorizer, account authz.Account, artifact Artifact, factors []string, ceremonyID string, now time.Time) (LoginResult, error) {
	csrf := sessionWithoutCSRF
	if artifact == ArtifactBrowser {
		csrf = sessionWithCSRF
	}
	result, err := s.completeSession(ctx, az, CreateSession{
		account: account, artifact: artifact,
		assurance: Assurance{Method: MethodLocalPassword, Factors: factors, AuthenticatedAt: now, CeremonyID: ceremonyID},
		csrf:      csrf,
	}, now)
	if err != nil {
		return LoginResult{}, err
	}

	assurance := assuranceLabelFor(factors)
	for _, ev := range []struct {
		typ     audit.EventType
		payload audit.Payload
	}{
		{audit.EventAuthLogin, audit.Payload{
			"method": MethodLocalPassword, "artifact": artifact.String(),
			"subject_resolved": true, "account_id": account.ID, "assurance": assurance,
		}},
		{audit.EventAuthSessionCreated, audit.Payload{
			"session_id": result.SessionID, "artifact": artifact.String(),
			"method": MethodLocalPassword, "assurance": assurance,
		}},
	} {
		e, err := newAuditEvent(ctx, ev.typ, account.PrincipalID,
			audit.Object{Type: "session", ID: result.SessionID}, audit.OutcomeSuccess, "", ev.payload)
		if err != nil {
			return LoginResult{}, err
		}
		if err := az.RecordAuthEvent(ctx, e); err != nil {
			return LoginResult{}, err
		}
	}

	return result, nil
}

// assuranceLabelFor names the assurance tier a factor set carries for the audit
// trail: more than one factor class is multi-factor, one is single-factor.
func assuranceLabelFor(factors []string) string {
	if len(factors) > 1 {
		return "multi-factor"
	}
	return "single-factor"
}

// failLogin stages the failure event in the caller's transaction. It returns
// ONLY the audit-write error: nil means the event is staged and the caller
// may commit it and then refuse; a non-nil return means the record could not
// be written, and the caller MUST propagate it loudly rather than commit an
// eventless refusal. A denial without its durable record is exactly what
// fail-closed forbids. The cause is recorded by CLASS, never returned to the
// caller — the trail is audit-read gated and may hold the truth, the response
// may not.
func (s *Auth) failLogin(ctx context.Context, az *authz.TxAuthorizer, now time.Time, accountID string, resolved bool, artifact Artifact, cause string) error {
	payload := audit.Payload{
		"method": MethodLocalPassword, "artifact": artifact.String(),
		"subject_resolved": resolved, "cause": cause,
	}
	if accountID != "" {
		payload["account_id"] = accountID
	}
	e, err := newAuditEvent(ctx, audit.EventAuthLogin, "",
		audit.Object{Type: "account", ID: accountID}, audit.OutcomeFailure, "", payload)
	if err != nil {
		return err
	}
	e.OccurredAt = now
	return az.RecordAuthEvent(ctx, e)
}

func (s *Auth) recordThrottleCrossing(ctx context.Context, accountID string) {
	// Best-effort for the CALLER — the login is already refused, and failing
	// their request because a secondary observability event could not be
	// written would turn a throttle into an outage — but never silent. A
	// swallowed error here means a threshold crossing nobody sees, which is
	// the opposite of what the event is for.
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		payload := audit.Payload{"scope": "account", "subject_resolved": accountID != ""}
		if accountID != "" {
			payload["account_id"] = accountID
		}
		e, err := newAuditEvent(ctx, audit.EventAuthThrottleCrossed, "",
			audit.Object{Type: "account", ID: accountID}, audit.OutcomeFailure, "", payload)
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		s.logFault(ctx, "recording a throttle threshold crossing failed", err, "")
	}
}

// EstablishCredential consumes a credential-establishment authority and sets
// exactly one initial credential, atomically, and nothing more: no session is
// created, no assurance is carried, no reauthentication window opens. The
// holder authenticates afterwards with the credential they just set.
//
// Every refusal — unknown, expired, consumed, wrong epoch — answers
// domain.ErrUnauthenticated, so presentation reveals nothing about which
// authorities exist. A weak password is the one loud refusal: it is the
// caller's own input, evaluated before anything is looked up.
func (s *Auth) EstablishCredential(ctx context.Context, authority, password string) error {
	// Policy first: it is the caller's own input, costs nothing, and refusing
	// here keeps a hopeless password from consuming an admission slot.
	if err := CheckPassword(password); err != nil {
		return err
	}
	release, err := s.Admission.Enter(ctx, audit.FromContext(ctx).SourceIP)
	if err != nil {
		return err
	}
	defer release()

	if err := crypto.ParseArtifact(authority, crypto.ArtifactBootstrap); err != nil {
		// Refused locally, before any database work — but still recorded,
		// because a stream of malformed presentations is a signal.
		return s.refuseAuthority(ctx, "malformed")
	}

	// Phase 1 — resolve and snapshot, in a READ transaction. Deriving inside
	// a write transaction would hold sqlite's single writer for the length of
	// an Argon2id derivation, which is the same denial of service the login
	// path was carrying until a reviewer found it.
	var (
		auth     authz.CredentialAuthority
		existing authz.PasswordCredential
		haveCred bool
		epoch    int64
		cause    string
	)
	verifier := crypto.ArtifactVerifier(authority)
	err = tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		var rerr error
		if epoch, rerr = az.CredentialEpoch(ctx); rerr != nil {
			return rerr
		}
		auth, rerr = az.AuthorityByValue(ctx, verifier)
		switch {
		case errors.Is(rerr, domain.ErrNotFound):
			cause = "unknown"
			return nil
		case rerr != nil:
			return rerr
		}
		now := s.now()
		switch {
		case auth.Consumed:
			cause = "consumed"
		case !now.Before(auth.ExpiresAt):
			cause = "expired"
		case auth.CredentialEpoch != epoch:
			cause = "epoch-superseded"
		}
		if cause != "" {
			return nil
		}
		existing, rerr = az.PasswordCredentialFor(ctx, auth.AccountID)
		switch {
		case errors.Is(rerr, domain.ErrNotFound):
			return nil
		case rerr != nil:
			return rerr
		}
		haveCred = true
		return nil
	})
	if err != nil {
		return err
	}
	if cause != "" {
		return s.refuseAuthority(ctx, cause)
	}

	// Phase 2 — derive, outside any transaction. The version counter was
	// snapshotted BEFORE this, so the compare-and-swap below covers the whole
	// derivation window rather than just the instant after it.
	sealed, params, dekVersion, err := s.sealVerifier(auth.AccountID, password)
	if err != nil {
		return err
	}

	// Phase 3 — claim and write, in a short write transaction.
	var refused error
	err = tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		refused = nil
		now := s.now()
		// Re-validate everything the read phase decided on: it may have
		// changed while we derived, and the atomic claim below is the only
		// thing that makes single-use true under concurrency.
		live, err := az.AuthorityByValue(ctx, verifier)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				if aerr := s.refuseAuthorityIn(ctx, az, "unknown"); aerr != nil {
					return aerr
				}
				refused = domain.ErrUnauthenticated
				return nil
			}
			return err
		}
		liveEpoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		switch {
		case live.Consumed:
			if aerr := s.refuseAuthorityIn(ctx, az, "consumed"); aerr != nil {
				return aerr
			}
			refused = domain.ErrUnauthenticated
			return nil
		case !now.Before(live.ExpiresAt):
			if aerr := s.refuseAuthorityIn(ctx, az, "expired"); aerr != nil {
				return aerr
			}
			refused = domain.ErrUnauthenticated
			return nil
		case live.CredentialEpoch != liveEpoch || liveEpoch != epoch:
			if aerr := s.refuseAuthorityIn(ctx, az, "epoch-superseded"); aerr != nil {
				return aerr
			}
			refused = domain.ErrUnauthenticated
			return nil
		}

		// A network reset never reaches an account with a linked identity,
		// checked again here in case one was linked after the mint. The
		// uniform refusal does not say why; break-glass still works.
		if live.IssuedBy == "credential-reset" {
			linked, err := az.ExternalIdentitiesForAccount(ctx, live.AccountID)
			if err != nil {
				return err
			}
			if len(linked) > 0 {
				if aerr := s.refuseAuthorityIn(ctx, az, "linked-identity"); aerr != nil {
					return aerr
				}
				refused = domain.ErrUnauthenticated
				return nil
			}
		}

		// Recovery lookup: a contained account must stay establishable, and still
		// cannot sign in afterwards. Containing consumes every outstanding
		// authority, so an unconsumed one minted before contained_at can only come
		// from a defect elsewhere; refuse it like any superseded authority.
		account, err := az.RecoveryAccountByID(ctx, live.AccountID)
		if err != nil {
			return err
		}
		// The principal-row lock serializes this establishment with containment and
		// release, which take it too: the two containment reads below see one state.
		if err := az.LockTargetPrincipal(ctx, account.PrincipalID); err != nil {
			return err
		}
		containedAt, contained, err := az.PrincipalContainedAt(ctx, account.PrincipalID)
		if err != nil {
			return err
		}
		if contained && live.CreatedAt.Before(containedAt) {
			if aerr := s.refuseAuthorityIn(ctx, az, "epoch-superseded"); aerr != nil {
				return aerr
			}
			refused = domain.ErrUnauthenticated
			return nil
		}

		// The NULL guard is the atomic claim: two concurrent presentations
		// cannot both establish a credential, and the loser fails closed.
		// The establishment stamps the incident holding the principal, read in this
		// transaction, so release compares incident ids and no node's clock.
		var heldBy string
		if contained {
			if heldBy, err = az.PrincipalContainedIncident(ctx, account.PrincipalID); err != nil {
				return err
			}
		}
		claimed, err := az.ConsumeAuthority(ctx, live.ID, now, heldBy)
		if err != nil {
			return err
		}
		if !claimed {
			if aerr := s.refuseAuthorityIn(ctx, az, "consumed"); aerr != nil {
				return aerr
			}
			refused = domain.ErrUnauthenticated
			return nil
		}

		cred := authz.PasswordCredential{
			AccountID: live.AccountID, Verifier: sealed, KDF: params,
			DEKVersion: dekVersion, CredentialEpoch: liveEpoch,
			RowVersion: existing.RowVersion,
		}
		// Writer fence (invariant 7): the verifier was sealed under the instance
		// DEK version snapshotted before the argon2 derivation; refuse if a
		// rotate-dek --instance retired it in that window rather than strand an
		// unreadable credential. The bare INSERT below has no row_version CAS to
		// catch this, so the fence is the only guard on the first-credential path.
		if err := az.AssertActiveInstanceDEKVersion(ctx, dekVersion); err != nil {
			return err
		}
		if !haveCred {
			if err := az.WritePasswordCredential(ctx, cred, now); err != nil {
				return err
			}
		} else {
			swapped, err := az.ReplacePasswordCredential(ctx, cred, now)
			if err != nil {
				return err
			}
			if !swapped {
				// The row moved while we derived. Loud rather than
				// retried-into-silence: writing anyway would clobber whatever
				// won, and the authority is already consumed, so the caller
				// needs to know this attempt did not establish anything.
				return ErrCredentialRace
			}
		}

		// Establishing a credential invalidates every session of the
		// principal: an account-security mutation deletes sessions in the
		// same transaction as the credential change.
		if err := az.AdvanceGeneration(ctx, account.PrincipalID); err != nil {
			return err
		}
		if err := az.RevokeAllSessionsFor(ctx, account.PrincipalID); err != nil {
			return err
		}
		// A password established on a factorless account deletes its personal
		// values, including one that qualified through its identity provider.
		if err := purgePersonalIfUnqualified(ctx, az, account, now); err != nil {
			return err
		}

		e, err := newAuditEvent(ctx, audit.EventAuthCredentialEstablished, account.PrincipalID,
			audit.Object{Type: "account", ID: live.AccountID}, audit.OutcomeSuccess, "",
			audit.Payload{
				"authority_id": live.ID, "account_id": live.AccountID,
				"credential": MethodLocalPassword, "established_credential_kind": "password",
			})
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		return err
	}
	return refused
}

// sealVerifier derives and envelope-encrypts a verifier. It touches no
// transaction, which is the point: it is the expensive half.
//
// fence:delegated — returns the sealed bytes and the instance DEK version to a
// caller that fences on that version (az.AssertActiveInstanceDEKVersion) in the
// write transaction, before the credential row is written.
func (s *Auth) sealVerifier(accountID, password string) ([]byte, authz.KDFParams, int64, error) {
	salt, err := crypto.NewSalt()
	if err != nil {
		return nil, authz.KDFParams{}, 0, err
	}
	plain, err := crypto.DeriveVerifier([]byte(password), salt, s.KDF)
	if err != nil {
		return nil, authz.KDFParams{}, 0, err
	}
	defer crypto.Zero(plain)
	sealer := s.Keyring.ForInstance()
	sealed, err := sealer.SealField(verifierAAD(accountID), plain)
	if err != nil {
		return nil, authz.KDFParams{}, 0, err
	}
	return sealed,
		authz.KDFParams{MemoryKiB: s.KDF.MemoryKiB, Time: s.KDF.Time, Parallelism: s.KDF.Parallelism},
		int64(sealer.Version()), nil
}

func (s *Auth) refuseAuthority(ctx context.Context, cause string) error {
	// The event is staged inside the transaction and its write error is the
	// closure's return value: a failed insert rolls back and surfaces loudly
	// rather than committing an eventless 401. Only once the write succeeded
	// do we answer the uniform refusal.
	if err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		return s.refuseAuthorityIn(ctx, az, cause)
	}); err != nil {
		return err
	}
	return domain.ErrUnauthenticated
}

// refuseAuthorityIn stages the refusal event in the caller's transaction and
// returns ONLY the audit-write error, on the same fail-closed contract as
// failLogin: nil means the event is staged and the caller may refuse, a
// non-nil return means the record could not be written and must be
// propagated loudly rather than committed as an eventless 401.
func (s *Auth) refuseAuthorityIn(ctx context.Context, az *authz.TxAuthorizer, cause string) error {
	e, err := newAuditEvent(ctx, audit.EventAuthAuthorityRefused, "",
		audit.Object{Type: "credential_authority"}, audit.OutcomeFailure, "",
		audit.Payload{"cause": cause})
	if err != nil {
		return err
	}
	return az.RecordAuthEvent(ctx, e)
}

// Identity resolves a presented session artifact. It is the read half of
// every authenticated request, and it runs in the request's own transaction
// at the chokepoint — never in a middleware, never cached.
func (s *Auth) Identity(ctx context.Context, presented string) (Identity, error) {
	var out Identity
	err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		out = identityOf(id)
		if account, accountErr := az.AccountByPrincipal(ctx, id.Principal); accountErr == nil {
			out.DisplayName = account.DisplayName
		} else if !errors.Is(accountErr, domain.ErrNotFound) {
			return accountErr
		}
		if id.ProviderID != "" && strings.HasPrefix(id.Assurance.Method, "oidc:") {
			provider, err := az.ProviderForCallback(ctx, id.ProviderID)
			if err != nil {
				return err
			}
			out.Assurance.Provider = provider.Slug
		}
		if id.OAuth2ProviderID != "" && strings.HasPrefix(id.Assurance.Method, "oauth2:") {
			provider, err := az.OAuth2ProviderForCallback(ctx, id.OAuth2ProviderID)
			if err != nil {
				return err
			}
			out.Assurance.Provider = provider.Slug
		}

		// A disclosure-safe grant check (no operation is recorded), so the SPA
		// can gate the operator-only chrome polls instead of discovering the
		// answer from their refusals.
		//
		// One check speaks for both gated reads BECAUSE OpRetentionHealthRead and
		// OpUpdateStatusRead share one formula today (CapInstanceConfig at
		// instance scope; see authz/registry.go). If that ever diverges — a
		// different capability or an assurance floor on one of them — this single
		// flag would mis-gate the other, and the honest fix is a second
		// capability, not a wider reading of this one.
		//
		// A failed read fails whoami rather than rendering the hint false: a
		// false hint is indistinguishable from a real "not an operator", and on
		// PostgreSQL a failed statement aborts this transaction anyway, so
		// swallowing it here would only move the failure to commit.
		if out.InstanceAuthorityWithheld, err = az.InstanceAuthorityWithheld(ctx, id); err != nil {
			return err
		}
		if out.InstanceAuthorityWithheld == authz.WithheldStepUp {
			if out.InstanceStepUpPasskey, err = holdsStepUpPasskey(ctx, az, id.Principal); err != nil {
				return err
			}
		}
		operator, err := az.HoldsInstanceCapability(ctx, id, authz.OpRetentionHealthRead)
		if err != nil {
			return err
		}
		out.InstanceOperator = operator
		auditReader, err := az.HoldsInstanceCapability(ctx, id, authz.OpAuditInstanceQuery)
		if err != nil {
			return err
		}
		out.InstanceAuditRead = auditReader
		directoryReader, err := az.HoldsInstanceCapability(ctx, id, authz.OpRemoteList)
		if err != nil {
			return err
		}
		out.InstanceDirectory = directoryReader
		// The caller's own grant rows, read without an operation or an audit
		// record, the same footing as the check above: the grant dialog gates
		// its report-delivery-status offer on this rather than probing the org
		// membership listing, which is an audited read and, for a project-scope
		// administrator, an audited denial. Same failure rule as above.
		rows, err := az.CallerGrantRows(ctx, id)
		if err != nil {
			return err
		}
		out.DeliveryReportGrant = unheldGrantReach(rows)
		return nil
	})
	return out, err
}

// ErrCSRFMismatch is a LIVE browser session that did not present its own
// synchronizer token. It is deliberately distinct from
// domain.ErrUnauthenticated: the transport treats a session that resolves to
// nothing as "no cookie leg" and lets the request through to be judged on its
// own merits, and treats this as the refusal the CSRF gate exists for. On the
// wire both are the same uniform 401.
var ErrCSRFMismatch = errors.New("service: the presented synchronizer token is not this session's")

// VerifyBrowserCSRF checks a presented synchronizer token against the session
// row's verifier.
//
// It is a transport duty, not an authorization one — #54 A10 fixes the CSRF
// REQUIREMENT in transport, and the check belongs with it — but the verifier
// lives on the session row, so the read happens here.
//
// Two outcomes, and the difference is load-bearing:
//
//   - domain.ErrUnauthenticated — the presented cookie resolves to no live
//     session. There is nothing to protect: a dead artifact authorizes
//     nothing, and refusing here would make a browser holding an expired
//     cookie unable to log in again, since a login POST carries that cookie.
//   - ErrCSRFMismatch — the session is live and the token is not its own.
//     This is the refusal the gate exists for.
//
// A CLI session reaching here is a mismatch, not a pass: it can only happen if
// a `cli` token was planted in the browser cookie, and a session with no CSRF
// verifier can satisfy no CSRF contract.
func (s *Auth) VerifyBrowserCSRF(ctx context.Context, presented, csrfToken string) error {
	return tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		if csrfToken == "" || len(id.CSRFVerifier) == 0 ||
			subtle.ConstantTimeCompare(id.CSRFVerifier, crypto.ArtifactVerifier(csrfToken)) != 1 {
			return ErrCSRFMismatch
		}
		return nil
	})
}

// Logout revokes the presented session. A session that no longer resolves
// answers the uniform unauthenticated refusal: there is nothing to revoke and
// nothing to report.
func (s *Auth) Logout(ctx context.Context, presented string) error {
	return tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		id, err := az.Authenticate(ctx, presented, s.now())
		if err != nil {
			return err
		}
		if err := az.RevokeSession(ctx, id.SessionID); err != nil {
			return err
		}
		e, err := newAuditEvent(ctx, audit.EventAuthLogout, id.Principal,
			audit.Object{Type: "session", ID: id.SessionID}, audit.OutcomeSuccess, "",
			audit.Payload{"session_id": id.SessionID, "artifact": id.Artifact})
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, e)
	})
}

// SlideIdleClock advances a live session's idle expiry, at most once per
// SlideGranularity. The transport calls it after a successful response, so
// the write never sits between authorization and the answer.
//
// The decision reuses the request's own authentication read, and a write is
// opened only when one is actually needed. That ordering matters more than it
// looks: a fabricated bearer has no resolved CallerActivity, so it cannot
// contend for sqlite's single write connection by supplying header noise.
//
// It is a no-op — not an error — when the session has since died: the request
// it belonged to already succeeded, and failing here would report a problem
// that no longer has a subject.
func (s *Auth) SlideIdleClock(ctx context.Context, presented string, activity CallerActivity) error {
	now := s.now()
	// The request's own resolution already loaded both values. A fabricated
	// bearer has no CallerActivity and never reaches this method. Provisioning
	// and instance-connection credentials own separate touch paths and are not
	// slideable here.
	credentialID, address, machine := activity.resolved.MachineUse()
	if machine {
		now = activity.resolved.UsedAt()
	}
	granularity := SlideGranularity
	if activity.resolved.NewAddress() {
		granularity = NewAddressGranularity
	}
	if !activity.resolved.Slideable() || now.Sub(activity.resolved.LastSeenAt()) < granularity {
		return nil
	}
	// A MACHINE credential has no clock to slide: its lifetime is fixed at mint
	// and no activity extends it (#61). What it has is a last-used stamp and the
	// address it was used from, which are observability and never an
	// authorization input. It rides the same post-response path for the same
	// reason the session touch does: a write between authorization and the
	// answer is a write the caller waits for.
	if machine {
		return tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
			return az.TouchMachineCredential(ctx, credentialID, now, now.Add(-granularity), address)
		})
	}
	return tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		// Re-authenticate inside the write transaction: the session may have
		// been revoked between the two, and sliding a dead session's clock
		// would resurrect nothing but would write to a row logout deleted.
		id, err := az.AuthenticateCaller(ctx, presented, now)
		if errors.Is(err, domain.ErrUnauthenticated) {
			return nil
		}
		if err != nil {
			return err
		}
		// Another instance may have touched the same row after this request's
		// authentication read. The request-local hint avoids the common second
		// read transaction; the fresh row in this authoritative write transaction
		// still enforces the cross-instance granularity bound.
		if now.Sub(id.LastSeenAt) < SlideGranularity {
			return nil
		}
		if id.SessionID != "" {
			return az.SlideSession(ctx, id.SessionID, now, now.Add(Artifact(id.Artifact).idle()))
		}
		return nil
	})
}
