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
		problems = append(problems, fmt.Sprintf("owned by another user than %s: %s. Hand them to the service user, without following links: chown -h %s %s", p.Owner, strings.Join(foreign, " "), p.Owner, strings.Join(foreign, " ")))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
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
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || int(stat.Uid) != p.UID || stat.Size > maxStateFile {
		return nil, fmt.Errorf("%s must be a regular file of %s, at most %d bytes", path, p.Owner, maxStateFile)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxStateFile+1))
	if err == nil && len(raw) > maxStateFile {
		err = fmt.Errorf("%s exceeds %d bytes", path, maxStateFile)
	}
	return raw, err
}
