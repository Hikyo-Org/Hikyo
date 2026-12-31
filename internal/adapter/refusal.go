package adapter

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

// ErrConnectionRefused marks a connection test a receiver or provider answered
// but did not pass. It is a refusal the caller can act on, not a server fault.
var ErrConnectionRefused = errors.New("connection test refused")

// ErrCredentialUnsuitable marks a credential the provider takes and Hikyo
// refuses, for its type, scope or reach.
var ErrCredentialUnsuitable = errors.New("adapter: credential not accepted")

// ErrNoStoredCredential marks an adapter without a credential, after a revoke or
// a restore.
var ErrNoStoredCredential = errors.New("adapter: no stored credential")

// ErrServerIdentityDisabled marks a credential that borrows the server's own
// identity where the instance administrator does not allow that.
var ErrServerIdentityDisabled = errors.New("adapter: server identity is not allowed")

// ErrRecipientProof marks an encrypted webhook receiver that did not tell test messages
// with the binding from those with a wrong one, or did not answer them all. Its
// acknowledgements then do not show that it can decrypt, so they count as forged.
var ErrRecipientProof = fmt.Errorf("%w: the receiver did not prove that it holds the recipient key", ErrAckForged)

// ErrRejected marks a verified acknowledgement of an encrypted webhook receiver that
// refuses a request for another reason than its binding.
var ErrRejected = errors.New("adapter: the receiver rejected the request")

// InputError is a provider module's refusal of its own input by shape, before
// any request: the credential, a transport option, the origin or the
// destination. The store uses it for a pending route without keys. Its text can
// name a target or a region but never quotes a credential, so it is safe to
// return to the caller.
type InputError string

func (e InputError) Error() string      { return string(e) }
func (e InputError) SafeDetail() string { return string(e) }

// HTTPStatusError is a provider response error that knows its status.
type HTTPStatusError interface {
	error
	HTTPStatus() int
}

type refusedError struct {
	reason string
	cause  error
}

func (e refusedError) Error() string      { return ErrConnectionRefused.Error() + ": " + e.reason }
func (e refusedError) SafeDetail() string { return e.Error() }
func (e refusedError) Unwrap() []error    { return []error{ErrConnectionRefused, e.cause} }

func statusOf(err error) int {
	var status HTTPStatusError
	if errors.As(err, &status) {
		return status.HTTPStatus()
	}
	return 0
}

// blocked reports a connection that Hikyo itself does not make.
func blocked(err error) bool {
	return errors.Is(err, ErrRedirectRefused) || errors.Is(err, netpolicy.ErrNonPublic)
}

// refused reports a definite no, from the provider or from a check of the route. An outage,
// a rate limit and an unknown outcome are none, so a retry can still help. A 3xx is a
// redirect without a target. Vault answers 412 while a standby has not caught up.
func refused(err error) bool {
	var input InputError
	if blocked(err) || errors.Is(err, ErrConflict) || errors.Is(err, ErrDestinationID) || errors.Is(err, ErrCredentialUnsuitable) ||
		errors.Is(err, ErrVersionFloor) || errors.Is(err, ErrRejected) || errors.As(err, &input) {
		return true
	}
	status := statusOf(err)
	return status >= http.StatusMultipleChoices && status < http.StatusInternalServerError &&
		status != http.StatusRequestTimeout && status != http.StatusPreconditionFailed &&
		status != http.StatusTooManyRequests && !errors.Is(err, ErrRateLimited)
}

// ConnectionRefusal names the failure of a connection test that reached for the
// provider, from a fixed list. A transport failure is one plain answer with no
// address, DNS, port or certificate detail: the egress policy already blocks
// private addresses the operator did not allow, and this limits what a project
// user learns about an allowed one. The cause stays in the chain for typed
// predicates and the server log, and never reaches the caller.
func ConnectionRefusal(provider Provider, cause error) error {
	var (
		transport safeTransportError
		input     InputError
		reason    string
	)
	switch {
	case errors.Is(cause, ErrNoStoredCredential):
		reason = "the adapter has no stored credential; set one first"
	case errors.Is(cause, ErrServerIdentityDisabled):
		reason = "the instance administrator does not allow the server's own identity; use static credentials"
	// Before the transport cases: a missing answer during the proof is a cause of this.
	case errors.Is(cause, ErrRecipientProof):
		reason = "the receiver did not prove that it holds the recipient key: it must answer every test message in time, refuse a wrong binding, and not lock after one"
	// The encrypted-webhook module names these itself, for its admin's origin.
	case errors.Is(cause, ErrReceiverUnreachable):
		return cause
	case errors.As(cause, &transport):
		return unreachableError{cause: cause}
	case errors.Is(cause, ErrAckForged):
		reason = "its acknowledgement failed verification; check the endpoint's acknowledgement key and pre-shared key"
	case errors.Is(cause, ErrRateLimited), statusOf(cause) == http.StatusTooManyRequests:
		reason = "the provider is rate limiting requests; try again later"
	// Forgejo, Cloudflare, Vault and AWS report a missing permission and some
	// refused credentials alike, so a 403 names both.
	case statusOf(cause) == http.StatusForbidden:
		reason = "the provider refused the credential, or it lacks permission for the destination"
	case errors.Is(cause, ErrProviderAuth) && provider == EncryptedWebhookProvider:
		reason = "the receiver refused the binding"
	case errors.Is(cause, ErrProviderAuth):
		reason = "the provider refused the credential"
	// Its credential has no shape to refuse, so this is about the origin.
	case provider == EncryptedWebhookProvider && errors.As(cause, &input):
		reason = "the origin is not an endpoint the instance administrator configured"
	case errors.Is(cause, ErrCredentialUnsuitable), errors.As(cause, &input):
		reason = "the credential's type, scope or reach is not accepted"
	case errors.Is(cause, ErrVersionFloor):
		reason = "the provider version is below the supported minimum"
	case errors.Is(cause, ErrDestinationID):
		reason = "the destination is not the one this target is bound to"
	case statusOf(cause) == http.StatusNotFound:
		reason = "the destination was not found or the credential lacks permission for it"
	case provider == EncryptedWebhookProvider:
		reason = "the receiver rejected the probe"
	default:
		reason = "the provider did not accept the test"
	}
	return refusedError{reason: reason, cause: cause}
}

// ConnectionDiagnosis is the cause of a refused connection test for the server
// log, which only the operator reads. Transport errors hide their own text, so
// the fixed-list reason stands in for it.
func ConnectionDiagnosis(err error) (string, bool) {
	var refused refusedError
	if errors.As(err, &refused) {
		return refused.cause.Error(), true
	}
	var unreachable unreachableError
	if errors.As(err, &unreachable) {
		reason := unreachable.reason
		var classified unreachableError
		if reason == "" && errors.As(ReceiverUnreachable(unreachable.cause), &classified) {
			reason = classified.reason
		}
		if errors.Is(unreachable.cause, ErrRedirectRefused) {
			reason = "it answered with a redirect, which is refused"
		}
		return reason + ": " + unreachable.cause.Error(), true
	}
	return "", false
}
