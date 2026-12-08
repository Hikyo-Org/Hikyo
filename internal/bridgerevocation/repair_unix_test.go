//go:build unix

package bridgerevocation_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

const (
	serviceUser  = 4242
	serviceGroup = 4244
)

var stateFiles = []string{"bridge-revocations-store.json", "bridge-revocations-floor.json", ".bridge-revocations.lock"}

// leftover is root's own state files at list sequence, as an earlier build left them in a
// folder of the service user, with the lock at mode 0640. It needs root.
type leftover struct {
	f       *testfixture.Fixture
	fetcher *scripted
	service string
	// directory, when set, is the folder the check is given instead of service.
	directory string
	// refusal, when set, is what Repair returns after it was asked.
	refusal error
	// before, when set, runs after Repair approves and before the files are handed over: where
	// a manual run waits on its prompt.
	before  func()
	asked   []string
	calls   int
	changed []string
}

func newLeftover(t *testing.T, sequence int64) *leftover {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root, to leave root's files in a folder of another user")
	}
	l := &leftover{f: testfixture.New(t), fetcher: &scripted{}, service: t.TempDir()}
	l.fetcher.list, l.fetcher.signature = signedList(t, l.f, sequence)
	earlier := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: l.fetcher, Directory: t.TempDir(), Now: func() time.Time { return testNow }}
	if _, err := earlier.Check(t.Context(), l.f.Snapshot(t)); err != nil {
		t.Fatal(err)
	}
	for _, name := range stateFiles {
		if err := os.Rename(filepath.Join(earlier.Directory, name), filepath.Join(l.service, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(l.path(stateFiles[2]), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(l.service, serviceUser, serviceUser); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *leftover) path(name string) string { return filepath.Join(l.service, name) }

// check is root's check with a Repair that approves when approve is set.
func (l *leftover) check(t *testing.T, sequence int64, approve bool, repair bool) error {
	t.Helper()
	l.fetcher.list, l.fetcher.signature = signedList(t, l.f, sequence)
	directory := l.service
	if l.directory != "" {
		directory = l.directory
	}
	peer := &bridgerevocation.Peer{Directory: directory, UID: serviceUser, GID: serviceGroup, Owner: "hikyo:hikyo"}
	if repair {
		peer.Repair = func(files []string, handOver func() ([]string, error)) error {
			l.asked = files
			l.calls++
			if l.refusal != nil {
				return l.refusal
			}
			if !approve {
				return nil
			}
			if l.before != nil {
				l.before()
			}
			var err error
			l.changed, err = handOver()
			return err
		}
	}
	root := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: l.fetcher, Directory: t.TempDir(), Now: func() time.Time { return testNow }, Peer: peer}
	done := make(chan error, 1)
	go func() {
		_, err := root.Check(t.Context(), l.f.Snapshot(t))
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("root waits on the service's folder")
		return nil
	}
}

func owner(t *testing.T, path string) (uid uint32, mode os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no owner")
	}
	return stat.Uid, info.Mode()
}

func handedOver(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == serviceUser && stat.Gid == serviceGroup && info.Mode() == 0o600
}

// An approved repair hands root's files to the service user with mode 0600, and the check then
// runs on them: list 3 is now the service's own, so a served list 2 is refused and list 3 passes.
func TestARepairHandsRootsFilesToTheServiceAndTheCheckRunsOnThem(t *testing.T) {
	l := newLeftover(t, 3)
	if err := l.check(t, 2, true, true); err == nil || !strings.Contains(err.Error(), "rollback") {
		t.Fatalf("after the repair, list 2 against the service's floor 3: %v", err)
	}
	want := []string{l.path(stateFiles[0]), l.path(stateFiles[1]), l.path(stateFiles[2])}
	if !slices.Equal(l.changed, want) {
		t.Fatalf("changed %v, want %v", l.changed, want)
	}
	for _, path := range want {
		if !handedOver(t, path) {
			t.Errorf("%s was not handed over", path)
		}
	}
	l.calls = 0
	if err := l.check(t, 3, true, true); err != nil || l.calls != 0 {
		t.Fatalf("list 3 after the repair: %v, asked again %d times", err, l.calls)
	}
}

// Declined or without a Repair, nothing changes and the refusal gives the steps.
func TestWithoutARepairRootsFilesStayAndTheStepsArePrinted(t *testing.T) {
	for name, repair := range map[string]bool{"declined": true, "no terminal": false} {
		t.Run(name, func(t *testing.T) {
			l := newLeftover(t, 1)
			err := l.check(t, 1, false, repair)
			files := "'" + strings.Join([]string{l.path(stateFiles[0]), l.path(stateFiles[1]), l.path(stateFiles[2])}, "' '") + "'"
			if err == nil || !strings.Contains(err.Error(), "1. chown -h hikyo:hikyo "+files+" 2. run hikyo upgrade again") {
				t.Fatalf("%v", err)
			}
			if repair && len(l.asked) != 3 {
				t.Errorf("asked about %v", l.asked)
			}
			for _, name := range stateFiles {
				if uid, _ := owner(t, l.path(name)); uid != 0 {
					t.Errorf("%s changed owner without a repair", name)
				}
			}
		})
	}
}

// A root file that also lacks the mode the service uses is not repaired by chown alone, which
// would leave a second refusal: the steps point at the hand-over, which sets owner and mode.
func TestARootFileWithAnotherModeGetsTheHandOverNotChownAlone(t *testing.T) {
	l := newLeftover(t, 1)
	store := l.path(stateFiles[0])
	if err := os.Chmod(store, 0o400); err != nil {
		t.Fatal(err)
	}
	err := l.check(t, 1, false, false)
	chown := "1. chown -h hikyo:hikyo '" + l.path(stateFiles[1]) + "' '" + l.path(stateFiles[2]) + "' 2. run hikyo upgrade again"
	handOver := "owned by another user than hikyo:hikyo and without the mode the service saves (0600): " + store + ". To repair, run hikyo upgrade again from a terminal and answer yes when it offers to hand them to hikyo:hikyo with mode 0600"
	if err == nil || !strings.Contains(err.Error(), chown) || !strings.Contains(err.Error(), handOver) {
		t.Fatalf("%v", err)
	}
}

// Only root's own state is repaired: regular files with one link and the content their name
// requires. A planted link, a pipe, a file of a third user, a second link to a file, another
// root file renamed to a state name and a lock with content are left alone, the check refuses,
// and no command is printed for them.
func TestARepairTouchesOnlyRootsOwnRegularFiles(t *testing.T) {
	for name, plant := range map[string]func(l *leftover, outside string) (string, error){
		"lock link": func(l *leftover, outside string) (string, error) {
			return stateFiles[2], errorsJoin(os.Remove(l.path(stateFiles[2])), os.Symlink(outside, l.path(stateFiles[2])))
		},
		"floor pipe": func(l *leftover, _ string) (string, error) {
			return stateFiles[1], errorsJoin(os.Remove(l.path(stateFiles[1])), syscall.Mkfifo(l.path(stateFiles[1]), 0o600))
		},
		"floor of a third user": func(l *leftover, _ string) (string, error) {
			return stateFiles[1], os.Chown(l.path(stateFiles[1]), serviceUser+1, serviceUser+1)
		},
		"store with a second link": func(l *leftover, outside string) (string, error) {
			return stateFiles[0], errorsJoin(os.Remove(outside), os.Link(l.path(stateFiles[0]), outside))
		},
		"another root file renamed to the store": func(l *leftover, _ string) (string, error) {
			return stateFiles[0], errorsJoin(os.Remove(l.path(stateFiles[0])), os.WriteFile(l.path(stateFiles[0]), []byte(`{"outcome":"current","sequence":1,"at":"2026-12-04T00:00:00Z"}`), 0o600))
		},
		"another root file renamed to the floor": func(l *leftover, _ string) (string, error) {
			return stateFiles[1], errorsJoin(os.Remove(l.path(stateFiles[1])), os.WriteFile(l.path(stateFiles[1]), []byte(`{"outcome":"current","sequence":1,"at":"2026-12-04T00:00:00Z"}`), 0o600))
		},
		"lock pipe": func(l *leftover, _ string) (string, error) {
			return stateFiles[2], errorsJoin(os.Remove(l.path(stateFiles[2])), syscall.Mkfifo(l.path(stateFiles[2]), 0o600))
		},
		"an empty object as the store": func(l *leftover, _ string) (string, error) {
			return stateFiles[0], errorsJoin(os.Remove(l.path(stateFiles[0])), os.WriteFile(l.path(stateFiles[0]), []byte(`{}`), 0o600))
		},
		"a floor beyond the size limit": func(l *leftover, _ string) (string, error) {
			raw, err := os.ReadFile(l.path(stateFiles[1]))
			if err != nil {
				return "", err
			}
			return stateFiles[1], os.WriteFile(l.path(stateFiles[1]), append(raw, []byte(strings.Repeat(" ", 1<<20))...), 0o600)
		},
		"a lock with content": func(l *leftover, _ string) (string, error) {
			return stateFiles[2], os.WriteFile(l.path(stateFiles[2]), []byte("root"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLeftover(t, 1)
			outside := filepath.Join(t.TempDir(), "root-only")
			// Empty, so a followed lock link would pass the lock's content check.
			if err := os.WriteFile(outside, nil, 0o640); err != nil {
				t.Fatal(err)
			}
			planted, err := plant(l, outside)
			if err != nil {
				t.Fatal(err)
			}
			outsideUID, outsideMode := owner(t, outside)
			err = l.check(t, 1, true, true)
			if err == nil || !strings.Contains(err.Error(), "would refuse after the service stops") || !strings.Contains(err.Error(), l.path(planted)) || strings.Contains(err.Error(), "chown") {
				t.Fatalf("accepted, or a command for the planted file: %v", err)
			}
			// Root's other files were handed over before the refusal, so it must not claim to change nothing.
			if strings.Contains(err.Error(), "stops here and changes nothing") || !strings.Contains(err.Error(), "already handed") {
				t.Errorf("the refusal hides the hand-over: %v", err)
			}
			for _, name := range stateFiles {
				if name != planted && !handedOver(t, l.path(name)) {
					t.Errorf("root's own %s was not handed over", name)
				}
			}
			if slices.Contains(l.changed, l.path(planted)) {
				t.Errorf("the planted %s was changed", planted)
			}
			if uid, mode := owner(t, outside); uid != outsideUID || mode != outsideMode {
				t.Errorf("the file outside the folder changed: uid %d mode %v", uid, mode)
			}
		})
	}
}

// A link of the service user in place of its folder is not a folder: nothing behind it is
// repaired.
func TestARepairFollowsNoLinkInPlaceOfTheFolder(t *testing.T) {
	l := newLeftover(t, 1)
	l.directory = filepath.Join(t.TempDir(), "service")
	if err := os.Symlink(l.service, l.directory); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(l.directory, serviceUser, serviceUser); err != nil {
		t.Fatal(err)
	}
	if err := l.check(t, 1, true, true); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Fatalf("%v", err)
	}
	for _, name := range stateFiles {
		if uid, _ := owner(t, l.path(name)); uid != 0 {
			t.Errorf("%s behind the link changed owner", name)
		}
	}
}

// A Repair that fails, such as a closed terminal, is the check's refusal and changes nothing.
func TestAFailedRepairRefuses(t *testing.T) {
	l := newLeftover(t, 1)
	l.refusal = errors.New("terminal closed")
	if err := l.check(t, 1, true, true); !errors.Is(err, l.refusal) {
		t.Fatalf("%v", err)
	}
	for _, name := range stateFiles {
		if uid, _ := owner(t, l.path(name)); uid != 0 {
			t.Errorf("%s changed owner", name)
		}
	}
}

// A repair needs a folder of the service user: in a folder of a third user nothing changes.
func TestARepairNeedsAFolderOfTheServiceUser(t *testing.T) {
	l := newLeftover(t, 1)
	if err := os.Chown(l.service, serviceUser+1, serviceUser+1); err != nil {
		t.Fatal(err)
	}
	if err := l.check(t, 1, true, true); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Fatalf("%v", err)
	}
	if l.asked != nil {
		t.Errorf("asked about %v", l.asked)
	}
	for _, name := range stateFiles {
		if uid, _ := owner(t, l.path(name)); uid != 0 {
			t.Errorf("%s changed owner", name)
		}
	}
}

func errorsJoin(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// The service user owns the folder and can swap a name between the listing and the change, for
// as long as a manual run waits on its prompt. A file swapped for a link to a root file after
// the listing is refused when it is handed over, and the root file keeps its owner and mode.
func TestAFileSwappedBeforeTheHandOverIsNotChanged(t *testing.T) {
	l := newLeftover(t, 1)
	outside := filepath.Join(t.TempDir(), "root-only")
	// Empty, so a followed lock link would pass the lock's content check.
	if err := os.WriteFile(outside, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	outsideUID, outsideMode := owner(t, outside)
	l.before = func() {
		if err := errorsJoin(os.Remove(l.path(stateFiles[2])), os.Symlink(outside, l.path(stateFiles[2]))); err != nil {
			t.Error(err)
		}
	}
	err := l.check(t, 1, true, true)
	if err == nil || !strings.Contains(err.Error(), l.path(stateFiles[2])+" changed before it could be handed to hikyo:hikyo") {
		t.Errorf("the swapped lock was not refused: %v", err)
	}
	if slices.Contains(l.changed, l.path(stateFiles[2])) {
		t.Error("the swapped lock was reported changed")
	}
	if uid, mode := owner(t, outside); uid != outsideUID || mode != outsideMode {
		t.Errorf("the root file behind the swapped name changed: uid %d mode %v", uid, mode)
	}
}

// The service user may also swap the whole folder for a link, here to root's private revocation
// folder, between the listing and the hand-over. That takes write access to the folder's parent,
// which `hikyo upgrade` refuses on a validated host before the check. The hand-over works through
// the folder it listed, so root's private files keep their owner and mode, and the check refuses
// the link.
func TestAFolderSwappedForALinkBeforeTheHandOverIsNotFollowed(t *testing.T) {
	l := newLeftover(t, 1)
	private := t.TempDir()
	mine := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: l.fetcher, Directory: private, Now: func() time.Time { return testNow }}
	if _, err := mine.Check(t.Context(), l.f.Snapshot(t)); err != nil {
		t.Fatal(err)
	}
	modes := map[string]os.FileMode{}
	for _, name := range stateFiles {
		_, modes[name] = owner(t, filepath.Join(private, name))
	}
	l.before = func() {
		if err := errorsJoin(os.Rename(l.service, l.service+".away"), os.Symlink(private, l.service)); err != nil {
			t.Error(err)
		}
	}
	if err := l.check(t, 1, true, true); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Errorf("the link in place of the folder was not refused: %v", err)
	}
	for _, name := range stateFiles {
		if uid, mode := owner(t, filepath.Join(private, name)); uid != 0 || mode != modes[name] {
			t.Errorf("root's private %s behind the swapped folder changed: uid %d mode %v", name, uid, mode)
		}
	}
}

// The same swap without root: this user is root and the service user at once, and the link
// points to another folder of this user's state at mode 0640. That folder is not touched.
func TestAHandOverDoesNotFollowAFolderSwappedForALink(t *testing.T) {
	f := testfixture.New(t)
	fetcher := &scripted{}
	fetcher.list, fetcher.signature = signedList(t, f, 1)
	state := func() string {
		t.Helper()
		directory := filepath.Join(t.TempDir(), "folder")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		checker := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: directory, Now: func() time.Time { return testNow }}
		if _, err := checker.Check(t.Context(), f.Snapshot(t)); err != nil {
			t.Fatal(err)
		}
		return directory
	}
	service, private := state(), state()
	for _, name := range stateFiles {
		if err := os.Chmod(filepath.Join(private, name), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	peer := &bridgerevocation.Peer{Directory: service, UID: os.Geteuid(), GID: os.Getegid(), Owner: "hikyo:hikyo"}
	peer.Repair = func(_ []string, handOver func() ([]string, error)) error {
		if err := errorsJoin(os.Rename(service, service+".away"), os.Symlink(private, service)); err != nil {
			return err
		}
		_, err := handOver()
		return err
	}
	root := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: func() time.Time { return testNow }, Peer: peer}
	if _, err := root.Check(t.Context(), f.Snapshot(t)); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Errorf("the link in place of the folder was not refused: %v", err)
	}
	for _, name := range stateFiles {
		if _, mode := owner(t, filepath.Join(private, name)); mode != 0o640 {
			t.Errorf("%s behind the swapped folder changed to %v", name, mode)
		}
	}
}

// oddName is a folder name that a shell would split, expand, run or redirect if it were not quoted.
const oddName = `a b'c"d$(touch pwned);e|f>g&h*`

// readOnlySteps checks the steps for files that are not root's own state (owner decision
// 2026-12-05): each file quoted, inspected read only, and what a correct file looks like. Apart
// from the file names, the message holds no command that changes anything and no redirection,
// pipe or substitution; run by a shell, the steps read exactly these files and run nothing else.
func readOnlySteps(t *testing.T, message, directory string, paths ...string) {
	t.Helper()
	words := make([]string, len(paths))
	for i, path := range paths {
		words[i] = "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	}
	files := strings.Join(words, " ")
	list, stat := "ls -lnd -- "+files, "stat -- "+files
	steps := "To inspect them, read only: 1. " + list + " 2. " + stat + ". A correct Hikyo revocation file there is a regular file with one link (not a link, pipe or folder), owned by hikyo:hikyo, with mode 0600"
	if !strings.Contains(message, steps) {
		t.Fatalf("no read-only steps\n%s\nin\n%s", steps, message)
	}
	rest := strings.ReplaceAll(message, files, "")
	for _, path := range paths {
		rest = strings.ReplaceAll(rest, path, "")
	}
	rest = strings.ReplaceAll(rest, directory, "")
	if word := regexp.MustCompile(`\b(chown|chmod|chgrp|chattr|setfacl|rm|rmdir|unlink|mv|ln|cp|install|tee|dd|truncate|touch|mkdir|mkfifo|sed|perl|find|xargs|sh|bash|sudo)\b`).FindString(rest); word != "" {
		t.Errorf("a command that changes files, %q, in %q", word, rest)
	}
	if strings.ContainsAny(rest, "<>|&`$") {
		t.Errorf("a redirection, pipe or substitution in %q", rest)
	}
	work := t.TempDir()
	for _, command := range []string{list, stat} {
		run := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
		run.Dir = work
		if out, err := run.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", command, err, out)
		}
	}
	for _, place := range []string{work, filepath.Dir(directory)} {
		if _, err := os.Lstat(filepath.Join(place, "pwned")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the steps ran a command from a file name: %v", err)
		}
	}
}

// A link in place of the lock is not root's state: refused, named and given read-only steps,
// in a folder whose name a shell would otherwise split and run.
func TestAFileThatIsNotRootsStateGetsReadOnlySteps(t *testing.T) {
	f := testfixture.New(t)
	fetcher := &scripted{}
	fetcher.list, fetcher.signature = signedList(t, f, 1)
	directory := filepath.Join(t.TempDir(), oddName)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(directory, stateFiles[2])
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), lock); err != nil {
		t.Fatal(err)
	}
	peer := &bridgerevocation.Peer{Directory: directory, UID: os.Geteuid(), GID: os.Getegid(), Owner: "hikyo:hikyo"}
	root := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: func() time.Time { return testNow }, Peer: peer}
	_, err := root.Check(t.Context(), f.Snapshot(t))
	if err == nil {
		t.Fatal("a link as the lock was accepted")
	}
	readOnlySteps(t, err.Error(), directory, lock)
	if target, err := os.Readlink(lock); err != nil || filepath.Base(target) != "elsewhere" {
		t.Errorf("the link changed: %q %v", target, err)
	}
}

// As root, with root's own store repaired: a floor of a third user and a link as the lock get
// read-only steps, never a chown, and stay as they were.
func TestRootGivesReadOnlyStepsForFilesThatAreNotItsState(t *testing.T) {
	l := newLeftover(t, 1)
	directory := filepath.Join(t.TempDir(), oddName)
	if err := os.Rename(l.service, directory); err != nil {
		t.Fatal(err)
	}
	l.service = directory
	floor, lock := l.path(stateFiles[1]), l.path(stateFiles[2])
	if err := errorsJoin(os.Chown(floor, serviceUser+1, serviceUser+1), os.Remove(lock), os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), lock)); err != nil {
		t.Fatal(err)
	}
	err := l.check(t, 1, true, true)
	if err == nil {
		t.Fatal("a floor of a third user and a link as the lock were accepted")
	}
	readOnlySteps(t, err.Error(), directory, lock, floor)
	if strings.Contains(err.Error(), "chown") {
		t.Errorf("a command that changes files: %v", err)
	}
	if uid, _ := owner(t, floor); uid != serviceUser+1 {
		t.Errorf("the floor of a third user changed owner to %d", uid)
	}
	if !handedOver(t, l.path(stateFiles[0])) {
		t.Error("root's own store was not handed over")
	}
}
