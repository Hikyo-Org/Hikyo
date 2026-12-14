package releasetrust

import (
	"encoding/json/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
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

// publishedBundle returns a released manifest, its signature bundle and commit.
func publishedBundle(t *testing.T, tag string) (manifest, signature []byte, commit string) {
	t.Helper()
	directory := "testdata/stable-" + tag + "/"
	manifest, err := os.ReadFile(directory + "release-manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	signature, err = os.ReadFile(directory + "release-manifest.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	var claim struct {
		SourceCommit string `json:"source_commit"`
	}
	if err := json.Unmarshal(manifest, &claim); err != nil {
		t.Fatal(err)
	}
	return manifest, signature, claim.SourceCommit
}

var publishedTags = []string{"v1.0.0", "v1.1.0"}

// The published v1.0.0 and v1.1.0 manifests carry frozen-shard checkpoints and
// are verified against the current stable policy, whichever shard it names.
func TestPublishedStableBundlesSurviveRotation(t *testing.T) {
	policy, root := committedStablePolicy(t), committedTrust(t, "stable-trusted-root.json")
	for _, tag := range publishedTags {
		manifest, signature, commit := publishedBundle(t, tag)
		for _, origin := range []string{frozenShard, currentShard} {
			edited := policy.NightlyPolicy
			edited.CheckpointOrigin = origin
			if err := verifyWorkflowEnvelope(edited, root, signature, manifest, commit, "refs/tags/"+tag); err != nil {
				t.Errorf("%s under %s: %v", tag, origin, err)
			}
			// Refused by the log ID comparison, before any origin is considered.
			edited.RekorLogID = releaseidentity.Hash([]byte("other log"))
			if err := verifyWorkflowEnvelope(edited, root, signature, manifest, commit, "refs/tags/"+tag); err == nil || !strings.Contains(err.Error(), "checkpoint identity") {
				t.Errorf("%s under a policy pinned to another log: %v", tag, err)
			}
		}
	}
}

// With the matching log ID, only that log's compiled list admits a frozen
// shard. A list without it behaves like v1.0.0 and v1.1.0, which compare the
// policy origin alone: they refuse their own releases after the re-pin.
// Not parallel: it replaces the package list.
func TestFrozenShardNeedsTheCompiledListOfItsLog(t *testing.T) {
	policy, root := committedStablePolicy(t), committedTrust(t, "stable-trusted-root.json")
	compiled := retiredCheckpointOrigins
	t.Cleanup(func() { retiredCheckpointOrigins = compiled })
	for name, list := range map[string]map[releaseidentity.Digest][]string{
		"no list (deployed v1.x)": nil,
		"listed for another log":  {releaseidentity.Hash([]byte("other log")): {frozenShard}},
	} {
		retiredCheckpointOrigins = list
		for _, tag := range publishedTags {
			manifest, signature, commit := publishedBundle(t, tag)
			edited := policy.NightlyPolicy
			edited.CheckpointOrigin = currentShard
			if err := verifyWorkflowEnvelope(edited, root, signature, manifest, commit, "refs/tags/"+tag); err == nil || !strings.Contains(err.Error(), "checkpoint identity") {
				t.Errorf("%s, %s: re-pinned policy: %v", tag, name, err)
			}
			edited.CheckpointOrigin = frozenShard
			if err := verifyWorkflowEnvelope(edited, root, signature, manifest, commit, "refs/tags/"+tag); err != nil {
				t.Errorf("%s, %s: frozen policy: %v", tag, name, err)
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

// repinnedStablePolicy applies the signing step's edit to the committed bytes:
// the new shard and the re-pinned nightly policy digest.
func repinnedStablePolicy(t *testing.T) []byte {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(committedTrust(t, "stable-policy.json"), &document); err != nil {
		t.Fatal(err)
	}
	nightly := string(releaseidentity.Hash(committedTrust(t, "nightly/policy.json")))
	listed, ok := document["nightly_policies"].([]any)
	if !ok {
		t.Fatal("stable policy lists no nightly policies")
	}
	if !slices.Contains(listed, any(nightly)) {
		document["nightly_policies"] = append(listed, nightly)
	}
	document["checkpoint_origin"] = currentShard
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPoliciesStayReadableByDeployedBinaries(t *testing.T) {
	// v1.0.0 and v1.1.0 refuse unknown members, duplicates and trailing content,
	// as DecodeStrict does.
	for name, test := range map[string]struct {
		raw      []byte
		current  interface{ Validate() error }
		deployed any
	}{
		"stable":           {committedTrust(t, "stable-policy.json"), &StablePolicy{}, &deployedStablePolicy{}},
		"re-pinned stable": {repinnedStablePolicy(t), &StablePolicy{}, &deployedStablePolicy{}},
		"nightly":          {committedTrust(t, "nightly/policy.json"), &NightlyPolicy{}, &deployedNightlyPolicy{}},
	} {
		if err := definitions.DecodeStrict(test.raw, test.deployed); err != nil {
			t.Errorf("%s: deployed shape: %v", name, err)
		}
		if err := definitions.DecodeStrict(test.raw, test.current); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if err := test.current.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A new member would reach main only once a policy used it, so compare the
	// current Go shapes too: member names and wire types.
	var wireType func(reflect.Type) string
	wireType = func(value reflect.Type) string {
		switch value.Kind() {
		case reflect.Pointer:
			return "*" + wireType(value.Elem())
		case reflect.Slice:
			return "[]" + wireType(value.Elem())
		default:
			return value.Kind().String()
		}
	}
	members := func(shape any) []string {
		var names []string
		for _, field := range reflect.VisibleFields(reflect.TypeOf(shape)) {
			if !field.Anonymous {
				names = append(names, field.Tag.Get("json")+" "+wireType(field.Type))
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
