package upgradeassembly

import (
	"os"

	"golang.org/x/sys/unix"
)

// OpenDocument opens name below root as a release document.
func OpenDocument(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
}

// PublishDirectory publishes stage at output.
func PublishDirectory(stage, output string) error {
	return unix.RenamexNp(stage, output, unix.RENAME_EXCL)
}
