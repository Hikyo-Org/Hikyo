//go:build unix

package bridgerevocation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// effectiveUID is the user this program runs as; tests replace it.
var effectiveUID = os.Geteuid

// ownedByThisUser refuses a folder that another user owns: files created there would belong
// to this program's user, and the folder's owner could not read them.
func ownedByThisUser(directory string) error {
	var stat unix.Stat_t
	if err := unix.Stat(directory, &stat); err != nil {
		return fmt.Errorf("recovery bridge revocation folder %s: %w", directory, err)
	}
	if int(stat.Uid) != effectiveUID() {
		return fmt.Errorf("the recovery bridge revocation folder %s belongs to user ID %d, not to this program's user (ID %d), so nothing is created in it; run the command as the folder's owner", directory, stat.Uid, effectiveUID())
	}
	return nil
}

// inspect requires the folder and every revocation file in it to be the service user's,
// without following links.
func (p Peer) inspect() error {
	var stat unix.Stat_t
	if err := unix.Lstat(p.Directory, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || int(stat.Uid) != p.UID {
		return fmt.Errorf("%s is not a folder owned by %s", p.Directory, p.Owner)
	}
	var foreign, odd []string
	for _, name := range []string{storeFile, floorFile, lockFile} {
		path := filepath.Join(p.Directory, name)
		if err := unix.Lstat(path, &stat); errors.Is(err, unix.ENOENT) {
			continue
		} else if err != nil {
			return err
		}
		switch {
		case stat.Mode&unix.S_IFMT != unix.S_IFREG:
			odd = append(odd, path)
		case int(stat.Uid) != p.UID:
			foreign = append(foreign, path)
		}
	}
	var problems []string
	if len(odd) > 0 {
		problems = append(problems, "not a regular file: "+strings.Join(odd, " "))
	}
	if len(foreign) > 0 {
		files := strings.Join(foreign, " ")
		problems = append(problems, fmt.Sprintf("owned by another user than %s: %s. To repair, as root: 1. chown -h %s %s 2. chmod 0600 %s 3. run hikyo upgrade again", p.Owner, files, p.Owner, files, files))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// repair offers Repair this program's own state files in the peer folder: regular files with
// one link, found without following links, in a folder of the service user.
func (p Peer) repair() error {
	var stat unix.Stat_t
	if err := unix.Lstat(p.Directory, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR || int(stat.Uid) != p.UID {
		return nil // inspect refuses
	}
	var own []string
	for _, name := range []string{storeFile, floorFile, lockFile} {
		path := filepath.Join(p.Directory, name)
		if unix.Lstat(path, &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG && int(stat.Uid) == effectiveUID() && stat.Nlink == 1 {
			own = append(own, path)
		}
	}
	if len(own) == 0 {
		return nil
	}
	return p.Repair(own, func() ([]string, error) {
		var changed []string
		for _, path := range own {
			if err := p.handOver(path); err != nil {
				return changed, err
			}
			changed = append(changed, path)
		}
		return changed, nil
	})
}

// handOver gives one file to the service user through its own descriptor, so a file swapped
// in after the listing is refused rather than changed.
func (p Peer) handOver(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = unix.Close(fd) }()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || int(stat.Uid) != effectiveUID() || stat.Nlink != 1 {
		return fmt.Errorf("%s changed before it could be handed to %s", path, p.Owner)
	}
	if err := unix.Fchmod(fd, 0o600); err != nil {
		return &os.PathError{Op: "chmod", Path: path, Err: err}
	}
	if err := unix.Fchown(fd, p.UID, p.GID); err != nil {
		return &os.PathError{Op: "chown", Path: path, Err: err}
	}
	return nil
}

// read opens a file of the peer folder without following a link or waiting on a pipe, and reads
// it only if it is a regular file of the service user within the size limit.
func (p Peer) read(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || int(stat.Uid) != p.UID {
		return nil, fmt.Errorf("%s must be a regular file of %s", path, p.Owner)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxStateFile+1))
	if err == nil && len(raw) > maxStateFile {
		err = fmt.Errorf("%s exceeds %d bytes", path, maxStateFile)
	}
	return raw, err
}
