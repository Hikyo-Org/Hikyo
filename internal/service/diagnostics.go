package service

import (
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/configrollout"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/pairing"
	"github.com/Hikyo-Org/hikyo/internal/storagehealth"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

type DiagnosticFinding struct{ Code, Severity, Message string }

// Diagnostics contains only boot-validated policy and an authoritative datastore
// filesystem reader. A nil reader or policy reports unknown, never defaults.
type Diagnostics struct {
	Passwords *crypto.PasswordParams
	Volume    func() (storagehealth.Capacity, error)
	// CompatRolloutAuthority is set when the installed rollout enrollment is the
	// Ed25519-only compatibility authority.
	CompatRolloutAuthority bool
	// Protocol1Webhooks is set when this existing install still configures
	// encrypted webhook protocol 1 targets (DEC-25).
	Protocol1Webhooks *Protocol1Webhooks
	// ListenerTLS is empty on a plaintext listener, which has no profile to judge.
	ListenerTLS tlspolicy.Profile
	// RefusePublicAdmin reports that instance authority is limited to local
	// host access.
	RefusePublicAdmin bool
	// LoopbackIsHost reports that direct loopback TCP counts as host access.
	LoopbackIsHost bool
}

// Protocol1Webhooks counts the deprecated targets and the instant from which
// they are reported as degraded (DEC-05 amended).
type Protocol1Webhooks struct {
	Targets       int
	DegradedAfter time.Time
}

type DiagnosticHealth struct {
	Findings      []DiagnosticFinding
	Volume        storagehealth.Health
	EscrowCurrent bool
	Metadata      store.OpsMetadata
}

func (s *Retention) diagnosticHealth(meta store.OpsMetadata, censusAt time.Time, stepUp authz.InstanceStepUp, instance, incarnation string) DiagnosticHealth {
	h := DiagnosticHealth{Metadata: meta}
	add := func(code, severity, message string) {
		h.Findings = append(h.Findings, DiagnosticFinding{code, severity, message})
	}
	if s.Diagnostics != nil && s.Diagnostics.ListenerTLS != "" {
		severity, message := diagnostics.ListenerTLS(s.Diagnostics.ListenerTLS, s.now())
		add("listener-tls-profile", severity, message)
	}
	if s.Diagnostics != nil && s.Diagnostics.Volume != nil {
		if capacity, err := s.Diagnostics.Volume(); err == nil {
			h.Volume = storagehealth.FromCapacity(capacity)
		}
	}
	if !h.Volume.Known {
		message := "Datastore filesystem capacity is unavailable; verify capacity with the host storage monitor"
		if s.DB.Engine() == store.EnginePostgres {
			message = "PostgreSQL volume capacity is not measurable from the application host; monitor the volume on the database storage host, or on Kubernetes set HIKYO_PG_STORAGE_KUBELET_URL, HIKYO_PG_STORAGE_NAMESPACE, HIKYO_PG_STORAGE_PVC and HIKYO_PG_STORAGE_NODE together so Hikyo can measure it"
			if s.Diagnostics != nil && s.Diagnostics.Volume != nil {
				message = "Configured PostgreSQL volume measurement is unavailable; verify the database storage mapping, credentials and fresh kubelet statistics"
			}
		}
		add("data-volume", "unknown", message)
	} else {
		severity := "ok"
		threshold := ""
		if h.Volume.UsedPercent >= 90 {
			severity = "error"
			threshold = "; at or above the 90% critical storage threshold"
		} else if h.Volume.UsedPercent >= 80 {
			severity = "warn"
			threshold = "; at or above the 80% storage warning threshold"
		}
		add("data-volume", severity, fmt.Sprintf("Datastore volume %.1f%% used; %d bytes available%s", h.Volume.UsedPercent, h.Volume.AvailableBytes, threshold))
	}
	h.EscrowCurrent = meta.RootWrappers == 1 && !meta.EscrowVerifiedAt.IsZero() && !meta.EscrowVerifiedAt.After(s.now()) && meta.EscrowInstanceID == instance && meta.EscrowIncarnation == incarnation && meta.EscrowRootEpoch == meta.RootEpoch
	if h.EscrowCurrent {
		add("root-escrow", "ok", "Current root escrow unwrap verified "+meta.EscrowVerifiedAt.UTC().Format(time.RFC3339)+"; separate offline custody is operator-asserted")
	} else {
		add("root-escrow", "warn", "Current root escrow has not been verified for this recovery incarnation; recover the separate custody copy and run hikyo escrow verify")
	}
	severity := "ok"
	if meta.PinsExpired+meta.PinsDay+meta.PinsWeek+meta.PinsMonth > 0 {
		severity = "warn"
	}
	add("pin-expiry", severity, fmt.Sprintf("Pins: %d expired, %d expire within 1 day, %d within 7 days, %d within 30 days (disjoint tiers); expired pins deliver only while their payload survives", meta.PinsExpired, meta.PinsDay, meta.PinsWeek, meta.PinsMonth))
	if meta.RootWrappers == 1 {
		add("root-rotation", "ok", fmt.Sprintf("One active root wrapper at epoch %d", meta.RootEpoch))
	} else if meta.RootWrappers > 1 {
		add("root-rotation", "warn", "Root key remains dual-wrapped; complete the verified root rotation")
	} else {
		add("root-rotation", "error", "No active root wrapper is recorded")
	}
	last := "no successful reencrypt completion recorded"
	if !meta.LastReencryptSuccess.IsZero() {
		last = "last successful scope completion " + meta.LastReencryptSuccess.UTC().Format(time.RFC3339)
	}
	severity = "ok"
	if meta.RetiringScopes > 0 {
		severity = "warn"
	}
	add("reencrypt", severity, fmt.Sprintf("%d key scopes have retiring versions; %s", meta.RetiringScopes, last))
	degraded := pairing.V1DegradedFrom()
	switch {
	case meta.PairingV1Live == 0:
		add("pairing-protocol", "ok", "No live protocol v1 paired connections")
	// The count was taken at censusAt, so that is the instant it is graded at.
	case censusAt.Before(degraded):
		add("pairing-protocol", "warn", fmt.Sprintf("%d live paired connections use protocol v1 (classical proofs); pair them again before %s", meta.PairingV1Live, degraded.Format(time.DateOnly)))
	default:
		add("pairing-protocol", "error", fmt.Sprintf("Degraded: %d live paired connections still use protocol v1 (classical proofs) after %s; pair them again", meta.PairingV1Live, degraded.Format(time.DateOnly)))
	}
	// The viewing side of the same pairings. An entry's kind is unrecorded
	// until a list or show reads it, so zero is not "none" while any is unknown.
	unrecorded := ""
	if meta.RemotesKindUnknown > 0 {
		unrecorded = fmt.Sprintf("; %d more have no recorded connection kind", meta.RemotesKindUnknown)
	}
	switch {
	case meta.RemotesPairingV1 == 0 && meta.RemotesKindUnknown == 0:
		add("remote-pairing-protocol", "ok", "No remote entries use protocol v1 pairing")
	case meta.RemotesPairingV1 == 0:
		add("remote-pairing-protocol", "unknown", fmt.Sprintf("%d remote entries have no recorded connection kind; list the remotes to record it", meta.RemotesKindUnknown))
	case censusAt.Before(degraded):
		add("remote-pairing-protocol", "warn", fmt.Sprintf("%d remote entries use protocol v1 pairing (classical proofs); pair them again before %s%s", meta.RemotesPairingV1, degraded.Format(time.DateOnly), unrecorded))
	default:
		add("remote-pairing-protocol", "error", fmt.Sprintf("Degraded: %d remote entries still use protocol v1 pairing (classical proofs) after %s; pair them again%s", meta.RemotesPairingV1, degraded.Format(time.DateOnly), unrecorded))
	}
	if s.DB.DurabilityVerified() {
		message := "SQLite boot verified WAL, synchronous=FULL, foreign_keys=on and read_uncommitted=off"
		if s.DB.Engine() == store.EnginePostgres {
			message = "PostgreSQL boot verified fsync=on and synchronous_commit=on"
		}
		add("database-durability", "ok", message)
	} else {
		add("database-durability", "unknown", "Database boot durability verification is unavailable")
	}
	if s.Diagnostics != nil && s.Diagnostics.Passwords != nil && s.Diagnostics.Passwords.CheckFloor() == nil {
		p := s.Diagnostics.Passwords
		add("argon2-floor", "ok", fmt.Sprintf("Boot verified Argon2id memory=%d KiB, time=%d, parallelism=%d", p.MemoryKiB, p.Time, p.Parallelism))
	} else {
		add("argon2-floor", "unknown", "Boot-validated Argon2id policy is unavailable")
	}
	if s.Diagnostics != nil && s.Diagnostics.CompatRolloutAuthority && configrollout.CompatDegraded(s.now()) {
		add("rollout-authority", "warn", "Degraded: configuration rollout still trusts the Ed25519-only compatibility authority past its "+domain.PQCompatDegradedFrom.Format(time.DateOnly)+" deadline; re-enroll the strict authority")
	}
	if s.Diagnostics != nil && s.Diagnostics.Protocol1Webhooks != nil {
		legacy := s.Diagnostics.Protocol1Webhooks
		severity, state := "warn", "deprecated; reported as degraded from "
		if !s.now().Before(legacy.DegradedAfter) {
			severity, state = "error", "degraded: the migration deadline passed on "
		}
		add("encrypted-webhook-protocol-1", severity, fmt.Sprintf("%d encrypted webhook targets use protocol 1, %s%s; move them to protocol 3", legacy.Targets, state, legacy.DegradedAfter.UTC().Format(time.DateOnly)))
	}
	switch {
	case stepUp.Required:
		add("instance-step-up", "ok", "Instance-admin authority requires a factor hikyo verifies itself")
	case s.now().Before(domain.PQCompatDegradedFrom):
		add("instance-step-up", "warn", "Instance-admin step-up is in compat: a forged identity-provider assertion or passkey can yield instance-admin authority. Enrol an authenticator, then run hikyo admin instance-step-up --mode required before "+domain.PQCompatDegradedFrom.Format(time.DateOnly))
	default:
		add("instance-step-up", "error", "Degraded: instance-admin step-up is still in compat after "+domain.PQCompatDegradedFrom.Format(time.DateOnly)+". Enrol an authenticator, then run hikyo admin instance-step-up --mode required")
	}
	switch {
	case s.Diagnostics == nil || !s.Diagnostics.RefusePublicAdmin:
		add("admin-channel", "warn", "Exception E-23: browser administration over public web PKI is accepted, and audited only while the instance-admin step-up is required. Set HIKYO_ADMIN_PUBLIC_CHANNEL=refuse to limit instance authority to local host access")
	case s.Diagnostics.LoopbackIsHost:
		add("admin-channel", "warn", "Public channels are refused instance authority, but HIKYO_ADMIN_LOOPBACK_IS_HOST=true counts loopback TCP as local: a same-host proxy that adds no forwarding header is not excluded")
	default:
		add("admin-channel", "ok", "Instance authority is limited to the local CLI socket")
	}
	return h
}
