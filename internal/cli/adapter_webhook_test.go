package cli_test

import (
	"context"
	"encoding/pem"
	"maps"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/adapter/encryptedwebhook"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/encryptedreceiver"
)

// webhookRun runs one `hikyo adapter webhook` verb without any state or server.
func webhookRun(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ios, out, diagnostics := testIO(t, nil)
	code = cli.Run(t.Context(), ios, append([]string{"adapter", "webhook"}, args...))
	return out.String(), diagnostics.String(), code
}

func webhookOutput(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr, code := webhookRun(t, args...)
	if code != cli.ExitOK {
		t.Fatalf("%v: exit %d: %s", args, code, stderr)
	}
	return stdout
}

func webhookFields(output string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		name, value, _ := strings.Cut(line, ": ")
		fields[name] = value
	}
	return fields
}

func keyDirectory(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func must[T any](t *testing.T) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// The keys and the fingerprint made by the product carry a real signed request to a
// real receiver and its acknowledgement back, for both protocols they serve.
func TestWebhookKeysConnectAnInstanceToItsReceiver(t *testing.T) {
	receiverDir, senderDir := keyDirectory(t), keyDirectory(t)
	outputs := map[string]string{
		"keygen":        webhookOutput(t, "keygen", "--dir", receiverDir),
		"psk-keygen":    webhookOutput(t, "psk-keygen", "--dir", receiverDir),
		"sender-keygen": webhookOutput(t, "sender-keygen", "--with-ed25519", "--dir", senderDir),
	}
	files := map[string][]byte{}
	for _, directory := range []string{receiverDir, senderDir} {
		for _, entry := range must[[]os.DirEntry](t)(os.ReadDir(directory)) {
			info := must[os.FileInfo](t)(entry.Info())
			if runtime.GOOS != "windows" && info.Mode() != 0o600 {
				t.Errorf("%s has mode %v", entry.Name(), info.Mode())
			}
			raw := must[[]byte](t)(os.ReadFile(filepath.Join(directory, entry.Name())))
			files[entry.Name()] = raw
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				for verb, output := range outputs {
					if strings.Contains(output, line) || strings.Contains(output, strings.TrimPrefix(line, "psk256:")) {
						t.Errorf("%s printed private key material of %s", verb, entry.Name())
					}
				}
			}
		}
	}
	if names := slices.Sorted(maps.Keys(files)); !slices.Equal(names, []string{"ack-mldsa65.pem", "ack.pem", "identity-hybrid.age", "psk.key", "signing-ed25519.pem", "signing-mldsa65.pem"}) {
		t.Fatalf("key files = %v", names)
	}

	public := webhookFields(outputs["keygen"])
	ackSigner := must[*webhookenvelope.Signer](t)(webhookenvelope.ParseSigningKeyPEM(files["ack.pem"]))
	ackPQ := must[*webhookenvelope.MLDSASigner](t)(webhookenvelope.ParseMLDSASigningKeyPEM(files["ack-mldsa65.pem"]))
	signer := must[*webhookenvelope.Signer](t)(webhookenvelope.ParseSigningKeyPEM(files["signing-ed25519.pem"]))
	signerPQ := must[*webhookenvelope.MLDSASigner](t)(webhookenvelope.ParseMLDSASigningKeyPEM(files["signing-mldsa65.pem"]))
	psk := must[webhookenvelope.PSK](t)(webhookenvelope.ParsePSK(files["psk.key"]))
	if got := webhookFields(outputs["psk-keygen"])["psk_id"]; got != psk.ID() {
		t.Errorf("psk_id = %q, want %q", got, psk.ID())
	}
	// What the receiver pins is what the instance prints, now and later.
	pinned := outputs["sender-keygen"]
	if want := webhookOutput(t, "pubkey", "--pem", filepath.Join(senderDir, "signing-ed25519.pem")) + webhookOutput(t, "pubkey", "--pem", filepath.Join(senderDir, "signing-mldsa65.pem")); pinned != want ||
		!strings.Contains(pinned, "public_key: "+signer.Public().String()+"\n") || !strings.Contains(pinned, "public_key: "+signerPQ.Public().String()+"\n") {
		t.Errorf("sender-keygen printed %q, pubkey %q", pinned, want)
	}

	receiver := must[*encryptedreceiver.Receiver](t)(encryptedreceiver.New(encryptedreceiver.Config{
		TargetID: "payments", InstanceID: "hikyo-prod", Generation: 7, Bindings: map[string]string{"prod": "binding"},
		HybridIdentity:        strings.TrimSpace(string(files["identity-hybrid.age"])),
		AckSignerV2:           must[*webhookenvelope.SignerV2](t)(webhookenvelope.NewSignerV2(ackSigner, ackPQ)),
		SendersV2:             []webhookenvelope.PinnedSenderV2{{Ed: signer.Public(), PQ: signerPQ.Public()}},
		PreSharedKeys:         []webhookenvelope.PinnedPSK{{PSK: psk}},
		AllowEarlierProtocols: true,
	}))
	server := httptest.NewTLSServer(receiver)
	t.Cleanup(server.Close)
	for _, protocol := range []int{2, 3} {
		config := encryptedwebhook.EndpointConfig{
			ID: "payments", InstanceID: "hikyo-prod", Origin: server.URL, Protocol: protocol, Generation: 7,
			RecipientKey: public["recipient_key"], AckKey: public["ack_key"], AckKeyMLDSA65: public["ack_key_mldsa65"],
			Timeout: 5 * time.Second, MaxResponseBytes: 8192, Signer: signer, SignerPQ: signerPQ,
			CABundlePEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})),
		}
		if protocol == 3 {
			config.PreSharedKey = files["psk.key"]
		}
		// The server confirms the canonical origin, so the slash must not matter.
		config.ConfirmedFingerprint = strings.TrimSpace(webhookOutput(t, "fingerprint", "--protocol", string(rune('0'+protocol)), "--origin", server.URL+"/",
			"--recipient", public["recipient_key"], "--ack-key", public["ack_key"], "--ack-key-mldsa65", public["ack_key_mldsa65"], "--generation", "7"))
		endpoint := must[*encryptedwebhook.Endpoint](t)(encryptedwebhook.NewEndpoint(config))
		transport := endpoint.ClientConfig()
		transport.AllowedCIDRs = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
		client := must[*encryptedwebhook.Client](t)(encryptedwebhook.NewClient(transport))
		t.Cleanup(client.Forget)
		module := &encryptedwebhook.Module{API: client, Endpoint: endpoint, Binding: "binding"}
		if _, err := module.TestConnection(t.Context(), adapter.ConnectionRequest{
			Destination: adapter.Destination{Kind: adapter.Organization, Owner: "prod"}, Gate: func(context.Context) error { return nil },
		}); err != nil {
			t.Errorf("protocol %d: %v", protocol, err)
		}
	}
}

func TestWebhookKeygenNeverReplacesAKeyOrLeavesHalfASet(t *testing.T) {
	directory := keyDirectory(t)
	// The last file of the set is taken: the others must not appear.
	taken := filepath.Join(directory, "ack-mldsa65.pem")
	if err := os.WriteFile(taken, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := webhookRun(t, "keygen", "--dir", directory)
	if code != cli.ExitRefused || stdout != "" || !strings.Contains(stderr, taken+" already exists") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if entries := must[[]os.DirEntry](t)(os.ReadDir(directory)); len(entries) != 1 {
		t.Fatalf("left behind %v", entries)
	}
	if raw := must[[]byte](t)(os.ReadFile(taken)); string(raw) != "mine" {
		t.Fatalf("the existing file now holds %q", raw)
	}
}

// The recipient of an identity and the id of a pre-shared key cannot be printed later. Only
// a new process shows this: a closed pipe ends a Go process when it is file 1.
func TestWebhookKeygenSaysThatItsPublicValuesWereNotPrinted(t *testing.T) {
	if directory := os.Getenv("HIKYO_TEST_WEBHOOK_KEYS"); directory != "" {
		os.Exit(cli.Run(t.Context(), cli.IO{Stdout: os.Stdout, Stderr: os.Stderr, Env: cli.Env{Getenv: os.Getenv}}, []string{"adapter", "webhook", "psk-keygen", "--dir", directory}))
	}
	directory := keyDirectory(t)
	reader, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdout.Close() }()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWebhookKeygenSaysThatItsPublicValuesWereNotPrinted$")
	command.Env, command.Stdout, command.Stderr = append(os.Environ(), "HIKYO_TEST_WEBHOOK_KEYS="+directory), stdout, &stderr
	err = command.Run()
	if command.ProcessState.ExitCode() != cli.ExitInternal || !strings.Contains(stderr.String(), "public values were not printed") || !strings.Contains(stderr.String(), "; delete "+filepath.Join(directory, "psk.key")+" and run this again") {
		t.Fatalf("%v: %q", err, stderr.String())
	}
}

// An instance that already has receivers keeps its Ed25519 key.
func TestWebhookSenderKeygenMakesAnEd25519KeyOnlyOnRequest(t *testing.T) {
	directory := keyDirectory(t)
	output := webhookOutput(t, "sender-keygen", "--dir", directory)
	entries := must[[]os.DirEntry](t)(os.ReadDir(directory))
	if len(entries) != 1 || entries[0].Name() != "signing-mldsa65.pem" || strings.Contains(output, "ed25519:") {
		t.Fatalf("files %v, output %q", entries, output)
	}
}

func TestWebhookKeyVerbsRefuseWrongInput(t *testing.T) {
	directory := keyDirectory(t)
	public := webhookFields(webhookOutput(t, "keygen", "--dir", directory))
	fingerprint := func(change ...string) []string {
		return append([]string{"fingerprint", "--protocol", "3", "--origin", "https://recv.example", "--recipient", public["recipient_key"],
			"--ack-key", public["ack_key"], "--ack-key-mldsa65", public["ack_key_mldsa65"]}, change...)
	}
	webhookOutput(t, fingerprint()...)
	for name, test := range map[string]struct {
		args   []string
		code   int
		stderr string
	}{
		"no verb":                     {nil, cli.ExitUsage, "usage: hikyo adapter webhook keygen|"},
		"unknown verb":                {[]string{"serve"}, cli.ExitUsage, `unknown adapter webhook verb "serve"`},
		"no directory":                {[]string{"keygen"}, cli.ExitUsage, "usage: hikyo adapter webhook keygen --dir DIR"},
		"stray argument":              {[]string{"psk-keygen", "--dir", directory, "extra"}, cli.ExitUsage, "usage: hikyo adapter webhook psk-keygen --dir DIR"},
		"protocol 1 keys":             {[]string{"keygen", "--protocol", "1", "--dir", directory}, cli.ExitUsage, "not defined: -protocol"},
		"missing directory":           {[]string{"psk-keygen", "--dir", filepath.Join(directory, "none")}, cli.ExitRefused, "refusing to disclose"},
		"pubkey without a file":       {[]string{"pubkey", "--pem", filepath.Join(directory, "none")}, cli.ExitUsage, "reading the signing key"},
		"pubkey of an identity":       {[]string{"pubkey", "--pem", filepath.Join(directory, "identity-hybrid.age")}, cli.ExitUsage, "no Ed25519 or ML-DSA-65 signing key"},
		"fingerprint without keys":    {[]string{"fingerprint", "--protocol", "3", "--origin", "https://recv.example"}, cli.ExitUsage, "usage: hikyo adapter webhook fingerprint"},
		"fingerprint of protocol 1":   {fingerprint("--protocol", "1"), cli.ExitUsage, "--protocol must be 2 or 3"},
		"fingerprint of a plain URL":  {fingerprint("--origin", "http://recv.example"), cli.ExitUsage, "origin"},
		"fingerprint of generation 0": {fingerprint("--generation", "0"), cli.ExitUsage, "generation must be positive"},
		"fingerprint of a bad key":    {fingerprint("--ack-key", "ed25519:00"), cli.ExitUsage, "webhookenvelope"},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr, code := webhookRun(t, test.args...)
			if code != test.code || stdout != "" || !strings.Contains(stderr, test.stderr) {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
	if runtime.GOOS == "windows" {
		return
	}
	// Another account could swap a file in a directory it can write to.
	if err := os.Chmod(directory, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := webhookRun(t, "psk-keygen", "--dir", directory); code != cli.ExitRefused || !strings.Contains(stderr, "writable by group or others") {
		t.Fatalf("shared directory: exit %d, %q", code, stderr)
	}
}
