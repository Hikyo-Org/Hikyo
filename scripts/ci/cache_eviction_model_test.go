package ci_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A replay of the repository's Actions cache against GitHub's eviction, built from the listing taken
// on 2026-11-25 (testdata/cache-listing-2026-11-25.json: real keys, sizes, creation and last-access
// times) and the prune workflow's own jq. Assumptions that are not in the listing are labelled here
// and in docs/development/ci.md:
//   - the limit is 10 GB or 10 GiB (GitHub documents "10 GB" and does not say which it enforces), and an entry is evicted the moment the total passes it (the earliest
//     possible eviction, the worst case for the seeds);
//   - eviction takes the least recently accessed entry first, and a tie goes against the seeds;
//   - the feedback seeds (0.69 GB main, 0.76 GB dev) and the two pnpm stores (0.205 GB each, one
//     measured on macOS arm64 with zstd, the Playwright one assumed equal) are not in the listing;
//   - a weekday: every entry the listing shows touched within 90 minutes of the listing is touched
//     every hour; the others (CodeQL overlays, kind, buildx, the old feedback entries) are touched
//     only when created;
//   - a quiet weekend: nothing is touched after Friday 20:30 except what a schedule saves.

type modelEntry struct {
	apiReuseEntry
	created, accessed time.Time
	seed              string
	busy              bool
}

type reuseModel struct {
	t       *testing.T
	limit   int64
	program string
	entries []*modelEntry
	now     time.Time
	nextID  int
	// seedsLive: on a weekday every feedback run restores a seed, so its last access is always now.
	// ordinary names the families (main, dev) for which that does not hold: their seed is touched like
	// any other busy entry.
	seedsLive bool
	ordinary  map[string]bool
	// rate is the sparse-traffic case: the seed of a family named here is restored that many times a day (at
	// evenly spaced hours) and no more, 0 never; it is no longer a busy entry or a live one.
	rate     map[string]int
	start    int64
	demand   int64
	peak     int64
	low      int64
	evicted  []string
	seedLost []string
	// eventTimes are the times of the events the replay ran, for the sampled sweeps (sweepMinutes).
	eventTimes []time.Time
	// freed is what the headroom step deleted beyond what the prune would have: live entries, chosen by the
	// script instead of by GitHub's eviction.
	freed []string
}

type modelListing struct {
	ListedAt string          `json:"listed_at"`
	Caches   []apiReuseEntry `json:"actions_caches"`
}

func (m *reuseModel) total() (sum int64) {
	for _, e := range m.entries {
		sum += e.Size
	}
	return sum
}

func (m *reuseModel) add(key, ref string, size int64, seed string, busy bool) *modelEntry {
	m.nextID++
	e := &modelEntry{apiReuseEntry: apiReuseEntry{ID: m.nextID, Ref: ref, Key: key, Size: size}, created: m.now, accessed: m.now, seed: seed, busy: busy}
	m.entries = append(m.entries, e)
	return e
}

// settle records the peak, then evicts least recently accessed first until the total fits.
func (m *reuseModel) settle() {
	if total := m.total(); total > m.peak {
		m.peak = total
	}
	for m.total() > m.limit {
		sort.SliceStable(m.entries, func(i, j int) bool {
			a, b := m.entries[i], m.entries[j]
			if !a.accessed.Equal(b.accessed) {
				return a.accessed.Before(b.accessed)
			}
			if (a.seed != "") != (b.seed != "") {
				return a.seed != ""
			}
			return a.created.Before(b.created)
		})
		victim := m.entries[0]
		m.entries = m.entries[1:]
		if victim.seed != "" && m.newestSeed(victim) {
			m.seedLost = append(m.seedLost, fmt.Sprintf("%s %s at %s", victim.seed, victim.Key[len(victim.Key)-60:len(victim.Key)-50], m.now.Format("Mon 15:04")))
		} else if victim.seed == "" {
			m.evicted = append(m.evicted, victim.Key[:min(len(victim.Key), 60)])
		}
	}
}

// newestSeed reports whether the entry belongs to its family's newest set; an older set is the one
// the seed's own prune is about to delete, so losing it costs nothing.
func (m *reuseModel) newestSeed(victim *modelEntry) bool {
	for _, e := range m.entries {
		if e.seed == victim.seed && e.created.After(victim.created) {
			return false
		}
	}
	return true
}

// prune applies the workflow's jq to the simulated listing.
func (m *reuseModel) prune() { m.selectVictims("", "") }

// headroom is the step a seed writer runs right before its save: the prune's jq with the lanes of what it
// is about to save, which frees room for it as well, unless main holds every key of skip.
func (m *reuseModel) headroom(prefixes, skip string) { m.selectVictims(prefixes, skip) }

func (m *reuseModel) selectVictims(prefixes, skip string) {
	gone := m.victims(prefixes, skip)
	for _, e := range m.entries {
		if gone[e.ID] && e.seed != "" && m.newestSeed(e) {
			m.seedLost = append(m.seedLost, fmt.Sprintf("%s %s deleted by the script at %s", e.seed, e.Key[len(e.Key)-60:len(e.Key)-50], m.now.Format("Mon 15:04")))
		}
	}
	if prefixes != "" {
		dead := m.victims("", "")
		for _, e := range m.entries {
			if gone[e.ID] && !dead[e.ID] {
				m.freed = append(m.freed, e.Key[:min(len(e.Key), 60)])
			}
		}
	}
	kept := m.entries[:0]
	for _, e := range m.entries {
		if !gone[e.ID] {
			kept = append(kept, e)
		}
	}
	m.entries = kept
	if total := m.total(); m.low == 0 || total < m.low {
		m.low = total
	}
}

var victimMemo sync.Map

// victims runs the script's jq over the simulated listing and returns the ids it would delete.
func (m *reuseModel) victims(prefixes, skip string) map[int]bool {
	page := make([]apiReuseEntry, 0, len(m.entries))
	for _, e := range m.entries {
		c := e.apiReuseEntry
		c.Created = e.created.UTC().Format(time.RFC3339Nano)
		c.Accessed = e.accessed.UTC().Format(time.RFC3339Nano)
		page = append(page, c)
	}
	raw, err := json.Marshal(map[string]any{"actions_caches": page})
	if err != nil {
		m.t.Fatal(err)
	}
	// The replays of one sweep share their history until the first save that differs, so most listings
	// repeat: the selection is a pure function of the program, the clock, the arguments and the listing.
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s\x00%s\x00%s", m.program, m.now.Unix(), prefixes, skip, raw))
	var out []byte
	if memo, ok := victimMemo.Load(sum); ok {
		out = memo.([]byte)
	} else {
		cmd := exec.CommandContext(context.Background(), "jq", "-s", "-r", "--argjson", "now", strconv.FormatInt(m.now.Unix(), 10), "--arg", "prefixes", prefixes, "--arg", "skip", skip, "--argjson", "budget", "9750000000", m.program)
		cmd.Stdin = bytes.NewReader(raw)
		var err error
		if out, err = cmd.Output(); err != nil {
			m.t.Fatalf("jq: %v", err)
		}
		victimMemo.Store(sum, out)
	}
	gone := map[int]bool{}
	// Line one is the script's shortfall in bytes, not a victim.
	for i, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" || i == 0 {
			continue
		}
		id, err := strconv.Atoi(strings.Split(line, "\t")[0])
		if err != nil {
			m.t.Fatal(err)
		}
		gone[id] = true
	}
	return gone
}

// replaceSeed saves a new feedback set and then drops the family's older one, as the seed's own
// prune job does right after the save.
func (m *reuseModel) replaceSeed(family string, sizes [3]int64) {
	var old []*modelEntry
	for _, e := range m.entries {
		if e.seed == family {
			old = append(old, e)
		}
	}
	ref := "refs/heads/" + family
	for i, entry := range []string{"application", "cli", "tooling"} {
		m.add(fmt.Sprintf("go-feedback-v2-Linux-X64-ubuntu26-%s-%s-%s-%s-%s", family, entry, strings.Repeat("c", 64), strings.Repeat("d", 64), m.now.Format("2006-01-02")), ref, sizes[i], family, true)
	}
	// The feedback runs that restore live seeds go on during the save, except for the family being replaced.
	m.touchLiveSeeds(family)
	m.settle()
	for _, o := range old {
		for i, e := range m.entries {
			if e == o {
				m.entries = append(m.entries[:i], m.entries[i+1:]...)
				break
			}
		}
	}
}

// bump is the hourly touch of a weekday. Every busy entry is last accessed 25 minutes before the hour
// mark, the same instant for all of them (a fixed, stated offset, not a function of the key, so the
// outcome cannot hinge on a hash); ties go against the seeds. A seed is the exception when seedsLive
// holds: feedback runs restore it at any time of the day, so play touches it at every event.
// bumpLag is how long before the hour mark the busy entries' last access falls: a restore during the hour.
const bumpLag = 25 * time.Minute

func (m *reuseModel) bump() {
	h := m.now.Hour()
	// A restore never moves an access time back: an entry touched since the lag mark keeps it.
	touch := func(e *modelEntry) {
		if at := m.now.Add(-bumpLag); at.After(e.accessed) {
			e.accessed = at
		}
	}
	for _, e := range m.entries {
		if r, sparse := m.rate[e.seed]; e.seed != "" && sparse {
			if (h+1)*r/24 != h*r/24 {
				touch(e)
			}
			continue
		}
		if e.busy {
			touch(e)
		}
		if e.seed != "" && m.seedsLive && !m.ordinary[e.seed] {
			e.accessed = m.now
		}
	}
}

type modelEvent struct {
	at  time.Time
	run func()
}

func (m *reuseModel) play(events []modelEvent) {
	sort.SliceStable(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	for _, ev := range events {
		m.eventTimes = append(m.eventTimes, ev.at)
		m.now = ev.at
		ev.run()
		m.touchLiveSeeds("")
		m.settle()
	}
}

// touchLiveSeeds is a weekday feedback run restoring every seed it reads at the model's now (when seedsLive holds),
// except the family named skip; a sparse or ordinary seed is not restored on every event.
func (m *reuseModel) touchLiveSeeds(skip string) {
	if !m.seedsLive {
		return
	}
	for _, e := range m.entries {
		if _, sparse := m.rate[e.seed]; e.seed != "" && e.seed != skip && !m.ordinary[e.seed] && !sparse {
			e.accessed = m.now
		}
	}
}

func hourly(from, to time.Time, minute int, run func()) []modelEvent {
	var events []modelEvent
	for t := from.Truncate(time.Hour).Add(time.Duration(minute) * time.Minute); t.Before(to); t = t.Add(time.Hour) {
		if t.After(from) {
			events = append(events, modelEvent{t, run})
		}
	}
	return events
}

var (
	seedSizesMain = [3]int64{230e6, 220e6, 240e6}
	seedSizesDev  = [3]int64{250e6, 240e6, 270e6}
	overlayTail   = regexp.MustCompile(`-[0-9a-f]{40}-[0-9]+-[0-9]+$`)
	unfamilied    = regexp.MustCompile(`^go-feedback-v2-Linux-X64-ubuntu26-[0-9a-f]{64}-[0-9a-f]{40}$`)
)

// modelOpts selects the repository's limit and its state: quiet marks a weekend (nothing is busy)
// and scales are measured shrinks applied to the entries whose key starts with the map key.
type modelOpts struct {
	quiet  bool
	scales map[string]float64
	limit  int64
	// ordinary is the sensitivity case in which a weekday run touches the seed of a family no more often
	// than any other busy entry.
	ordinary map[string]bool
	rate     map[string]int
	// mutate rewrites the script's jq program: the mutation tests only.
	mutate func(string) string
}

// newReuseModel loads the listing, applies the prune once and the by-hand deletion of the unfamilied
// seeds, and adds what the listing does not hold.
func newReuseModel(t *testing.T, o modelOpts) (*reuseModel, []apiReuseEntry, time.Time) {
	t.Helper()
	repo := repositoryRoot(t)
	raw, err := os.ReadFile(filepath.Join(repo, "scripts/ci/cache-prune.sh"))
	if err != nil {
		t.Fatal(err)
	}
	program := strings.SplitN(strings.SplitN(string(raw), "--argjson budget 9750000000 '", 2)[1], "' >", 2)[0]
	if o.mutate != nil {
		program = o.mutate(program)
	}
	raw, err = os.ReadFile(filepath.Join(repo, "scripts/ci/testdata/cache-listing-2026-11-25.json"))
	if err != nil {
		t.Fatal(err)
	}
	var listing modelListing
	if err := json.Unmarshal(raw, &listing); err != nil {
		t.Fatal(err)
	}
	listedAt, err := time.Parse(time.RFC3339, listing.ListedAt)
	if err != nil {
		t.Fatal(err)
	}
	m := &reuseModel{t: t, program: program, now: listedAt, nextID: 1 << 20, limit: o.limit, seedsLive: !o.quiet, ordinary: o.ordinary, rate: o.rate}
	for _, c := range listing.Caches {
		created, err := time.Parse(time.RFC3339Nano, c.Created)
		if err != nil {
			t.Fatal(err)
		}
		accessed, err := time.Parse(time.RFC3339Nano, c.Accessed)
		if err != nil {
			t.Fatal(err)
		}
		for prefix, scale := range o.scales {
			if strings.HasPrefix(c.Key, prefix) {
				c.Size = int64(float64(c.Size) * scale)
			}
		}
		m.entries = append(m.entries, &modelEntry{apiReuseEntry: c, created: created, accessed: accessed, busy: !o.quiet && listedAt.Sub(accessed) <= 90*time.Minute})
	}
	before := append([]apiReuseEntry(nil), listing.Caches...)
	m.prune()
	kept := m.entries[:0]
	for _, e := range m.entries {
		// The version-1 feedback lane was retired (#2061): nothing publishes it, so GitHub dropped its entries.
		if !unfamilied.MatchString(e.Key) && !strings.HasPrefix(e.Key, "go-feedback-v1-") {
			kept = append(kept, e)
		}
	}
	m.entries = kept
	m.demand = m.total() + 205e6*2 + seedSizesMain[0] + seedSizesMain[1] + seedSizesMain[2] + seedSizesDev[0] + seedSizesDev[1] + seedSizesDev[2]
	m.add("pnpm-store-v2-host-Linux-X64-ubuntu26-"+strings.Repeat("e", 64), "refs/heads/main", 205e6, "", !o.quiet)
	m.add("pnpm-store-v2-playwright-Linux-X64-ubuntu26-"+strings.Repeat("e", 64), "refs/heads/main", 205e6, "", !o.quiet)
	m.replaceSeed("main", seedSizesMain)
	m.replaceSeed("dev", seedSizesDev)
	for _, e := range m.entries {
		if e.seed != "" {
			e.busy = !o.quiet
		}
	}
	m.peak, m.low = 0, 0
	m.evicted, m.seedLost, m.freed = nil, nil, nil
	m.start = m.total()
	return m, before, listedAt
}

// requireDemand pins the documented figure: the bytes the live entries, the seeds and the pnpm
// stores need once the prune has run, before GitHub evicts anything.
func (m *reuseModel) requireDemand(t *testing.T, wantGB float64) {
	t.Helper()
	if got := float64(m.demand) / 1e9; got < wantGB-0.011 || got > wantGB+0.011 {
		t.Fatalf("demand after the prune is %.2f GB, documented %.2f GB", got, wantGB)
	}
}

// requirePeak pins the documented peak: the most bytes the repository holds at any moment of the
// replay, before GitHub evicts for it.
func (m *reuseModel) requirePeak(t *testing.T, wantGB float64) {
	t.Helper()
	if got := float64(m.peak) / 1e9; got < wantGB-0.011 || got > wantGB+0.011 {
		t.Fatalf("peak is %.2f GB, documented %.2f GB", got, wantGB)
	}
}

func (m *reuseModel) report(name string) string {
	return fmt.Sprintf("%s (limit %.2f GB): demand after the prune %.2f GB (margin %+.2f), start %.2f, low point %.2f, peak %.2f (margin %+.2f), evicted %d live entries %v, freed by headroom %d, seeds lost %v",
		name, float64(m.limit)/1e9, float64(m.demand)/1e9, float64(m.limit-m.demand)/1e9, float64(m.start)/1e9, float64(m.low)/1e9, float64(m.peak)/1e9, float64(m.limit-m.peak)/1e9, len(m.evicted), m.evicted, len(m.freed), m.seedLost)
}

// plan is what the repository does: the shrinks it adopts, whether the prune also runs minutes after
// each writer finishes (the workflow_run trigger of ci-cache-prune.yml; the hourly :47 run always
// exists) and whether dev's seed is refreshed daily (cron 03:44, so in practice hours later), before the Monday rollover.
type plan struct {
	scales      map[string]float64
	writerPrune bool
	devRefresh  bool
	times       runTimes
	// ordinary, rate: see modelOpts.
	ordinary map[string]bool
	rate     map[string]int
	mutate   func(string) string
	// headroom: the seed writers free room right before their saves (scripts/ci/cache-prune.sh with the lanes
	// of the save), as ci-race-cache.yml and ci-lint-cache.yml do.
	headroom bool
	// crossings: the sampled sweeps also replay every minute at which an event the sweep moves passes one it does not (sweepMinutes).
	crossings bool
	// requested: ci-main-headroom.yml runs on the request of a manual ci-main run (workflow_run, requested),
	// requestLag after the request, and the writers save one after the other at the offsets measured in
	// ciMainOffsets, instead of the Sunday cron's headroom 45 minutes ahead of one instant of saves.
	requested bool
	// pnpm: a pnpm lockfile changed together with go.sum, so the weekly run saves the two pnpm stores (0.41 GB)
	// too, and the pnpm step of ci-main-headroom.yml makes room for them (its skip keys do not hit).
	// pnpmApart is the first design, mutation only: the go step does not count the pnpm stores, so each of the
	// two steps sizes only its own save and together they leave the room short by the smaller one.
	pnpm, pnpmApart bool
	requestLag      time.Duration
	// mainBySha is the main seed key as it was, <sha> alone: nothing is saved on a day main did not move,
	// so a quiet weekend leaves the main seed where Friday left it.
	mainBySha bool
}

// runTimes are when the daily writers finish and save, as UTC {hour, minute}. A cron time is not a
// run time: GitHub started the scheduled seeds 8 to 10.5 hours after their cron minute on every day
// from 2026-11-22 to 2026-11-25 (`gh api repos/.../actions/runs?event=schedule`, one call):
//
//	cache-seed-feedback-backend  cron 03:32  started 11:46 13:26 14:04 13:18, 0 to 4 min
//	cache-seed-race              cron 03:41  started 11:58 13:39 14:15 13:29, 1 to 7 min (ended 11:59 to 14:16)
//	cache-seed-lint              cron 04:11  started 14:46 (ran 11 min, ended 14:57) and 14:12 (2 min)
//	ci-main (Sunday)             cron 13:23  started 20:24 on 11-22 and was cancelled at 21:07
//
// The order main seed, race, lint held on every observed day; how far apart they land did
// not. The dev refresh is not deployed, so its time is assumed equal to the main seed's class.
type runTimes struct {
	mainSeed, devSeed, race, lint [2]int
	// ciMain is the Sunday weekly run's save.
	ciMain [2]int
}

func (r runTimes) at(day int, hm [2]int) time.Time {
	return time.Date(2026, 11, day, hm[0], hm[1], 0, 0, time.UTC)
}

// observedTimes are the saves of 2026-11-25 (run end), the latest day observed.
var observedTimes = runTimes{mainSeed: [2]int{13, 22}, devSeed: [2]int{13, 26}, race: [2]int{13, 36}, lint: [2]int{14, 14}, ciMain: [2]int{20, 31}}

var (
	// Before this round: nothing adopted, only the hourly prune.
	planBefore = plan{times: observedTimes}
	// The adopted cuts: DWARF off in the k8s-e2e entry (898 to 755 MB zstd, x0.84) and in the lint
	// driver (1135 to 905 MB, x0.80), the module cache holding only cache/download (791 to 437 MB,
	// x0.55; see docs/development/ci.md for what the restore costs), the prune after each writer,
	// and the daily dev seed refresh.
	planAdopted = plan{
		scales:      map[string]float64{"go-k8s-e2e-v2-": 0.84, "go-lintdriver-v2-": 0.80, "go-mod-v2-": 0.55},
		writerPrune: true,
		devRefresh:  true,
		times:       observedTimes,
	}
	limits = []struct {
		name  string
		bytes int64
	}{{"10 GB", 10_000_000_000}, {"10 GiB", 10 << 30}}
)

// afterWriter runs the prune two minutes after a writer saved, when the plan has that trigger.
func (p plan) afterWriter(m *reuseModel, at time.Time) []modelEvent {
	if !p.writerPrune {
		return nil
	}
	return []modelEvent{{at.Add(2 * time.Minute), m.prune}}
}

// weekday replays 24 hours from the listing: the measured per-push CodeQL churn (the listing's overlay
// entries, one day later), the main seed saved at its observed run end (runTimes), the dev seed refreshed
// (assumed to land just after it) or else saved by a dev push at 09:10, and the prune every hour at :47.
func weekday(t *testing.T, p plan, limit int64) *reuseModel { return weekdayWith(t, p, limit, nil) }

// weekdayWith is weekday plus the events of the day's own saves.
func weekdayWith(t *testing.T, p plan, limit int64, extra func(*reuseModel) []modelEvent) *reuseModel {
	m, before, listedAt := newReuseModel(t, modelOpts{scales: p.scales, limit: limit, ordinary: p.ordinary, rate: p.rate, mutate: p.mutate})
	m.low, m.peak = 0, 0
	start, end := listedAt, listedAt.Add(24*time.Hour)
	m.now = start
	var events []modelEvent
	events = append(events, hourly(start, end, 0, m.bump)...)
	events = append(events, hourly(start, end, 47, m.prune)...)
	n := 0
	for _, c := range before {
		if !strings.HasPrefix(c.Key, "codeql-overlay-base-database-") {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, c.Created)
		if err != nil {
			t.Fatal(err)
		}
		key := overlayTail.ReplaceAllString(c.Key, fmt.Sprintf("-%040x-%d-1", n, 900+n))
		size := c.Size
		n++
		at := created.Add(24 * time.Hour)
		events = append(events, modelEvent{at, func() { m.add(key, "refs/heads/main", size, "", false) }})
		events = append(events, p.afterWriter(m, at)...)
	}
	events = append(events, modelEvent{p.times.at(26, p.times.mainSeed), func() { m.replaceSeed("main", seedSizesMain) }})
	if p.devRefresh {
		events = append(events, modelEvent{p.times.at(26, p.times.devSeed), func() { m.replaceSeed("dev", seedSizesDev) }})
	} else {
		events = append(events, modelEvent{time.Date(2026, 11, 26, 9, 10, 0, 0, time.UTC), func() { m.replaceSeed("dev", seedSizesDev) }})
	}
	if extra != nil {
		events = append(events, extra(m)...)
	}
	m.play(events)
	return m
}

var hash64 = regexp.MustCompile(`[0-9a-f]{64}`)

// rotate saves a new generation of every main entry whose key starts with prefix, as a go.mod or
// go.sum change does: the same lane with a new content hash, next to the old entry until the prune.

// generation is the main entries whose key starts with prefix, the ones a save of the next one replaces.
func (m *reuseModel) generation(prefix string) []*modelEntry {
	var old []*modelEntry
	for _, e := range m.entries {
		if strings.HasPrefix(e.Key, prefix) && e.Ref == "refs/heads/main" {
			old = append(old, e)
		}
	}
	if len(old) == 0 {
		m.t.Fatalf("no %s entry to rotate", prefix)
	}
	return old
}

// nextKey is the key of an entry's next generation, saved after a go.mod, go.sum or lockfile change.
func nextKey(e *modelEntry) string { return hash64.ReplaceAllString(e.Key, strings.Repeat("f", 64)) }

// addNext saves the next generation of old (read before any headroom deleted them, as the writer's own
// compile produced the new one regardless of what the cache still holds).
func (m *reuseModel) addNext(old []*modelEntry, busy bool) {
	for _, e := range old {
		m.add(nextKey(e), e.Ref, e.Size, "", busy)
	}
}

// touch marks every entry whose key starts with prefix as restored now, as a run that restores the
// old generation before it saves the new one does.
func (m *reuseModel) touch(prefix string) {
	for _, e := range m.entries {
		if strings.HasPrefix(e.Key, prefix) {
			e.accessed = m.now
		}
	}
}

// rotationDay is an ordinary weekday on which go.mod or go.sum changed on main. Everything keyed on
// them rotates at its next save: the daily race seed (which also saves go-mod-v2 on a miss) and the lint driver seed, each next to its old generation until the prune two
// minutes later. When two saves land in the same minute the prune cannot run between them.
func rotationDay(t *testing.T, p plan, limit int64) *reuseModel {
	return weekdayWith(t, p, limit, func(m *reuseModel) []modelEvent {
		day := func(hm [2]int) time.Time { return p.times.at(26, hm) }
		// The lint seed's headroom job starts with its run, which lasted 2 to 11 minutes on the observed days
		// (the model takes 11). Behind the race run in the shared concurrency group it cannot start before that
		// run, its prune included (two minutes after the save), has ended; saves in one minute have no group.
		lintLead := 11 * time.Minute
		if gap := day(p.times.lint).Sub(day(p.times.race)) - 2*time.Minute; gap > 0 && gap < lintLead {
			lintLead = gap
		}
		var events []modelEvent
		for _, w := range []struct {
			at       time.Time
			prefixes []string
			headroom string
			// lead is how long before the save the headroom job ran: the seed jobs compile after it. The race
			// seed ran 1 to 7 minutes on the observed days; its job limit is 30, and the model takes 20.
			lead time.Duration
		}{
			{day(p.times.race), []string{"go-race-v2-", "go-mod-v2-"}, headroomCall(t, "ci-race-cache.yml", 0), 20 * time.Minute},
			{day(p.times.lint), []string{"go-lintdriver-v2-"}, headroomCall(t, "ci-lint-cache.yml", 0), lintLead},
		} {
			// The generations are read when the headroom job runs, before it deletes anything: the new one is
			// what the writer compiles whatever the cache holds.
			var old []*modelEntry
			read := func() {
				for _, prefix := range w.prefixes {
					old = append(old, m.generation(prefix)...)
				}
			}
			if p.headroom && w.headroom != "" {
				events = append(events, modelEvent{w.at.Add(-w.lead), func() {
					read()
					m.headroom(w.headroom, "")
				}})
			}
			events = append(events, modelEvent{w.at, func() {
				if old == nil {
					read()
				}
				m.addNext(old, true)
			}})
			events = append(events, p.afterWriter(m, w.at)...)
		}
		return events
	})
}

// ciMainWeekday is a manual ci-main run on an ordinary weekday after a go.sum change: the same
// 3.3 GB of saves as sundayGoSum, but every other entry is touched hourly. ci.yml's jobs run PR code
// in the pull_request workflows, so no actions: write can be granted to them: the headroom is the separate
// workflow ci-main-headroom.yml, before the saves (45 minutes ahead on the Sunday cron, or started by the
// request of a manual run, plan.requested).
func ciMainWeekday(t *testing.T, p plan, limit int64) *reuseModel {
	return weekdayWith(t, p, limit, func(m *reuseModel) []modelEvent {
		save := p.times.at(26, p.times.ciMain)
		last := save
		if p.requested {
			last = save.Add(ciMainOffsets["go-k8s-e2e-v2-"])
		}
		return append(ciMainSaves(p, m, save, true), p.afterWriter(m, last)...)
	})
}

// ciMainSaves are the weekly writers' saves after a go.sum change: each restores the old generation of its
// lanes and saves the next one, about 3.3 GB at once. With the headroom workflow (ci-main-headroom.yml) the room is made
// at the start of the run, about 45 minutes before the saves of ci.yml's jobs; the new generation is what the
// writers compile whatever the cache still holds, so it is read before the job deletes anything.
func ciMainSaves(p plan, m *reuseModel, save time.Time, busy bool) []modelEvent {
	prefixes := strings.Fields(modelCIMainGoLanes)
	if p.pnpm {
		prefixes = append(prefixes, strings.Fields(modelCIMainPnpmLanes)...)
	}
	generations := map[string][]*modelEntry{}
	var events []modelEvent
	lead := 45 * time.Minute
	if p.requested {
		lead = -p.requestLag
	}
	if p.headroom {
		events = append(events, modelEvent{save.Add(-lead), func() {
			for _, prefix := range prefixes {
				if generations[prefix] == nil {
					generations[prefix] = m.generation(prefix)
				}
			}
			// Two steps of ci-main-headroom.yml, one after the other. The go step's skip keys are those of the
			// new generation, which this run's own writers may have saved before the listing.
			if p.pnpm {
				m.headroom(headroomCall(m.t, "ci-main-headroom.yml", 0), "")
			}
			var skip []string
			for _, prefix := range strings.Fields(modelCIMainSkipLanes) {
				for _, e := range generations[prefix] {
					skip = append(skip, nextKey(e))
				}
			}
			lanes := headroomCall(m.t, "ci-main-headroom.yml", 1)
			if p.pnpmApart {
				lanes = strings.Replace(lanes, modelCIMainPnpmLanes+" ", "", 1)
			}
			m.headroom(lanes, strings.Join(skip, " "))
		}})
	}
	if p.requested {
		// Each writer restores its old generation when its job starts, with the request, before the headroom
		// job's listing and before any entry a save of this run pushes out.
		events = append(events, modelEvent{save, func() {
			for _, prefix := range prefixes {
				generations[prefix] = m.generation(prefix)
			}
		}})
	}
	saveOne := func(prefix string) {
		m.touch(prefix)
		old := generations[prefix]
		if old == nil {
			old = m.generation(prefix)
		}
		m.addNext(old, busy)
	}
	if p.requested {
		for _, prefix := range prefixes {
			events = append(events, modelEvent{save.Add(ciMainOffsets[prefix]), func() { saveOne(prefix) }})
		}
		return events
	}
	return append(events, modelEvent{save, func() {
		for _, prefix := range prefixes {
			saveOne(prefix)
		}
	}})
}

// ciMainOffsets is when each writer of a ci-main run saves, after the run's request: measured from the
// listing of run 11-22 (started 20:24:23: lint 40 MB +2 min, generated 182 MB +2.5, the fuzz shards +4 to
// +10, go-test 707 MB +14, k8s-e2e 1.6 GB +24) and run 11-15 (the module cache +16 min).
var ciMainOffsets = map[string]time.Duration{
	"go-lint-v2-": 2 * time.Minute, "go-generated-v2-": 150 * time.Second, "go-fuzz-v2-": 7 * time.Minute,
	"go-test-v2-": 14 * time.Minute, "go-mod-v2-": 16 * time.Minute, "go-k8s-e2e-v2-": 24 * time.Minute,
	// The pnpm stores are saved by the validation job; the time is an estimate, not measured.
	"pnpm-store-v2-": 10 * time.Minute,
}

// sundayGoSum is the weekly ci-main run after a go.sum change landed since the daily seeds
// ran: it restores the old generation of the module, test, lint, generated, k8s-e2e and fuzz entries
// and saves the new one of each, about 3.3 GB at once, on a quiet weekend.
func sundayGoSum(t *testing.T, p plan, limit int64) *reuseModel {
	m, _, _ := newReuseModel(t, modelOpts{quiet: true, scales: p.scales, limit: limit, ordinary: p.ordinary, rate: p.rate, mutate: p.mutate})
	friday := time.Date(2026, 11, 27, 20, 30, 0, 0, time.UTC)
	for _, e := range m.entries {
		e.accessed, e.created = friday, friday
		// The seeds were last saved on Saturday (the daily runs include weekends); today's save is
		// an event below, so a ci-main run before it meets yesterday's seeds.
		switch e.seed {
		case "main":
			if !p.mainBySha {
				e.accessed = p.times.at(28, p.times.mainSeed)
			}
		case "dev":
			if p.devRefresh {
				e.accessed = p.times.at(28, p.times.devSeed)
			}
		}
	}
	save := p.times.at(29, p.times.ciMain)
	m.now = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	m.low, m.peak = 0, 0
	var events []modelEvent
	if !p.mainBySha {
		events = append(events, modelEvent{p.times.at(29, p.times.mainSeed), func() { m.replaceSeed("main", seedSizesMain) }})
	}
	if p.devRefresh {
		events = append(events, modelEvent{p.times.at(29, p.times.devSeed), func() { m.replaceSeed("dev", seedSizesDev) }})
	}
	events = append(events, ciMainSaves(p, m, save, false)...)
	events = append(events, p.afterWriter(m, save)...)
	events = append(events, hourly(m.now, save.Add(3*time.Hour), 47, m.prune)...)
	m.play(events)
	return m
}

// monday replays Monday 11:00 to 21:00 after a quiet weekend: the weekly lint driver entry is saved at
// the lint run's end. The old week's entry was looked up when that run started, two minutes earlier,
// fresher than every seed that nothing refreshed; the main seed is saved at its run's end and the dev
// seed was last restored on Friday unless the daily refresh runs.
func monday(t *testing.T, p plan, limit int64) *reuseModel {
	m, _, _ := newReuseModel(t, modelOpts{quiet: true, scales: p.scales, limit: limit, ordinary: p.ordinary, rate: p.rate, mutate: p.mutate})
	friday := time.Date(2026, 11, 27, 20, 30, 0, 0, time.UTC)
	start := time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)
	save := p.times.at(30, p.times.lint)
	var old *modelEntry
	for _, e := range m.entries {
		e.accessed = friday
		if strings.HasPrefix(e.Key, "go-lintdriver-v2-") {
			old = e
		}
	}
	old.accessed = save.Add(-2 * time.Minute)
	size := old.Size
	m.now = start
	m.low, m.peak = 0, 0
	var events []modelEvent
	if !p.mainBySha {
		events = append(events, modelEvent{p.times.at(30, p.times.mainSeed), func() { m.replaceSeed("main", seedSizesMain) }})
	}
	if p.devRefresh {
		events = append(events, modelEvent{p.times.at(30, p.times.devSeed), func() { m.replaceSeed("dev", seedSizesDev) }})
	}
	if p.headroom {
		// The headroom job runs before the seed's compile, about 20 minutes before the save.
		events = append(events, modelEvent{save.Add(-20 * time.Minute), func() { m.headroom(headroomCall(m.t, "ci-lint-cache.yml", 0), "") }})
	}
	events = append(events, modelEvent{save, func() {
		m.add("go-lintdriver-v2-Linux-X64-ubuntu26-"+strings.Repeat("a", 64)+"-2026-W49", "refs/heads/main", size, "", false)
	}})
	events = append(events, p.afterWriter(m, save)...)
	events = append(events, hourly(start, start.Add(10*time.Hour), 47, m.prune)...)
	m.play(events)
	return m
}

// sunday replays Sunday 20:00 to 02:00: the weekly fuzz entries (0.44 GB) are saved on top of a quiet
// weekend.
func sunday(t *testing.T, p plan, limit int64) *reuseModel {
	m, before, _ := newReuseModel(t, modelOpts{quiet: true, scales: p.scales, limit: limit, ordinary: p.ordinary, rate: p.rate, mutate: p.mutate})
	friday := time.Date(2026, 11, 27, 20, 30, 0, 0, time.UTC)
	start := time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)
	for _, e := range m.entries {
		e.accessed, e.created = friday, friday
	}
	// As in sundayGoSum, the weekend's daily saves happen: the seeds are saved every day, so by Sunday 20:00 each
	// family's set is that day's. They run before the replay window opens (the peak below is the fuzz save's, not a
	// seed rotation's); without the daily main key (mainBySha) or the dev refresh nothing is saved and the seed keeps
	// its Friday access time, the control the Monday and Sunday replays share.
	if !p.mainBySha {
		m.now = p.times.at(29, p.times.mainSeed)
		m.replaceSeed("main", seedSizesMain)
	}
	if p.devRefresh {
		m.now = p.times.at(29, p.times.devSeed)
		m.replaceSeed("dev", seedSizesDev)
	}
	m.now = start
	m.low, m.peak = 0, 0
	var events []modelEvent
	save := p.times.at(29, p.times.ciMain)
	for _, c := range before {
		if strings.HasPrefix(c.Key, "go-fuzz-v2-") {
			key := strings.Replace(c.Key, "-2026-W47", "-2026-W48", 1)
			size := c.Size
			events = append(events, modelEvent{save, func() { m.add(key, "refs/heads/main", size, "", false) }})
		}
	}
	events = append(events, p.afterWriter(m, save)...)
	events = append(events, hourly(start, start.Add(6*time.Hour), 47, m.prune)...)
	m.play(events)
	return m
}

// coincideAt makes the race and lint saves land in the same minute (minutes after 00:00 UTC).
func coincideAt(p plan, minute int) plan {
	p.times.race = [2]int{minute / 60, minute % 60}
	p.times.lint = p.times.race
	return p
}

// sweepStep is the sampling step in minutes: coarse by default, because every replay runs the prune's jq
// about thirty times (about 0.25 s) and the package has a 600 s budget in hosted CI (the default run of this
// test takes about 15 s with the crossing samples of the headroom sweeps); one minute when HIKYO_CACHE_SWEEP_FULL is set, which is how the documented
// per-minute figures were measured (several minutes).
func sweepStep(coarse int) int {
	if os.Getenv("HIKYO_CACHE_SWEEP_FULL") != "" {
		return 1
	}
	return coarse
}

// followAt makes the lint seed save three minutes after the race seed: the two workflows share one
// concurrency group, so the second run starts only when the first, its prune job included, has finished.
func followAt(p plan, minute int) plan {
	p.times.race = [2]int{minute / 60, minute % 60}
	p.times.lint = [2]int{(minute + 3) / 60, (minute + 3) % 60}
	return p
}

// sweepMinutes are the minutes a sweep replays. With step 1 every minute. Otherwise the coarse samples (every
// step-th minute) and, for a plan with crossings set, every minute at which an event the sweep moves passes an
// event it does not.
//
// The sweep moves some of the model's own events with the swept minute (the seed saves, the headroom before
// them and the prunes after them) while the rest stay put (the day's other saves and deletes). A replay's
// outcome is constant between two minutes at which a moved event passes a fixed one, so a seed lost over ten
// minutes between coarse samples is found at the crossing that opens that stretch, however the coarse samples
// fall. The hourly prune and the hourly touch are fixed events too but recur every hour: crossing them all
// samples nearly every minute (the cost of a replay is the prune's jq), so they are left to the coarse samples
// and to the full sweep. Moved and fixed events are told apart from the model's own event times in two
// replays a few minutes apart.
func sweepMinutes(t *testing.T, p plan, limit int64, from, to, step int, at func(plan, int) plan, run func(*testing.T, plan, int64) *reuseModel) []int {
	t.Helper()
	var minutes []int
	if step <= 1 {
		for minute := from; minute <= to; minute++ {
			minutes = append(minutes, minute)
		}
		return minutes
	}
	seen := map[int]bool{}
	add := func(minute int) {
		if minute >= from && minute <= to && !seen[minute] {
			seen[minute] = true
			minutes = append(minutes, minute)
		}
	}
	for minute := from; minute <= to; minute += step {
		add(minute)
	}
	if p.crossings {
		const shift = 7
		first := run(t, at(p, from), limit).eventTimes
		second := run(t, at(p, from+shift), limit).eventTimes
		count := map[time.Time]int{}
		for _, e := range first {
			count[e]++
		}
		inSecond := map[time.Time]int{}
		for _, e := range second {
			inSecond[e]++
		}
		perMinute := map[int]int{}
		var moved, fixed []time.Time
		for e, n := range count {
			for i := 0; i < n; i++ {
				if i < inSecond[e] {
					fixed = append(fixed, e)
					perMinute[e.Minute()]++
				} else {
					moved = append(moved, e)
				}
			}
		}
		if len(moved) == 0 {
			t.Fatal("the sweep moves no event of the model: there are no crossings to sample")
		}
		for _, m := range moved {
			for _, f := range fixed {
				if perMinute[f.Minute()] >= hourlyEvents {
					continue
				}
				// m sits at M when the sweep starts, so the sweep puts it on f at from+(f-M).
				// The next minute too: events that tie at the crossing sort either way around it.
				cross := from + int(f.Sub(m)/time.Minute)
				add(cross)
				add(cross + 1)
			}
		}
	}
	sort.Ints(minutes)
	return minutes
}

// hourlyEvents is how many fixed events share a minute of the hour before they count as the hourly prune or
// touch: the day has 24 of each, the other saves and deletes at most a few.
const hourlyEvents = 12

type seedSweep struct {
	minutes, evicted int
	peak             float64
	lost             []string
}

// sweepSeeds replays a scenario for every step-th minute from..to (minutes after 00:00 UTC), with at(p,
// minute) placing the saves, and collects the minutes at which a newest seed was lost.
func sweepSeeds(t *testing.T, p plan, limit int64, from, to, step int, at func(plan, int) plan, run func(*testing.T, plan, int64) *reuseModel) seedSweep {
	t.Helper()
	var out seedSweep
	for _, minute := range sweepMinutes(t, p, limit, from, to, step, at, run) {
		m := run(t, at(p, minute), limit)
		out.minutes++
		out.peak = max(out.peak, float64(m.peak)/1e9)
		out.evicted = max(out.evicted, len(m.evicted))
		if len(m.seedLost) != 0 {
			out.lost = append(out.lost, fmt.Sprintf("%02d:%02d", minute/60, minute%60))
		}
	}
	return out
}

func TestReuseBudgetModel(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(*testing.T, plan, int64) *reuseModel
	}{{"weekday", weekday}, {"monday rollover", monday}, {"sunday fuzz rollover", sunday}}

	// Before: the budget does not fit. The demand alone is over 10 GB; a weekday evicts live entries,
	// and the Monday rollover after a quiet weekend evicts the newest dev seed, with 10 GB or 10 GiB.
	// Peaks per scenario at 10 GB and at 10 GiB (they differ once an eviction has run).
	peaks := map[string][2]float64{
		"before/weekday": {10.67, 10.99}, "before/monday rollover": {11.49, 11.49}, "before/sunday fuzz rollover": {10.02, 10.23},
		"adopted/weekday": {9.48, 9.48}, "adopted/monday rollover": {10.08, 10.08}, "adopted/sunday fuzz rollover": {9.16, 9.16},
	}
	t.Run("before", func(t *testing.T) {
		for i, l := range limits {
			for _, s := range scenarios {
				m := s.run(t, planBefore, l.bytes)
				t.Log(m.report("before, " + s.name))
				m.requireDemand(t, 9.78)
				m.requirePeak(t, peaks["before/"+s.name][i])
				if l.bytes == 10_000_000_000 && s.name == "weekday" && len(m.evicted) == 0 {
					t.Fatal("the model no longer evicts on a weekday at 10 GB; update the budget section of docs/development/ci.md")
				}
				if s.name == "monday rollover" && len(m.seedLost) == 0 {
					t.Fatalf("the model no longer loses the dev seed at the Monday rollover at %s; update the budget section of docs/development/ci.md", l.name)
				}
			}
		}
	})

	// After: the newest main and dev seeds survive a weekday and the Monday rollover at either limit.
	// What else is evicted is reported and pinned in docs/development/ci.md.
	t.Run("adopted", func(t *testing.T) {
		for i, l := range limits {
			for _, s := range scenarios {
				m := s.run(t, planAdopted, l.bytes)
				t.Log(m.report("adopted, " + s.name))
				m.requireDemand(t, 8.72)
				m.requirePeak(t, peaks["adopted/"+s.name][i])
				// At 10 GiB nothing live is evicted at all; at 10 GB only the Monday instant, when the
				// old and new lint driver entries coexist for the two minutes before the prune, takes
				// the four least recently used idle entries (three pinned tools, go-mod-v2).
				if l.bytes != 10_000_000_000 && len(m.evicted) != 0 {
					t.Fatalf("%s evicts %v at %s", s.name, m.evicted, l.name)
				}
				if l.bytes == 10_000_000_000 && s.name != "monday rollover" && len(m.evicted) != 0 {
					t.Fatalf("%s evicts %v at %s", s.name, m.evicted, l.name)
				}
				if l.bytes == 10_000_000_000 && s.name == "monday rollover" && len(m.evicted) != 4 {
					t.Fatalf("monday rollover evicts %d live entries at 10 GB, documented 4: %v", len(m.evicted), m.evicted)
				}
				if len(m.seedLost) != 0 {
					t.Fatalf("%s at %s loses a newest seed: %v", s.name, l.name, m.seedLost)
				}
			}
		}
	})

	// Days that rotate keys. go.mod or go.sum changed on main on 7 of the last 30 days (committer
	// date, origin/main at 2026-11-25), one of them a Sunday. The rotated entries coexist with the old
	// generation until the prune, so these days peak above an ordinary weekday and, at 10.00 GB, take
	// idle entries. Scheduled runs start hours after their cron minute, and when the race and lint
	// saves coincide no prune can run between them. The Sunday case is the usual one after any
	// go.mod/go.sum week: only the weekly ci-main writes the test, lint, generated, k8s-e2e and fuzz
	// entries, about 3.3 GB at once. Whether the newest seeds survive is pinned below for every minute.
	t.Run("go.mod and go.sum change days", func(t *testing.T) {
		days := []struct {
			name string
			p    plan
			run  func(*testing.T, plan, int64) *reuseModel
			peak [2]float64
			live [2]int
		}{
			{"rotation day, observed times", planAdopted, rotationDay, [2]float64{10.06, 10.08}, [2]int{3, 0}},
			{"rotation day, race at 14:14 and lint three minutes later (shared concurrency group)", followAt(planAdopted, 14*60+14), rotationDay, [2]float64{10.06, 10.08}, [2]int{3, 0}},
			{"rotation day, race at 11:59 and lint three minutes later", followAt(planAdopted, 11*60+59), rotationDay, [2]float64{10.06, 10.08}, [2]int{3, 0}},
			{"rotation day without the shared group, both saves at 14:14", coincideAt(planAdopted, 14*60+14), rotationDay, [2]float64{11.35, 11.37}, [2]int{12, 9}},
			{"rotation day without the shared group, both saves at 11:59", coincideAt(planAdopted, 11*60+59), rotationDay, [2]float64{11.34, 11.37}, [2]int{9, 6}},
			{"sunday go.sum", planAdopted, sundayGoSum, [2]float64{12.02, 12.02}, [2]int{7, 5}},
		}
		for i, l := range limits {
			for _, d := range days {
				m := d.run(t, d.p, l.bytes)
				t.Log(m.report("adopted, " + d.name))
				m.requireDemand(t, 8.72)
				m.requirePeak(t, d.peak[i])
				if len(m.evicted) != d.live[i] {
					t.Fatalf("%s evicts %d live entries at %s, documented %d: %v", d.name, len(m.evicted), l.name, d.live[i], m.evicted)
				}
				if len(m.seedLost) != 0 {
					t.Fatalf("%s at %s loses a newest seed: %v", d.name, l.name, m.seedLost)
				}
			}
		}
		// The module cache is a casualty of the Monday instant at 10.00 GB; the daily race seed
		// saves it again at its next run, where before only the Sunday ci-main run did.
		m := monday(t, planAdopted, 10_000_000_000)
		if !slices.ContainsFunc(m.evicted, func(k string) bool { return strings.HasPrefix(k, "go-mod-v2-") }) {
			t.Fatalf("the Monday instant no longer evicts go-mod-v2; update the budget section of docs/development/ci.md: %v", m.evicted)
		}
	})

	// The observed day window, every minute with HIKYO_CACHE_SWEEP_FULL=1 and otherwise every third hour (at :59;
	// the headroom sweeps add the crossings of sweepMinutes). On a rotation day the race seed saves at any minute from 10:59 to 16:59 (the observed
	// seed runs ended 11:25 to 14:57) and the lint seed three minutes later, because the two share one
	// concurrency group: the second run starts when the first, its prune job included, has finished.
	// The Sunday ci-main run after a go.sum change saves at any time from 10:59 to 22:59 (cron 13:23,
	// observed 20:31). The newest main and dev seeds must survive all of them at both limits. The
	// survival rests on stated assumptions, each shown load-bearing below: every weekday feedback run
	// restores a seed (the live seed, bump), and main is saved every day (the daily key component).
	sweepRotation := func(t *testing.T, p plan, limit int64, at func(plan, int) plan) seedSweep {
		return sweepSeeds(t, p, limit, 10*60+59, 16*60+59, sweepStep(180), at, rotationDay)
	}
	sweepSunday := func(t *testing.T, p plan, limit int64) seedSweep {
		return sweepSeeds(t, p, limit, 10*60+59, 22*60+59, sweepStep(360), func(p plan, minute int) plan {
			p.times.ciMain = [2]int{minute / 60, minute % 60}
			return p
		}, sundayGoSum)
	}
	logSweep := func(t *testing.T, name string, l struct {
		name  string
		bytes int64
	}, sweep seedSweep) {
		t.Helper()
		t.Logf("%s, %s: %d minutes, seed lost at %d, worst peak %.2f GB, most live entries evicted %d", name, l.name, sweep.minutes, len(sweep.lost), sweep.peak, sweep.evicted)
	}
	t.Run("seed survival at every minute", func(t *testing.T) {
		for _, l := range limits {
			// The serialised rotation sweep is the baseline of two subtests: run it once, here in the owner, because a
			// parallel child must not fail the parent's t.
			serialised := sweepRotation(t, planAdopted, l.bytes, followAt)
			t.Run("rotation day/"+l.name, func(t *testing.T) {
				t.Parallel()
				sweep := serialised
				logSweep(t, "race then lint", l, sweep)
				if len(sweep.lost) != 0 {
					t.Fatalf("a rotation day loses a newest seed at %v (%s)", sweep.lost, l.name)
				}
			})
			t.Run("rotation day, saves in one minute/"+l.name, func(t *testing.T) {
				t.Parallel()
				// Without the shared concurrency group: the worst the model can show.
				sweep := sweepRotation(t, planAdopted, l.bytes, coincideAt)
				logSweep(t, "coincide", l, sweep)
				serial := serialised
				if len(sweep.lost) != 0 || sweep.peak <= serial.peak {
					t.Fatalf("coincident saves must peak above the serialised ones (%.2f against %.2f GB) and still keep the seeds: lost %v", sweep.peak, serial.peak, sweep.lost)
				}
			})
			t.Run("sunday go.sum/"+l.name, func(t *testing.T) {
				t.Parallel()
				sweep := sweepSunday(t, planAdopted, l.bytes)
				logSweep(t, "sunday", l, sweep)
				if len(sweep.lost) != 0 {
					t.Fatalf("the Sunday ci-main run loses a newest seed at %v (%s)", sweep.lost, l.name)
				}
			})
			// The daily component of the main key: with the key as it was (the commit alone) nothing is
			// saved on a day main did not move, the main seed keeps its Friday access time over a quiet
			// weekend, and the Sunday ci-main run after a go.sum week takes it.
			t.Run("sunday go.sum, main key without the day/"+l.name, func(t *testing.T) {
				t.Parallel()
				p := planAdopted
				p.mainBySha = true
				sweep := sweepSunday(t, p, l.bytes)
				logSweep(t, "sunday, key by sha", l, sweep)
				if len(sweep.lost) == 0 {
					t.Fatalf("with the main key by commit alone the Sunday run no longer loses the main seed at %s; the daily key component is no longer load-bearing, update docs/development/ci.md", l.name)
				}
			})
			// Sensitivity: if a weekday run touched the seed of a family no more often than any other
			// busy entry (the hour mark, a tie going against the seeds), what is lost on a rotation day.
			for _, family := range []string{"main", "dev"} {
				t.Run("sensitivity, "+family+" seed as an ordinary entry/"+l.name, func(t *testing.T) {
					t.Parallel()
					if l.bytes != 10_000_000_000 && sweepStep(0) == 0 {
						t.Skip("at 10 GiB the sampled run shows no loss either way; HIKYO_CACHE_SWEEP_FULL=1 measures it")
					}
					p := planAdopted
					p.ordinary = map[string]bool{"main": family != "dev", "dev": family != "main"}
					// The losing minutes are short windows between the three-hour samples, so replay the crossings too.
					p.crossings = l.bytes == 10_000_000_000
					sweep := sweepRotation(t, p, l.bytes, followAt)
					logSweep(t, "ordinary "+family, l, sweep)
					// At 10.00 GB the seeds then lose to the hourly-touched entries on a rotation day; at
					// 10 GiB the serialised saves peak at 10.84 GB at most and the main seed is never lost.
					if l.bytes == 10_000_000_000 && len(sweep.lost) == 0 {
						t.Fatalf("with the %s seed touched like any other entry no minute loses a seed at %s; the live-seed assumption is no longer load-bearing, update docs/development/ci.md", family, l.name)
					}
					// The dev seed alone loses at 2 of 361 minutes at 10 GiB (per-minute run, docs/development/ci.md),
					// which the coarse sample does not see, so it is not pinned here.
					if l.bytes != 10_000_000_000 && family != "dev" && len(sweep.lost) != 0 {
						t.Fatalf("with the %s seed touched like any other entry a seed is lost at %v (%s); update docs/development/ci.md", family, sweep.lost, l.name)
					}
				})
			}
		}
		// A quiet weekend with the key as it was: the Monday rollover loses the main seed at 10.00 GB.
		t.Run("monday, main key without the day", func(t *testing.T) {
			p := planAdopted
			p.mainBySha = true
			for _, l := range limits {
				m := monday(t, p, l.bytes)
				t.Log(m.report("monday, key by sha, " + l.name))
			}
			if m := monday(t, p, 10_000_000_000); len(m.seedLost) == 0 {
				t.Fatalf("with the main key by commit alone the Monday rollover no longer loses the main seed at 10.00 GB: %s", m.report("monday"))
			}
			if m := monday(t, planAdopted, 10_000_000_000); len(m.seedLost) != 0 {
				t.Fatalf("with the daily key the Monday rollover loses a seed: %v", m.seedLost)
			}
		})
	})

	// The headroom step (scripts/ci/cache-prune.sh, run by the race, lint and ci-main writers before their
	// saves) is what makes the survival of the newest seeds independent of traffic. Without it a seed
	// survives only because feedback runs touch it more often than the busy entries (the live-seed
	// assumption): main sees about 4 PRs a day and dev about 10 (24 and 80 in the 8 days to 2026-11-25), and
	// the cli and tooling entries are restored only by the lanes that read them. The sparse cases below
	// restore the seed of a family that few times a day, or never between its daily saves; with the step no
	// minute loses a seed and GitHub never evicts anything, because the step deletes what it must first
	// (the entries it deletes are the ones GitHub would have evicted, chosen with the seeds protected).
	t.Run("headroom before the saves", func(t *testing.T) {
		traffic := []struct {
			name string
			rate map[string]int
		}{
			{"observed traffic (main 4, dev 10 restores a day)", map[string]int{"main": 4, "dev": 10}},
			{"no restore between the daily saves", map[string]int{"main": 0, "dev": 0}},
		}
		for _, l := range limits {
			for i, tr := range traffic {
				t.Run(tr.name+"/"+l.name, func(t *testing.T) {
					t.Parallel()
					p := planAdopted
					p.rate = tr.rate
					p.headroom = true
					p.crossings = l.bytes == 10_000_000_000
					with := sweepSeeds(t, p, l.bytes, 10*60+59, 16*60+59, sweepStep(180), followAt, rotationDay)
					logSweep(t, "headroom, "+tr.name, l, with)
					// The acceptance test is that the newest seeds survive; a short peak that evicts one idle entry (a
					// CodeQL save or a daily save the headroom did not size) is ordinary LRU behaviour.
					if len(with.lost) != 0 || with.evicted > 2 {
						t.Fatalf("with the headroom step a rotation day loses seeds at %v and GitHub evicts up to %d entries (%s, %s)", with.lost, with.evicted, tr.name, l.name)
					}
					// The same traffic without the step: at 10.00 GB the sparse seeds are the least recently
					// used entries of the repository and go first.
					if i == 1 && l.bytes == 10_000_000_000 {
						p.headroom = false
						p.crossings = false
						without := sweepSeeds(t, p, l.bytes, 10*60+59, 16*60+59, sweepStep(180), followAt, rotationDay)
						logSweep(t, "no headroom, "+tr.name, l, without)
						if len(without.lost) == 0 {
							t.Fatalf("without the headroom step no minute loses a seed under %s at %s; the step is no longer load-bearing, update docs/development/ci.md", tr.name, l.name)
						}
					}
				})
			}
			// The mutations the script tests kill, seen from the model: a selection that may delete a newest seed
			// loses it, and one that frees nothing leaves the seeds to GitHub's eviction.
			if l.bytes == 10_000_000_000 {
				for name, mutate := range map[string]func(string) string{
					"a newest seed is deletable": func(s string) string {
						return strings.Replace(s, "[$left[] | select(.id | IN($newest[]) | not)] as $open", "$left as $open", 1)
					},
					"no headroom": func(s string) string { return strings.Replace(s, "($regular + $headroom.list)[]", "$regular[]", 1) },
				} {
					t.Run("mutation, "+name, func(t *testing.T) {
						t.Parallel()
						p := planAdopted
						p.rate = map[string]int{"main": 0, "dev": 0}
						p.headroom = true
						p.mutate = mutate
						sweep := sweepSeeds(t, p, l.bytes, 10*60+59, 16*60+59, sweepStep(360), followAt, rotationDay)
						logSweep(t, "mutation, "+name, l, sweep)
						if len(sweep.lost) == 0 {
							t.Fatalf("the model does not see the mutation %q: no seed is lost", name)
						}
					})
				}
			}
			t.Run("monday rollover and the Sunday ci-main run/"+l.name, func(t *testing.T) {
				t.Parallel()
				p := planAdopted
				p.rate = map[string]int{"main": 0, "dev": 0}
				p.headroom = true
				m := monday(t, p, l.bytes)
				t.Log(m.report("headroom, monday, no restore between saves"))
				if len(m.seedLost) != 0 || len(m.evicted) != 0 {
					t.Fatalf("with the headroom step the Monday rollover loses seeds or evicts: %s", m.report("monday"))
				}
				sweep := sweepSeeds(t, p, l.bytes, 10*60+59, 22*60+59, sweepStep(360), func(p plan, minute int) plan {
					p.times.ciMain = [2]int{minute / 60, minute % 60}
					return p
				}, sundayGoSum)
				logSweep(t, "headroom, sunday ci-main", l, sweep)
				if len(sweep.lost) != 0 {
					t.Fatalf("the Sunday ci-main run loses a newest seed at %v with the headroom job (%s)", sweep.lost, l.name)
				}
			})
			// ci-main after a go.sum change on an ordinary weekday (a manual run), the busiest case for a seed
			// nothing restores: every other entry is touched hourly, and 3.3 GB are saved at once.
			t.Run("ci-main on a weekday/"+l.name, func(t *testing.T) {
				t.Parallel()
				p := planAdopted
				p.rate = map[string]int{"main": 0, "dev": 0}
				at := func(p plan, minute int) plan {
					p.times.ciMain = [2]int{minute / 60, minute % 60}
					return p
				}
				p.headroom = true
				with := sweepSeeds(t, p, l.bytes, 10*60+59, 22*60+59, sweepStep(360), at, ciMainWeekday)
				logSweep(t, "headroom, ci-main on a weekday", l, with)
				p.headroom = false
				without := sweepSeeds(t, p, l.bytes, 10*60+59, 22*60+59, sweepStep(360), at, ciMainWeekday)
				logSweep(t, "no headroom, ci-main on a weekday", l, without)
				if len(with.lost) != 0 {
					t.Fatalf("a manual ci-main run on a weekday loses a newest seed at %v with the headroom job (%s)", with.lost, l.name)
				}
				if len(without.lost) == 0 {
					t.Fatalf("without the headroom job a manual ci-main run on a weekday no longer loses a seed at %s; update docs/development/ci.md", l.name)
				}
			})
			// A pnpm lockfile changing on the same day as go.sum adds the two pnpm stores (0.41 GB) to the saves.
			// The newest seeds survive it, and the first design (the go step not counting the stores) does not.
			t.Run("ci-main on a weekday with a pnpm lockfile change/"+l.name, func(t *testing.T) {
				t.Parallel()
				p := planAdopted
				p.rate = map[string]int{"main": 0, "dev": 0}
				p.headroom, p.pnpm = true, true
				at := func(p plan, minute int) plan {
					p.times.ciMain = [2]int{minute / 60, minute % 60}
					return p
				}
				with := sweepSeeds(t, p, l.bytes, 10*60+59, 22*60+59, sweepStep(360), at, ciMainWeekday)
				logSweep(t, "headroom, ci-main on a weekday with a pnpm lockfile change", l, with)
				if len(with.lost) != 0 {
					t.Fatalf("a ci-main run with a pnpm lockfile change loses a newest seed at %v with the headroom job (%s)", with.lost, l.name)
				}
				p.pnpmApart = true
				apart := sweepSeeds(t, p, l.bytes, 10*60+59, 22*60+59, sweepStep(360), at, ciMainWeekday)
				logSweep(t, "headroom steps sized apart, ci-main on a weekday with a pnpm lockfile change", l, apart)
				if l.bytes == 10_000_000_000 && len(apart.lost) == 0 {
					t.Fatalf("sizing the pnpm stores apart no longer loses a seed at %s; update docs/development/ci.md", l.name)
				}
			})
			// The same manual run with the headroom started by its request (ci-main-headroom.yml, workflow_run
			// requested) instead of 45 minutes ahead: the writers save while the headroom job queues, runs its
			// checkout and lists the cache, so the saves of the first minutes (lint, generated, fuzz) can land
			// before it. requestLag is how long after the request the script's listing is taken.
			t.Run("ci-main on a weekday, headroom on request/"+l.name, func(t *testing.T) {
				t.Parallel()
				for _, lag := range []time.Duration{time.Minute, 3 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
					p := planAdopted
					p.rate = map[string]int{"main": 0, "dev": 0}
					p.headroom, p.requested, p.requestLag = true, true, lag
					at := func(p plan, minute int) plan {
						p.times.ciMain = [2]int{minute / 60, minute % 60}
						return p
					}
					sweep := sweepSeeds(t, p, l.bytes, 10*60+59, 22*60+59, sweepStep(360), at, ciMainWeekday)
					logSweep(t, fmt.Sprintf("headroom %v after the request, ci-main on a weekday", lag), l, sweep)
					if lag <= 10*time.Minute && len(sweep.lost) != 0 {
						t.Fatalf("a manual ci-main run loses a newest seed at %v with the headroom %v after its request (%s)", sweep.lost, lag, l.name)
					}
				}
			})
		}
	})

	// What each adopted measure does in the model.
	t.Run("each measure is load-bearing", func(t *testing.T) {
		const gb = int64(10_000_000_000)
		without := func(f func(*plan)) plan {
			p := planAdopted
			f(&p)
			return p
		}
		// The daily dev refresh keeps the dev seed alive across the weekend.
		if m := monday(t, without(func(p *plan) { p.devRefresh = false }), gb); len(m.seedLost) == 0 {
			t.Fatalf("without the dev refresh the Monday rollover no longer loses the dev seed: %s", m.report("monday"))
		}
		// The shrinks take the weekly peak from 11.49 to 10.08 GB and the demand from 9.78 to 8.72.
		if m := monday(t, without(func(p *plan) { p.scales = nil }), gb); float64(m.peak)/1e9 < 11.4 || len(m.evicted) <= 4 {
			t.Fatalf("without the shrinks the Monday peak should be 11.49 GB and evict more than four entries: %s", m.report("monday"))
		}
		// The prune after a writer shortens the window in which two generations coexist. On a rotation day
		// that decides what is evicted (3 live entries at 10.00 GB with it, 11 without). On an ordinary
		// weekday it only lowers the peak (9.48 against 10.00 GB, still just under the limit), so neither
		// run evicts since the retired version-1 feedback seed left the budget. Monday and Sunday are
		// unchanged because the model evicts at the moment of the save.
		noPrune := without(func(p *plan) { p.writerPrune = false })
		if a, b := weekday(t, planAdopted, gb), weekday(t, noPrune, gb); a.peak >= b.peak {
			t.Fatalf("the prune after a writer no longer lowers the weekday peak (%.2f against %.2f GB); update the budget section of docs/development/ci.md", float64(a.peak)/1e9, float64(b.peak)/1e9)
		}
		if a, b := rotationDay(t, planAdopted, gb), rotationDay(t, noPrune, gb); a.peak >= b.peak || len(a.evicted) >= len(b.evicted) {
			t.Fatalf("the prune after a writer no longer helps on a rotation day (%d against %d evicted); update the budget section of docs/development/ci.md", len(a.evicted), len(b.evicted))
		}
		for _, run := range []func(*testing.T, plan, int64) *reuseModel{monday, sunday} {
			a, b := run(t, planAdopted, gb), run(t, without(func(p *plan) { p.writerPrune = false }), gb)
			if a.peak != b.peak || len(a.evicted) != len(b.evicted) {
				t.Fatal("the prune after a writer now changes Monday or Sunday, update the budget section of docs/development/ci.md")
			}
		}
	})
}

// headroomCall is what one headroom step of a workflow passes the script, as the script sees it: the replay makes
// room with the workflows' own lanes and reserved bytes, so it proves them and not a copy.
func headroomCall(t *testing.T, file string, step int) string {
	t.Helper()
	workflow, _ := readWorkflowFile(t, file)
	job, _ := workflow["jobs"].(map[string]any)["headroom"].(map[string]any)
	var calls []string
	for _, value := range job["steps"].([]any) {
		env, _ := value.(map[string]any)["env"].(map[string]any)
		if prefixes, ok := env["HEADROOM_PREFIXES"].(string); ok {
			calls = append(calls, templateExpression.ReplaceAllString(prefixes, ""))
		}
	}
	if step >= len(calls) {
		t.Fatalf("%s has no headroom call %d", file, step)
	}
	return calls[step]
}

var templateExpression = regexp.MustCompile(`\$\{\{[^}]*\}\}-`)

// The lanes the model's headroom steps name, one entry per script invocation in the order of the workflow's steps, which
// TestReuseModelNamesTheWorkflowLanes ties to the workflows': a lane dropped from a workflow's step must fail the model,
// a lane dropped from the model here must fail it too, and one call over two lanes is not two calls (a call judges its
// own save against the room).
const (
	modelRaceLanes = "go-race-v2- go-mod-v2-"
	modelLintLanes = "go-lintdriver-v2-"
	// ci-main-headroom.yml's two steps, and the lanes of ciMainSaves.
	modelCIMainGoLanes   = "go-mod-v2- go-test-v2- go-lint-v2- go-generated-v2- go-k8s-e2e-v2- go-fuzz-v2-"
	modelCIMainPnpmLanes = "pnpm-store-v2-"
	// The lanes whose exact keys must all exist on main before the go step frees nothing. Not go-fuzz-v2: its key
	// carries the ISO week, so it misses every Sunday.
	modelCIMainSkipLanes = "go-mod-v2- go-test-v2- go-lint-v2- go-generated-v2- go-k8s-e2e-v2-"
)

func TestReuseModelNamesTheWorkflowLanes(t *testing.T) {
	// A lane's reserved size for when it has no entry (`=<bytes>`) is not part of the lane.
	// The reserve for saves no lane sizes is the workflows' own: the model reads it from them (headroomCall).
	templates := regexp.MustCompile(`\$\{\{[^}]*\}\}-| unsized-saves=[0-9]+|=[0-9]+`)
	for file, want := range map[string][]string{
		"ci-race-cache.yml": {modelRaceLanes},
		"ci-lint-cache.yml": {modelLintLanes},
		// The first step sizes the pnpm stores by their own skip keys, the go step counts them too (see the steps).
		"ci-main-headroom.yml": {modelCIMainPnpmLanes, modelCIMainGoLanes + " " + modelCIMainPnpmLanes},
	} {
		workflow, _ := readWorkflowFile(t, file)
		job, _ := workflow["jobs"].(map[string]any)["headroom"].(map[string]any)
		var calls []string
		for _, step := range job["steps"].([]any) {
			env, _ := step.(map[string]any)["env"].(map[string]any)
			if prefixes, ok := env["HEADROOM_PREFIXES"].(string); ok {
				lanes := strings.Fields(templates.ReplaceAllString(prefixes, ""))
				slices.Sort(lanes)
				calls = append(calls, strings.Join(lanes, " "))
			}
		}
		var model []string
		for _, call := range want {
			lanes := strings.Fields(call)
			slices.Sort(lanes)
			model = append(model, strings.Join(lanes, " "))
		}
		if !slices.Equal(calls, model) {
			t.Fatalf("%s makes room per call for %q, the model for %q", file, calls, model)
		}
	}
}

// The go step of ci-main-headroom.yml frees nothing only when main holds the exact key of every lane a ci-main run
// saves on a go.mod or go.sum change: a hit on one of them, as when go-test-v2 is saved before the listing or
// go-k8s-e2e-v2 was evicted alone, says nothing about the others.
func TestReuseModelGoStepNeedsEveryKey(t *testing.T) {
	skipLanes := strings.Fields(modelCIMainSkipLanes)
	keys := func(m *reuseModel) (keys []string) {
		for _, lane := range skipLanes {
			for _, e := range m.generation(lane) {
				keys = append(keys, e.Key)
			}
		}
		return keys
	}
	lanes := headroomCall(t, "ci-main-headroom.yml", 1)
	for _, evicted := range append([]string{""}, skipLanes...) {
		m, _, _ := newReuseModel(t, modelOpts{limit: 10 << 30})
		skip := strings.Join(keys(m), " ")
		m.entries = slices.DeleteFunc(m.entries, func(e *modelEntry) bool { return evicted != "" && strings.HasPrefix(e.Key, evicted) })
		m.headroom(lanes, skip)
		if (len(m.freed) == 0) != (evicted == "") {
			t.Errorf("without main's %q entry the go step freed %d entries, want some only when a key is missing", evicted, len(m.freed))
		}
	}
	// The pnpm step may delete an entry whose hit the go step would have trusted, so it runs first: the go step then
	// sees the miss and makes room for the replacement as well.
	m, _, _ := newReuseModel(t, modelOpts{limit: 10 << 30})
	skip, test := strings.Join(keys(m), " "), m.generation("go-test-v2-")[0]
	test.accessed = m.now.Add(-96 * time.Hour)
	m.add("fill-v1-x", "refs/heads/main", 9_700_000_000-m.total(), "", true)
	m.headroom(headroomCall(t, "ci-main-headroom.yml", 0), "")
	if slices.Contains(m.entries, test) {
		t.Fatal("the pnpm step no longer deletes the idle go-test-v2 entry; pick another scenario")
	}
	m.headroom(lanes, skip)
	if total := m.total() + test.Size + 2*205e6; total > 9_750_000_000 {
		t.Fatalf("the go-test-v2 entry the pnpm step deleted is saved again without room: %d bytes", total)
	}
}

// A lane named in HEADROOM_PREFIXES with no main entry is sized from its newest entry on another ref, so its save
// is reserved as it is when main holds the entry. The newest seeds survive that call at both limits.
func TestReuseModelAbsentLaneIsSized(t *testing.T) {
	const race = "go-race-v2-Linux-X64-"
	for _, l := range limits {
		for _, scenario := range []string{"main", "dev", "none"} {
			m, _, _ := newReuseModel(t, modelOpts{limit: l.bytes})
			kept := m.entries[:0]
			for _, e := range m.entries {
				switch {
				case !strings.HasPrefix(e.Key, race) || e.Ref != "refs/heads/main":
				case scenario == "dev":
					e.Ref = "refs/heads/dev"
				case scenario == "none":
					continue
				}
				kept = append(kept, e)
			}
			m.entries = kept
			// The race entry is 0.7 GB: sized, it must make room (0.7 GB beyond the budget here); unsized, it makes none.
			m.entries = append(m.entries, &modelEntry{apiReuseEntry: apiReuseEntry{ID: 1, Ref: "refs/heads/main", Key: "fill-v1-x", Size: 9_750_000_000 - m.total() + 100_000_000}, created: m.now.Add(-96 * time.Hour), accessed: m.now.Add(-96 * time.Hour)})
			before := len(m.entries)
			m.headroom(race, "")
			gone := before - len(m.entries)
			if (scenario == "none") != (gone == 0) {
				t.Fatalf("%s, race lane on %s: headroom deleted %d entries, want deletions only when the lane is sized", l.name, scenario, gone)
			}
			if len(m.seedLost) != 0 {
				t.Fatalf("%s, race lane on %s: seeds lost: %v", l.name, scenario, m.seedLost)
			}
		}
	}
}
