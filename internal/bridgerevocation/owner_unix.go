//go:build unix

package bridgerevocation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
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

// folder opens the peer folder without following a link and returns it only if it is a folder of
// the service user. The repair and the inspection work through this descriptor, so a folder
// swapped for a link after it was opened is never followed.
func (p Peer) folder() (int, error) {
	fd, err := unix.Open(p.Directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return -1, &os.PathError{Op: "open", Path: p.Directory, Err: err}
	} else if err != nil {
		return -1, fmt.Errorf("%s is not a folder owned by %s: %w", p.Directory, p.Owner, err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || int(stat.Uid) != p.UID {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("%s is not a folder owned by %s", p.Directory, p.Owner)
	}
	// The service saves its state by creating a file in this folder, renaming it there and
	// opening the folder to read, to sync the rename.
	if stat.Mode&0o700 != 0o700 {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("%s has no owner read, write and search permission, so the service could not save its revocation state there. It was left unchanged, and no command that changes it is given. To inspect it, read only: ls -lnd -- %s. A correct Hikyo revocation folder is a folder owned by %s that its owner can read, write and search, such as mode 0700", p.Directory, shellWords([]string{p.Directory}), p.Owner)
	}
	return fd, nil
}

// inspect requires the folder and every revocation file in it to be the service user's,
// without following links.
func (p Peer) inspect() error {
	dir, err := p.folder()
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dir) }()
	var foreign, misModed, odd, locked, unreadable []string
	for _, name := range []string{storeFile, floorFile, lockFile} {
		path := filepath.Join(p.Directory, name)
		var stat unix.Stat_t
		if err := unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, unix.ENOENT) {
			continue
		} else if err != nil {
			return err
		}
		// flock opens the lock for reading (0640 and 0440 do); the service reads its list and
		// floor and saves them as 0600.
		usable := stat.Mode&0o600 == 0o600
		if name == lockFile {
			usable = stat.Mode&0o400 != 0
		}
		switch {
		case stat.Mode&unix.S_IFMT != unix.S_IFREG:
			odd = append(odd, path)
		case int(stat.Uid) != p.UID:
			foreign = append(foreign, path)
			if !usable {
				misModed = append(misModed, path)
			}
		case name == lockFile && !usable:
			unreadable = append(unreadable, path)
		case !usable:
			locked = append(locked, path)
		}
	}
	// The service also saves its check record here, by renaming a file over it. Only a folder in
	// its place makes that rename fail, but root refuses anything but a regular file there (a
	// symlink, FIFO, socket or folder) on purpose. Only the type matters: it is never read back.
	var record unix.Stat_t
	if err := unix.Fstatat(dir, checkFile, &record, unix.AT_SYMLINK_NOFOLLOW); err == nil && record.Mode&unix.S_IFMT != unix.S_IFREG {
		odd = append(odd, filepath.Join(p.Directory, checkFile))
	} else if err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	// Root's own files: chown alone repairs one whose mode the service can use. One that also
	// needs a mode gets the hand-over, which sets both through one descriptor.
	var handable, handOver, byHand []string
	for _, path := range foreign {
		file, err := ownState(dir, path)
		switch {
		case err != nil:
			byHand = append(byHand, path)
			continue
		case slices.Contains(misModed, path):
			handOver = append(handOver, path)
		default:
			handable = append(handable, path)
		}
		_ = file.Close()
	}
	var problems []string
	if len(odd) > 0 {
		problems = append(problems, "not a regular file: "+strings.Join(odd, " "))
	}
	if len(handable) > 0 {
		problems = append(problems, fmt.Sprintf("owned by another user than %s: %s. To repair, as root: 1. chown -h %s %s 2. run hikyo upgrade again", p.Owner, strings.Join(handable, " "), p.Owner, shellWords(handable)))
	}
	if len(handOver) > 0 {
		problems = append(problems, fmt.Sprintf("owned by another user than %s and without the mode the service saves (0600): %s. To repair, run hikyo upgrade again from a terminal and answer yes when it offers to hand them to %s with mode 0600", p.Owner, strings.Join(handOver, " "), p.Owner))
	}
	if len(byHand) > 0 {
		problems = append(problems, fmt.Sprintf("owned by another user than %s and not this program's own revocation state (another owner, more than one link, or content that is not a revocation file): %s", p.Owner, strings.Join(byHand, " ")))
	}
	if len(locked) > 0 {
		problems = append(problems, fmt.Sprintf("without owner read and write permission, so not as the service saves it (mode 0600, through a new file renamed in its folder): %s", strings.Join(locked, " ")))
	}
	if len(unreadable) > 0 {
		problems = append(problems, fmt.Sprintf("a lock without owner read permission, so the service could not open it: %s", strings.Join(unreadable, " ")))
	}
	// Owner decision 2026-12-05: a file that is not root's own state gets read-only steps only.
	if unknown := append(append(append(slices.Clip(odd), byHand...), locked...), unreadable...); len(unknown) > 0 {
		files := shellWords(unknown)
		problems = append(problems, fmt.Sprintf("these files were left unchanged, and no command that changes them is given. To inspect them, read only: 1. ls -lnd -- %s 2. stat -- %s. A correct Hikyo revocation file there is a regular file with one link (not a link, pipe or folder), owned by %s, with mode 0600", files, files, p.Owner))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// shellWords quotes each path as one word for a POSIX shell, so a printed command names exactly
// these files whatever their names hold.
func shellWords(paths []string) string {
	words := make([]string, len(paths))
	for i, path := range paths {
		words[i] = "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
}

// repair offers Repair this program's own state files in the peer folder (see ownState), in a
// folder of the service user.
func (p Peer) repair() ([]string, error) {
	dir, err := p.folder()
	if err != nil {
		return nil, nil // inspect refuses
	}
	defer func() { _ = unix.Close(dir) }()
	var own []string
	for _, name := range []string{storeFile, floorFile, lockFile} {
		path := filepath.Join(p.Directory, name)
		if file, err := ownState(dir, path); err == nil {
			_ = file.Close()
			own = append(own, path)
		}
	}
	if len(own) == 0 {
		return nil, nil
	}
	var changed []string
	err = p.Repair(own, func() ([]string, error) {
		for _, path := range own {
			if err := p.handOver(dir, path); err != nil {
				return changed, err
			}
			changed = append(changed, path)
		}
		return changed, nil
	})
	return changed, err
}

// handOver gives one file to the service user through the descriptor ownState checked, so a
// file swapped in after the listing is refused rather than changed.
func (p Peer) handOver(dir int, path string) error {
	file, err := ownState(dir, path)
	if err != nil {
		return fmt.Errorf("%s changed before it could be handed to %s: %w", path, p.Owner, err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	return file.Chown(p.UID, p.GID)
}

// ownState opens a revocation file in the folder dir (path names it there) without following a
// link or waiting on a pipe and returns it only if it is this program's own state: a regular file
// of this program's user with one link and the content its name requires (an empty lock, or a
// store or floor that parses strictly). The service user names the files in its folder, so a
// name alone proves nothing.
func ownState(dir int, path string) (*os.File, error) {
	fd, err := unix.Openat(dir, filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = file.Close()
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || int(stat.Uid) != effectiveUID() || stat.Nlink != 1 {
		_ = file.Close()
		return nil, fmt.Errorf("%s is not a regular file of user ID %d with one link", path, effectiveUID())
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxStateFile+1))
	if err == nil && !stateContent(filepath.Base(path), raw) {
		err = fmt.Errorf("%s does not hold this program's revocation state", path)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func stateContent(name string, raw []byte) bool {
	if len(raw) > maxStateFile {
		return false
	}
	switch name {
	case lockFile:
		return len(raw) == 0
	case storeFile:
		var stored storedList
		return definitions.DecodeStrict(raw, &stored) == nil && len(stored.List) > 0 && len(stored.Signature) > 0
	case floorFile:
		_, err := parseFloors(raw)
		return err == nil
	}
	return false
}

// lock takes the service's persistence lock, shared, so that no save of the service is read
// half done. It opens the service's own lock file for reading and never creates it or changes
// its owner or mode. A service that never saved has none, and then there is nothing to hold.
func (p Peer) lock() (func(), error) {
	path := filepath.Join(p.Directory, lockFile)
	dir, err := p.folder()
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dir) }()
	fd, err := unix.Openat(dir, lockFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open the service's revocation lock: %w", &os.PathError{Op: "open", Path: path, Err: err})
	}
	release := func() { _ = unix.Close(fd) }
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		release()
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || int(stat.Uid) != p.UID {
		release()
		return nil, fmt.Errorf("%s must be a regular file of %s", path, p.Owner)
	}
	wait := lockWait
	if p.lockWait > 0 {
		wait = p.lockWait
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(lockInterval) {
		err := unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB)
		switch {
		case err == nil:
			return release, nil
		case !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR):
			release()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		case time.Now().After(deadline):
			release()
			return nil, fmt.Errorf("the service's revocation state stayed locked (%s); run the command again when its check has finished", path)
		}
	}
}

// read opens a file of the peer folder, through the folder opened without following a link, without
// following a link or waiting on a pipe, and reads it only if it is a regular file of the service
// user within the size limit.
func (p Peer) read(path string) ([]byte, error) {
	if filepath.Dir(path) != filepath.Clean(p.Directory) {
		return nil, fmt.Errorf("%s is not in the service's revocation folder %s", path, p.Directory)
	}
	dir, err := p.folder()
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dir) }()
	fd, err := unix.Openat(dir, filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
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
