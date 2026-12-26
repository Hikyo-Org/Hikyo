// recovery-bridge derives the unsigned recovery-bridge statements for one stable
// release pair from authenticated public release evidence. It never signs and
// never reads a private key: signing is a separate, offline ceremony step.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/recoverybridge"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradeassembly"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "recovery-bridge:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "check-revocations" {
		return checkRevocations(ctx, args[1:], out)
	}
	if len(args) == 0 || args[0] != "author" {
		return errors.New("usage: recovery-bridge author --root FILE --recovery-key FILE --snapshot DIR --keys DIR --source DIR --target DIR --not-after TIME [--previous-root FILE] --out DIR\n       recovery-bridge check-revocations --root FILE --recovery-key FILE --snapshot DIR --keys DIR --state DIR (--list DIR | --unreachable) [DIGEST...]")
	}
	var root, recovery, snapshot, keys, source, target, output, notAfter, previousRoot string
	fs := flag.NewFlagSet("recovery-bridge author", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&root, "root", "", "independently pinned release root.json")
	fs.StringVar(&recovery, "recovery-key", "", "independently pinned recovery public key")
	fs.StringVar(&snapshot, "snapshot", "", "directory with the current metadata, catalog, policy and their signatures")
	fs.StringVar(&keys, "keys", "", "directory containing only metadata-named public primary keys")
	fs.StringVar(&source, "source", "", "directory with the source stable release proofs")
	fs.StringVar(&target, "target", "", "directory with the target stable release proofs")
	fs.StringVar(&notAfter, "not-after", "", "canonical UTC RFC 3339 expiry (at most 30 days from now), e.g. 2026-12-24T00:00:00Z")
	fs.StringVar(&previousRoot, "previous-root", "", "root.json that the installations to move still record; derives v3 root transitions from it to --root")
	fs.StringVar(&output, "out", "", "new directory; one <digest>/statement.json per engine")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || root == "" || recovery == "" || snapshot == "" || keys == "" || source == "" || target == "" || output == "" || notAfter == "" {
		return errors.New("require --root, --recovery-key, --snapshot, --keys, --source, --target, --not-after and --out")
	}
	rootRaw, err := upgradeassembly.ReadDocument(root)
	if err != nil {
		return err
	}
	recoveryRaw, err := upgradeassembly.ReadDocument(recovery)
	if err != nil {
		return err
	}
	_, releases, compatibility, err := upgradeassembly.LoadEvidence(ctx, releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recoveryRaw}, snapshot, keys, source, target)
	if err != nil {
		return err
	}
	expiry, err := time.Parse(time.RFC3339, notAfter)
	if err != nil || expiry.UTC().Format(time.RFC3339) != notAfter {
		return errors.New("--not-after must be canonical UTC RFC 3339 (...Z)")
	}
	from := recoverybridge.Evidence{Release: releases[0], Compatibility: compatibility[0]}
	to := recoverybridge.Evidence{Release: releases[1], Compatibility: compatibility[1]}
	var statements []recoverybridge.Statement
	if previousRoot == "" {
		statements, err = recoverybridge.Derive(from, to, time.Now(), expiry)
	} else {
		var previousRaw []byte
		if previousRaw, err = upgradeassembly.ReadDocument(previousRoot); err != nil {
			return err
		}
		var previous releasetrust.Root
		if err = json.Unmarshal(previousRaw, &previous, json.RejectUnknownMembers(true)); err != nil || previous.Recovery.SHA256 == "" {
			return errors.New("--previous-root is not a release root.json")
		}
		statements, err = recoverybridge.DeriveRootTransition(from, to, releaseidentity.Hash(previousRaw), releaseidentity.Hash(rootRaw), time.Now(), expiry)
	}
	if err != nil {
		return err
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		return fmt.Errorf("create output (must not exist): %w", err)
	}
	for _, s := range statements {
		directory := filepath.Join(output, string(s.Digest))
		if err := os.Mkdir(directory, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, "statement.json"), s.Bytes, 0o600); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "%s %s\n", s.Engine, s.Digest); err != nil {
			return err
		}
	}
	return nil
}
