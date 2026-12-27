package service

import (
	"errors"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/parameters"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// DraftVerdict is the advisory answer on one draft (schema-model ADR,
// "Validation timing"): it annotates and never blocks. It goes to the draft's
// owner only, and never carries the value or a fragment of it.
type DraftVerdict struct {
	Valid bool
	// ValidationDeferred reports a config template whose final schema check
	// runs at delivery with the caller's parameters.
	ValidationDeferred bool
	// Problem is why publish would refuse the draft today. Empty when Valid.
	Problem string
}

// draftVerdict judges a draft as publish would. value is the normalized
// plaintext, ignored for an unset. A nil declarations map means the caller has
// not proved it may learn this environment's parameters: a config template is
// then left unjudged rather than answered from them.
func draftVerdict(key store.CatalogueKey, rules schema.PresenceRules, envID string,
	operation store.PendingOperation, value string, declarations map[string]string) (DraftVerdict, error) {
	var err error
	switch {
	case operation == store.PendingUnset:
		if rules.Required.Covers(envID) {
			err = invalidDetail("key %q is `required_in` environment %s and resolves to absent: publish is vetoed", key.Name, envID)
		}
	default:
		unjudged := declarations == nil && key.Classification == string(schema.Config) && strings.Contains(value, "${")
		if err = checkNotForbidden(key, rules, envID); err == nil && unjudged {
			return DraftVerdict{Valid: true, ValidationDeferred: true}, nil
		} else if err == nil {
			err = validateValueWithParameters(key, value, declarations)
			var refusal *schemaRefusal
			switch {
			case errors.As(err, &refusal):
				err = invalidDetail("%s", refusal.valueFree)
			// Any other template failure can quote a parameter name from the value.
			case err != nil && len(value) <= schema.MaxValueBytes && strings.Contains(value, "${") && len(declarations) > 0 && key.Classification == string(schema.Config):
				err = invalidDetail("value for %q is not a valid template for this environment's parameters", key.Name)
			}
		}
	}
	if err != nil {
		var detail interface{ SafeDetail() string }
		if !errors.As(err, &detail) {
			return DraftVerdict{}, err
		}
		return DraftVerdict{Problem: detail.SafeDetail()}, nil
	}
	out := DraftVerdict{Valid: true}
	if operation == store.PendingSet && key.Classification == string(schema.Config) && len(declarations) > 0 {
		refs, err := parameters.References(value)
		out.ValidationDeferred = err == nil && len(refs) > 0
	}
	return out, nil
}
