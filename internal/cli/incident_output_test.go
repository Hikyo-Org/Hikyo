package cli_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// attest answers with no body; under -o json it still prints one parseable JSON
// acknowledgement, and the table output keeps its sentence.
func TestIncidentAttestHonoursJSONOutput(t *testing.T) {
	t.Parallel()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/incidents/inc_one/items/itm_a/attest" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	ios, stdout, stderr := definitionsTestIO(t, handler)
	if code := cli.Run(t.Context(), ios, []string{"incident", "attest", "inc_one", "itm_a", "--instance", "local", "-o", "json"}); code != cli.ExitOK {
		t.Fatalf("attest -o json exit=%d stderr=%s", code, stderr)
	}
	var ack struct {
		Incident string `json:"incident"`
		Item     string `json:"item"`
		Outcome  string `json:"outcome"`
	}
	if err := jsonwire.Decode(bytes.NewReader(stdout.Bytes()), &ack); err != nil || ack.Incident != "inc_one" || ack.Item != "itm_a" || ack.Outcome != "attested" {
		t.Fatalf("attest -o json stdout = %q (%v); want a JSON acknowledgement of inc_one/itm_a attested", stdout, err)
	}

	ios, stdout, stderr = definitionsTestIO(t, handler)
	if code := cli.Run(t.Context(), ios, []string{"incident", "attest", "inc_one", "itm_a", "--instance", "local"}); code != cli.ExitOK {
		t.Fatalf("attest exit=%d stderr=%s", code, stderr)
	}
	if want := "attested itm_a: recorded as stated by you, not confirmed by its owner\n"; stdout.String() != want {
		t.Fatalf("attest table stdout = %q, want %q", stdout, want)
	}
}

// release answers with no body too; under -o json it prints one parseable JSON
// acknowledgement, and the table output keeps its sentence.
func TestIncidentReleaseHonoursJSONOutput(t *testing.T) {
	t.Parallel()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/incidents/inc_one/release" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	proof := func(string) (string, error) { return "123456", nil }
	ios, stdout, stderr := definitionsTestIO(t, handler)
	ios.ReadPassword = proof
	if code := cli.Run(t.Context(), ios, []string{"incident", "release", "inc_one", "prn_a", "--yes", "--instance", "local", "-o", "json"}); code != cli.ExitOK {
		t.Fatalf("release -o json exit=%d stderr=%s", code, stderr)
	}
	var ack struct {
		Incident  string `json:"incident"`
		Principal string `json:"principal"`
		Released  bool   `json:"released"`
	}
	if err := jsonwire.Decode(bytes.NewReader(stdout.Bytes()), &ack); err != nil || ack.Incident != "inc_one" || ack.Principal != "prn_a" || !ack.Released {
		t.Fatalf("release -o json stdout = %q (%v); want a JSON acknowledgement of prn_a released from inc_one", stdout, err)
	}

	ios, stdout, stderr = definitionsTestIO(t, handler)
	ios.ReadPassword = proof
	if code := cli.Run(t.Context(), ios, []string{"incident", "release", "inc_one", "prn_a", "--yes", "--instance", "local"}); code != cli.ExitOK {
		t.Fatalf("release exit=%d stderr=%s", code, stderr)
	}
	if want := "released prn_a: it signs in again; no session, grant or delegation was restored\n"; stdout.String() != want {
		t.Fatalf("release table stdout = %q, want %q", stdout, want)
	}
}
