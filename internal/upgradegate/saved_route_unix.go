//go:build linux || darwin

package upgradegate

import (
	"io"
	"os"

	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"golang.org/x/sys/unix"
)

// readSavedRouteFile reads one byte past the bound at most, so the parser refuses a larger file.
func readSavedRouteFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	if err := operatorSecure(file, false); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(file, upgradecompat.MaxSavedRouteBytes+1))
}
