package tlspolicy_test

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// pem.Decode silently skips a damaged block, which would drop an anchor.
func TestParsePQAnchorsRefusesADamagedBlock(t *testing.T) {
	good := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65).AnchorPEM
	damaged := []byte("-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n")
	if _, err := tlspolicy.ParsePQAnchors(slices.Concat(good, good)); err != nil {
		t.Fatal(err)
	}
	for name, bundle := range map[string][]byte{
		"before":  slices.Concat(damaged, good),
		"between": slices.Concat(good, damaged, good),
		"after":   slices.Concat(good, damaged),
	} {
		if _, err := tlspolicy.ParsePQAnchors(bundle); err == nil {
			t.Errorf("damaged block %s valid blocks: accepted", name)
		}
	}
}
