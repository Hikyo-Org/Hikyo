package cli

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

func TestDoctorResultsUseServerWarningsWithoutRecalculation(t *testing.T) {
	effectiveAt := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	lastPrune := effectiveAt.Add(-time.Hour)
	result, rows := doctorResults(apigen.SamlProviderList{Providers: []apigen.SamlProvider{{
		Slug: "corp",
		Warnings: []apigen.SamlProviderWarning{{
			Code: "metadata_expired", Severity: apigen.SamlProviderWarningSeverityError,
			Message: "server message", EffectiveAt: effectiveAt,
		}},
	}}}, apigen.RetentionHealth{LastPruneSuccess: &lastPrune, Stale: false, StaleAfterSeconds: 86400, Backup: healthyBackup(effectiveAt)}, effectiveAt)
	// Findings: [0] retention-prune, [1] project-storage, [2] backup-rpo,
	// [3] restore-drill, [4] backup-retention, [5] adapter-targets,
	// [6] pki (unmeasured), [7] rotation (unmeasured), [8] unavailable diagnostics,
	// [9] the provider error.
	if result.Status != "error" || len(result.Findings) != 10 {
		t.Fatalf("doctor result = %#v", result)
	}
	if got := result.Findings[9]; got.Provider != "corp" || got.Code != "metadata_expired" || got.Message != "server message" {
		t.Fatalf("doctor finding = %#v", got)
	}
	if got := result.Findings[6]; got.Code != "pki" || got.Severity != "unknown" {
		t.Fatalf("an unmeasured PKI health must read unknown, never ok: %#v", got)
	}
	if got := result.Findings[7]; got.Code != "rotation" || got.Severity != "unknown" {
		t.Fatalf("an unmeasured rotation health must read unknown, never ok: %#v", got)
	}
	if len(rows) != 10 || rows[9][4] != "server message" {
		t.Fatalf("doctor rows = %#v", rows)
	}
}

// healthyBackup is a scheduled, fresh, drilled DR state: all backup findings
// come back ok, so the tests above see only what they assert.
func healthyBackup(now time.Time) apigen.BackupHealth {
	export := now.Add(-time.Hour)
	drill := now.Add(-24 * time.Hour)
	return apigen.BackupHealth{
		Scheduled: true, LastSuccessAt: &export, ArtifactAgeSeconds: 3600, RpoSeconds: 26 * 3600,
		LastDrillAt: &drill, LastDrillOk: true, LastPruneAt: &export, LastPruneAttemptAt: &export,
	}
}

func TestDoctorBackupFindings(t *testing.T) {
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	export := now.Add(-27 * time.Hour)
	failure := now.Add(-time.Hour)
	drill := now.Add(-91 * 24 * time.Hour)
	tests := []struct {
		name          string
		backup        apigen.BackupHealth
		rpoSeverity   string
		rpoMessage    string
		drillSeverity string
		drillMessage  string
	}{
		{"healthy", healthyBackup(now), "ok", "newest export is 1h0m0s old (RPO 26h0m0s)", "ok", "last successful restore drill is 24h0m0s old"},
		{"unscheduled", apigen.BackupHealth{DrillStale: true}, "warn", "no export schedule: set HIKYO_BACKUP_RECIPIENTS and HIKYO_BACKUP_INTERVAL in instance configuration and HIKYO_BACKUP_DIR in HIKYO_NODE_OVERRIDES (" + backupDocsURL + ")",
			"warn", "no restore drill has ever been recorded: run `hikyo restore drill` quarterly"},
		{"never exported", apigen.BackupHealth{Scheduled: true, RpoSeconds: 26 * 3600, RpoExceeded: true, DrillStale: true},
			"error", "no successful export has ever been recorded (RPO 26h0m0s)",
			"warn", "no restore drill has ever been recorded: run `hikyo restore drill` quarterly"},
		{"rpo exceeded with a later failure", apigen.BackupHealth{
			Scheduled: true, LastSuccessAt: &export, ArtifactAgeSeconds: 27 * 3600, RpoSeconds: 26 * 3600, RpoExceeded: true,
			LastFailureAt: &failure, LastFailureReason: "backup destination /mnt/backups: permission denied",
			LastDrillAt: &drill, LastDrillOk: true, DrillStale: true,
		}, "error", "newest export is 27h0m0s old, over the 26h0m0s RPO; last export failed: backup destination /mnt/backups: permission denied",
			"warn", "last successful restore drill is 2184h0m0s old (> 90d)"},
		{"failed drill", apigen.BackupHealth{
			Scheduled: true, LastSuccessAt: &failure, ArtifactAgeSeconds: 3600, RpoSeconds: 26 * 3600,
			LastDrillAt: &failure, LastDrillOk: false, DrillStale: true,
		}, "ok", "newest export is 1h0m0s old (RPO 26h0m0s)", "warn", "last restore drill 1h0m0s ago FAILED; the recovery path is not proven"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := doctorBackupFindings(tc.backup, now)
			if len(got) != 3 || got[0].Code != "backup-rpo" || got[1].Code != "restore-drill" || got[2].Code != "backup-retention" {
				t.Fatalf("findings = %#v", got)
			}
			if got[0].Severity != tc.rpoSeverity || got[0].Message != tc.rpoMessage {
				t.Fatalf("rpo finding = %#v", got[0])
			}
			if got[1].Severity != tc.drillSeverity || got[1].Message != tc.drillMessage {
				t.Fatalf("drill finding = %#v", got[1])
			}
		})
	}
	// An RPO breach is an ERROR, so doctor exits refused: the check a cron
	// job runs must fail, not merely print.
	result, _ := doctorResults(apigen.SamlProviderList{}, apigen.RetentionHealth{
		Stale: false, StaleAfterSeconds: 86400,
		Backup: apigen.BackupHealth{Scheduled: true, RpoSeconds: 26 * 3600, RpoExceeded: true, DrillStale: true},
	}, now)
	if result.Status != "error" {
		t.Fatalf("an exceeded RPO left doctor status %q", result.Status)
	}
}

// TestDoctorAdapterFinding pins the operator nudge (#157): attention or
// failure warns, a pause is an operator's own state and only informs.
func TestDoctorAdapterFinding(t *testing.T) {
	tests := []struct {
		name     string
		health   apigen.RetentionHealth
		severity string
		want     string
	}{
		{"quiet", apigen.RetentionHealth{}, "ok", "0 target(s) need attention, 0 failed, 0 paused, 0 job(s) queued"},
		{"paused only", apigen.RetentionHealth{AdapterTargetsPaused: 2, AdapterJobsQueued: 1}, "ok", "0 target(s) need attention, 0 failed, 2 paused, 1 job(s) queued"},
		{"failed", apigen.RetentionHealth{AdapterTargetsFailed: 1}, "warn", "0 target(s) need attention, 1 failed, 0 paused, 0 job(s) queued; inspect them with `hikyo adapter list`"},
		{"attention", apigen.RetentionHealth{AdapterTargetsAttention: 3}, "warn", "3 target(s) need attention, 0 failed, 0 paused, 0 job(s) queued; inspect them with `hikyo adapter list`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// doctorAdapterFinding is asserted in isolation: the full
			// doctorResults status depends on unrelated backup/prune findings
			// too, which their own tests cover.
			got := doctorAdapterFinding(tt.health)
			if got.Code != "adapter-targets" || got.Severity != tt.severity || got.Message != tt.want {
				t.Fatalf("finding = %#v", got)
			}
		})
	}
}

func TestDoctorStorageFinding(t *testing.T) {
	const gib = 1 << 30
	tests := []struct {
		name     string
		health   apigen.RetentionHealth
		severity string
		message  string
	}{
		{"empty", apigen.RetentionHealth{PeakProjectBytes: 0, StorageWarn: false}, "ok", "peak project holds 0.0 MiB"},
		{"under", apigen.RetentionHealth{PeakProjectBytes: 512 << 20, StorageWarn: false}, "ok", "peak project holds 512.0 MiB"},
		{"warn", apigen.RetentionHealth{PeakProjectBytes: 3 * gib / 2, StorageWarn: true}, "warn",
			"peak project holds 1.50 GiB, at or over the 1 GiB warn (4 GiB refuses new publishes)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := doctorStorageFinding(tc.health)
			if got.Severity != tc.severity || got.Message != tc.message {
				t.Fatalf("finding = %#v", got)
			}
		})
	}
}

func TestDoctorPruneHealthRows(t *testing.T) {
	now := time.Date(2026, 9, 2, 0, 0, 1, 0, time.UTC)
	old := now.Add(-24*time.Hour - time.Second)
	tests := []struct {
		name    string
		health  apigen.RetentionHealth
		status  string
		message string
	}{
		{"never", apigen.RetentionHealth{Stale: true, StaleAfterSeconds: 86400}, "warn", "never recorded"},
		{"stale", apigen.RetentionHealth{LastPruneSuccess: &old, Stale: true, StaleAfterSeconds: 86400}, "warn", "last_prune_success is 24h0m1s old (> 24h)"},
		{"fresh", apigen.RetentionHealth{LastPruneSuccess: &now, Stale: false, StaleAfterSeconds: 86400}, "ok", "last_prune_success is 0s old"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := doctorPruneFinding(tc.health, now)
			if got.Severity != tc.status || got.Message != tc.message {
				t.Fatalf("finding = %#v", got)
			}
		})
	}
}

func TestDoctorUnknownWarningUsesServerSeverity(t *testing.T) {
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	for _, severity := range []apigen.SamlProviderWarningSeverity{apigen.SamlProviderWarningSeverityWarning, apigen.SamlProviderWarningSeverityError} {
		t.Run(string(severity), func(t *testing.T) {
			warning := apigen.SamlProviderWarning{Code: "future-warning", Severity: severity, Message: "Server diagnostic", EffectiveAt: now}
			result, rows := doctorResults(apigen.SamlProviderList{Providers: []apigen.SamlProvider{{Slug: "corp", Warnings: []apigen.SamlProviderWarning{warning}}}}, apigen.RetentionHealth{LastPruneSuccess: &now, Backup: healthyBackup(now)}, now)
			finding := result.Findings[len(result.Findings)-1]
			row := rows[len(rows)-1]
			if result.Status != string(severity) || finding.Code != warning.Code || finding.Message != warning.Message || row[2] != warning.Code || row[4] != warning.Message {
				t.Fatalf("unknown warning lost or misclassified: result=%+v row=%v", result, row)
			}
			if codes := warningCodes([]apigen.SamlProviderWarning{warning}); len(codes) != 1 || codes[0] != warning.Code {
				t.Fatalf("provider inventory lost unknown code: %v", codes)
			}
		})
	}
}

func TestDoctorPKIFinding(t *testing.T) {
	zero, two := 0, 2
	cases := []struct {
		name              string
		unknown, held     *int
		severity, message string
	}{
		{"healthy", &zero, &zero, "ok", "0 certificate(s) with an unknown issuance outcome, 0 issuer version(s) held after a restore"},
		{"unknown certificates", &two, &zero, "warn", "2 certificate(s)"},
		{"held issuer", &zero, &two, "warn", "2 issuer version(s) held"},
		{"unmeasured", nil, nil, "unknown", "not measured"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := doctorPKIFinding(apigen.RetentionHealth{PkiCertificatesUnknown: tc.unknown, PkiIssuersOnHold: tc.held})
			if got.Code != "pki" || got.Severity != tc.severity || !strings.Contains(got.Message, tc.message) {
				t.Fatalf("finding = %#v", got)
			}
		})
	}
}

func TestDoctorRotationFinding(t *testing.T) {
	zero, one := 0, 1
	health := func(halted, held, quarantined, refused, unknown, overdue, expiring *int) apigen.RetentionHealth {
		return apigen.RetentionHealth{RotationHalted: halted, RotationRestoreHeld: held, RotationRunsQuarantined: quarantined, RotationRunsRevokeRefused: refused,
			RotationRunsUnknownOutcome: unknown, RotationOverdue: overdue, RotationCredentialsExpiring: expiring}
	}
	cases := []struct {
		name              string
		health            apigen.RetentionHealth
		severity, message string
	}{
		{"healthy", health(&zero, &zero, &zero, &zero, &zero, &zero, &zero), "ok", "0 halted rotation(s), 0 rotation(s) held"},
		{"halted", health(&one, &zero, &zero, &zero, &zero, &zero, &zero), "warn", "1 halted rotation(s)"},
		{"held", health(&zero, &one, &zero, &zero, &zero, &zero, &zero), "warn", "1 rotation(s) held by a restore"},
		{"quarantined", health(&zero, &zero, &one, &zero, &zero, &zero, &zero), "warn", "1 quarantined run(s)"},
		{"revoke refused", health(&zero, &zero, &zero, &one, &zero, &zero, &zero), "warn", "1 run(s) whose superseded role could not be dropped"},
		{"unknown outcome", health(&zero, &zero, &zero, &zero, &one, &zero, &zero), "warn", "1 run(s) with an unknown outcome"},
		{"overdue", health(&zero, &zero, &zero, &zero, &zero, &one, &zero), "warn", "1 overdue rotation(s)"},
		{"expiring", health(&zero, &zero, &zero, &zero, &zero, &zero, &one), "warn", "1 credential(s) expiring within the next six hours"},
		{"one missing", health(&zero, &zero, &zero, &zero, &zero, &zero, nil), "unknown", "not measured"},
		{"unmeasured", apigen.RetentionHealth{}, "unknown", "not measured"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := doctorRotationFinding(tc.health)
			if got.Code != "rotation" || got.Severity != tc.severity || !strings.Contains(got.Message, tc.message) {
				t.Fatalf("finding = %#v", got)
			}
			// Counts only, no tenant ids: a warning must name the commands that find the rotations and runs.
			if tc.severity == "warn" && !strings.Contains(got.Message, "`hikyo rotation list`") {
				t.Fatalf("warning does not name the listing commands: %q", got.Message)
			}
		})
	}
}

func TestDoctorBackupRetentionBreachRefuses(t *testing.T) {
	now := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	b := healthyBackup(now)
	b.RetentionBreach = true
	b.RetentionReason = "protected_expired"
	b.RetainedExpiredArchives = 1
	b.LastPruneAttemptAt = &now
	got := doctorBackupFindings(b, now)
	if got[2].Code != "backup-retention" || got[2].Severity != "error" || !strings.Contains(got[2].Message, "protected_expired") {
		t.Fatalf("retention finding = %+v", got[2])
	}
	result, _ := doctorResults(apigen.SamlProviderList{}, apigen.RetentionHealth{Stale: false, StaleAfterSeconds: 86400, Backup: b}, now)
	if result.Status != "error" {
		t.Fatalf("retention breach did not refuse doctor: %+v", result)
	}
}

func TestDoctorBackupRetentionMissingMeasurement(t *testing.T) {
	now := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	var legacy apigen.BackupHealth
	// Older servers include prune success but omit all retention measurement fields.
	if err := json.Unmarshal([]byte(`{"scheduled":true,"last_prune_at":"2026-10-17T23:00:00Z"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	finding := doctorBackupFindings(legacy, now)[2]
	if finding.Severity != "warn" || !strings.Contains(finding.Message, "not measured") || finding.EffectiveAt != "-" {
		t.Fatalf("legacy server reported verified retention: %+v", finding)
	}
	legacy.RetentionBreach = true
	legacy.RetentionReason = "not_checked"
	if got := doctorBackupFindings(legacy, now)[2]; got.Severity != "error" {
		t.Fatalf("explicit breach lost refusal: %+v", got)
	}
	if got := doctorBackupFindings(healthyBackup(now), now)[2]; got.Severity != "ok" {
		t.Fatalf("measured healthy retention refused: %+v", got)
	}
}

func TestDoctorBackupRetentionWithoutSchedulePreservesEvidence(t *testing.T) {
	now := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute)
	for _, tc := range []struct {
		name, reason, severity string
		breach                 bool
		attempt                *time.Time
	}{
		{"unconfigured never checked", "not_scheduled", "warn", false, nil},
		{"manual fresh check", "not_scheduled", "warn", false, &fresh},
		{"expired after disabling", "protected_expired", "error", true, &fresh},
		{"failed after disabling", "unlink_failed", "error", true, &fresh},
		{"incomplete after disabling", "in_progress", "error", true, &fresh},
		{"legacy identity after disabling", "recovery_uncertain", "error", true, &fresh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := apigen.BackupHealth{Scheduled: false, RetentionBreach: tc.breach, RetentionReason: tc.reason, LastPruneAttemptAt: tc.attempt}
			if !tc.breach && tc.attempt != nil {
				b.LastPruneAt = tc.attempt
				b.LastSuccessAt = tc.attempt
			}
			finding := doctorBackupFindings(b, now)[2]
			if finding.Severity != tc.severity {
				t.Fatalf("configuration confused with breach: %+v", finding)
			}
			if tc.breach && !strings.Contains(finding.Message, tc.reason) {
				t.Fatalf("disabled schedule hid failure: %+v", finding)
			}
			result, _ := doctorResults(apigen.SamlProviderList{}, apigen.RetentionHealth{Backup: b}, now)
			if (result.Status == "error") != tc.breach {
				t.Fatalf("unexpected doctor refusal: %+v", result)
			}
		})
	}
}

func TestDoctorUnscheduledRetentionNamesItsFix(t *testing.T) {
	got := doctorBackupFindings(apigen.BackupHealth{}, time.Now())[2]
	for _, want := range []string{"HIKYO_BACKUP_INTERVAL", "instance configuration", "HIKYO_NODE_OVERRIDES", backupDocsURL} {
		if got.Severity != "warn" || !strings.Contains(got.Message, want) {
			t.Fatalf("retention finding lacks %q: %+v", want, got)
		}
	}
}
