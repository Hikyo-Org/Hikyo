package releasetrust_test

import (
	"encoding/base64"
	"encoding/json/v2"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// The recovery set is ECDSA P-256 AND ML-DSA-65 AND SLH-DSA over the same
// suite-bound bytes: removing, replacing or re-contexting the hash-based member
// refuses the keyset.
func TestPQRecoverySetRequiresSLHDSA(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	binding := releasetrust.PQBinding{Kind: releasetrust.PQKindKeyset, Channel: "stable/v1", Subject: "pq-release-keys.json", Sequence: 1, Policy: fx.Pin.Digest()}
	all := fx.Recovery(t, releasetrust.PQKindKeyset)
	other := testfixture.NewPQStableWorkflow(t)
	foreign := other.Recovery(t, releasetrust.PQKindKeyset)[2]
	wrongContext := testfixture.SLHDSAMember(t, fx.HashRecoveryKey, releasetrust.PQKindCatalog)
	edit := func(change func(*releasetrust.PQSignature)) []byte {
		var set releasetrust.PQSignatureSet
		if err := json.Unmarshal(fx.Sets.KeysetSet, &set); err != nil {
			t.Fatal(err)
		}
		change(&set.Signatures[2])
		return testfixture.JSON(t, set)
	}
	resized := func(delta int) []byte {
		return edit(func(s *releasetrust.PQSignature) {
			s.Signature = base64.StdEncoding.EncodeToString(make([]byte, 7856+delta))
		})
	}
	for _, c := range []struct {
		name string
		set  []byte
		want error
	}{
		{"valid", fx.Sets.KeysetSet, nil},
		{"stripped", fx.Set(t, all, all[:2], binding, fx.KeysetRaw), releasetrust.ErrPQMissing},
		{"suite without SLH-DSA", fx.Set(t, all[:2], all, binding, fx.KeysetRaw), releasetrust.ErrPQSignature},
		{"substituted key", fx.Set(t, all, []testfixture.PQMember{all[0], all[1], foreign}, binding, fx.KeysetRaw), releasetrust.ErrPQScope},
		{"substituted signature under pinned key id", edit(func(s *releasetrust.PQSignature) {
			s.Signature = base64.StdEncoding.EncodeToString(make([]byte, 7856))
		}), releasetrust.ErrPQSignature},
		{"wrong context", fx.Set(t, all, []testfixture.PQMember{all[0], all[1], wrongContext}, binding, fx.KeysetRaw), releasetrust.ErrPQSignature},
		{"signature one byte short", resized(-1), releasetrust.ErrPQBound},
		{"signature one byte long", resized(1), releasetrust.ErrPQBound},
		{"set over the byte bound", append(append([]byte{}, fx.Sets.KeysetSet...), make([]byte, 64<<10+1-len(fx.Sets.KeysetSet))...), releasetrust.ErrPQBound},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := releasetrust.VerifyPQKeyset(fx.Pin, releasetrust.PQFloor{}, fx.KeysetRaw, c.set, fx.KeyFiles)
			if c.want == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			class(t, err, c.want)
		})
	}
}

// SLH-DSA is a root and recovery member only.
func TestPQReleaseRoleRefusesSLHDSA(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	hash := testfixture.SLHDSAMember(t, fx.HashRecoveryKey, releasetrust.PQKindMetadata)
	members := []testfixture.PQMember{fx.ReleaseMembers(t, releasetrust.PQKindMetadata)[0], hash}
	snapshot, err := releasetrust.VerifySnapshot(fx.Pinned, fx.Material, releasetrust.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	sets := fx.Sets
	sets.MetadataSet = fx.Set(t, members, members, fx.TrustBinding(releasetrust.PQKindMetadata, "metadata.json", 2, fx.Policy()), fx.Material.Metadata)
	_, _, err = releasetrust.VerifyPQSnapshot(fx.Pin, snapshot, fx.Material, sets, releasetrust.PQFloor{})
	class(t, err, releasetrust.ErrPQScope)
}
