package crypto

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// blockingStore holds the store calls of one project until released, as a slow
// or unreachable datastore would.
type blockingStore struct {
	*memStore
	project string
	entered chan struct{}
	release chan struct{}
	inMint  bool // block CreateTier3 instead of Tier3Versions
}

func (b *blockingStore) wait(project string) {
	if project == b.project {
		b.entered <- struct{}{}
		<-b.release
	}
}

func (b *blockingStore) Tier3Versions(ctx context.Context, p Purpose, org, project string) ([]WrappedKey, error) {
	if !b.inMint {
		b.wait(project)
	}
	return b.memStore.Tier3Versions(ctx, p, org, project)
}

func (b *blockingStore) CreateTier3(ctx context.Context, key WrappedKey) error {
	if b.inMint {
		b.wait(key.ProjectID)
	}
	return b.memStore.CreateTier3(ctx, key)
}

// The keyring lock is never held across a store call: while one project's load
// or mint hangs, every other project still gets its sealer, cached or not.
func TestBlockedProjectLoadDoesNotBlockOthers(t *testing.T) {
	for name, inMint := range map[string]bool{"load": false, "mint": true} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			ks := &blockingStore{memStore: newMemStore(), project: "prj_slow", inMint: inMint,
				entered: make(chan struct{}, 4), release: make(chan struct{})}
			kr, err := LoadKeyring(ctx, ks, newRoot(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kr.ForProject(ctx, "org", "prj_cached"); err != nil {
				t.Fatal(err)
			}
			slow := make(chan error, 1)
			go func() {
				_, err := kr.ForProject(ctx, "org", "prj_slow")
				slow <- err
			}()
			<-ks.entered

			others := make(chan error, 1)
			go func() {
				_, cached := kr.ForProject(ctx, "org", "prj_cached")
				_, fresh := kr.ForProject(ctx, "org", "prj_fresh")
				kr.EvictProjectDEK("org", "prj_cached")
				_, reloaded := kr.ForProject(ctx, "org", "prj_cached")
				others <- errors.Join(cached, fresh, reloaded)
			}()
			select {
			case err := <-others:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("a blocked store call for one project blocked the others")
			}
			close(ks.release)
			if err := <-slow; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// lookupFixture is one project's keyring and store, with the reads counted.
type lookupFixture struct {
	t     *testing.T
	kr    *Keyring
	ks    *memStore
	reads int
}

func newLookupFixture(t *testing.T) *lookupFixture {
	t.Helper()
	ks := newMemStore()
	kr, err := LoadKeyring(t.Context(), ks, newRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.ForProject(t.Context(), "org", "prj"); err != nil {
		t.Fatal(err)
	}
	return &lookupFixture{t: t, kr: kr, ks: ks}
}

func (f *lookupFixture) rows() []WrappedKey {
	f.t.Helper()
	rows, err := f.ks.Tier3Versions(f.t.Context(), PurposeProject, "org", "prj")
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

// sealer finishes a lookup against snapshot, or against the store's current
// rows when snapshot is nil.
func (f *lookupFixture) sealer(l *ProjectLookup, snapshot []WrappedKey) *ProjectSealer {
	f.t.Helper()
	s, err := l.Sealer(f.t.Context(), func(context.Context) ([]WrappedKey, error) {
		f.reads++
		if snapshot != nil {
			return snapshot, nil
		}
		return f.rows(), nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// rotation prepares the next DEK version and splits its commit from its
// adoption, so a test can act between the two. The commit reports false when the
// store refuses it: another rotation got there first.
func (f *lookupFixture) rotation() (commit func() bool, adopt func()) {
	f.t.Helper()
	row, adopt, err := f.kr.PrepareProjectDEKRotation(f.t.Context(), "org", "prj")
	if err != nil {
		f.t.Fatal(err)
	}
	return func() bool {
		scope := t3key(PurposeProject, "org", "prj")
		f.ks.mu.Lock()
		defer f.ks.mu.Unlock()
		if active, _ := activeOf(f.ks.tier3[scope]); row.Version != active.Version+1 {
			return false
		}
		f.ks.tier3[scope] = append(f.ks.tier3[scope], row)
		return true
	}, adopt
}

// retire drops the oldest version from the store, as a reencrypt's commit does.
func (f *lookupFixture) retire() {
	scope := t3key(PurposeProject, "org", "prj")
	f.ks.mu.Lock()
	defer f.ks.mu.Unlock()
	f.ks.tier3[scope] = f.ks.tier3[scope][1:]
}

func (f *lookupFixture) wantVersions(s *ProjectSealer, versions ...uint32) {
	f.t.Helper()
	if len(s.deks.byVer) != len(versions) {
		f.t.Fatalf("sealer holds %d versions, want %v", len(s.deks.byVer), versions)
	}
	for _, v := range versions {
		if _, ok := s.deks.at(v); !ok {
			f.t.Fatalf("sealer lacks version %d of %v", v, versions)
		}
	}
}

func TestProjectLookupUsesAnUnchangedCacheWithoutReading(t *testing.T) {
	f := newLookupFixture(t)
	f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 1)
	if f.reads != 0 {
		t.Fatalf("%d key reads on an unchanged cache, want none", f.reads)
	}
	// Under HA each lookup reads its snapshot once and keeps the cached handles.
	f.kr.SetHAFreshness(true)
	before := f.kr.LookupProject("org", "prj").seen
	s := f.sealer(f.kr.LookupProject("org", "prj"), nil)
	if f.reads != 1 || s.deks != before {
		t.Fatalf("HA lookup: %d reads, cached handles reused=%v; want one read and the cached set", f.reads, s.deks == before)
	}
}

// Another node's rotation and its later retirement are both visible to the next
// lookup under HA, though nothing evicted this node's cache.
func TestProjectLookupHAFollowsTheSnapshot(t *testing.T) {
	f := newLookupFixture(t)
	f.kr.SetHAFreshness(true)
	commit, _ := f.rotation()
	commit()
	s := f.sealer(f.kr.LookupProject("org", "prj"), nil)
	f.wantVersions(s, 1, 2)
	if s.ActiveVersion() != 2 {
		t.Fatalf("active version %d after another node rotated, want 2", s.ActiveVersion())
	}
	f.retire()
	f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 2)
}

func TestProjectLookupReportsAMissingKeyWithoutMinting(t *testing.T) {
	f := newLookupFixture(t)
	_, err := f.kr.LookupProject("org", "prj_new").Sealer(t.Context(), func(ctx context.Context) ([]WrappedKey, error) {
		return f.ks.Tier3Versions(ctx, PurposeProject, "org", "prj_new")
	})
	if !errors.Is(err, ErrNoKey) {
		t.Fatalf("lookup of a project without a key: %v, want ErrNoKey", err)
	}
	if rows, _ := f.ks.Tier3Versions(t.Context(), PurposeProject, "org", "prj_new"); len(rows) != 0 {
		t.Fatal("a lookup minted a key")
	}
}

// Rows read before a rotation must never outlive it in the cache. Each case
// drives one interleaving of a slow lookup with a rotation; afterwards a new
// lookup must hold every version its own snapshot can contain.
func TestProjectLookupNeverCachesAStaleSet(t *testing.T) {
	cases := map[string]func(f *lookupFixture, commit func() bool, adopt func()){
		"rotation adopted while the lookup was reading": func(f *lookupFixture, commit func() bool, adopt func()) {
			slow, old := f.kr.LookupProject("org", "prj"), f.rows()
			commit()
			adopt()
			f.wantVersions(f.sealer(slow, old), 1)
		},
		"newer set cached before the slow lookup, eviction still pending": func(f *lookupFixture, commit func() bool, _ func()) {
			slow, old := f.kr.LookupProject("org", "prj"), f.rows()
			commit()
			f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 1, 2)
			f.wantVersions(f.sealer(slow, old), 1)
		},
		"older set cached during a lookup that sees the rotation": func(f *lookupFixture, commit func() bool, _ func()) {
			newer, old := f.kr.LookupProject("org", "prj"), f.rows()
			f.sealer(f.kr.LookupProject("org", "prj"), old)
			commit()
			f.wantVersions(f.sealer(newer, nil), 1, 2)
		},
		"newer set read but not cacheable while an older one is cached": func(f *lookupFixture, commit func() bool, _ func()) {
			newer := f.kr.LookupProject("org", "prj")
			f.kr.EvictProjectDEK("org", "prj") // an earlier rotation adopts meanwhile
			f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 1)
			commit()
			f.wantVersions(f.sealer(newer, nil), 1, 2)
		},
		"newer set read but not cacheable, then an older lookup finishes": func(f *lookupFixture, commit func() bool, _ func()) {
			newer := f.kr.LookupProject("org", "prj")
			f.kr.EvictProjectDEK("org", "prj") // an earlier rotation adopts meanwhile
			slow, old := f.kr.LookupProject("org", "prj"), f.rows()
			commit()
			f.wantVersions(f.sealer(newer, nil), 1, 2)
			f.wantVersions(f.sealer(slow, old), 1)
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLookupFixture(t)
			commit, adopt := f.rotation()
			f.kr.EvictProjectDEK("org", "prj") // every case starts uncached
			run(f, commit, adopt)
			next := f.sealer(f.kr.LookupProject("org", "prj"), nil)
			f.wantVersions(next, 1, 2)
			if next.ActiveVersion() != 2 {
				t.Fatalf("active version %d after the rotation, want 2", next.ActiveVersion())
			}
		})
	}
}

// The LRU bound can push out the entry that remembers a rotation while a lookup
// from before it is still reading.
func TestProjectLookupSurvivesLosingItsEntry(t *testing.T) {
	f := newLookupFixture(t)
	commit, adopt := f.rotation()
	slow, old := f.kr.LookupProject("org", "prj"), f.rows()
	commit()
	adopt()
	for i := range dekCacheSize {
		if _, err := f.kr.ForProject(t.Context(), "org", fmt.Sprintf("prj_%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	f.wantVersions(f.sealer(slow, old), 1)
	f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 1, 2)
}

// A lookup that began before a retirement was adopted reads its snapshot, which
// may still hold rows under the retired version.
func TestProjectLookupKeepsAVersionItsSnapshotStillNeeds(t *testing.T) {
	f := newLookupFixture(t)
	commit, adopt := f.rotation()
	commit()
	adopt()
	f.sealer(f.kr.LookupProject("org", "prj"), nil)
	reader, snapshot := f.kr.LookupProject("org", "prj"), f.rows()

	f.retire()
	f.kr.EvictProjectDEK("org", "prj")
	f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 2)

	f.wantVersions(f.sealer(reader, snapshot), 1, 2)
	f.wantVersions(f.sealer(f.kr.LookupProject("org", "prj"), nil), 2)
}

// Random interleavings of transactions with rotations and re-encryptions, on
// one node. Each transaction takes its lookup, then its snapshot, then its
// sealer, with anything in between. Whatever the order, its sealer opens every
// row its snapshot holds.
func TestProjectLookupRandomInterleavings(t *testing.T) {
	type snapshot struct {
		keys []WrappedKey
		rows map[uint32]bool // versions some stored row is sealed under
	}
	type transaction struct {
		lookup *ProjectLookup
		seen   *snapshot
	}
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 1))
		f := newLookupFixture(t)
		stored := map[uint32]bool{}
		var open []*transaction
		var adoptions []func() // committed, not yet adopted, oldest first
		for range 400 {
			switch pick := rng.IntN(21); {
			case pick < 6:
				open = append(open, &transaction{lookup: f.kr.LookupProject("org", "prj")})
			case pick < 17 && len(open) > 0:
				i := rng.IntN(len(open))
				tx := open[i]
				if tx.seen == nil {
					tx.seen = &snapshot{keys: f.rows(), rows: maps.Clone(stored)}
					continue
				}
				open = slices.Delete(open, i, i+1)
				s := f.sealer(tx.lookup, tx.seen.keys)
				for v := range tx.seen.rows {
					if _, ok := s.deks.at(v); !ok {
						t.Fatalf("seed %d: a sealer lacks version %d, which its snapshot's rows use", seed, v)
					}
				}
				// The writer fence: a row lands only under the active version.
				if rows := f.rows(); s.ActiveVersion() == rows[len(rows)-1].Version {
					stored[s.ActiveVersion()] = true
				}
			case pick == 17 && len(adoptions) < 2: // rotate-dek commits
				if commit, adopt := f.rotation(); commit() {
					adoptions = append(adoptions, adopt)
				}
			case pick == 18 && len(f.rows()) > 1: // reencrypt moves every row and retires
				// Its own sealer must hold the active version, or its fence refuses.
				rows := f.rows()
				if f.sealer(f.kr.LookupProject("org", "prj"), rows).ActiveVersion() != rows[len(rows)-1].Version {
					continue
				}
				for range rows[1:] {
					f.retire()
				}
				stored = map[uint32]bool{rows[len(rows)-1].Version: true}
				adoptions = append(adoptions, func() { f.kr.EvictProjectDEK("org", "prj") })
			case pick == 19 && len(adoptions) > 0:
				adoptions[0]()
				adoptions = adoptions[1:]
			case pick == 20:
				f.kr.EvictProjectDEK("org", "elsewhere")
			}
		}
		// Once every change is adopted and every lookup has finished, nothing
		// superseded is left in the cache.
		for _, adopt := range adoptions {
			adopt()
		}
		for _, tx := range open {
			if tx.seen != nil {
				f.sealer(tx.lookup, tx.seen.keys)
			}
		}
		if cached := f.kr.cachedDEK(dekScope("org", "prj")); cached != nil && !cached.holds(f.rows()) {
			t.Fatalf("seed %d: a superseded set stayed cached", seed)
		}
	}
}
