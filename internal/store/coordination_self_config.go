package store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// SelfConfigGeneration is nonsecret runtime admission metadata. Consumers can
// fence stale bundles without minting a runtime payload proof on an HTTP stack.
type SelfConfigGeneration struct {
	TopologyStamp                           string
	OwnerInstanceID, Incarnation            string
	Generation                              int64
	Topology                                *domain.SingletonTopologyChange
	TopologyRestoring                       bool
	Suspended, Managed, DeploymentRestoring bool
}

func (c *Coordination) CurrentSelfConfigGeneration(ctx context.Context) (SelfConfigGeneration, error) {
	var out SelfConfigGeneration
	err := c.transaction(ctx, true, func(q *coordinationTx) error {
		var err error
		out, err = q.selfConfigGeneration(ctx)
		return err
	})
	return out, err
}

// selfConfigGeneration is one statement, because every API request that checks
// the generation pays for its round trips.
func (c *coordinationTx) selfConfigGeneration(ctx context.Context) (SelfConfigGeneration, error) {
	var out SelfConfigGeneration
	var topology, latestCommand, latestResponse string
	var latestIsCurrent bool
	var err error
	if c.db.engine == EnginePostgres {
		var row pggen.CoordinationSelfConfigGenerationRow
		row, err = pggen.New(c.db.pool).CoordinationSelfConfigGeneration(ctx)
		out.OwnerInstanceID, out.Generation, out.Incarnation, out.Suspended, out.DeploymentRestoring = row.OwnerInstanceID, row.Generation, row.Incarnation, row.Suspended, row.DeploymentRestoring
		topology, latestCommand, latestResponse, latestIsCurrent = row.TopologyCommand, row.LatestCommand, row.LatestResponse, row.LatestIsCurrent
	} else {
		var row sqlitegen.CoordinationSelfConfigGenerationRow
		row, err = sqlitegen.New(c.db.sqRead).CoordinationSelfConfigGeneration(ctx)
		out.OwnerInstanceID, out.Generation, out.Incarnation, out.Suspended, out.DeploymentRestoring = row.OwnerInstanceID, row.Generation, row.Incarnation, row.Suspended != 0, row.DeploymentRestoring
		topology, latestCommand, latestResponse, latestIsCurrent = row.TopologyCommand, row.LatestCommand, row.LatestResponse, row.LatestIsCurrent
	}
	if isNoRows(err) {
		return SelfConfigGeneration{}, nil
	}
	if err != nil {
		return SelfConfigGeneration{}, err
	}
	if topology != "" {
		assignment, err := newTopologyAssignment(topology, latestCommand, latestResponse, latestIsCurrent)
		if err != nil {
			return SelfConfigGeneration{}, err
		}
		out.Topology = assignment.Change
		out.TopologyStamp = assignment.Stamp
		out.TopologyRestoring = assignment.Action == "restore" && assignment.Change.Before != assignment.Change.After
		out.DeploymentRestoring = out.DeploymentRestoring || assignment.Restoring
	}
	out.Managed = true
	return out, nil
}

// GenerationFence carries one request's runtime-generation check into the first
// tx.Read or tx.Write the request opens, so the check needs no transaction of
// its own. Once settled, later transactions of the request do not repeat it.
type GenerationFence struct {
	check   func(SelfConfigGeneration, error) error
	mu      sync.Mutex
	settled bool
	refusal error
}

// NewGenerationFence returns a fence that admits the request if check returns
// nil. Check receives the committed generation or the failure to read it, which
// its error must wrap so that a retryable failure is still retried.
func NewGenerationFence(check func(SelfConfigGeneration, error) error) *GenerationFence {
	return &GenerationFence{check: check}
}

type generationFenceKey struct{}

// Bind returns a context whose first transaction settles the fence.
func (f *GenerationFence) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, generationFenceKey{}, f)
}

// Settled reports whether a transaction ran the check, and its refusal.
func (f *GenerationFence) Settled() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settled, f.refusal
}

// settle records the verdict on a generation that was read. A failed read is
// refused but leaves the fence unsettled, so a retry reads again.
func (f *GenerationFence) settle(generation SelfConfigGeneration, err error) error {
	refusal := f.check(generation, err)
	if err != nil {
		return refusal
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.settled || refusal != nil {
		f.settled, f.refusal = true, refusal
	}
	return f.refusal
}

// SettleGeneration settles the fence bound to ctx in a transaction of its own,
// for work that has an effect before its first tx.Read or tx.Write.
func (d *DB) SettleGeneration(ctx context.Context) error {
	fence, bound := ctx.Value(generationFenceKey{}).(*GenerationFence)
	if !bound {
		return nil
	}
	return fence.settle(d.Coordination().CurrentSelfConfigGeneration(ctx))
}

// GuardPGGeneration settles the fence bound to ctx inside an admitted
// transaction, before any domain SQL.
func GuardPGGeneration(ctx context.Context, transaction *PostgresTransaction) error {
	return guardGeneration(ctx, &coordinationQueries{engine: EnginePostgres, pool: transaction})
}

// GuardSQLiteGeneration is the SQLite counterpart.
func GuardSQLiteGeneration(ctx context.Context, transaction *SQLiteTransaction) error {
	return guardGeneration(ctx, &coordinationQueries{engine: EngineSQLite, sqRead: transaction})
}

func guardGeneration(ctx context.Context, queries *coordinationQueries) error {
	fence, bound := ctx.Value(generationFenceKey{}).(*GenerationFence)
	if !bound {
		return nil
	}
	if settled, refusal := fence.Settled(); settled {
		return refusal
	}
	return fence.settle((&coordinationTx{db: queries}).selfConfigGeneration(ctx))
}

func (c *Coordination) SelfConfigSeedAttest(ctx context.Context, nodeID string, schemaVersion int64, fingerprint string, now time.Time) error {
	if nodeID == "" || schemaVersion < 1 || fingerprint == "" {
		return errors.New("store: invalid self-configuration seed attestation")
	}
	return c.transaction(ctx, false, func(q *coordinationTx) error {
		var err error
		if q.db.engine == EnginePostgres {
			err = pggen.New(q.db.pool).CoordinationSelfConfigSeedAttest(ctx, pggen.CoordinationSelfConfigSeedAttestParams{NodeID: nodeID, SchemaVersion: schemaVersion, Fingerprint: fingerprint, HeartbeatAt: pgtype.Timestamptz{Time: now, Valid: true}})
		} else {
			err = sqlitegen.New(q.db.sqWrite).CoordinationSelfConfigSeedAttest(ctx, sqlitegen.CoordinationSelfConfigSeedAttestParams{NodeID: nodeID, SchemaVersion: schemaVersion, Fingerprint: fingerprint, HeartbeatAt: fixedStamp(now)})
		}
		return err
	})
}

// TLSInstallDefault is the persisted TLS install default (#1127). Only fresh
// initialization sets "strict"; a migrated database keeps "compat".
func (c *Coordination) TLSInstallDefault(ctx context.Context) (string, error) {
	var out string
	err := c.transaction(ctx, true, func(q *coordinationTx) error {
		var err error
		if q.db.engine == EnginePostgres {
			out, err = pggen.New(q.db.pool).CoordinationTransportPolicy(ctx)
		} else {
			out, err = sqlitegen.New(q.db.sqRead).CoordinationTransportPolicy(ctx)
		}
		return err
	})
	return out, err
}

var ErrSelfConfigSeedDisagreement = errors.New("store: admitted replicas have missing, stale or different self-configuration seeds")

// currentTopology selects the last committed correspondence and latest
// installed template independently. Ordinary applies retain both; a source
// rollout changes the template without discarding membership history.
type topologyAssignment struct {
	Change        *domain.SingletonTopologyChange
	Action, Stamp string
	Restoring     bool
}

func (c *coordinationTx) currentTopology(ctx context.Context) (*topologyAssignment, error) {
	var raw string
	var err error
	if c.db.engine == EnginePostgres {
		raw, err = pggen.New(c.db.pool).CoordinationCurrentTopology(ctx)
	} else {
		raw, err = sqlitegen.New(c.db.sqRead).CoordinationCurrentTopology(ctx)
	}
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var latestCommand, latestResponse string
	var currentGeneration bool
	if c.db.engine == EnginePostgres {
		var row pggen.CoordinationLatestRolloutRow
		row, err = pggen.New(c.db.pool).CoordinationLatestRollout(ctx)
		latestCommand, latestResponse, currentGeneration = row.CommandJson, row.ResponseJson, row.CurrentGeneration
	} else {
		var row sqlitegen.CoordinationLatestRolloutRow
		row, err = sqlitegen.New(c.db.sqRead).CoordinationLatestRollout(ctx)
		latestCommand, latestResponse, currentGeneration = row.CommandJson, row.ResponseJson, row.CurrentGeneration
	}
	if err != nil {
		return nil, err
	}
	return newTopologyAssignment(raw, latestCommand, latestResponse, currentGeneration)
}

func newTopologyAssignment(raw, latestCommand, latestResponse string, currentGeneration bool) (*topologyAssignment, error) {
	change, action, err := rolloutTopology(raw)
	if err != nil || change == nil {
		return nil, domain.ErrConflict
	}
	var command struct {
		Command struct {
			Action                string `json:"action"`
			PreviousTemplateStamp string `json:"previous_template_stamp"`
		} `json:"command"`
	}
	var response struct {
		TemplateStamp string `json:"template_stamp"`
	}
	if json.Unmarshal([]byte(latestCommand), &command) != nil || json.Unmarshal([]byte(latestResponse), &response) != nil {
		return nil, domain.ErrConflict
	}
	stamp := response.TemplateStamp
	if command.Command.Action == "restore" {
		stamp = command.Command.PreviousTemplateStamp
	}
	return &topologyAssignment{Change: change, Action: action, Stamp: stamp, Restoring: (action == "restore" && change.Before != change.After) || (currentGeneration && command.Command.Action == "restore")}, nil
}

// topologyLeaseAllowed shares the membership lock with final Apply. It cannot
// grant an obsolete process a heartbeat or HA lease after the cutover.
func (c *coordinationTx) topologyLeaseAllowed(ctx context.Context, nodeID string) error {
	if c.db.engine == EnginePostgres {
		if err := pggen.New(c.db.pool).CoordinationLockTopology(ctx); err != nil {
			return err
		}
	}
	assignment, err := c.currentTopology(ctx)
	if err != nil {
		return err
	}
	if assignment != nil && (assignment.Restoring || !assignment.Change.After.HA || assignment.Change.After.NodeID != nodeID || c.db.runtimeNodeID != nodeID || c.db.runtimeTemplateStamp != assignment.Stamp) {
		return domain.ErrConflict
	}
	return nil
}
