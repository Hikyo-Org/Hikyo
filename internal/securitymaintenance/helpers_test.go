package securitymaintenance

import (
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

// Select chooses the newest nonwithdrawn target covering every applicable
// advisory at the configured severity, or failing that the one fixing the most,
// because a remaining unfixed advisory must not hold back a critical fix.
// Artifact and route verification remain mandatory in the driver.
func Select(c Catalog, installed releaseidentity.Identity, platform string, p Policy, now time.Time) (Decision, error) {
	return selectForDelivery(c, installed, "", platform, p, now, false)
}

func NewStore(directory string) (*Store, error) { return NewStoreOnVolume(directory, "") }
