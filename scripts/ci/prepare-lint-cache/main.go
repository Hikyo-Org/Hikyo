// Prepare compiler export data before the lint suite's test timeout starts.
// Its repository loads cover tagged and non-host platforms, whose dependencies
// are not populated by the ordinary host build or vet steps on a cold runner.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/lint"
)

func main() {
	if err := prepare(); err != nil {
		fmt.Fprintf(os.Stderr, "prepare lint cache: %v\n", err)
		os.Exit(1)
	}
}

func prepare() error {
	dir, err := os.MkdirTemp("", "hikyo-lint-cache-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, ctx := range lint.Contexts {
		overlay, err := ctx.WriteOverlay(dir)
		if err != nil {
			return fmt.Errorf("%s overlay: %w", ctx.Name, err)
		}
		// No -test: it compiles every test package, and vet needs only the few that
		// another package imports. Those, and the third-party packages only tests
		// import, compile inside the lint test (docs/adr/lint-analysis-driver.md).
		args := []string{"list", "-export"}
		args = append(args, ctx.BuildFlags...)
		if overlay != "" {
			args = append(args, "-overlay="+overlay)
		}
		args = append(args, lint.Module+"/...")
		fmt.Printf("prepare lint cache: %s\n", ctx.Name)
		started := time.Now()
		cmd := exec.Command("go", args...)
		cmd.Env = ctx.Env()
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", ctx.Name, err)
		}
		fmt.Printf("prepare lint cache: %s completed in %.1fs\n", ctx.Name, time.Since(started).Seconds())
	}
	return nil
}
