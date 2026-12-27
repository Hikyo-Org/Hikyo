package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/pairing"
)

const pairingRequestsPath = api.PathPrefix + "/instance/pairing-requests"
const pairingInvitesPath = api.PathPrefix + "/instance/pairing-invites"
const pairingStateLimit = 65536
const pairingRequestFileLimit = 131072

// Preparation addresses only the selected local instance. No remote address is
// accepted until its administrator has manually created an invitation.
func runRemotePairing(ctx context.Context, ios IO, args []string) (returnErr error) {
	sub, rest, err := subverb("remote-pairing", args, "prepare", "accept")
	if err != nil {
		return err
	}
	var outputFile, requestFile, inviteFile, format string
	var dangerous bool
	st, flags, err := parseCommon("remote-pairing "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "prepare" {
			fs.StringVar(&outputFile, "output-file", "", "create a private file containing the pairing code and local continuation")
			fs.BoolVar(&dangerous, "dangerously-print", false, "disclose the pairing code and continuation to stdout")
		} else {
			fs.StringVar(&requestFile, "request-file", "", "private file saved by remote-pairing prepare; otherwise prompt privately")
			fs.StringVar(&inviteFile, "invite-file", "", "private invitation file; otherwise prompt privately")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	if sub == "prepare" {
		if err := flags.checkNoPositionals("remote-pairing prepare"); err != nil {
			return err
		}
		sink, err := ios.prepareDisclosure(disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout})
		if err != nil {
			return failf(ExitRefused, "the pairing code has nowhere to go: %v", err)
		}
		defer sink.AbortOnReturn(&returnErr)
		client, _, err := authenticatedClient(st, ios, flags)
		if err != nil {
			return err
		}
		var out apigen.RemotePairingPrepared
		if err := client.Do(ctx, http.MethodPost, pairingRequestsPath, apigen.PrepareRemotePairingRequest{}, &out); err != nil {
			return err
		}
		raw, err := json.Marshal(out, jsonwire.Stable, jsontext.WithIndent("  "))
		if err != nil {
			return failf(ExitInternal, "encoding the pairing continuation")
		}
		if _, err := sink.WriteOnce("Hikyo pairing code and local continuation", string(raw)); err != nil {
			return failf(ExitRefused, "disclosing the pairing continuation: %v", err)
		}
		if _, err := fmt.Fprintln(ios.Stderr, "Share only the pairing code (the phrase field) with the remote administrator. Keep requester_state private for accepting the invitation on this instance."); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{Columns: []string{"EXPIRES"}, Rows: [][]string{{out.ExpiresAt.Format(time.RFC3339)}}, JSON: struct {
			ExpiresAt time.Time `json:"expires_at"`
		}{out.ExpiresAt}})
	}
	if len(flags.positionals) != 1 {
		return failf(ExitUsage, "usage: hikyo remote-pairing accept <name> [--request-file PATH] [--invite-file PATH]")
	}
	state, err := readPairingContinuation(ios, requestFile)
	if err != nil {
		return err
	}
	invite, err := readPairingInput(ios, inviteFile, "Paste the remote administrator's invitation: ", 8192)
	if err != nil {
		return err
	}
	if err := checkInvitationShape(invite); err != nil {
		return err
	}
	client, _, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	var out apigen.Remote
	if err := client.Do(ctx, http.MethodPost, remotesPath+"/pair", apigen.PairRemoteRequest{
		Name: flags.positionals[0], RequesterState: state, InviteBundle: invite,
	}, &out); err != nil {
		return err
	}
	return Render(ios.Stdout, f, remoteTable(apigen.RemoteList{Items: []apigen.Remote{out}, Count: 1}))
}

func runRemoteInvite(ctx context.Context, ios IO, args []string) (returnErr error) {
	sub, rest, err := subverb("remote-invite", args, "create", "list", "revoke")
	if err != nil {
		return err
	}
	var label, id, outputFile, format string
	var lifetime, credentialLifetime time.Duration
	var dangerous bool
	st, flags, err := parseCommon("remote-invite "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		if sub == "create" {
			fs.StringVar(&label, "label", "", "names the intended peer")
			fs.DurationVar(&lifetime, "lifetime", 10*time.Minute, "invitation validity, at most 1h")
			fs.DurationVar(&credentialLifetime, "credential-lifetime", 30*24*time.Hour, "finite connection credential lifetime")
			fs.StringVar(&outputFile, "output-file", "", "create a private file containing the invitation")
			fs.BoolVar(&dangerous, "dangerously-print", false, "disclose the invitation to stdout")
		}
		if sub == "revoke" {
			fs.StringVar(&id, "id", "", "the invitation to revoke")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("remote-invite " + sub); err != nil {
		return err
	}
	if sub == "revoke" && id == "" {
		return failf(ExitUsage, "usage: hikyo remote-invite revoke --id <invitation-id>")
	}
	if sub != "create" {
		client, _, err := authenticatedClient(st, ios, flags)
		if err != nil {
			return err
		}
		if sub == "revoke" {
			return client.Do(ctx, http.MethodDelete, pairingInvitesPath+"/"+url.PathEscape(id), nil, nil)
		}
		var out apigen.RemotePairingInviteList
		if err := client.Do(ctx, http.MethodGet, pairingInvitesPath, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, pairingInviteTable(out, ios.now()))
	}
	if strings.TrimSpace(label) == "" {
		return failf(ExitUsage, "usage: hikyo remote-invite create --label <peer> [--lifetime 10m] [--credential-lifetime 720h] [--output-file PATH | --dangerously-print]")
	}
	if lifetime < time.Second || lifetime > time.Hour || credentialLifetime <= lifetime || credentialLifetime > 365*24*time.Hour {
		return failf(ExitUsage, "invitation lifetime must be 1s to 1h; connection lifetime must exceed invitation lifetime and be at most 8760h")
	}
	sink, err := ios.prepareDisclosure(disclose.Options{OutputFile: outputFile, DangerouslyPrint: dangerous, Stdout: ios.Stdout})
	if err != nil {
		return failf(ExitRefused, "the invitation has nowhere to go: %v", err)
	}
	defer sink.AbortOnReturn(&returnErr)
	phrase, err := ios.readPassword("Pairing code received from the requester: ")
	if err != nil {
		return failf(ExitRefused, "reading the pairing code: %v", err)
	}
	client, _, err := authenticatedClient(st, ios, flags)
	if err != nil {
		return err
	}
	var out apigen.RemotePairingInviteCreated
	if err := client.Do(ctx, http.MethodPost, pairingInvitesPath, apigen.CreateRemotePairingInviteRequest{
		Phrase: phrase, Label: label,
		InviteLifetimeSeconds: int(lifetime / time.Second), CredentialLifetimeSeconds: int(credentialLifetime / time.Second),
	}, &out); err != nil {
		return err
	}
	if _, err := sink.WriteOnce("Hikyo single-use pairing invitation", out.InviteBundle); err != nil {
		return failf(ExitRefused, "disclosing the invitation: %v", err)
	}
	return Render(ios.Stdout, f, pairingInviteTable(apigen.RemotePairingInviteList{Items: []apigen.RemotePairingInvite{out.Invite}, Count: 1}, ios.now()))
}

func pairingInviteTable(list apigen.RemotePairingInviteList, now time.Time) Table {
	rows := make([][]string, 0, len(list.Items))
	for _, invite := range list.Items {
		state := "pending"
		switch {
		case invite.RevokedAt != nil:
			state = "revoked"
		case invite.ConsumedAt != nil:
			state = "consumed"
		case !now.Before(invite.ExpiresAt):
			state = "expired"
		}
		rows = append(rows, []string{invite.Id, invite.Label, invite.Origin, state, invite.ExpiresAt.Format(time.RFC3339)})
	}
	return Table{Columns: []string{"ID", "LABEL", "ORIGIN", "STATE", "EXPIRES"}, Rows: rows, JSON: list}
}

func readPairingContinuation(ios IO, path string) (string, error) {
	if path == "" {
		return readPairingInput(ios, "", "Paste the private requester_state saved during preparation: ", pairingStateLimit)
	}
	raw, err := readPairingInput(ios, path, "", pairingRequestFileLimit)
	if err != nil {
		return "", err
	}
	var prepared apigen.RemotePairingPrepared
	err = decodeStrictDocument(strings.NewReader(raw), &prepared)
	if err != nil && !errors.Is(err, jsonwire.ErrTrailing) {
		return "", failf(ExitUsage, "the request file must contain the JSON saved by remote-pairing prepare")
	}
	if err != nil || len(prepared.RequesterState) == 0 || len(prepared.RequesterState) > pairingStateLimit {
		return "", failf(ExitUsage, "the request file contains an invalid pairing continuation")
	}
	if !ios.now().Before(prepared.ExpiresAt) {
		return "", failf(ExitRefused, "the pairing continuation expired; prepare a new pairing code")
	}
	return prepared.RequesterState, nil
}

// checkInvitationShape names the two files an operator passes by mistake; the
// server would answer either with an unexplained authentication failure.
func checkInvitationShape(invite string) error {
	_, codeErr := pairing.ParseCode(invite)
	if codeErr == nil || strings.HasPrefix(invite, "{") {
		return failf(ExitUsage, "the invitation file must contain the invitation saved by remote-invite create, not the pairing code or the request file")
	}
	return nil
}

// Sensitive imports use platform-specific ownership and access checks before
// reading a bounded payload from the verified handle.
func readPairingInput(ios IO, path, prompt string, limit int) (string, error) {
	if path == "" {
		value, err := ios.readPassword(prompt)
		if err != nil {
			return "", failf(ExitRefused, "reading pairing input: %v", err)
		}
		value = strings.TrimSpace(value)
		if len(value) == 0 || len(value) > limit {
			return "", failf(ExitUsage, "pairing input must contain 1 to %d bytes", limit)
		}
		return value, nil
	}
	file, err := openPairingInputFile(path)
	if err != nil {
		return "", failf(ExitRefused, "pairing input must be a private regular file owned by you")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(raw) == 0 || len(raw) > limit {
		return "", failf(ExitUsage, "pairing input must contain 1 to %d bytes", limit)
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", failf(ExitUsage, "pairing input cannot be blank")
	}
	return string(raw), nil
}
