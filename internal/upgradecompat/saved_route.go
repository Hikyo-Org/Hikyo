package upgradecompat

import (
	"encoding/json/v2"
	"errors"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

const savedRouteFormat = "hikyo.dev/saved-upgrade-route/v1"

// MaxSavedRouteBytes bounds an encoded SavedRoute.
const MaxSavedRouteBytes = 64 << 10

// SavedRoute is the ordered steps of an admitted route, kept beside the record of that admission.
// It is not authenticated: it only says which path to try first, and the route counts only when
// its digest is the one the admission recorded.
type SavedRoute struct {
	Format string                   `json:"format"`
	Route  releaseidentity.Digest   `json:"route"`
	Source releaseidentity.Source   `json:"source"`
	Target releaseidentity.Identity `json:"target"`
	Steps  []SavedStep              `json:"steps"`
}

// SavedStep names one edge. Bridge is empty for an ordinary edge.
type SavedStep struct {
	Target releaseidentity.Identity `json:"target"`
	Bridge releaseidentity.Digest   `json:"bridge"`
}

// Saved encodes the route of a plan that has steps.
func (p Plan) Saved() ([]byte, error) {
	saved := SavedRoute{Format: savedRouteFormat, Route: p.Digest(), Source: p.Source(), Target: p.Target(), Steps: []SavedStep{}}
	for _, step := range p.Steps() {
		saved.Steps = append(saved.Steps, SavedStep{Target: step.Target, Bridge: step.BridgeSHA256})
	}
	if err := saved.validate(); err != nil {
		return nil, err
	}
	return json.Marshal(saved, jsonwire.Stable)
}

// ParseSavedRoute decodes one strictly. A valid file is still only a hint.
func ParseSavedRoute(raw []byte) (*SavedRoute, error) {
	if len(raw) > MaxSavedRouteBytes {
		return nil, errors.New("saved upgrade route exceeds bound")
	}
	var saved SavedRoute
	if err := definitions.DecodeStrict(raw, &saved); err != nil {
		return nil, err
	}
	if err := saved.validate(); err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s SavedRoute) validate() error {
	if s.Format != savedRouteFormat || s.Route.Validate() != nil || s.Source.Validate() != nil || s.Target.Validate() != nil || len(s.Steps) == 0 || len(s.Steps) > MaxHops {
		return errors.New("invalid saved upgrade route")
	}
	for _, step := range s.Steps {
		if step.Target.Validate() != nil || (step.Bridge != "" && step.Bridge.Validate() != nil) {
			return errors.New("invalid saved upgrade route step")
		}
	}
	return nil
}

// follow takes the saved steps through the authenticated graph and reports whether they are a simple
// path to target whose route digest is want. want never comes from the saved route.
func (s *SavedRoute) follow(snapshot releasetrust.Snapshot, source InstalledSource, target releaseidentity.Identity, adjacency map[string][]Step, want releaseidentity.Digest) (Plan, bool) {
	if s == nil || s.Route != want {
		return Plan{}, false
	}
	at, visited, steps := source.Identity, map[string]bool{nodeKey(source.Identity): true}, []Step{}
	for _, next := range s.Steps {
		edges := []Step{}
		for _, edge := range adjacency[nodeKey(at)] {
			if edge.Target == next.Target && edge.BridgeSHA256 == next.Bridge {
				edges = append(edges, edge)
			}
		}
		at = releaseidentity.Source{Release: next.Target}
		if len(edges) != 1 || visited[nodeKey(at)] {
			return Plan{}, false
		}
		visited[nodeKey(at)] = true
		steps = append(steps, edges[0])
	}
	if at.Release != target {
		return Plan{}, false
	}
	plan, err := makePlan(snapshot, source, target, steps)
	return plan, err == nil && plan.Digest() == want
}
