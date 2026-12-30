// Package api is the HTTP contract.
//
// `openapi.yaml` beside this file is the single source of truth for every
// consumer — the Go server types, the TypeScript client, the oasdiff freeze
// gate — and it is embedded here so a running server validates traffic
// against exactly the bytes CI diffed, never against a copy that drifted.
//
// The document is hand-written and reviewed like code: the api-cli-surface
// ADR's version promise covers behaviour (authorization formula, side
// effects, idempotency, error semantics), and no schema differ can police
// that. What CI *can* police is that the document and the Go registries agree
// — see the cross-check tests beside this file.
//
// After any openapi.yaml change, regenerate the Go types from the repo root, in
// this order (omitzero-overlay.yaml makes optional properties `omitzero`, which
// encoding/json/v2 needs to keep present empty values; see api/omitzero):
//
//	go run ./api/omitzero
//	go tool oapi-codegen --config api/oapi-codegen.yaml api/openapi.yaml
package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/Hikyo-Org/hikyo/internal/operation"
)

// SpecYAML is the contract as authored. Exported so tooling (the oasdiff
// gate's fixtures, the TypeScript generator's freshness check) reads one copy.
//
//go:embed openapi.yaml
var SpecYAML []byte

// Revision is this server's API revision, advertised at `/api/v1/meta`. A
// client compares an operation's `x-hikyo-min-revision` against it and refuses
// unsupported verbs naming the server version — a bare version string is not
// the mechanism, the per-operation registry is.
//
// Revision 2 introduces the definitions Git-flow operations. Every pre-existing
// operation remains revision 1; clients gate only the new verbs on revision 2.
// Revision 3 adds environment parameter operations and delivery snapshot revision
// metadata. Existing operation minimums remain stable for older clients.
// Revision 4 adds public runtime maintenance status.
// Revision 5 adds delivery-target condition reporting (report, tombstone,
// list) and its `/meta` protocol capability.
// Revision 6 adds SSH user certificates (#155): CAs, profiles, issuance,
// revocation, the host trust bundle and the KRL.
// Revision 7 adds transit: managed-key lifecycle and the cryptographic
// data plane (#156, transit ADR).
// Revision 7 adds the private PKI (#154): instance CA issuers and certificate
// profiles, and environment-scoped certificate issuance.
// Revision 7 adds generic file destinations (#164): file-target operations,
// the bound client's report and the delivery `target` parameter.
// Revision 8 adds member access rules: rule list, create and revoke, and the
// folder-move widening confirmation on key metadata updates and definitions
// apply. Revision 7 had already shipped in nightlies without them.
// Revision 9 requires authenticated per-value snapshot receipts when offline
// disclosures are reconciled. Legacy unsigned records must be regenerated.
// Revision 10 adds bounded online-only developer credentials.
// Revision 11 adds social-only credential establishment, password mutation,
// and the authenticated local-credential inventory.
// Revision 12 adds manual remote invitations, PAKE redemption, and key-bound
// directory pairing. Existing operations retain their first-appearance minima.
// Revision 13 adds instance audit trail query and export.
// Revision 14 adds the editable org and project identity. Revision 13 had
// already shipped in v1.0.0 without it.
// Revision 15 adds per-developer personal values (#1235): the owner's list,
// set, reveal and delete, the members list and member delete, the delivery
// overlay fields and developer-credential personal consent.
// Revision 16 adds the email invitation of an existing account: send, list,
// revoke, preview and accept (#1207).
// Revision 17 adds scheduled credential rotation configuration (#148): create,
// list, show, pause, resume and delete. Execution arrives in a later slice.
// Revision 18 adds run-now and the runs list of a rotation, and the delete's
// `abandon` flag (#148).
// Revision 19 adds the scheduled-rotation health counts to the retention health
// read, the `restore_hold` flag of a rotation, its `release-hold` route and the
// `credential_valid_until` of a revoke_refused or quarantine run with its
// `credential_valid_until_lower_bound` flag (#148).
// Revision 20 adds the OIDC provider's directory lifecycle settings (profile,
// write-only signing secret, endpoint URL) and the signed lifecycle event route.
// It also adds, to a scheduled rotation, the fixed-word `halt_reason`, its
// `last_run` and the `owed_drop_runs` counts (#148).
// Revision 21 adds the server-side "Who can...?" resolver, rule.resolve (#1474).
// Revision 21 also adds member access rules over all projects (#1446): the
// `project_mode` of a rule's `where`. A create with `project_mode` `all` lists
// exactly the organisation's current projects (owner decision R2).
// Revision 22 adds pairing protocol v2: the single-request redemption of an
// invitation and the response proof of a paired directory answer (#1130).
// Revision 22 also binds a rule's environment selectors by name (#1447): the
// `names` of a rule's environment axis, a rule's `fault`, the
// `confirm_widening` of an environment create, clone and rename, and the
// environment DELETE's `confirm_widening` query parameter with its 400 for a
// malformed one.
// Revision 22 also adds the incident ledger routes: open, show, list items,
// resume, attest and close (#1039).
// Revision 23 bounds the finished rows of the lease, approval-request and
// developer-credential listings and adds their optional `history_truncated`.
// Revision 23 adds the delivery `omit_snapshot_receipts` parameter. Revision 22
// had already shipped in nightlies without it. Older servers ignore it.
// Revision 23 also adds the environment signals `sparse` parameter, which older
// servers ignore too.
// Revision 24 adds a service account's allowed networks: the list replacement,
// the list on the account, the caller's own address on the account listing and
// the last working and last refused address of a credential.
// Revision 25 adds the atomic removal of an organisation member (#1832). Revision
// 24 had already shipped in a nightly without it.
// Revision 26 adds the caller's own affordances: `can_edit` and
// `can_edit_declaration` on a listed value cell and `can_reset_credential` on a
// grant listing (#1803). Revision 25 had already shipped in a nightly without
// them. Older servers omit them. Revision 26 also adds discarding the caller's
// own pending drafts. Revision 26 also adds the cancel of a preparing instance
// configuration apply (#1786).
// Revision 26 also adds the advisory verdict on a staged draft (#1799).
// Revision 26 also declares the conflict an adapter connection test answers,
// for an unreachable receiver and the refusals that already could (#1820).
// Revision 26 also adds a remote's `connection_kind`.
// Revision 26 also adds `partial_copy` on a copy that fails part-way (#1846).
// Revision 26 also adds `abandon_cleanup` to the adapter and dynamic provider
// credential revocations, which now refuse while cleanup still needs the
// credential (#1039).
// Revision 26 also flags deprecated keys on delivered, exported and listed
// values (#1805).
// Revision 26 also adds `delivery-target-report/2`, which admits the
// `TrustDegraded` condition (#1676).
// Revision 27 bounds the access-request queue by liveness instead of age and
// adds its optional `history_truncated` and `live_total`.
// Revision 28 pages the certificate and SSH certificate lists: optional
// `limit` and `after`, `next_after` and `history_truncated`.
// Revision 28 adds `lookup_only` to an instance configuration apply (#2320),
// the list of open incidents and an incident item's `object_name` (#1835).
// Revision 28 also adds the audit `key` filter and, on a query, the
// newest-first `order` (#1828). Older servers ignore both.
// Revision 28 also adds `totp_code` to the local login request (#1783).
// Revision 28 adds `self_approval_refused` on a listed change-approval
// request.
const Revision = 28

// CLILoginCodeRequiredDetail is the `cli_login_factor_required` detail of a CLI
// password sign-in that needs an authenticator code. The CLI matches it exactly
// to ask for one.
const CLILoginCodeRequiredDetail = "an enrolled factor is required; enter an authenticator code with hikyo login <instance-url> --local, or use hikyo login <instance-url> --device"

// PathPrefix is the URL version prefix. A future break gets `/api/v2`; v1
// explicitly does not plan one.
const PathPrefix = "/api/v1"

// scimMediaType is RFC 7644's content type. It is spelled here rather than
// imported from internal/scimproto because api may not depend on internal.
const scimMediaType = "application/scim+json"

// Extension keys. Each is cross-checked against a Go registry in CI, so the
// document cannot describe an authorization posture the code does not have.
const (
	extClass       = "x-hikyo-class"
	extOperation   = "x-hikyo-operation"
	extFormula     = "x-hikyo-formula"
	extArtifacts   = "x-hikyo-artifacts"
	extMinRevision = "x-hikyo-min-revision"
	// extReauth marks an operation gated on fresh proof of a pre-existing
	// credential (spec social-signin 3.1). It is an object naming the body
	// members that carry the proof and when the proof is required; the reader
	// checks the declaration against the request schema, and the isolation
	// suite drives every marked operation's service without its proof.
	extReauth = "x-hikyo-reauth"
	// ReauthAccountSecurity is the one reauth class the contract names.
	ReauthAccountSecurity = "account-security"
	// ExtOpenEnum marks an enum declared OPEN: it may gain values additively
	// and every generated consumer must tolerate unknown ones. Open enums
	// deliberately carry no `enum` keyword, so runtime validation tolerates
	// growth rather than rejecting a newer server's response.
	ExtOpenEnum = "x-extensible-enum"
)

var (
	loadOnce   sync.Once
	doc        *openapi3.T
	router     routers.Router
	operations map[string]Operation
	loadErr    error
)

// scimJSONDecoder teaches the request validator to read `application/scim+json`
// (RFC 7644 §3.1). kin-openapi ships decoders for `application/json` and a few
// others and refuses anything else outright, so without this every SCIM request
// is rejected as an unsupported content type before its schema is even
// consulted — a 400 that looks like the identity provider's fault and is not.
//
// The bytes ARE JSON; only the media type differs, so the decoder is the JSON
// one. It is registered once, beside the document load, because the validator
// is a package-level singleton and a decoder registered later would apply to
// some requests and not others.
func scimJSONDecoder(body io.Reader, _ http.Header, _ *openapi3.SchemaRef, _ openapi3filter.EncodingFn) (any, error) {
	// The protocol's own 1 MiB bound applies LATER, in the handler. Contract
	// validation runs first and materializes the whole body, so without a bound
	// here a pre-auth request could exhaust memory before anything checked its
	// size. Read one byte past the bound: a short read proves it fits.
	limited := io.LimitReader(body, SCIMBodyBound+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > SCIMBodyBound {
		return nil, errors.New("api: the SCIM request body exceeds the bound")
	}
	var decoded any
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	if err := json.UnmarshalDecode(dec, &decoded); err != nil {
		return nil, err
	}
	// A single decode stops at the end of the first JSON value, so
	// `{"a":1}{"b":2}` would validate as `{"a":1}` and the handler would parse
	// something the contract never saw. Require the reader to be spent.
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("api: trailing content after the SCIM request body")
	}
	return decoded, nil
}

// SCIMBodyBound is the largest SCIM request body this server accepts
// (ops-catalogue SCIM § "Wire request body cap": 256 KiB, fixed). It is
// declared here, at the FIRST place that materializes one, and re-stated by the
// protocol package's own check so the two cannot drift apart silently.
const SCIMBodyBound = 256 << 10

func load() {
	openapi3filter.RegisterBodyDecoder(scimMediaType, scimJSONDecoder)
	// The bound profile is checked HERE, not only in tests: kin-openapi's
	// generic validation happily accepts a prohibited dialect or a legacy
	// `nullable`, so without this the runtime would enforce a document the
	// freeze policy would refuse. The two must agree about what the contract
	// even is.
	if loadErr = CheckProfile(SpecYAML); loadErr != nil {
		loadErr = fmt.Errorf("api: openapi.yaml violates the bound 3.1 profile: %w", loadErr)
		return
	}
	loader := &openapi3.Loader{IsExternalRefsAllowed: false}
	doc, loadErr = loader.LoadFromData(SpecYAML)
	if loadErr != nil {
		loadErr = fmt.Errorf("api: load openapi.yaml: %w", loadErr)
		return
	}
	if loadErr = doc.Validate(loader.Context); loadErr != nil {
		loadErr = fmt.Errorf("api: openapi.yaml is not a valid document: %w", loadErr)
		return
	}
	operations, loadErr = collectOperations(doc)
	if loadErr != nil {
		return
	}
	router, loadErr = gorillamux.NewRouter(doc)
	if loadErr != nil {
		loadErr = fmt.Errorf("api: build router: %w", loadErr)
	}
}

// Warm parses and validates the embedded contract. Server boot calls it before
// opening a listener so no request pays the one-time document load cost.
func Warm() error {
	loadOnce.Do(load)
	return loadErr
}

// Doc returns the parsed contract. It fails loudly rather than serving
// unvalidated traffic: an unparseable embedded document is a build defect.
func Doc() (*openapi3.T, error) {
	if err := Warm(); err != nil {
		return nil, err
	}
	return doc, nil
}

// Operation is one immutable row of the contract registry, derived from the
// document rather than restated in Go — one source, no drift. Request
// accessors share rows without cloning (#514); slice fields stay private so a
// consumer cannot mutate authorization policy process-wide.
type Operation struct {
	ID          string
	Method      string
	Path        string
	Class       string
	AuthzOp     string
	formula     []string
	artifacts   []string
	MinRevision int
	// Reauth is the x-hikyo-reauth declaration; the zero value (Class "")
	// means the operation is not reauthentication-gated.
	Reauth ReauthGate
	// Secured reports whether the operation inherits the document's session
	// security requirement. An operation that clears it with `security: []`
	// is a pre-authentication path and must be classified as one.
	Secured bool
}

const (
	ArtifactNone                = operation.ArtifactNone
	ArtifactHumanSession        = operation.ArtifactHumanSession
	ArtifactMachineCredential   = operation.ArtifactMachineCredential
	ArtifactDeveloperCredential = operation.ArtifactDeveloperCredential
	ArtifactSCIMCredential      = operation.ArtifactSCIMCredential
	ArtifactInstanceCredential  = operation.ArtifactInstanceCredential
	ArtifactLocal               = operation.ArtifactLocal
)

// AdmitsArtifact reports whether the operation's OpenAPI declaration admits
// the authenticated artifact class. The declaration is a closed allowlist.
func (o Operation) AdmitsArtifact(class string) bool {
	return slices.Contains(o.artifacts, class)
}

// Formula returns a copy of the authorization formula declared for this row.
func (o Operation) Formula() []string {
	return append([]string(nil), o.formula...)
}

// Artifacts returns a copy of the authenticated artifact allowlist.
func (o Operation) Artifacts() []string {
	return append([]string(nil), o.artifacts...)
}

// AuthorizationOperationAdmitsArtifact reports whether any contract operation
// mapped to the named authorization operation admits class. The HTTP path uses
// its exact operation row; this derived view preserves the same contract at
// in-process chokepoint calls where no request operation exists.
func AuthorizationOperationAdmitsArtifact(id, class string) (admitted, described bool) {
	loadOnce.Do(load)
	if loadErr != nil {
		return false, false
	}
	for _, op := range operations {
		if op.AuthzOp != id {
			continue
		}
		described = true
		if op.AdmitsArtifact(class) {
			admitted = true
		}
	}
	return admitted, described
}

type operationContextKey struct{}

// OperationFromContext returns the contract row attached at HTTP admission.
// Absence means an in-process caller rather than an unclassified HTTP route.
func OperationFromContext(ctx context.Context) (Operation, bool) {
	op, ok := ctx.Value(operationContextKey{}).(Operation)
	if !ok || op.ID == "" {
		return Operation{}, false
	}
	return op, true
}

func withOperation(ctx context.Context, op Operation) context.Context {
	if op.ID == "" {
		return ctx
	}
	ctx = context.WithValue(ctx, operationContextKey{}, op)
	ctx = operation.WithNetwork(ctx)
	var contract operation.Contract
	var err error
	if op.AuthzOp == "" {
		contract, err = operation.NewArtifactContract(op.ID, op.artifacts)
	} else {
		contract, err = operation.NewContract(op.ID, op.AuthzOp, op.formula, op.artifacts)
	}
	if err != nil {
		panic(err)
	}
	return operation.WithContract(ctx, contract)
}

// Operations returns every operation in the contract, keyed by operationId.
func Operations() (map[string]Operation, error) {
	_, err := Doc()
	if err != nil {
		return nil, err
	}
	out := make(map[string]Operation, len(operations))
	for id, op := range operations {
		out[id] = op
	}
	return out, nil
}

func collectOperations(d *openapi3.T) (map[string]Operation, error) {
	global := len(d.Security) > 0
	out := map[string]Operation{}
	for path, item := range d.Paths.Map() {
		for method, op := range item.Operations() {
			var err error
			row := Operation{
				ID:      op.OperationID,
				Method:  method,
				Path:    path,
				Secured: global,
			}
			if op.Security != nil {
				row.Secured = len(*op.Security) > 0
			}
			if row.Class, err = extString(op.Extensions, extClass); err != nil {
				return nil, fmt.Errorf("api: %s %s: %w", method, path, err)
			}
			if row.AuthzOp, err = optionalString(op.Extensions, extOperation); err != nil {
				return nil, fmt.Errorf("api: %s %s: %w", method, path, err)
			}
			if row.formula, err = optionalStrings(op.Extensions, extFormula); err != nil {
				return nil, fmt.Errorf("api: %s %s: %w", method, path, err)
			}
			if row.artifacts, err = extStrings(op.Extensions, extArtifacts); err != nil {
				return nil, fmt.Errorf("api: %s %s: %w", method, path, err)
			}
			if len(row.artifacts) == 0 {
				return nil, fmt.Errorf("api: %s %s: extension %s must declare at least one artifact class", method, path, extArtifacts)
			}
			if row.MinRevision, err = extInt(op.Extensions, extMinRevision); err != nil {
				return nil, fmt.Errorf("api: %s %s: %w", method, path, err)
			}
			if row.Reauth, err = readReauthGate(op); err != nil {
				return nil, fmt.Errorf("api: %s %s: %w", method, path, err)
			}
			if row.ID == "" {
				return nil, fmt.Errorf("api: %s %s has no operationId", method, path)
			}
			if _, dup := out[row.ID]; dup {
				return nil, fmt.Errorf("api: duplicate operationId %q", row.ID)
			}
			out[row.ID] = row
		}
	}
	return out, nil
}

// ErrNoRoute reports a request that the contract does not describe. It is a
// distinct error because the response differs from a malformed request: an
// undescribed path is a 404, a described path with a bad body is a 400.
var ErrNoRoute = errors.New("api: no route in the contract matches this request")

// ValidationError wraps a contract violation with the request member that
// caused it. The member name is safe to return to the caller: request-shape
// validation happens before any tenant resolution, so it reveals nothing
// about what exists or who may reach it.
type ValidationError struct {
	Member string
	// Allowed lists the contract's enum values when the member violated an
	// enum; they come from the schema, never from the request.
	Allowed []string
	Err     error
}

func (e *ValidationError) Error() string { return e.Err.Error() }
func (e *ValidationError) Unwrap() error { return e.Err }

type resolvedRequest struct {
	request *http.Request
	route   *routers.Route
	params  map[string]string
	op      Operation
}

func resolveRequest(r *http.Request) (*resolvedRequest, error) {
	loadOnce.Do(load)
	if loadErr != nil {
		return nil, loadErr
	}
	route, params, err := router.FindRoute(r)
	if err != nil {
		return nil, ErrNoRoute
	}
	if route == nil || route.Operation == nil {
		return nil, fmt.Errorf("api: matched route %q has no OpenAPI operation", r.URL.Path)
	}
	op, ok := operations[route.Operation.OperationID]
	if !ok {
		return nil, fmt.Errorf("api: matched operation %q is absent from the contract registry", route.Operation.OperationID)
	}
	return &resolvedRequest{request: r, route: route, params: params, op: op}, nil
}

// MatchedRequest is one request's single resolution through the contract:
// the route the OpenAPI router matched, its path parameters, and the shared
// immutable operation row. The mutable kin-openapi values stay attempt-local
// and never enter a request context.
type MatchedRequest struct {
	request *http.Request
	route   *routers.Route
	params  map[string]string
	op      Operation
}

// ValidatedRequest carries the original request and its shared operation row
// proven by its validation. Its fields are private, so another package cannot
// construct an alternate row or attach one to a different request.
type ValidatedRequest struct {
	request *http.Request
	op      Operation
}

// MatchRequest resolves a request through the embedded contract exactly once.
// A request the contract does not describe is ErrNoRoute — the caller's 404,
// distinct from a described route carrying a bad request.
func MatchRequest(r *http.Request) (*MatchedRequest, error) {
	resolved, err := resolveRequest(r)
	if err != nil {
		return nil, err
	}
	return &MatchedRequest{
		request: resolved.request,
		route:   resolved.route,
		params:  resolved.params,
		op:      resolved.op,
	}, nil
}

// Operation returns the shared immutable contract row this request matched.
// Consumers may hold and read it but must not mutate its slice fields.
func (m *MatchedRequest) Operation() Operation { return m.op }

// PathParam returns one path parameter as the contract route matched it, for
// middleware that answers before the router hands the request to a handler.
func (m *MatchedRequest) PathParam(name string) string { return m.params[name] }

// Validate checks the matched request against the contract and reports the
// offending member on failure. The request is validated AS MATCHED: a caller
// that replaces r.Body on the same *http.Request between MatchRequest and
// Validate (the SCIM wire body bound does) is honoured; one that swaps in a
// different request must match again.
//
// Authentication is deliberately NOT evaluated here: the security scheme is
// satisfied by resolving a session row inside the request's own transaction
// at the authorization chokepoint, never by a middleware that decides
// "authenticated" before one exists. The filter is told to accept every
// security requirement so it validates shape only. Only successful validation
// returns a value capable of attaching the matched operation to context.
func (m *MatchedRequest) Validate() (*ValidatedRequest, error) {
	return m.validate(IsSCIMWireOperation(m.op.ID))
}

// ValidateWithoutBody is Validate with the body excluded, for a request whose
// over-bound body the server refuses UNREAD (the delivery-target report's
// 413): path, query and headers are still checked, and the returned request
// carries the operation row, so artifact admission and authorization run on
// the refusal exactly as on an accepted request. The caller must never read
// the body from it.
func (m *MatchedRequest) ValidateWithoutBody() (*ValidatedRequest, error) {
	return m.validate(true)
}

func (m *MatchedRequest) validate(excludeBody bool) (*ValidatedRequest, error) {
	input := &openapi3filter.RequestValidationInput{
		Request:    m.request,
		PathParams: m.params,
		Route:      m.route,
		Options: &openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
			// The SCIM WIRE routes' bodies are validated by the protocol layer,
			// after the provisioning credential authenticates — not here.
			//
			// Contract validation runs before any credential is resolved, so a
			// body check here answers an unauthenticated caller with a Hikyo 400
			// describing what is wrong with their request. The wire's contract
			// is that nothing about a request is answered before the caller has
			// proved they may ask; the uniform 401 is the whole answer.
			//
			// Nothing is lost: the SCIM body schema is deliberately open
			// (`additionalProperties: true`, no required members), so this
			// check only ever rejected "not a JSON object" — which
			// `scimproto.DecodeUser`/`DecodeGroup`/`ParsePatch` reject
			// themselves, post-auth, as an RFC 7644 `invalidSyntax`.
			ExcludeRequestBody: excludeBody,
		},
	}
	if err := openapi3filter.ValidateRequest(m.request.Context(), input); err != nil {
		return nil, &ValidationError{Member: offendingMember(err), Allowed: allowedValues(err), Err: err}
	}
	return &ValidatedRequest{request: m.request, op: m.op}, nil
}

// Operation returns the immutable operation row proven by validation.
func (v *ValidatedRequest) Operation() Operation {
	if v == nil {
		return Operation{}
	}
	return v.op
}

// Request returns the request that passed validation with its immutable
// operation row attached. It deliberately accepts no request or context: a
// caller cannot validate route A and attach that result to request B.
func (v *ValidatedRequest) Request() *http.Request {
	if v == nil || v.request == nil {
		return nil
	}
	return v.request.WithContext(withOperation(v.request.Context(), v.op))
}

// IsSCIMWireOperation reports whether a contract operation is one of the
// identity provider's own protocol endpoints, as opposed to the SCIM
// ADMINISTRATION surface (which is ordinary domain surface under a human
// session and is validated pre-auth like everything else).
//
// The two families are told apart by their operation-id shape, which is a
// convention this function makes load-bearing: wire operations are
// `scim<Verb>`, administration operations are `<verb>Scim<Noun>`. The contract
// cross-check test pins that both families are non-empty, so a renamed
// operation cannot silently move a route from one side to the other.
func IsSCIMWireOperation(operationID string) bool {
	return strings.HasPrefix(operationID, "scim")
}

// ValidateResponse checks a recorded response against the contract. This is
// the CI wire-response duty: contract tests assert what actually went over
// the socket, not what a handler intended.
func ValidateResponse(r *http.Request, status int, header http.Header, body []byte) error {
	resolved, err := resolveRequest(r)
	if err != nil {
		return err
	}
	return openapi3filter.ValidateResponse(r.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request:    r,
			PathParams: resolved.params,
			Route:      resolved.route,
			Options: &openapi3filter.Options{
				AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
			},
		},
		Status: status,
		Header: header,
		Body:   io.NopCloser(bytes.NewReader(body)),
		Options: &openapi3filter.Options{
			AuthenticationFunc:    openapi3filter.NoopAuthenticationFunc,
			IncludeResponseStatus: true,
		},
	})
}

// jsonPointerInReason recovers the offending member from a schema error.
//
// Under the 3.1 profile kin-openapi validates through a 2020-12 engine and
// reports the location inside SchemaError.Reason (`at "/username"`) rather
// than in the structured JSONPointer, which comes back empty. Reading it out
// of the message is a version-coupled shortcut, so
// TestRequestValidationReportsTheOffendingMember pins it: a kin-openapi
// upgrade that changes the phrasing fails the build instead of quietly
// degrading every `bad_request` detail to "body".
var jsonPointerInReason = regexp.MustCompile(`at "(/[^"]*)"`)

// allowedValues returns the enum values of the schema the request violated, so
// the refusal can say what would have been accepted.
func allowedValues(err error) []string {
	// Body members only: parameter refusals keep their pinned bare-name detail.
	var reqErr *openapi3filter.RequestError
	if errors.As(err, &reqErr) && reqErr.Parameter != nil {
		return nil
	}
	var found []*openapi3.SchemaError
	collectEnumFailures(err, &found)
	// A single enum failure is unambiguous; several (a oneOf of enums) would
	// name one branch's members as though they were the only ones allowed.
	if len(found) != 1 {
		return nil
	}
	schemaErr := found[0]
	allowed := make([]string, 0, len(schemaErr.Schema.Enum))
	for _, v := range schemaErr.Schema.Enum {
		allowed = append(allowed, fmt.Sprint(v))
	}
	return allowed
}

// collectEnumFailures walks the error tree, because a $ref wrapped in allOf
// surfaces as an outer allOf SchemaError that holds the enum failure below it.
func collectEnumFailures(err error, found *[]*openapi3.SchemaError) {
	if err == nil {
		return
	}
	var multi openapi3.MultiError
	if errors.As(err, &multi) {
		for _, inner := range multi {
			collectEnumFailures(inner, found)
		}
		return
	}
	var schemaErr *openapi3.SchemaError
	if !errors.As(err, &schemaErr) {
		return
	}
	if schemaErr.SchemaField == "enum" && schemaErr.Schema != nil {
		*found = append(*found, schemaErr)
		return
	}
	collectEnumFailures(errors.Unwrap(schemaErr), found)
}

func offendingMember(err error) string {
	var reqErr *openapi3filter.RequestError
	if !errors.As(err, &reqErr) {
		return "request"
	}
	if reqErr.Parameter != nil {
		return reqErr.Parameter.Name
	}
	var schemaErr *openapi3.SchemaError
	if errors.As(reqErr.Err, &schemaErr) {
		if path := schemaErr.JSONPointer(); len(path) > 0 {
			return path[len(path)-1]
		}
	}
	if m := jsonPointerInReason.FindStringSubmatch(err.Error()); m != nil {
		if segments := strings.Split(strings.TrimPrefix(m[1], "/"), "/"); segments[0] != "" {
			return segments[len(segments)-1]
		}
	}
	return "body"
}

func extString(ext map[string]any, key string) (string, error) {
	v, err := optionalString(ext, key)
	if err != nil {
		return "", err
	}
	if v == "" {
		return "", fmt.Errorf("missing required extension %s", key)
	}
	return v, nil
}

// Reauth presence rules: WHEN the proof members must carry a value.
const (
	// ReauthRequired: one member, a required string in the schema.
	ReauthRequired = "required"
	// ReauthSelected: two or more optional string members; the service
	// selects which one the account's standing credentials make the proof
	// (a confirmed TOTP code where one stands, else the password) and refuses
	// a request without it.
	ReauthSelected = "selected"
	// ReauthSession: one optional string member, required for every session
	// caller unless a live establish stamp authorizes first local-credential
	// creation. Local host authority, which has no session, is also exempt.
	ReauthSession = "session"
	// ReauthWhenValue: one optional string member, required when the body
	// member `member` carries one of `values`.
	ReauthWhenValue = "when-value"
	// ReauthWhenChanged: one optional string member, required when the body
	// member `member` changes the stored value.
	ReauthWhenChanged = "when-changed"
)

// ReauthGate is an operation's x-hikyo-reauth declaration.
type ReauthGate struct {
	Class    string
	Proof    []string
	Presence string
	Member   string
	Values   []string
}

// readReauthGate reads and checks x-hikyo-reauth against the operation's
// required JSON request body: every proof member is a string, required or
// optional exactly as the presence rule says, and a conditioning member
// exists (with its values in its declared enum, closed or open).
func readReauthGate(op *openapi3.Operation) (ReauthGate, error) {
	raw, ok := op.Extensions[extReauth]
	if !ok {
		return ReauthGate{}, nil
	}
	fail := func(format string, args ...any) (ReauthGate, error) {
		return ReauthGate{}, fmt.Errorf("extension %s: %s", extReauth, fmt.Sprintf(format, args...))
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return fail("must be an object {class, proof, presence[, member, values]}")
	}
	var gate ReauthGate
	for key, value := range obj {
		switch key {
		case "class", "presence", "member":
			text, ok := value.(string)
			if !ok {
				return fail("%s must be a string", key)
			}
			switch key {
			case "class":
				gate.Class = text
			case "presence":
				gate.Presence = text
			default:
				gate.Member = text
			}
		case "proof", "values":
			list, ok := value.([]any)
			if !ok {
				return fail("%s must be a list of strings", key)
			}
			for _, item := range list {
				text, ok := item.(string)
				if !ok || text == "" {
					return fail("%s must be a list of non-empty strings", key)
				}
				if key == "proof" {
					gate.Proof = append(gate.Proof, text)
				} else {
					gate.Values = append(gate.Values, text)
				}
			}
		default:
			return fail("unknown member %q", key)
		}
	}
	if gate.Class != ReauthAccountSecurity {
		return fail("class must be %q", ReauthAccountSecurity)
	}
	if op.RequestBody == nil || op.RequestBody.Value == nil || !op.RequestBody.Value.Required {
		return fail("needs a required request body to carry the proof")
	}
	media := op.RequestBody.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil || media.Schema.Value == nil {
		return fail("needs a JSON request body schema")
	}
	schema := media.Schema.Value
	required := map[string]bool{}
	for _, name := range schema.Required {
		required[name] = true
	}
	for _, member := range gate.Proof {
		prop := schema.Properties[member]
		if prop == nil || prop.Value == nil || !prop.Value.Type.Is(openapi3.TypeString) {
			return fail("proof member %q is not a string member of the request body", member)
		}
	}
	optionalOnly := func() error {
		for _, member := range gate.Proof {
			if required[member] {
				return fmt.Errorf("extension %s: proof member %q is required in the schema but presence %q makes it conditional", extReauth, member, gate.Presence)
			}
		}
		return nil
	}
	conditioned := gate.Presence == ReauthWhenValue || gate.Presence == ReauthWhenChanged
	if !conditioned && (gate.Member != "" || gate.Values != nil) {
		return fail("member and values belong to a conditional presence only")
	}
	switch gate.Presence {
	case ReauthRequired:
		if len(gate.Proof) != 1 || !required[gate.Proof[0]] {
			return fail("presence %q needs exactly one proof member, required in the schema", gate.Presence)
		}
	case ReauthSelected:
		if len(gate.Proof) < 2 {
			return fail("presence %q needs two or more proof members to select from", gate.Presence)
		}
		if err := optionalOnly(); err != nil {
			return ReauthGate{}, err
		}
	case ReauthSession, ReauthWhenValue, ReauthWhenChanged:
		if len(gate.Proof) != 1 {
			return fail("presence %q needs exactly one proof member", gate.Presence)
		}
		if err := optionalOnly(); err != nil {
			return ReauthGate{}, err
		}
	default:
		return fail("presence must be one of required, selected, session, when-value, when-changed")
	}
	if conditioned {
		prop := schema.Properties[gate.Member]
		if gate.Member == "" || prop == nil || prop.Value == nil {
			return fail("presence %q names member %q, which the request body does not declare", gate.Presence, gate.Member)
		}
		if gate.Presence == ReauthWhenChanged && gate.Values != nil {
			return fail("presence %q takes no values", gate.Presence)
		}
		if gate.Presence == ReauthWhenValue {
			if len(gate.Values) == 0 {
				return fail("presence %q needs the values that require the proof", gate.Presence)
			}
			declared := map[string]bool{}
			for _, value := range prop.Value.Enum {
				if text, ok := value.(string); ok {
					declared[text] = true
				}
			}
			if open, ok := prop.Value.Extensions[ExtOpenEnum].([]any); ok {
				for _, value := range open {
					if text, ok := value.(string); ok {
						declared[text] = true
					}
				}
			}
			for _, value := range gate.Values {
				if !declared[value] {
					return fail("value %q is not declared on member %q", value, gate.Member)
				}
			}
		}
	}
	return gate, nil
}

func optionalString(ext map[string]any, key string) (string, error) {
	raw, ok := ext[key]
	if !ok {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("extension %s is not a string", key)
	}
	return s, nil
}

func extStrings(ext map[string]any, key string) ([]string, error) {
	out, err := optionalStrings(ext, key)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, fmt.Errorf("missing required extension %s", key)
	}
	return out, nil
}

func optionalStrings(ext map[string]any, key string) ([]string, error) {
	raw, ok := ext[key]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("extension %s is not a list", key)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("extension %s holds a non-string entry", key)
		}
		out = append(out, s)
	}
	return out, nil
}

func extInt(ext map[string]any, key string) (int, error) {
	raw, ok := ext[key]
	if !ok {
		return 0, fmt.Errorf("missing required extension %s", key)
	}
	switch v := raw.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("extension %s is not an integer", key)
		}
		return int(v), nil
	case uint64:
		return int(v), nil
	default:
		return 0, fmt.Errorf("extension %s is not an integer (%T)", key, raw)
	}
}
