package releasetrust

import (
	"bytes"
	"encoding/json" // the decoder v1.0.0 and v1.1.0 shipped, not the current one
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

const (
	frozenShard  = "rekor.sigstore.dev - 1193050959916656506"
	currentShard = "rekor.sigstore.dev - 4550998590437189948"
)

func committedTrust(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../release/trust/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func committedStablePolicy(t *testing.T) StablePolicy {
	t.Helper()
	var policy StablePolicy
	if err := decodeDocument(committedTrust(t, "stable-policy.json"), &policy); err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestCheckpointOriginAcceptance(t *testing.T) {
	log := committedStablePolicy(t).RekorLogID
	other := releaseidentity.Hash([]byte("other log"))
	for name, test := range map[string]struct {
		log           releaseidentity.Digest
		policy, entry string
		refused       bool
	}{
		"active shard":                    {log: log, policy: currentShard, entry: currentShard},
		"frozen shard after re-pin":       {log: log, policy: currentShard, entry: frozenShard},
		"frozen shard before re-pin":      {log: log, policy: frozenShard, entry: frozenShard},
		"new shard before re-pin":         {log: log, policy: frozenShard, entry: currentShard, refused: true},
		"unlisted shard":                  {log: log, policy: currentShard, entry: "rekor.sigstore.dev - 1", refused: true},
		"empty origin":                    {log: log, policy: currentShard, entry: "", refused: true},
		"frozen shard under another log":  {log: other, policy: currentShard, entry: frozenShard, refused: true},
		"policy origin under another log": {log: other, policy: currentShard, entry: currentShard},
	} {
		policy := NightlyPolicy{RekorLogID: test.log, CheckpointOrigin: test.policy}
		if got := policy.acceptsCheckpointOrigin(test.entry); got == test.refused {
			t.Errorf("%s: accepted = %v", name, got)
		}
	}
}

// The published v1.0.0 and v1.1.0 manifests carry frozen-shard checkpoints and
// are verified against the current stable policy, whichever shard it names.
func TestPublishedStableBundlesSurviveRotation(t *testing.T) {
	policy, root := committedStablePolicy(t), committedTrust(t, "stable-trusted-root.json")
	for _, tag := range []string{"v1.0.0", "v1.1.0"} {
		directory := "testdata/stable-" + tag + "/"
		manifest, err := os.ReadFile(directory + "release-manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		signature, err := os.ReadFile(directory + "release-manifest.sigstore.json")
		if err != nil {
			t.Fatal(err)
		}
		var claim struct {
			SourceCommit string `json:"source_commit"`
		}
		if err := json.Unmarshal(manifest, &claim); err != nil {
			t.Fatal(err)
		}
		for _, origin := range []string{frozenShard, currentShard} {
			edited := policy.NightlyPolicy
			edited.CheckpointOrigin = origin
			if err := verifyWorkflowEnvelope(edited, root, signature, manifest, claim.SourceCommit, "refs/tags/"+tag); err != nil {
				t.Errorf("%s under %s: %v", tag, origin, err)
			}
			edited.RekorLogID = releaseidentity.Hash([]byte("other log"))
			if err := verifyWorkflowEnvelope(edited, root, signature, manifest, claim.SourceCommit, "refs/tags/"+tag); err == nil || !strings.Contains(err.Error(), "checkpoint identity") {
				t.Errorf("%s under another log: %v", tag, err)
			}
		}
	}
}

// deployedPolicy is the exact member set v1.0.0 and v1.1.0 decode, with unknown
// members refused. They read these policies from main, so one added member ends
// `hikyo upgrade` on every installed v1.x. This list never grows under schema v1.
type deployedNightlyPolicy struct {
	Schema             string   `json:"schema"`
	TrustedRootSHA256  string   `json:"trusted_root_sha256"`
	Issuer             string   `json:"issuer"`
	RepositoryURI      string   `json:"repository_uri"`
	RepositoryID       string   `json:"repository_id"`
	RepositoryOwnerURI string   `json:"repository_owner_uri"`
	RepositoryOwnerID  string   `json:"repository_owner_id"`
	WorkflowPath       string   `json:"workflow_path"`
	ProtectedRef       string   `json:"protected_ref"`
	RunnerEnvironment  string   `json:"runner_environment"`
	RequireSCT         *bool    `json:"require_sct"`
	RekorLogID         string   `json:"rekor_log_id"`
	CheckpointOrigin   string   `json:"checkpoint_origin"`
	RevokedManifests   []string `json:"revoked_manifests"`
}

type deployedStablePolicy struct {
	deployedNightlyPolicy
	MinimumReleaseSequence int64    `json:"minimum_release_sequence"`
	PrimaryKeysSHA256      string   `json:"primary_keys_sha256"`
	NightlyPolicies        []string `json:"nightly_policies"`
	Bridges                []string `json:"bridges"`
}

func TestPoliciesStayReadableByDeployedBinaries(t *testing.T) {
	for name, into := range map[string]any{"stable-policy.json": &deployedStablePolicy{}, "nightly/policy.json": &deployedNightlyPolicy{}} {
		decoder := json.NewDecoder(bytes.NewReader(committedTrust(t, name)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(into); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A new member would reach main only once a policy used it, so compare the
	// current Go shapes too.
	members := func(shape any) []string {
		var names []string
		for _, field := range reflect.VisibleFields(reflect.TypeOf(shape)) {
			if !field.Anonymous {
				names = append(names, field.Tag.Get("json"))
			}
		}
		slices.Sort(names)
		return names
	}
	for name, pair := range map[string][2]any{"stable": {StablePolicy{}, deployedStablePolicy{}}, "nightly": {NightlyPolicy{}, deployedNightlyPolicy{}}} {
		if current, deployed := members(pair[0]), members(pair[1]); !slices.Equal(current, deployed) {
			t.Errorf("%s policy members changed:\n current  %v\n deployed %v", name, current, deployed)
		}
	}
}
