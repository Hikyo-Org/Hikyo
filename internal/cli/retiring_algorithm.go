package cli

import (
	"fmt"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// warnRetiring notes on stderr that an algorithm in use has an end date: NIST's
// transition schedule (2026-12-30) deprecates P-256 and Ed25519 and disallows
// them for new signatures after 2027-12-31. Callers pass what the server
// answered, so a default, an import and a kept algorithm are covered too.
func warnRetiring[A ~string](ios IO, replacement string, algorithms ...A) {
	for _, algorithm := range algorithms {
		if algorithm == "ecdsa-p256" || algorithm == "ed25519" {
			_, _ = fmt.Fprintf(ios.Stderr, "warning: NIST deprecates %s and disallows new signatures with it after 2027-12-31; prefer %s\n", algorithm, replacement)
		}
	}
}

// warnRetiringCA is warnRetiring for the key a create or rotation just made,
// which is the CA's only active one. The list order follows server clocks.
func warnRetiringCA(ios IO, ca apigen.SSHCA) {
	for _, key := range ca.Keys {
		if key.State == apigen.SSHCAKeyStateActive {
			warnRetiring(ios, "rsa-3072", key.Algorithm)
		}
	}
}
