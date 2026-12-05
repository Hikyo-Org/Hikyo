package tlspolicy_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// pem.Decode silently skips a damaged block, which would drop an anchor.
func TestParsePQAnchorsRefusesADamagedBlock(t *testing.T) {
	good := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65).AnchorPEM
	damaged := []byte("-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n")
	// A damaged BEGIN line hides the whole block from pem.Decode and the BEGIN count.
	shortDash := bytes.Replace(good, []byte("-----BEGIN"), []byte("----BEGIN"), 1)
	tab := bytes.Replace(good, []byte("BEGIN "), []byte("BEGIN\t"), 1)
	if _, err := tlspolicy.ParsePQAnchors(slices.Concat(good, good)); err != nil {
		t.Fatal(err)
	}
	for name, bundle := range map[string][]byte{
		"before":           slices.Concat(damaged, good),
		"between":          slices.Concat(good, damaged, good),
		"after":            slices.Concat(good, damaged),
		"short-dash BEGIN": slices.Concat(shortDash, good),
		"tab BEGIN":        slices.Concat(good, tab),
	} {
		if _, err := tlspolicy.ParsePQAnchors(bundle); err == nil {
			t.Errorf("damaged block %s valid blocks: accepted", name)
		}
	}
}
