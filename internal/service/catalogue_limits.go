package service

import (
	"fmt"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// ErrKeyCapacity is the one structural bound whose refusal names itself on the
// wire: its callers hold definitions-edit and can already count the keys.
var ErrKeyCapacity = fmt.Errorf("%w: project key capacity", domain.ErrLimitExceeded)

func checkProjectKeyGrowth(current, next int64, configuredLimit int) error {
	limit := config.EffectiveDefaultKeysPerProject(configuredLimit)
	if limit < 1 || limit > config.MaxKeysPerProjectCeiling {
		return fmt.Errorf("%w: invalid project key limit", domain.ErrInvalid)
	}
	// Reductions and edits remain possible after an operator lowers the cap.
	if next > int64(limit) && next > current {
		detail := fmt.Sprintf("this project allows at most %d keys (effective project key capacity, set by HIKYO_DEFAULT_KEYS_PER_PROJECT or `hikyo project capacity set`, never above HIKYO_MAX_KEYS_PER_PROJECT)", limit)
		return &detailErr{detail: detail, err: fmt.Errorf("%w: %s", ErrKeyCapacity, detail)}
	}
	return nil
}

// checkResolvedCells uses division so even an unexpected large count cannot
// overflow the multiplication. Call under the same project lock as the write.
func checkResolvedCells(keys, environments int64) error {
	if environments > 0 && keys > MaxResolvedCells/environments {
		return definitionLimit("project environments times declared keys must not exceed %d resolved cells", MaxResolvedCells)
	}
	return nil
}
