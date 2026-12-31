package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// The policy compared here is the effective owner policy, never the bootstrap
// field: config.LoadBootstrap blanks owner settings into ManagedInputs, so
// Config.BackupRecipients is empty in a production server process, and a value
// set or changed after adoption lives only in the managed configuration.
// Both callers resolve it through resolveCandidateConfiguration, which is the
// code that builds the configuration an export runs under.
//
// requireCustodyMatchesBackupPolicy stops an automatic or unattended upgrade
// that would retain a classical archive on an install that asked for hybrid
// backups. Both flows export to the custody vault's own recipient, which
// enrollment always mints as X25519, and keep the full-data archive: a
// recorded copy would open to a classical key alone (migration E-10). The
// refusal precedes any export. Installs without a hybrid policy are untouched.
func requireCustodyMatchesBackupPolicy(configured []string, custodyRecipient string) error {
	if !backup.AnyHybridRecipient(configured) || backup.IsHybridRecipient(custodyRecipient) {
		return nil
	}
	return ErrHybridPolicyClassicalCustody
}

// ErrHybridPolicyClassicalCustody is the refusal described above.
var ErrHybridPolicyClassicalCustody = errors.New("HIKYO_BACKUP_RECIPIENTS selects hybrid post-quantum backups, but the automatic upgrade custody identity is X25519 and would export, and retain, a classical archive of this data; refusing before any backup. Use the manual upgrade route with a hybrid recipient and a separately held hybrid identity: hikyo backup upgrade-export --recipient <hybrid recipient>, then the operator hikyo backup upgrade-drill --identity-file <hybrid identity> (see Backup and restore: Hybrid post-quantum recipients)")

// automaticPolicyCheck is the configuration check `sudo hikyo upgrade` runs over
// the source's stored managed configuration. An adopted instance's policy is
// the stored HIKYO_BACKUP_RECIPIENTS value, read through the prepared managed
// bundle exactly as the server reads it; an environment line is stale there.
// An instance with no stored configuration yet runs on its environment seed.
// It also refuses a container that is too small: the service starts only after
// the migration, where its refusal to serve would be recorded as a failed
// candidate that needs a restore.
func automaticPolicyCheck(cfg *config.Config, custodyRecipient string) upgradegate.ConfigurationCheck {
	return func(_ context.Context, projection *upgrade.CandidateConfiguration, values map[string]string) error {
		recipients := cfg.BackupRecipients
		sized := *cfg
		sized.AdmissionBudgetMiB, _ = environmentBudget(cfg)
		if projection != nil {
			bundle, err := runtimeconfig.Prepare(values)
			if err != nil {
				return fmt.Errorf("cannot determine the effective backup policy before the backup: %w", err)
			}
			policy, err := config.ParseManagedOwnerPolicy(bundle.OwnerValues())
			if err != nil {
				return fmt.Errorf("cannot determine the effective backup policy before the backup: %w", err)
			}
			recipients = policy.BackupRecipients
			sized.Argon2MemoryKiB = policy.Argon2MemoryKiB
			// Without a stored node the server seeds it from the environment.
			if node, err := bundle.NodeValues(cmp.Or(cfg.NodeID, "local")); err == nil {
				if sized.AdmissionBudgetMiB, err = strconv.Atoi(node[admissionBudgetKey]); err != nil {
					return fmt.Errorf("cannot determine the stored admission budget before the backup: %w", err)
				}
			}
		}
		if _, err := admissionBudget(&sized); err != nil {
			return err
		}
		return requireCustodyMatchesBackupPolicy(recipients, custodyRecipient)
	}
}

// requireAutomaticCustodyMatchesPolicy is the seam RunAutomaticUpgrade calls
// right after it opens custody and before it journals, publishes evidence or
// stops the service. It reads the source's stored managed configuration
// read-only. A source with no upgrade ledger (legacy) predates managed
// configuration, so the environment is the only policy there is. It also asks
// for an Apply that the export would miss only after the service stopped.
func requireAutomaticCustodyMatchesPolicy(ctx context.Context, cfg *config.Config, database upgrade.Config, root []byte, custodyRecipient string) error {
	if err := upgradegate.CheckSourceApplied(ctx, database); err != nil {
		return err
	}
	check := automaticPolicyCheck(cfg, custodyRecipient)
	checked, err := upgradegate.CheckSourceConfiguration(ctx, database, root, check)
	if err != nil {
		return err
	}
	if !checked {
		return check(ctx, nil, nil)
	}
	return nil
}

func unattendedPolicyCheck(cfg *config.Config, custodyRecipient string) upgradegate.ConfigurationCheck {
	return func(ctx context.Context, projection *upgrade.CandidateConfiguration, values map[string]string) error {
		effective, err := resolveCandidateConfiguration(ctx, cfg, projection, values)
		if err != nil {
			return fmt.Errorf("cannot determine the effective backup policy before the backup: %w", err)
		}
		if _, err := admissionBudget(effective); err != nil {
			return err // before the source, a journal or a backup is written
		}
		return requireCustodyMatchesBackupPolicy(effective.BackupRecipients, custodyRecipient)
	}
}

// requireUnattendedCustodyMatchesPolicy is the check the container coordinator
// runs before it writes anything for an export run: no journal, scratch or
// fence. A refusal therefore leaves the source as it was, and the previous image
// starts again (see installedUnattendedImage). It also asks for an Apply that the
// export would miss. It reads the source's stored managed configuration
// read-only and resolves it the way the server does; the gate repeats the
// comparison under its own check before it fences.
func requireUnattendedCustodyMatchesPolicy(ctx context.Context, cfg *config.Config, database upgrade.Config, root []byte, custodyRecipient string) error {
	check := unattendedPolicyCheck(cfg, custodyRecipient)
	if err := upgradegate.CheckSourceApplied(ctx, database); err != nil {
		return err
	}
	checked, err := upgradegate.CheckSourceConfiguration(ctx, database, root, check)
	if err != nil {
		return err
	}
	if !checked {
		return check(ctx, nil, nil)
	}
	return nil
}
