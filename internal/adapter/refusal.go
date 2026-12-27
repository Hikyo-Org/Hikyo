package adapter

import (
	"errors"
	"net/http"
)

// ErrConnectionRefused marks a connection test a receiver or provider answered
// but did not pass. It is a refusal the caller can act on, not a server fault.
var ErrConnectionRefused = errors.New("connection test refused")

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

// ConnectionRefusal names the failure of a connection test that reached for the
// provider, from a fixed list. A transport failure is one plain answer with no
// address, DNS, port or certificate detail: the egress policy already blocks
// private addresses the operator did not allow, and this limits what a project
// user learns about an allowed one. The cause stays in the chain for typed
// predicates and the server log, and never reaches the caller.
func ConnectionRefusal(provider Provider, cause error) error {
	var (
		transport safeTransportError
		status    HTTPStatusError
		reason    string
	)
	switch {
	// The encrypted-webhook module names these itself, for its admin's origin.
	case errors.Is(cause, ErrReceiverUnreachable):
		return cause
	case errors.As(cause, &transport):
		return unreachableError{cause: cause}
	case errors.Is(cause, ErrAckForged):
		reason = "its acknowledgement failed verification; check the endpoint's acknowledgement key and pre-shared key"
	case errors.Is(cause, ErrProviderAuth) && provider == EncryptedWebhookProvider:
		reason = "the receiver refused the binding"
	case errors.Is(cause, ErrProviderAuth):
		reason = "the provider refused the credential"
	case errors.Is(cause, ErrRateLimited):
		reason = "the provider is rate limiting requests; try again later"
	case errors.Is(cause, ErrVersionFloor):
		reason = "the provider version is below the supported minimum"
	case errors.Is(cause, ErrDestinationID):
		reason = "the destination is not the one this target is bound to"
	case errors.As(cause, &status) && (status.HTTPStatus() == http.StatusNotFound || status.HTTPStatus() == http.StatusForbidden):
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
		return reason + ": " + unreachable.cause.Error(), true
	}
	return "", false
}
