//go:build !darwin && !linux

package upgradeassembly

import (
	"errors"
	"os"
)

// OpenDocument opens name below root as a release document.
func OpenDocument(_ *os.Root, _ string) (*os.File, error) {
	return nil, errors.New("offline bundle assembly requires Linux or macOS filesystem semantics")
}

// PublishDirectory publishes stage at output.
func PublishDirectory(_, _ string) error {
	return errors.New("offline bundle assembly requires atomic no-replace rename")
}
