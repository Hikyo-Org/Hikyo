package configrollout

import (
	"crypto/ed25519"

	"k8s.io/client-go/kubernetes"
)

// NewController builds a compatibility-profile controller from one Ed25519 key.
// An enrollment carrying an Authority needs NewControllerKeys.
func NewController(client kubernetes.Interface, e Enrollment, public ed25519.PublicKey) (*Controller, error) {
	return NewControllerKeys(client, e, PublicKeys{Ed25519: public})
}
