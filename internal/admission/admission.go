// Package admission is the pre-authentication admission control the threat
// model requires and the ops spec dimensions: an instance-wide semaphore over
// Argon2id execution, a bounded queue, per-source-IP rate limiting, and
// per-account backoff.
//
// Why instance-wide and not just per-account/per-IP: a distributed attempt
// spread across many usernames and many source IPs never trips either bucket,
// while each accepted attempt consumes 64 MiB of memory and a durable audit
// write. Per-account and per-IP backoff is necessary and insufficient, so
// both exist here.
//
// State placement follows the deployment shape. On a single node (the default)
// the per-IP, per-account, and per-issuer counters live in process memory:
// process-local state is the whole instance's state, and a durable throttle
// table would add a write per failed attempt, amplifying exactly the flood it
// is meant to bound. Under multi-node HA (#146) those counters move to a shared
// datastore table (see SharedStore): a distributed attempt that hops between
// nodes must still hit one installation-wide bucket, so node hopping cannot
// bypass a limit. The concurrency semaphore is ALWAYS per node, HA or not: it
// bounds this node's own RAM budget for in-flight Argon2id work, which is a
// property of the node, not the installation.
package admission

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
)

// Ops-spec values (§ 4, pre-auth admission).
const (
	// DefaultBudgetMiB is 256 MiB of verification work plus 16 MiB of global
	// implementation headroom, reserved once rather than per worker.
	DefaultBudgetMiB = 272
	// HeadroomMiB is that reserved global slice.
	HeadroomMiB = 16
	// MaxConcurrency caps the derived concurrency however large the budget is.
	MaxConcurrency = 8
	// QueueDepth bounds waiters; beyond it the answer is a uniform refusal
	// that performs no unbounded work.
	QueueDepth = 16
	// PerIPPerMinute is the sliding per-source-IP attempt allowance for paths
	// that can run Argon2id.
	PerIPPerMinute = 10
	// MetaPerIPPerMinute is the discovery endpoint's own allowance. It is
	// looser because the endpoint is cheap and `login` legitimately calls it
	// before every authentication — charging it against the verification
	// budget would make the client's own capability check the thing that
	// throttles the client.
	MetaPerIPPerMinute = 60
	// PollPerIPPerMinute is the device-token poll's own per-IP allowance. One
	// waiting CLI polls 12 times a minute (the 5 s interval), so charging polls
	// to PerIPPerMinute throttled a single honest login. A poll presents a
	// 256-bit device code and verifies nothing expensive; 30 fits two devices
	// behind one address. It bounds the audit writes of made-up codes.
	PollPerIPPerMinute = 30
	// MaxConcurrentPolls bounds the polls waiting or holding a slot together.
	// A burst of polls then leaves half the queue to sign-ins.
	MaxConcurrentPolls = QueueDepth / 2
	// IssuerRefreshPerMinute is how many unknown-`kid` JWKS refreshes one
	// configured issuer may trigger per minute (#62). It is small because it
	// bounds an OUTBOUND fetch amplifier on a pre-authentication path, and
	// because the legitimate trigger — an issuer rotating its signing keys —
	// needs exactly one.
	IssuerRefreshPerMinute = 5
	// FailuresBeforeBackoff is how many consecutive per-account failures pass
	// before the delay starts.
	FailuresBeforeBackoff = 5
	// MaxAccountBackoff caps the exponential delay. There is no hard lockout:
	// locking out a known username is a free denial-of-service lever, and the
	// permission model already refuses unadministrable states.
	MaxAccountBackoff = 60 * time.Second
	// RetryAfter is what a refusal advertises when no window says when capacity
	// returns: a full queue, a cancelled wait, a concurrency cap, a saturated
	// tracking set, an unreachable shared counter, and the per-account backoff.
	// The last one is deliberate rather than unknowable: advertising the
	// account's own delay would tell any prober of that username how many
	// consecutive failures it carries. A windowed refusal carries its own wait
	// instead (see RateLimitedError).
	RetryAfter = 5 * time.Second
	// MaxTrackedSubjects bounds how many source IPs and account buckets the
	// limiter remembers. Both maps are keyed by attacker-chosen values — any
	// source address, any presented username — so without a bound the
	// throttle becomes the memory-exhaustion vector it exists to prevent.
	// When the bound is hit, entries whose windows have elapsed are dropped
	// first; only if that frees nothing is the oldest live entry evicted, and
	// evicting a live bucket only ever forgives an attacker, never a
	// legitimate user.
	MaxTrackedSubjects = 4096
)

// ErrOverloaded is the uniform overload outcome. Every pre-auth path answers
// it identically — same status, same body, same timing — which is the
// enumeration-uniformity rule one layer earlier than unauthorized ≡
// nonexistent.
var ErrOverloaded = errors.New("admission: instance-wide budget exhausted")

// RateLimitedError is a windowed limiter's refusal. It is its Cause for every
// errors.Is decision, so the wire code and body stay the uniform 429, and it
// additionally carries when the refusing window reopens for this
// subject, so the Retry-After header is the truth rather than a guess. The
// wait is derived only from the subject's own history in that window.
type RateLimitedError struct {
	// Cause is the refusal as the limiter states it, and what errors.Is
	// decisions see: ErrOverloaded, or a narrower sentinel with its own
	// public mapping.
	Cause error
	// Wait is how long until the refusing window admits this subject again,
	// absent new traffic.
	Wait time.Duration
}

func (e *RateLimitedError) Error() string { return e.Cause.Error() }
func (e *RateLimitedError) Unwrap() error { return e.Cause }

// RetryAfter reports the carried wait. The server reads it through an
// interface, so no package outside admission needs the concrete type.
func (e *RateLimitedError) RetryAfter() time.Duration { return e.Wait }

// RetryAfterSeconds renders a wait as the whole seconds a Retry-After header
// carries: rounded UP, because a rounded-down value would name an instant the
// window still refuses, and never below 1, which the contract requires.
func RetryAfterSeconds(wait time.Duration) int {
	return max(1, int(math.Ceil(wait.Seconds())))
}

// Config is the tunable half. ArgonMemoryKiB must be the value the login path
// actually uses: the derived concurrency is a function of it, so raising the
// KDF cost lowers concurrency automatically instead of silently doubling the
// memory bill.
type Config struct {
	BudgetMiB      int
	ArgonMemoryKiB uint32
	// PerIPPerMinute overrides the per-source-IP attempt allowance. Zero means
	// the locked default. A value above MetaPerIPPerMinute also raises the cheap
	// discovery allowance, so a test harness driving many complete login flows
	// from one loopback address does not throttle its own capability checks. A
	// smaller value never lowers the locked discovery default. The server
	// refuses the override outside development mode, so a production instance
	// cannot be handed a raised ceiling by an environment variable.
	PerIPPerMinute int
	// Now is injectable so the backoff and rate-limit curves are testable
	// without sleeping. Nil means time.Now.
	Now func() time.Time
}

// SharedStore is the optional installation-wide backend for the windowed and
// per-account counters under multi-node HA (#146). When set, the limiter reads
// and writes these counters here instead of in process memory so node hopping
// cannot bypass a limit; nil keeps the single-node in-memory path unchanged.
// The concurrency semaphore is never delegated here: it is always per node.
// It is satisfied by *store.Coordination.
//
// Windows are fixed one-minute buckets keyed by their truncated start, so at a
// window boundary an attacker can spend up to two windows' allowance in quick
// succession; the semaphore still bounds the actual verification work, and the
// bound is per minute rather than a true sliding minute by design (a durable
// sliding window is a write per attempt).
type SharedStore interface {
	BumpWindow(ctx context.Context, bucket, subject string, window time.Time) (int64, error)
	// AccountFailureState returns the consecutive-failure count, the last
	// failure instant, and the datastore's current time. The delay deadline is
	// derived from the first two and compared against the third, so it cannot
	// be left stale, overwritten, or misjudged by per-node clock skew.
	AccountFailureState(ctx context.Context, subject string) (failures int64, lastFailure, dbNow time.Time, ok bool, err error)
	// RecordAccountFailure atomically increments the count and stamps the
	// failure instant in one statement.
	RecordAccountFailure(ctx context.Context, subject string, now time.Time) (failures int64, err error)
	// TouchAccountFailure is RecordAccountFailure's shape and cost without its
	// effect: the count and failure instant stay as they are.
	TouchAccountFailure(ctx context.Context, subject string) error
	ClearAccount(ctx context.Context, subject string) error
}

// Shared bucket names, matching the store's admission_counters bucket column.
const (
	sharedBucketIP     = "ip"
	sharedBucketMeta   = "meta"
	sharedBucketPoll   = "poll"
	sharedBucketIssuer = "issuer"
)

// sharedTimeout bounds each coordination call so a slow datastore cannot hang
// a pre-authentication path; a timeout is a coordination failure and fails
// closed (the attempt is refused).
const sharedTimeout = 2 * time.Second

// Limiter is one instance's admission state.
type Limiter struct {
	concurrency    int
	perIP          int
	discoveryPerIP int
	pollPerIP      int
	slots          chan struct{}
	now            func() time.Time

	// shared, when non-nil, backs the windowed and per-account counters with
	// installation-wide state (HA). log is used only to make a fail-closed
	// coordination error visible; both are nil on a single node.
	shared SharedStore
	log    *slog.Logger
	// lifecycle serializes generation handoff with operations that touch
	// counters or the shared backend. Admission leases themselves remain
	// visible in slots until their release function returns the slot.
	lifecycle sync.RWMutex

	mu       sync.Mutex
	waiting  int
	polling  int
	ipHits   map[string][]time.Time
	metaHits map[string][]time.Time
	pollHits map[string][]time.Time
	// issuerRefreshes is keyed by configured issuer, not by source IP: the
	// amplification an unknown `kid` buys is aimed at the ISSUER, so one
	// fabricated-`kid` stream from a thousand addresses is one outbound flood.
	issuerRefreshes map[string][]time.Time
	// accounts is the per-account backoff state. One map, not a count map
	// beside a deadline map: two maps keyed by the same value can disagree
	// about which accounts exist, and every read, write and eviction here
	// depends on them agreeing. A single entry makes the invariant structural.
	accounts map[subjectKey]accountBackoff
	// liveSessions holds the sessions this node has proven live. It is admission
	// accounting only: every admitted request still resolves the session.
	liveSessions map[subjectKey]liveSession
}

// subjectKey is the irreversible bucket key for a presented account identifier.
// Keeping the hash as a domain type prevents account state from accepting raw
// identifiers by accident.
type subjectKey [sha256.Size]byte

// accountBackoff is one account's place on the failure curve. The key is the
// hash of the presented identifier, never the identifier itself.
type accountBackoff struct {
	// failures counts consecutive failures; a success deletes the entry.
	failures int
	// until is the instant the delay expires. The zero value means no delay
	// has been set yet, which is the state of every account still under the
	// threshold.
	until time.Time
}

// New derives the concurrency and refuses a configuration in which a single
// verification cannot fit.
//
// Boot invariant, fail fast: budget >= m + headroom. With it held the
// formula's lower bound of 1 always fits inside the budget, so a
// configuration where one verification cannot fit is a config error caught at
// startup, never a runtime surprise.
func New(cfg Config) (*Limiter, error) {
	if cfg.BudgetMiB <= 0 {
		cfg.BudgetMiB = DefaultBudgetMiB
	}
	if cfg.ArgonMemoryKiB == 0 {
		return nil, errors.New("admission: Argon2id memory must be stated — the concurrency budget is derived from it")
	}
	argonMiB := int((uint64(cfg.ArgonMemoryKiB) + 1023) / 1024)
	if cfg.BudgetMiB < argonMiB+HeadroomMiB {
		return nil, fmt.Errorf(
			"admission: budget %d MiB cannot hold one verification: Argon2id needs %d MiB plus %d MiB headroom — raise the budget or lower the KDF memory",
			cfg.BudgetMiB, argonMiB, HeadroomMiB)
	}
	concurrency := (cfg.BudgetMiB - HeadroomMiB) / argonMiB
	concurrency = max(1, min(MaxConcurrency, concurrency))

	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	perIP := cfg.PerIPPerMinute
	if perIP <= 0 {
		perIP = PerIPPerMinute
	}
	discoveryPerIP := max(MetaPerIPPerMinute, perIP)
	l := &Limiter{
		concurrency:     concurrency,
		perIP:           perIP,
		discoveryPerIP:  discoveryPerIP,
		pollPerIP:       max(PollPerIPPerMinute, perIP),
		slots:           make(chan struct{}, concurrency),
		now:             now,
		ipHits:          map[string][]time.Time{},
		metaHits:        map[string][]time.Time{},
		pollHits:        map[string][]time.Time{},
		issuerRefreshes: map[string][]time.Time{},
		accounts:        map[subjectKey]accountBackoff{},
		liveSessions:    map[subjectKey]liveSession{},
	}
	for range concurrency {
		l.slots <- struct{}{}
	}
	return l, nil
}

// Concurrency reports the derived number of simultaneous verifications.
func (l *Limiter) Concurrency() int { return l.concurrency }

// UseShared attaches an installation-wide counter backend (HA, #146). It is
// called once during boot before the limiter serves any request. After it
// returns, the windowed and per-account counters are shared
// across nodes; the concurrency semaphore stays per node.
func (l *Limiter) UseShared(s SharedStore, log *slog.Logger) {
	l.lifecycle.Lock()
	defer l.lifecycle.Unlock()
	l.shared = s
	l.log = log
}

func (l *Limiter) logger() *slog.Logger {
	if l.log == nil {
		return slog.Default()
	}
	return l.log
}

// allowShared charges one hit against a fixed one-minute window in the shared
// backend and reports how long the subject must wait, zero when it is still
// within its allowance. A refused subject waits for the next window, which
// starts empty. A coordination error fails closed (the attempt is refused),
// because a pre-authentication limiter that cannot reach its shared state must
// not admit unbounded distributed work; no window says when the backend
// returns, so that refusal advertises the fixed RetryAfter.
func (l *Limiter) allowShared(bucket, subject string, allowance int) time.Duration {
	if subject == "" {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	now := l.now().UTC()
	window := now.Truncate(time.Minute)
	count, err := l.shared.BumpWindow(ctx, bucket, subject, window)
	if err != nil {
		// A backend error may echo subject, which is derived from an untrusted
		// request header on proxy-aware discovery paths. Keep the failure visible
		// without copying attacker-controlled or credential material into logs.
		l.logger().Error("admission: shared counter unreachable, refusing", "bucket", bucket)
		return RetryAfter
	}
	if count <= int64(allowance) {
		return 0
	}
	return window.Add(time.Minute).Sub(now)
}

// Snapshot is a point-in-time read of the limiter's pressure, for the
// operational /metrics surface (#513). It carries no attacker-chosen key — only
// instance-wide counts — so exposing it leaks nothing the semaphore sizing does
// not already advertise.
type Snapshot struct {
	// ConcurrencyLimit is the derived semaphore size (total verification slots).
	ConcurrencyLimit int
	// InFlight is how many of those slots are currently held.
	InFlight int
	// QueueDepthLimit is the fixed bound on simultaneous waiters.
	QueueDepthLimit int
	// Waiting is how many callers are currently queued for a slot.
	Waiting int
	// ActiveBackoffs is how many per-account buckets carry a live delay right
	// now — the count of accounts currently past the failure threshold.
	ActiveBackoffs int
}

// Snapshot is a race-free observational read. Slot acquisition/release uses the
// channel rather than mu, so InFlight and Waiting may describe adjacent instants
// while a caller crosses that boundary; gauges are pressure signals, not an
// accounting invariant. len(l.slots) is the FREE-slot count.
func (l *Limiter) Snapshot() Snapshot {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	active := 0
	for _, state := range l.accounts {
		if state.until.After(now) {
			active++
		}
	}
	return Snapshot{
		ConcurrencyLimit: l.concurrency,
		InFlight:         l.concurrency - len(l.slots),
		QueueDepthLimit:  QueueDepth,
		Waiting:          l.waiting,
		ActiveBackoffs:   active,
	}
}

// Enter admits one pre-authentication attempt from sourceIP. The returned
// release must be called when the expensive work is done.
//
// Order matters: the per-IP check happens before the semaphore, so a single
// noisy source cannot occupy queue slots that a legitimate caller needs.
func (l *Limiter) Enter(ctx context.Context, sourceIP string) (release func(), err error) {
	return l.enter(ctx, func() time.Duration { return l.allowIP(sourceIP) }, nil)
}

// EnterPoll is Enter for the device-token poll: the same queue and semaphore,
// but the source's poll window, so a waiting CLI cannot use up the allowance
// its own sign-in and approval need. That window is larger, so no more than
// MaxConcurrentPolls polls are in the queue and slots at once.
func (l *Limiter) EnterPoll(ctx context.Context, sourceIP string) (release func(), err error) {
	// The position is taken only once the window admits the poll, so requests
	// being refused (a datastore write in HA) never hold one.
	held := false
	sourceIP = sourceKey(sourceIP)
	admitted, err := l.enter(ctx, func() time.Duration {
		if l.shared != nil {
			return l.allowShared(sharedBucketPoll, sourceIP, l.pollPerIP)
		}
		return l.allowIPIn(l.pollHits, sourceIP, l.pollPerIP)
	}, func() bool {
		held = l.startPoll()
		return held
	})
	if err != nil {
		if held {
			l.endPoll()
		}
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { admitted(); l.endPoll() }) }, nil
}

func (l *Limiter) startPoll() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.polling >= MaxConcurrentPolls {
		return false
	}
	l.polling++
	return true
}

func (l *Limiter) endPoll() {
	l.mu.Lock()
	l.polling--
	l.mu.Unlock()
}

func (l *Limiter) enter(ctx context.Context, admit func() time.Duration, position func() bool) (release func(), err error) {
	defer func() {
		if err != nil {
			audit.NoteRefusal(ctx, audit.RefusalAdmission)
		}
	}()
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	if wait := admit(); wait > 0 {
		return nil, &RateLimitedError{Cause: ErrOverloaded, Wait: wait}
	}
	if position != nil && !position() {
		return nil, ErrOverloaded
	}
	if !l.enqueue() {
		return nil, ErrOverloaded
	}
	defer l.dequeue()

	select {
	case <-l.slots:
		var once sync.Once
		return func() { once.Do(func() { l.slots <- struct{}{} }) }, nil
	case <-ctx.Done():
		return nil, ErrOverloaded
	}
}

func (l *Limiter) enqueue() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting >= QueueDepth {
		return false
	}
	l.waiting++
	return true
}

func (l *Limiter) dequeue() {
	l.mu.Lock()
	l.waiting--
	l.mu.Unlock()
}

// sourceKey is the bucket key for a source address: an IPv4 address as it is,
// IPv4-mapped IPv6 as that IPv4 address, and any other IPv6 address as its /64,
// the smallest block normally assigned to one network. Only accounting uses it;
// audit and session records keep the full address. A value that is not an
// address keys itself.
func sourceKey(source string) string {
	addr, err := netip.ParseAddr(source)
	if err != nil {
		return source
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	// Prefix drops the zone; 64 is always in range for an IPv6 address.
	prefix, _ := addr.Prefix(64)
	return prefix.String()
}

// AllowDiscovery admits one unauthenticated discovery request. It has its own
// bucket rather than sharing the verification budget: /meta performs no
// expensive work, and a cheap endpoint queued behind a semaphore sized for
// 64 MiB derivations would be throttled by a cost it does not incur.
func (l *Limiter) AllowDiscovery(ip string) bool {
	return l.AdmitDiscovery(ip) == nil
}

// AdmitDiscovery is AllowDiscovery for a caller that renders the refusal: it
// returns nil when admitted, and otherwise a RateLimitedError carrying when
// this source's discovery window reopens.
func (l *Limiter) AdmitDiscovery(ip string) error {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	ip = sourceKey(ip)
	var wait time.Duration
	if l.shared != nil {
		wait = l.allowShared(sharedBucketMeta, ip, l.discoveryPerIP)
	} else {
		wait = l.allowIPIn(l.metaHits, ip, l.discoveryPerIP)
	}
	if wait > 0 {
		return &RateLimitedError{Cause: ErrOverloaded, Wait: wait}
	}
	return nil
}

// AllowIssuerRefresh admits one OUTBOUND JWKS refresh triggered by an unknown
// `kid` (#62, machine-identities ADR § JWKS: "unknown-`kid` refresh is
// rate-limited, and that is load-bearing rather than hygiene").
//
// It rides this limiter rather than a bucket of its own inside the JWKS cache,
// because the ADR puts it under the SAME instance-wide pre-authentication
// budget as #16's human paths — and because this limiter already owns the
// bounded-tracking discipline the naive version forgets: the key is an
// operator-configured issuer rather than an attacker-chosen value, but the
// eviction ceiling costs nothing and means one more map cannot become the
// memory-exhaustion vector it exists to prevent.
//
// The allowance is per issuer per minute. Charging it per source IP would miss
// the shape of the attack: the amplification is aimed at the ISSUER, and one
// fabricated-`kid` stream from a thousand addresses is the same outbound flood.
func (l *Limiter) AllowIssuerRefresh(issuer string) bool {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	if l.shared != nil {
		return l.allowShared(sharedBucketIssuer, issuer, IssuerRefreshPerMinute) == 0
	}
	return l.allowIPIn(l.issuerRefreshes, issuer, IssuerRefreshPerMinute) == 0
}

// allowIP reports how long sourceIP must wait before the per-IP window admits
// it, zero when this attempt is admitted and charged.
func (l *Limiter) allowIP(ip string) time.Duration {
	ip = sourceKey(ip)
	if l.shared != nil {
		return l.allowShared(sharedBucketIP, ip, l.perIP)
	}
	return l.allowIPIn(l.ipHits, ip, l.perIP)
}

// allowIPIn is the sliding one-minute window. It returns zero and records the
// hit when the subject is within its allowance; otherwise it records nothing
// and returns how long until enough counted hits leave the window to admit one
// more. A refusal charges nothing, so waiting that long is sufficient absent
// new traffic from the same subject.
func (l *Limiter) allowIPIn(bucket map[string][]time.Time, ip string, allowance int) time.Duration {
	if ip == "" {
		// An unattributable source still consumes the instance-wide budget;
		// it simply has no per-IP bucket to charge. Refusing outright would
		// break loopback callers behind an untrusted-proxy configuration,
		// which is a deployment mistake to surface elsewhere, not here.
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// The clock is read under the lock so hits are appended in clock order:
	// the refusal's wait and evictStale both read the front as the oldest.
	now := l.now()
	cutoff := now.Add(-time.Minute)
	hits := bucket[ip]
	kept := hits[:0]
	for _, t := range hits {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= allowance {
		bucket[ip] = kept
		// A hit stops counting once it is a full minute old. Admitting one more
		// needs len(kept)-allowance+1 of them gone, the last of which is this one.
		return kept[len(kept)-allowance].Add(time.Minute).Sub(now)
	}
	if len(kept) == 0 && len(bucket) >= MaxTrackedSubjects {
		evictStale(bucket, cutoff)
	}
	bucket[ip] = append(kept, now)
	return 0
}

// evictStale drops buckets whose windows have entirely elapsed. They carry no
// information — a bucket with no hits inside the window is indistinguishable
// from one that never existed — so this is pure reclamation.
func evictStale(bucket map[string][]time.Time, cutoff time.Time) {
	var oldestKey string
	var oldest time.Time
	reclaimed := false
	for k, hits := range bucket {
		live := false
		for _, t := range hits {
			if t.After(cutoff) {
				live = true
				break
			}
		}
		if !live {
			delete(bucket, k)
			reclaimed = true
		} else if !reclaimed && (oldestKey == "" || hits[0].Before(oldest)) {
			oldestKey, oldest = k, hits[0]
		}
	}
	// If every tracked subject is live, forget the oldest. Losing a live
	// bucket forgives whoever it belonged to, which is the safe direction:
	// the instance-wide semaphore still bounds the work, and the alternative
	// is unbounded memory.
	// Select the fallback during the stale sweep. Once any stale bucket is
	// reclaimed there is room, so no further live-victim comparisons are needed.
	if len(bucket) >= MaxTrackedSubjects && oldestKey != "" {
		delete(bucket, oldestKey)
	}
}

// AccountInBackoff is AccountDelay for a caller that refuses the attempt
// outright: it reports whether presented is in failure backoff and, when it is,
// records the admission refusal for the request. Those refusals return before
// any dedicated event writer, so without this they leave no security signal.
func (l *Limiter) AccountInBackoff(ctx context.Context, presented string) bool {
	if l.AccountDelay(presented) <= 0 {
		return false
	}
	audit.NoteRefusal(ctx, audit.RefusalAdmission)
	return true
}

// AccountDelay reports how long this attempt must wait before verification
// begins. The bucket is keyed on a hash of the PRESENTED identifier, so an
// unknown account gets a bucket exactly like a real one and the presence or
// absence of a per-account bucket is not observable.
func (l *Limiter) AccountDelay(presented string) time.Duration {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	if l.shared != nil {
		return l.sharedAccountDelay(presented)
	}
	key := bucketKey(presented)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accountDelay(key)
}

// sharedAccountSubject is the durable, non-reversible key for an account
// bucket: the hex of the same hash the in-memory path uses, never the raw
// identifier.
func sharedAccountSubject(presented string) string {
	key := bucketKey(presented)
	return hex.EncodeToString(key[:])
}

// backoffDelay is the per-account delay curve, shared by the in-memory and
// shared paths so both compute the same deadline from a failure count.
func backoffDelay(failures int64) time.Duration {
	if failures <= FailuresBeforeBackoff {
		return 0
	}
	d := time.Duration(1<<min(failures-FailuresBeforeBackoff-1, 16)) * time.Second
	return min(d, MaxAccountBackoff)
}

// sharedAccountDelay derives the backoff deadline from the shared failure count
// and last-failure instant (never a separately stored deadline). A coordination
// error fails closed: it returns the advertised retry delay so the attempt is
// held off rather than admitted while the shared state is unreachable.
func (l *Limiter) sharedAccountDelay(presented string) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	failures, lastFailure, dbNow, ok, err := l.shared.AccountFailureState(ctx, sharedAccountSubject(presented))
	if err != nil {
		l.logger().Error("admission: shared account backoff unreachable, holding off", "err", err)
		return RetryAfter
	}
	if !ok {
		return 0
	}
	// Compare against datastore time (not this node's clock), so a fast reader
	// cannot admit early: the stamp and the comparison share one clock.
	deadline := lastFailure.Add(backoffDelay(failures))
	if d := deadline.Sub(dbNow); d > 0 {
		return d
	}
	return 0
}

// accountDelay reports the current delay for key. l.mu must be held.
func (l *Limiter) accountDelay(key subjectKey) time.Duration {
	state, ok := l.accounts[key]
	if !ok || state.until.IsZero() {
		return 0
	}
	if d := state.until.Sub(l.now()); d > 0 {
		return d
	}
	return 0
}

// RecordFailure advances the per-account curve: after 5 consecutive failures,
// delay = min(2^(failures-5), 60) s, shared across concurrent attempts on the
// account because it is stored as an absolute instant rather than a per-call
// sleep.
//
// It reports whether this failure crossed the threshold, so the caller can
// emit the audit event the ADR requires on threshold crossing.
func (l *Limiter) RecordFailure(presented string) (crossedThreshold bool) {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	if l.shared != nil {
		return l.sharedRecordFailure(presented)
	}
	key := bucketKey(presented)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recordFailure(key)
}

// sharedRecordFailure advances the shared per-account curve with the same
// threshold and delay formula as the in-memory path, storing the deadline as
// an absolute instant so concurrent attempts on other nodes see one shared
// backoff. A coordination error cannot advance the curve, so it reports no
// threshold crossing.
func (l *Limiter) sharedRecordFailure(presented string) (crossedThreshold bool) {
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	failures, err := l.shared.RecordAccountFailure(ctx, sharedAccountSubject(presented), l.now())
	if err != nil {
		l.logger().Error("admission: shared account failure record unreachable", "err", err)
		return false
	}
	return failures == FailuresBeforeBackoff+1
}

// RecordHeldFailure is for an attempt refused because its account bucket was
// already in backoff, which tested no guess. Under the shared store it makes the
// same one datastore write RecordFailure does, so the refusal costs the same
// round trip as a tested failure and its timing does not reveal the hold, but
// the write leaves the count and the failure instant alone, so unauthenticated
// refusals cannot renew the hold. In process there is no round trip to match.
// It never reports a threshold crossing.
func (l *Limiter) RecordHeldFailure(presented string) {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	if l.shared == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	if err := l.shared.TouchAccountFailure(ctx, sharedAccountSubject(presented)); err != nil {
		l.logger().Error("admission: shared account touch unreachable", "err", err)
	}
}

// recordFailure advances key's backoff state. l.mu must be held.
func (l *Limiter) recordFailure(key subjectKey) (crossedThreshold bool) {
	state, tracked := l.accounts[key]
	if !tracked && len(l.accounts) >= MaxTrackedSubjects {
		l.evictAccounts()
	}
	state.failures++
	n := state.failures
	if n <= FailuresBeforeBackoff {
		l.accounts[key] = state
		return false
	}
	delay := time.Duration(1<<min(n-FailuresBeforeBackoff-1, 16)) * time.Second
	delay = min(delay, MaxAccountBackoff)
	state.until = l.now().Add(delay)
	l.accounts[key] = state
	return n == FailuresBeforeBackoff+1
}

// RecordSuccess resets the curve.
func (l *Limiter) RecordSuccess(presented string) {
	l.lifecycle.RLock()
	defer l.lifecycle.RUnlock()
	if l.shared != nil {
		ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
		defer cancel()
		if err := l.shared.ClearAccount(ctx, sharedAccountSubject(presented)); err != nil {
			l.logger().Error("admission: shared account reset unreachable", "err", err)
		}
		return
	}
	key := bucketKey(presented)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordSuccess(key)
}

// recordSuccess resets key's backoff state. l.mu must be held.
func (l *Limiter) recordSuccess(key subjectKey) {
	delete(l.accounts, key)
}

// evictAccounts drops account buckets whose backoff has elapsed. An account
// with no live delay carries only a failure count, and forgetting it forgives
// an attacker rather than punishing a user — the safe direction when the
// alternative is a map keyed by every username anyone has ever guessed.
//
// If every tracked account still has a live backoff, the stale sweep frees
// nothing and the map would grow past its bound. So, exactly like the IP
// eviction, fall back to forgetting the account whose delay expires soonest:
// it is the one closest to being forgiven anyway, and the instance-wide
// semaphore still bounds the actual work an admitted attempt can do.
//
// Find the fallback in the stale sweep rather than scanning the full map a
// second time under mu. Once reclamation frees a slot, no fallback is needed.
// Count and deadline remain one value and leave together.
func (l *Limiter) evictAccounts() {
	now := l.now()
	var soonestKey subjectKey
	var soonest time.Time
	found, reclaimed := false, false
	for key, state := range l.accounts {
		// A zero `until` is an account still under the threshold: no live
		// delay, nothing to lose by forgetting it.
		if !state.until.After(now) {
			delete(l.accounts, key)
			reclaimed = true
		} else if !reclaimed && (!found || state.until.Before(soonest)) {
			soonestKey, soonest, found = key, state.until, true
		}
	}
	if len(l.accounts) >= MaxTrackedSubjects && found {
		delete(l.accounts, soonestKey)
	}
}

// bucketKey hashes the presented identifier. Storing it raw would put every
// attempted username in memory in plaintext for the process lifetime, which
// is a log of who is being attacked that nothing needs.
func bucketKey(presented string) subjectKey {
	return subjectKey(sha256.Sum256([]byte(presented)))
}
