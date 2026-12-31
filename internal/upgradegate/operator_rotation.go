package upgradegate

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

type OperatorRotationRequest struct {
	// Package-private failure injection exercises actual durable journal boundaries.
	afterBoundary                      func(string) error
	Store                              upgrade.Config
	StateDirectory                     string
	NewPublicKey, Statement, Signature []byte
	// Only an explicit local CLI loads this escrow material. HTTP must never
	// construct an operator rotation request or read root-key custody files.
	LocalRecoveryRoot []byte
}

func RotateOperator(ctx context.Context, request OperatorRotationRequest) (upgrade.State, error) {
	root := bytes.Clone(request.LocalRecoveryRoot)
	defer crypto.Zero(root)
	f, err := openOperatorFile(ctx, request.StateDirectory, nil, false)
	if err != nil {
		return upgrade.State{}, err
	}
	defer f.close()
	// WithLock would leave an empty file at a wrong SQLite path.
	if _, err := upgrade.InspectControl(ctx, request.Store); err != nil {
		return upgrade.State{}, fmt.Errorf("read the installation in HIKYO_DB: %w", err)
	}
	var result upgrade.State
	err = upgrade.WithLock(ctx, request.Store, func(session *upgrade.Session) error {
		current, err := session.Read(ctx)
		if err != nil {
			return err
		}
		before := current
		committed := false
		if f.value.Journal != nil {
			before = f.value.Journal.Before
			committed = sameOperatorState(current, f.value.Journal.After)
			if !committed && !sameOperatorState(current, before) {
				return errors.New("operator rotation journal differs from database; admission remains blocked")
			}
		}
		if before.InstanceID != f.value.InstanceID {
			return errors.New("operator rotation installation authority mismatch")
		}
		pin, err := backupreceipt.PinOperator(before.InstanceID, f.value.PublicKey)
		if err != nil {
			return err
		}
		statement, err := backupreceipt.ParseRotation(request.Statement)
		if err != nil {
			return err
		}
		if before.RestoreEpoch < f.value.EpochFloor && statement.Mode != backupreceipt.LocalBreakGlass {
			return errors.New("historical restore requires explicit local root-escrow break-glass")
		}
		strongest := statement.MaxKnownCredentialEpoch
		if !committed {
			strongest, err = session.OperatorCredentialEpoch(ctx, before)
			if err != nil {
				return err
			}
		}
		if !committed {
			strongest = max(strongest, f.value.EpochFloor)
		}
		live, err := rotationSource(before, request.Store.Engine)
		if err != nil {
			return err
		}
		transition, err := backupreceipt.VerifyKeyTransition(pin, request.NewPublicKey, request.Statement, request.Signature, backupreceipt.RotationSource{Live: live, MaxKnownCredentialEpoch: strongest}, time.Now().UTC())
		if err != nil {
			return err
		}
		if transition.RequiresLocalRecovery() {
			if len(root) != crypto.KeySize {
				return errors.New("local break-glass requires explicit root escrow custody")
			}
			if err := session.VerifyOperatorRoot(ctx, current, root); err != nil {
				return err
			}
		} else if len(root) != 0 {
			return errors.New("root escrow is only accepted for explicit local break-glass")
		}
		// A fresh authenticated request may replace only an uncommitted journal
		// whose complete DB authority still equals Before. This lets operators
		// reissue a stale statement after ordinary credentials advanced during a
		// crash, without deleting custody or reviving an obsolete signer.
		replace := f.value.Journal != nil && f.value.Journal.Digest != transition.Digest()
		if replace && committed {
			return errors.New("a committed operator rotation must resume its exact signed request")
		}
		if f.value.Journal == nil || replace {
			if f.value.Journal == nil && current.RestoreEpoch >= f.value.EpochFloor {
				if err := f.value.check(current); err != nil {
					return err
				}
			}
			after, err := session.PlanOperatorRotation(ctx, before, strongest)
			if err != nil {
				return err
			}
			err = session.ApplyJournaledOperatorRotation(ctx, before, after, strongest, func() error {
				f.value.Journal = &operatorJournal{Digest: transition.Digest(), Before: before, After: after, PublicKey: request.NewPublicKey}
				if err := f.save(); err != nil {
					return err
				}
				if request.afterBoundary != nil {
					return request.afterBoundary("journal-durable")
				}
				return nil
			})
			if err != nil {
				return err
			}
			current = after
		}
		j := f.value.Journal
		if sameOperatorState(current, j.Before) {
			if err := session.ApplyOperatorRotation(ctx, j.Before, j.After, strongest); err != nil {
				return err
			}
		} else if !sameOperatorState(current, j.After) {
			return errors.New("operator rotation journal differs from database; admission remains blocked")
		}

		if request.afterBoundary != nil {
			if err := request.afterBoundary("database-committed"); err != nil {
				return err
			}
		}
		result = j.After
		f.value.PublicKey = j.PublicKey
		f.value.EpochFloor = j.After.RestoreEpoch
		f.value.Journal = nil
		return f.save()
	})
	if err != nil {
		return upgrade.State{}, err
	}
	return result, nil
}

// rotationSource is the installation that a rotation changes. Before the first healthy
// start there is no applied release, and no statement can be valid.
func rotationSource(state upgrade.State, engine releaseidentity.Engine) (backupreceipt.LiveSource, error) {
	if !state.Applied.IsRelease() {
		return backupreceipt.LiveSource{}, errors.New("the operator key can be rotated only after the installation has started healthy once")
	}
	incarnation, err := state.RecoveryIncarnation.MarshalText()
	if err != nil {
		return backupreceipt.LiveSource{}, err
	}
	live := backupreceipt.LiveSource{InstanceID: state.InstanceID, Engine: engine, Source: state.Applied, SourceSchemaSHA256: state.SchemaDigest, MigrationSHA256: state.MigrationDigest, RestoreEpoch: state.RestoreEpoch, RecoveryIncarnation: backupreceipt.Nonce(incarnation), Generation: state.Generation}
	return live, live.Validate()
}

// DraftOperatorRotation fills in the statement for a rotation to newPublicKey with the
// values that RotateOperator compares, unsigned. It changes neither the database nor
// the custody.
func DraftOperatorRotation(ctx context.Context, store upgrade.Config, stateDirectory string, newPublicKey []byte, mode backupreceipt.RotationMode) ([]byte, error) {
	f, err := openOperatorFile(ctx, stateDirectory, nil, false)
	if err != nil {
		return nil, err
	}
	defer f.close()
	// WithLock would leave an empty file at a wrong SQLite path.
	if _, err := upgrade.InspectControl(ctx, store); err != nil {
		return nil, fmt.Errorf("read the installation in HIKYO_DB: %w", err)
	}
	var draft backupreceipt.Rotation
	err = upgrade.WithLock(ctx, store, func(session *upgrade.Session) error {
		state, err := session.Read(ctx)
		if err != nil {
			return err
		}
		custody := f.value
		if state.InstanceID != custody.InstanceID {
			return errors.New("operator rotation installation authority mismatch")
		}
		if custody.Journal != nil {
			if sameOperatorState(state, custody.Journal.After) {
				return errors.New("an operator rotation is unfinished: run the same rotate command again, with the statement that it already has")
			}
			if !sameOperatorState(state, custody.Journal.Before) {
				return errors.New("operator rotation journal differs from database; admission remains blocked")
			}
			// RotateOperator lets a fresh statement replace one that changed nothing yet.
			custody.Journal = nil
		}
		if err := custody.check(state); errors.Is(err, ErrBeforeOperatorRotation) {
			if mode != backupreceipt.LocalBreakGlass {
				return errors.New("historical restore requires explicit local root-escrow break-glass")
			}
		} else if err != nil {
			return err
		}
		current, err := custody.pin(state.InstanceID)
		if err != nil {
			return err
		}
		next, err := backupreceipt.PinOperator(state.InstanceID, newPublicKey)
		if err != nil {
			return err
		}
		if next.KeyID() == current.KeyID() {
			return errors.New("the installation already uses this operator key")
		}
		strongest, err := session.OperatorCredentialEpoch(ctx, state)
		if err != nil {
			return err
		}
		strongest = max(strongest, custody.EpochFloor)
		live, err := rotationSource(state, store.Engine)
		if err != nil {
			return err
		}
		draft = backupreceipt.Rotation{Format: backupreceipt.RotationFormat, Mode: mode, InstanceID: state.InstanceID, RecoveryIncarnation: live.RecoveryIncarnation, RestoreEpoch: state.RestoreEpoch, MaxKnownCredentialEpoch: strongest, NextEpoch: strongest + 1, CurrentKeyID: current.KeyID(), NewKeyID: next.KeyID(), IssuedAt: time.Now().UTC().Truncate(time.Second)}
		return draft.Validate()
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(draft, jsonwire.Stable, jsontext.WithIndent("  "))
}

func sameOperatorState(a, b upgrade.State) bool {
	left, leftErr := json.Marshal(a, jsonwire.Stable)
	right, rightErr := json.Marshal(b, jsonwire.Stable)
	// Two states that cannot be encoded must never compare equal.
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

// InstalledOperator reads public installation custody for local export/drill.
// It never bootstraps a missing pin from an archive or from supplied evidence.
func InstalledOperator(ctx context.Context, directory, instance string, configured []byte) (backupreceipt.PinnedOperator, error) {
	f, err := openOperatorFile(ctx, directory, configured, false)
	if err != nil {
		return backupreceipt.PinnedOperator{}, err
	}
	defer f.close()
	if f.value.InstanceID == "" {
		return backupreceipt.PinnedOperator{}, ErrOperatorUnbound
	}
	return f.value.pin(instance)
}

// InstallLegacyOperator establishes the initial public pin only after local
// tooling authenticates a pre-ledger source against the signed genesis catalog.
// It cannot replace existing custody or authorize a key transition.
func InstallLegacyOperator(ctx context.Context, directory, instance string, public []byte, epoch int64) (backupreceipt.PinnedOperator, error) {
	if epoch < 0 {
		return backupreceipt.PinnedOperator{}, errors.New("invalid legacy installation epoch")
	}
	if _, err := backupreceipt.PinOperator(instance, public); err != nil {
		return backupreceipt.PinnedOperator{}, err
	}
	f, err := openOperatorFile(ctx, directory, public, true)
	if err != nil {
		return backupreceipt.PinnedOperator{}, err
	}
	defer f.close()
	pin, err := f.value.pin(instance)
	if err != nil {
		return backupreceipt.PinnedOperator{}, err
	}
	if f.value.InstanceID == "" {
		f.value.InstanceID = instance
		f.value.EpochFloor = epoch
		if err := f.save(); err != nil {
			return backupreceipt.PinnedOperator{}, err
		}
	}
	if epoch < f.value.EpochFloor {
		return backupreceipt.PinnedOperator{}, errors.New("legacy source predates installed operator epoch")
	}
	return pin, nil
}

// OperatorCustody is valid only inside WithInstalledOperator. It contains only
// public authority; callers must authenticate the actual source independently.
type OperatorCustody struct {
	file      *operatorFile
	directory string
	active    *bool
}

// CheckInstallation refuses the database or archive of another installation. It
// leaves out the epoch floor: an archive from before an operator key rotation can
// still be restored, and then needs a local rotation.
func (c OperatorCustody) CheckInstallation(instance string) error {
	if c.file == nil || c.active == nil || !*c.active {
		return errors.New("operator custody operation expired")
	}
	_, err := c.file.value.pin(instance)
	return err
}

func (c OperatorCustody) CheckSource(instance string, epoch int64) error {
	if err := c.CheckInstallation(instance); err != nil {
		return err
	}
	if epoch < c.file.value.EpochFloor {
		return errors.New("source predates durable operator epoch floor")
	}
	return nil
}
func (c OperatorCustody) Check(state upgrade.State) error {
	if err := state.Validate(); err != nil {
		return err
	}
	if err := c.CheckInstallation(state.InstanceID); err != nil {
		return err
	}
	return c.file.value.check(state)
}

// WithInstalledOperator holds public installation custody before the caller
// acquires datastore exclusion. Backup and reconciliation need no root escrow,
// but cannot bypass a pending journal, configured pin or external epoch floor.
func WithInstalledOperator(ctx context.Context, directory string, configured []byte, fn func(OperatorCustody) error) error {
	return WithInstalledOperatorOwnedBy(ctx, directory, os.Geteuid(), configured, fn)
}

// WithInstalledOperatorOwnedBy is WithInstalledOperator for custody owned by another
// user, such as the service account read by the root native rollback. It only reads,
// and it holds nothing when that user's lock file is missing.
func WithInstalledOperatorOwnedBy(ctx context.Context, directory string, owner int, configured []byte, fn func(OperatorCustody) error) error {
	if fn == nil {
		return errors.New("missing operator custody operation")
	}
	f, err := openOperatorFileOwnedBy(ctx, directory, owner, configured, false)
	if err != nil {
		return err
	}
	defer f.close()
	if f.value.InstanceID == "" {
		return ErrOperatorUnbound
	}
	if _, err := f.value.pin(f.value.InstanceID); err != nil {
		return err
	}
	active := true
	defer func() { active = false }()
	return fn(OperatorCustody{file: f, directory: directory, active: &active})
}
