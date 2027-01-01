package isolation

import (
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A database migrated before any root key exists is a new install, and boot
// reads that on both engines.
func TestInstallProfileOfANewDatabase(t *testing.T) {
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			// The full gate: a template copy was migrated without a root key at all.
			got, err := openDistinct(engine)(t).InstallProfile(t.Context())
			if err != nil || !got.Fresh || time.Since(got.RecordedAt).Abs() > time.Hour {
				t.Fatalf("InstallProfile = %+v, %v", got, err)
			}
		})
	}
}
