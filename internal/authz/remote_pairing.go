package authz

import (
	"context"
	"errors"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/pairing"
)

// ReplayKeyLimit bounds one enrolled key's share of the durable replay store.
// Keep the installation-wide ceiling as a separate fail-closed storage bound.
const ReplayKeyLimit = 256

// PairedRequest is one directory request's proof of possession together with
// what this node needs to judge it.
type PairedRequest struct {
	Proof string
	// Binding is the tls-exporter value of the connection that carried the
	// request, empty unless that connection is strict hybrid TLS.
	Binding []byte
	// OpenKey unseals a v2 connection's pairing key. Nil refuses v2.
	OpenKey func(connectionID string, sealed []byte) ([]byte, error)
	// LegacyAccepted is told about an accepted v1 proof.
	LegacyAccepted func(connectionID string)
	// ResponseProof is set on an accepted v2 request: the answer must carry it.
	ResponseProof string
}

// AuthenticatePairedConnection is a separate authentication door. Ordinary
// bearer authentication rejects every connection with a persisted key binding.
// Replay consumption and all live credential checks share the serve transaction.
func (a *TxAuthorizer) AuthenticatePairedConnection(ctx context.Context, token string, request *PairedRequest, now time.Time) (Identity, error) {
	request.ResponseProof = ""
	if crypto.ParseArtifact(token, crypto.ArtifactInstanceConn) != nil {
		return Identity{}, domain.ErrUnauthenticated
	}
	if err := operation.AdmitPreauthentication(ctx); err != nil {
		return Identity{}, err
	}
	c, err := a.r.InstanceConnectionByVerifier(ctx, crypto.ArtifactVerifier(token))
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return Identity{}, domain.ErrUnauthenticated
		}
		return Identity{}, err
	}
	epoch, err := a.r.CredentialEpoch(ctx)
	if err != nil {
		return Identity{}, err
	}
	if !c.Live(now, epoch) || !c.ProofBound {
		return Identity{}, domain.ErrUnauthenticated
	}
	binding, err := a.r.RemotePairedConnectionByID(ctx, c.ID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return Identity{}, domain.ErrUnauthenticated
		}
		return Identity{}, err
	}
	verified, response, err := verifyPairedRequest(binding, token, request, now)
	if err != nil {
		return Identity{}, err
	}
	// Serialize the global replay census across nodes before pruning or claiming.
	// This uses the same identity-row-first order as invitation admission.
	if err := a.r.LockInstanceIdentityRow(ctx); err != nil {
		return Identity{}, err
	}
	if err := a.r.PruneRemotePairingState(ctx, now); err != nil {
		return Identity{}, err
	}
	keyCount, err := a.r.CountRemotePairingReplaysForKey(ctx, verified.Thumbprint)
	if err != nil {
		return Identity{}, err
	}
	if keyCount >= ReplayKeyLimit {
		return Identity{}, domain.ErrLimitExceeded
	}
	n, err := a.r.CountRemotePairingReplays(ctx)
	if err != nil {
		return Identity{}, err
	}
	if n >= 10000 {
		return Identity{}, domain.ErrLimitExceeded
	}
	accepted, err := a.r.ClaimRemotePairingReplay(ctx, verified.Thumbprint, crypto.ArtifactVerifier(verified.JTI), verified.IssuedAt.Add(pairing.MaxProofAge+pairing.MaxFutureSkew))
	if err != nil {
		return Identity{}, err
	}
	if !accepted {
		return Identity{}, domain.ErrUnauthenticated
	}
	request.ResponseProof = response
	if binding.Protocol == 1 && request.LegacyAccepted != nil {
		request.LegacyAccepted(c.ID)
	}
	return Identity{Principal: c.PrincipalID, Artifact: string(crypto.ArtifactInstanceConn), Class: domain.ClassInstanceConn, CredentialID: c.ID, CreatedAt: c.CreatedAt, LastSeenAt: c.LastUsedAt}, nil
}

// verifyPairedRequest follows the protocol stored on the connection, never the
// shape of the presented proof.
func verifyPairedRequest(c RemotePairedConnection, token string, request *PairedRequest, now time.Time) (pairing.VerifiedDPoP, string, error) {
	refuse := func() (pairing.VerifiedDPoP, string, error) {
		return pairing.VerifiedDPoP{}, "", domain.ErrUnauthenticated
	}
	expected := pairing.DPoPExpectation{Method: "GET", URL: c.Origin + "/api/v1/instance/directory", AccessToken: token, Now: now}
	switch c.Protocol {
	case 1:
		expected.Thumbprint = c.Thumbprint
		verified, err := pairing.VerifyDPoP(request.Proof, expected)
		if err != nil {
			return refuse()
		}
		return verified, "", nil
	case 2:
		if request.OpenKey == nil || len(request.Binding) == 0 || len(c.PoPKeySealed) == 0 {
			return refuse()
		}
		key, err := request.OpenKey(c.ConnectionID, c.PoPKeySealed)
		if err != nil {
			return pairing.VerifiedDPoP{}, "", err
		}
		defer crypto.Zero(key)
		verified, err := pairing.VerifyRequestProof(request.Proof, key, request.Binding, expected)
		if err != nil {
			return refuse()
		}
		response, err := pairing.ResponseProof(key, request.Binding, verified.JTI)
		if err != nil {
			return pairing.VerifiedDPoP{}, "", err
		}
		verified.Thumbprint = c.Thumbprint
		return verified, response, nil
	}
	return refuse()
}
