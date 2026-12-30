package cli

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// A hint rewrites the refusal; it must not drop what had already committed.
func TestHintKeepsPartialCopy(t *testing.T) {
	err := (&Client{}).withHint(&partialCopyError{
		error:     &Error{Code: ExitNotFound, Err: errors.New("not found")},
		committed: apigen.CopyValuesResult{Findings: &[]apigen.ScanFinding{{Locator: "LOG_LEVEL"}}},
	}, "step up")
	var partial *partialCopyError
	var refusal *Error
	if !errors.As(err, &partial) || partial.committed.Findings == nil ||
		!errors.As(err, &refusal) || refusal.Code != ExitNotFound || err.Error() != "not found\nhint: step up" {
		t.Fatalf("hinted error = %#v (%v)", err, err)
	}
}
