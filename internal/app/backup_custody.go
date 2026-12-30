package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// maxCustodyBundle is far above a real bundle, whose largest part is a signed
// revocation list.
const maxCustodyBundle = 16 << 20

func runCustodyExport(ctx context.Context, cfg *config.Config, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("backup custody-export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "file to write the custody bundle to; it must not exist yet (required)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if err := refuseStrayArgs("custody-export", fs, ""); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("--out FILE is required")
	}
	if cfg.Dev {
		return errors.New("custody-export is for production: a --dev installation has no operator custody")
	}
	var bundle upgradegate.CustodyBundle
	if err := withBackupOperatorCustody(ctx, cfg, func(custody *upgradegate.OperatorCustody) error {
		state, err := upgrade.InspectControl(ctx, backupGateConfig(storeConfig(cfg)))
		if err != nil {
			return err
		}
		// The first start after a restore or a rotation raises the generation
		// again: a bundle from before it would be older than every later archive.
		if err := requireHealthyAdmittedState(state); err != nil {
			return err
		}
		bundle, err = custody.Bundle(state)
		return err
	}); err != nil {
		return err
	}
	raw, err := json.Marshal(bundle, jsonwire.Stable)
	if err != nil {
		return err
	}
	if err := writeNewFile(*out, raw); err != nil {
		return fmt.Errorf("write the custody bundle: %w", err)
	}
	_, _ = fmt.Fprintf(stderr, `wrote %s (installation %s, restore epoch %d, generation %d)
SHA-256 %s, holds %s
It holds no secret, but Hikyo cannot see whether someone changed it: keep it where nobody else can write, or compare the SHA-256 before you use it.
Make a new one, and destroy this one, after every upgrade, restore and operator key rotation, once the server runs again.
Keep separately: the root key, the backup identity, and the operator signing key and its public key.
`, *out, bundle.InstanceID, bundle.RestoreEpoch, bundle.Generation, releaseidentity.Hash(raw), custodyContent(bundle))
	if directory := filepath.Join(cfg.Upgrade.StateDirectory, "unattended"); isDirectory(directory) {
		_, _ = fmt.Fprintf(stderr, "This installation also keeps its operator keys, encrypted with the root key, in %s. They are not in the bundle: keep a private copy of that directory, never beside the root key.\n", directory)
	}
	return nil
}

func custodyContent(bundle upgradegate.CustodyBundle) string {
	return strings.Join(append([]string{"the operator pin"}, slices.Sorted(maps.Keys(bundle.Files))...), ", ")
}

func isDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// writeNewFile never replaces a file: an older bundle stays until its operator
// destroys it.
func writeNewFile(path string, raw []byte) (err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(path))
		}
	}()
	_, writeErr := file.Write(raw)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return filedurability.SyncDirectory(filepath.Dir(path))
}

func installCustody(ctx context.Context, cfg *config.Config, path string, archived store.ArchivedInstallation, stderr io.Writer) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxCustodyBundle+1))
	if err != nil {
		return err
	}
	if len(raw) > maxCustodyBundle {
		return errors.New("not a custody bundle: too large")
	}
	bundle, err := upgradegate.DecodeCustodyBundle(raw)
	if err != nil {
		return err
	}
	public, err := backupreceipt.ReadPublicArtifact(cfg.Upgrade.OperatorPublicKeyFile, 1<<20)
	if err != nil {
		return err
	}
	if err := upgradegate.InstallCustody(ctx, cfg.Upgrade.StateDirectory, public, bundle, archived.InstanceID, archived.RestoreEpoch, archived.Generation); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "installed the custody bundle with SHA-256 %s (restore epoch %d, generation %d): %s\n", releaseidentity.Hash(raw), bundle.RestoreEpoch, bundle.Generation, custodyContent(bundle))
	return nil
}
