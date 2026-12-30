package service

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// One publish turn per org, free again after its release, and never a wait longer
// than its limit: a stuck publish must not hold the loops other orgs need.
func TestRotationPublishTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &RotationExecutor{}
		waited := func(org string) (time.Duration, func()) {
			start := time.Now()
			release := e.publishTurn(t.Context(), domain.OrgID(org), rotationPublishTurnWait)
			return time.Since(start), release
		}
		_, first := waited("a")
		if d, release := waited("b"); d != 0 {
			t.Fatalf("another org waited %s", d)
		} else {
			release()
		}
		d, second := waited("a")
		if d != rotationPublishTurnWait {
			t.Fatalf("a second publish of the org waited %s, want the %s limit", d, rotationPublishTurnWait)
		}
		second() // took no turn, so it must not free the first one's
		go func() { time.Sleep(time.Second); first() }()
		if d, release := waited("a"); d != time.Second {
			t.Fatalf("the next publish waited %s, want until the release", d)
		} else {
			release()
		}
	})
}
