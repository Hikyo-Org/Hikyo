// Package pairing implements the cryptographic adapters for manually authorized
// instance pairing. Invitation authorization and atomic replay consumption belong
// to the application transaction, not this package. The protocol is specified in
// docs/security/pqc/pairing-v2.md.
package pairing

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"strings"
)

const (
	// CodeBytes is the pairing code's entropy: 256 bits of CSPRNG output.
	CodeBytes         = 32
	codeChecksumBytes = 3
	codeChars         = 56
	codeGroup         = 4
	// MaxCodeInput bounds the human-entered form before any normalization work.
	MaxCodeInput = 128
)

// ErrInvalidCode is one closed error for every malformation.
var ErrInvalidCode = errors.New("pairing: invalid pairing code")

var codeEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

var codeAliases = strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1")

// NewCode draws a pairing code and returns its grouped human form.
func NewCode() (string, error) {
	secret := make([]byte, CodeBytes)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	defer clear(secret)
	return formatCode(secret), nil
}

func codeChecksum(secret []byte) []byte {
	sum := sha256.Sum256(append([]byte("hikyo.pairing.v2/code-check"), secret...))
	return sum[:codeChecksumBytes]
}

func formatCode(secret []byte) string {
	encoded := codeEncoding.EncodeToString(append(bytes.Clone(secret), codeChecksum(secret)...))
	groups := make([]string, 0, codeChars/codeGroup)
	for i := 0; i < len(encoded); i += codeGroup {
		groups = append(groups, encoded[i:i+codeGroup])
	}
	return strings.Join(groups, "-")
}

// ParseCode accepts the human form: case, spaces and hyphens are ignored, and
// the Crockford look-alikes are folded. The checksum catches typing errors; it
// authenticates nothing.
func ParseCode(input string) ([]byte, error) {
	if len(input) > MaxCodeInput {
		return nil, ErrInvalidCode
	}
	normalized := codeAliases.Replace(strings.ToUpper(input))
	if len(normalized) != codeChars {
		return nil, ErrInvalidCode
	}
	decoded, err := codeEncoding.DecodeString(normalized)
	// 35 bytes fill 56 characters exactly, so there are no spare trailing bits.
	if err != nil || len(decoded) != CodeBytes+codeChecksumBytes || !bytes.Equal(decoded[CodeBytes:], codeChecksum(decoded[:CodeBytes])) {
		return nil, ErrInvalidCode
	}
	return decoded[:CodeBytes], nil
}
