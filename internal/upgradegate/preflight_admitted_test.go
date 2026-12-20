package upgradegate

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// The startup check follows an admitted route only where the gate would resume or serve it, and
// only for the evidence and the route that upgrade recorded. A healthy upgrade of another build,
// not under maintenance, is where the gate plans afresh, so the admitted route is not followed.
func TestAdmittedWithFollowsTheGatesOwnRules(t *testing.T) {
	t.Parallel()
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
	node := releaseidentity.Identity{Version: "1.2.0"}
	other := releaseidentity.Source{Release: releaseidentity.Identity{Version: "1.1.0"}}
	for name, tc := range map[string]struct {
		pending     *upgrade.Operation
		applied     releaseidentity.Source
		maintenance bool
		want        bool
	}{
		"prepared":                       {recorded(phase(upgrade.Prepared)), other, false, true},
		"schema write started":           {recorded(phase(upgrade.SchemaWriteStarted)), other, false, true},
		"schema applied":                 {recorded(phase(upgrade.SchemaApplied)), other, false, true},
		"healthy, another build applied": {recorded(phase(upgrade.Healthy)), other, false, false},
		"healthy, under maintenance":     {recorded(phase(upgrade.Healthy)), other, true, true},
		"healthy, this build applied":    {recorded(phase(upgrade.Healthy)), releaseidentity.Source{Release: node}, false, true},
		"backup preparing":               {recorded(phase(upgrade.BackupPreparing)), other, false, false},
		"restore required":               {recorded(phase(upgrade.RestoreRequired)), other, false, false},
		"no upgrade":                     {nil, other, false, false},
		"invalidated":                    {recorded(func(o *upgrade.Operation) { o.Invalidated = true }), other, false, false},
		"no attestation":                 {recorded(func(o *upgrade.Operation) { o.Acceptance.Attestation = nil }), other, false, false},
		"another evidence":               {recorded(func(o *upgrade.Operation) { o.Acceptance.Attestation.EvidenceDigest = route }), other, false, false},
		"another route":                  {recorded(func(o *upgrade.Operation) { o.RouteDigest = evidence.Digest() }), other, false, false},
	} {
		state := upgrade.State{Pending: tc.pending, Applied: tc.applied, Maintenance: tc.maintenance}
		if got := admittedWith(state, node, evidence, statement); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
