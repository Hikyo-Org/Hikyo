package authz

import (
	"context"
	"errors"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
)

// AdmitOperation enforces the artifact classes declared by the exact network
// operation attached to a request. Authentication still resolves the
// live identity inside this transaction; this check then refuses a resolved
// bearer whose class the contract excludes before handler logic can use it.
//
// An absent operation means an in-process caller. Each network adapter attaches
// a compiled contract before dispatch, so there is no request-derived fallback
// table and a new declaration takes effect without a second edit.
func (a *TxAuthorizer) AdmitOperation(ctx context.Context, caller Identity) error {
	// Charge after live transaction-local authentication at the latest, but before
	// artifact and authorization refusals can create unbounded durable denial work.
	if err := operation.AdmitRequest(ctx, caller.SessionID); err != nil {
		return err
	}
	if caller.SessionID == "" {
		if err := operation.AdmitMachine(ctx, string(caller.Principal)); err != nil {
			return err
		}
	}
	op, ok := operation.FromContext(ctx)
	if !ok {
		if operation.IsNetwork(ctx) {
			return domain.ErrNotFound
		}
		if caller.Class == domain.ClassDeveloper && !developerDeliveryContext(ctx) {
			return a.refuseAdmission(ctx, caller, "in-process", operation.ArtifactDeveloperCredential, "class-mismatch")
		}
		return nil
	}
	class := ContractArtifactClass(caller)
	if !op.AdmitsArtifact(class) {
		return a.refuseAdmission(ctx, caller, op.ID, class, "class-mismatch")
	}

	// The enrolment gate (#760): a password-assured session minted for an
	// unenrolled account under a `required` second-factor policy is confined to
	// the enrolment allowlist. Deny-by-default — every other operation is refused
	// with a forbidden refusal until a factor stands and a reissued session
	// lifts the flag (#1853). Governed by docs/adr/human-auth (the enrolment gate), this is a
	// deliberate, narrow exception to docs/adr/tenant-isolation's uniform 404: the
	// gate fires before the grant check and for every operation alike, so it says nothing about
	// any object or about what the caller may reach, only about the caller's own
	// session, which whoami already reports as `enrolment_required`.
	if caller.EnrolmentRequired && !EnrolmentGateAllows(op.ID) {
		_ = a.refuseAdmission(ctx, caller, op.ID, class, "enrolment-required") // a failed capture is fail-closed through captureErr
		return domain.ErrEnrolmentRequired
	}
	return nil
}

// EnrolmentGateAllows is the closed set of operations a session flagged
// enrolment_required may still reach: the factor-enrolment ceremonies plus the
// credential-inventory, recovery-code, whoami and logout endpoints the clients
// need to complete or escape the gate. Deny-by-default (#760).
func EnrolmentGateAllows(id string) bool {
	switch id {
	case "enrolTotpStart", "enrolTotpConfirm", "enrolPasskeyStart", "enrolPasskeyFinish",
		"getTotpStatus", "regenerateRecoveryCodes", "whoami", "logout":
		return true
	default:
		return false
	}
}

// EnrolmentGateAnswers403 reports whether a session confined to factor
// enrolment is answered 403 on operation id (#1853): the gate refuses every
// operation outside its allowlist, except that the OIDC and OAuth2 starts and
// callbacks, the SAML start and ACS, and the enumeration-uniform credential
// reset fold every refusal into their own uniform answer. Both contract tests
// read it, so they cannot disagree on where the 403 is reachable.
func EnrolmentGateAnswers403(id string) bool {
	switch id {
	case "oidcStart", "oidcCallback", "oauth2Start", "oauth2Callback", "samlStart", "samlACS", "resetCredential":
		return false
	default:
		return !EnrolmentGateAllows(id)
	}
}

// refuseAdmission records a named admission refusal on the security trail and
// returns the uniform nonexistent shape; the caller may substitute a narrower
// refusal for a cause that discloses nothing beyond the caller's own session.
func (a *TxAuthorizer) refuseAdmission(ctx context.Context, caller Identity, operationID, class, cause string) error {
	id, err := audit.NewEventID()
	if err != nil {
		a.captureErr = errors.Join(a.captureErr, err)
		return domain.ErrNotFound
	}
	wire := audit.FromContext(ctx)
	credentialID := caller.CredentialID
	if credentialID == "" {
		credentialID = caller.SessionID
	}
	a.CaptureAudit(audit.TrailInstance, domain.Scope{}, audit.Event{
		ID:            id,
		CorrelationID: audit.RefusalRequestID(ctx),
		AuthorityID:   string(caller.AuthorityPrincipal),
		Type:          audit.EventAuthArtifactClassRefused,
		SchemaVersion: 1,
		OccurredAt:    time.Now().UTC(),
		Actor: audit.Actor{
			ID:           string(caller.Principal),
			CredentialID: credentialID,
		},
		Object:    audit.Object{Type: "api-operation", ID: operationID},
		Outcome:   audit.OutcomeFailure,
		SourceIP:  wire.SourceIP,
		UserAgent: wire.UserAgent,
		Origin:    wire.Origin,
		Payload: audit.Payload{
			"operation":      operationID,
			"artifact_class": class,
			"cause":          cause,
		},
	})
	return domain.ErrNotFound
}
