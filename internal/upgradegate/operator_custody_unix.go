//go:build linux || darwin

package upgradegate

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"golang.org/x/sys/unix"
)

type operatorFile struct {
	directory, lock *os.File
	value           operatorCustody
}

func openOperatorFile(ctx context.Context, directory string, initial []byte, allowCreate bool) (*operatorFile, error) {
	return openOperatorFileOwnedBy(ctx, directory, os.Geteuid(), initial, allowCreate)
}

// openOperatorFileOwnedBy lets the root-run native rollback read the custody the
// service user owns. Callers that may write must own the files themselves.
func openOperatorFileOwnedBy(ctx context.Context, directory string, owner int, initial []byte, allowCreate bool) (*operatorFile, error) {
	if directory == "" {
		return nil, errors.New("HIKYO_UPGRADE_STATE_DIR must name persistent installation custody")
	}
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, fmt.Errorf("open the installation state directory in HIKYO_UPGRADE_STATE_DIR: %w", err)
	}
	fd, err := unix.Open(canonical, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := &operatorFile{directory: os.NewFile(uintptr(fd), canonical)}
	fail := func(err error) (*operatorFile, error) { f.close(); return nil, err }
	if err := operatorSecureOwnedBy(f.directory, true, owner); err != nil {
		return fail(err)
	}
	// Only the owner creates the lock: root creating it would leave the service a root-owned file in its own directory.
	lockFlags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if owner == os.Geteuid() {
		lockFlags |= unix.O_CREAT
	}
	lockfd, err := unix.Openat(fd, ".operator-custody.lock", lockFlags, 0600)
	// A missing lock has no holder, and custody is replaced by rename, so another
	// owner's copy that was put back without it is still safe to read.
	unlocked := errors.Is(err, os.ErrNotExist) && owner != os.Geteuid()
	if err != nil && !unlocked {
		return fail(fmt.Errorf("lock the installation state directory in HIKYO_UPGRADE_STATE_DIR: %w", err))
	}
	if !unlocked {
		f.lock = os.NewFile(uintptr(lockfd), ".operator-custody.lock")
		if err := operatorSecureOwnedBy(f.lock, false, owner); err != nil {
			return fail(err)
		}
	}
	for !unlocked {
		err = unix.Flock(lockfd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fail(err)
		}
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	rawfd, err := unix.Openat(fd, operatorCustodyName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) && allowCreate {
		if _, err := backupreceipt.PinOperator("ins_00000000000000000000000000000000", initial); err != nil {
			return fail(err)
		}
		f.value = operatorCustody{Format: "hikyo-operator-custody/v1", PublicKey: initial}
		if err := f.save(); err != nil {
			return fail(err)
		}
		return f, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return fail(fmt.Errorf("HIKYO_UPGRADE_STATE_DIR (%s) has no %s, so it is not the state directory of this installation; put back the most recent copy of that directory, or restore on a new host with hikyo restore run --custody: %w", canonical, operatorCustodyName, err))
	}
	if err != nil {
		return fail(err)
	}
	rawfile := os.NewFile(uintptr(rawfd), operatorCustodyName)
	defer rawfile.Close()
	if err := operatorSecureOwnedBy(rawfile, false, owner); err != nil {
		return fail(err)
	}
	raw, err := io.ReadAll(io.LimitReader(rawfile, (4<<20)+1))
	if err != nil {
		return fail(err)
	}
	if len(raw) > 4<<20 {
		return fail(errors.New("operator custody exceeds bound"))
	}
	f.value, err = decodeOperatorCustody(raw)
	if err != nil {
		return fail(err)
	}
	if len(initial) > 0 {
		configured, err := backupreceipt.PinOperator("ins_00000000000000000000000000000000", initial)
		if err != nil {
			return fail(err)
		}
		installed, _ := backupreceipt.PinOperator("ins_00000000000000000000000000000000", f.value.PublicKey)
		if configured.KeyID() != installed.KeyID() {
			return fail(ErrOperatorKeyDiffers)
		}
	}
	return f, nil
}
func operatorSecure(file *os.File, directory bool) error {
	return operatorSecureOwnedBy(file, directory, os.Geteuid())
}

func operatorSecureOwnedBy(file *os.File, directory bool, owner int) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return err
	}
	kind := uint32(unix.S_IFREG)
	mode := uint32(0600)
	if directory {
		kind = unix.S_IFDIR
		mode = 0700
	}
	if uint32(stat.Mode)&unix.S_IFMT != kind || uint32(stat.Mode)&0777 != mode || int(stat.Uid) != owner || (!directory && stat.Nlink != 1) {
		return errors.New("operator custody requires owned 0700 directory and single-link 0600 files")
	}
	return nil
}
func (f *operatorFile) save() error {
	raw, err := json.Marshal(f.value, jsonwire.Stable)
	if err != nil {
		return err
	}
	if _, err := decodeOperatorCustody(raw); err != nil {
		return err
	}
	name := ".operator-custody-" + rand.Text() + ".partial"
	fd, err := unix.Openat(int(f.directory.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	defer unix.Unlinkat(int(f.directory.Fd()), name, 0)
	if _, err := file.Write(raw); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := unix.Renameat(int(f.directory.Fd()), name, int(f.directory.Fd()), operatorCustodyName); err != nil {
		return err
	}
	return f.directory.Sync()
}
func (f *operatorFile) close() {
	if f == nil {
		return
	}
	if f.lock != nil {
		_ = unix.Flock(int(f.lock.Fd()), unix.LOCK_UN)
		_ = f.lock.Close()
	}
	if f.directory != nil {
		_ = f.directory.Close()
	}
}
