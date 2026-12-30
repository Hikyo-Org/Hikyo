package upgradegate

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/securefile"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

const custodyBundleFormat = "hikyo-custody-bundle/v1"

// custodyFiles are the other public records that must outlive a host: what it
// saw of release trust and of revoked bridges. Nothing else in the state
// directory goes into a bundle, because it can also hold private keys.
var custodyFiles = []string{"release-trust.json", "release-trust-pq.json", "release-trust-pq-release.json", "release-trust-installed.json", "bridge-revocations-store.json", "bridge-revocations-floor.json"}

// CustodyBundle is the public part of an installation's state directory in one
// file, for a host that is lost. It holds no secret.
type CustodyBundle struct {
	Format     string `json:"format"`
	InstanceID string `json:"instance_id"`
	// RestoreEpoch and Generation are those of the database when the bundle was
	// made. A restore and an operator key rotation raise the epoch above every
	// credential epoch in the database. An upgrade, and the first start after a
	// restore or a rotation, raise only the generation.
	RestoreEpoch int64             `json:"restore_epoch"`
	Generation   int64             `json:"generation"`
	Operator     []byte            `json:"operator_custody"`
	Files        map[string][]byte `json:"files"`
}

// Bundle packs the custody that WithInstalledOperator holds. state is the
// database of the same installation.
func (c OperatorCustody) Bundle(state upgrade.State) (CustodyBundle, error) {
	if err := c.Check(state); err != nil {
		return CustodyBundle{}, err
	}
	operator, err := json.Marshal(c.file.value, jsonwire.Stable)
	if err != nil {
		return CustodyBundle{}, err
	}
	b := CustodyBundle{Format: custodyBundleFormat, InstanceID: state.InstanceID, RestoreEpoch: state.RestoreEpoch, Generation: state.Generation, Operator: operator, Files: map[string][]byte{}}
	// The revoked bridges are two records that change together. Whoever writes them
	// takes no other lock while it holds this one.
	release, err := bridgerevocation.Checker{Directory: c.directory}.Lock()
	if err != nil {
		return CustodyBundle{}, fmt.Errorf("read custody: %w", err)
	}
	defer release()
	for _, name := range custodyFiles {
		raw, err := os.ReadFile(filepath.Join(c.directory, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return CustodyBundle{}, fmt.Errorf("read custody: %w", err)
		}
		b.Files[name] = raw
	}
	return b, nil
}

// DecodeCustodyBundle refuses anything but a complete bundle.
func DecodeCustodyBundle(raw []byte) (CustodyBundle, error) {
	var b CustodyBundle
	if err := json.Unmarshal(raw, &b, json.RejectUnknownMembers(true)); err != nil {
		return b, fmt.Errorf("not a custody bundle: %w", err)
	}
	if _, err := b.operator(); err != nil {
		return b, fmt.Errorf("not a custody bundle: %w", err)
	}
	return b, nil
}

func (b CustodyBundle) operator() (operatorCustody, error) {
	custody, err := decodeOperatorCustody(b.Operator)
	if err != nil {
		return custody, err
	}
	if b.Format != custodyBundleFormat || custody.Journal != nil || b.InstanceID == "" || custody.InstanceID != b.InstanceID || b.Generation < 1 || custody.EpochFloor > b.RestoreEpoch {
		return custody, errors.New("inconsistent content")
	}
	held := 0
	for _, name := range custodyFiles {
		raw, ok := b.Files[name]
		if !ok {
			continue
		}
		if value := jsontext.Value(raw); !value.IsValid() || value.Kind() != '{' {
			return custody, fmt.Errorf("%s is not a record", name)
		}
		held++
	}
	if held != len(b.Files) {
		return custody, errors.New("unknown file")
	}
	return custody, nil
}

// InstallCustody gives a new host the custody of the installation whose archive
// is about to be restored there. The operator's own copy of the public key,
// never the bundle, says which key is right. It writes only into a directory
// without other content, or repeats its own write.
func InstallCustody(ctx context.Context, directory string, configured []byte, b CustodyBundle, instance string, epoch, generation int64) error {
	custody, err := b.operator()
	if err != nil {
		return err
	}
	if instance != b.InstanceID {
		return errors.New("the custody bundle belongs to another installation than the archive")
	}
	if epoch > b.RestoreEpoch || epoch == b.RestoreEpoch && generation > b.Generation {
		return errors.New("the custody bundle is older than the archive: an upgrade, an operator key rotation or a restore happened in between, so this bundle could make a replaced operator key or a revoked bridge valid again; use the bundle that was made after it")
	}
	given, err := backupreceipt.PinOperator(instance, configured)
	if err != nil {
		return err
	}
	if installed, err := custody.pin(instance); err != nil || installed.KeyID() != given.KeyID() {
		return errors.Join(ErrOperatorKeyDiffers, err)
	}
	inUse := fmt.Errorf("the state directory in HIKYO_UPGRADE_STATE_DIR (%s) already belongs to an installation, or is not empty; use an installation's own state and leave out the custody bundle", directory)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".lock") && name != operatorCustodyName && !slices.Contains(custodyFiles, name) {
			return fmt.Errorf("%w: it holds %s", inUse, name)
		}
	}
	for _, name := range custodyFiles {
		current, err := os.ReadFile(filepath.Join(directory, name))
		if err == nil && !bytes.Equal(current, b.Files[name]) {
			return inUse
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	f, err := openOperatorFile(ctx, directory, configured, true)
	if err != nil {
		return err
	}
	defer f.close()
	current, err := json.Marshal(f.value, jsonwire.Stable)
	if err != nil {
		return err
	}
	if f.value.InstanceID != "" && !bytes.Equal(current, b.Operator) {
		return inUse
	}
	for name, raw := range b.Files {
		if err := securefile.WriteAtomic(filepath.Join(directory, name), raw, 0600); err != nil {
			return err
		}
	}
	// Last: until then the pin names no installation, and nothing accepts it.
	f.value = custody
	return f.save()
}
