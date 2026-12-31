package upgradegate

import (
	"bytes"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

func operatorRotationFixture(t *testing.T, engine releaseidentity.Engine) (Request, []byte, func() error, upgrade.State, *trustfixture.Fixture, *trustfixture.Fixture) {
	t.Helper()
	request, claim, verify := signedFreshGate(t, engine)
	prior, next := trustfixture.New(t), trustfixture.New(t)
	request.StateDirectory = t.TempDir()
	if err := os.Chmod(request.StateDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	request.InitialOperatorPublicKey = prior.PrimaryPublic
	request.Mode = Boot
	request.AllowMigrations = true
	runGate := func() error { _, err := run(t.Context(), request, claim, upgrade.Production, verify); return err }
	if err := runGate(); err != nil {
		t.Fatal(err)
	}
	state, err := upgrade.InspectControl(t.Context(), request.Store)
	if err != nil {
		t.Fatal(err)
	}
	return request, claim, runGate, state, prior, next
}
func rotationRequest(t *testing.T, request Request, state upgrade.State, prior, next *trustfixture.Fixture, mode backupreceipt.RotationMode) OperatorRotationRequest {
	t.Helper()
	oldPin, err := backupreceipt.PinOperator(state.InstanceID, prior.PrimaryPublic)
	if err != nil {
		t.Fatal(err)
	}
	newPin, err := backupreceipt.PinOperator(state.InstanceID, next.PrimaryPublic)
	if err != nil {
		t.Fatal(err)
	}
	var strongest int64
	err = upgrade.WithLock(t.Context(), request.Store, func(session *upgrade.Session) error {
		var err error
		strongest, err = session.OperatorCredentialEpoch(t.Context(), state)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	incarnation, _ := state.RecoveryIncarnation.MarshalText()
	rotation := backupreceipt.Rotation{Format: backupreceipt.RotationFormat, Mode: mode, InstanceID: state.InstanceID, RecoveryIncarnation: backupreceipt.Nonce(incarnation), RestoreEpoch: state.RestoreEpoch, MaxKnownCredentialEpoch: strongest, NextEpoch: strongest + 1, CurrentKeyID: oldPin.KeyID(), NewKeyID: newPin.KeyID(), IssuedAt: time.Now().UTC().Truncate(time.Second)}
	raw, err := json.Marshal(rotation, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	signer := prior.PrimarySigner
	if mode == backupreceipt.LocalBreakGlass {
		signer = next.PrimarySigner
	}
	return OperatorRotationRequest{Store: request.Store, StateDirectory: request.StateDirectory, NewPublicKey: next.PrimaryPublic, Statement: raw, Signature: trustfixture.Sign(t, signer, raw)}
}

// RotateSignedGateFixtureOperator replaces the fixture's operator key, which invalidates the finished operation.
func RotateSignedGateFixtureOperator(t *testing.T, request Request, state upgrade.State, prior, next *trustfixture.Fixture) (upgrade.State, error) {
	t.Helper()
	return RotateOperator(t.Context(), rotationRequest(t, request, state, prior, next, backupreceipt.PriorKeyRotation))
}

func TestOperatorInstallationPinPersistsWithoutBackupEvidence(t *testing.T) {
	t.Parallel()
	req, _, restart, state, prior, next := operatorRotationFixture(t, releaseidentity.SQLite)
	if err := restart(); err != nil {
		t.Fatal(err)
	}
	if _, err := InstalledOperator(t.Context(), req.StateDirectory, state.InstanceID, next.PrimaryPublic); err == nil {
		t.Fatal("configured replacement accepted")
	}
	if _, err := InstalledOperator(t.Context(), req.StateDirectory, "other-instance", prior.PrimaryPublic); err == nil {
		t.Fatal("different instance accepted")
	}
	if err := os.Remove(filepath.Join(req.StateDirectory, operatorCustodyName)); err != nil {
		t.Fatal(err)
	}
	if err := restart(); err == nil {
		t.Fatal("missing installation pin recreated for existing database")
	}
}
func TestOperatorRotationPriorKeyAndLocalEscrow(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			req, _, restart, before, prior, next := operatorRotationFixture(t, engine)
			rotation := rotationRequest(t, req, before, prior, next, backupreceipt.PriorKeyRotation)
			forged := rotation
			forged.Signature = trustfixture.Sign(t, next.PrimarySigner, rotation.Statement)
			if _, err := RotateOperator(t.Context(), forged); err == nil {
				t.Fatal("new-key-only prior rotation accepted")
			}
			after, err := RotateOperator(t.Context(), rotation)
			if err != nil {
				t.Fatal(err)
			}
			if after.RestoreEpoch <= before.RestoreEpoch || after.Generation != before.Generation+1 || !after.Pending.Invalidated || !after.Maintenance || after.RecoveryIncarnation == before.RecoveryIncarnation {
				t.Fatal("rotation did not invalidate authority")
			}
			if err := restart(); err == nil {
				t.Fatal("old configured pin admitted")
			}
			if _, err := InstalledOperator(t.Context(), req.StateDirectory, before.InstanceID, next.PrimaryPublic); err != nil {
				t.Fatal(err)
			}
			if _, err := RotateOperator(t.Context(), rotation); err == nil {
				t.Fatal("rotation replay accepted")
			}
			breakglass := rotationRequest(t, req, after, next, prior, backupreceipt.LocalBreakGlass)
			if _, err := RotateOperator(t.Context(), breakglass); err == nil {
				t.Fatal("breakglass without escrow accepted")
			}
			breakglass.LocalRecoveryRoot = bytes.Repeat([]byte{19}, 32)
			if _, err := RotateOperator(t.Context(), breakglass); err == nil {
				t.Fatal("breakglass with wrong escrow accepted")
			}
			breakglass.LocalRecoveryRoot = bytes.Clone(req.RootKey)
			if _, err := RotateOperator(t.Context(), breakglass); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The draft holds what the rotation compares, so the prior key only has to sign it.
func TestDraftOperatorRotation(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			req, _, restart, before, prior, next := operatorRotationFixture(t, engine)
			custody := func() []byte {
				raw, err := os.ReadFile(filepath.Join(req.StateDirectory, operatorCustodyName))
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			pinned := custody()
			// The strongest known credential decides the next epoch, not the restore epoch.
			db, err := sql.Open(map[releaseidentity.Engine]string{releaseidentity.SQLite: "sqlite", releaseidentity.Postgres: "pgx"}[engine], req.Store.Path+req.Store.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			credentials := func(epoch int64) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), `UPDATE auth_instance_state SET credential_epoch=$1 WHERE id=1`, epoch); err != nil {
					t.Fatal(err)
				}
			}
			credentials(9)
			draft := func(public []byte, mode backupreceipt.RotationMode) ([]byte, error) {
				return DraftOperatorRotation(t.Context(), req.Store, req.StateDirectory, public, mode)
			}
			if _, err := draft(prior.PrimaryPublic, backupreceipt.PriorKeyRotation); err == nil || !strings.Contains(err.Error(), "already uses this operator key") {
				t.Fatalf("draft for the same key: %v", err)
			}
			// refused asks for a draft over the given custody, which it then puts back.
			refused := func(custody []byte, want string) {
				t.Helper()
				path := filepath.Join(req.StateDirectory, operatorCustodyName)
				kept, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, custody, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := draft(next.PrimaryPublic, backupreceipt.PriorKeyRotation); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("draft over other custody: %v, want %q", err, want)
				}
				if err := os.WriteFile(path, kept, 0600); err != nil {
					t.Fatal(err)
				}
			}
			refused(bytes.ReplaceAll(pinned, []byte(before.InstanceID), []byte("ins_"+strings.Repeat("0", 32))), "installation authority mismatch")
			first, err := draft(next.PrimaryPublic, backupreceipt.PriorKeyRotation)
			if err != nil {
				t.Fatal(err)
			}
			after, err := upgrade.InspectControl(t.Context(), req.Store)
			if err != nil || !sameOperatorState(before, after) || !bytes.Equal(pinned, custody()) {
				t.Fatalf("the draft changed the installation: %v", err)
			}
			if err := restart(); err != nil {
				t.Fatalf("the installation does not start after a draft: %v", err)
			}
			var result upgrade.State
			rotate := func(statement []byte, boundary string) error {
				interrupted := errors.New("simulated process loss after durable boundary")
				var err error
				result, err = RotateOperator(t.Context(), OperatorRotationRequest{Store: req.Store, StateDirectory: req.StateDirectory, NewPublicKey: next.PrimaryPublic, Statement: statement, Signature: trustfixture.Sign(t, prior.PrimarySigner, statement),
					afterBoundary: func(reached string) error {
						if reached == boundary {
							return interrupted
						}
						return nil
					}})
				if boundary != "" && errors.Is(err, interrupted) {
					return nil
				}
				return err
			}
			// A rotation that stopped before it changed the database may start over with
			// a new statement. After that only the statement it has can finish it.
			if err := rotate(first, "journal-durable"); err != nil {
				t.Fatal(err)
			}
			refused(bytes.ReplaceAll(custody(), []byte(before.SchemaDigest), bytes.Repeat([]byte("a"), 64)), "journal differs from database")
			credentials(12)
			second, err := draft(next.PrimaryPublic, backupreceipt.PriorKeyRotation)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(first, second) {
				t.Fatal("the second statement is the first one again")
			}
			if err := rotate(second, "database-committed"); err != nil {
				t.Fatal(err)
			}
			if _, err := draft(next.PrimaryPublic, backupreceipt.PriorKeyRotation); err == nil || !strings.Contains(err.Error(), "run the same rotate command again") {
				t.Fatalf("draft during an unfinished rotation: %v", err)
			}
			if err := rotate(second, ""); err != nil || result.RestoreEpoch != 13 {
				t.Fatalf("epoch after the rotation: %d %v", result.RestoreEpoch, err)
			}
		})
	}
}

// No statement can rotate the key before the first healthy start, so none is written.
func TestDraftOperatorRotationNeedsAHealthyRelease(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			req, claim, verify := signedFreshGate(t, engine)
			prior, next := trustfixture.New(t), trustfixture.New(t)
			req.StateDirectory, req.InitialOperatorPublicKey = t.TempDir(), prior.PrimaryPublic
			if err := os.Chmod(req.StateDirectory, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := run(t.Context(), req, claim, upgrade.Production, verify); err != nil {
				t.Fatal(err)
			}
			state, err := upgrade.InspectControl(t.Context(), req.Store)
			if err != nil || state.Applied.IsRelease() {
				t.Fatalf("the installation is already healthy: %v", err)
			}
			_, draft := DraftOperatorRotation(t.Context(), req.Store, req.StateDirectory, next.PrimaryPublic, backupreceipt.PriorKeyRotation)
			_, rotate := RotateOperator(t.Context(), rotationRequest(t, req, state, prior, next, backupreceipt.PriorKeyRotation))
			for name, err := range map[string]error{"draft": draft, "rotation": rotate} {
				if err == nil || !strings.Contains(err.Error(), "started healthy once") {
					t.Errorf("%s before the first healthy start: %v", name, err)
				}
			}
		})
	}
}

// A wrong path stays empty, because a restore refuses a target that exists.
func TestOperatorRotationCreatesNoDatabase(t *testing.T) {
	t.Parallel()
	req, _, _, state, prior, next := operatorRotationFixture(t, releaseidentity.SQLite)
	request := rotationRequest(t, req, state, prior, next, backupreceipt.PriorKeyRotation)
	request.Store.Path = filepath.Join(t.TempDir(), "missing.db")
	_, draft := DraftOperatorRotation(t.Context(), request.Store, request.StateDirectory, next.PrimaryPublic, backupreceipt.PriorKeyRotation)
	_, rotate := RotateOperator(t.Context(), request)
	if !errors.Is(draft, upgrade.ErrAbsent) || !errors.Is(rotate, upgrade.ErrAbsent) {
		t.Fatalf("without a database: draft %v, rotation %v", draft, rotate)
	}
	if left, err := os.ReadDir(filepath.Dir(request.Store.Path)); err != nil || len(left) != 0 {
		t.Fatalf("the refused commands left files: %v %v", left, err)
	}
}

func TestOperatorRotationJournalCrashResume(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"journal-durable", "database-committed"} {
		t.Run(boundary, func(t *testing.T) {
			req, _, restart, before, prior, next := operatorRotationFixture(t, releaseidentity.SQLite)
			rotation := rotationRequest(t, req, before, prior, next, backupreceipt.PriorKeyRotation)
			interrupted := errors.New("simulated process loss after durable boundary")
			rotation.afterBoundary = func(reached string) error {
				if reached == boundary {
					return interrupted
				}
				return nil
			}
			if _, err := RotateOperator(t.Context(), rotation); !errors.Is(err, interrupted) {
				t.Fatalf("fault boundary did not run: %v", err)
			}
			file, err := openOperatorFile(t.Context(), req.StateDirectory, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if file.value.Journal == nil {
				file.close()
				t.Fatal("actual rotation did not preserve journal")
			}
			expected := file.value.Journal.After
			file.close()
			if err := restart(); err == nil || !strings.Contains(err.Error(), "rotation incomplete") {
				t.Fatalf("journal did not block boot: %v", err)
			}
			rotation.afterBoundary = nil
			after, err := RotateOperator(t.Context(), rotation)
			if err != nil {
				t.Fatal(err)
			}
			if !sameOperatorState(after, expected) {
				t.Fatal("retry minted different authority")
			}
		})
	}
}

func TestOperatorCustodyRejectsSymlinksAndUnsafeMode(t *testing.T) {
	t.Parallel()
	prior := trustfixture.New(t)
	for _, kind := range []string{"directory-mode", "file-symlink", "file-mode"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			file, err := openOperatorFile(t.Context(), dir, prior.PrimaryPublic, true)
			if err != nil {
				t.Fatal(err)
			}
			file.close()
			path := filepath.Join(dir, operatorCustodyName)
			switch kind {
			case "directory-mode":
				err = os.Chmod(dir, 0755)
			case "file-mode":
				err = os.Chmod(path, 0644)
			case "file-symlink":
				target := filepath.Join(t.TempDir(), "custody")
				err = os.Rename(path, target)
				if err == nil {
					err = os.Symlink(target, path)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			file, err = openOperatorFile(t.Context(), dir, prior.PrimaryPublic, false)
			if err == nil {
				file.close()
				t.Fatal("unsafe custody accepted")
			}
		})
	}
}

func TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			req, _, _, historical, retired, current := operatorRotationFixture(t, engine)
			first := rotationRequest(t, req, historical, retired, current, backupreceipt.PriorKeyRotation)
			rotated, err := RotateOperator(t.Context(), first)
			if err != nil {
				t.Fatal(err)
			}
			successor := trustfixture.New(t)
			second := rotationRequest(t, req, rotated, current, successor, backupreceipt.PriorKeyRotation)
			latest, err := RotateOperator(t.Context(), second)
			if err != nil {
				t.Fatal(err)
			}
			// Reproduce restore of the old control and credential snapshot. Existing
			// encrypted hierarchy remains identical, as in an archive from this instance.
			driver, dsn := "pgx", req.Store.DSN
			if engine == releaseidentity.SQLite {
				driver, dsn = "sqlite", req.Store.Path
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			incarnation, _ := historical.RecoveryIncarnation.MarshalText()
			pending, _ := json.Marshal(historical.Pending, jsonwire.Stable)
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(t.Context(), `UPDATE upgrade_control SET restore_epoch=$1,incarnation=$2,generation=$3,maintenance=0`, historical.RestoreEpoch, string(incarnation), historical.Generation); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(t.Context(), `UPDATE upgrade_pending SET operation_json=$1`, string(pending)); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(t.Context(), `UPDATE auth_instance_state SET credential_epoch=0,restore_epoch=0`); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			next := trustfixture.New(t)
			repair := rotationRequest(t, req, historical, successor, next, backupreceipt.LocalBreakGlass)
			statement, err := backupreceipt.ParseRotation(repair.Statement)
			if err != nil {
				t.Fatal(err)
			}
			statement.MaxKnownCredentialEpoch = latest.RestoreEpoch
			statement.NextEpoch = latest.RestoreEpoch + 1
			repair.Statement = trustfixture.JSON(t, statement)
			repair.Signature = trustfixture.Sign(t, next.PrimarySigner, repair.Statement)
			if _, err := RotateOperator(t.Context(), repair); err == nil {
				t.Fatal("historical restore recovered without local escrow")
			}
			repair.LocalRecoveryRoot = bytes.Clone(req.RootKey)
			result, err := RotateOperator(t.Context(), repair)
			if err != nil {
				t.Fatal(err)
			}
			if result.RestoreEpoch <= latest.RestoreEpoch || !result.Pending.Invalidated {
				t.Fatal("historical restore did not exceed external floor")
			}
			if _, err := InstalledOperator(t.Context(), req.StateDirectory, result.InstanceID, retired.PrimaryPublic); err == nil {
				t.Fatal("retired archive key became authoritative")
			}
		})
	}
}

func TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			req, _, _, before, prior, abandoned := operatorRotationFixture(t, engine)
			interrupted := rotationRequest(t, req, before, prior, abandoned, backupreceipt.PriorKeyRotation)
			loss := errors.New("process lost before DB commit")
			interrupted.afterBoundary = func(boundary string) error {
				if boundary == "journal-durable" {
					return loss
				}
				return nil
			}
			if _, err := RotateOperator(t.Context(), interrupted); !errors.Is(err, loss) {
				t.Fatal(err)
			}
			driver, dsn := "pgx", req.Store.DSN
			if engine == releaseidentity.SQLite {
				driver, dsn = "sqlite", req.Store.Path
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), `UPDATE auth_instance_state SET credential_epoch=9 WHERE id=1`); err != nil {
				db.Close()
				t.Fatal(err)
			}
			db.Close()
			interrupted.afterBoundary = nil
			if _, err := RotateOperator(t.Context(), interrupted); err == nil {
				t.Fatal("stale signed epoch accepted")
			}
			successor := trustfixture.New(t)
			replacement := rotationRequest(t, req, before, prior, successor, backupreceipt.PriorKeyRotation)
			result, err := RotateOperator(t.Context(), replacement)
			if err != nil {
				t.Fatal(err)
			}
			if result.RestoreEpoch != 10 {
				t.Fatal("replacement did not exceed newly observed credential stamp")
			}
			if _, err := InstalledOperator(t.Context(), req.StateDirectory, before.InstanceID, abandoned.PrimaryPublic); err == nil {
				t.Fatal("uncommitted proposed signer became authority")
			}
		})
	}
}

// The root native rollback reads custody the service account owns: only that exact
// owner passes, and any other user is still refused.
func TestInstalledOperatorOwnedByChecksTheNamedOwner(t *testing.T) {
	t.Parallel()
	prior := trustfixture.New(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := openOperatorFile(t.Context(), dir, prior.PrimaryPublic, true)
	if err != nil {
		t.Fatal(err)
	}
	file.close()
	noop := func(OperatorCustody) error { return nil }
	err = WithInstalledOperatorOwnedBy(t.Context(), dir, os.Geteuid()+1, prior.PrimaryPublic, noop)
	if err == nil || !strings.Contains(err.Error(), "requires owned") {
		t.Fatalf("custody owned by another user accepted: %v", err)
	}
	err = WithInstalledOperatorOwnedBy(t.Context(), dir, os.Geteuid(), prior.PrimaryPublic, noop)
	if err == nil || !strings.Contains(err.Error(), "not bound to an installation") {
		t.Fatalf("the named owner was refused at the ownership check: %v", err)
	}
}

// Root reads the custody the service account owns: the callback runs for that exact owner.
func TestInstalledOperatorOwnedByReadsAnotherOwnersCustody(t *testing.T) {
	t.Parallel()
	if os.Geteuid() != 0 {
		t.Skip("handing custody to another user requires root")
	}
	const service = 65534
	const instance = "ins_00000000000000000000000000000000"
	prior := trustfixture.New(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLegacyOperator(t.Context(), dir, instance, prior.PrimaryPublic, 0); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Join(dir, ".operator-custody.lock"), filepath.Join(dir, operatorCustodyName)} {
		if err := os.Chown(path, service, service); err != nil {
			t.Fatal(err)
		}
	}
	called := false
	err := WithInstalledOperatorOwnedBy(t.Context(), dir, service, prior.PrimaryPublic, func(custody OperatorCustody) error {
		called = true
		return custody.CheckSource(instance, 0)
	})
	if err != nil || !called {
		t.Fatalf("the service account's custody was refused: called=%t err=%v", called, err)
	}
	err = WithInstalledOperatorOwnedBy(t.Context(), dir, os.Geteuid(), prior.PrimaryPublic, func(OperatorCustody) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "requires owned") {
		t.Fatalf("custody owned by the service account accepted for root: %v", err)
	}
	// A copy put back without its lock file is read, and no root-owned lock is left behind.
	lock := filepath.Join(dir, ".operator-custody.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := WithInstalledOperatorOwnedBy(t.Context(), dir, service, prior.PrimaryPublic, func(OperatorCustody) error { return nil }); err != nil {
		t.Fatalf("custody without its lock file was refused: %v", err)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatal("root created the service account's lock file", err)
	}
}
