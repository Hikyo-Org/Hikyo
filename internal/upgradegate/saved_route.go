package upgradegate

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/Hikyo-Org/hikyo/internal/securefile"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// WriteSavedRoute replaces the route hint at path with the plan's route.
func WriteSavedRoute(path string, plan upgradecompat.Plan) error {
	raw, err := plan.Saved()
	if err != nil {
		return err
	}
	return securefile.WriteAtomic(path, raw, 0600)
}

// ReadSavedRoute returns the route hint at path, or nil when there is none. A file that cannot be
// used is only worth a warning: without a hint the route is searched for.
func ReadSavedRoute(ctx context.Context, path string) *upgradecompat.SavedRoute {
	raw, err := readSavedRouteFile(path)
	if err == nil {
		var saved *upgradecompat.SavedRoute
		if saved, err = upgradecompat.ParseSavedRoute(raw); err == nil {
			return saved
		}
	}
	if !errors.Is(err, os.ErrNotExist) {
		slog.WarnContext(ctx, "cannot use the saved upgrade route; searching for the route instead", "path", path, "err", err)
	}
	return nil
}

func (r Request) savedRoutePath() string {
	return filepath.Join(r.StateDirectory, "upgrade-route.json")
}

func (r Request) savedRoute(ctx context.Context) *upgradecompat.SavedRoute {
	if r.StateDirectory == "" {
		return nil
	}
	return ReadSavedRoute(ctx, r.savedRoutePath())
}

// saveRoute is called just before the route's first step is recorded. The writers have already
// stopped by then and the search remains, so a failure is a warning.
func (r Request) saveRoute(ctx context.Context, plan upgradecompat.Plan) {
	if r.StateDirectory == "" {
		return
	}
	if err := WriteSavedRoute(r.savedRoutePath(), plan); err != nil {
		slog.WarnContext(ctx, "cannot save the upgrade route; a resume will search for it", "path", r.savedRoutePath(), "err", err)
	}
}
