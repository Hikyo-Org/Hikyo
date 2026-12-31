package server

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

type safeDetailError struct{ error }

func (safeDetailError) SafeDetail() string { return "named bound" }
func (e safeDetailError) Unwrap() error    { return e.error }

func TestOnlyTheKeyCapacityBoundCarriesItsDetail(t *testing.T) {
	capacity := safeDetailError{fmt.Errorf("%w: x", service.ErrKeyCapacity)}
	if got := wireErrorFor(capacity).body(capacity); got.Error.Detail == nil || *got.Error.Detail != "named bound" {
		t.Errorf("key capacity detail = %v", got.Error.Detail)
	}
	other := safeDetailError{errors.Join(domain.ErrLimitExceeded)}
	if got := wireErrorFor(other).body(other); got.Error.Detail != nil {
		t.Errorf("other bound detail = %q", *got.Error.Detail)
	}
}
