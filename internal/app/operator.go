package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/freetext"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// RunUpgradeOperator is local-only administration. It must dispatch before server
// initialization, admission, listeners and ordinary root-key configuration.
func RunUpgradeOperator(ctx context.Context, cfg *config.Config, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "statement" {
		return writeOperatorStatement(ctx, cfg, args[1:], out)
	}
	if len(args) == 0 || args[0] != "rotate" {
		return errors.New("usage: hikyo upgrade operator statement --new-public-key FILE --out FILE, or hikyo upgrade operator rotate --statement FILE --signature FILE --new-public-key FILE")
	}
	fs := flag.NewFlagSet("upgrade operator rotate", flag.ContinueOnError)
	fs.SetOutput(out)
	statement := fs.String("statement", "", "signed operator transition JSON")
	signature := fs.String("signature", "", "Sigstore signature bundle")
	public := fs.String("new-public-key", "", "next public operator key")
	local := fs.Bool("local-break-glass", false, "explicit local root-escrow recovery")
	rootPath := fs.String("root-key-file", "", "separately held root-key escrow file")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || *statement == "" || *signature == "" || *public == "" || (*local != (*rootPath != "")) {
		return errors.New("rotation requires statement, signature, new public key; break-glass requires both --local-break-glass and --root-key-file")
	}
	req := upgradegate.OperatorRotationRequest{Store: backupGateConfig(storeConfig(cfg)), StateDirectory: cfg.Upgrade.StateDirectory}
	for _, item := range []struct {
		path string
		dst  *[]byte
	}{{*statement, &req.Statement}, {*signature, &req.Signature}, {*public, &req.NewPublicKey}} {
		raw, err := backupreceipt.ReadPublicArtifact(item.path, 1<<20)
		if err != nil {
			return err
		}
		*item.dst = raw
	}
	parsed, err := backupreceipt.ParseRotation(req.Statement)
	if err != nil {
		return err
	}
	if (parsed.Mode == backupreceipt.LocalBreakGlass) != *local {
		return errors.New("rotation mode differs from explicit local command")
	}
	if *local {
		req.LocalRecoveryRoot, err = crypto.ReadRootKey(*rootPath, "")
		if err != nil {
			return err
		}
		defer crypto.Zero(req.LocalRecoveryRoot)
	}
	state, err := upgradegate.RotateOperator(ctx, req)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Operator rotated; epoch %d, generation %d. Update the configured operator public key. Maintenance retained; prepare fresh evidence before recovery.\n", state.RestoreEpoch, state.Generation)
	return err
}

// writeOperatorStatement writes what the operator has to sign for a rotation. It takes
// public keys only, so the private key can stay on another machine.
func writeOperatorStatement(ctx context.Context, cfg *config.Config, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("upgrade operator statement", flag.ContinueOnError)
	fs.SetOutput(out)
	public := fs.String("new-public-key", "", "next public operator key")
	path := fs.String("out", "", "file to write the unsigned statement to; it must not exist yet")
	local := fs.Bool("local-break-glass", false, "for a rotation that the new key signs, because the prior key is lost")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *public == "" || *path == "" {
		return errors.New("the rotation statement requires --new-public-key FILE and --out FILE")
	}
	newPublicKey, err := backupreceipt.ReadPublicArtifact(*public, 1<<20)
	if err != nil {
		return err
	}
	mode, signer, more := backupreceipt.PriorKeyRotation, "prior", ""
	if *local {
		mode, signer, more = backupreceipt.LocalBreakGlass, "new", " --local-break-glass --root-key-file PATH"
	}
	statement, err := upgradegate.DraftOperatorRotation(ctx, backupGateConfig(storeConfig(cfg)), cfg.Upgrade.StateDirectory, newPublicKey, mode)
	if err != nil {
		return err
	}
	if err := writeNewFile(*path, statement); err != nil {
		return fmt.Errorf("write the rotation statement: %w", err)
	}
	_, err = fmt.Fprintf(out, `Unsigned rotation statement written to %[1]s. Nothing was changed.
Sign exactly this file with the %[2]s operator key. Then stop the server and run:
  hikyo upgrade operator rotate --statement %[5]s --signature FILE --new-public-key %[3]s%[4]s
If the rotation answers "operator transition does not match current authority", make a new statement.
`, *path, signer, freetext.ShellWord(*public), more, freetext.ShellWord(*path))
	return err
}
