package upgradegate

import (
	"bytes"
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

const anotherInstance = "ins_11111111111111111111111111111111"

// installedState is the control state of a real, started installation.
func installedState(t *testing.T, epoch int64) upgrade.State {
	t.Helper()
	_, _, _, state, _, _ := operatorRotationFixture(t, releaseidentity.SQLite)
	state.RestoreEpoch = epoch
	return state
}

func privateDirectory(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	return directory
}

// custodyBundleOf returns the bundle of a host that also holds private files,
// after the round trip through its file form.
func custodyBundleOf(t *testing.T, public []byte, epoch int64) (CustodyBundle, map[string][]byte) {
	t.Helper()
	host, state := privateDirectory(t), installedState(t, epoch)
	if _, err := InstallLegacyOperator(t.Context(), host, state.InstanceID, public, epoch); err != nil {
		t.Fatal(err)
	}
	shared := map[string][]byte{"release-trust.json": []byte(`{"floor":1}`), "bridge-revocations-floor.json": []byte(`{"floor":2}`)}
	files := maps.Clone(shared)
	files["operator.age"], files["root.key"] = []byte("PRIVATE"), []byte("PRIVATE")
	for name, raw := range files {
		if err := os.WriteFile(filepath.Join(host, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var bundle CustodyBundle
	if err := WithInstalledOperator(t.Context(), host, public, func(custody OperatorCustody) (err error) {
		bundle, err = custody.Bundle(state)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(bundle, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("PRIVATE")) || bytes.Contains(raw, []byte("UFJJVkFUR")) || len(bundle.Files) != len(shared) {
		t.Fatalf("the bundle holds a private file: %s", raw)
	}
	if bundle, err = DecodeCustodyBundle(raw); err != nil {
		t.Fatal(err)
	}
	return bundle, shared
}

func TestCustodyBundleGivesANewHostTheSameCustody(t *testing.T) {
	t.Parallel()
	operator := trustfixture.New(t).PrimaryPublic
	bundle, files := custodyBundleOf(t, operator, 3)
	host := privateDirectory(t)
	// The second run repeats an installation that was interrupted before the restore.
	// The archive is from before the last rotation and has a higher generation, as one
	// has that an older archive was restored over.
	for range 2 {
		if err := InstallCustody(t.Context(), host, operator, bundle, bundle.InstanceID, 2, bundle.Generation+1); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range files {
		info, err := os.Stat(filepath.Join(host, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
		if raw, err := os.ReadFile(filepath.Join(host, name)); err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("%s = %q %v", name, raw, err)
		}
	}
	if err := WithInstalledOperator(t.Context(), host, operator, func(custody OperatorCustody) error {
		if err := custody.CheckInstallation(anotherInstance); err == nil {
			t.Error("the new host accepts another installation")
		}
		if err := custody.CheckSource(bundle.InstanceID, 2); err == nil {
			t.Error("the new host forgot the epoch of the last operator key rotation")
		}
		return custody.CheckSource(bundle.InstanceID, 3)
	}); err != nil {
		t.Fatal(err)
	}
}

// A list that is stored during the export changes two records, one after the other.
func TestCustodyBundleHoldsTheRevocationRecordsOfOneMoment(t *testing.T) {
	t.Parallel()
	operator := trustfixture.New(t).PrimaryPublic
	host, state := privateDirectory(t), installedState(t, 3)
	if _, err := InstallLegacyOperator(t.Context(), host, state.InstanceID, operator, 3); err != nil {
		t.Fatal(err)
	}
	write := func(name, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(host, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("bridge-revocations-store.json", `{"list":1}`)
	release, err := bridgerevocation.Checker{Directory: host}.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	write("bridge-revocations-floor.json", `{"floor":2}`)
	var bundle CustodyBundle
	done := make(chan error, 1)
	go func() {
		done <- WithInstalledOperator(t.Context(), host, operator, func(custody OperatorCustody) (err error) {
			bundle, err = custody.Bundle(state)
			return err
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("the export did not wait for the second record: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	write("bridge-revocations-store.json", `{"list":2}`)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if store, floor := string(bundle.Files["bridge-revocations-store.json"]), string(bundle.Files["bridge-revocations-floor.json"]); store != `{"list":2}` || floor != `{"floor":2}` {
		t.Fatalf("records of two moments: %s %s", store, floor)
	}
}

func TestInstallCustodyRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	operator, other := trustfixture.New(t).PrimaryPublic, trustfixture.New(t).PrimaryPublic
	bundle, _ := custodyBundleOf(t, operator, 3)
	for _, test := range []struct {
		name, instance, want string
		epoch, generation    int64
		key                  []byte
	}{
		{"archive of another installation", anotherInstance, "another installation than the archive", 3, bundle.Generation, operator},
		{"bundle from before the archive", bundle.InstanceID, "older than the archive", 4, 1, operator},
		{"bundle from before an upgrade", bundle.InstanceID, "older than the archive", 3, bundle.Generation + 1, operator},
		{"another operator key", bundle.InstanceID, ErrOperatorKeyDiffers.Error(), 3, bundle.Generation, other},
	} {
		host := privateDirectory(t)
		err := InstallCustody(t.Context(), host, test.key, bundle, test.instance, test.epoch, test.generation)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.name, err)
		}
		if entries, err := os.ReadDir(host); err != nil || len(entries) != 0 {
			t.Errorf("%s: wrote %v %v", test.name, entries, err)
		}
	}
}

// Its own state is newer than any bundle, so a bundle never replaces it.
func TestInstallCustodyKeepsAnExistingInstallation(t *testing.T) {
	t.Parallel()
	operator := trustfixture.New(t).PrimaryPublic
	bundle, _ := custodyBundleOf(t, operator, 3)
	for name, prepare := range map[string]func(directory string) error{
		"later operator epoch": func(directory string) error {
			_, err := InstallLegacyOperator(t.Context(), directory, bundle.InstanceID, operator, 5)
			return err
		},
		"other release trust": func(directory string) error {
			return os.WriteFile(filepath.Join(directory, "release-trust.json"), []byte(`{"floor":9}`), 0600)
		},
		"release trust the bundle does not have": func(directory string) error {
			return os.WriteFile(filepath.Join(directory, "release-trust-installed.json"), []byte(`{}`), 0600)
		},
		"a file that is not custody": func(directory string) error {
			return os.WriteFile(filepath.Join(directory, "security-stage.json"), []byte(`{}`), 0600)
		},
	} {
		host := privateDirectory(t)
		if err := prepare(host); err != nil {
			t.Fatal(err)
		}
		before := readDirectory(t, host)
		if err := InstallCustody(t.Context(), host, operator, bundle, bundle.InstanceID, 3, bundle.Generation); err == nil || !strings.Contains(err.Error(), "already belongs to an installation") {
			t.Errorf("%s: %v", name, err)
		}
		if after := readDirectory(t, host); !maps.Equal(before, after) {
			t.Errorf("%s: changed %v to %v", name, before, after)
		}
	}
}

func readDirectory(t *testing.T, directory string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(raw)
	}
	return files
}

func TestDecodeCustodyBundleRefusesAChangedBundle(t *testing.T) {
	t.Parallel()
	bundle, _ := custodyBundleOf(t, trustfixture.New(t).PrimaryPublic, 3)
	for name, change := range map[string]func(*CustodyBundle){
		"format":                     func(b *CustodyBundle) { b.Format = "hikyo-custody-bundle/v2" },
		"installation":               func(b *CustodyBundle) { b.InstanceID = anotherInstance },
		"epoch below the pinned one": func(b *CustodyBundle) { b.RestoreEpoch = 2 },
		"operator pin":               func(b *CustodyBundle) { b.Operator = []byte("{}") },
		"no generation":              func(b *CustodyBundle) { b.Generation = 0 },
		"file that is no record":     func(b *CustodyBundle) { b.Files = map[string][]byte{"release-trust.json": []byte("junk")} },
		"file outside the list":      func(b *CustodyBundle) { b.Files = map[string][]byte{"../release-trust.json": {}} },
	} {
		changed := bundle
		change(&changed)
		raw, err := json.Marshal(changed, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeCustodyBundle(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := DecodeCustodyBundle([]byte(`{"format":"hikyo-custody-bundle/v1","extra":1}`)); err == nil {
		t.Error("unknown member: accepted")
	}
}

func TestBundleRefusesAnotherInstallation(t *testing.T) {
	t.Parallel()
	operator, host, state := trustfixture.New(t).PrimaryPublic, privateDirectory(t), installedState(t, 3)
	if _, err := InstallLegacyOperator(t.Context(), host, state.InstanceID, operator, 3); err != nil {
		t.Fatal(err)
	}
	if err := WithInstalledOperator(t.Context(), host, operator, func(custody OperatorCustody) error {
		other, older := state, state
		other.InstanceID, older.RestoreEpoch = anotherInstance, 2
		for name, refused := range map[string]upgrade.State{"another installation": other, "a database from before the last rotation": older} {
			if _, err := custody.Bundle(refused); err == nil {
				t.Errorf("packed for %s", name)
			}
		}
		_, err := custody.Bundle(state)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
