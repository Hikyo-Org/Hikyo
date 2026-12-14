package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/pairing"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// pairingProofContextKey carries a paired directory request's
// *service.PairedRequest; pairingChannelContextKey carries the redemption
// connection's tls-exporter value.
type pairingProofContextKey struct{}
type pairingChannelContextKey struct{}

const pairingRedeemRoute = "/api/v1/auth/pairing/v2/redeem"

// channelBinding is empty unless the connection that reached this listener is
// strict hybrid TLS; every consumer refuses an empty value.
func channelBinding(r *http.Request) []byte {
	binding, err := pairing.ChannelBinding(r.TLS)
	if err != nil {
		return nil
	}
	return binding
}

type RemotePairingService interface {
	Prepare(context.Context, service.Actor, service.PreparePairingRequest) (service.PairingPrepared, error)
	CreateInvite(context.Context, service.Actor, service.CreatePairingInvite) (service.PairingInviteCreated, error)
	ListInvites(context.Context, service.Actor) (service.PairingInviteList, error)
	RevokeInvite(context.Context, service.Actor, string) error
	Pair(context.Context, service.Actor, service.PairRemoteRequest) (service.RemoteView, error)
	Redeem(context.Context, string, []byte, []byte) (service.PairingRedeemed, error)
}

func (a *API) PrepareRemotePairing(ctx context.Context, req apigen.PrepareRemotePairingRequestObject) (apigen.PrepareRemotePairingResponseObject, error) {
	var input service.PreparePairingRequest
	if req.Body != nil {
		input.Phrase = req.Body.Phrase
		input.WordCount = req.Body.WordCount
	}
	result, err := a.Pairings.Prepare(ctx, service.Bearer(bearer(ctx)), input)
	if err != nil {
		return nil, err
	}
	return apigen.PrepareRemotePairing201JSONResponse{Phrase: result.Phrase, RequesterState: result.RequesterState, ExpiresAt: result.ExpiresAt}, nil
}
func (a *API) CreateRemotePairingInvite(ctx context.Context, req apigen.CreateRemotePairingInviteRequestObject) (apigen.CreateRemotePairingInviteResponseObject, error) {
	result, err := a.Pairings.CreateInvite(ctx, service.Bearer(bearer(ctx)), service.CreatePairingInvite{Phrase: req.Body.Phrase, Label: req.Body.Label, InviteLifetime: time.Duration(req.Body.InviteLifetimeSeconds) * time.Second, CredentialLifetime: time.Duration(req.Body.CredentialLifetimeSeconds) * time.Second})
	if err != nil {
		return nil, err
	}
	return apigen.CreateRemotePairingInvite201JSONResponse{Invite: wirePairingInvite(result.Invite), InviteBundle: result.InviteBundle}, nil
}
func (a *API) ListRemotePairingInvites(ctx context.Context, _ apigen.ListRemotePairingInvitesRequestObject) (apigen.ListRemotePairingInvitesResponseObject, error) {
	rows, err := a.Pairings.ListInvites(ctx, service.Bearer(bearer(ctx)))
	if err != nil {
		return nil, err
	}
	items := make([]apigen.RemotePairingInvite, 0, len(rows.Items))
	for _, i := range rows.Items {
		items = append(items, wirePairingInvite(i))
	}
	out := apigen.ListRemotePairingInvites200JSONResponse{Items: items, Count: len(items), Origin: rows.Origin}
	if rows.ConfigurationError != "" {
		out.ConfigurationError = &rows.ConfigurationError
	}
	return out, nil
}
func (a *API) RevokeRemotePairingInvite(ctx context.Context, req apigen.RevokeRemotePairingInviteRequestObject) (apigen.RevokeRemotePairingInviteResponseObject, error) {
	if err := a.Pairings.RevokeInvite(ctx, service.Bearer(bearer(ctx)), req.Invite); err != nil {
		return nil, err
	}
	return apigen.RevokeRemotePairingInvite204Response{}, nil
}
func (a *API) PairRemote(ctx context.Context, req apigen.PairRemoteRequestObject) (apigen.PairRemoteResponseObject, error) {
	result, err := a.Pairings.Pair(ctx, service.Bearer(bearer(ctx)), service.PairRemoteRequest{Name: req.Body.Name, RequesterState: req.Body.RequesterState, InviteBundle: req.Body.InviteBundle})
	if err != nil {
		return nil, err
	}
	return apigen.PairRemote201JSONResponse(wireRemote(result)), nil
}
func (a *API) RedeemRemotePairing(ctx context.Context, req apigen.RedeemRemotePairingRequestObject) (apigen.RedeemRemotePairingResponseObject, error) {
	release, err := a.enterWorkspaceAdmission(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	clientMAC, err := base64.RawURLEncoding.Strict().DecodeString(req.Body.ClientMac)
	if err != nil {
		return nil, service.ErrPairingInvalid
	}
	channel, _ := ctx.Value(pairingChannelContextKey{}).([]byte)
	result, err := a.Pairings.Redeem(ctx, req.Body.InviteCapability, clientMAC, channel)
	if err != nil {
		return nil, err
	}
	return apigen.RedeemRemotePairing201JSONResponse{ConnectionId: result.ConnectionID, ServerMac: base64.RawURLEncoding.EncodeToString(result.ServerMAC)}, nil
}

// StartRemotePairing and FinishRemotePairing stay in the frozen contract and
// always refuse: pairing protocol v1 enrolls nothing.
func (a *API) StartRemotePairing(context.Context, apigen.StartRemotePairingRequestObject) (apigen.StartRemotePairingResponseObject, error) {
	return nil, service.ErrPairingRetired
}
func (a *API) FinishRemotePairing(context.Context, apigen.FinishRemotePairingRequestObject) (apigen.FinishRemotePairingResponseObject, error) {
	return nil, service.ErrPairingRetired
}
func wirePairingInvite(i service.PairingInviteView) apigen.RemotePairingInvite {
	out := apigen.RemotePairingInvite{Id: i.ID, Label: i.Label, Origin: i.Origin, SpkiPin: i.SPKIPin, CreatedAt: i.CreatedAt, ExpiresAt: i.ExpiresAt, CredentialExpiresAt: i.CredentialExpiresAt}
	if !i.RevokedAt.IsZero() {
		v := i.RevokedAt
		out.RevokedAt = &v
	}
	if !i.ConsumedAt.IsZero() {
		v := i.ConsumedAt
		out.ConsumedAt = &v
	}
	return out
}
