package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/adapter/encryptedwebhook"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// activateEncryptedWebhookEndpoints validates the operator registry before the
// server serves. Any endpoint whose confirmed fingerprint does not match its
// origin, keys, and generation refuses the whole boot: a changed host or key
// is a new trust boundary that an instance admin must re-confirm.
func activateEncryptedWebhookEndpoints(cfg *config.EncryptedWebhookConfig) (encryptedWebhookEndpoints, error) {
	if cfg == nil {
		return nil, nil
	}
	signer, err := webhookenvelope.ParseSigningKeyPEM(cfg.SigningKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("encrypted webhook: %w", err)
	}
	var signerPQ *webhookenvelope.MLDSASigner
	if len(cfg.SigningKeyMLDSA65PEM) > 0 {
		if signerPQ, err = webhookenvelope.ParseMLDSASigningKeyPEM(cfg.SigningKeyMLDSA65PEM); err != nil {
			return nil, fmt.Errorf("encrypted webhook: %w", err)
		}
	}
	out := make(encryptedWebhookEndpoints, len(cfg.Targets))
	for _, target := range cfg.Targets {
		endpointConfig := encryptedwebhook.EndpointConfig{
			ID: target.ID, InstanceID: cfg.InstanceID, Origin: target.Origin, RecipientKey: target.RecipientKey,
			AckKey: target.AckKey, Generation: target.Generation, Timeout: target.Timeout,
			MaxResponseBytes: target.MaxResponseBytes, ConfirmedFingerprint: target.ConfirmedFingerprint, Signer: signer,
			Protocol: target.Protocol, AckKeyMLDSA65: target.AckKeyMLDSA65,
		}
		if target.Protocol >= 2 {
			endpointConfig.SignerPQ = signerPQ
		}
		endpointConfig.PreSharedKey = target.PreSharedKey
		endpointConfig.CABundlePEM = target.CABundlePEM
		endpoint, err := encryptedwebhook.NewEndpoint(endpointConfig)
		if err != nil {
			return nil, fmt.Errorf("encrypted webhook: %w", err)
		}
		out[endpoint.Origin()] = endpoint
	}
	return out, nil
}

// protocolFloorError lists the targets whose origin has a newer floor.
type protocolFloorError struct{ targets string }

func (e protocolFloorError) Error() string {
	return "encrypted webhook: an origin that confirmed a delivery with a newer protocol cannot go back to an older one: raise the protocol of targets " + e.targets
}

// checkWebhookProtocolFloors refuses a registry that goes back to an older protocol than
// the one an origin has already confirmed a delivery with (R-1128-B). The registry is read
// at start, so after boot this refuses a node when something else raised the floor: another
// replica, or a row that was added by hand.
func checkWebhookProtocolFloors(endpoints encryptedWebhookEndpoints, floors []adapter.ProtocolFloor) error {
	var refused []string
	for _, floor := range floors {
		if endpoint := endpoints[floor.Origin]; endpoint != nil && endpoint.Protocol() < floor.Protocol {
			refused = append(refused, fmt.Sprintf("%s (%s, protocol %d, needs at least %d)", endpoint.ID(), floor.Origin, endpoint.Protocol(), floor.Protocol))
		}
	}
	if len(refused) > 0 {
		return protocolFloorError{targets: strings.Join(refused, ", ")}
	}
	return nil
}

// checkProtocol1Webhooks applies the protocol 1 deprecation (DEC-25) to an
// activated registry: a new install refuses it, an existing install warns at
// every activation and gets the returned deadline for diagnostics.
func checkProtocol1Webhooks(ctx context.Context, cfg *config.EncryptedWebhookConfig, readProfile func(context.Context) (store.InstallProfile, error), log *slog.Logger) (*service.Protocol1Webhooks, error) {
	if cfg == nil {
		return nil, nil
	}
	var ids []string
	for _, target := range cfg.Targets {
		if target.Protocol <= 1 {
			ids = append(ids, target.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	profile, err := readProfile(ctx)
	if err != nil {
		return nil, fmt.Errorf("encrypted webhook: %w", err)
	}
	if profile.Fresh {
		return nil, fmt.Errorf("encrypted webhook: protocol 1 is deprecated and a new installation refuses it: set protocol 2 or 3 on targets %s", strings.Join(ids, ", "))
	}
	legacy := &service.Protocol1Webhooks{Targets: len(ids), DegradedAfter: domain.Protocol1DegradedFrom}
	log.Warn("encrypted webhook protocol 1 is deprecated; move these targets to protocol 3",
		"targets", ids, "degraded_after", legacy.DegradedAfter.UTC().Format(time.DateOnly))
	return legacy, nil
}
