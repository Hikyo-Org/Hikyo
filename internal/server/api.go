package server

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/deliverytarget"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/scimproto"
	"github.com/Hikyo-Org/hikyo/internal/securitystatus"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/updater"
	"github.com/Hikyo-Org/hikyo/internal/webui"
)

// The API transport. It owns exactly three things — moving bytes, attaching
// wire metadata, and rendering refusals uniformly — and no policy whatsoever.
// Authentication is resolved at the chokepoint inside the request's own
// transaction, so there is deliberately no "authenticated principal" value
// living in a context between middleware and handler.

// AuthService is the human-authentication surface this transport needs.
type AuthService interface {
	StartCLILogin(ctx context.Context, transport, state, challenge, redirect string) (service.CLILoginStart, error)
	CLILoginTransaction(ctx context.Context, actor service.Actor, reference string) (service.CLILoginTransaction, error)
	ApproveCLILogin(ctx context.Context, actor service.Actor, reference string) (service.CLIReauthApproval, error)
	RedeemCLILogin(ctx context.Context, code, verifier, redirect string) (service.LoginResult, error)
	PollCLIDevice(ctx context.Context, code string) (service.CLIDeviceAttempt, error)

	OAuth2Start(ctx context.Context, slug, purpose, intent, signupOrg, environmentID, presented, proof string, browser bool) (service.OIDCStartResult, error)
	OAuth2Callback(ctx context.Context, slug, code, state, iss, idpError, bindingCookie, presented string) (service.OIDCCallbackResult, error)
	Signup(ctx context.Context, email string, org domain.OrgID) error
	VerifySignup(ctx context.Context, in service.SignupVerification) error
	MyProfile(ctx context.Context, presented string) (service.AccountProfile, error)
	UpdateMyProfile(ctx context.Context, presented string, profile service.ProfileUpdate, proof string) (service.AccountProfile, error)
	LocalLoginWithCode(ctx context.Context, username, password string, artifact service.Artifact, totpCode string) (service.LoginResult, error)
	LoginChallengeTOTP(ctx context.Context, challengeID, code string) (service.LoginResult, error)
	LoginChallengeWebauthnStart(ctx context.Context, challengeID string) ([]byte, error)
	LoginChallengeWebauthnFinish(ctx context.Context, challengeID string, responseJSON []byte) (service.LoginResult, error)
	EstablishCredential(ctx context.Context, authority, password string) error
	SetPassword(ctx context.Context, presented, password, proof string) (service.LoginResult, error)
	Identity(ctx context.Context, presented string) (service.Identity, error)
	Logout(ctx context.Context, presented string) error
	VerifyBrowserCSRF(ctx context.Context, presented, csrfToken string) error
	SlideIdleClock(ctx context.Context, presented string, activity service.CallerActivity) error
	EnrolTOTPStart(ctx context.Context, presented, password string) (string, error)
	EnrolTOTPConfirm(ctx context.Context, presented, code string) (service.LoginResult, error)
	StepUpTOTP(ctx context.Context, presented, code string) (service.LoginResult, error)
	RemoveTOTP(ctx context.Context, presented, password string) (service.LoginResult, error)
	TOTPStatus(ctx context.Context, presented string) (service.TOTPStatusResult, error)
	GenerateRecoveryCodes(ctx context.Context, presented, proof string) ([]string, service.LoginResult, error)
	ConsumeRecoveryCode(ctx context.Context, username, code string) (service.RecoveryResult, error)
	AuthMethods(ctx context.Context) ([]service.AuthMethodProvider, bool, error)
	OIDCStart(ctx context.Context, slug, purpose, intent, signupOrg, environmentID, presented, proof string, browser bool) (service.OIDCStartResult, error)
	OIDCCallback(ctx context.Context, slug, code, state, iss, idpError, bindingCookie, presented string) (service.OIDCCallbackResult, error)
	OIDCLifecycle(ctx context.Context, slug string, header http.Header, body []byte) error
	ListIdentities(ctx context.Context, presented string) ([]authnIdentity, error)
	UnlinkIdentity(ctx context.Context, presented, identityID, proof string) (service.LoginResult, error)
	EnrolPasskeyStart(ctx context.Context, presented, password, code string) ([]byte, error)
	EnrolPasskeyFinish(ctx context.Context, presented string, responseJSON []byte) (service.LoginResult, error)
	PasskeyLoginStart(ctx context.Context) ([]byte, error)
	PasskeyLoginFinish(ctx context.Context, responseJSON []byte) (service.LoginResult, error)
	StepUpPasskeyStart(ctx context.Context, presented string) ([]byte, error)
	StepUpPasskeyFinish(ctx context.Context, presented string, responseJSON []byte) (service.LoginResult, error)
	ReauthPasskeyStart(ctx context.Context, presented string, intent service.ReauthIntent) ([]byte, error)
	ReauthPasskeyFinish(ctx context.Context, presented string, responseJSON []byte) (service.ReauthResult, error)
	ReauthTOTP(ctx context.Context, presented string, intent service.ReauthIntent, code string) (service.ReauthResult, error)
	ReauthAdapterTOTP(ctx context.Context, presented string, intent service.ReauthIntent, code string) ([]service.ReauthResult, error)
	StartCLIReauth(ctx context.Context, presented string, intent service.ReauthIntent, pkceChallenge, redirectURI string) (service.CLIReauthStart, error)
	CLIReauthTransaction(ctx context.Context, actor service.Actor, state string) (service.CLIReauthTransaction, error)
	ApproveCLIReauth(ctx context.Context, actor service.Actor, state string) (service.CLIReauthApproval, error)
	RedeemCLIReauth(ctx context.Context, code, pkceVerifier string) (service.CLIReauthRedeemed, error)
	RemovePasskey(ctx context.Context, presented, credentialID, password, code string) (service.LoginResult, error)
	ListPasskeys(ctx context.Context, presented string) ([]service.PasskeyView, error)
	ResetCredential(ctx context.Context, actor service.Actor, targetPrincipal, delivery string) (service.ResetResult, error)
}

type SAMLAuthService interface {
	SAMLStart(ctx context.Context, slug, purpose, environmentID, presented, proof string) (service.SAMLStartResult, error)
	SAMLACS(ctx context.Context, slug, encodedResponse, relayState, initiatorCookie string) (service.LoginResult, error)
	SAMLMetadata(ctx context.Context, slug string) ([]byte, error)
}

// authnIdentity is the transport's view of a linked identity (the service
// returns authz.ExternalIdentity; this alias keeps internal/server off the
// authz import, which the boundary test forbids).
type authnIdentity = service.ExternalIdentityView

// ProviderService is the OIDC provider administration surface.
type ProviderService interface {
	Put(ctx context.Context, actor service.Actor, slug string, in service.ProviderInput) (service.ProviderView, error)
	Get(ctx context.Context, actor service.Actor, slug string) (service.ProviderView, error)
	List(ctx context.Context, actor service.Actor) ([]service.ProviderView, error)
	Delete(ctx context.Context, actor service.Actor, slug string) error
}

type OAuth2ProviderService interface {
	Put(ctx context.Context, actor service.Actor, slug string, in service.OAuth2ProviderInput) (service.OAuth2ProviderView, error)
	Get(ctx context.Context, actor service.Actor, slug string) (service.OAuth2ProviderView, error)
	List(ctx context.Context, actor service.Actor) ([]service.OAuth2ProviderView, error)
	Delete(ctx context.Context, actor service.Actor, slug string) error
}

// SAMLProviderService is the instance-scoped SAML provider administration
// surface, including the metadata diff-and-confirm ceremony.
type SAMLProviderService interface {
	Put(ctx context.Context, actor service.Actor, slug string, in service.SAMLProviderInput) (service.SAMLProviderMutationResult, error)
	Patch(ctx context.Context, actor service.Actor, slug string, in service.SAMLProviderPatch) (service.SAMLProviderView, error)
	Get(ctx context.Context, actor service.Actor, slug string) (service.SAMLProviderView, error)
	List(ctx context.Context, actor service.Actor) ([]service.SAMLProviderView, error)
	Delete(ctx context.Context, actor service.Actor, slug string) error
	RefreshMetadata(ctx context.Context, actor service.Actor, slug string, in service.SAMLMetadataRefreshInput) (service.SAMLProviderMutationResult, error)
	ListSPKeys(ctx context.Context, actor service.Actor) ([]service.SAMLSPKeyView, error)
	RotateSPKey(ctx context.Context, actor service.Actor) (service.SAMLSPKeyView, error)
	RetireSPKey(ctx context.Context, actor service.Actor, fingerprint string) error
	CompromiseRetireSPKey(ctx context.Context, actor service.Actor, fingerprint string) (service.SAMLSPKeyView, error)
}

// OrgService is the domain surface this slice exposes.
//
// Every method takes a service.Actor, never a principal id: the transport
// hands over the RAW artifact and the service resolves it inside the
// transaction that authorizes the operation. Resolving here and passing an id
// would put the decision about who the caller is on one side of a transaction
// boundary and the authorization that trusts it on the other — a session
// revoked in between would still authorize the operation. That is the
// cross-request cache the permission model forbids, wearing an argument's
// clothes.
type OrgService interface {
	Create(ctx context.Context, actor service.Actor, name string, active bool, metadata jsontext.Value) (org service.Org, err error)
	Get(ctx context.Context, actor service.Actor, org domain.OrgID) (service.Org, error)
	List(ctx context.Context, actor service.Actor) ([]service.Org, error)
	ListMine(ctx context.Context, actor service.Actor) ([]service.MyOrg, error)
	Rename(ctx context.Context, actor service.Actor, org domain.OrgID, name string) (service.Org, error)
	SetIdentity(ctx context.Context, actor service.Actor, org domain.OrgID, hue *int, mark *string) (service.Org, error)
	SetIdentityImage(ctx context.Context, actor service.Actor, org domain.OrgID, contentType string, body []byte) (service.Org, error)
	ClearIdentityImage(ctx context.Context, actor service.Actor, org domain.OrgID) (service.Org, error)
	IdentityImage(ctx context.Context, actor service.Actor, org domain.OrgID) (service.ChromeImage, error)
	Delete(ctx context.Context, actor service.Actor, org domain.OrgID) error
}

// DefinitionsService is the project definitions Git-flow surface. Bundle
// inputs remain raw bytes through transport so the strict parser can detect
// duplicate members and enforce its own byte bound without a lossy re-encode.
type DefinitionsService interface {
	Export(ctx context.Context, actor service.Actor, scope domain.Scope, portable bool) ([]byte, error)
	Check(ctx context.Context, actor service.Actor, scope domain.Scope, raw []byte) (service.CheckResult, error)
	Plan(ctx context.Context, actor service.Actor, scope domain.Scope, raw []byte, acks []string) (service.PlanView, error)
	GetPlan(ctx context.Context, actor service.Actor, scope domain.Scope, planID string) (service.PlanView, error)
	Apply(ctx context.Context, actor service.Actor, scope domain.Scope, planID string, opts service.ApplyOptions) (service.ApplyResult, error)
	GetSettings(ctx context.Context, actor service.Actor, scope domain.Scope) (service.DefinitionsSettings, error)
	SetSettings(ctx context.Context, actor service.Actor, scope domain.Scope, source string) (service.DefinitionsSettings, error)
}

// API implements the generated strict server.
type API struct {
	Refusals     RefusalRecorder
	Runtime      RuntimeStatusSource
	SelfConfig   *service.SelfConfig
	Mail         MailService
	Auth         AuthService
	SAMLAuth     SAMLAuthService
	Orgs         OrgService
	Projects     ProjectService
	Environments EnvironmentService
	Folders      FolderService
	Keys         KeyService
	Definitions  DefinitionsService
	Values       ValueService
	Revisions    RevisionService
	Rotation     RotationService
	Reencrypt    ReencryptService
	Pins         PinService
	Reveal       RevealService
	KeyGroups    KeyGroupService
	Grants       GrantService
	// EmailInvitations is the email invitation of an existing account (#1207).
	EmailInvitations EmailInvitationService
	// Rules is the member access rule surface (member-access-rules ADR).
	Rules RuleService
	// Registration is the registration policy surface (#606) and the public
	// sign-up door `/auth/methods` renders.
	Registration         RegistrationService
	Identities           IdentityService
	DeveloperCredentials DeveloperCredentialService
	// PersonalValues is the per-developer value surface (#1235).
	PersonalValues  PersonalValueService
	Federation      FederationService
	Delivery        DeliveryService
	Settings        SettingsService
	Retention       RetentionSettingsService
	RetentionHealth OperationalRetentionHealthService
	Updates         UpdateService
	Providers       ProviderService
	OAuth2Providers OAuth2ProviderService
	SAMLProviders   SAMLProviderService
	Adapters        *service.Adapters
	// FileTargets is the generic file-destination administration (#164).
	FileTargets *service.FileTargets
	// Dynamic is the dynamic-secret provider + lease surface (#147). Concrete
	// like Adapters: it resolves the session and mints/settles leases itself.
	Dynamic *service.Dynamic
	// CredentialRotations is scheduled credential rotation configuration
	// (#148, slice S1). It executes nothing; the executor arrives later.
	CredentialRotations *service.CredentialRotations
	// SSH is the SSH user-certificate surface (#155).
	SSH *service.SSH
	// Transit is the managed-key surface (#156). Concrete like Dynamic: it
	// resolves the caller and applies key policy itself.
	Transit *service.Transit
	// PKI is the private-PKI surface (#154).
	PKI *service.PKI
	// Audits is the trail read/export surface. Concrete like Adapters: it is
	// principal-keyed and the handler resolves the session before calling it.
	Audits *service.Audits
	// Approvals is the change-approval administration and review surface (#151).
	// The merge/bypass DECISION rides Revisions.PublishPlanned, not this.
	Approvals ApprovalService
	// Access is the approval-mediated temporary-access surface (#152).
	Access AccessService
	// Incidents is the incident containment ledger (#1039).
	Incidents *service.Incidents
	// SCIM is the provisioning ADMINISTRATION surface (human sessions,
	// `manage-members` at org scope); SCIMWire is the identity provider's own
	// protocol path (a provisioning credential, `scim-provision`). They are two
	// fields rather than one because they are two authorization languages, and
	// a single interface would let a handler reach the wrong one by autocomplete.
	SCIM     SCIMAdminService
	SCIMWire SCIMWireService
	// Multi-instance (#71): the viewing side's directory and the serving
	// side's connections, allowlist, handoff and session surface.
	Remotes   RemoteService
	Workspace WorkspaceService
	Pairings  RemotePairingService
	// Admission bounds the unauthenticated discovery endpoint. The expensive
	// pre-auth paths take their own slot inside the service, where the cost
	// they bound actually lives; /meta is cheap and only needs a per-IP
	// ceiling, so it is charged here. Nil means unlimited, which is only for
	// tests.
	Admission *admission.Limiter
	// RequestBudget charges authenticated human requests at the service's
	// transaction-local admission hook, never from a guessed wire subject.
	RequestBudget *service.Budget
	// Metrics is the shared RED collector (#513). The same instance is handed to
	// NewOperational so the /metrics reader and this middleware's writer see one
	// set of counters. Nil disables collection (tests), leaving the access log
	// and handler behaviour unchanged.
	Metrics *Metrics
	Version string
	Log     *slog.Logger
	// TrustedProxies are the CIDRs whose forwarded headers are believed.
	// Empty means none: proxy trust is explicit configuration, never
	// inferred, because an unauthenticated header is not evidence.
	TrustedProxies []*net.IPNet
	// RefusePublicAdmin withholds instance authority from requests that are not
	// local host access (DEC-24, exception E-23).
	RefusePublicAdmin bool
	// LoopbackIsHost additionally counts direct loopback TCP as host access.
	LoopbackIsHost bool
}

func (a *API) adminChannel() localsocket.Policy {
	return localsocket.Policy{LoopbackIsHost: a.LoopbackIsHost, Refuse: a.RefusePublicAdmin}
}

type OperationalRetentionHealthService interface {
	OperationalHealth(ctx context.Context) (service.PruneHealth, error)
}

type UpdateService interface {
	GetStatus(ctx context.Context, actor service.Actor) (updatecheck.Status, error)
	GetSecurityMaintenance(ctx context.Context, actor service.Actor) (securitystatus.Report, error)
	Request(ctx context.Context, actor service.Actor, version string) (updater.Job, error)
	GetJob(ctx context.Context, actor service.Actor, id string) (updater.Job, error)
}

var _ apigen.StrictServerInterface = (*API)(nil)

// bearerKey carries the presented artifact from the transport into the
// handler. It is the RAW value only — never a resolved identity — because a
// resolved identity outside a transaction is precisely the authorization
// cache the permission model forbids.
type bearerKey struct{}

func withBearer(ctx context.Context, v string) context.Context {
	return context.WithValue(ctx, bearerKey{}, v)
}

func bearer(ctx context.Context) string {
	v, _ := ctx.Value(bearerKey{}).(string)
	return v
}

// ---------------------------------------------------------------------------
// Meta
// ---------------------------------------------------------------------------

// GetMeta applies the public discovery allowance before returning the closed,
// tenant-free protocol capability response. Instance identity is served only
// on the authenticated directory, never here (multi-instance ADR).
func (a *API) GetMeta(ctx context.Context, _ apigen.GetMetaRequestObject) (apigen.GetMetaResponseObject, error) {
	// Under the instance-wide pre-auth admission limits like every other
	// pre-auth path, with its own looser per-IP allowance: `login` calls this
	// before every authentication, so charging it against the verification
	// budget would make the client's own capability check the thing that
	// throttles the client.
	if a.Admission != nil {
		if err := a.Admission.AdmitDiscovery(audit.FromContext(ctx).SourceIP); err != nil {
			audit.NoteRefusal(ctx, audit.RefusalAdmission)
			return apigen.GetMeta429JSONResponse{TooManyRequestsJSONResponse: tooMany(err)}, nil
		}
	}
	// The closed allowlist, and nothing else. `login` needs the protocol
	// capabilities before any session exists; everything past protocol
	// selection happens after authentication.
	//
	// The local floor and first-party CLI login transports are advertised
	// independently of the browser's provider choices. Provider discovery stays
	// on auth/methods; this list selects only the supported transport.
	// The delivery-target report tokens (#788, ADR D10): one per accepted
	// vocabulary. An integration reports only when one is advertised.
	capabilities := []apigen.ProtocolCapability{"local-password", "loopback-handoff", "device-code"}
	for _, token := range deliverytarget.CapabilityTokens() {
		capabilities = append(capabilities, apigen.ProtocolCapability(token))
	}
	// An instance must not advertise what it does not serve: the SPA implements
	// the desktop shell protocol, so only a build that embeds it says so (D8).
	if webui.Assets() != nil {
		capabilities = append(capabilities, "desktop-app/1")
	}
	return apigen.GetMeta200JSONResponse{
		ServerVersion:        a.Version,
		ApiRevision:          api.Revision,
		ProtocolCapabilities: capabilities,
	}, nil
}

// ---------------------------------------------------------------------------
// Identity-protocol endpoints
// ---------------------------------------------------------------------------

func (a *API) LocalLogin(ctx context.Context, req apigen.LocalLoginRequestObject) (apigen.LocalLoginResponseObject, error) {
	artifact := service.ArtifactCLI
	if req.Body.Artifact != nil {
		artifact = service.Artifact(*req.Body.Artifact)
	}
	var code string
	if req.Body.TotpCode != nil {
		code = *req.Body.TotpCode
	}
	result, err := a.Auth.LocalLoginWithCode(ctx, req.Body.Username, req.Body.Password, artifact, code)
	if err != nil {
		return nil, err
	}
	// A browser login on an account with an enrolled factor mints no session: it
	// returns a 202 login challenge and no cookie (#760). The finish ops present
	// the second factor against it.
	if result.Challenge != nil {
		return apigen.LocalLogin202JSONResponse{
			ChallengeId: result.Challenge.ID,
			ExpiresAt:   result.Challenge.ExpiresAt,
			Factors:     result.Challenge.Factors,
		}, nil
	}
	return sessionResponse(result), nil
}

func (a *API) EstablishCredential(ctx context.Context, req apigen.EstablishCredentialRequestObject) (apigen.EstablishCredentialResponseObject, error) {
	if err := a.Auth.EstablishCredential(ctx, req.Body.Authority, req.Body.Password); err != nil {
		return nil, err
	}
	return apigen.EstablishCredential204Response{}, nil
}

func (a *API) SetPassword(ctx context.Context, req apigen.SetPasswordRequestObject) (apigen.SetPasswordResponseObject, error) {
	if req.Body == nil {
		return apigen.SetPassword400JSONResponse{BadRequestJSONResponse: apigen.BadRequestJSONResponse(errorBody(apigen.ErrorCodeBadRequest, ""))}, nil
	}
	proof := ""
	if req.Body.Proof != nil {
		proof = *req.Body.Proof
	}
	result, err := a.Auth.SetPassword(ctx, bearer(ctx), req.Body.Password, proof)
	if err != nil {
		return nil, err
	}
	return sessionResponse(result), nil
}

func (a *API) Whoami(ctx context.Context, _ apigen.WhoamiRequestObject) (apigen.WhoamiResponseObject, error) {
	id, err := a.Auth.Identity(ctx, bearer(ctx))
	if err != nil {
		return nil, err
	}
	resp := apigen.Whoami200JSONResponse{
		Session: apigen.Session{
			Id:                id.SessionID,
			Artifact:          id.Artifact.String(),
			CreatedAt:         id.CreatedAt,
			IdleExpiresAt:     id.IdleExpiresAt,
			AbsoluteExpiresAt: id.AbsoluteExpiresAt,
			Assurance:         assuranceOf(id.Assurance),
		},
		Principal: apigen.Principal{
			Id:          string(id.Principal),
			Kind:        apigen.Human,
			DisplayName: optional(id.DisplayName),
		},
		Capabilities: apigen.PrincipalCapabilities{
			InstanceAuditRead:   &id.InstanceAuditRead,
			InstanceDirectory:   &id.InstanceDirectory,
			InstanceOperator:    id.InstanceOperator,
			DeliveryReportGrant: unheldGrantReachOf(id.DeliveryReportGrant),
		},
	}
	if id.InstanceAuthorityWithheld != "" {
		resp.InstanceAuthorityWithheld = &id.InstanceAuthorityWithheld
	}
	if id.InstanceStepUpPasskey {
		resp.InstanceStepUpPasskey = &id.InstanceStepUpPasskey
	}
	// Surface the enrolment gate so the SPA renders it (#760); absent otherwise.
	if id.EnrolmentRequired {
		gated := true
		resp.EnrolmentRequired = &gated
	}
	return resp, nil
}

// logoutResponse clears the browser cookies alongside the 204. The row is
// already gone — that is what revokes — but leaving the cookies would make
// every subsequent request present a value that can only be refused, and the
// SPA would look logged in until it asked.
type logoutResponse struct{ cookies []*http.Cookie }

func (r logoutResponse) VisitLogoutResponse(w http.ResponseWriter) error {
	return writeJSONWithCookies(w, r.cookies, http.StatusNoContent, nil)
}

func (a *API) Logout(ctx context.Context, _ apigen.LogoutRequestObject) (apigen.LogoutResponseObject, error) {
	if err := a.Auth.Logout(ctx, bearer(ctx)); err != nil {
		return nil, err
	}
	if r := requestFrom(ctx); r != nil {
		if c, cerr := r.Cookie(browserSessionCookie); cerr == nil && c.Value != "" {
			return logoutResponse{cookies: expiredBrowserCookies()}, nil
		}
	}
	return apigen.Logout204Response{}, nil
}

// ---------------------------------------------------------------------------
// Factor endpoints (#54)
// ---------------------------------------------------------------------------
//
// These carry the raw bearer via the Actor pattern and resolve it only at the
// chokepoint, like every other authenticated surface. The account-security
// mutations reissue the acting session and step-up rotates it, so each returns
// a fresh token the client must persist in place of the old one.

func (a *API) EnrolTotpStart(ctx context.Context, req apigen.EnrolTotpStartRequestObject) (apigen.EnrolTotpStartResponseObject, error) {
	uri, err := a.Auth.EnrolTOTPStart(ctx, bearer(ctx), req.Body.Password)
	if err != nil {
		return nil, err
	}
	return apigen.EnrolTotpStart200JSONResponse{OtpauthUri: uri}, nil
}

func (a *API) EnrolTotpConfirm(ctx context.Context, req apigen.EnrolTotpConfirmRequestObject) (apigen.EnrolTotpConfirmResponseObject, error) {
	result, err := a.Auth.EnrolTOTPConfirm(ctx, bearer(ctx), req.Body.Code)
	if err != nil {
		return nil, err
	}
	return sessionResponse(result), nil
}

func (a *API) StepUpTotp(ctx context.Context, req apigen.StepUpTotpRequestObject) (apigen.StepUpTotpResponseObject, error) {
	result, err := a.Auth.StepUpTOTP(ctx, bearer(ctx), req.Body.Code)
	if err != nil {
		return nil, err
	}
	return sessionResponse(result), nil
}

// LoginChallengeTotp satisfies a login challenge with a TOTP code and mints the
// browser session (#760). Refusals map through the shared wire policy exactly as
// stepUpTotp does: a missing/expired/consumed challenge is 404, a wrong code 401,
// a replayed time step 409, the factor budget 429.
func (a *API) LoginChallengeTotp(ctx context.Context, req apigen.LoginChallengeTotpRequestObject) (apigen.LoginChallengeTotpResponseObject, error) {
	if req.Body == nil {
		return apigen.LoginChallengeTotp400JSONResponse{BadRequestJSONResponse: apigen.BadRequestJSONResponse(errorBody(apigen.ErrorCodeBadRequest, ""))}, nil
	}
	result, err := a.Auth.LoginChallengeTOTP(ctx, string(req.Challenge), req.Body.Code)
	if err != nil {
		return nil, err
	}
	return sessionResponse(result), nil
}

func (a *API) RemoveTotp(ctx context.Context, req apigen.RemoveTotpRequestObject) (apigen.RemoveTotpResponseObject, error) {
	result, err := a.Auth.RemoveTOTP(ctx, bearer(ctx), req.Body.Password)
	if err != nil {
		return nil, err
	}
	return sessionResponse(result), nil
}

// GetTotpStatus reports the caller's own authenticator state. A pure read on the
// caller's account, classified like ListPasskeys: no MFA gate, no mutation.
func (a *API) GetTotpStatus(ctx context.Context, _ apigen.GetTotpStatusRequestObject) (apigen.GetTotpStatusResponseObject, error) {
	status, err := a.Auth.TOTPStatus(ctx, bearer(ctx))
	if err != nil {
		return nil, err
	}
	out := apigen.TotpStatus{
		Confirmed: status.Confirmed, Pending: status.Pending,
		HasPassword: status.HasPassword, HasPasskey: status.HasPasskey,
		CanReauthOidc: status.CanReauthOIDC,
	}
	if status.Establish != nil {
		out.Establish = &apigen.CredentialEstablishStatus{
			Kind: apigen.IdentityProviderKind(status.Establish.Kind),
			Slug: status.Establish.Slug, DisplayName: status.Establish.DisplayName,
			ExpiresAt: status.Establish.ExpiresAt,
		}
	}
	return apigen.GetTotpStatus200JSONResponse(out), nil
}

func (a *API) RegenerateRecoveryCodes(ctx context.Context, req apigen.RegenerateRecoveryCodesRequestObject) (apigen.RegenerateRecoveryCodesResponseObject, error) {
	codes, result, err := a.Auth.GenerateRecoveryCodes(ctx, bearer(ctx), req.Body.Proof)
	if err != nil {
		return nil, err
	}
	resp := recoveryCodesResponse{body: apigen.RecoveryCodesResult{
		RecoveryCodes: codes,
		Login:         loginResultOf(result),
	}}
	if result.Artifact == service.ArtifactBrowser && result.SessionToken != "" {
		resp.cookies = browserCookiesFor(result.SessionToken, result.CSRFToken)
	}
	return resp, nil
}

func (a *API) BeginRecovery(ctx context.Context, req apigen.BeginRecoveryRequestObject) (apigen.BeginRecoveryResponseObject, error) {
	result, err := a.Auth.ConsumeRecoveryCode(ctx, req.Body.Username, req.Body.Code)
	if err != nil {
		return nil, err
	}
	return apigen.BeginRecovery200JSONResponse{
		Authority: result.Authority,
		ExpiresAt: result.ExpiresAt,
	}, nil
}

// loginResultOf renders a freshly minted or rotated session for the wire. A
// browser-artifact token is delivered ONLY on the __Host-hikyo HttpOnly cookie
// and is never echoed into the script-readable body (B2); a CLI artifact has no
// cookie channel, so its token stays in the body.
func loginResultOf(r service.LoginResult) apigen.LoginResult {
	var token *string
	if r.Artifact != service.ArtifactBrowser {
		token = optional(r.SessionToken)
	}
	return apigen.LoginResult{
		SessionToken: token,
		Session: apigen.Session{
			Id:                r.SessionID,
			Artifact:          r.Artifact.String(),
			CreatedAt:         r.CreatedAt,
			IdleExpiresAt:     r.IdleExpires,
			AbsoluteExpiresAt: r.AbsExpires,
			Assurance:         assuranceOf(r.Assurance),
		},
		Principal: apigen.Principal{
			Id:          string(r.Principal),
			Kind:        apigen.Human,
			DisplayName: optional(r.DisplayName),
		},
	}
}

// ---------------------------------------------------------------------------
// Domain
// ---------------------------------------------------------------------------

func (a *API) CreateOrg(ctx context.Context, req apigen.CreateOrgRequestObject) (apigen.CreateOrgResponseObject, error) {
	active := true
	if req.Body.Active != nil {
		active = *req.Body.Active
	}
	metadata, err := marshalMetadata(req.Body.Metadata)
	if err != nil {
		return apigen.CreateOrg400JSONResponse{
			BadRequestJSONResponse: apigen.BadRequestJSONResponse(errorBody(apigen.ErrorCodeBadRequest, "metadata")),
		}, nil
	}
	// req.Body.Acknowledgements is accepted on the wire for shape stability but
	// ignored: org names are not secret-scanned (#74), so no finding can block a
	// create and no token can ever apply.
	org, err := a.Orgs.Create(ctx, service.Bearer(bearer(ctx)), req.Body.Name, active, metadata)
	if err != nil {
		// Everything but the metadata leg above goes through the one uniform
		// writer, so a refusal class added later (conflict, for a duplicate name)
		// cannot fall through a switch and answer 500 by omission.
		return nil, err
	}
	return apigen.CreateOrg201JSONResponse(wireOrg(org)), nil
}

// ListMyOrgs is the navigation surface: the organisations the caller's own
// grants name. Distinct from ListOrgs, which is the operator's enumeration of
// every org and is MFA-mandatory — see the contract and service for why the
// sidebar must not go through it.
func (a *API) ListMyOrgs(ctx context.Context, _ apigen.ListMyOrgsRequestObject) (apigen.ListMyOrgsResponseObject, error) {
	orgs, err := a.Orgs.ListMine(ctx, service.Bearer(bearer(ctx)))
	if err != nil {
		if wireErrorFor(err).code == apigen.ErrorCodeUnauthenticated {
			return apigen.ListMyOrgs401JSONResponse{UnauthenticatedJSONResponse: apigen.UnauthenticatedJSONResponse(errorBody(apigen.ErrorCodeUnauthenticated, ""))}, nil
		}
		return nil, err
	}
	items := make([]apigen.MyOrg, 0, len(orgs))
	for _, o := range orgs {
		items = append(items, apigen.MyOrg{Id: o.ID, Name: o.Name, Identity: wireIdentity(o.Identity)})
	}
	return apigen.ListMyOrgs200JSONResponse{Items: items, Count: len(items)}, nil
}

// ListOrgs enumerates organizations for an authorized operator. An origin
// query narrows the returned items and count after the service read; list
// authorization and read errors propagate.
func (a *API) ListOrgs(ctx context.Context, req apigen.ListOrgsRequestObject) (apigen.ListOrgsResponseObject, error) {
	orgs, err := a.Orgs.List(ctx, service.Bearer(bearer(ctx)))
	if err != nil {
		return nil, err
	}
	items := make([]apigen.Org, 0, len(orgs))
	for _, o := range orgs {
		// `?origin=` narrows the rendered list; the audited read is the list.
		if req.Params.Origin != nil && o.Origin != string(*req.Params.Origin) {
			continue
		}
		items = append(items, wireOrg(o))
	}
	return apigen.ListOrgs200JSONResponse{Items: items, Count: len(items)}, nil
}

// GetOrg reads one organisation. It is tenant-scoped at org depth (#48), so
// there is no 403 leg: a caller who may not reach the org gets the same 404 as
// one asking after an org that never existed. The refusal is rendered by the
// uniform writer through the strict server's error leg, like the rest of the
// hierarchy surface — see internal/server/hierarchy.go.
func (a *API) GetOrg(ctx context.Context, req apigen.GetOrgRequestObject) (apigen.GetOrgResponseObject, error) {
	org, err := a.Orgs.Get(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org))
	if err != nil {
		return nil, err
	}
	return apigen.GetOrg200JSONResponse(wireOrg(org)), nil
}

// ---------------------------------------------------------------------------
// Middleware
// ---------------------------------------------------------------------------

// Middleware returns the matched-route API stack, outermost first.
// recoverPanics leads the error-contract legs so an invariant panic below
// becomes the uniform refusal. RED observation lives at public-router scope so
// it also sees unmatched API paths, unsupported methods, and CORS preflights —
// see internal/server/server.go and metrics.go.
func (a *API) Middleware() []func(http.Handler) http.Handler {
	return []func(http.Handler) http.Handler{
		a.recoverPanics,
		a.wireContext,
		a.admitAuthenticatedRequests,
		a.stashRequest,
		a.extractBearer,
		a.requireCSRF,
		a.validateAgainstContract,
	}
}

func (a *API) admitAuthenticatedRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := a.withRequestAdmission(r.Context(), audit.FromContext(r.Context()).SourceIP)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// withRequestAdmission also covers authenticated SPA policy reads outside the
// API route group. Only accounting is shared; each resolver still reads live.
func (a *API) withRequestAdmission(ctx context.Context, sourceIP string) context.Context {
	ctx = operation.WithRequestAdmission(ctx, a.RequestBudget.AdmitAuthenticatedAPI)
	ctx = operation.WithMachineRefusals(ctx, a.RequestBudget)
	if a.Admission != nil {
		ctx = operation.WithPreauthenticationAdmission(ctx, func() error { return a.Admission.AdmitDiscovery(sourceIP) })
		ctx = operation.WithLiveSessions(ctx, a.Admission)
	}
	return ctx
}

// requestKey carries the raw request so the OIDC handlers can read cookies (the
// browser-binding cookie and the __Host-hikyo session cookie), which the strict
// server does not thread into a handler.
type requestKey struct{}

func (a *API) stashRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestKey{}, r)))
	})
}

func requestFrom(ctx context.Context) *http.Request {
	r, _ := ctx.Value(requestKey{}).(*http.Request)
	return r
}

// browserSessionCookie is the __Host- browser session cookie name.
const browserSessionCookie = "__Host-hikyo"

// oidcBindingCookiePrefix is the per-transaction browser-binding cookie name
// prefix (A16): the suffix is derived from the state so concurrent tabs do not
// clobber each other's binding.
const oidcBindingCookiePrefix = "__Host-hikyo-oidc-tx-"

// oidcBrowserCookiePrefix marks a transaction whose callback must return to
// the SPA even when admission refuses before the service can read storage.
const oidcBrowserCookiePrefix = "__Host-hikyo-oidc-browser-"

// bindingCookieName derives the per-transaction binding cookie name from the
// state value, deterministically at both start and callback.
func bindingCookieName(state string) string {
	return oidcCookieName(oidcBindingCookiePrefix, state)
}

func browserCookieName(state string) string {
	return oidcCookieName(oidcBrowserCookiePrefix, state)
}

func oidcCookieName(prefix, state string) string {
	suffix := state
	if i := strings.LastIndex(state, "_"); i >= 0 && i+1 < len(state) {
		suffix = state[i+1:]
	}
	if len(suffix) > 24 {
		suffix = suffix[:24]
	}
	return prefix + suffix
}

// wireContext attaches the per-request metadata every audit event records.
// The audit-model ADR made this an inherited obligation on this ticket, and
// it is discharged here: without it every event would record `origin: system`
// and lose the source of the act.
func (a *API) wireContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		source := a.sourceIP(r)
		ctx := audit.WithContext(r.Context(), audit.Context{
			SourceIP:   source,
			CallerAddr: audit.CallerAddr(source, a.trusted(source)),
			UserAgent:  r.UserAgent(),
			Origin:     audit.OriginAPI,
			// The request's own Origin header, carried untouched. The workspace
			// authentication leg compares it against the origin the bearer was
			// issued to; nothing else reads it.
			RequestOrigin: r.Header.Get("Origin"),
		})
		ctx = localsocket.Classify(ctx, r, a.trusted, a.adminChannel())
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// sourceIP resolves the client address. Forwarded headers are believed ONLY
// from a configured trusted proxy: proxy-trust configuration is explicit,
// never inferred, because an unauthenticated header is not evidence — and a
// forged one would poison both the audit trail and the per-IP admission
// bucket.
func (a *API) sourceIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if len(a.TrustedProxies) == 0 || !a.trusted(host) {
		return host
	}
	// Separate field lines are one comma-joined list (RFC 9110 section 5.3). A
	// proxy that appends its own line leaves the client's forged line first, so
	// reading only the first line would let the client choose its own source.
	forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if forwarded == "" {
		return host
	}
	// RIGHT to left, discarding trusted hops. The leftmost entry is the one
	// the CLIENT can set: a normal proxy appends rather than overwrites, so
	// reading leftmost hands an attacker their own choice of source address —
	// bypassing the per-IP admission bucket and poisoning audit attribution
	// in the same move. Walking backwards, the first address that is not a
	// configured proxy is the furthest hop we have any reason to believe.
	entries := strings.Split(forwarded, ",")
	for i := len(entries) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(entries[i])
		// A malformed entry ends the walk rather than being skipped: past it
		// nothing is attributable, so the last trustworthy hop is the answer.
		if net.ParseIP(candidate) == nil {
			return host
		}
		if !a.trusted(candidate) {
			return candidate
		}
	}
	return host
}

// trusted reports whether an address is a configured proxy.
func (a *API) trusted(addr string) bool { return containsAddr(a.TrustedProxies, addr) }

func containsAddr(networks []*net.IPNet, addr string) bool {
	// A link-local peer carries a zone, which no configured network has.
	addr, _, _ = strings.Cut(addr, "%")
	ip := net.ParseIP(addr)
	return ip != nil && slices.ContainsFunc(networks, func(n *net.IPNet) bool { return n.Contains(ip) })
}

// extractBearer moves the presented artifact into the request context. It
// resolves nothing: the value is opaque here and stays opaque until the
// chokepoint reads the row it points at, inside a transaction.
func (a *API) extractBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var headerVal string
		if value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			headerVal = strings.TrimSpace(value)
		}
		if r.URL.Path == pairingRedeemRoute {
			r = r.WithContext(context.WithValue(r.Context(), pairingChannelContextKey{}, channelBinding(r)))
		}
		if value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP "); ok {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/instance/directory" || len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("DPoP")) != 1 || strings.TrimSpace(r.Header.Get("DPoP")) == "" {
				audit.NoteRefusal(r.Context(), audit.RefusalProof)
				refuseUnauthenticated(w)
				return
			}
			headerVal = strings.TrimSpace(value)
			r = r.WithContext(context.WithValue(r.Context(), pairingProofContextKey{}, &service.PairedRequest{Proof: r.Header.Get("DPoP"), Binding: channelBinding(r)}))
		}
		var cookieVal string
		if c, err := r.Cookie(browserSessionCookie); err == nil {
			cookieVal = strings.TrimSpace(c.Value)
		}
		// A10: a request carrying BOTH a cookie session and a bearer header is
		// refused. The two legs are distinct artifact types with distinct CSRF
		// contracts; accepting both would let a caller pick which contract
		// applies. The refusal is uniform.
		if headerVal != "" && cookieVal != "" {
			audit.NoteRefusal(r.Context(), audit.RefusalConflict)
			refuseUnauthenticated(w)
			return
		}
		// The cookie leg maps to the same raw artifact path; it is resolved only
		// at the chokepoint like the header leg. CSRF for cookie-authenticated
		// state-changing requests is #56's SPA surface (the token is delivered
		// via whoami, A9); the browser-binding of the OIDC transaction, which is
		// the load-bearing anti-fixation control, is enforced in the service.
		if headerVal != "" {
			r = r.WithContext(withBearer(r.Context(), headerVal))
		} else if cookieVal != "" {
			r = r.WithContext(withBearer(r.Context(), cookieVal))
		}
		next.ServeHTTP(w, r)
	})
}

// validateAgainstContract is the runtime request-validation duty: a request
// that does not satisfy api/openapi.yaml never reaches a handler, so the
// document is enforced rather than merely published.
// MaxRequestBytes bounds a request body before anything decodes it. Contract
// validation runs before the handler and before any pre-auth admission
// decision, so without this an unauthenticated client could make the server
// allocate an arbitrary amount of memory parsing JSON it was always going to
// reject. The bound is far above any legitimate request this contract
// describes.
const MaxRequestBytes = 2 << 20

func (a *API) validateAgainstContract(next http.Handler) http.Handler {
	return a.validateAgainstContractWith(api.MatchRequest, next)
}

// validateAgainstContractWith matches once and shares that trusted operation
// across SCIM handling, refusal attribution and request-shape validation.
func (a *API) validateAgainstContractWith(
	matchRequest func(*http.Request) (*api.MatchedRequest, error),
	next http.Handler,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ONE route match per request, here. Everything downstream — the SCIM
		// wire decision, shape validation, the artifact allowlist enforced at
		// the authorization chokepoint — consumes this one matched row, so no
		// two lookups can disagree about which operation a request is.
		match, err := matchRequest(r)
		if err != nil {
			if errors.Is(err, api.ErrNoRoute) {
				// A path the contract does not describe. 404, like any other
				// thing that is not there.
				writeError(w, wirePolicyForCode(apigen.ErrorCodeNotFound), "")
				return
			}
			writeError(w, wirePolicyForCode(apigen.ErrorCodeInternal), "")
			return
		}
		// The SCIM wire bounds and shape-checks its own body, BEFORE contract
		// validation and with its refusal ranked behind authentication.
		// http.MaxBytesReader cannot be used there: it fails the read, and the
		// contract validator's own body handling turns that into a
		// pre-authentication Hikyo 400 describing the request — which is the
		// thing the wire must never do.
		operation := match.Operation()
		audit.SetRefusalOperation(r.Context(), operation.ID)
		if api.IsSCIMWireOperation(operation.ID) {
			if !a.scimBodyIsOneValue(w, r) {
				return
			}
		} else if operation.ID == "reportDeliveryTarget" && r.Body != nil {
			// A delivery-target report is bounded at 8 KiB (k8s-condition-
			// reporting ADR D6) and an over-size one is refused WITHOUT being
			// parsed, so the refusal can never be tied to a row the body names.
			// It still ranks behind admission, authentication and authorization.
			// MaxBytesReader, not LimitReader: past the bound it tells net/http
			// to close the connection after the refusal instead of draining the
			// rest of the body. The read happens here, before the contract
			// validator, so the SCIM caveat above does not apply.
			raw, err := io.ReadAll(http.MaxBytesReader(rootResponseWriter(w), r.Body, deliverytarget.MaxReportBytes))
			var oversize *http.MaxBytesError
			if err != nil && !errors.As(err, &oversize) {
				writeError(w, wirePolicyForCode(apigen.ErrorCodeBadRequest), "")
				return
			}
			if oversize != nil {
				validated, err := match.ValidateWithoutBody()
				if err != nil {
					a.writeValidationError(w, err)
					return
				}
				if request := validated.Request(); a.requireCurrentRuntime(w, request) {
					a.refuseOversizeReport(w, request, envScope(
						match.PathParam("org"), match.PathParam("project"), match.PathParam("environment")))
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		} else if operation.ID == "oidcLifecycle" && r.Body != nil {
			// A directory lifecycle event is read raw and bounded, and its
			// signature is verified by the service BEFORE the body is parsed, so
			// contract validation must not decode (and answer for) a body that
			// has not yet proved who sent it. Path and headers are still checked.
			raw, err := io.ReadAll(http.MaxBytesReader(rootResponseWriter(w), r.Body, service.MaxLifecycleBodyBytes))
			if err != nil {
				writeError(w, wirePolicyForCode(apigen.ErrorCodeBadRequest), "")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			validated, err := match.ValidateWithoutBody()
			if err != nil {
				a.writeValidationError(w, err)
				return
			}
			request := validated.Request()
			if a.requireCurrentRuntime(w, request) {
				next.ServeHTTP(w, request)
			}
			return
		} else if r.Body != nil {
			limit := int64(MaxRequestBytes)
			if chromeImageUpload[operation.ID] {
				// An avatar is capped per route, far under the global bound.
				// The validator's read of an over-cap body fails and answers
				// the uniform 400.
				limit = service.MaxChromeImageBytes
			}
			r.Body = http.MaxBytesReader(rootResponseWriter(w), r.Body, limit)
		}
		if operation.ID == "startCLIDevice" || operation.ID == "pollCLIDevice" {
			if err := validateCLIDeviceForm(r); err != nil {
				a.writeValidationError(w, err)
				return
			}
		}
		validated, err := match.Validate()
		if err != nil {
			a.writeValidationError(w, err)
			return
		}
		request := validated.Request()
		if !a.requireCurrentRuntime(w, request) {
			return
		}
		next.ServeHTTP(w, request)
	})
}

// writeValidationError renders a contract-validation refusal, naming the
// offending member.
func (a *API) writeValidationError(w http.ResponseWriter, err error) {
	var verr *api.ValidationError
	detail := ""
	if errors.As(err, &verr) {
		detail = verr.Member
		if len(verr.Allowed) > 0 {
			detail += ": one of " + strings.Join(verr.Allowed, ", ")
		}
	}
	writeError(w, wirePolicyForCode(apigen.ErrorCodeBadRequest), detail)
}

// scimBodyIsOneValue enforces the single-JSON-value rule on a SCIM wire body
// and answers the request itself when it is broken. It reports whether the
// chain may continue.
func (a *API) scimBodyIsOneValue(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	// One byte past the bound: a short read proves it fits.
	raw, err := io.ReadAll(io.LimitReader(r.Body, api.SCIMBodyBound+1))
	if err != nil {
		a.writeSCIMRequestError(w, r, scimproto.ErrInvalidSyntax("The request body could not be read."))
		return false
	}
	if int64(len(raw)) > api.SCIMBodyBound {
		// An over-bound body is an ADMISSION decision (§9), not an invalid
		// resource: one status, 413, with the ADR's own named refusal.
		a.writeSCIMRequestError(w, r, scimproto.ErrBodyTooLarge)
		return false
	}
	// The body is consumed, so it is put back for the binder either way.
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	var decoded any
	if err := json.UnmarshalDecode(dec, &decoded); err != nil {
		a.writeSCIMRequestError(w, r, scimproto.ErrInvalidSyntax("The request body is not valid JSON."))
		return false
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		a.writeSCIMRequestError(w, r,
			scimproto.ErrInvalidSyntax("The request body carries content after the resource."))
		return false
	}
	return true
}

// SlideSessionClocks is the post-response idle-clock touch. It runs after the
// handler so a write never sits between authorization and the answer, and it
// is rate-limited by granularity inside the service so an authenticated GET
// storm does not become a write storm.
func (a *API) SlideSessionClocks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(service.TrackCallerActivity(r.Context()))
		next.ServeHTTP(w, r)
		presented := bearer(r.Context())
		if presented == "" {
			return
		}
		activity, ok := service.ResolvedCallerActivity(r.Context())
		if !ok {
			return
		}
		// Detached from the request context: the client may already have
		// disconnected, and the session's clock is still the server's to keep.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := a.Auth.SlideIdleClock(ctx, presented, activity); err != nil {
			a.fault(ctx, "slide session idle clock", err)
		}
	})
}

// fault logs an unexpected error. Nothing about it reaches the caller: the
// response is the fixed `internal` body, so a fault cannot become an oracle.
func (a *API) fault(ctx context.Context, what string, err error) {
	if a.Log == nil {
		return
	}
	a.Log.ErrorContext(ctx, "request failed", "op", what, "err", err)
}

func tooMany(err error) apigen.TooManyRequestsJSONResponse {
	return apigen.TooManyRequestsJSONResponse{
		Body:    errorBody(apigen.ErrorCodeTooManyRequests, ""),
		Headers: apigen.TooManyRequestsResponseHeaders{RetryAfter: retryAfterFor(err)},
	}
}

func assuranceOf(a service.Assurance) apigen.Assurance {
	factors := a.Factors
	if factors == nil {
		factors = []apigen.FactorClass{}
	}
	out := apigen.Assurance{
		Method:          a.Method,
		Factors:         factors,
		AuthenticatedAt: a.AuthenticatedAt,
	}
	if a.Provider != "" {
		out.Provider = &a.Provider
	}
	if a.CeremonyID != "" {
		id := a.CeremonyID
		out.CeremonyId = &id
	}
	return out
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// unheldGrantReachOf renders the whoami grant hint; orgs is never null.
func unheldGrantReachOf(r service.UnheldGrantReach) apigen.UnheldGrantReach {
	orgs := make([]string, 0, len(r.Orgs))
	for _, org := range r.Orgs {
		orgs = append(orgs, string(org))
	}
	return apigen.UnheldGrantReach{Instance: r.Instance, Orgs: orgs}
}
