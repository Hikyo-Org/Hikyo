//go:build !linux && !windows

package filedurability

import "golang.org/x/sys/unix"

// SyncFilesystems requests a flush of every filesystem, like sync(1). It needs
// no access to any directory, so it covers one the caller may not open.
func SyncFilesystems() error { return unix.Sync() }
