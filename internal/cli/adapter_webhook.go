package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Hikyo-Org/hikyo/internal/adapter/encryptedwebhook"
	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
)

// runAdapterWebhook makes and reads the keys of an encrypted webhook (#1128).
// These verbs are local: they contact no Hikyo server and need no sign-in. Private
// keys go to new 0600 files only, and only public values are printed.
//
// Protocol 1 is deprecated and a new installation refuses it, so no verb here
// makes its keys or its fingerprint.
func runAdapterWebhook(ios IO, args []string) error {
	sub, rest, err := subverb("adapter webhook", args, "keygen", "sender-keygen", "psk-keygen", "pubkey", "fingerprint")
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("adapter webhook "+sub, flag.ContinueOnError)
	fs.SetOutput(ios.Stderr)
	parse := func(usage string, required ...*string) error {
		if err := fs.Parse(rest); err != nil {
			return &Error{Code: ExitUsage, Err: err}
		}
		wrong := fs.NArg() > 0
		for _, value := range required {
			wrong = wrong || *value == ""
		}
		if wrong {
			return failf(ExitUsage, "usage: hikyo adapter webhook %s %s", sub, usage)
		}
		return nil
	}

	switch sub {
	case "pubkey":
		path := fs.String("pem", "", "signing key PEM file")
		if err := parse("--pem FILE", path); err != nil {
			return err
		}
		raw, err := os.ReadFile(*path)
		if err != nil {
			return failf(ExitUsage, "reading the signing key: %v", err)
		}
		return printWebhookPublicKey(ios.Stdout, raw)
	case "fingerprint":
		protocol := fs.Int("protocol", 0, "protocol version of the target: 2 or 3")
		origin := fs.String("origin", "", "https origin Hikyo sends to")
		recipient := fs.String("recipient", "", "recipient_key of the receiver (age1pq1...)")
		ack := fs.String("ack-key", "", "ack_key of the receiver (ed25519:...)")
		ackPQ := fs.String("ack-key-mldsa65", "", "ack_key_mldsa65 of the receiver (mldsa65:...)")
		generation := fs.Int64("generation", 1, "generation of the receiver")
		if err := parse("--protocol 2|3 --origin URL --recipient KEY --ack-key KEY --ack-key-mldsa65 KEY [--generation N]", origin, recipient, ack, ackPQ); err != nil {
			return err
		}
		fingerprint := webhookenvelope.FingerprintV3
		switch *protocol {
		case 2:
			fingerprint = webhookenvelope.FingerprintV2
		case 3:
		default:
			return failf(ExitUsage, "--protocol must be 2 or 3")
		}
		// The server confirms the fingerprint of the canonical origin.
		canonical, originErr := encryptedwebhook.CanonicalOrigin(*origin)
		ed, edErr := webhookenvelope.ParsePublicKey(*ack)
		pq, pqErr := webhookenvelope.ParseMLDSAPublicKey(*ackPQ)
		if err := errors.Join(originErr, edErr, pqErr); err != nil {
			return failf(ExitUsage, "%v", err)
		}
		value, err := fingerprint(canonical, *recipient, ed, pq, *generation)
		if err != nil {
			return failf(ExitUsage, "%v", err)
		}
		_, err = fmt.Fprintln(ios.Stdout, value)
		return err
	}

	dir := fs.String("dir", "", "existing directory for the key files, owned by you and not writable by others")
	switch sub {
	case "keygen":
		if err := parse("--dir DIR", dir); err != nil {
			return err
		}
		identity, recipient, err := webhookenvelope.GenerateHybridRecipient()
		if err != nil {
			return err
		}
		ackPEM, ackKey, err := webhookenvelope.GenerateSigningKey()
		if err != nil {
			return err
		}
		pqPEM, pqKey, err := webhookenvelope.GenerateMLDSASigningKey()
		if err != nil {
			return err
		}
		return deliverWebhookKeys(ios.Stdout, *dir, []webhookKeyFile{
			{"identity-hybrid.age", identity}, {"ack.pem", string(ackPEM)}, {"ack-mldsa65.pem", string(pqPEM)},
		}, fmt.Sprintf("recipient_key: %s\nack_key: %s\nack_key_mldsa65: %s\n", recipient, ackKey, pqKey))
	case "sender-keygen":
		// One Ed25519 key signs for every target, so replacing it would break the
		// receivers that already pin it: only an instance that has none asks for one.
		withEd := fs.Bool("with-ed25519", false, "also make the Ed25519 signing key (only for an instance that has none)")
		if err := parse("--dir DIR [--with-ed25519]", dir); err != nil {
			return err
		}
		var files []webhookKeyFile
		if *withEd {
			edPEM, _, err := webhookenvelope.GenerateSigningKey()
			if err != nil {
				return err
			}
			files = append(files, webhookKeyFile{"signing-ed25519.pem", string(edPEM)})
		}
		pqPEM, _, err := webhookenvelope.GenerateMLDSASigningKey()
		if err != nil {
			return err
		}
		files = append(files, webhookKeyFile{"signing-mldsa65.pem", string(pqPEM)})
		var public strings.Builder
		for _, file := range files {
			if err := printWebhookPublicKey(&public, []byte(file.content)); err != nil {
				return err
			}
		}
		return deliverWebhookKeys(ios.Stdout, *dir, files, public.String())
	default: // psk-keygen
		if err := parse("--dir DIR", dir); err != nil {
			return err
		}
		text, err := webhookenvelope.GeneratePSK()
		if err != nil {
			return err
		}
		psk, err := webhookenvelope.ParsePSK([]byte(text))
		if err != nil {
			return err
		}
		return deliverWebhookKeys(ios.Stdout, *dir, []webhookKeyFile{{"psk.key", text}}, fmt.Sprintf("psk_id: %s\n", psk.ID()))
	}
}

type webhookKeyFile struct{ name, content string }

// deliverWebhookKeys writes the key files and prints their public values.
func deliverWebhookKeys(w io.Writer, dir string, files []webhookKeyFile, public string) error {
	if err := writeWebhookKeys(dir, files); err != nil {
		return err
	}
	// A closed pipe on stdout otherwise ends the process before it can say so.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	if _, err := io.WriteString(w, public); err != nil {
		names := make([]string, len(files))
		for i, file := range files {
			names[i] = filepath.Join(dir, file.name)
		}
		return fmt.Errorf("the keys were made, but their public values were not printed: %w; delete %s and run this again", err, strings.Join(names, " and "))
	}
	return nil
}

// writeWebhookKeys creates every file before it writes the first key, so an
// existing file or an unsafe directory leaves no part of a key set behind.
func writeWebhookKeys(dir string, files []webhookKeyFile) (returnErr error) {
	sinks := make([]*disclose.PreparedSink, len(files))
	for i, file := range files {
		path := filepath.Join(dir, file.name)
		sink, err := disclose.Prepare(disclose.Options{OutputFile: path}, nil)
		if errors.Is(err, disclose.ErrFileExists) {
			return failf(ExitRefused, "%s already exists, and a key file is never overwritten: choose another directory", path)
		}
		if err != nil {
			return failf(ExitRefused, "%v", err)
		}
		defer sink.AbortOnReturn(&returnErr)
		sinks[i] = sink
	}
	var written []string
	for i, file := range files {
		path := filepath.Join(dir, file.name)
		if _, err := sinks[i].WriteOnce("", strings.TrimSuffix(file.content, "\n")); err != nil {
			if len(written) > 0 {
				err = fmt.Errorf("%w; the key set is not complete, so delete %s before you run this again", err, strings.Join(written, " and "))
			}
			return failf(ExitRefused, "writing %s: %w", path, err)
		}
		written = append(written, path)
	}
	return nil
}

// printWebhookPublicKey prints the public key and the key ids of a signing key.
func printWebhookPublicKey(w io.Writer, raw []byte) error {
	if ed, err := webhookenvelope.ParseSigningKeyPEM(raw); err == nil {
		_, err = fmt.Fprintf(w, "public_key: %s\nkey_id_v1: %s\nkey_id_v2: %s\n", ed.Public(), ed.Public().ID(), ed.Public().IDV2())
		return err
	}
	pq, err := webhookenvelope.ParseMLDSASigningKeyPEM(raw)
	if err != nil {
		return failf(ExitUsage, "the file holds no Ed25519 or ML-DSA-65 signing key in PKCS#8 PEM")
	}
	_, err = fmt.Fprintf(w, "public_key: %s\nkey_id_v2: %s\n", pq.Public(), pq.Public().ID())
	return err
}
