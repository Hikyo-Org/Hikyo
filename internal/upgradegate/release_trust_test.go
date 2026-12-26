package upgradegate

import (
	"errors"
	"os"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
)

func TestStrictReleaseTrustGatesStartupBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	request, claim, verify := signedFreshGate(t, releaseidentity.SQLite)
	request.ReleaseTrust = releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict}
	if _, err := run(t.Context(), request, claim, upgrade.Production, verify); !errors.Is(err, releasetrust.ErrPQMissing) {
		t.Fatalf("unapproved release started: %v", err)
	}
	if _, err := os.Stat(request.Store.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused release trust created SQLite file")
	}
	bundle, err := upgradebundle.Load(t.Context(), request.BundleDirectory, request.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	node, err := bundle.MatchBuild(claim)
	if err != nil {
		t.Fatal(err)
	}
	request.ReleaseTrust.ApprovedSHA256 = string(node.Identity().ManifestSHA256)
	if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err != nil {
		t.Fatal(err)
	}
	newer := releaseidentity.Source{Release: node.Identity()}
	newer.Release.Sequence++
	if err := admitRelease(request, bundle, node.Identity(), newer, true); !errors.Is(err, releasetrust.ErrPQRollback) {
		t.Fatalf("digest moved an installation backwards: %v", err)
	}
}
