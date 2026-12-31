package isolation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// shapeModule refuses the destination named "impossible" before its gate, the
// contract every provider module keeps for a destination it can never accept.
type shapeModule struct{ configurationRaceModule }

func (shapeModule) TestConnection(ctx context.Context, r adapter.ConnectionRequest) (adapter.Connection, error) {
	if r.Destination.Name == "impossible" {
		return adapter.Connection{}, adapter.InputError("fixture: impossible destination")
	}
	// AWS refuses with its own type rather than adapter.InputError.
	if r.Destination.Name == "unrouteable" {
		return adapter.Connection{}, safeDetailError("fixture: unrouteable destination")
	}
	if r.Destination.Visibility == "private" {
		return adapter.Connection{}, adapter.InputError("fixture: private is never accepted here")
	}
	if err := r.Gate(ctx); err != nil {
		return adapter.Connection{}, err
	}
	return adapter.Connection{Version: "shape", DestinationID: 42}, nil
}

type safeDetailError string

func (e safeDetailError) Error() string      { return string(e) }
func (e safeDetailError) SafeDetail() string { return string(e) }

// A move to a destination no provider could accept is refused before the old
// route is scrubbed, and one already stored stops for attention (#2393).
func TestAdapterMoveRefusesImpossibleDestination(t *testing.T) {
	forEngines(t, runAdapterMoveRefusesImpossibleDestination)
}

func runAdapterMoveRefusesImpossibleDestination(t *testing.T, db *store.DB) {
	ctx := t.Context()
	execRaw(t, db, `INSERT INTO grants(id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('shape_manage','usr_alice','manage-adapters','org_a','prj_a1',NULL,`+ts+`)`)
	execRaw(t, db, `INSERT INTO grants(id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('shape_reveal','usr_alice','reveal','org_a','prj_a1','env_a1',`+ts+`)`)
	keyring := probeKeyring(t, db)
	build := func(string, string) (adapter.Module, func(), error) { return shapeModule{}, func() {}, nil }
	svc := &service.Adapters{DB: db, Keyring: keyring, ModuleFactory: func(adapter.Provider, adapter.Config, string) (*adapter.ModuleLease, error) {
		return adapter.NewModuleLease(shapeModule{}, func() {})
	}}
	actor, scope := service.LocalPrincipal(alice), domain.Scope{Org: orgA, Project: prjA1}
	input := service.AdapterTargetInput{EnvironmentID: string(envA1), DestinationKind: string(adapter.Repository), DestinationOwner: "acme", DestinationName: "app", KeyIDs: []string{keyA1}}
	created, err := svc.Create(ctx, actor, scope, service.CreateAdapterRequest{Provider: string(adapter.ForgejoProvider), Origin: "https://git.example", Credential: []byte("token"), Target: input})
	if err != nil {
		t.Fatal(err)
	}
	target := created.Targets[0]
	move := func(name string) (service.TargetMutationResult, error) {
		input.DestinationName = name
		current, err := svc.InspectTarget(ctx, actor, scope, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		return svc.ApplyTargetMutation(ctx, actor, scope, service.UpdateAdapterTargetRequest{TargetID: target.ID, ExpectedGeneration: current.Target.Generation, Target: input}, true)
	}
	state := func() string {
		return queryStrings(t, db, `SELECT kind || ' ' || state FROM adapter_outbox ORDER BY id`) + "|" +
			queryStrings(t, db, `SELECT destination_name || ' ' || state FROM adapter_targets`) + "|" +
			queryStrings(t, db, `SELECT state FROM adapter_route_moves ORDER BY id`)
	}

	// A recipient change keeps the route, so it is an update: the same shape
	// check refuses it before it is stored.
	organization := input
	organization.DestinationKind, organization.DestinationName, organization.Visibility = string(adapter.Organization), "", "all"
	wide, err := svc.AddTarget(ctx, actor, scope, target.AdapterID, organization)
	if err != nil {
		t.Fatal(err)
	}
	organization.Visibility = "private"
	_, err = svc.ApplyTargetMutation(ctx, actor, scope, service.UpdateAdapterTargetRequest{TargetID: wide.ID, ExpectedGeneration: wide.Generation, Target: organization}, false)
	if !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("impossible recipient change = %v, want ErrInvalid", err)
	}
	if got := queryString(t, db, `SELECT visibility FROM adapter_targets WHERE id='`+wide.ID+`'`); got != "all" {
		t.Fatalf("refused recipient change stored visibility %q", got)
	}

	before := state()
	for _, name := range []string{"impossible", "unrouteable"} {
		if _, err := move(name); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("%s move = %v, want ErrInvalid", name, err)
		}
	}
	if got := state(); got != before {
		t.Fatalf("refused move changed the route: %q, was %q", got, before)
	}

	result, err := move("next")
	if err != nil {
		t.Fatal(err)
	}
	moveID := result.(service.TargetMutationMoveStarted).Move.MoveID
	// A move an earlier release accepted: the stored destination is impossible.
	execRaw(t, db, `UPDATE adapter_route_move_targets SET destination_name='impossible' WHERE move_id='`+moveID+`'`)
	runtime := generatedAdapterRuntime(db)
	at := time.Now().UTC().Add(time.Second)
	worker := &adapter.Worker{Store: runtime, ID: "shape", Loader: kvLoader{runtime: runtime, keyring: keyring, build: build}, Now: func() time.Time { return at }}
	if worked, err := worker.RunOnce(ctx); !worked || err != nil {
		t.Fatalf("activation: worked=%v err=%v", worked, err)
	}
	stored, err := svc.Move(ctx, actor, scope, moveID)
	if err != nil || stored.State != "attention_required" {
		t.Fatalf("move = %s, %v, want attention_required", stored.State, err)
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE route_move_id='`+moveID+`' AND state IN ('queued','running')`); got != 0 {
		t.Fatalf("activation retries: %d jobs still pending", got)
	}

	input.DestinationName = "impossible"
	replace := service.UpdateAdapterTargetRequest{TargetID: target.ID, Target: input, Flags: &service.AdapterTargetFlagPatch{}}
	before = state()
	if _, err := svc.ResumeTargetMove(ctx, actor, scope, moveID, replace); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("impossible replacement = %v, want ErrInvalid", err)
	}
	if got := state(); got != before {
		t.Fatalf("refused replacement changed the move: %q, was %q", got, before)
	}
	replace.Target.DestinationName = "repaired"
	if _, err := svc.ResumeTargetMove(ctx, actor, scope, moveID, replace); err != nil {
		t.Fatalf("repaired replacement: %v", err)
	}
}
