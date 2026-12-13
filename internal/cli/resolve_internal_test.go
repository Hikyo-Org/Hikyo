package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

func TestTargetingFlagsCarryContextAndFlagSuppliedDimensions(t *testing.T) {
	resolved := Resolved{
		Values: map[Dimension]string{
			DimInstance: "inst_one",
			DimOrg:      "org_one",
			DimProject:  "prj_one",
			DimEnv:      "env_one",
		},
		Sources: map[Dimension]Source{
			DimInstance: SourceContext,
			DimOrg:      SourceContext,
			DimProject:  SourceContext,
			DimEnv:      SourceFlag,
		},
		ContextName: "ctx",
	}
	want := " --context ctx --env env_one"
	if got := resolved.targetingFlags(); got != want {
		t.Fatalf("targetingFlags = %q, want %q", got, want)
	}
}

func TestTargetingFlagsLeavesShellAndPinFileDimensionsToReResolve(t *testing.T) {
	resolved := Resolved{
		Values: map[Dimension]string{
			DimInstance: "inst_one",
			DimEnv:      "env_one",
		},
		Sources: map[Dimension]Source{
			DimInstance: SourceEnv,
			DimEnv:      SourcePinFile,
		},
	}
	if got := resolved.targetingFlags(); got != "" {
		t.Fatalf("targetingFlags = %q, want empty", got)
	}
}

func TestTargetingFlagsCarriesConfigFoldedDimensions(t *testing.T) {
	resolved := Resolved{
		Values:  map[Dimension]string{DimEnv: "env_one"},
		Sources: map[Dimension]Source{DimEnv: SourceConfig},
	}
	if got := resolved.targetingFlags(); got != " --env env_one" {
		t.Fatalf("targetingFlags = %q, want %q", got, " --env env_one")
	}
}

func TestTargetingFlagsShellQuotesSpacesAndMetacharacters(t *testing.T) {
	r := Resolved{
		ContextName: "team dev",
		Values: map[Dimension]string{
			DimInstance: "prod'1",
			DimOrg:      "acme",
			DimProject:  "web app",
			DimEnv:      "staging",
		},
		Sources: map[Dimension]Source{
			DimInstance: SourceFlag,
			DimOrg:      SourceFlag,
			DimProject:  Source("hikyo-compose.yaml"),
			DimEnv:      SourceEnv,
		},
	}
	got := r.targetingFlags()
	want := " --context 'team dev' --instance 'prod'\"'\"'1' --org acme --project 'web app'"
	if got != want {
		t.Fatalf("targetingFlags() = %q, want %q", got, want)
	}
}

func TestTrustStorePutRecoveryGuidance(t *testing.T) {
	dir := t.TempDir()
	store := &TrustStore{dir: dir}
	orig := TrustEntry{
		Name:       "prod",
		Origin:     "https://example.test",
		TLSMode:    TLSModeSPKI,
		SPKIPin:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=",
		TLSProfile: TLSProfile(tlspolicy.ProfileCompat),
	}
	if err := store.Put(orig); err != nil {
		t.Fatalf("initial Put failed: %v", err)
	}
	offered := TrustEntry{
		Name:       "prod",
		Origin:     "https://example.test",
		TLSMode:    TLSModeSPKI,
		SPKIPin:    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb=",
		TLSProfile: TLSProfile(tlspolicy.ProfileCompat),
	}
	err := store.Put(offered)
	if err == nil {
		t.Fatal("expected refusal for changed SPKI pin")
	}
	wantCmd := "hikyo login https://example.test --tls-mode spki --name prod"
	if !strings.Contains(err.Error(), wantCmd) {
		t.Fatalf("expected recovery command %q in %q", wantCmd, err.Error())
	}

	sockDir := filepath.Join(t.TempDir(), "hikyo cli")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("mkdir sockDir: %v", err)
	}
	sockA := filepath.Join(sockDir, "a.sock")
	sockB := filepath.Join(sockDir, "cli socket.sock")
	sockOrig := TrustEntry{
		Name:       "local-dev",
		Origin:     "http://127.0.0.1:8080",
		CLISocket:  sockA,
		TLSProfile: TLSProfile(tlspolicy.ProfileCompat),
	}
	if err := store.Put(sockOrig); err != nil {
		t.Fatalf("initial socket Put failed: %v", err)
	}
	sockOffered := sockOrig
	sockOffered.CLISocket = sockB
	err = store.Put(sockOffered)
	if err == nil {
		t.Fatal("expected refusal for changed CLI socket")
	}
	wantSockCmd := "hikyo login http://127.0.0.1:8080 --socket " + shellQuote(sockB) + " --name local-dev"
	if !strings.Contains(err.Error(), wantSockCmd) {
		t.Fatalf("expected socket recovery command %q in %q", wantSockCmd, err.Error())
	}

	strictDir := t.TempDir()
	strictStore := &TrustStore{dir: strictDir}
	strictOrig := TrustEntry{
		Name:       "strict-prod",
		Origin:     "https://strict.test",
		TLSMode:    TLSModeSPKI,
		SPKIPin:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=",
		TLSProfile: TLSProfile(tlspolicy.ProfileStrict),
	}
	if err := strictStore.Put(strictOrig); err != nil {
		t.Fatalf("initial strict Put failed: %v", err)
	}
	strictOffered := strictOrig
	strictOffered.SPKIPin = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb="
	err = strictStore.Put(strictOffered)
	if err == nil {
		t.Fatal("expected refusal for changed strict SPKI pin")
	}
	if !strings.Contains(err.Error(), "tls_profile: strict") || strings.Contains(err.Error(), "hikyo login ") {
		t.Fatalf("expected strict trust-bundle guidance without interactive login in %q", err.Error())
	}
}
