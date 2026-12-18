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

// checkpointOrigin returns the origin line of the bundle's checkpoint.
func checkpointOrigin(t *testing.T, signature []byte) string {
	t.Helper()
	var bundle struct {
		VerificationMaterial struct {
			TlogEntries []struct {
				InclusionProof struct {
					Checkpoint struct {
						Envelope string `json:"envelope"`
					} `json:"checkpoint"`
				} `json:"inclusionProof"`
			} `json:"tlogEntries"`
		} `json:"verificationMaterial"`
	}
	if err := json.Unmarshal(signature, &bundle); err != nil {
		t.Fatal(err)
	}
	if len(bundle.VerificationMaterial.TlogEntries) != 1 {
		t.Fatalf("bundle has %d log entries", len(bundle.VerificationMaterial.TlogEntries))
	}
	origin, _, _ := strings.Cut(bundle.VerificationMaterial.TlogEntries[0].InclusionProof.Checkpoint.Envelope, "\n")
	return origin
}

// Published v1.0.0 and v1.1.0 binaries compare the checkpoint origin of every
// stable release exactly against main's stable policy (v1.1.0 nightly.go:293),
// including their own release on unattended start, image swap and rollback.
// While v1.x is supported the committed stable policy stays on the frozen shard
// those releases were logged on (the stable-workflow-signing ADR, Rekor shard
// rotation amendment). Main's verifier accepts them under a policy pinned to any shard.
func TestPublishedStableBundlesSurviveRotation(t *testing.T) {
	policy, root := committedStablePolicy(t), committedTrust(t, "stable-trusted-root.json")
	if releaseidentity.Hash(root) != policy.TrustedRootSHA256 {
		t.Fatal("the committed trusted root does not match the stable policy")
	}
	if policy.CheckpointOrigin != frozenShard {
		t.Fatalf("the stable policy pins %q; v1.x binaries would refuse their own %q releases", policy.CheckpointOrigin, frozenShard)
	}
	var metadata Metadata
	if err := decodeDocument(committedTrust(t, "metadata.json"), &metadata); err != nil {
		t.Fatal(err)
	}
	rotated := policy
	rotated.CheckpointOrigin = currentShard
	otherLog := policy
	otherLog.RekorLogID = releaseidentity.Hash([]byte("other log"))
	for _, tag := range publishedTags {
		manifest, signature, commit := publishedBundle(t, tag)
		if !slices.ContainsFunc(metadata.Releases, func(release Release) bool {
			return "v"+release.Version == tag && release.ManifestSHA256 == string(releaseidentity.Hash(manifest))
		}) {
			t.Errorf("%s test manifest is not the published one listed in the committed metadata", tag)
		}
		if got := checkpointOrigin(t, signature); got != frozenShard {
			t.Fatalf("%s checkpoint origin is %q, want the frozen shard", tag, got)
		}
		if err := policy.verify(root, signature, manifest, commit, tag); err != nil {
			t.Errorf("%s under the committed stable policy: %v", tag, err)
		}
		if err := rotated.verify(root, signature, manifest, commit, tag); err != nil {
			t.Errorf("%s under a stable policy pinned to the current shard: %v", tag, err)
		}
		// Refused by the log ID comparison, before any origin is considered.
		if err := otherLog.verify(root, signature, manifest, commit, tag); err == nil || !strings.Contains(err.Error(), "checkpoint identity") {
			t.Errorf("%s under a policy pinned to another log: %v", tag, err)
		}
	}
}

// v1.x binaries also authenticate main's metadata and catalog with the stable
// policy's exact origin. Workflow signatures there must come from that shard;
// since the 2026-12-11 rotation they cannot, so those documents are
// recovery-signed and stable releases signed with the primary key.
func TestCommittedTrustSignaturesStayOnTheStablePolicyShard(t *testing.T) {
	policy := committedStablePolicy(t)
	var metadata Metadata
	if err := decodeDocument(committedTrust(t, "metadata.json"), &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Event.SignedBy != StableWorkflowSigner {
		return
	}
	for _, name := range []string{"metadata", "catalog"} {
		if origin := checkpointOrigin(t, committedTrust(t, name+".sigstore.json")); origin != policy.CheckpointOrigin {
			t.Errorf("workflow-signed %s.json was logged on %q but v1.x pins %q: recovery-sign it and sign the release with the primary key", name, origin, policy.CheckpointOrigin)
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

// It simulates v1.x decoding with today's DecodeStrict; v1.x used encoding/json
// v1 with DisallowUnknownFields, which refuses the same unknown members.
func TestPoliciesStayReadableByDeployedBinaries(t *testing.T) {
	// v1.0.0 and v1.1.0 refuse unknown members, duplicates and trailing content,
	// as DecodeStrict does.
	for name, test := range map[string]struct {
		raw      []byte
		current  interface{ Validate() error }
		deployed any
	}{
		"stable":  {committedTrust(t, "stable-policy.json"), &StablePolicy{}, &deployedStablePolicy{}},
		"nightly": {committedTrust(t, "nightly/policy.json"), &NightlyPolicy{}, &deployedNightlyPolicy{}},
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
