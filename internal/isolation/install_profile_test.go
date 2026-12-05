package isolation

import (
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A database migrated before any root key exists is a new install, and boot
// reads that on both engines.
func TestInstallProfileOfANewDatabase(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *store.DB{"sqlite": openSQLite, "postgres": openPostgres} {
		t.Run(name, func(t *testing.T) {
			got, err := open(t).InstallProfile(t.Context())
			if err != nil || !got.Fresh || time.Since(got.RecordedAt).Abs() > time.Hour {
				t.Fatalf("InstallProfile = %+v, %v", got, err)
			}
		})
	}
}
