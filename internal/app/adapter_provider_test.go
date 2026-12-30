package app

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/adapter/awssm"
	"github.com/Hikyo-Org/hikyo/internal/adapter/forgejo"
	"github.com/Hikyo-Org/hikyo/internal/adapter/githubactions"
	"github.com/Hikyo-Org/hikyo/internal/adapter/vaultkv"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

func TestAdapterModuleFactoryRegistryIsTotal(t *testing.T) {
	registry := deploymentProviderRegistry(nil, adapterProviderPolicy{})
	if len(registry) != len(adapter.SupportedProviders()) {
		t.Fatalf("registry entries = %d, supported providers = %d", len(registry), len(adapter.SupportedProviders()))
	}
	for _, provider := range adapter.SupportedProviders() {
		if registry[provider] == nil {
			t.Fatalf("provider %q has no construction entry", provider)
		}
	}
}

func TestAdapterModuleFactoryDispatchesCompiledInProviders(t *testing.T) {
	factory := newAdapterModuleFactory(nil, nil, adapterProviderPolicy{})
	forgejoLease, err := factory.Build(adapter.ForgejoProvider, adapter.Config{Origin: "https://forgejo.example"}, "scoped-token")
	if err != nil {
		t.Fatal(err)
	}
	defer forgejoLease.Release()
	if _, ok := forgejoLease.Module.(*forgejo.Module); !ok {
		t.Fatalf("forgejo module = %T", forgejoLease.Module)
	}

	githubLease, err := factory.Build(adapter.GitHubActionsProvider, adapter.Config{Origin: "https://api.github.com"}, "github_pat_fine")
	if err != nil {
		t.Fatal(err)
	}
	defer githubLease.Release()
	if _, ok := githubLease.Module.(*githubactions.Module); !ok {
		t.Fatalf("github module = %T", githubLease.Module)
	}

	vaultLease, err := factory.Build(adapter.VaultKVProvider, adapter.Config{Origin: "https://vault.example:8200/team-a"}, "hvs.static")
	if err != nil {
		t.Fatal(err)
	}
	defer vaultLease.Release()
	if _, ok := vaultLease.Module.(*vaultkv.Module); !ok {
		t.Fatalf("vault module = %T", vaultLease.Module)
	}
	awsLease, err := factory.Build(adapter.AWSSecretsManagerProvider, adapter.Config{Origin: "https://secretsmanager.eu-west-1.amazonaws.com"}, `{"mode":"static","access_key_id":"AKIAHIKYOTEST0000001","secret_access_key":"fixture"}`)
	if err != nil {
		t.Fatal(err)
	}
	defer awsLease.Release()
	if _, ok := awsLease.Module.(*awssm.Module); !ok {
		t.Fatalf("aws module = %T", awsLease.Module)
	}
}

// Input a provider client refuses by shape is named with fixed text that never
// quotes it, so the API can answer 400 instead of an internal error (#2358).
func TestAdapterFactoryNamesInputRefusedByShape(t *testing.T) {
	const leak = "leak-me"
	factory := newAdapterModuleFactory(nil, nil, adapterProviderPolicy{})
	github := adapter.Config{Origin: "https://api.github.com"}
	cloudflare := adapter.Config{Origin: "https://api.cloudflare.com"}
	vault := adapter.Config{Origin: "https://vault.example:8200"}
	for name, c := range map[string]struct {
		provider   adapter.Provider
		config     adapter.Config
		credential string
	}{
		"github classic PAT":        {adapter.GitHubActionsProvider, github, "ghp_" + leak},
		"github other token":        {adapter.GitHubActionsProvider, github, leak},
		"cloudflare global key":     {adapter.CloudflareProvider, cloudflare, strings.Repeat("a", 37)},
		"cloudflare key pair":       {adapter.CloudflareProvider, cloudflare, leak + "@example.com:key"},
		"cloudflare other token":    {adapter.CloudflareProvider, cloudflare, leak},
		"vault token with a space":  {adapter.VaultKVProvider, vault, leak + " more"},
		"vault JSON":                {adapter.VaultKVProvider, vault, `{"token":"` + leak},
		"vault approle":             {adapter.VaultKVProvider, vault, `{"method":"approle","role_id":"` + leak + `"}`},
		"vault trust pin":           {adapter.VaultKVProvider, vault, `{"method":"token","token":"` + leak + `","spki_sha256":"short"}`},
		"gitlab pin":                {adapter.GitLabProvider, adapter.Config{Origin: "https://gitlab.example", SPKIPin: leak}, "glpat-fixture"},
		"gitlab CA bundle":          {adapter.GitLabProvider, adapter.Config{Origin: "https://gitlab.example", CABundlePEM: leak}, "glpat-fixture"},
		"gitlab oversize CA bundle": {adapter.GitLabProvider, adapter.Config{Origin: "https://gitlab.example", CABundlePEM: strings.Repeat(leak, 10_000)}, "glpat-fixture"},
	} {
		_, err := factory.Build(c.provider, c.config, c.credential)
		var input adapter.InputError
		if !errors.As(err, &input) || input.SafeDetail() == "" || strings.Contains(err.Error(), leak) {
			t.Errorf("%s: Build() = %v, want a fixed input refusal", name, err)
		}
	}
}

// The node operator's workload-identity opt-in is the only switch that lets
// an adapter borrow the server's AWS identity; the factory enforces it.
func TestAWSWorkloadIdentityFollowsNodePolicy(t *testing.T) {
	ambient := `{"mode":"ambient"}`
	origin := adapter.Config{Origin: "https://secretsmanager.eu-west-1.amazonaws.com"}
	_, err := newAdapterModuleFactory(nil, nil, adapterProviderPolicy{}).Build(adapter.AWSSecretsManagerProvider, origin, ambient)
	// A caller-correctable 400 on the API, and terminal (never retried) for
	// the outbox worker.
	if !errors.Is(err, awssm.ErrWorkloadIdentityDisabled) || !errors.Is(err, domain.ErrInvalid) || !errors.Is(err, adapter.ErrProviderAuth) {
		t.Fatalf("ambient without node opt-in = %v", err)
	}
	_, err = newAdapterModuleFactory(nil, nil, adapterProviderPolicy{}).Build(adapter.AWSSecretsManagerProvider, origin, `{"mode":"static","access_key_id":"short","secret_access_key":"fixture","region":"eu-west-1"}`)
	var detail interface{ SafeDetail() string }
	if !errors.Is(err, domain.ErrInvalid) || errors.Is(err, adapter.ErrProviderAuth) || !errors.As(err, &detail) || detail.SafeDetail() == "" {
		t.Fatalf("bad descriptor = %v", err)
	}
	lease, err := newAdapterModuleFactory(nil, nil, adapterProviderPolicy{awsWorkloadIdentity: true}).Build(adapter.AWSSecretsManagerProvider, origin, ambient)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
}

func TestAWSSTSUsesItsOwnExactOriginEgressPolicy(t *testing.T) {
	secretsPrefix := netip.MustParsePrefix("10.42.0.0/16")
	stsPrefix := netip.MustParsePrefix("10.84.0.0/16")
	var gotSecrets, gotSTS []netip.Prefix
	factory := &adapterModuleFactory{
		egressPolicy: map[string][]netip.Prefix{
			"https://secrets.internal.example": {secretsPrefix},
			"https://sts.internal.example":     {stsPrefix},
		},
		providers: map[adapter.Provider]providerConstructor{
			adapter.AWSSecretsManagerProvider: func(_ adapter.Config, _ string, allowed, stsAllowed []netip.Prefix) (adapter.Module, func(context.Context), error) {
				gotSecrets = append([]netip.Prefix(nil), allowed...)
				gotSTS = append([]netip.Prefix(nil), stsAllowed...)
				return stubProviderModule{}, nil, nil
			},
		},
	}
	descriptor := `{"mode":"static","region":"eu-west-1","sts_origin":"https://sts.internal.example","access_key_id":"AKIAHIKYOTEST0000001","secret_access_key":"fixture"}`
	lease, err := factory.Build(adapter.AWSSecretsManagerProvider, adapter.Config{Origin: "https://secrets.internal.example"}, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	if len(gotSecrets) != 1 || gotSecrets[0] != secretsPrefix || len(gotSTS) != 1 || gotSTS[0] != stsPrefix {
		t.Fatalf("secrets policy=%v STS policy=%v", gotSecrets, gotSTS)
	}
}

func TestAdapterModuleFactoryReleasesPartialConstructionOnce(t *testing.T) {
	wantErr := errors.New("partial construction")
	releases := 0
	factory := &adapterModuleFactory{
		providers: map[adapter.Provider]providerConstructor{
			adapter.ForgejoProvider: func(adapter.Config, string, []netip.Prefix, []netip.Prefix) (adapter.Module, func(context.Context), error) {
				return nil, func(context.Context) { releases++ }, wantErr
			},
		},
	}
	if _, err := factory.Build(adapter.ForgejoProvider, adapter.Config{Origin: "https://forgejo.example"}, "scoped-token"); !errors.Is(err, wantErr) {
		t.Fatalf("Build() = %v, want %v", err, wantErr)
	}
	if releases != 1 {
		t.Fatalf("partial construction releases = %d, want 1", releases)
	}
}

func TestAdapterModuleLeaseReleasesSuccessOnce(t *testing.T) {
	releases := 0
	factory := &adapterModuleFactory{
		providers: map[adapter.Provider]providerConstructor{
			adapter.ForgejoProvider: func(adapter.Config, string, []netip.Prefix, []netip.Prefix) (adapter.Module, func(context.Context), error) {
				return stubProviderModule{}, func(context.Context) { releases++ }, nil
			},
		},
	}
	lease, err := factory.Build(adapter.ForgejoProvider, adapter.Config{Origin: "https://forgejo.example"}, "scoped-token")
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	lease.Release()
	if releases != 1 {
		t.Fatalf("successful construction releases = %d, want 1", releases)
	}
}

func TestDeploymentModuleRefusesClassicGitHubPAT(t *testing.T) {
	_, err := newAdapterModuleFactory(nil, nil, adapterProviderPolicy{}).Build(adapter.GitHubActionsProvider, adapter.Config{Origin: "https://api.github.com"}, "ghp_classic")
	if err == nil || !strings.Contains(err.Error(), "classic") {
		t.Fatalf("deploymentModule() = %v, want named classic PAT refusal", err)
	}
}

func TestDeploymentModuleNeverInfersProviderFromCredential(t *testing.T) {
	_, err := newAdapterModuleFactory(nil, nil, adapterProviderPolicy{}).Build(adapter.Provider(""), adapter.Config{Origin: "https://api.github.com"}, "github_pat_fine")
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("deploymentModule() = %v, want missing persisted provider refusal", err)
	}
}

type stubProviderModule struct{}

func (stubProviderModule) ValidateConfig(adapter.Config) error { return nil }
func (stubProviderModule) TestConnection(context.Context, adapter.ConnectionRequest) (adapter.Connection, error) {
	return adapter.Connection{}, nil
}
func (stubProviderModule) Plan(context.Context, adapter.PlanRequest) (adapter.Plan, error) {
	return adapter.Plan{}, nil
}
func (stubProviderModule) Sync(context.Context, adapter.SyncRequest, adapter.Journal) (adapter.SyncResult, error) {
	return adapter.SyncResult{}, nil
}

func TestAdapterEgressOriginDropsProviderAPIPaths(t *testing.T) {
	cases := []struct {
		provider adapter.Provider
		origin   string
		want     string
	}{
		{adapter.VaultKVProvider, "https://vault.example:8200/team-a/child", "https://vault.example:8200"},
		{adapter.VaultKVProvider, "https://vault.example:8200", "https://vault.example:8200"},
		{adapter.GitHubActionsProvider, "https://ghes.example/api/v3", "https://ghes.example"},
		{adapter.GitLabProvider, "https://gitlab.example/gitlab/api/v4", "https://gitlab.example"},
		{adapter.ForgejoProvider, "https://forgejo.example", "https://forgejo.example"},
	}
	for _, tc := range cases {
		if got := egressOrigin(tc.provider, tc.origin); got != tc.want {
			t.Errorf("egressOrigin(%s, %s) = %s, want %s", tc.provider, tc.origin, got, tc.want)
		}
	}
}
