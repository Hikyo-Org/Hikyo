package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// runAdminProjectKeys is `hikyo admin project-keys status | clean --confirm`.
func runAdminProjectKeys(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, out io.Writer) error {
	usage := errors.New("usage: hikyo admin project-keys status | clean --confirm")
	if len(args) == 0 || (args[0] != "status" && args[0] != "clean") {
		return usage
	}
	fs := flag.NewFlagSet("admin project-keys "+args[0], flag.ContinueOnError)
	fs.SetOutput(out)
	confirm := new(bool)
	if args[0] == "clean" {
		fs.BoolVar(confirm, "confirm", false, "confirm deleting the keys of projects that do not exist")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usage
	}
	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()
	keys := &service.ProjectKeys{DB: auth.DB}
	if *confirm {
		result, err := keys.BreakGlassDeleteUnused(ctx)
		if err != nil {
			return fmt.Errorf("at least %d unused project keys were deleted before this error: %w", result.Deleted, err)
		}
		_, err = fmt.Fprintf(out, "deleted %d unused project keys; kept all %d keys in use\n", result.Deleted, result.InUse)
		return err
	}
	counts, err := keys.Counts(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "projects: %d\nkeys in use: %d\nunused keys: %d\n", counts.Projects, counts.InUse, counts.Unused); err != nil {
		return err
	}
	if args[0] == "clean" && counts.Unused > 0 {
		return fmt.Errorf("nothing was deleted: clean would delete the %d unused keys, and a deleted key only comes back from a backup. Make a backup, then pass --confirm", counts.Unused)
	}
	return nil
}
