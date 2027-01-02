package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// Incident containment (#1039). `incident open` enumerates what a scope leaves
// behind, as items, and holds new grants,
// access rules, credentials and some settings there (except for an adapter); `items` shows each one with its outcome, the owner's
// refusal apart from work not yet run, and a rotation's live state; `resume`
// does the work, running the open items, after you confirm the listed items with
// --yes and prove your account again; `release` lifts one contained account the
// same way (--yes, then a fresh proof); `attest` records a statement the owner did
// not confirm; `close` ends the ledger. Every verb is human-session only.

const incidentBase = api.PathPrefix + "/incidents"

// runIncident executes the incident verbs. Usage, authentication, HTTP and
// rendering errors are returned to the CLI.
func runIncident(ctx context.Context, ios IO, args []string) error {
	sub, rest, err := subverb("incident", args, "list", "open", "show", "items", "resume", "release", "attest", "close")
	if err != nil {
		return err
	}
	var format, scope, account, adapter, after string
	var openOnly, withResiduals, yes, instanceWide bool
	var limit int
	st, flags, err := parseCommon("incident "+sub, ios, rest, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		switch sub {
		case "list":
			fs.BoolVar(&instanceWide, "instance-wide", false, "the open incidents no organisation owns, in place of one organisation's")
		case "open":
			fs.StringVar(&scope, "scope", "", "what to open the incident on: account, org, project or adapter")
			fs.StringVar(&account, "account", "", "the account principal, for --scope account")
			fs.StringVar(&adapter, "adapter", "", "the deployment adapter, for --scope adapter")
		case "items":
			fs.BoolVar(&openOnly, "open", false, "only items that still need work")
			fs.IntVar(&limit, "limit", 0, "items per page, 1 to 500 (0 = the server default of 100)")
			fs.StringVar(&after, "after", "", "continue after this item id, as a previous page printed it")
		case "resume":
			fs.BoolVar(&yes, "yes", false, "confirm the listed open items and run them (it grants no authority and is no proof)")
		case "release":
			fs.BoolVar(&yes, "yes", false, "confirm the release of the named account (it grants no authority and is no proof)")
		case "close":
			fs.BoolVar(&withResiduals, "with-residuals", false, "close although items are open, recording them as residuals")
		}
	})
	if err != nil {
		return err
	}
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	// Syntax before authentication.
	var body any
	switch sub {
	case "list":
		if err := flags.checkNoPositionals("incident list"); err != nil {
			return err
		}
		if instanceWide && flags.Org != "" {
			return failf(ExitUsage, "incident list takes --org or --instance-wide, not both")
		}
	case "open":
		if err := flags.checkNoPositionals("incident open"); err != nil {
			return err
		}
		if err := incidentOpenFlags(scope, account, adapter, flags); err != nil {
			return err
		}
	case "attest":
		if len(flags.positionals) != 2 {
			return failf(ExitUsage, "usage: hikyo incident attest <incident> <item>")
		}
	case "release":
		if len(flags.positionals) != 2 {
			return failf(ExitUsage, "usage: hikyo incident release <incident> <principal> [--yes] [-o table|json]")
		}
	default:
		if len(flags.positionals) != 1 {
			return failf(ExitUsage, "usage: hikyo incident %s <incident>", sub)
		}
	}
	resolved, err := Resolve(st, ios.Env, flags.Flags, ios.Workdir)
	if err != nil {
		return err
	}
	if sub == "open" {
		if body, err = incidentOpenBody(scope, account, adapter, resolved); err != nil {
			return err
		}
	}
	// Every scope but an account incident addresses tenant dimensions (an adapter
	// incident names its org and project too); rebuild its body from IDs once
	// authenticated.
	tenantScope := sub == "open" && scope != "account" || sub == "list" && !instanceWide
	client, _, resolved, err := authenticatedNamedTarget(ctx, st, ios, flags, resolved, !tenantScope)
	if err != nil {
		return err
	}
	listOrg := ""
	if sub == "list" && !instanceWide {
		if listOrg, err = resolved.Require(DimOrg); err != nil {
			return err
		}
	}
	if tenantScope && sub == "open" {
		if body, err = incidentOpenBody(scope, account, adapter, resolved); err != nil {
			return err
		}
	}
	id := url.PathEscape(flags.positional())
	switch sub {
	case "list":
		all, err := incidentList(ctx, client, listOrg)
		if err != nil {
			return err
		}
		return Render(ios.Stdout, f, incidentListTable(all))
	case "open":
		var out apigen.Incident
		if err := client.Do(ctx, http.MethodPost, incidentBase, body, &out); err != nil {
			if scope == "account" {
				return accountIncidentRefusal(err)
			}
			return err
		}
		return Render(ios.Stdout, f, incidentTable(out))
	case "show":
		var out apigen.Incident
		if err := client.Do(ctx, http.MethodGet, incidentBase+"/"+id, nil, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, incidentTable(out))
	case "items":
		query := url.Values{}
		if openOnly {
			query.Set("open_only", "true")
		}
		if limit != 0 {
			query.Set("limit", strconv.Itoa(limit))
		}
		if after != "" {
			query.Set("after", after)
		}
		target := incidentBase + "/" + id + "/items"
		if len(query) > 0 {
			target += "?" + query.Encode()
		}
		var out apigen.IncidentItemList
		if err := client.Do(ctx, http.MethodGet, target, nil, &out); err != nil {
			return err
		}
		if err := Render(ios.Stdout, f, incidentItemTable(out)); err != nil {
			return err
		}
		for _, it := range out.Items {
			if it.ObjectKind == "delivered_plaintext" {
				_, _ = fmt.Fprint(ios.Stderr, deliveredPlaintextSteps)
				break
			}
		}
		if out.NextAfter != nil {
			_, _ = fmt.Fprintf(ios.Stderr, "more items may follow; continue with --after %s\n", *out.NextAfter)
		}
		return nil
	case "resume":
		// The operator sees exactly which items resume will run before anything runs:
		// the open items are listed, and without --yes that listing is all that
		// happens. The call that does the work is never sent unconfirmed.
		open, err := incidentOpenItems(ctx, client, id, flags.Targeting())
		if err != nil {
			return err
		}
		if err := Render(ios.Stderr, FormatTable, incidentItemTable(apigen.IncidentItemList{Items: open})); err != nil {
			return err
		}
		if len(open) == 0 {
			_, err := fmt.Fprintln(ios.Stderr, "no open items: there is nothing to resume")
			return err
		}
		if !yes {
			return failf(ExitRefused, "resume runs the %d open item(s) listed above and cannot be undone; run it again with --yes to confirm", len(open))
		}
		proof, err := ios.readPassword("Account-security proof (your TOTP code, or password if no factor): ")
		if err != nil {
			return err
		}
		var out apigen.IncidentResumeResult
		if err := client.Do(ctx, http.MethodPost, incidentBase+"/"+id+"/resume", incidentResumeRequest(proof, open), &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, Table{
			Columns: []string{"EXAMINED", "CONFIRMED", "REFUSED", "BLOCKED", "UNCONFIRMED", "STALE", "SKIPPED"},
			Rows: [][]string{{strconv.Itoa(int(out.Examined)), strconv.Itoa(int(out.Confirmed)), strconv.Itoa(int(out.Failed)),
				strconv.Itoa(int(out.Blocked)), strconv.Itoa(int(out.Unconfirmed)), strconv.Itoa(int(out.Stale)), strconv.Itoa(int(out.Skipped))}},
			JSON: out,
		})
	case "release":
		principal := flags.positionals[1]
		// Release lifts a containment, so it is never sent unconfirmed.
		if !yes {
			return failf(ExitRefused, "release lifts the containment of %s and restores no session, grant or delegation; run it again with --yes to confirm", principal)
		}
		proof, err := ios.readPassword("Account-security proof (your TOTP code, or password if no factor): ")
		if err != nil {
			return err
		}
		if err := client.Do(ctx, http.MethodPost, incidentBase+"/"+id+"/release", apigen.IncidentReleaseRequest{Principal: principal, Proof: proof}, nil); err != nil {
			return err
		}
		if f == FormatJSON {
			// The route answers with no body; a JSON caller still gets one parseable value.
			return Render(ios.Stdout, f, Table{JSON: incidentReleaseAck{Incident: flags.positional(), Principal: principal, Released: true}})
		}
		_, err = fmt.Fprintf(ios.Stdout, "released %s: it signs in again; no session, grant or delegation was restored\n", principal)
		return err
	case "attest":
		item := url.PathEscape(flags.positionals[1])
		if err := client.Do(ctx, http.MethodPost, incidentBase+"/"+id+"/items/"+item+"/attest", nil, nil); err != nil {
			return err
		}
		if f == FormatJSON {
			// The route answers with no body; a JSON caller still gets one parseable value.
			return Render(ios.Stdout, f, Table{JSON: incidentAttestAck{Incident: flags.positional(), Item: flags.positionals[1], Outcome: apigen.IncidentItemOutcomeAttested}})
		}
		_, err := fmt.Fprintf(ios.Stdout, "attested %s: recorded as stated by you, not confirmed by its owner\n", flags.positionals[1])
		return err
	case "close":
		var out apigen.Incident
		req := apigen.IncidentCloseRequest{WithResiduals: &withResiduals}
		if err := client.Do(ctx, http.MethodPost, incidentBase+"/"+id+"/close", req, &out); err != nil {
			return err
		}
		return Render(ios.Stdout, f, incidentTable(out))
	}
	return failf(ExitInternal, "hikyo incident: unhandled subverb %q", sub)
}

// incidentOpenFlags rejects, before any lookup, an explicit flag that does not
// belong to the scope. Inherited dimensions are not checked here: a scope reads
// only the ones it needs.
func incidentOpenFlags(scope, account, adapter string, flags commonFlags) error {
	switch scope {
	case "account":
		if account == "" || flags.Org != "" || flags.Project != "" || adapter != "" {
			return failf(ExitUsage, "incident open --scope account takes --account only")
		}
	case "org":
		if account != "" || flags.Project != "" || adapter != "" {
			return failf(ExitUsage, "incident open --scope org takes --org only")
		}
	case "project":
		if account != "" || adapter != "" {
			return failf(ExitUsage, "incident open --scope project takes --org and --project")
		}
	case "adapter":
		if adapter == "" || account != "" {
			return failf(ExitUsage, "incident open --scope adapter takes --org, --project and --adapter")
		}
	default:
		return failf(ExitUsage, "incident open requires --scope account, org, project or adapter")
	}
	return nil
}

// incidentOpenBody is the open request for flags incidentOpenFlags accepted. The
// org and project a scope needs come from the resolved target, so --org and
// --project, HIKYO_ORG and HIKYO_PROJECT, the pin file and a context all name them.
func incidentOpenBody(scope, account, adapter string, resolved Resolved) (apigen.IncidentOpenRequest, error) {
	body := apigen.IncidentOpenRequest{ScopeKind: scope}
	dimension := func(dst **string, d Dimension) error {
		v, err := resolved.Require(d)
		if err == nil {
			*dst = &v
		}
		return err
	}
	switch scope {
	case "account":
		body.Principal = &account
		return body, nil
	case "adapter":
		body.Adapter = &adapter
	}
	if err := dimension(&body.Org, DimOrg); err != nil {
		return body, err
	}
	if scope == "org" {
		return body, nil
	}
	return body, dimension(&body.Project, DimProject)
}

// incidentOpenItemPages bounds how many pages the resume confirmation reads, so a
// ledger the surface cannot list in full is refused rather than half confirmed.
const incidentOpenItemPages = 40

// incidentResumeRequest is the resume call for the open items the operator was shown:
// the proof, and the digest of exactly those items, so the server refuses a set
// that changed since.
func incidentResumeRequest(proof string, listed []apigen.IncidentItem) apigen.IncidentResumeRequest {
	ids := make([]string, len(listed))
	for i, it := range listed {
		ids[i] = it.Id
	}
	return apigen.IncidentResumeRequest{Proof: proof, ItemsDigest: api.IncidentItemsDigest(ids)}
}

// incidentOpenItems lists every open item of one incident, page by page.
func incidentOpenItems(ctx context.Context, client *Client, id, targeting string) ([]apigen.IncidentItem, error) {
	var all []apigen.IncidentItem
	after := ""
	// One read past the cap: a full last page carries next_after, so only a
	// non-empty page after it means the ledger is longer than the cap.
	for page := 0; page <= incidentOpenItemPages; page++ {
		limit := "500"
		if page == incidentOpenItemPages {
			limit = "1"
		}
		query := url.Values{"open_only": {"true"}, "limit": {limit}}
		if after != "" {
			query.Set("after", after)
		}
		var out apigen.IncidentItemList
		if err := client.Do(ctx, http.MethodGet, incidentBase+"/"+id+"/items?"+query.Encode(), nil, &out); err != nil {
			return nil, err
		}
		if page == incidentOpenItemPages && len(out.Items) > 0 {
			break
		}
		all = append(all, out.Items...)
		if out.NextAfter == nil || len(out.Items) == 0 {
			return all, nil
		}
		after = *out.NextAfter
	}
	return nil, failf(ExitRefused, "more than %d open items: list them with `hikyo incident items %s --open%s`, attest or resolve some, then resume", len(all), id, targeting)
}

// deliveredPlaintextSteps is the guidance for the item nothing here can
// revoke. docs/operations/incident-containment.md says it in full.
const deliveredPlaintextSteps = `delivered_plaintext: nothing recalls a value already delivered. Rotate it:
  1. List what was readable: the keys of every environment in scope (hikyo values list) and the deliveries and reveals (hikyo audit query).
  2. Issue a new value at the system that accepts it, and revoke the old one there.
  3. Store it (hikyo values set KEY --stdin, then the hikyo values publish --versions command it prints), or run a scheduled rotation (hikyo rotation run-now).
  4. Restart the consumers so they fetch it.
`

// incidentListPages bounds one listing of open incidents.
const incidentListPages = 20

func incidentList(ctx context.Context, client *Client, org string) (apigen.IncidentList, error) {
	all := apigen.IncidentList{Items: []apigen.Incident{}}
	query := url.Values{"limit": {"500"}}
	if org != "" {
		query.Set("org", org)
	}
	// One read past the cap, as incidentOpenItems does: a full last page carries
	// next_after whether or not anything follows it.
	for page := 0; page <= incidentListPages; page++ {
		if page == incidentListPages {
			query.Set("limit", "1")
		}
		var out apigen.IncidentList
		if err := client.Do(ctx, http.MethodGet, incidentBase+"?"+query.Encode(), nil, &out); err != nil {
			return all, err
		}
		if page == incidentListPages && len(out.Items) > 0 {
			break
		}
		all.Items = append(all.Items, out.Items...)
		if out.NextAfter == nil || len(out.Items) == 0 {
			return all, nil
		}
		query.Set("after", *out.NextAfter)
	}
	list := "GET /api/v1/incidents"
	if org != "" {
		list += "?org=" + url.QueryEscape(org)
	}
	return all, failf(ExitRefused, "more than %d open incidents; close some, or page through %s with its after parameter", len(all.Items), list)
}

func incidentListTable(list apigen.IncidentList) Table {
	rows := make([][]string, 0, len(list.Items))
	for _, i := range list.Items {
		open := i.Counts.Pending + i.Counts.Unknown + i.Counts.Blocked
		rows = append(rows, []string{i.Id, i.ScopeKind + ":" + i.ScopeId, i.OpenedAt.UTC().Format("2006-01-02T15:04:05Z"), i.OpenedBy, strconv.Itoa(int(open))})
	}
	return Table{Columns: []string{"ID", "SCOPE", "OPENED", "OPENED BY", "OPEN ITEMS"}, Rows: rows, JSON: list}
}

// accountIncidentRefusal explains the one answer an account incident gives for
// an unknown account and for missing authority. It is the same text for both,
// so it says nothing about which accounts exist.
func accountIncidentRefusal(err error) error {
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != ExitNotFound {
		return err
	}
	return failf(ExitNotFound, "%s; an account incident answers this both for an unknown account and when you lack credential-reset where the account holds access (its organisation, or the instance when it spans several); a session that did not pass multi-factor sign-in is answered the same way (hikyo account factor step-up)", refused.Error())
}

func incidentTable(i apigen.Incident) Table {
	c := i.Counts
	closed := "-"
	if i.ClosedAt != nil {
		closed = i.ClosedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return Table{
		Columns: []string{"ID", "SCOPE", "STATUS", "NOT YET RUN", "REFUSED", "UNCONFIRMED", "BLOCKED", "DONE", "ATTESTED", "OUT OF SCOPE", "CLOSED"},
		Rows: [][]string{{i.Id, i.ScopeKind + ":" + i.ScopeId, i.Status, strconv.Itoa(int(max(c.Pending-c.Refused, 0))), strconv.Itoa(int(c.Refused)), strconv.Itoa(int(c.Unknown)),
			strconv.Itoa(int(c.Blocked)), strconv.Itoa(int(c.Done)), strconv.Itoa(int(c.Attested)), strconv.Itoa(int(c.OutOfScope)), closed}},
		JSON: i,
	}
}

// incidentItemState names an item the way the web does: an item its owner
// refused is a different state from one that has not run yet.
func incidentItemState(it apigen.IncidentItem) string {
	if it.Refused {
		return "refused"
	}
	if it.Outcome == apigen.IncidentItemOutcomePending {
		return "not yet run"
	}
	return string(it.Outcome)
}

func incidentItemTable(list apigen.IncidentItemList) Table {
	rows := make([][]string, 0, len(list.Items))
	for _, it := range list.Items {
		reason, rotation := "-", "-"
		if it.Reason != nil {
			reason = *it.Reason
		}
		if it.ObjectState != nil {
			rotation = *it.ObjectState
		}
		attestable := "no"
		if it.Attestable {
			attestable = "yes"
		}
		name := "-"
		if it.ObjectName != nil {
			name = *it.ObjectName
		}
		rows = append(rows, []string{it.Id, it.ObjectKind + ":" + it.ObjectId, name, incidentItemState(it), reason, rotation, it.OwnerFunction, attestable})
	}
	return Table{Columns: []string{"ID", "OBJECT", "NAME", "STATE", "REASON", "ROTATION", "OWNER", "ATTESTABLE"}, Rows: rows, JSON: list}
}

// incidentAttestAck is attest's -o json output.
type incidentReleaseAck struct {
	Incident  string `json:"incident"`
	Principal string `json:"principal"`
	Released  bool   `json:"released"`
}

type incidentAttestAck struct {
	Incident string                     `json:"incident"`
	Item     string                     `json:"item"`
	Outcome  apigen.IncidentItemOutcome `json:"outcome"`
}
