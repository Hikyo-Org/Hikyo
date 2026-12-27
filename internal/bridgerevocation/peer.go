package bridgerevocation

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// Peer is the service's own revocation folder, seen from `hikyo upgrade`, which runs as root
// and keeps its list and floor in its own folder. The programs it starts as the service's user
// check again in the peer folder, after the service has stopped. Reading that folder first
// refuses while the service still runs, where their check would refuse. It writes nothing
// there, never changes this folder's floor and never accepts what this folder refuses.
type Peer struct {
	Directory string
	// UID is the service's user. Every revocation file in Directory must be a regular file it owns.
	// GID is its group, which a repaired file gets.
	UID, GID int
	// Owner is "user:group", for the command that hands a file back.
	Owner string
	// Repair, when set, is called before the read with this program's own revocation files in
	// Directory (regular, one link, never followed), which an earlier build left there. It
	// decides, and calls handOver to give them to UID:GID with mode 0600; handOver returns the
	// files it changed. The read then runs on the result. Nil, or a Repair that does not call
	// handOver, leaves the files, and the read refuses with the steps.
	Repair func(files []string, handOver func() ([]string, error)) error
	// readFile, when set, replaces Peer.read: a test acts between two reads with it.
	readFile func(Peer, string) ([]byte, error)
	// lockWait, when set, replaces lockWait: a test waits for a held lock for less.
	lockWait time.Duration
}

// errPeerLock marks a refusal to read at all, which says nothing about the service's state.
var errPeerLock = errors.New("the service's revocation lock")

// maxStateFile bounds what is read from the peer folder: a stored list and its signature
// are each at most maxBody.
const maxStateFile = 1 << 20

func (p Peer) check(snapshot releasetrust.Snapshot, fresh releasetrust.VerifiedRevocations, result Result) (Result, error) {
	var repaired []string
	refuse := func(cause error) error { return p.refuse(repaired, cause) }
	if p.Repair != nil {
		var err error
		if repaired, err = p.repair(); err != nil {
			return Result{}, refuse(err)
		}
	}
	if err := p.inspect(); err != nil {
		return Result{}, refuse(err)
	}
	read := p.read
	if p.readFile != nil {
		read = func(path string) ([]byte, error) { return p.readFile(p, path) }
	}
	load := func(snapshot releasetrust.Snapshot) (state, error) {
		release, err := p.lock()
		if err != nil {
			return state{}, fmt.Errorf("%w: %w", errPeerLock, err)
		}
		defer release()
		return Checker{Directory: p.Directory, read: read}.load(snapshot)
	}
	st, err := load(snapshot)
	// The service raises its floor before it stores the list, so both are read under its
	// persistence lock. A service that never saved has no lock file yet and may be making its
	// first save: a second read, under the lock if it exists by then, decides.
	if err == nil && st.unusable != nil {
		st, err = load(snapshot)
	}
	if err != nil {
		return Result{}, refuse(err)
	}
	if !fresh.Valid() {
		// Without a fetched list the service applies what it stored, or refuses unusable state.
		if st.unusable != nil {
			return Result{}, refuse(st.unusable)
		}
		if st.have {
			result.Revoked = slices.Clone(result.Revoked)
			for _, digest := range st.known.Revoked() {
				if !slices.Contains(result.Revoked, digest) {
					result.Revoked = append(result.Revoked, digest)
				}
			}
		}
		return result, nil
	}
	// The service fetches the same list and judges it as Check and persist do.
	switch {
	case errors.Is(st.unusable, errFloorUnreadable):
		return Result{}, refuse(st.unusable)
	case st.unusable == nil && st.have && fresh.Sequence() < st.known.Sequence():
		return Result{}, refuse(fmt.Errorf("revocation list rollback refused: it stored sequence %d, the served list is sequence %d", st.known.Sequence(), fresh.Sequence()))
	case st.unusable == nil && st.have && fresh.Sequence() == st.known.Sequence() && fresh.Digest() != st.known.Digest():
		return Result{}, refuse(errors.New("revocation list equivocation refused"))
	case st.unusable != nil && st.haveFloor && fresh.Sequence() < st.floor.Sequence:
		return Result{}, refuse(fmt.Errorf("revocation list rollback refused: sequence %d is below its floor (sequence %d)", fresh.Sequence(), st.floor.Sequence))
	case st.unusable != nil && st.haveFloor && fresh.Sequence() == st.floor.Sequence && fresh.Digest() != st.floor.Digest:
		return Result{}, refuse(errors.New("revocation list equivocation refused"))
	}
	return result, nil
}

func (p Peer) refuse(repaired []string, cause error) error {
	if len(repaired) > 0 {
		return fmt.Errorf("the service's own revocation check in %s would refuse after the service stops, so the upgrade stops here; it already handed %s to the service user (mode 0600) and changes nothing else: %w", p.Directory, strings.Join(repaired, ", "), cause)
	}
	if errors.Is(cause, errPeerLock) {
		return fmt.Errorf("the service's revocation folder %s cannot be read consistently, so the upgrade stops here and changes nothing: %w", p.Directory, cause)
	}
	return fmt.Errorf("the service's own revocation check in %s would refuse after the service stops, so the upgrade stops here and changes nothing: %w", p.Directory, cause)
}
