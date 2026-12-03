//go:build darwin || linux

package app

import (
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
)

// The route check of a native security upgrade uses the proxy the host file names, or none. The
// same code run from the command line uses the proxy of its own process, whatever the host file
// names. The guard travels with the arguments, so the verified executable a native upgrade hands
// off to is still native.
func TestAutomaticUpgradeRevocationProxyDependsOnItsCaller(t *testing.T) {
	const process, hostFile = "http://process-proxy.invalid:3128", "http://host-proxy.invalid:3128"
	// net/http reads the proxy variables once per process, so this runs in its own.
	if os.Getenv("HIKYO_TEST_PROXY_CHILD") == "" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		command.Env = append(os.Environ(), "HIKYO_TEST_PROXY_CHILD=1", "HTTPS_PROXY="+process, "https_proxy="+process, "NO_PROXY=", "no_proxy=")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		return
	}
	f := newNativeDriverFixture(t)
	if _, err := f.driver.Prepare(t.Context(), f.target); err != nil {
		t.Fatal(err)
	}
	identity := f.target.Identity
	source := &f.driver.prepared.SourceGuard
	parsed := func(arguments []string) *nativeSecuritySourceGuard {
		index := slices.Index(arguments, "--maintenance-source")
		if index < 0 {
			return nil
		}
		guard, err := parseAutomaticSecuritySource(arguments[index+1], true, &identity)
		if err != nil {
			t.Fatal(err)
		}
		return guard
	}
	started, err := appendNativeSecuritySource(nil, source, &identity)
	if err != nil {
		t.Fatal(err)
	}
	handoff := func(authorization nativeSecurityAuthorization, expected *releaseidentity.Identity) []string {
		next, err := automaticReleaseHandoffWithAuthorization(selfupdate.PreparedNightly{Identity: identity, BinaryPath: "/verified/hikyo"}, "/config", expected, authorization)
		if err != nil {
			t.Fatal(err)
		}
		return next.Arguments
	}
	native := map[string][]string{"native": started, "native after its handoff": handoff(nativeSecurityAuthorization{Until: time.Now(), Source: source}, &identity)}
	command := map[string][]string{"command line": {"--target", "1.2.3"}, "command line after its handoff": handoff(nativeSecurityAuthorization{}, nil), "command line with an exact release": {"--release-identity", "{}"}}
	for _, tc := range []struct {
		callers map[string][]string
		host    map[string]string
		want    string
	}{
		{native, nil, ""},
		{native, map[string]string{"HTTPS_PROXY": hostFile}, hostFile},
		{native, map[string]string{"https_proxy": hostFile}, hostFile},
		{native, map[string]string{"HTTPS_PROXY": hostFile, "NO_PROXY": "github.com"}, ""},
		{command, nil, process},
		{command, map[string]string{"HTTPS_PROXY": hostFile}, process},
	} {
		for name, arguments := range tc.callers {
			environment := map[string]string{"HIKYO_DB": "sqlite:/var/lib/hikyo/hikyo.db", "HIKYO_UPGRADE_STATE_DIR": t.TempDir()}
			for key, value := range tc.host {
				environment[key] = value
			}
			cfg, err := loadAutomaticConfiguration(environment, parsed(arguments))
			if err != nil {
				t.Fatal(err)
			}
			if got := contactOf(t, cfg).proxy; got != tc.want {
				t.Errorf("%s, host file %v: proxy %q, want %q", name, tc.host, got, tc.want)
			}
		}
	}
}
