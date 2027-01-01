package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/console"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/multicall"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

func TestWriteVersionUsesReadableBuildSummary(t *testing.T) {
	oldVersion, oldCommit, oldDate := version, commit, buildDate
	t.Cleanup(func() { version, commit, buildDate = oldVersion, oldCommit, oldDate })
	version, commit, buildDate = "0.2.0", "abcdef12", "2026-08-24T08:00:00Z"

	var output bytes.Buffer
	writeVersion(&output)
	want := "Hikyo 0.2.0\n  Commit  abcdef12\n  Built   2026-08-24T08:00:00Z\n"
	if output.String() != want {
		t.Fatalf("version output = %q, want %q", output.String(), want)
	}
}

func TestWriteMachineVersionKeepsSingleValue(t *testing.T) {
	oldVersion := version
	t.Cleanup(func() { version = oldVersion })
	version = "0.2.0-rc.1"

	var output bytes.Buffer
	writeMachineVersion(&output)
	if got, want := output.String(), "0.2.0-rc.1\n"; got != want {
		t.Fatalf("--version output = %q, want %q", got, want)
	}
}

func TestWriteAboutAndWelcomeExposeFullArtwork(t *testing.T) {
	oldVersion, oldCommit, oldDate := version, commit, buildDate
	t.Cleanup(func() { version, commit, buildDate = oldVersion, oldCommit, oldDate })
	version, commit, buildDate = "1.2.3", "abcdef12", "2026-08-24T08:00:00Z"

	for name, write := range map[string]func(io.Writer){
		"about": writeAbout, "welcome": writeWelcome,
	} {
		var output bytes.Buffer
		write(&output)
		if !strings.HasPrefix(output.String(), console.FullArtwork()+"\n") {
			t.Fatalf("%s output does not start with full artwork", name)
		}
		if !strings.Contains(output.String(), "1.2.3") {
			t.Fatalf("%s output does not name the version", name)
		}
	}
}

func TestServerAppURLUsesActualEphemeralPort(t *testing.T) {
	cfg := &config.Config{
		Listen:         "127.0.0.1:0",
		ExternalOrigin: "http://127.0.0.1:0",
	}
	srv := &app.Server{Addr: "127.0.0.1:54321"}
	if got, want := serverAppURL(cfg, srv), "http://127.0.0.1:54321"; got != want {
		t.Fatalf("serverAppURL() = %q, want %q", got, want)
	}
}

func TestServerAppURLPreservesConfiguredExternalOrigin(t *testing.T) {
	cfg := &config.Config{
		Listen:         "0.0.0.0:8443",
		ExternalOrigin: "https://hikyo.example.com",
	}
	srv := &app.Server{Addr: "0.0.0.0:8443"}
	if got := serverAppURL(cfg, srv); got != cfg.ExternalOrigin {
		t.Fatalf("serverAppURL() = %q, want configured origin %q", got, cfg.ExternalOrigin)
	}
}

func TestBuiltUpdateChannelDefaultsOffAndRejectsInvalidMetadata(t *testing.T) {
	oldChannel := updateChannel
	t.Cleanup(func() { updateChannel = oldChannel })

	updateChannel = "off"
	channel, err := builtUpdateChannel()
	if err != nil {
		t.Fatal(err)
	}
	if channel != updatecheck.ChannelOff {
		t.Fatalf("built channel = %q, want off", channel)
	}

	updateChannel = "preview"
	if _, err := builtUpdateChannel(); err == nil {
		t.Fatal("invalid linker-stamped update channel was accepted")
	}
}

func TestOnlyClientCommandsMayCheckForUpdatesBeforeDispatch(t *testing.T) {
	for _, command := range []string{"run", "login"} {
		if !shouldCheckForUpdate(command) {
			t.Errorf("shouldCheckForUpdate(%q) = false, want true", command)
		}
	}
	for _, command := range []string{"server", "operator", "updater", "migrate", "admin", "backup", "restore", "unknown", "update", "scan", "version", "--version", "about", "welcome"} {
		if shouldCheckForUpdate(command) {
			t.Errorf("shouldCheckForUpdate(%q) = true, want no optional executable mutation before the command gate", command)
		}
	}
}

func TestHostCommandDevelopmentOptInIsOnlyLeadingGroupFlag(t *testing.T) {
	t.Setenv("HIKYO_DB", "sqlite:"+filepath.Join(t.TempDir(), "host.db"))
	// This unsupported environment key must not select a weaker trust domain.
	t.Setenv("HIKYO_DEV", "true")
	for _, group := range []struct{ name, verb string }{{"admin", "create"}, {"backup", "export"}, {"restore", "status"}} {
		for _, leading := range []bool{false, true} {
			label := "production"
			if leading {
				label = "explicit-development"
			}
			t.Run(group.name+"/"+label, func(t *testing.T) {
				verbArgs := []string{group.verb, "--display-name", "--dev"}
				arguments := slices.Clone(verbArgs)
				if leading {
					arguments = append([]string{"--dev"}, arguments...)
				}
				called := false
				code := runOperator(t.Context(), group.name, arguments, func(_ context.Context, cfg *config.Config, _ *slog.Logger, args []string, _ io.Writer, _ *disclose.TerminalSession, _ error) error {
					called = true
					if cfg.Dev != leading {
						t.Fatalf("development mode=%v want %v", cfg.Dev, leading)
					}
					if !slices.Equal(args, verbArgs) {
						t.Fatalf("verb data changed: %q", args)
					}
					return nil
				})
				if code != 0 || !called {
					t.Fatalf("host command dispatch failed: code=%d called=%v", code, called)
				}
			})
		}
	}
}

func TestEscrowDispatchPreservesServerRootIdentity(t *testing.T) {
	primary := filepath.Join(t.TempDir(), "server-root")
	if err := os.WriteFile(primary, []byte(crypto.EncodeRootKey(bytes.Repeat([]byte{85}, 32))), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIKYO_DB", "sqlite:"+filepath.Join(t.TempDir(), "must-not-open.db"))
	t.Setenv("HIKYO_ROOT_KEY_FILE", primary)
	t.Setenv("HIKYO_ROOT_KEY", "")
	for _, path := range []string{primary, filepath.Join(t.TempDir(), "alias")} {
		if path != primary {
			if err := os.Link(primary, path); err != nil {
				t.Fatal(err)
			}
		}
		called := false
		code := runOperator(t.Context(), "escrow", []string{"verify", "--root-key-file", path, "--assert-separate-custody"}, func(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, out io.Writer, term *disclose.TerminalSession, termErr error) error {
			called = true
			if cfg.RootKeyFile != primary {
				t.Fatal("actual dispatcher lost configured root identity")
			}
			err := app.RunEscrow(ctx, cfg, log, args, out, term, termErr)
			if err == nil || !strings.Contains(err.Error(), "server root source") {
				t.Fatalf("same-file refusal: %v", err)
			}
			return err
		})
		if !called || code == 0 {
			t.Fatal("actual dispatch accepted same-file custody")
		}
	}
}

// An unattended installation resolves its admitted inputs before any host command
// runs; escrow and help open nothing, so they do not. Nothing here is enrolled, so
// resolution is the only thing that can refuse.
func TestUnattendedHostCommandsResolveBeforeDispatch(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	if err := os.WriteFile(root, []byte(crypto.EncodeRootKey(bytes.Repeat([]byte{85}, 32))), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIKYO_DB", "sqlite:"+filepath.Join(t.TempDir(), "unattended.db"))
	t.Setenv("HIKYO_ROOT_KEY_FILE", root)
	t.Setenv("HIKYO_ROOT_KEY", "")
	t.Setenv("HIKYO_UPGRADE_UNATTENDED", "true")
	t.Setenv("HIKYO_UPGRADE_STATE_DIR", t.TempDir())
	for _, test := range []struct {
		name, group string
		args        []string
		dispatched  bool
	}{
		{"admin refused before dispatch", "admin", []string{"create"}, false},
		{"backup refused before dispatch", "backup", []string{"export"}, false},
		{"keygen needs no installation", "backup", []string{"keygen"}, true},
		{"restore refused before dispatch", "restore", []string{"status"}, false},
		{"escrow needs no admitted release", "escrow", []string{"verify"}, true},
		{"help needs no admitted release", "admin", []string{"create", "--help"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			code := runOperator(t.Context(), test.group, test.args, func(context.Context, *config.Config, *slog.Logger, []string, io.Writer, *disclose.TerminalSession, error) error {
				called = true
				return nil
			})
			if called != test.dispatched || (code == 0) != test.dispatched {
				t.Fatalf("dispatched=%v code=%d, want dispatched=%v", called, code, test.dispatched)
			}
		})
	}
}

// `restore run` works on an installation whose upgrade failed; other commands do not.
func TestUnattendedRestoreArgumentsReachTheResolver(t *testing.T) {
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(state, "unattended")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	digest := releaseidentity.Hash([]byte("fixture"))
	identity := releaseidentity.Identity{Profile: releaseidentity.StableV1, Version: "1.0.0", Sequence: 1, Commit: strings.Repeat("a", 40), CompatibilitySHA256: digest, ManifestSHA256: digest}
	for name, record := range map[string]any{
		"enrollment.json": map[string]any{"format": "hikyo.unattended-enrollment/v1", "initial_target": identity, "instance": "installation", "operator": digest},
		"operation.json": map[string]any{"format": "hikyo.container-upgrade/v1", "phase": "restore-required", "target": identity, "instance": "installation", "route": digest, "hop": 0, "runtime": map[string]any{},
			"source": upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: identity}, Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}, SchemaSHA256: digest}},
	} {
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HIKYO_DB", "sqlite:"+filepath.Join(state, "unattended.db"))
	for _, name := range []string{"HIKYO_ROOT_KEY", "HIKYO_ROOT_KEY_FILE", "HIKYO_UPGRADE_BUNDLE", "HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY", "HIKYO_UPGRADE_TARGET_MANIFEST", "HIKYO_UPGRADE_EVIDENCE", "HIKYO_UPGRADE_BACKUP", "HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED"} {
		t.Setenv(name, "")
	}
	t.Setenv("HIKYO_UPGRADE_UNATTENDED", "true")
	t.Setenv("HIKYO_UPGRADE_STATE_DIR", state)
	for command, want := range map[string]string{
		"run": "no usable image record", "prove": "no usable image record", // the check after the journal
		"status": "an unattended upgrade is unfinished",
	} {
		stderr := os.Stderr
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stderr = write
		code := runOperator(t.Context(), "restore", []string{command}, func(context.Context, *config.Config, *slog.Logger, []string, io.Writer, *disclose.TerminalSession, error) error {
			return nil
		})
		os.Stderr = stderr
		_ = write.Close()
		text, err := io.ReadAll(read)
		if err != nil || code != 1 || !strings.Contains(string(text), want) {
			t.Errorf("restore %s: code %d, %s, want %q", command, code, text, want)
		}
	}
}

// A custody host has no server: these two run without its configuration, and also
// past a setting that every other verb refuses.
func TestCustodyHostBackupVerbsNeedNoServerConfiguration(t *testing.T) {
	if _, err := os.Lstat(hostupgrade.ConfigPath); err == nil {
		t.Skip("this host has a managed deployment, which root runs these verbs through")
	}
	for trust, database := range map[string]string{"": "", "not-a-mode": "sqlite:" + filepath.Join(t.TempDir(), "unused.db")} {
		t.Setenv("HIKYO_DB", database)
		t.Setenv("HIKYO_RELEASE_TRUST", trust)
		for verb, want := range map[string]bool{"keygen": true, "rewrap": true, "export": false, "custody-export": false, "upgrade-export": false, "upgrade-drill": false} {
			called := false
			runOperator(t.Context(), "backup", []string{verb}, func(context.Context, *config.Config, *slog.Logger, []string, io.Writer, *disclose.TerminalSession, error) error {
				called = true
				return nil
			})
			if called != want {
				t.Errorf("release trust %q: %s dispatched = %t, want %t", trust, verb, called, want)
			}
		}
	}
	identity := filepath.Join(t.TempDir(), "identity")
	if code := runOperator(t.Context(), "backup", []string{"keygen", "--output-file", identity}, app.RunBackup); code != 0 {
		t.Fatalf("keygen without a server: exit %d", code)
	}
	if raw, err := os.ReadFile(identity); err != nil || !strings.HasPrefix(string(raw), "AGE-SECRET-KEY-1") {
		t.Fatalf("keygen wrote no identity: %v", err)
	}
}

func TestUsageCoversEveryMode(t *testing.T) {
	// The mode switch in run() and the multicall help must not drift apart:
	// every dispatched mode has a synopsis line, and no line names a mode
	// that does not dispatch. Client verbs are appended from cli.Verbs.
	var out bytes.Buffer
	usage(&out)
	text := out.String()
	if strings.Contains(text, "—") {
		t.Error("usage contains an em-dash")
	}
	for _, entry := range multicall.Modes() {
		if entry.Hidden {
			continue
		}
		mode := entry.Name
		if !strings.Contains(text, "  hikyo "+mode) && !strings.Contains(text, "  sudo hikyo "+mode) {
			t.Errorf("usage has no synopsis for mode %q", mode)
		}
		if !cli.HelpFromText(io.Discard, usageText, []string{mode}) {
			t.Errorf("hikyo %s --help would find no section", mode)
		}
	}
	for _, verb := range cli.Verbs {
		if !strings.Contains(text, verb) {
			t.Errorf("usage does not list client verb %q", verb)
		}
	}
	if cli.HelpFromText(io.Discard, usageText, []string{"teleport"}) {
		t.Error("usage answers help for an unknown mode")
	}
}

func TestRunHelpRewritesTheHelpWord(t *testing.T) {
	// `hikyo help values set` is `hikyo values set --help`, handed on to the
	// client dispatcher untouched otherwise; host groups answer in place.
	invocation, handled, code := runHelp([]string{"help", "values", "set"}, io.Discard, io.Discard)
	if handled || code != 0 || strings.Join(invocation, " ") != "values set --help" {
		t.Errorf("runHelp(help values set) = %q, %v, %d", invocation, handled, code)
	}
	invocation, handled, _ = runHelp([]string{"login", "--local"}, io.Discard, io.Discard)
	if handled || strings.Join(invocation, " ") != "login --local" {
		t.Errorf("runHelp(login --local) = %q, %v", invocation, handled)
	}
	for _, args := range [][]string{{"help"}, {"-h"}, {"help", "backup", "export"}, {"admin", "create", "--help"}, {"escrow", "--help"}, {"help", "client"}, {"updater", "--help"}, {"upgrade", "operator", "--help"}, {"upgrade", "operator", "rotate", "-h"}} {
		if _, handled, code := runHelp(args, io.Discard, io.Discard); !handled || code != 0 {
			t.Errorf("runHelp(%q) = %v, %d, want handled with success", args, handled, code)
		}
	}
	// Modes with their own flag sets answer --help through the flag package.
	for _, args := range [][]string{{"server", "--help"}, {"migrate", "-h"}, {"upgrade", "--help"}, {"config-rollout", "--help"}} {
		if _, handled, _ := runHelp(args, io.Discard, io.Discard); handled {
			t.Errorf("runHelp(%q) handled, want the mode's own flag usage", args)
		}
	}
	if _, handled, code := runHelp([]string{"help", "teleport"}, io.Discard, io.Discard); !handled || code != 2 {
		t.Errorf("runHelp(help teleport) = %v, %d, want usage exit", handled, code)
	}
}

func TestConfigRolloutHelpExitsZero(t *testing.T) {
	if code := runConfigRollout(context.Background(), []string{"--help"}, io.Discard); code != 0 {
		t.Errorf("config-rollout --help exited %d, want 0", code)
	}
}
