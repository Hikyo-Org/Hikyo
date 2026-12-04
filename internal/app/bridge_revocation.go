package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
)

// revocationLookup is the gate's lazy revocation hook.
type revocationLookup = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error)

func guardBridgesWith(ctx context.Context, lookup revocationLookup, bundle upgradebundle.Bundle) upgradebundle.Bundle {
	snapshot := bundle.Snapshot()
	return bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return lookup(ctx, snapshot) })
}

// loadGuardedBundle loads and authenticates a bundle for a command that can mint or
// consume upgrade evidence, with the revocation guard attached. These commands
// never call upgradebundle.Load directly (a test enforces it), so none can skip it.
func loadGuardedBundle(ctx context.Context, cfg *config.Config, directory string, pinned releasetrust.PinnedTrust, floor releaseidentity.SnapshotFloor) (upgradebundle.Bundle, error) {
	return loadGuardedBundleWith(ctx, bridgeRevocation(cfg), directory, pinned, floor)
}

func loadGuardedBundleWith(ctx context.Context, lookup revocationLookup, directory string, pinned releasetrust.PinnedTrust, floor releaseidentity.SnapshotFloor) (upgradebundle.Bundle, error) {
	bundle, err := upgradebundle.Load(ctx, directory, pinned, floor)
	if err != nil {
		return upgradebundle.Bundle{}, err
	}
	return guardBridgesWith(ctx, lookup, bundle), nil
}

// onceRevocation remembers each snapshot's answer, so a discovery that reloads its growing
// bundle several times fetches the list once. Only answers are remembered: a refusal is
// asked again, and a route that never uses a bridge never asks.
func onceRevocation(lookup revocationLookup) revocationLookup {
	answers := map[releaseidentity.Digest][]releaseidentity.Digest{}
	return func(ctx context.Context, snapshot releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
		if revoked, ok := answers[snapshot.Digest()]; ok {
			return revoked, nil
		}
		revoked, err := lookup(ctx, snapshot)
		if err == nil {
			answers[snapshot.Digest()] = revoked
		}
		return revoked, err
	}
}

// newRevocationFetcher is the production https client; tests replace it to reach a
// local server the production client would not trust.
var newRevocationFetcher = func(address string, proxy func(*http.Request) (*url.URL, error)) (bridgerevocation.Fetcher, error) {
	return bridgerevocation.NewHTTPFetcherWithProxy(address, proxy)
}

// bridgeRevocation builds the gate's lazy revocation lookup from configuration.
// A bad setting is not reported until a route actually needs a recovery bridge,
// where it refuses that route; ordinary upgrades never reach it.
func bridgeRevocation(cfg *config.Config) revocationLookup {
	return func(ctx context.Context, snapshot releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
		mode, err := bridgerevocation.ParseMode(cfg.Upgrade.RevocationCheck)
		if err != nil {
			return nil, err
		}
		directory := cfg.Upgrade.RevocationDirectory
		if directory == "" {
			directory = cfg.Upgrade.StateDirectory
		}
		if directory == "" {
			return nil, errors.New("a recovery bridge needs HIKYO_UPGRADE_STATE_DIR to record the revocation list floor")
		}
		checker := bridgerevocation.Checker{Mode: mode, Directory: directory}
		if peer := cfg.Upgrade.RevocationPeer; peer != nil {
			checker.Peer = &bridgerevocation.Peer{Directory: peer.Directory, UID: peer.UID, GID: peer.GID, Owner: peer.Owner, Repair: peer.Repair}
		}
		if mode == bridgerevocation.Online {
			address := cfg.Upgrade.RevocationURL
			if address == "" {
				address = bridgerevocation.DefaultURL
			}
			proxy := http.ProxyFromEnvironment
			if settings := cfg.Upgrade.RevocationProxy; settings != nil {
				proxy = bridgerevocation.ProxyFrom(settings.HTTP, settings.HTTPS, settings.None)
			}
			fetcher, err := newRevocationFetcher(address, proxy)
			if err != nil {
				return nil, err
			}
			checker.Fetcher = fetcher
		}
		result, err := checker.Check(ctx, snapshot)
		if err != nil {
			return nil, err
		}
		if result.Outcome == bridgerevocation.Checked {
			diagnostics.Printf(ctx, 1, "Recovery bridge revocation check: %s (list sequence %d)", result.Outcome, result.Sequence)
		} else {
			// The stored list (sequence 0 when none) still applies; for anything newer only
			// not_after limits a bridge, and that must be visible at the default level.
			slog.WarnContext(ctx, "recovery bridge revocation list is not fresh; the stored list applies and only not_after limits a bridge against newer revocations", "outcome", string(result.Outcome), "stored_sequence", result.Sequence)
		}
		return result.Revoked, nil
	}
}
