package isolation

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/adapter/awssm"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// External AWS Secrets Manager coverage (#158). Both tests skip locally and
// fail when their REQUIRED switch is set (HIKYO_TEST_AWS_EMULATOR_REQUIRED,
// HIKYO_TEST_AWS_REAL_REQUIRED), so a CI job that is meant to run one cannot
// pass vacuously. CI runs the lifecycle leg against a digest-pinned moto
// started by scripts/ci/start-aws-emulator.sh, and the acceptance leg against
// a digest-pinned Floci with IAM enforcement on, started by
// scripts/ci/start-floci-emulator.sh (HIKYO_TEST_FLOCI_*). Floci cannot run
// the product's create flow yet (docs/testing/aws-acceptance-matrix.md).
//
//   - TestAWSSecretsManagerEmulatorLifecycle runs against an AWS-compatible
//     emulator (moto in CI) on an HTTPS endpoint. The
//     acceptance test (aws_emulator_acceptance_test.go) reads the same
//     variables under the HIKYO_TEST_FLOCI_ prefix:
//     HIKYO_TEST_AWS_ENDPOINT, HIKYO_TEST_AWS_ACCOUNT (required with the
//     endpoint; a non-zero 12-digit account, because LocalStack's default
//     000000000000 parses to 0 and is refused as a destination id),
//     HIKYO_TEST_AWS_REGION (default us-east-1),
//     HIKYO_TEST_AWS_ALLOWED_CIDR for a private address, and
//     HIKYO_TEST_AWS_CA_FILE for a private certificate.
//   - Real AWS coverage uses a separately authorized sandbox manifest and
//     protected credential files. See aws_real_fixture_test.go and
//     docs/testing/aws-sandbox.md. The real path never borrows the emulator's
//     combined writer/oracle/cleanup identity.
//
// The adapter itself never reads a value; only the oracle below does, and it
// lives in test code outside the production package's closure scan.

type externalAWS struct {
	origin, account, region string
	creds                   aws.Credentials
	allowed                 []netip.Prefix
	roots                   *x509.CertPool
}

func requireExternalAWS(t *testing.T, required, missing string) {
	t.Helper()
	if os.Getenv(required) != "" {
		t.Fatalf("%s is set but %s is not", required, missing)
	}
	t.Skipf("set %s for external AWS Secrets Manager coverage", missing)
}

func TestAWSSecretsManagerEmulatorLifecycle(t *testing.T) {
	t.Parallel()
	emulator := loadAWSEmulatorEnv(t, "HIKYO_TEST_AWS", "HIKYO_TEST_AWS_EMULATOR_REQUIRED")
	env := externalAWS{
		origin: emulator.endpoint, account: emulator.account, region: emulator.region,
		creds:   aws.Credentials{AccessKeyID: "AKIAHIKYOEMULATOR001", SecretAccessKey: "emulator-secret"},
		allowed: emulator.allowed, roots: emulator.roots,
	}
	runExternalAWSLifecycle(t, env)
	runExternalAWSConcurrentWrites(t, env)
	runExternalAWSReplacementRace(t, env)
	runExternalAWSAdoptionReplay(t, env)
}

// awsEmulatorEnv is the shared HIKYO_TEST_AWS_* contract of both emulator tests.
type awsEmulatorEnv struct {
	endpoint, account, region, caFile, allowedCIDR string
	allowed                                        []netip.Prefix
	roots                                          *x509.CertPool
}

// loadAWSEmulatorEnv reads <prefix>_ENDPOINT, _ACCOUNT, _REGION, _ALLOWED_CIDR
// and _CA_FILE; the required switch makes a missing endpoint fatal.
func loadAWSEmulatorEnv(t *testing.T, vp, required string) awsEmulatorEnv {
	t.Helper()
	endpoint := os.Getenv(vp + "_ENDPOINT")
	if endpoint == "" {
		requireExternalAWS(t, required, vp+"_ENDPOINT")
	}
	account := os.Getenv(vp + "_ACCOUNT")
	if account == "" {
		t.Fatal(vp + "_ENDPOINT is set but " + vp + "_ACCOUNT is not; configure the emulator with a non-zero 12-digit account (000000000000 is refused as a destination id)")
	}
	env := awsEmulatorEnv{endpoint: strings.TrimSuffix(endpoint, "/"), account: account, region: envOr(vp+"_REGION", "us-east-1"),
		caFile: os.Getenv(vp + "_CA_FILE"), allowedCIDR: os.Getenv(vp + "_ALLOWED_CIDR")}
	if env.allowedCIDR != "" {
		p, err := netip.ParsePrefix(env.allowedCIDR)
		if err != nil {
			t.Fatal(vp + "_ALLOWED_CIDR is not a CIDR prefix")
		}
		env.allowed = append(env.allowed, p)
	}
	if env.caFile != "" {
		pem, err := os.ReadFile(env.caFile)
		if err != nil {
			t.Fatal(err)
		}
		env.roots = x509.NewCertPool()
		if !env.roots.AppendCertsFromPEM(pem) {
			t.Fatal(vp + "_CA_FILE holds no certificate")
		}
	}
	return env
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func runExternalAWSLifecycle(t *testing.T, env externalAWS) {
	t.Helper()
	descriptor, err := json.Marshal(awssm.Descriptor{Mode: awssm.AuthStatic, Region: env.region, AccessKeyID: env.creds.AccessKeyID, SecretKey: env.creds.SecretAccessKey, SessionToken: env.creds.SessionToken}, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	client, err := awssm.NewClient(awssm.ClientConfig{Origin: env.origin, Credential: string(descriptor), AllowedCIDRs: env.allowed, STSAllowedCIDRs: env.allowed, RootCAs: env.roots, Deadline: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Forget)
	module := &awssm.Module{API: client}
	run := strings.ToLower(strconv.FormatInt(time.Now().UnixNano(), 36))
	path := "hikyo-e2e-" + run + "/"
	gate := func(context.Context) error { return nil }

	perKey := adapter.Destination{Kind: adapter.PerKey, Owner: env.account, Name: path}
	connection, err := module.TestConnection(t.Context(), adapter.ConnectionRequest{Destination: perKey, Gate: gate})
	if err != nil {
		t.Fatalf("test connection: %v", err)
	}
	perKey.NumericID = connection.DestinationID
	jsonObject := adapter.Destination{Kind: adapter.JSONObject, Owner: env.account, Name: path + "document", NumericID: connection.DestinationID}
	value := "external e2e\nline two é " + run
	manifest := []adapter.ManifestEntry{{KeyID: "key_e2e", CanonicalName: "TOKEN", Classification: adapter.SecretClassification, Value: value}}
	targets := []adapter.Target{
		{ID: "tgt_e2e_keys_" + run, Environment: "external", Generation: 1, Destination: perKey, NamePrefix: "APP_"},
		{ID: "tgt_e2e_json_" + run, Environment: "external", Generation: 1, Destination: jsonObject},
	}
	owned := []string{path + "APP_TOKEN", path + "document"}
	t.Cleanup(func() {
		// Cleanup may not wait for the recovery window: the harness alone
		// force-deletes its own run-scoped names.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, name := range owned {
			if err := externalAWSCall(ctx, env, "DeleteSecret", map[string]any{"SecretId": name, "ForceDeleteWithoutRecovery": true}, nil); err != nil && !realAWSCode(err, "ResourceNotFoundException") {
				t.Errorf("force-delete %s: %v", name, err)
			}
		}
	})
	journals := []*forgejoLifecycleJournal{newForgejoLifecycleJournal(), newForgejoLifecycleJournal()}
	for i, target := range targets {
		for attempt := range 2 {
			// The second attempt is a replay of the same job: one version.
			if _, err := module.Sync(t.Context(), adapter.SyncRequest{Target: target, Manifest: manifest, Ledger: journals[i].ledger(), JobID: "job_e2e_" + run}, journals[i]); err != nil {
				t.Fatalf("sync %s attempt %d: %v", target.ID, attempt, err)
			}
		}
	}
	oracle := map[string]string{}
	for _, name := range owned {
		var out struct {
			SecretString string `json:"SecretString"`
		}
		if err := externalAWSCall(t.Context(), env, "GetSecretValue", map[string]string{"SecretId": name, "VersionStage": "AWSCURRENT"}, &out); err != nil {
			t.Fatalf("oracle read %s: %v", name, err)
		}
		oracle[name] = out.SecretString
		meta, err := client.DescribeSecret(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if len(meta.Stages) != 1 || meta.Tags[adapter.SentinelName] == "" {
			t.Fatalf("%s after replay: stages %v tags %v, want one tagged version", name, meta.Stages, meta.Tags)
		}
	}
	if oracle[owned[0]] != value {
		t.Fatalf("per-key value = %q", oracle[owned[0]])
	}
	var document map[string]string
	if err := json.Unmarshal([]byte(oracle[owned[1]]), &document); err != nil || document["TOKEN"] != value {
		t.Fatalf("json-object document = %q (%v)", oracle[owned[1]], err)
	}
	// A console edit moves only AWSCURRENT. The provider's own staging
	// semantics must leave HIKYO_CURRENT behind so the next job refuses.
	external := map[string]any{"SecretId": owned[0], "SecretString": "edited outside Hikyo", "ClientRequestToken": strings.Repeat("e", 32) + run}
	if err := externalAWSCall(t.Context(), env, "PutSecretValue", external, nil); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	if _, err := module.Sync(t.Context(), adapter.SyncRequest{Target: targets[0], Manifest: manifest, Ledger: journals[0].ledger(), JobID: "job_e2e_second_" + run}, journals[0]); !errors.Is(err, adapter.ErrConflict) {
		t.Fatalf("sync after external edit = %v, want conflict", err)
	}
	var edited struct {
		SecretString string `json:"SecretString"`
	}
	if err := externalAWSCall(t.Context(), env, "GetSecretValue", map[string]string{"SecretId": owned[0], "VersionStage": "AWSCURRENT"}, &edited); err != nil || edited.SecretString != "edited outside Hikyo" {
		t.Fatalf("external edit was overwritten: %q %v", edited.SecretString, err)
	}
	for i, target := range targets {
		if _, err := module.Sync(t.Context(), adapter.SyncRequest{Target: target, Ledger: journals[i].ledger(), Teardown: true, JobID: "job_e2e_teardown_" + run}, journals[i]); err != nil {
			t.Fatalf("teardown %s: %v", target.ID, err)
		}
	}
	for _, name := range owned {
		meta, err := client.DescribeSecret(t.Context(), name)
		if err != nil || !meta.Deleted {
			t.Fatalf("%s after teardown: deleted=%v err=%v, want scheduled deletion", name, meta.Deleted, err)
		}
	}
	// Recreate inside the recovery window: the name still exists, scheduled
	// for deletion and tagged for this target, so the next job must restore it
	// rather than create it. Emulators diverge from AWS here, which is why the
	// real smoke shares this step.
	recreated := "recreated after teardown " + run
	manifest[0].Value = recreated
	if _, err := module.Sync(t.Context(), adapter.SyncRequest{Target: targets[1], Manifest: manifest, JobID: "job_e2e_recreate_" + run}, newForgejoLifecycleJournal()); err != nil {
		t.Fatalf("recreate %s: %v", targets[1].ID, err)
	}
	meta, err := client.DescribeSecret(t.Context(), owned[1])
	if err != nil || meta.Deleted || meta.Tags[adapter.SentinelName] != targets[1].ID {
		t.Fatalf("%s after recreate: deleted=%v tags=%v err=%v, want restored and owned", owned[1], meta.Deleted, meta.Tags, err)
	}
	var restored struct {
		SecretString string `json:"SecretString"`
	}
	// Explicitly select AWSCURRENT: AWS defaults to it, but pinned Moto's
	// cached default version is not updated by UpdateSecretVersionStage.
	if err := externalAWSCall(t.Context(), env, "GetSecretValue", map[string]string{"SecretId": owned[1], "VersionStage": "AWSCURRENT"}, &restored); err != nil {
		t.Fatalf("oracle read after recreate: %v", err)
	}
	if err := json.Unmarshal([]byte(restored.SecretString), &document); err != nil || document["TOKEN"] != recreated {
		t.Fatalf("recreated document = %q (%v)", restored.SecretString, err)
	}
}

// externalAWSWriteRaceAPI interleaves an actual provider write in the two
// read/write gaps. Embedding the closed adapter API keeps the test oracle's
// unrestricted call path outside the production adapter.
type externalAWSWriteRaceAPI struct {
	awssm.API
	env       externalAWS
	beforePut bool
}

func (api *externalAWSWriteRaceAPI) PutSecretValue(ctx context.Context, name, token, value string) error {
	writeExternal := func() error {
		return externalAWSCall(ctx, api.env, "PutSecretValue", map[string]string{
			"SecretId": name, "SecretString": "external concurrent value", "ClientRequestToken": strings.Repeat("d", 64),
		}, nil)
	}
	if api.beforePut {
		if err := writeExternal(); err != nil {
			return err
		}
	}
	if err := api.API.PutSecretValue(ctx, name, token, value); err != nil {
		return err
	}
	if !api.beforePut {
		return writeExternal()
	}
	return nil
}

func runExternalAWSConcurrentWrites(t *testing.T, env externalAWS) {
	t.Helper()
	for _, existing := range []bool{false, true} {
		for _, beforePut := range []bool{false, true} {
			t.Run(fmt.Sprintf("concurrent/existing=%v/before-put=%v", existing, beforePut), func(t *testing.T) {
				descriptor, err := json.Marshal(awssm.Descriptor{Mode: awssm.AuthStatic, Region: env.region, AccessKeyID: env.creds.AccessKeyID, SecretKey: env.creds.SecretAccessKey, SessionToken: env.creds.SessionToken}, jsonwire.Stable)
				if err != nil {
					t.Fatal(err)
				}
				client, err := awssm.NewClient(awssm.ClientConfig{Origin: env.origin, Credential: string(descriptor), AllowedCIDRs: env.allowed, STSAllowedCIDRs: env.allowed, RootCAs: env.roots, Deadline: 15 * time.Second})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(client.Forget)
				module := &awssm.Module{API: client}
				run := strings.ToLower(strconv.FormatInt(time.Now().UnixNano(), 36))
				name := "hikyo-e2e-" + run + "/concurrent"
				destination := adapter.Destination{Kind: adapter.JSONObject, Owner: env.account, Name: name}
				connection, err := module.TestConnection(t.Context(), adapter.ConnectionRequest{Destination: destination, Gate: func(context.Context) error { return nil }})
				if err != nil {
					t.Fatal(err)
				}
				destination.NumericID = connection.DestinationID
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					if err := externalAWSCall(ctx, env, "DeleteSecret", map[string]any{"SecretId": name, "ForceDeleteWithoutRecovery": true}, nil); err != nil {
						t.Errorf("force-delete %s: %v", name, err)
					}
				})
				journal := newForgejoLifecycleJournal()
				req := adapter.SyncRequest{Target: adapter.Target{ID: "tgt_concurrent_" + run, Environment: "external", Generation: 1, Destination: destination}, Manifest: []adapter.ManifestEntry{{KeyID: "key_e2e", CanonicalName: "TOKEN", Classification: adapter.SecretClassification, Value: "Hikyo value"}}, JobID: "initial_" + run}
				previousVersion := ""
				if existing {
					if _, err := module.Sync(t.Context(), req, journal); err != nil {
						t.Fatal(err)
					}
					meta, err := client.DescribeSecret(t.Context(), name)
					if err != nil {
						t.Fatal(err)
					}
					previousVersion = meta.Tags[awssm.VersionTag]
				}
				req.Ledger, req.JobID = journal.ledger(), "race_"+run
				module.API = &externalAWSWriteRaceAPI{API: client, env: env, beforePut: beforePut}
				if _, err := module.Sync(t.Context(), req, journal); !errors.Is(err, adapter.ErrConflict) {
					t.Fatalf("concurrent write = %v, want conflict", err)
				}
				var current struct{ SecretString string }
				if err := externalAWSCall(t.Context(), env, "GetSecretValue", map[string]string{"SecretId": name, "VersionStage": "AWSCURRENT"}, &current); err != nil || current.SecretString != "external concurrent value" {
					t.Fatalf("foreign value overwritten: value=%q err=%v", current.SecretString, err)
				}
				meta, err := client.DescribeSecret(t.Context(), name)
				if err != nil || meta.Tags[awssm.VersionTag] != previousVersion {
					t.Fatalf("refusal advanced ownership: previous=%q tags=%v err=%v", previousVersion, meta.Tags, err)
				}
				currentVersion := ""
				for version, stages := range meta.Stages {
					if slices.Contains(stages, "AWSCURRENT") {
						currentVersion = version
					}
				}
				if currentVersion == "" {
					t.Fatal("provider has no current version to consent to")
				}
				if err := client.TagSecret(t.Context(), name, map[string]string{awssm.VersionTag: currentVersion}); err != nil {
					t.Fatal(err)
				}
				module.API = client
				req.Ledger, req.JobID = journal.ledger(), "consented_"+run
				if _, err := module.Sync(t.Context(), req, journal); err != nil {
					t.Fatalf("version-bound consent failed: %v", err)
				}
				if err := externalAWSCall(t.Context(), env, "GetSecretValue", map[string]string{"SecretId": name, "VersionStage": "AWSCURRENT"}, &current); err != nil || current.SecretString != `{"TOKEN":"Hikyo value"}` {
					t.Fatalf("consented value = %q err=%v", current.SecretString, err)
				}
			})
		}
	}
}

type externalAWSReplacementRaceAPI struct {
	awssm.API
	env  externalAWS
	name string
}

func (api *externalAWSReplacementRaceAPI) PutSecretValue(ctx context.Context, secretID, token, value string) error {
	if err := externalAWSCall(ctx, api.env, "DeleteSecret", map[string]any{"SecretId": api.name, "ForceDeleteWithoutRecovery": true}, nil); err != nil {
		return err
	}
	if err := externalAWSCall(ctx, api.env, "CreateSecret", map[string]string{"Name": api.name}, nil); err != nil {
		return err
	}
	return api.API.PutSecretValue(ctx, secretID, token, value)
}

func runExternalAWSReplacementRace(t *testing.T, env externalAWS) {
	t.Helper()
	t.Run("empty-replacement-before-put", func(t *testing.T) {
		descriptor, err := json.Marshal(awssm.Descriptor{Mode: awssm.AuthStatic, Region: env.region, AccessKeyID: env.creds.AccessKeyID, SecretKey: env.creds.SecretAccessKey, SessionToken: env.creds.SessionToken}, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		client, err := awssm.NewClient(awssm.ClientConfig{Origin: env.origin, Credential: string(descriptor), AllowedCIDRs: env.allowed, STSAllowedCIDRs: env.allowed, RootCAs: env.roots, Deadline: 15 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Forget)
		module := &awssm.Module{API: client}
		run := strings.ToLower(strconv.FormatInt(time.Now().UnixNano(), 36))
		name := "hikyo-e2e-" + run + "/replacement"
		destination := adapter.Destination{Kind: adapter.JSONObject, Owner: env.account, Name: name}
		connection, err := module.TestConnection(t.Context(), adapter.ConnectionRequest{Destination: destination, Gate: func(context.Context) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		destination.NumericID = connection.DestinationID
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := externalAWSCall(ctx, env, "DeleteSecret", map[string]any{"SecretId": name, "ForceDeleteWithoutRecovery": true}, nil); err != nil {
				t.Errorf("force-delete %s: %v", name, err)
			}
		})
		journal := newForgejoLifecycleJournal()
		req := adapter.SyncRequest{Target: adapter.Target{ID: "tgt_replacement_" + run, Environment: "external", Generation: 1, Destination: destination}, Manifest: []adapter.ManifestEntry{{KeyID: "key_e2e", CanonicalName: "TOKEN", Classification: adapter.SecretClassification, Value: "Hikyo value"}}, JobID: "initial_" + run}
		if _, err := module.Sync(t.Context(), req, journal); err != nil {
			t.Fatal(err)
		}
		before, err := client.DescribeSecret(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		module.API = &externalAWSReplacementRaceAPI{API: client, env: env, name: name}
		req.Ledger, req.JobID = journal.ledger(), "replacement_"+run
		if _, err := module.Sync(t.Context(), req, journal); err == nil {
			t.Fatal("replacement race unexpectedly succeeded")
		}
		after, err := client.DescribeSecret(t.Context(), name)
		if err != nil || before.ARN == after.ARN {
			t.Fatalf("fixture did not replace resource identity: before=%q after=%q err=%v", before.ARN, after.ARN, err)
		}
		if len(after.Stages) != 0 {
			t.Fatalf("empty replacement received a plaintext value version: stages=%v", after.Stages)
		}
	})
}

type externalAWSInterruptedAdoptionAPI struct {
	awssm.API
	interruption string
	injected     bool
}

func (api *externalAWSInterruptedAdoptionAPI) PutSecretValue(ctx context.Context, id, token, value string) error {
	if err := api.API.PutSecretValue(ctx, id, token, value); err != nil {
		return err
	}
	if !api.injected && api.interruption == "lost-put-response" {
		api.injected = true
		return errors.New("connection closed after provider accepted staged value")
	}
	return nil
}

func (api *externalAWSInterruptedAdoptionAPI) UpdateSecretVersionStage(ctx context.Context, id, stage, moveTo, removeFrom string) error {
	if !api.injected && api.interruption == "pre-promotion-cancellation" && stage == "AWSCURRENT" {
		api.injected = true
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		// Invoke the real signed client with a canceled request, after the
		// provider already accepted staging but before promotion can land.
		return api.API.UpdateSecretVersionStage(canceled, id, stage, moveTo, removeFrom)
	}
	return api.API.UpdateSecretVersionStage(ctx, id, stage, moveTo, removeFrom)
}

func runExternalAWSAdoptionReplay(t *testing.T, env externalAWS) {
	t.Helper()
	for _, interruption := range []string{"lost-put-response", "pre-promotion-cancellation"} {
		for _, foreign := range []bool{false, true} {
			t.Run(fmt.Sprintf("adoption/%s/foreign=%v", interruption, foreign), func(t *testing.T) {
				descriptor, err := json.Marshal(awssm.Descriptor{Mode: awssm.AuthStatic, Region: env.region, AccessKeyID: env.creds.AccessKeyID, SecretKey: env.creds.SecretAccessKey, SessionToken: env.creds.SessionToken}, jsonwire.Stable)
				if err != nil {
					t.Fatal(err)
				}
				client, err := awssm.NewClient(awssm.ClientConfig{Origin: env.origin, Credential: string(descriptor), AllowedCIDRs: env.allowed, STSAllowedCIDRs: env.allowed, RootCAs: env.roots, Deadline: 15 * time.Second})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(client.Forget)
				run := strings.ToLower(strconv.FormatInt(time.Now().UnixNano(), 36))
				name := "hikyo-e2e-" + run + "/adoption"
				if err := externalAWSCall(t.Context(), env, "CreateSecret", map[string]string{"Name": name, "SecretString": "approved legacy", "ClientRequestToken": strings.Repeat("c", 64)}, nil); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					if err := externalAWSCall(ctx, env, "DeleteSecret", map[string]any{"SecretId": name, "ForceDeleteWithoutRecovery": true}, nil); err != nil {
						t.Errorf("force-delete %s: %v", name, err)
					}
				})
				before, err := client.DescribeSecret(t.Context(), name)
				if err != nil {
					t.Fatal(err)
				}
				journal := newForgejoLifecycleJournal()
				journal.states[forgejoLifecycleEffectKey(adapter.Effect{Surface: adapter.Secret, EffectiveName: name})] = adapter.Owned
				req := adapter.SyncRequest{Target: adapter.Target{ID: "tgt_adoption_" + run, Environment: "external", Generation: 1, Destination: adapter.Destination{Kind: adapter.JSONObject, Owner: env.account, Name: name}}, Manifest: []adapter.ManifestEntry{{KeyID: "key_e2e", CanonicalName: "TOKEN", Classification: adapter.SecretClassification, Value: "Hikyo value"}}, Ledger: journal.ledger(), JobID: "adoption_" + run}
				req.Ledger[0].AdoptionPending = true
				planned, err := (&awssm.Module{API: client}).Plan(t.Context(), adapter.PlanRequest{Target: req.Target, Manifest: req.Manifest, Gate: func(context.Context) error { return nil }})
				if err != nil || len(planned.Changes) != 1 || planned.Changes[0].ObservedProviderWitness == "" {
					t.Fatal("adoption fixture has no reviewed resource/version witness")
				}
				req.Ledger[0].AdoptionWitness = planned.Changes[0].ObservedProviderWitness
				module := &awssm.Module{API: &externalAWSInterruptedAdoptionAPI{API: client, interruption: interruption}}
				if _, err := module.Sync(t.Context(), req, journal); !errors.Is(err, adapter.ErrIndeterminate) {
					t.Fatalf("interrupted adoption = %v, want indeterminate", err)
				}
				staged, err := client.DescribeSecret(t.Context(), name)
				if err != nil || len(staged.Stages) != 2 || staged.ARN != before.ARN || staged.Tags[awssm.VersionTag] != strings.Repeat("c", 64) {
					t.Fatalf("approved predecessor not durably retained: stages=%v tags=%v err=%v", staged.Stages, staged.Tags, err)
				}
				if foreign {
					if err := externalAWSCall(t.Context(), env, "PutSecretValue", map[string]string{"SecretId": name, "SecretString": "later external value", "ClientRequestToken": strings.Repeat("e", 64)}, nil); err != nil {
						t.Fatal(err)
					}
				}
				module.API, req.Ledger = client, journal.ledger()
				if req.Ledger[0].State != adapter.Dispatched || req.Ledger[0].AdoptionPending {
					t.Fatal("fixture did not lose pending adoption exposure after ambiguous staging")
				}
				_, err = module.Sync(t.Context(), req, journal)
				want := `{"TOKEN":"Hikyo value"}`
				if foreign {
					want = "later external value"
					if !errors.Is(err, adapter.ErrConflict) {
						t.Fatalf("foreign current was accepted: %v", err)
					}
				} else if err != nil {
					t.Fatalf("approved unchanged predecessor could not resume: %v", err)
				}
				var current struct{ SecretString string }
				if err := externalAWSCall(t.Context(), env, "GetSecretValue", map[string]string{"SecretId": name, "VersionStage": "AWSCURRENT"}, &current); err != nil || current.SecretString != want {
					t.Fatalf("replay current = %q, want %q: %v", current.SecretString, want, err)
				}
				if !foreign {
					settled, err := client.DescribeSecret(t.Context(), name)
					if err != nil || len(settled.Stages) != 2 || settled.ARN != before.ARN {
						t.Fatalf("replay duplicated a value/resource: stages=%v ARN=%q err=%v", settled.Stages, settled.ARN, err)
					}
				}
			})
		}
	}
}

// externalAWSCall owns the test-only signed oracle and cleanup transport.
// Real sandbox callers must first bind the actor, operation and recorded ARN.
// Errors retain typed codes but never provider bodies, values or credentials.
func externalAWSCall(ctx context.Context, env externalAWS, operation string, in, out any) error {
	body, err := json.Marshal(in, jsonwire.Stable)
	if err != nil {
		return errors.New("cannot encode AWS fixture request")
	}
	defer crypto.Zero(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(env.origin, "/")+"/", bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot build AWS fixture request")
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager."+operation)
	sum := sha256.Sum256(body)
	if err := v4.NewSigner().SignHTTP(ctx, env.creds, req, hex.EncodeToString(sum[:]), "secretsmanager", env.region, time.Now().UTC()); err != nil {
		return errors.New("cannot sign AWS fixture request")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: env.roots}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 15 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("AWS fixture transport failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	defer crypto.Zero(raw)
	if err != nil || len(raw) > 1<<20 {
		return errors.New("AWS fixture response unreadable or too large")
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Type     string `json:"__type"`
			Message  string `json:"message"`
			MessageC string `json:"Message"`
		}
		if err := json.Unmarshal(raw, &e); err != nil || e.Type == "" {
			e.Type = resp.Header.Get("X-Amzn-ErrorType")
		}
		code := e.Type
		if i := strings.LastIndex(code, "#"); i >= 0 {
			code = code[i+1:]
		}
		code, _, _ = strings.Cut(code, ":")
		failure := &realAWSResponseError{code: code, status: resp.StatusCode}
		if code == "AccessDeniedException" {
			failure.deny = classifyAWSDeny(cmp.Or(e.Message, e.MessageC))
		}
		return failure
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return errors.New("AWS fixture response invalid")
	}
	return nil
}
