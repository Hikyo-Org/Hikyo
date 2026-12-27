package adapter

import "errors"

// ErrConnectionRefused marks a connection test a receiver or provider answered
// but did not pass. It is a refusal the caller can act on, not a server fault.
var ErrConnectionRefused = errors.New("connection test refused")

type refusedError struct {
	reason string
	cause  error
}

func (e refusedError) Error() string      { return ErrConnectionRefused.Error() + ": " + e.reason }
func (e refusedError) SafeDetail() string { return e.Error() }
func (e refusedError) Unwrap() []error    { return []error{ErrConnectionRefused, e.cause} }

// DetailedRefusals reports whether a failed connection test may say why. It may
// not where a project user chooses the address this server dials: a different
// answer per cause would let them probe the internal network. An AWS descriptor
// can name its own endpoints, so AWS counts as chosen.
func DetailedRefusals(provider Provider, origin string) bool {
	switch provider {
	case CloudflareProvider, EncryptedWebhookProvider:
		return true
	case GitHubActionsProvider:
		return origin == "https://api.github.com"
	default:
		return false
	}
}

// ConnectionRefusal names the failure of a connection test that reached for the
// provider, from a fixed list. Where a project user chose the origin every cause
// gets the same answer: not even a status or a refused credential shows. The
// cause stays in the chain for typed predicates and never reaches the caller.
func ConnectionRefusal(provider Provider, origin string, cause error) error {
	if !DetailedRefusals(provider, origin) {
		return unreachableError{cause: cause}
	}
	var transport safeTransportError
	var reason string
	switch {
	case errors.Is(cause, ErrReceiverUnreachable):
		return cause
	case errors.As(cause, &transport):
		return ReceiverUnreachable(cause)
	case errors.Is(cause, ErrAckForged):
		reason = "its acknowledgement failed verification; check the endpoint's acknowledgement key and pre-shared key"
	case errors.Is(cause, ErrProviderAuth) && provider == EncryptedWebhookProvider:
		reason = "the receiver refused the binding"
	case errors.Is(cause, ErrProviderAuth):
		reason = "the provider refused the credential"
	case errors.Is(cause, ErrRateLimited):
		reason = "the provider is rate limiting requests; try again later"
	case errors.Is(cause, ErrDestinationID):
		reason = "the destination is not the one this target is bound to"
	case provider == EncryptedWebhookProvider:
		reason = "the receiver rejected the probe"
	default:
		reason = "the provider did not accept the test"
	}
	return refusedError{reason: reason, cause: cause}
}
