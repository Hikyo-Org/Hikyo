// Command ci-auto-retry runs the opt-in CI retry control. Run only from trusted
// default-branch tooling; it never executes PR code.
package main

import (
	"fmt"
	"os"

	"github.com/Hikyo-Org/hikyo/scripts/ci/autoretry"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: ci-auto-retry post|toggle|locate|rerun|requeue")
		os.Exit(2)
	}
	if err := autoretry.Control(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "ci auto-retry:", err)
		os.Exit(1)
	}
}
