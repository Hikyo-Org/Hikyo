package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/deliverytarget"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// chargeDefaultAtEntry acquires the §179 fail-closed default (rate + concurrency)
// once at the entry of a heavy operation whose work spans MANY transactions and
// therefore has no single in-tx charge point (reencrypt). It resolves and
// authorizes the caller in one lightweight read transaction purely to key the
// per-principal rate; the operation re-authorizes in each of its own
// transactions, so this is not a cross-transaction authorization cache — the
// resolved principal is used only as a budget key, and the resolve's own
// authorization refuses an ineligible caller before any slot is taken (they
// cannot burn the org's budget by guessing its id). The returned release frees
// the concurrency slot; hold it for the whole operation.
// authOp is the operation AUTHORIZED at entry — the minimal authority the
// method's own entry already requires, so this cannot refuse a caller the method
// would otherwise admit. classifyOp is the default-expensive operation whose
// budget is charged; the two differ only where a method's entry authorization is
// a lighter read than the operation it is budgeted as (Copy authorizes the
// source read OpValueList but is budgeted as OpValueCopySource).
func chargeDefaultAtEntry(ctx context.Context, db *store.DB, budget *Budget, actor Actor, authOp, classifyOp authz.Operation, scope domain.Scope, now func() time.Time) (func(), error) {
	return chargeDefaultAtEntryWeighted(ctx, db, budget, actor, authOp, classifyOp, scope, 1, now)
}

// bulkWriteWeight is the default-budget charge for a bulk value write of cells
// cells: one unit per started BudgetBulkWriteCellsPerCharge, at least one.
func bulkWriteWeight(cells int) int {
	return max(1, (cells+BudgetBulkWriteCellsPerCharge-1)/BudgetBulkWriteCellsPerCharge)
}

// chargeDefaultAtEntryWeighted applies one default-budget rate charge per unit
// of caller-controlled work while taking the operation's concurrency slot only
// once. This prevents bulk endpoints from multiplying durable writes behind a
// single request charge.
func chargeDefaultAtEntryWeighted(ctx context.Context, db *store.DB, budget *Budget, actor Actor, authOp, classifyOp authz.Operation, scope domain.Scope, weight int, now func() time.Time) (func(), error) {
	// Couple the call site to the totality map: a method may only take the
	// fail-closed default for an operation classified default-expensive. A named
	// or exempt operation reaching here is a wiring bug, caught at the call.
	if c, ok := operationBudgetClass[classifyOp]; !ok || c.class != budgetClassDefaultExpensive {
		panic("service: chargeDefaultAtEntry called for non-default-expensive operation " + string(classifyOp))
	}
	if budget == nil {
		return noopBudgetRelease, nil
	}
	var principal domain.PrincipalID
	err := tx.Read(ctx, db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, now())
		if err != nil {
			return err
		}
		if _, err := az.Authorize(ctx, caller, authOp, scope); err != nil {
			return err
		}
		principal = caller.Principal
		return nil
	})
	if err != nil {
		return nil, err
	}
	return budget.acquireWeighted(budgetDefault, budgetKeys{Principal: principal, Org: scope.Org}, weight)
}

// Budget is the ops-spec § 179 expensive-path availability layer plus the § 151
// (§ 8) schema-revision rate limit: a per-scope windowed rate counter and a
// per-scope concurrency semaphore, applied to the named expensive categories.
// Every refusal wraps admission.ErrOverloaded, so the server renders the
// uniform 429 + Retry-After the spec requires for all overflow, exactly as the
// pre-auth admission budget does.
//
// Deliberately in memory, single node, like admission.Limiter and the reveal
// gateLimiter: v1's locked deployment envelope is a single node with no HA
// (system-architecture ADR), so process-local state IS the whole instance's
// state. A durable rate/concurrency table would add a write per expensive
// request — amplifying exactly the load it bounds — to buy nothing this
// deployment shape can use. A multi-node build must replace this with shared
// state, which is why the constraint is written down here rather than
// discovered later.
//
// A nil *Budget is a working no-op, so a build that wires no budget (the
// isolation harness, focused unit tests) enforces no expensive-path bounds —
// the same nil-is-disabled discipline Advisory uses. The production wiring in
// internal/app always constructs one.
type Budget struct {
	// now is injectable so the windowed curves are testable without sleeping a
	// full window (schema-rev is 60/hour). Nil means time.Now.
	now func() time.Time

	mu sync.Mutex
	// Development enforcement is changed only by the application owner at an
	// activated generation boundary. Keep counters and outstanding releases on
	// this shared object so old captures cannot become stale or race a pointer.
	developmentDisabled bool
	// rate holds sliding-window buckets, keyed by category+dimension+value. Each
	// bucket carries the window of the rule that records into it, so eviction can
	// use the bucket's OWN window — a 1-minute machine-fetch bucket is reclaimed a
	// minute after its last hit, not held for schema-rev's hour.
	rate map[string]rateBucket
	// inflight holds live concurrency counts, keyed the same way. An entry is
	// deleted when it reaches zero so the map does not accumulate dead keys.
	inflight map[string]int
	// Machine fetches share one token bucket across every credential for a
	// service-account principal, including federated credentials.
	machineFetch map[domain.PrincipalID]machineFetchBucket
	// Recorded refusals of sessionless principals, one token bucket each.
	machineRefusals map[string]machineFetchBucket
	// Human network requests share one token bucket per authenticated session.
	humanAPI map[string]machineFetchBucket
}

// rateBucket is one subject's hit timestamps under one rule's window.
type rateBucket struct {
	hits   []time.Time
	window time.Duration
}

// NewBudget constructs an enabled budget on the real clock.
func NewBudget() *Budget {
	return NewBudgetWithClock(time.Now)
}

// NewBudgetWithClock constructs an enabled budget with an owner-supplied
// clock, so integration tests can prove rate boundaries without elapsed-time
// refill. The clock must be non-nil and safe for concurrent budget requests.
func NewBudgetWithClock(now func() time.Time) *Budget {
	if now == nil {
		panic("service: budget requires a clock")
	}
	return &Budget{now: now, rate: map[string]rateBucket{}, inflight: map[string]int{}}
}

// SetDevelopmentDisabled changes enforcement without resetting rate history or
// outstanding slots. The application owner must validate the immutable
// development context; callers cannot obtain this object through an API.
func (b *Budget) SetDevelopmentDisabled(disabled bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.developmentDisabled = disabled
}

// Enabled reports the current enforcement policy. A nil budget is disabled.
func (b *Budget) Enabled() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.developmentDisabled
}

// Ops-spec § 179 / § 20 / § 151 values, exported so the conformance registry's
// anti-drift test can pin the whole family to the spec in one place.
const (
	// § 179 search.
	BudgetSearchRatePerMin     = 30
	BudgetSearchOrgConcurrency = 4
	// § 179 / § 20 export — values export and audit export share this category:
	// 5/min per principal, 2 concurrent per org, 6 concurrent per instance.
	BudgetExportRatePerMin          = 5
	BudgetExportOrgConcurrency      = 2
	BudgetExportInstanceConcurrency = 6
	// § 179 publish.
	BudgetPublishRatePerMin     = 10
	BudgetPublishOrgConcurrency = 4
	// § 179 adapter sync/trigger.
	BudgetAdapterRatePerMin     = 10
	BudgetAdapterOrgConcurrency = 4
	// § 179 machine-fetch aggregates, on top of § 5's per-principal 30/min.
	BudgetMachineFetchOrgPerMin       = 300
	BudgetMachineFetchInstancePerMin  = 1000
	BudgetMachineFetchPrincipalPerMin = 30
	BudgetMachineFetchPrincipalBurst  = 60
	// § 179 fail-closed default for any category not named above.
	BudgetDefaultRatePerMin     = 60
	BudgetDefaultOrgConcurrency = 8
	// § 179 bulk value writes (import, copy) charge the default rate one unit
	// per started block of this many written cells.
	BudgetBulkWriteCellsPerCharge = 1000
	// § 151 (§ 8) schema-revision rate limit, per project.
	BudgetSchemaRevisionPerHour = 60
	// Transit data plane (transit ADR D9, #156): rate-only, per principal and
	// per org. Under multi-node HA the transit service charges the shared
	// admission counters instead, so node hopping cannot multiply it.
	BudgetTransitRatePerMin    = 600
	BudgetTransitOrgRatePerMin = 6000
	// § 10 signup (ops-spec banner 2026-09-03, #579 d7): rate-only and
	// instance-wide, shared by the `none` and `fresh-org` landings.
	BudgetSignupPerHour = 20
	// Operator mail tests share this per-principal hourly bucket across both routes.
	BudgetMailTestPerHour = 5
	// Email invitations of existing accounts (#1207, docs/spec/email-invitations.md
	// section 7): sends per organisation per hour, and live pending rows.
	BudgetEmailInvitationPerHour = 30
	EmailInvitationPendingCap    = 200

	// budgetMaxTrackedSubjects bounds how many rate buckets are remembered.
	// Rate keys carry attacker-influenced values (a principal id, an org id), so
	// without a bound the limiter becomes the memory-exhaustion vector it exists
	// to prevent. It mirrors admission.MaxTrackedSubjects.
	budgetMaxTrackedSubjects = 4096
)

// budgetDimension is the scope a bound is keyed on. The § 179 family is not
// uniformly per-principal: schema-rev is per project, machine-fetch aggregates
// are per org and per instance — so the key dimension is per rule, not fixed.
type budgetDimension uint8

const (
	dimPrincipal budgetDimension = iota
	dimProject
	dimOrg
	dimInstance
)

type budgetRateRule struct {
	dim    budgetDimension
	limit  int
	window time.Duration
}

type budgetConcRule struct {
	dim   budgetDimension
	limit int
}

// budgetCategory names one expensive path and the rate/concurrency rules that
// govern it. A category with no concurrency rules is rate-only (its release is
// a no-op).
type budgetCategory struct {
	name  string
	rates []budgetRateRule
	concs []budgetConcRule
}

// The named categories. A concurrency slot is taken only after the caller is
// authorized: the scope argument is what the caller asked for, not what it may
// act on. An operation with a preflight takes it between that and its
// transaction. One without takes it inside, with holdOnce because the tx closure
// is retried up to four times. It is then held for the whole operation. The
// per-principal RATE dims need the resolved principal: most operations charge
// them inside their
// transaction with chargeOnce, idempotent across the retry loop, and audit
// export charges with the principal its preflight resolved. Concurrency and the
// per-principal rate are two calls on the same shared budget, keyed on the same
// category name so they share buckets.
var (
	// budgetExport states the whole tenant export bound in one category: 5/min
	// per principal, 2 concurrent per org, 6 per instance. Operations charge it
	// in two halves, budgetValuesExport and budgetExportRate.
	budgetExport = budgetCategory{
		name:  "export",
		rates: []budgetRateRule{{dimPrincipal, BudgetExportRatePerMin, time.Minute}},
		concs: []budgetConcRule{{dimOrg, BudgetExportOrgConcurrency}, {dimInstance, BudgetExportInstanceConcurrency}},
	}
	// budgetExportInstance is the instance-trail export: it carries no org, so it
	// is bounded only by 6/instance. Sharing budgetExport would collapse every
	// instance export into one "" org bucket of 2.
	budgetExportInstance = budgetCategory{
		name:  "export",
		rates: []budgetRateRule{{dimPrincipal, BudgetExportRatePerMin, time.Minute}},
		concs: []budgetConcRule{{dimInstance, BudgetExportInstanceConcurrency}},
	}
	// budgetExportInstanceConcurrency is the instance-wide slot for actor-based
	// instance audit exports, taken after authorization. The principal rate is
	// charged through budgetExportRate.
	budgetExportInstanceConcurrency = budgetCategory{
		name:  "export",
		concs: []budgetConcRule{{dimInstance, BudgetExportInstanceConcurrency}},
	}
	// budgetValuesExport is the slot half (org + instance) of the export budget,
	// used by values export, revision diff and tenant audit export.
	budgetValuesExport = budgetCategory{
		name:  "export",
		concs: []budgetConcRule{{dimOrg, BudgetExportOrgConcurrency}, {dimInstance, BudgetExportInstanceConcurrency}},
	}
	// budgetExportRate is the per-principal rate half of the export budget, used
	// by values export, revision diff and both audit exports.
	budgetExportRate = budgetCategory{
		name:  "export",
		rates: []budgetRateRule{{dimPrincipal, BudgetExportRatePerMin, time.Minute}},
	}
	budgetPublish = budgetCategory{
		name:  "publish",
		concs: []budgetConcRule{{dimOrg, BudgetPublishOrgConcurrency}},
	}
	// budgetPublishRate is publish's in-tx per-principal rate (10/min).
	budgetPublishRate = budgetCategory{
		name:  "publish",
		rates: []budgetRateRule{{dimPrincipal, BudgetPublishRatePerMin, time.Minute}},
	}
	budgetAdapter = budgetCategory{
		name:  "adapter-sync",
		concs: []budgetConcRule{{dimOrg, BudgetAdapterOrgConcurrency}},
	}
	// budgetAdapterRate is adapter sync/trigger's in-tx per-principal rate (10/min).
	budgetAdapterRate = budgetCategory{
		name:  "adapter-sync",
		rates: []budgetRateRule{{dimPrincipal, BudgetAdapterRatePerMin, time.Minute}},
	}
	budgetMachineFetch = budgetCategory{
		name: "machine-fetch",
		rates: []budgetRateRule{
			{dimOrg, BudgetMachineFetchOrgPerMin, time.Minute},
			{dimInstance, BudgetMachineFetchInstancePerMin, time.Minute},
		},
	}
	// budgetDeliveryTarget is the delivery-target report bucket
	// (k8s-condition-reporting ADR D8): separate from machine-fetch so a report
	// storm cannot starve fetches. Both keys resolve only after authorization,
	// so it is charged in-tx via chargeOnce.
	budgetDeliveryTarget = budgetCategory{
		name: "delivery-target",
		rates: []budgetRateRule{
			{dimPrincipal, deliverytarget.PrincipalBudget, time.Minute},
			{dimOrg, deliverytarget.OrgBudget, time.Minute},
		},
	}
	// budgetTransit is the transit data-plane bucket (#156). Both keys resolve
	// only after authorization, so useKey authorizes in a read transaction and
	// charges between it and the write.
	budgetTransit = budgetCategory{
		name: "transit",
		rates: []budgetRateRule{
			{dimPrincipal, BudgetTransitRatePerMin, time.Minute},
			{dimOrg, BudgetTransitOrgRatePerMin, time.Minute},
		},
	}
	budgetSchemaRevision = budgetCategory{
		name:  "schema-revision",
		rates: []budgetRateRule{{dimProject, BudgetSchemaRevisionPerHour, time.Hour}},
	}
	// budgetSignup is the sign-up budget (#579 d7 as amended by #584, #585,
	// #604 and the spec's admission gate): one instance-wide bucket, rate
	// only, charged once at the first leg that would create state (the local
	// sign-up request, #608; an unknown identity on a sign-up callback, #607),
	// after the admission gate and before any write. Overflow is the uniform
	// 429. It is not an authz operation's budget, so the totality map has no
	// row for it: the pre-auth legs that charge it are not registry operations.
	budgetSignup = budgetCategory{
		name:  "signup",
		rates: []budgetRateRule{{dimInstance, BudgetSignupPerHour, time.Hour}},
	}
	// budgetEmailInvitation bounds the email invitation send: one org-keyed
	// hourly bucket, charged after authorization and the mailer predicate and
	// before any write, whatever the address.
	budgetEmailInvitation = budgetCategory{
		name:  "email-invitation",
		rates: []budgetRateRule{{dimOrg, BudgetEmailInvitationPerHour, time.Hour}},
	}
	// budgetDefault is the §179 fail-closed default: 60/min per principal, 8
	// concurrent per org, applied to expensive operations that have no named
	// category above. There is no once-per-operation post-authorization
	// chokepoint (Authorize runs per-env/per-page), so it is charged at the
	// owning service method — concurrency at entry (budgetDefaultConc, keyed on
	// the org in scope) and the per-principal rate in-tx (budgetDefaultRate, once
	// the principal is resolved), the same split publish uses. Which operations
	// take it, which take a named category, and which are exempt is the totality
	// map in budget_classification.go; the conformance totality test fails the
	// build if any registered operation is left unclassified. THAT test is "no
	// path is unbudgeted by omission": a new operation cannot be added without a
	// deliberate budget decision.
	budgetDefaultConc = budgetCategory{
		name:  "default",
		concs: []budgetConcRule{{dimOrg, BudgetDefaultOrgConcurrency}},
	}
	budgetDefaultRate = budgetCategory{
		name:  "default",
		rates: []budgetRateRule{{dimPrincipal, BudgetDefaultRatePerMin, time.Minute}},
	}
	// budgetDefault is the combined rate+concurrency default, for a heavy
	// operation whose work spans multiple transactions and has no single in-tx
	// charge point (reencrypt): it is acquired once at entry after a lightweight
	// resolve. It shares the "default" buckets with the split halves above.
	budgetDefault = budgetCategory{
		name:  "default",
		rates: []budgetRateRule{{dimPrincipal, BudgetDefaultRatePerMin, time.Minute}},
		concs: []budgetConcRule{{dimOrg, BudgetDefaultOrgConcurrency}},
	}
)

// budgetKeys carries every scope value a category might key on. A caller
// supplies the ones its category needs; unused fields stay zero.
type budgetKeys struct {
	Principal domain.PrincipalID
	Project   domain.ProjectID
	Org       domain.OrgID
}

func (k budgetKeys) value(dim budgetDimension) string {
	switch dim {
	case dimPrincipal:
		return string(k.Principal)
	case dimProject:
		return string(k.Project)
	case dimOrg:
		return string(k.Org)
	case dimInstance:
		return "" // one bucket for the whole instance.
	default:
		// A dimension added without a case here must fail loudly, not silently
		// collapse into the instance bucket and share a bound it was never meant to.
		panic(fmt.Sprintf("service: unknown budget dimension %d", dim))
	}
}

// budgetMapKey is length-prefixed on the value, not concatenated: two subjects
// whose (dimension, value) pairs would otherwise run together must not collide.
func budgetMapKey(cat string, dim budgetDimension, value string) string {
	return cat + "\x00" + strconv.Itoa(int(dim)) + "\x00" + strconv.Itoa(len(value)) + ":" + value
}

func noopBudgetRelease() {}

// chargeSignup charges one sign-up against the instance-wide `signup` budget.
// Rate-only, so there is nothing to release. The charge sites are the
// sign-up legs of #607 and #608.
//
// It returns the charge's refund. A committed charge is never refunded, but
// the federated sign-up charges inside a retried transaction, and a charge
// made by an attempt that rolled back must not stay counted, or the budget
// would record sign-ups that never happened. An exhausted budget returns
// admission.ErrOverloaded; a nil budget returns an error rather than charging.
func (b *Budget) chargeSignup() (refund func(), err error) {
	if b == nil {
		return func() {}, errors.New("service: no signup budget is wired; sign-up refuses rather than run unbudgeted")
	}
	at := b.clock()
	if _, err := b.acquireAt(budgetSignup, budgetKeys{}, at); err != nil {
		return nil, err
	}
	key := budgetMapKey(budgetSignup.name, dimInstance, "")
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			bucket := b.rate[key]
			for i, t := range bucket.hits {
				if t.Equal(at) {
					bucket.hits = append(append([]time.Time{}, bucket.hits[:i]...), bucket.hits[i+1:]...)
					b.rate[key] = bucket
					return
				}
			}
		})
	}, nil
}

// acquire charges the category's rate rules and takes its concurrency slots
// atomically: it records nothing unless every rule passes, so a refusal on one
// bound never half-charges another. It returns a release that frees the
// concurrency slots (a no-op for a rate-only category), safe to call more than
// once. Every refusal wraps admission.ErrOverloaded.
func (b *Budget) acquire(cat budgetCategory, keys budgetKeys) (func(), error) {
	return b.acquireWeighted(cat, keys, 1)
}

func (b *Budget) acquireWeighted(cat budgetCategory, keys budgetKeys, weight int) (func(), error) {
	if b == nil {
		return noopBudgetRelease, nil
	}
	return b.acquireAtWeighted(cat, keys, b.clock(), weight)
}

func (b *Budget) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// acquireAt is acquire at a stated instant, so a caller can later identify
// the one rate hit it recorded (chargeSignup's refund).
func (b *Budget) acquireAt(cat budgetCategory, keys budgetKeys, at time.Time) (func(), error) {
	return b.acquireAtWeighted(cat, keys, at, 1)
}

func (b *Budget) acquireAtWeighted(cat budgetCategory, keys budgetKeys, at time.Time, weight int) (func(), error) {
	if weight < 1 {
		return noopBudgetRelease, errors.New("service: budget weight must be positive")
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.developmentDisabled {
		return noopBudgetRelease, nil
	}

	// 1. Slide every rate window and confirm it has room — WITHOUT recording.
	// kept is built in FRESH storage, never bucket.hits[:0]: an in-place
	// compaction would mutate the map-owned backing array before every check has
	// passed, so a later concurrency/tracking refusal would leave the stored
	// bucket corrupted. Nothing here writes to b.rate; step 4 publishes.
	type slid struct {
		key    string
		kept   []time.Time
		window time.Duration
	}
	pending := make([]slid, 0, len(cat.rates))
	for _, r := range cat.rates {
		key := budgetMapKey(cat.name, r.dim, keys.value(r.dim))
		cutoff := at.Add(-r.window)
		kept := make([]time.Time, 0, len(b.rate[key].hits)+weight)
		for _, t := range b.rate[key].hits {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		if len(kept)+weight > r.limit {
			// The instant is read before b.mu, so concurrent charges may land out
			// of order. kept is this call's own storage and a refusal publishes
			// nothing, so sort it here: the hit whose departure admits the next
			// request is then len(kept)-limit from the oldest.
			slices.SortFunc(kept, time.Time.Compare)
			wait := admission.RetryAfter
			excess := len(kept) + weight - r.limit
			if excess <= len(kept) {
				wait = kept[excess-1].Add(r.window).Sub(at)
			}
			return noopBudgetRelease, &admission.RateLimitedError{
				Cause: fmt.Errorf("%w: service: %s rate budget exhausted", admission.ErrOverloaded, cat.name),
				Wait:  wait,
			}
		}
		pending = append(pending, slid{key: key, kept: kept, window: r.window})
	}

	// 2. Confirm every concurrency bound has a free slot — WITHOUT taking one.
	for _, c := range cat.concs {
		key := budgetMapKey(cat.name, c.dim, keys.value(c.dim))
		if b.inflight[key] >= c.limit {
			// No window says when a slot frees, so this refusal advertises the
			// fixed admission.RetryAfter.
			return noopBudgetRelease, fmt.Errorf("%w: service: %s concurrency budget exhausted", admission.ErrOverloaded, cat.name)
		}
	}

	// 3. Tracking-bound check BEFORE any mutation, so a saturation refusal never
	// leaves a partial charge (one rate rule recorded, a later one refused). If
	// the brand-new rate buckets this acquire would add overflow the bound, evict
	// stale buckets once, then RECOUNT which pending keys are still absent — an
	// eviction can drop a bucket a pending key names, making it newly absent — and
	// refuse if they no longer fit. Refusing a new subject rather than growing
	// unbounded is the safe direction under the threat model, exactly as the
	// reveal gateLimiter decides it (admission evicts the oldest live entry
	// instead — a deliberate divergence, since this map is shared across
	// categories with a one-hour widest window).
	countNew := func() int {
		n := 0
		for _, p := range pending {
			if _, ok := b.rate[p.key]; !ok {
				n++
			}
		}
		return n
	}
	if newKeys := countNew(); newKeys > 0 && len(b.rate)+newKeys > budgetMaxTrackedSubjects {
		b.evictStaleRate(at)
		if newKeys := countNew(); len(b.rate)+newKeys > budgetMaxTrackedSubjects {
			return noopBudgetRelease, fmt.Errorf("%w: service: %s budget tracking saturated", admission.ErrOverloaded, cat.name)
		}
	}

	// 4. Every rule passed: record the rate hits and take the concurrency slots.
	for _, p := range pending {
		for range weight {
			p.kept = append(p.kept, at)
		}
		b.rate[p.key] = rateBucket{hits: p.kept, window: p.window}
	}
	taken := make([]string, 0, len(cat.concs))
	for _, c := range cat.concs {
		key := budgetMapKey(cat.name, c.dim, keys.value(c.dim))
		b.inflight[key]++
		taken = append(taken, key)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			for _, key := range taken {
				if b.inflight[key] <= 1 {
					delete(b.inflight, key)
					continue
				}
				b.inflight[key]--
			}
		})
	}, nil
}

// chargeOnce records a rate-only budget category once per operation, from INSIDE
// a tx.Write/tx.Read closure where the per-principal key first becomes known.
// The retry loop replays the closure up to four times; *charged, owned by the
// caller outside the closure, makes the charge idempotent: the first successful
// attempt records the hit and flips the flag, later attempts skip it. A refusal
// wraps admission.ErrOverloaded, which is not a retryable transaction error, so
// the enclosing tx rolls back and the method surfaces the uniform 429. cat must
// be rate-only; any concurrency slot it took could not be released from here.
func (b *Budget) chargeOnce(charged *bool, cat budgetCategory, keys budgetKeys) error {
	if *charged {
		return nil
	}
	if _, err := b.acquire(cat, keys); err != nil {
		return err
	}
	*charged = true
	return nil
}

// holdOnce takes a concurrency slot from inside a tx closure, after that
// closure authorized the caller. release is declared and deferred by the caller
// outside the closure, so a retried attempt keeps the slot it already has. Like
// acquire it never waits: a full budget refuses at once.
func (b *Budget) holdOnce(release *func(), cat budgetCategory, keys budgetKeys) error {
	if *release != nil {
		return nil
	}
	held, err := b.acquire(cat, keys)
	if err != nil {
		return err
	}
	*release = held
	return nil
}

// bumpSchemaRevision charges the § 151 schema-revision rate and then advances the
// project's revision, as one inseparable step. Every schema-mutating service
// method calls it from INSIDE its tx.Write closure, past its own no-op early
// return, so an unchanged request still consumes no budget. The charge runs
// first: a rate refusal wraps admission.ErrOverloaded, rolls the transaction
// back, and never reaches the bump — so a bump can never bypass the 60/h
// per-project bound. charged, owned by the caller outside the closure, keeps the
// charge idempotent across the retry loop (see chargeOnce). Direct
// r.Catalogue().BumpSchemaRevision calls are banned outside this helper by
// the lint serviceseams analyzer, so a future call site cannot forget
// the paired charge.
func bumpSchemaRevision(ctx context.Context, r store.Repos, p authz.Proof, b *Budget, charged *bool, project domain.ProjectID) error {
	if err := b.chargeOnce(charged, budgetSchemaRevision, budgetKeys{Project: project}); err != nil {
		return err
	}
	return r.Catalogue().BumpSchemaRevision(ctx, p)
}

// evictStaleRate drops rate buckets whose windows have entirely elapsed, using
// each bucket's OWN window rather than the widest one in play. A 1-minute
// machine-fetch bucket is reclaimed a minute after its last hit, so a burst of
// one-off subjects cannot hold the tracking set full long after their short
// windows expired. A bucket with no live hit carries no information — it is
// indistinguishable from one that never existed — so this is pure reclamation.
func (b *Budget) evictStaleRate(at time.Time) {
	for key, bucket := range b.rate {
		// Hits are appended in clock order, so the last is the newest. If even it
		// is outside the bucket's window, no live hit remains.
		if len(bucket.hits) == 0 || !bucket.hits[len(bucket.hits)-1].After(at.Add(-bucket.window)) {
			delete(b.rate, key)
		}
	}
}
