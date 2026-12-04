// Command hikyo-receiver-example is the reference receiver for Hikyo's sealed
// webhook adapter (docs/spec/encrypted-webhook.md). It is documentation and a
// test harness, not a release artifact: it applies values to a local JSON
// state file so the protocol can be exercised end to end.
//
//	hikyo-receiver-example keygen [-protocol 1|2] -dir DIR
//	hikyo-receiver-example psk-keygen -dir DIR
//	hikyo-receiver-example sender-keygen -dir DIR
//	hikyo-receiver-example pubkey -pem FILE
//	hikyo-receiver-example fingerprint [-protocol 1|2|3] -origin URL -recipient AGE -ack-key KEY [-ack-key-mldsa65 KEY] -generation N
//	hikyo-receiver-example serve -config FILE -listen ADDR -tls-cert FILE -tls-key FILE -state FILE
package main

import (
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto/webhookenvelope"
	"github.com/Hikyo-Org/hikyo/internal/encryptedreceiver"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "hikyo-receiver-example:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: hikyo-receiver-example keygen|psk-keygen|sender-keygen|pubkey|fingerprint|serve [flags]")
	}
	switch args[0] {
	case "keygen":
		return keygen(args[1:], stdout)
	case "psk-keygen":
		return pskKeygen(args[1:], stdout)
	case "sender-keygen":
		return senderKeygen(args[1:], stdout)
	case "pubkey":
		return pubkey(args[1:], stdout)
	case "fingerprint":
		return fingerprint(args[1:], stdout)
	case "serve":
		return serve(args[1:])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// keygen writes the receiver's age identity and acknowledgement key(s) with
// mode 0600 and prints only the public halves an instance admin pins. With
// -protocol 2 the identity is an age hybrid identity and a second,
// ML-DSA-65 acknowledgement key is written; no private key is ever printed.
// Protocol 3 uses the same keys plus psk-keygen's pre-shared key.
func keygen(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	dir := fs.String("dir", ".", "directory for the identity and acknowledgement key files")
	protocol := fs.Int("protocol", 1, "protocol version: 1 (X25519, Ed25519) or 2 (hybrid, Ed25519 + ML-DSA-65, also used by 3)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *protocol != 1 && *protocol != 2 {
		return errors.New("keygen: protocol must be 1 or 2")
	}
	ackPEM, ackKey, err := webhookenvelope.GenerateSigningKey()
	if err != nil {
		return err
	}
	if *protocol == 1 {
		identity, recipient, err := webhookenvelope.GenerateRecipient()
		if err != nil {
			return err
		}
		if err := writeSecret(filepath.Join(*dir, "identity.age"), []byte(identity+"\n")); err != nil {
			return err
		}
		if err := writeSecret(filepath.Join(*dir, "ack.pem"), ackPEM); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "recipient_key: %s\nack_key: %s\n", recipient, ackKey)
		return err
	}
	identity, recipient, err := webhookenvelope.GenerateHybridRecipient()
	if err != nil {
		return err
	}
	pqPEM, pqKey, err := webhookenvelope.GenerateMLDSASigningKey()
	if err != nil {
		return err
	}
	for name, raw := range map[string][]byte{"identity-hybrid.age": []byte(identity + "\n"), "ack.pem": ackPEM, "ack-mldsa65.pem": pqPEM} {
		if err := writeSecret(filepath.Join(*dir, name), raw); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(stdout, "recipient_key: %s\nack_key: %s\nack_key_mldsa65: %s\n", recipient, ackKey, pqKey)
	return err
}

// pskKeygen writes a fresh 256-bit pre-shared key with mode 0600 and prints
// only its id. The receiver operator hands the file to the Hikyo instance admin
// over a confidential channel; both ends keep a copy.
func pskKeygen(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("psk-keygen", flag.ContinueOnError)
	dir := fs.String("dir", ".", "directory for the psk.key file")
	if err := fs.Parse(args); err != nil {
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
	if err := writeSecret(filepath.Join(*dir, "psk.key"), []byte(text+"\n")); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "psk_id: %s\n", psk.ID())
	return err
}

func readPSK(path string) (webhookenvelope.PSK, error) {
	// The same custody as every other secret file here: not readable by others.
	info, err := os.Stat(path)
	if err != nil {
		return webhookenvelope.PSK{}, fmt.Errorf("pre-shared key: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return webhookenvelope.PSK{}, fmt.Errorf("pre-shared key: %s is accessible to group or other; chmod 600", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return webhookenvelope.PSK{}, fmt.Errorf("pre-shared key: %w", err)
	}
	defer clear(raw)
	return webhookenvelope.ParsePSK(raw)
}

// senderKeygen writes the Hikyo instance's ML-DSA-65 signing key with mode
// 0600 and prints its public half and key id. The instance keeps its existing
// Ed25519 signing key (the one its protocol 1 receivers already pin); only a
// new installation passes -with-ed25519 to mint that one too.
func senderKeygen(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("sender-keygen", flag.ContinueOnError)
	dir := fs.String("dir", ".", "directory for signing-mldsa65.pem (and signing-ed25519.pem with -with-ed25519)")
	withEd := fs.Bool("with-ed25519", false, "also generate a new Ed25519 signing key (new installations only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pqPEM, _, err := webhookenvelope.GenerateMLDSASigningKey()
	if err != nil {
		return err
	}
	if err := writeSecret(filepath.Join(*dir, "signing-mldsa65.pem"), pqPEM); err != nil {
		return err
	}
	if *withEd {
		edPEM, _, err := webhookenvelope.GenerateSigningKey()
		if err != nil {
			return err
		}
		if err := writeSecret(filepath.Join(*dir, "signing-ed25519.pem"), edPEM); err != nil {
			return err
		}
		if err := pubkey([]string{"-pem", filepath.Join(*dir, "signing-ed25519.pem")}, stdout); err != nil {
			return err
		}
	}
	return pubkey([]string{"-pem", filepath.Join(*dir, "signing-mldsa65.pem")}, stdout)
}

// pubkey prints the public key text and the version 2 key id of a signing key
// PEM (Ed25519 or ML-DSA-65). The private key is parsed, never printed.
func pubkey(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("pubkey", flag.ContinueOnError)
	path := fs.String("pem", "", "signing key PEM file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	if ed, err := webhookenvelope.ParseSigningKeyPEM(raw); err == nil {
		_, err = fmt.Fprintf(stdout, "public_key: %s\nkey_id_v1: %s\nkey_id_v2: %s\n", ed.Public(), ed.Public().ID(), ed.Public().IDV2())
		return err
	}
	pq, err := webhookenvelope.ParseMLDSASigningKeyPEM(raw)
	if err != nil {
		return errors.New("pubkey: not an Ed25519 or ML-DSA-65 PKCS#8 signing key")
	}
	_, err = fmt.Fprintf(stdout, "public_key: %s\nkey_id_v2: %s\n", pq.Public(), pq.Public().ID())
	return err
}

func writeSecret(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// fingerprint prints the value the receiver operator reads to the Hikyo
// instance admin over an independent channel.
func fingerprint(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("fingerprint", flag.ContinueOnError)
	protocol := fs.Int("protocol", 1, "protocol version: 1, 2 or 3")
	origin := fs.String("origin", "", "exact https origin Hikyo will dial")
	recipient := fs.String("recipient", "", "age recipient (age1... for protocol 1, age1pq1... for protocols 2 and 3)")
	ack := fs.String("ack-key", "", "acknowledgement public key (ed25519:...)")
	ackPQ := fs.String("ack-key-mldsa65", "", "protocols 2 and 3: ML-DSA-65 acknowledgement public key (mldsa65:...)")
	generation := fs.Int64("generation", 1, "trust-boundary generation")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var fp string
	var err error
	switch *protocol {
	case 1:
		if *ackPQ != "" {
			return errors.New("fingerprint: -ack-key-mldsa65 needs -protocol 2 or 3")
		}
		fp, err = webhookenvelope.Fingerprint(*origin, *recipient, *ack, *generation)
	case 2, 3:
		ed, err1 := webhookenvelope.ParsePublicKey(*ack)
		pq, err2 := webhookenvelope.ParseMLDSAPublicKey(*ackPQ)
		if err = errors.Join(err1, err2); err != nil {
			break
		}
		if *protocol == 2 {
			fp, err = webhookenvelope.FingerprintV2(*origin, *recipient, ed, pq, *generation)
		} else {
			fp, err = webhookenvelope.FingerprintV3(*origin, *recipient, ed, pq, *generation)
		}
	default:
		return errors.New("fingerprint: protocol must be 1, 2 or 3")
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, fp)
	return err
}

type receiverFile struct {
	TargetID   string `json:"target_id"`
	InstanceID string `json:"instance_id"`
	Generation int64  `json:"generation"`
	// Protocol 1 (omit every v2 field to stay version 1 only; omit
	// identity_file and the v1 sender keys for a PQ-required receiver).
	IdentityFile string `json:"identity_file"`
	AckKeyFile   string `json:"ack_key_file"`
	// Protocol 2: a hybrid identity, the ML-DSA-65 acknowledgement key (the
	// Ed25519 ack_key_file is the other half), and sender pairs.
	HybridIdentityFile string `json:"hybrid_identity_file"`
	AckKeyMLDSA65File  string `json:"ack_key_mldsa65_file"`
	// Protocol 3: the pre-shared key over the protocol 2 material, or two
	// during a rotation (the retiring one with not_after). Protocols 1 and 2 are
	// then refused unless allow_earlier_protocols keeps them open while senders migrate.
	PreSharedKeys []struct {
		File     string `json:"file"`
		NotAfter string `json:"not_after,omitempty"`
	} `json:"psks"`
	AllowEarlierProtocols bool `json:"allow_earlier_protocols"`
	Senders               []struct {
		Key      string `json:"key"`
		NotAfter string `json:"not_after,omitempty"`
	} `json:"senders"`
	// SendersV2 pins version 2 sender pairs; both keys are required.
	SendersV2 []struct {
		Key        string `json:"key"`
		KeyMLDSA65 string `json:"key_mldsa65"`
		NotAfter   string `json:"not_after,omitempty"`
	} `json:"senders_v2"`
	Bindings map[string]string `json:"bindings"`
}

func loadReceiver(path string) (encryptedreceiver.Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return encryptedreceiver.Config{}, err
	}
	var file receiverFile
	if err := json.Unmarshal(raw, &file, json.RejectUnknownMembers(true)); err != nil {
		return encryptedreceiver.Config{}, fmt.Errorf("config: %w", err)
	}
	base := filepath.Dir(path)
	resolve := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(base, p)
	}
	ackPEM, err := os.ReadFile(resolve(file.AckKeyFile))
	if err != nil {
		return encryptedreceiver.Config{}, fmt.Errorf("ack key: %w", err)
	}
	ack, err := webhookenvelope.ParseSigningKeyPEM(ackPEM)
	if err != nil {
		return encryptedreceiver.Config{}, err
	}
	cfg := encryptedreceiver.Config{
		TargetID: file.TargetID, InstanceID: file.InstanceID, Generation: file.Generation, Bindings: file.Bindings,
	}
	if file.IdentityFile != "" {
		identity, err := os.ReadFile(resolve(file.IdentityFile))
		if err != nil {
			return encryptedreceiver.Config{}, fmt.Errorf("identity: %w", err)
		}
		cfg.Identity, cfg.AckSigner = strings.TrimSpace(string(identity)), ack
	}
	for _, s := range file.Senders {
		key, err := webhookenvelope.ParsePublicKey(s.Key)
		if err != nil {
			return encryptedreceiver.Config{}, fmt.Errorf("sender: %w", err)
		}
		pinned := webhookenvelope.PinnedKey{Key: key}
		if s.NotAfter != "" {
			if pinned.NotAfter, err = time.Parse(time.RFC3339, s.NotAfter); err != nil {
				return encryptedreceiver.Config{}, fmt.Errorf("sender not_after: %w", err)
			}
		}
		cfg.Senders = append(cfg.Senders, pinned)
	}
	if file.HybridIdentityFile != "" {
		identity, err := os.ReadFile(resolve(file.HybridIdentityFile))
		if err != nil {
			return encryptedreceiver.Config{}, fmt.Errorf("hybrid identity: %w", err)
		}
		pqPEM, err := os.ReadFile(resolve(file.AckKeyMLDSA65File))
		if err != nil {
			return encryptedreceiver.Config{}, fmt.Errorf("ML-DSA-65 ack key: %w", err)
		}
		pq, err := webhookenvelope.ParseMLDSASigningKeyPEM(pqPEM)
		if err != nil {
			return encryptedreceiver.Config{}, err
		}
		if cfg.AckSignerV2, err = webhookenvelope.NewSignerV2(ack, pq); err != nil {
			return encryptedreceiver.Config{}, err
		}
		cfg.HybridIdentity = strings.TrimSpace(string(identity))
	}
	for _, k := range file.PreSharedKeys {
		psk, err := readPSK(resolve(k.File))
		if err != nil {
			return encryptedreceiver.Config{}, err
		}
		pinned := webhookenvelope.PinnedPSK{PSK: psk}
		if k.NotAfter != "" {
			if pinned.NotAfter, err = time.Parse(time.RFC3339, k.NotAfter); err != nil {
				return encryptedreceiver.Config{}, fmt.Errorf("pre-shared key not_after: %w", err)
			}
		}
		cfg.PreSharedKeys = append(cfg.PreSharedKeys, pinned)
	}
	cfg.AllowEarlierProtocols = file.AllowEarlierProtocols
	for _, s := range file.SendersV2 {
		ed, err1 := webhookenvelope.ParsePublicKey(s.Key)
		pq, err2 := webhookenvelope.ParseMLDSAPublicKey(s.KeyMLDSA65)
		if err := errors.Join(err1, err2); err != nil {
			return encryptedreceiver.Config{}, fmt.Errorf("sender pair: %w", err)
		}
		pinned := webhookenvelope.PinnedSenderV2{Ed: ed, PQ: pq}
		if s.NotAfter != "" {
			if pinned.NotAfter, err = time.Parse(time.RFC3339, s.NotAfter); err != nil {
				return encryptedreceiver.Config{}, fmt.Errorf("sender pair not_after: %w", err)
			}
		}
		cfg.SendersV2 = append(cfg.SendersV2, pinned)
	}
	return cfg, nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	configPath := fs.String("config", "receiver.json", "receiver configuration")
	listen := fs.String("listen", ":8443", "listen address")
	cert := fs.String("tls-cert", "", "TLS certificate (PEM)")
	key := fs.String("tls-key", "", "TLS private key (PEM)")
	statePath := fs.String("state", "state.json", "applied-values state file (plaintext; mode 0600)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cert == "" || *key == "" {
		return errors.New("serve requires -tls-cert and -tls-key: Hikyo dials https only")
	}
	cfg, err := loadReceiver(*configPath)
	if err != nil {
		return err
	}
	receiver, err := encryptedreceiver.New(cfg)
	if err != nil {
		return err
	}
	if raw, err := os.ReadFile(*statePath); err == nil {
		var state encryptedreceiver.State
		if err := json.Unmarshal(raw, &state); err != nil {
			return fmt.Errorf("state: %w", err)
		}
		receiver.Restore(state)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	receiver.Persist = func(state encryptedreceiver.State) error {
		raw, err := encryptedreceiver.MarshalState(state)
		if err != nil {
			return err
		}
		return persistState(*statePath, raw)
	}
	mux := http.NewServeMux()
	mux.Handle(webhookenvelope.SyncPath, receiver)
	mux.Handle(webhookenvelope.SyncPathV2, receiver)
	mux.Handle(webhookenvelope.SyncPathV3, receiver)
	server := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second}
	return server.ListenAndServeTLS(*cert, *key)
}

// syncFile and syncDir are variables so a test can prove they run, and in
// which order. They are what make an acknowledged apply survive power loss.
var (
	syncFile = func(f *os.File) error { return f.Sync() }
	syncDir  = func(dir string) error {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	}
)

// persistState writes the state so that it survives power loss before the
// receiver acknowledges: the temporary file is synced, renamed over the state
// file, and then the parent directory is synced so the rename itself is
// durable. Spec section 7 requires a durable apply before the acknowledgement.
// A directory sync that fails after the rename returns an error although the
// new state is on disk, so the apply answers 503 and memory trails the file
// until restart; where that sync always fails (Windows, some network
// filesystems) every apply answers 503.
// shortcut: whole-file rewrite on every apply and Unix directory sync, fine
// for a reference receiver, not for production.
func persistState(path string, raw []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := syncFile(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
