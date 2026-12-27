package upgradegate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

var errRefusedInput = errors.New("HIKYO_EXTERNAL_ORIGIN must use a hostname")

func refuseConfiguration(context.Context, *upgrade.CandidateConfiguration, map[string]string) error {
	return errRefusedInput
}

func TestRefusedFirstStartWritesNothingAndBootsOnceCorrected(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, claim, verify := signedFreshGate(t, engine)
			request.Mode, request.AllowMigrations = Boot, true
			request.CheckConfiguration = refuseConfiguration
			for range 2 {
				if _, err := run(t.Context(), request, claim, upgrade.Production, verify); !errors.Is(err, errRefusedInput) {
					t.Fatalf("refusal lost its reason: %v", err)
				}
				if _, err := upgrade.InspectControl(t.Context(), request.Store); !errors.Is(err, upgrade.ErrAbsent) {
					t.Fatalf("refused first start wrote control state: %v", err)
				}
			}
			if engine == releaseidentity.SQLite {
				if info, err := os.Stat(request.Store.Path); err == nil && info.Size() != 0 {
					t.Fatal("refused first start wrote the SQLite file")
				}
			}
			request.CheckConfiguration = nil
			booted, err := run(t.Context(), request, claim, upgrade.Production, verify)
			if err != nil || !booted.Admission.Valid() {
				t.Fatalf("corrected first start: %v", err)
			}
		})
	}
}

// `hikyo admin create`, a restore or an import can write before the first healthy
// start: a refusal there must neither remove nor adopt what is stored.
func TestRefusedFirstStartKeepsStoredAdministrator(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, claim, verify := signedFreshGate(t, engine)
			if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err != nil {
				t.Fatal(err)
			}
			driver, dsn := "pgx", request.Store.DSN
			if engine == releaseidentity.SQLite {
				driver, dsn = "sqlite", request.Store.Path
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.ExecContext(t.Context(), "INSERT INTO principals(id,kind,created_at) VALUES('usr_first','human','2026-09-05T00:00:00Z')"); err != nil {
				t.Fatal(err)
			}
			before, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil {
				t.Fatal(err)
			}
			request.Mode, request.AllowMigrations = Boot, true
			for _, check := range []ConfigurationCheck{refuseConfiguration, nil} {
				request.CheckConfiguration = check
				// Today's genesis checks refuse a populated first install either way.
				if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err == nil {
					t.Fatal("populated first install admitted")
				}
				after, err := upgrade.InspectControl(t.Context(), request.Store)
				if err != nil || after.Pending.Phase != before.Pending.Phase || after.Generation != before.Generation {
					t.Fatalf("refusal changed state: %+v %v", after.Pending, err)
				}
				var count int
				if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM principals WHERE id='usr_first'").Scan(&count); err != nil || count != 1 {
					t.Fatalf("administrator lost: %d %v", count, err)
				}
			}
		})
	}
}

func TestNeverStartedCoversOnlyAnUntouchedFirstHop(t *testing.T) {
	t.Parallel()
	fresh := releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}
	release := releaseidentity.Source{Release: releaseidentity.Identity{Version: "1.0.1"}}
	legacy := releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}
	first := func() upgrade.State {
		return upgrade.State{Applied: fresh, Pending: &upgrade.Operation{Kind: upgrade.UpgradeOperation, Source: fresh}}
	}
	if !NeverStarted(first()) {
		t.Fatal("first hop from an empty datastore not recognised")
	}
	for name, change := range map[string]func(*upgrade.State){
		"no operation":       func(s *upgrade.State) { s.Pending = nil },
		"released":           func(s *upgrade.State) { s.Applied = release },
		"released source":    func(s *upgrade.State) { s.Pending.Source = release },
		"legacy":             func(s *upgrade.State) { s.Applied, s.Pending.Source = legacy, legacy },
		"later hop":          func(s *upgrade.State) { s.Pending.Hop = 1 },
		"restored":           func(s *upgrade.State) { s.Pending.Invalidated = true },
		"restore epoch":      func(s *upgrade.State) { s.RestoreEpoch = 1 },
		"recovery operation": func(s *upgrade.State) { s.Pending.Kind = upgrade.RecoveryOperation },
	} {
		state := first()
		change(&state)
		if NeverStarted(state) {
			t.Errorf("%s treated as never started", name)
		}
	}
	if !errors.Is(ErrNeverStarted, ErrRestoreRequired) || strings.Contains(ErrNeverStarted.Error(), "rm ") {
		t.Fatal("never-started refusal must stay a restore refusal and carry no delete command")
	}
}
