package store

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

// A floor only rises, per origin. A replica with an older registry can still finish a
// delivery after another one raised it.
func TestWebhookProtocolFloorOnlyRises(t *testing.T) {
	t.Parallel()
	for _, engine := range []Engine{EngineSQLite, EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			t.Parallel()
			db, _, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, engine))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			runtime := NewAdapterRuntime(db, nil)
			for _, step := range []struct {
				origin         string
				protocol, want int
			}{{"https://a.example", 2, 2}, {"https://a.example", 3, 3}, {"https://a.example", 2, 3}, {"https://b.example", 2, 2}} {
				if err := runtime.transaction(t.Context(), func(tx adapterDBTX) error {
					return tx.adapterRuntimeQueries().adapterWorkerRaiseWebhookProtocolFloor(t.Context(), adapter.ProtocolFloor{Origin: step.origin, Protocol: step.protocol})
				}); err != nil {
					t.Fatal(err)
				}
				floors, err := runtime.WebhookProtocolFloors(t.Context())
				if err != nil || !slices.Contains(floors, adapter.ProtocolFloor{Origin: step.origin, Protocol: step.want}) {
					t.Fatalf("after protocol %d on %s: floors %+v, %v, want %d", step.protocol, step.origin, floors, err, step.want)
				}
			}
		})
	}
}
