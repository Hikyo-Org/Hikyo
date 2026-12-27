package upgradegate_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// Both steps the failed schema write prints, run once each (#1814): repeat with
// the new release, and go back to the previous one on the copy taken before.
// The fixture loses the run at the write boundary, before any SQL.
func TestFailedSchemaWriteStepsWork(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedRouteFixture(t, engine, time.Now().Add(24*time.Hour), false, false)
			copied := upgradegate.CopyStoreForTest(t, x.cfg)
			accepted := x.request
			accepted.Evidence = x.evidence(t)

			err := upgradegate.FailSignedGateFixtureAtWriteStarted(t, accepted, x.b.Material.Compatibility)
			if err == nil {
				t.Fatal("schema write did not fail")
			}
			for _, want := range []string{"schema write did not complete", "Do not start Hikyo " + x.a.Identity.Version, "repeat the same step", "database copy made before the upgrade", "HIKYO_UPGRADE_STATE_DIR", "and start Hikyo " + x.a.Identity.Version, "open an issue"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("failure does not say %q: %v", want, err)
				}
			}
			if engine == releaseidentity.Postgres {
				dsn, parseErr := url.Parse(x.cfg.DSN)
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				password, _ := dsn.User.Password()
				if strings.Contains(err.Error(), x.cfg.DSN) || password != "" && strings.Contains(err.Error(), ":"+password+"@") {
					t.Fatalf("failure prints the DSN: %v", err)
				}
			}

			repeated, err := upgradegate.RunSignedGateProcessFixture(t, accepted, x.b.Material.Compatibility)
			if err != nil || !repeated.Admission.Valid() || repeated.State.Applied.Release != x.b.Identity {
				t.Fatalf("repeating the step: %v", err)
			}

			previous := x.request
			previous.Store, previous.BundleDirectory, previous.Target = copied, x.installedBundle, x.a.Identity
			previous.Evidence, previous.Ciphertext, previous.Operator = backupreceipt.EvidenceMaterial{}, nil, backupreceipt.PinnedOperator{}
			back, err := upgradegate.RunSignedGateProcessFixture(t, previous, x.installedReleases[0].Material.Compatibility)
			if err != nil || !back.Admission.Valid() || back.State.Applied.Release != x.a.Identity {
				t.Fatalf("previous release on the copy: %v", err)
			}
		})
	}
}
