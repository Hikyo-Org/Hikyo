package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net/url"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/remotefetch"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

const pairingOriginConfigurationError = service.PairingOriginConfigurationMessage

// Capture one immutable generation's serving identity. In particular, neither
// construction nor the configuration status performs DNS or network discovery.
func newPairingIdentity(cfg *config.Config, certificate *managedCertificate, fetcher *remotefetch.Client) (string, func(context.Context) (string, error)) {
	origin, explicit, override := cfg.ExternalOrigin, cfg.ExternalOriginExplicit, cfg.PairingSPKIPin
	canonical, err := remotefetch.CanonicalRemoteURL(origin)
	configurationError := ""
	if !explicit || err != nil || origin != canonical {
		configurationError = pairingOriginConfigurationError
	}
	// Either chain can be the one a probe receives, so both are anchors.
	var nativeLeaves []*x509.Certificate
	if certificate != nil {
		for _, pair := range []*tls.Certificate{certificate.pair, certificate.pq} {
			if pair != nil && pair.Leaf != nil {
				nativeLeaves = append(nativeLeaves, pair.Leaf)
			}
		}
	}
	return configurationError, func(ctx context.Context) (string, error) {
		if configurationError != "" {
			return "", service.ErrPairingOriginConfiguration
		}
		if err := ctx.Err(); err != nil {
			return "", service.ErrPairingTLSConfiguration
		}
		if override != "" {
			decoded, err := base64.StdEncoding.Strict().DecodeString(override)
			if err != nil || len(decoded) != 32 || base64.StdEncoding.EncodeToString(decoded) != override {
				return "", service.ErrPairingTLSConfiguration
			}
			return override, nil
		}
		u, _ := url.Parse(origin) // canonical HTTPS origin checked above
		host, err := remotefetch.ASCIIHost(u.Hostname())
		if err != nil {
			return "", service.ErrPairingTLSConfiguration
		}
		now := time.Now()
		var trusted []*x509.Certificate
		for _, leaf := range nativeLeaves {
			if !now.Before(leaf.NotBefore) && now.Before(leaf.NotAfter) && leaf.VerifyHostname(host) == nil {
				trusted = append(trusted, leaf)
			}
		}
		if fetcher != nil {
			if pin, err := fetcher.PairingSPKIPin(ctx, origin, trusted...); err == nil {
				return pin, nil
			}
		}
		// Never disclose addresses, certificates, DNS results or proxy credentials.
		return "", service.ErrPairingTLSConfiguration
	}
}
