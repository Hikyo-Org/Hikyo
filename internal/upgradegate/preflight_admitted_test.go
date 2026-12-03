package upgradegate

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// The startup check follows an admitted route only where the gate would resume or serve it, and
// only for the evidence and the route that upgrade recorded.
func TestAdmittedWithFollowsTheGatesOwnRules(t *testing.T) {
	evidence := backupreceipt.EvidenceMaterial{Receipt: []byte("receipt"), Attestation: []byte("attestation"), Signature: []byte("signature")}
	route := releaseidentity.Hash([]byte("route"))
	statement := backupreceipt.Attestation{RouteSHA256: route}
	recorded := func(change func(*upgrade.Operation)) *upgrade.Operation {
		operation := &upgrade.Operation{RouteDigest: route, Phase: upgrade.Prepared, Acceptance: upgrade.Acceptance{Attestation: &upgrade.AttestationUse{EvidenceDigest: evidence.Digest()}}}
		change(operation)
		return operation
	}
	phase := func(p upgrade.Phase) func(*upgrade.Operation) {
		return func(o *upgrade.Operation) { o.Phase = p }
	}
	for name, tc := range map[string]struct {
		pending *upgrade.Operation
		want    bool
	}{
		"prepared":             {recorded(phase(upgrade.Prepared)), true},
		"schema write started": {recorded(phase(upgrade.SchemaWriteStarted)), true},
		"schema applied":       {recorded(phase(upgrade.SchemaApplied)), true},
		"healthy":              {recorded(phase(upgrade.Healthy)), true},
		"backup preparing":     {recorded(phase(upgrade.BackupPreparing)), false},
		"restore required":     {recorded(phase(upgrade.RestoreRequired)), false},
		"no upgrade":           {nil, false},
		"invalidated":          {recorded(func(o *upgrade.Operation) { o.Invalidated = true }), false},
		"no attestation":       {recorded(func(o *upgrade.Operation) { o.Acceptance.Attestation = nil }), false},
		"another evidence":     {recorded(func(o *upgrade.Operation) { o.Acceptance.Attestation.EvidenceDigest = route }), false},
		"another route":        {recorded(func(o *upgrade.Operation) { o.RouteDigest = evidence.Digest() }), false},
	} {
		if got := admittedWith(tc.pending, evidence, statement); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
