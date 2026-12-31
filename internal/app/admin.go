package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// `hikyo admin create` — the first-administrator bootstrap.
//
// It is a CLIENT VERB OF THE SAME BINARY EXECUTED ON THE SERVER HOST, not a
// new mode and not a network endpoint. That siting is the decision: an open
// setup page until claimed was rejected outright, because whoever reaches the
// port first owns the instance, and on a LAN hosting a secrets manager that
// is a race with a catastrophic loser. Seeding administrator credentials from
// environment variables was rejected for the same family of reasons — a
// plaintext seed account by construction, landing in shell history, Compose
// files, `docker inspect` output and process listings.
//
// Ordering is fixed by the encryption-model ADR: the root key must be present and
// the instance initialized before any principal exists. This command
// therefore performs the same fail-closed boot sequence the server does,
// minus the listener.

// AdminUsage is the frozen help text for the local-admin group.
func AdminUsage(w io.Writer) {
	fmt.Fprint(w, `hikyo admin - local host authority (server host only, never over the network)

  hikyo admin create --username USER [--display-name NAME]
                    [--output-file PATH | --dangerously-print]
  hikyo admin reset-credential --principal ID [--factors]
                    [--output-file PATH | --dangerously-print]
  hikyo admin revoke-sessions --confirm
  hikyo admin machine-access --principal ID [--halt-rotations --confirm]
  hikyo admin privacy export --principal ID --output-file PATH
  hikyo admin privacy restrict|erase|release --principal ID --output-file PATH --confirm
  hikyo admin privacy correct --principal ID [--username USER] [--display-name NAME]
                    --output-file PATH --confirm
  hikyo admin privacy reapply --receipt PATH --output-file PATH --confirm
  hikyo admin grant --principal ID --capability CAP
                    [--org ID [--project ID [--env ID]]]
  hikyo admin instance-step-up --mode required|compat
  hikyo admin config status
  hikyo admin config recover --revision NUMBER

For a development datastore, put --dev immediately after the group:
  hikyo admin --dev create --username USER
The production trust domain remains the default.

create mints the first administrator and a single-use credential-establishment
authority. reset-credential is the break-glass recovery path: it mints the same
authority for ANY existing principal, including an instance-capability holder no
network reset can reach, advances that principal's session generation and revokes
its sessions. --factors additionally removes the authenticator, every passkey
and the recovery codes, for an account that lost them; personal values are
purged if that leaves it unqualified. Both create no session and carry no assurance: the holder sets a
password with the authority, then logs in like anyone else. The authority is
never re-displayed - if it lapses, mint a new one here on the host.

revoke-sessions ends every browser, CLI and workspace session and every
developer delegation on the instance, and records one audit event. It changes no
password, factor or grant, so people sign in again. It does not touch machine,
SCIM or remote-instance credentials.

machine-access lists what one account left behind that acts without it: the
service accounts it created with their live credentials, its live developer
delegations and the scheduled rotations under its authority. It is not
everything: it leaves out deployment adapters, dynamic providers and issued
leases, credentials it minted on service accounts others created, and
remote-instance connections and pairing invites. It shows at most 1000 of each
kind and says when there are more. --halt-rotations --confirm also halts those
rotations, in any organisation and without a grant, except those a restore
holds. A halted rotation stops extending the credential it delivered, so replace
that credential before it expires. Nothing is contained and no credential or
session is revoked. The listing goes to stderr.

grant is the break-glass recovery grant: it creates one (principal, capability,
scope) grant under local host authority, naming its target and capability
explicitly, and writes a durable recovery audit record. Like the other commands
here it is not evaluated against a grant, and it is the way out
of the one state the lockout invariant cannot recover from - an instance with no
manage-members holder. It has no network route, and the origin it writes is
break-glass, not manual, so the row is distinguishable on the membership surface
from an ordinary grant.

instance-step-up sets whether instance-admin authority needs a factor hikyo
verifies itself (an authenticator code or an ML-DSA passkey) in the session.
required is refused until an instance administrator has confirmed an
authenticator or an ML-DSA passkey. compat is the audited downgrade, and the way back in when every
such factor is lost. It has no network route.

Delivery follows the print triad. The value goes to the controlling terminal,
or to a file this command creates itself (0600, in a directory you own), or
to stdout only under --dangerously-print. Ordinary stdout is refused even
when stdout is a TTY: under Docker, Kubernetes, systemd or any log shipper
stdout is retained and readable by principals holding neither host access nor
the root key, so 'kubectl logs' would hand a remote reader the authority.
`)
}

// RunAdmin dispatches the local-admin verb group.
func RunAdmin(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer,
	terminalSession *disclose.TerminalSession, terminalError error,
) error {
	if len(args) == 0 {
		AdminUsage(stderr)
		return errors.New("usage: hikyo admin create | reset-credential | revoke-sessions | machine-access | grant | instance-step-up | privacy | config (hikyo admin --help)")
	}
	switch args[0] {
	case "create":
		return runAdminCreate(ctx, cfg, log, args, stderr, terminalSession, terminalError)
	case "reset-credential":
		return runAdminReset(ctx, cfg, log, args, stderr, terminalSession, terminalError)
	case "revoke-sessions":
		return runAdminRevokeSessions(ctx, cfg, log, args, stderr)
	case "machine-access":
		return runAdminMachineAccess(ctx, cfg, log, args, stderr)
	case "privacy":
		return runAdminPrivacy(ctx, cfg, log, args[1:], stderr)
	case "config":
		return runAdminConfig(ctx, cfg, log, args[1:], stderr)
	case "grant":
		return runAdminGrant(ctx, cfg, log, args, stderr)
	case "instance-step-up":
		return runAdminInstanceStepUp(ctx, cfg, log, args, stderr)
	default:
		AdminUsage(stderr)
		return errors.New("usage: hikyo admin create | reset-credential | revoke-sessions | machine-access | grant | instance-step-up | privacy | config (hikyo admin --help)")
	}
}

func prepareDisclosure(options disclose.Options, terminalSession *disclose.TerminalSession, terminalError error) (*disclose.PreparedSink, error) {
	if options.OutputFile == "" && !options.DangerouslyPrint && terminalSession == nil {
		return nil, errors.Join(disclose.ErrNoDestination, terminalError)
	}
	return disclose.Prepare(options, terminalSession)
}

func runAdminCreate(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer,
	terminalSession *disclose.TerminalSession, terminalError error,
) (returnErr error) {
	fs := flag.NewFlagSet("admin create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	username := fs.String("username", "", "the first administrator's login handle")
	displayName := fs.String("display-name", "", "display name (defaults to the username)")
	outputFile := fs.String("output-file", "", "write the authority to a file this command creates (0600)")
	dangerous := fs.Bool("dangerously-print", false, "write the authority to stdout, and to whatever collects it")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *username == "" {
		return errors.New("--username is required")
	}

	// Reserve the destination BEFORE anything is created. Minting first would
	// leave the instance bootstrapped with an authority nobody ever saw.
	deliveryOpts := disclose.Options{OutputFile: *outputFile, DangerouslyPrint: *dangerous}
	sink, err := prepareDisclosure(deliveryOpts, terminalSession, terminalError)
	if err != nil {
		return err
	}
	defer sink.AbortOnReturn(&returnErr)
	// Record the exact prepared delivery mode in the mint event. A value sent
	// to stdout is a different audit fact from one sent to an owner-only file.
	delivery := string(sink.Destination())

	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()

	result, err := auth.BootstrapAdmin(ctx, *username, *displayName, delivery)
	if err != nil {
		return err
	}

	dest, err := sink.WriteOnce(
		fmt.Sprintf("Credential-establishment authority for %s (expires %s)",
			result.Username, result.ExpiresAt.Format("2006-01-02 15:04 MST")),
		result.Authority)
	if err != nil {
		// The administrator exists and the authority is minted, but nobody
		// received it. Say so precisely rather than leaving the operator to
		// guess whether to run this again — running it again would refuse,
		// because the instance now has an account.
		return fmt.Errorf(
			"the administrator %q was created and its authority minted, but delivery failed and the value is now unrecoverable.\n"+
				"Mint a replacement with `hikyo admin reset --username %s` once that verb lands, or restore and retry.\n%w",
			result.Username, result.Username, err)
	}

	fmt.Fprintf(stderr,
		"created administrator %q (principal %s); authority delivered to the %s and expires %s\n",
		result.Username, result.PrincipalID, dest, result.ExpiresAt.Format("2006-01-02 15:04 MST"))
	_, _ = fmt.Fprint(stderr, adminCreateNextSteps(adminHintOrigin(result.ExternalOrigin, cfg), result.Username))
	return nil
}

// adminAuth runs the same fail-closed boot sequence the server does, minus the
// listener, and returns a live Auth plus a cleanup that closes the store. The
// root key is read from the same sources the server uses; `admin` has no
// --root-key-file of its own.
func adminAuth(ctx context.Context, cfg *config.Config, log *slog.Logger) (*service.Auth, func(), error) {
	return adminAuthWithResources(ctx, cfg, log, defaultBootResources())
}

func adminAuthWithResources(ctx context.Context, cfg *config.Config, log *slog.Logger, resources bootResources) (*service.Auth, func(), error) {
	sc := storeConfig(cfg)
	guard := &bootGuard{log: log}
	defer guard.cleanup()
	db, kr, err := openKeyed(ctx, cfg, log, sc, resources, guard)
	if err != nil {
		return nil, nil, err
	}
	kdf, limiter, err := AuthComponents(cfg)
	if err != nil {
		return nil, nil, err
	}
	guard.disarm()
	auth := &service.Auth{DB: db, Keyring: kr, KDF: kdf, Admission: limiter, Log: log}
	auth.SelfConfig = newSelfConfig(cfg, db, kr, auth)
	return auth, func() { _ = resources.closeDatabase(db) }, nil
}

// runAdminReset is the break-glass recovery verb: `hikyo admin reset-credential
// --principal ID`. It mints a credential-establishment authority for any existing
// principal — including an instance-capability holder no network reset can reach
// — on the server's own host under local authority, with no network route. The
// classification-totality invariant keeps that true: `cli:admin` is ClassSystem,
// whose probe contract is network unreachability.
func runAdminReset(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer,
	terminalSession *disclose.TerminalSession, terminalError error,
) (returnErr error) {
	fs := flag.NewFlagSet("admin reset-credential", flag.ContinueOnError)
	fs.SetOutput(stderr)
	principal := fs.String("principal", "", "the target principal id to reset")
	outputFile := fs.String("output-file", "", "write the authority to a file this command creates (0600)")
	dangerous := fs.Bool("dangerously-print", false, "write the authority to stdout, and to whatever collects it")
	factors := fs.Bool("factors", false, "also remove the authenticator, every passkey and the recovery codes")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *principal == "" {
		return errors.New("--principal is required")
	}

	deliveryOpts := disclose.Options{OutputFile: *outputFile, DangerouslyPrint: *dangerous}
	sink, err := prepareDisclosure(deliveryOpts, terminalSession, terminalError)
	if err != nil {
		return err
	}
	defer sink.AbortOnReturn(&returnErr)
	delivery := string(sink.Destination())

	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()

	reset := auth.BreakGlassResetCredential
	if *factors {
		reset = auth.BreakGlassResetFactors
	}
	result, err := reset(ctx, *principal, delivery)
	if err != nil {
		return err
	}
	dest, err := sink.WriteOnce(
		fmt.Sprintf("Credential-establishment authority for %s (expires %s)",
			result.TargetUser, result.ExpiresAt.Format("2006-01-02 15:04 MST")),
		result.Authority)
	if err != nil {
		return fmt.Errorf(
			"the credential for principal %q was reset (its sessions revoked and generation advanced), "+
				"but delivery of the new authority failed and the value is now unrecoverable.\n"+
				"Run this again to mint a fresh authority.\n%w",
			*principal, err)
	}
	fmt.Fprintf(stderr,
		"reset credential for %q (account %s); authority delivered to the %s and expires %s\n",
		result.TargetUser, result.TargetAccount, dest, result.ExpiresAt.Format("2006-01-02 15:04 MST"))
	return nil
}

// runAdminMachineAccess is the break-glass view of what one account left behind
// that acts without it, and the halt of its scheduled rotations.
func runAdminMachineAccess(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin machine-access", flag.ContinueOnError)
	fs.SetOutput(stderr)
	principal := fs.String("principal", "", "the account's principal id")
	halt := fs.Bool("halt-rotations", false, "halt the scheduled rotations that run under this account")
	confirm := fs.Bool("confirm", false, "confirm halting them")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("hikyo admin machine-access: unexpected argument(s) %q", fs.Args())
	}
	if *principal == "" {
		return errors.New("machine-access needs --principal ID")
	}
	if *halt != *confirm {
		return errors.New("halting needs both --halt-rotations and --confirm; listing takes neither")
	}
	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()
	access, err := auth.BreakGlassMachineAccess(ctx, domain.PrincipalID(*principal), *halt)
	return reportMachineAccess(stderr, *principal, *halt, access, err)
}

// reportMachineAccess prints the listing, or after a failure what the halt had
// done at least: a page whose commit was not confirmed may be halted too.
func reportMachineAccess(w io.Writer, principal string, halt bool, access service.MachineAccess, err error) error {
	if err == nil {
		printMachineAccess(w, principal, halt, access)
		return nil
	}
	if halt && !errors.Is(err, service.ErrHostPrincipalUnknown) {
		_, _ = fmt.Fprintf(w, "halted at least %d rotations before the failure (at least %d held by a restore, not halted)\n", access.Halted, access.Held)
	}
	return err
}

func printMachineAccess(w io.Writer, principal string, halt bool, access service.MachineAccess) {
	when := func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return t.UTC().Format(time.RFC3339)
	}
	count := func(n int, more bool) string {
		if more {
			return fmt.Sprintf("more than %d, only these listed", n)
		}
		return strconv.Itoa(n)
	}
	_, _ = fmt.Fprintf(w, "machine access of %s\nservice accounts it created: %s\n", principal, count(len(access.ServiceAccounts), access.MoreServiceAccounts))
	for _, account := range access.ServiceAccounts {
		_, _ = fmt.Fprintf(w, "  %s %q %s\n", account.ID, account.Name, scopeLabel(account.Scope))
		for _, c := range account.Credentials {
			_, _ = fmt.Fprintf(w, "    live credential %s %s expires %s\n", c.ID, c.Kind, when(c.ExpiresAt))
		}
	}
	_, _ = fmt.Fprintf(w, "live developer delegations: %s\n", count(len(access.DeveloperCredentials), access.MoreDeveloperCredentials))
	for _, c := range access.DeveloperCredentials {
		_, _ = fmt.Fprintf(w, "  %s %s expires %s\n", c.ID, scopeLabel(c.Scope), when(c.ExpiresAt))
	}
	_, _ = fmt.Fprintf(w, "scheduled rotations under its authority: %s\n", count(len(access.Rotations), access.MoreRotations))
	running := 0
	for _, r := range access.Rotations {
		if !r.RestoreHeld && r.State != "halted" {
			running++
		}
		held := ""
		if r.RestoreHeld && r.State != "halted" {
			held = " (held by a restore: NOT halted)"
			if r.State == "active" {
				held = " (held by a restore: NOT halted, and it can run once the hold is released)"
			}
		}
		expires := ""
		if r.CredentialExpiresAt != "" {
			expires = " delivered credential expires " + r.CredentialExpiresAt
			if r.CredentialPossiblyUntil != "" {
				expires += ", possibly until " + r.CredentialPossiblyUntil
			}
		}
		_, _ = fmt.Fprintf(w, "  %s %s %s%s%s\n", r.ID, scopeLabel(r.Scope), r.State, expires, held)
	}
	if access.Partial() {
		_, _ = fmt.Fprintln(w, "PARTIAL: there is more than this lists. A halt covers every rotation no restore holds, listed or not.")
	}
	if halt {
		_, _ = fmt.Fprintf(w, "halted %d rotations; %d are held by a restore and were NOT halted. Nothing else changed: revoke credentials and sessions separately.\n", access.Halted, access.Held)
		_, _ = fmt.Fprintln(w, "A halted rotation no longer extends the credential it delivered: replace that credential before it expires.")
		if running > 0 {
			_, _ = fmt.Fprintf(w, "%d listed rotations are not halted: they were created, resumed or released from a restore hold meanwhile. Run it again.\n", running)
		}
		if access.MoreRotations {
			_, _ = fmt.Fprintln(w, "The rotations past the listed ones were not checked again: run it again until it halts 0 rotations.")
		}
	} else {
		_, _ = fmt.Fprintln(w, "Nothing changed. Add --halt-rotations --confirm to stop the rotations.")
	}
}

// runAdminRevokeSessions ends every human session on the instance (DEC-22).
func runAdminRevokeSessions(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin revoke-sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	confirm := fs.Bool("confirm", false, "confirm ending every session and developer delegation on the instance")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("hikyo admin revoke-sessions: unexpected argument(s) %q", fs.Args())
	}
	if !*confirm {
		return errors.New("revoke-sessions signs out every user and ends every developer delegation: pass --confirm")
	}
	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()
	result, err := auth.BreakGlassRevokeAllSessions(ctx)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "revoked %d sessions and %d developer credentials across %d people\n",
		result.Sessions, result.DeveloperCredentials, result.Principals)
	return nil
}

// runAdminGrant is the break-glass recovery grant: `hikyo admin grant
// --principal ID --capability CAP [--org ... --project ... --env ...]`.
//
// It is the ONLY authorization path in the system not evaluated against a
// grant (permission-model ADR § Evaluation 6), and it exists for exactly one state
// the lockout invariant cannot recover from in-product: an instance, or an
// org, whose last `manage-members` holder is gone. Host access plus the root
// key already means full control-plane compromise per the threat model, so
// this adds no attacker capability — what it adds is a way back in that is
// structurally unreachable from the network.
func runAdminGrant(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin grant", flag.ContinueOnError)
	fs.SetOutput(stderr)
	principal := fs.String("principal", "", "the target principal id")
	capability := fs.String("capability", "", "the capability atom to grant")
	org := fs.String("org", "", "org id (omit for an instance-scope grant)")
	project := fs.String("project", "", "project id (requires --org)")
	env := fs.String("env", "", "environment id (requires --project)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	// Both are required and neither is inferable: the ADR requires this path
	// to name its target principal and capability EXPLICITLY, so there is no
	// default target and no default capability here by design.
	if *principal == "" || *capability == "" {
		return errors.New("--principal and --capability are both required: a break-glass grant names its target and capability explicitly")
	}
	scope := domain.Scope{
		Org:     domain.OrgID(*org),
		Project: domain.ProjectID(*project),
		Env:     domain.EnvID(*env),
	}
	if _, err := scope.Level(); err != nil {
		return errors.New("--org, --project and --env form a chain: name each level above the one you address")
	}

	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()

	grants := &service.Grants{DB: auth.DB}
	res, err := grants.BreakGlassGrant(ctx, service.GrantSpec{
		Target:     domain.PrincipalID(*principal),
		Capability: domain.Capability(*capability),
		Scope:      scope,
	})
	if err != nil {
		return err
	}
	// The grant id, not the capability value: there is nothing secret here, and
	// the operator needs the id to revoke it again through the ordinary surface.
	var verb string
	switch res.Outcome {
	case service.GrantCreated():
		verb = "created"
	case service.GrantOriginAdded():
		verb = "origin added"
	case service.GrantUnchanged():
		verb = "unchanged"
	default:
		return fmt.Errorf("invalid grant outcome %q", res.Outcome)
	}
	fmt.Fprintf(stderr, "break-glass grant %s: %s (%s at %s) for %s\n",
		verb, res.GrantID, *capability, scopeLabel(scope), *principal)
	return nil
}

func runAdminInstanceStepUp(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin instance-step-up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mode := fs.String("mode", "", "required or compat")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *mode != "required" && *mode != "compat" {
		return errors.New("--mode must be required or compat")
	}
	auth, closeDB, err := adminAuth(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeDB()
	changed, err := auth.SetInstanceStepUp(ctx, *mode == "required")
	if err != nil {
		return err
	}
	state := "already"
	if changed {
		state = "now"
	}
	_, err = fmt.Fprintf(stderr, "instance-admin step-up is %s %s\n", state, *mode)
	return err
}

// scopeLabel renders a scope for the operator's confirmation line.
func scopeLabel(s domain.Scope) string {
	switch {
	case s.Env != "":
		return string(s.Org) + "/" + string(s.Project) + "/" + string(s.Env)
	case s.Project != "":
		return string(s.Org) + "/" + string(s.Project)
	case s.Org != "":
		return string(s.Org)
	default:
		return "instance"
	}
}

// adminHintOrigin is the running server's stated origin. Without one, a --dev
// command prints its own default, which assumes the dev server kept the default
// listener; a production command would have to guess, so it prints a placeholder.
func adminHintOrigin(attested string, cfg *config.Config) string {
	switch {
	case attested != "":
		return attested
	case cfg.Dev:
		return cfg.ExternalOrigin
	default:
		return "<instance-url>"
	}
}

// adminCreateNextSteps is right for containers and systemd hosts alike: --device
// works anywhere, --local signs in with the password over HTTPS (containers
// included) but only while the account has no enrolled factor.
func adminCreateNextSteps(origin, username string) string {
	// A CLI that has not trusted an https origin refuses to log in without a
	// verification choice; http is loopback development and takes none.
	// How to verify the server is the operator's policy, so the command leaves it
	// open; MODE pasted unchanged is refused.
	mode, note := " --tls-mode MODE", "Replace MODE with how this deployment verifies the server: system-ca for a publicly trusted certificate, "+
		"pq-ca with --ca-file for an ML-DSA-65 chain, or spki with --tls-profile compat to pin a classical certificate. "+
		"Add --tls-profile compat too if the server offers only classical TLS key exchange. "+
		"A machine that already trusts the server logs in with --name set to the name it uses and no trust flags; "+
		"to change its mode or profile, remove that entry with `hikyo context delete --instance <name>` first.\n"
	if strings.HasPrefix(origin, "http://") {
		mode, note = "", ""
	}
	return fmt.Sprintf("next: on the administrator's own machine, establish the credential with the authority above, then sign in\n"+
		"in the browser at %s or run `hikyo login %s --device%s`, which also works from another machine.\n"+
		"`hikyo login %s --local --as %s%s` signs in with the account password over HTTPS, in containers too, until the account enrolls a factor.\n"+
		"%s", origin, origin, mode, origin, username, mode, note)
}
