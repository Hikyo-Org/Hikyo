package adapter

import (
	"errors"
	"time"
)

// RateLimitError is ErrRateLimited carrying the provider's retry deadline.
type RateLimitError struct{ At time.Time }

func (e *RateLimitError) Error() string      { return ErrRateLimited.Error() }
func (e *RateLimitError) Unwrap() error      { return ErrRateLimited }
func (e *RateLimitError) RetryAt() time.Time { return e.At }

// FailureCompletion keeps ledger truth: a definite refusal or rate limit did
// not land, so the prior state stands (releasing only a bare reservation);
// anything else may have landed and stays dispatched.
func FailureCompletion(prior LedgerState, definiteRefusal bool, err error) (Outcome, LedgerState) {
	if definiteRefusal || errors.Is(err, ErrRateLimited) {
		if prior == Reserved {
			return OutcomeFailure, ""
		}
		return OutcomeFailure, prior
	}
	return OutcomeUnknown, Dispatched
}
