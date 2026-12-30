package store

import (
	"context"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
)

// GCEligibleSnapshot is one payload candidate with the effective bounded
// policy that made it eligible. It contains lineage identifiers, never value
// material.
type GCEligibleSnapshot struct {
	ID            string
	OrgID         string
	ProjectID     string
	EnvironmentID string
	Revision      int64
	// Eligible rows always carry a bounded policy, so Unlimited is false.
	Policy RetentionPolicy
}

// RetentionConsequence is transaction-time truth about a released pin's
// snapshot. A later sweep may move collection_eligible to already_collected.
type RetentionConsequence string

const (
	RetentionRetained           RetentionConsequence = "retained"
	RetentionCollectionEligible RetentionConsequence = "collection_eligible"
	RetentionAlreadyCollected   RetentionConsequence = "already_collected"
)

// RetentionReader exposes persisted scheduler health.
type RetentionReader interface {
	LastPruneSuccess(ctx context.Context, p authz.Proof) (time.Time, bool, error)
	Diagnostics(ctx context.Context, p authz.Proof, now time.Time) (OpsMetadata, error)
}

// RetentionRepo owns scheduler GC plus the snapshot lock that makes the
// pin-release decision transaction-time truth.
type RetentionRepo interface {
	RetentionReader
	AuditPolicy(ctx context.Context, p authz.Proof) (AuditRetentionPolicy, error)
	SetAuditPolicy(ctx context.Context, p authz.Proof, policy AuditRetentionPolicy) error
	ExpiredAuditUnits(ctx context.Context, p authz.Proof, trail string, accessCutoff, securityCutoff time.Time, after AuditUnitCursor) ([]AuditUnit, AuditUnitCursor, error)
	PruneAuditUnit(ctx context.Context, p authz.Proof, unit AuditUnit, accessCutoff, securityCutoff time.Time) ([]AuditPrunedRow, error)
	LockSnapshot(ctx context.Context, p authz.Proof, snapshotID string) error
	Eligible(ctx context.Context, p authz.Proof, now time.Time, limit int) ([]GCEligibleSnapshot, error)
	MarkCollected(ctx context.Context, p authz.Proof, snapshotID, policy string, now time.Time) (bool, error)
	DeleteCollectedEntries(ctx context.Context, p authz.Proof, snapshotID string) (int64, error)
	SetLastPruneSuccess(ctx context.Context, p authz.Proof, at time.Time) error
	RecordEscrow(ctx context.Context, p authz.Proof, record EscrowRecord) error
	RecordReencryptSuccess(ctx context.Context, p authz.Proof, at time.Time) error
}

// OpsMetadata contains aggregate public operational state, never key material
// or tenant identifiers. Instance/incarnation are internal attestation bindings.
type OpsMetadata struct {
	EscrowVerifiedAt                                         time.Time
	EscrowInstanceID, EscrowIncarnation                      string
	EscrowRootEpoch, RootEpoch, RootWrappers, RetiringScopes int64
	PinsExpired, PinsDay, PinsWeek, PinsMonth                int64
	LastReencryptSuccess                                     time.Time
	PairingV1Live                                            int64
	// The viewing side: remote entries by recorded connection kind.
	RemotesPairingV1, RemotesKindUnknown int64
}

type EscrowRecord struct {
	At                      time.Time
	InstanceID, Incarnation string
	RootEpoch               int64
}
