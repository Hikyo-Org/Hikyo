package bridgerevocation

import (
	"errors"
	"fmt"
	"slices"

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
	UID int
	// Owner is "user:group", for the command that hands a file back.
	Owner string
}

// maxStateFile bounds what is read from the peer folder: a stored list and its signature
// are each at most maxBody.
const maxStateFile = 1 << 20

func (p Peer) check(snapshot releasetrust.Snapshot, fresh releasetrust.VerifiedRevocations, result Result) (Result, error) {
	if err := p.inspect(); err != nil {
		return Result{}, p.refuse(err)
	}
	st, err := Checker{Directory: p.Directory, read: p.read}.load(snapshot)
	if err != nil {
		return Result{}, p.refuse(err)
	}
	if !fresh.Valid() {
		// Without a fetched list the service applies what it stored, or refuses unusable state.
		if st.unusable != nil {
			return Result{}, p.refuse(st.unusable)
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
		return Result{}, p.refuse(st.unusable)
	case st.unusable == nil && st.have && fresh.Sequence() < st.known.Sequence():
		return Result{}, p.refuse(fmt.Errorf("revocation list rollback refused: it stored sequence %d, the served list is sequence %d", st.known.Sequence(), fresh.Sequence()))
	case st.unusable == nil && st.have && fresh.Sequence() == st.known.Sequence() && fresh.Digest() != st.known.Digest():
		return Result{}, p.refuse(errors.New("revocation list equivocation refused"))
	case st.unusable != nil && st.haveFloor && fresh.Sequence() < st.floor.Sequence:
		return Result{}, p.refuse(fmt.Errorf("revocation list rollback refused: sequence %d is below its floor (sequence %d)", fresh.Sequence(), st.floor.Sequence))
	case st.unusable != nil && st.haveFloor && fresh.Sequence() == st.floor.Sequence && fresh.Digest() != st.floor.Digest:
		return Result{}, p.refuse(errors.New("revocation list equivocation refused"))
	}
	return result, nil
}

func (p Peer) refuse(cause error) error {
	return fmt.Errorf("the service's own revocation check in %s would refuse after the service stops, so the upgrade stops here and changes nothing: %w", p.Directory, cause)
}
