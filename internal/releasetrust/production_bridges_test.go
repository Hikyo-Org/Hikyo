package releasetrust_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// The committed production trust tree lists the two legacy nightly bridges as
// expiry-free v1 statements. Every one of them must verify, so a snapshot and every
// bundle built from it loads, and every one must be expired at any time, so none
// can ever be a route. Only public material is read; nothing here signs.
func TestProductionTrustTreeLoadsWithItsExpiryFreeLegacyBridgesInert(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	trust := filepath.Join(filepath.Dir(file), "..", "..", "release", "trust")
	read := func(parts ...string) []byte {
		raw, err := os.ReadFile(filepath.Join(append([]string{trust}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	// The root names its keys: a key rotation renames the files, and this test follows it.
	var root struct {
		Primary struct {
			ID        string `json:"id"`
			PublicKey string `json:"public_key"`
		} `json:"bootstrap_primary"`
		Recovery struct {
			PublicKey string `json:"public_key"`
		} `json:"recovery"`
	}
	if err := json.Unmarshal(read("root.json"), &root); err != nil {
		t.Fatal(err)
	}
	material := releasetrust.SnapshotMaterial{
		PrimaryKeys: map[string][]byte{root.Primary.ID: read(root.Primary.PublicKey)},
		Metadata:    read("metadata.json"), MetadataSignature: read("metadata.sigstore.json"),
		Catalog: read("catalog.json"), CatalogSignature: read("catalog.sigstore.json"),
		StablePolicy: read("stable-policy.json"), StablePolicySignature: read("stable-policy.sigstore.json"), StableTrustedRoot: read("stable-trusted-root.json"),
	}
	snapshot, err := releasetrust.VerifySnapshot(releasetrust.PinnedTrust{Root: read("root.json"), RecoveryPublicKey: read(root.Recovery.PublicKey)}, material, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatalf("the committed production snapshot must load: %v", err)
	}
	digests := snapshot.BridgeDigests()
	entries, err := os.ReadDir(filepath.Join(trust, "bridges"))
	if err != nil || len(digests) == 0 || len(entries) != len(digests) {
		t.Fatalf("catalogued bridges %d, committed statements %d: %v", len(digests), len(entries), err)
	}
	for _, digest := range digests {
		if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == string(digest) }) {
			t.Fatalf("catalogued bridge %s has no committed statement", digest)
		}
		bridge, err := releasetrust.VerifyBridge(snapshot, releasetrust.BridgeMaterial{Statement: read("bridges", string(digest), "statement.json"), Signature: read("bridges", string(digest), "statement.sigstore.json")})
		if err != nil {
			t.Fatalf("catalogued bridge %s must verify so the bundle loads: %v", digest, err)
		}
		if err := legacyV1Inert(bridge); err != nil {
			t.Fatalf("catalogued bridge %s: %v", digest, err)
		}
	}
}

// legacyV1Inert requires an expiry-free legacy v1 statement to be expired at any time. A v2
// statement, which the ceremony adds to this tree, carries a signed not_after and is not inert.
func legacyV1Inert(bridge releasetrust.VerifiedBridge) error {
	if bridge.Statement().Schema != "hikyo.dev/legacy-nightly-bridge/v1" {
		return nil
	}
	for _, at := range []time.Time{time.Unix(0, 0), time.Now(), time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if !bridge.Expired(at) || bridge.Statement().NotAfter != "" {
			return fmt.Errorf("an expiry-free legacy v1 bridge must be expired at %s", at)
		}
	}
	return nil
}

// The ceremony's trust pull request adds signed v2 statements to the production tree; the
// inertness rule must accept them and still hold every legacy v1 statement to it.
func TestProductionInertnessRuleAppliesToLegacyV1Only(t *testing.T) {
	f := testfixture.New(t)
	notAfter := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339)
	v2 := f.AddBridge(t, v2Statement(releasetrust.BridgeSchemaV2, notAfter))
	snapshot := f.Snapshot(t)
	bridge, err := releasetrust.VerifyBridge(snapshot, v2)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyV1Inert(bridge); err != nil {
		t.Fatalf("a valid v2 statement in the production tree was refused: %v", err)
	}
}
