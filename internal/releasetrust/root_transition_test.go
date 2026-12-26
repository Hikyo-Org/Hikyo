package releasetrust_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// Only the v3 schema names release roots, it needs both, and it leads only from another root
// to the one that verifies it (#2006).
func TestRootTransitionNamesAnotherRootAndThePinnedOne(t *testing.T) {
	const expiry = "2026-12-24T00:00:00Z"
	other := releaseidentity.Hash([]byte("another root"))
	const names, leads = "only a v3 recovery bridge may name release roots", "root transition must lead from another release root to the pinned one"
	for name, c := range map[string]struct {
		change  func(s *releasetrust.BridgeStatement, pinned releaseidentity.Digest)
		refusal string
	}{
		"v3 from another root": {func(*releasetrust.BridgeStatement, releaseidentity.Digest) {}, ""},
		"v2 naming both roots": {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) {
			s.Schema = releasetrust.BridgeSchemaV2
		}, names},
		"v2 naming its target root": {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) {
			s.Schema, s.SourceRootSHA256 = releasetrust.BridgeSchemaV2, ""
		}, names},
		"v3 without a source root":   {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) { s.SourceRootSHA256 = "" }, leads},
		"v3 with a malformed source": {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) { s.SourceRootSHA256 = "ABC" }, leads},
		"v3 without a target root":   {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) { s.TargetRootSHA256 = "" }, leads},
		"v3 to another root": {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) {
			s.TargetRootSHA256 = releaseidentity.Hash([]byte("third"))
		}, leads},
		"v3 to its own root":     {func(s *releasetrust.BridgeStatement, pinned releaseidentity.Digest) { s.SourceRootSHA256 = pinned }, leads},
		"v3 without an expiry":   {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) { s.NotAfter = "" }, "canonical UTC"},
		"v3 without maintenance": {func(s *releasetrust.BridgeStatement, _ releaseidentity.Digest) { s.Mode = "online" }, "identity or mode"},
	} {
		t.Run(name, func(t *testing.T) {
			f := testfixture.New(t)
			pinned := releaseidentity.Hash(f.Pinned.Root)
			statement := v2Statement(releasetrust.BridgeSchemaV3, expiry)
			statement.SourceRootSHA256, statement.TargetRootSHA256 = other, pinned
			c.change(&statement, pinned)
			material := f.AddBridge(t, statement)
			bridge, err := releasetrust.VerifyBridge(f.Snapshot(t), material)
			if c.refusal == "" {
				if err != nil || bridge.SourceRoot() != other {
					t.Fatalf("a well-formed root transition must verify: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.refusal) || bridge.SourceRoot() != "" {
				t.Fatalf("want refusal %q, got %v", c.refusal, err)
			}
		})
	}
}

// A denied recovery key, such as an outgoing root's, cannot authorize a root transition either.
func TestRootTransitionUnderADeniedRecoveryKeyIsRetired(t *testing.T) {
	f := testfixture.New(t)
	statement := v2Statement(releasetrust.BridgeSchemaV3, "2026-12-24T00:00:00Z")
	statement.SourceRootSHA256, statement.TargetRootSHA256 = releaseidentity.Hash([]byte("another root")), releaseidentity.Hash(f.Pinned.Root)
	material := f.AddBridge(t, statement)
	sum := sha256.Sum256(f.Pinned.RecoveryPublicKey)
	defer releasetrust.DenyBridgeSignerForTest(hex.EncodeToString(sum[:]))()
	if bridge, err := releasetrust.VerifyBridge(f.Snapshot(t), material); err != nil || !bridge.RetiredSigner() {
		t.Fatalf("a root transition signed by a denied key must never route: %v", err)
	}
}
