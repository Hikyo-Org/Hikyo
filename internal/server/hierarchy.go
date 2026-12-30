package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/delivery"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/scimproto"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// The hierarchy transport (#48): Project, Environment and Folder handlers,
// plus the organisation rename and delete that complete the org surface.
//
// These handlers return a bare domain error on every refusal instead of
// building one of twenty near-identical per-operation refusal objects. The
// strict server routes that error to writeHandlerError, which is the SAME
// uniform writer every other refusal goes through — so the "fixed message per
// code" rule is enforced in one place rather than restated eighty times, and a
// handler cannot invent a status the sentinels are built to hide. The contract
// still decides which statuses exist per operation; the contract tests
// validate the actual wire response against it.
//
// Every method hands the service a raw artifact (service.Bearer) and never a
// resolved principal: identity is resolved inside the transaction that
// authorizes the operation, or the decision about who the caller is would sit
// on the far side of a transaction boundary from the authorization trusting it.

// ProjectService, EnvironmentService and FolderService are the domain surfaces
// this transport exposes. Scopes are addressed as domain.Scope — the same shape
// authorize() takes — so a wrong-depth address is refused at the chokepoint
// rather than silently widened here.
type ProjectService interface {
	Create(ctx context.Context, actor service.Actor, org domain.OrgID, name string) (service.Project, error)
	Get(ctx context.Context, actor service.Actor, scope domain.Scope) (service.Project, error)
	List(ctx context.Context, actor service.Actor, org domain.OrgID) ([]service.Project, error)
	Rename(ctx context.Context, actor service.Actor, scope domain.Scope, name string) (service.Project, error)
	SetIdentity(ctx context.Context, actor service.Actor, scope domain.Scope, hue *int, mark *string) (service.Project, error)
	SetIdentityImage(ctx context.Context, actor service.Actor, scope domain.Scope, contentType string, body []byte) (service.Project, error)
	ClearIdentityImage(ctx context.Context, actor service.Actor, scope domain.Scope) (service.Project, error)
	IdentityImage(ctx context.Context, actor service.Actor, scope domain.Scope) (service.ChromeImage, error)
	Delete(ctx context.Context, actor service.Actor, scope domain.Scope) error
}

type EnvironmentService interface {
	Parameters(context.Context, service.Actor, domain.Scope) (map[string]string, error)
	SetParameter(context.Context, service.Actor, domain.Scope, string, string, bool) error
	Get(ctx context.Context, actor service.Actor, scope domain.Scope) (service.Environment, error)
	List(ctx context.Context, actor service.Actor, scope domain.Scope) ([]service.Environment, error)
	// The Confirming methods carry a request's confirm_widening: the
	// principals a create or rename gives access through member access rules
	// selecting environments by name (#1447). CloneConfirming is
	// create-with-clone-at-creation (#50), separate because a clone reports
	// what it could not take.
	CreateConfirming(ctx context.Context, actor service.Actor, scope domain.Scope, name string, acks []string, confirm []domain.PrincipalID) (service.Environment, error)
	CloneConfirming(ctx context.Context, actor service.Actor, scope domain.Scope, name, sourceEnvID string, acks []string, confirm []domain.PrincipalID) (service.Environment, service.CloneResult, error)
	RenameConfirming(ctx context.Context, actor service.Actor, scope domain.Scope, name string, acks []string, confirm []domain.PrincipalID) (service.Environment, error)
	Reorder(ctx context.Context, actor service.Actor, scope domain.Scope, ordered []string) ([]service.Environment, error)
	DeleteConfirming(ctx context.Context, actor service.Actor, scope domain.Scope, confirm []domain.PrincipalID) error
}

type FolderService interface {
	Create(ctx context.Context, actor service.Actor, scope domain.Scope, path string, acks []string) (service.Folder, error)
	Get(ctx context.Context, actor service.Actor, scope domain.Scope, id string) (service.Folder, error)
	List(ctx context.Context, actor service.Actor, scope domain.Scope) ([]service.Folder, error)
	Rename(ctx context.Context, actor service.Actor, scope domain.Scope, id, path string, acks []string) (service.Folder, error)
	Delete(ctx context.Context, actor service.Actor, scope domain.Scope, id string) error
}

// writeRequestError renders the strict server's request-decode leg. A body the
// generated decoder cannot read is a shape failure, decided before any tenant
// resolution — the one class permitted to name the offending member, and here
// there is nothing finer to name than the body itself.
func (a *API) writeRequestError(w http.ResponseWriter, r *http.Request, _ error) {
	// The generated handler could not bind the request — for the SCIM wire that
	// means a body that is not a JSON object at all. That refusal must still be
	// ranked BEHIND authentication: an identity provider presenting no
	// credential, or the wrong one, gets the uniform 401 and learns nothing
	// about the shape of what it sent. Only an authenticated caller is told the
	// body was malformed, and then in the RFC 7644 shape rather than Hikyo's.
	//
	// The operation is read from the CONTEXT the admission middleware attached,
	// not matched again: this leg only ever runs on a request that already
	// passed contract validation, and one match per request is the rule.
	if operation, ok := api.OperationFromContext(r.Context()); ok && api.IsSCIMWireOperation(operation.ID) {
		a.writeSCIMRequestError(w, r,
			scimproto.ErrInvalidSyntax("The request body is not a valid SCIM resource."))
		return
	}
	writeError(w, wirePolicyForCode(apigen.ErrorCodeBadRequest), "body")
}

// writeBindingError refuses a parameter the generated router could not bind.
// Contract validation has already passed, and it reads only the first value of
// a repeated parameter, so in practice that parameter was sent twice.
func (a *API) writeBindingError(w http.ResponseWriter, r *http.Request, err error) {
	if operation, ok := api.OperationFromContext(r.Context()); ok && api.IsSCIMWireOperation(operation.ID) {
		a.writeSCIMRequestError(w, r, scimproto.ErrInvalidValue("A request parameter is not valid."))
		return
	}
	detail := ""
	var repeated *apigen.TooManyValuesForParamError
	if errors.As(err, &repeated) {
		detail = repeated.ParamName
	}
	writeError(w, wirePolicyForCode(apigen.ErrorCodeBadRequest), detail)
}

// writeSCIMRequestError renders a pre-handler refusal on a SCIM wire route,
// RANKED BEHIND AUTHENTICATION: an identity provider presenting no credential
// learns nothing about the body it sent.
func (a *API) writeSCIMRequestError(w http.ResponseWriter, r *http.Request, refusal *scimproto.Error) {
	org, binding := chi.URLParam(r, "org"), chi.URLParam(r, "binding")
	err := a.afterAuth(r.Context(), org, binding, refusal)
	if errors.Is(err, admission.ErrOverloaded) {
		a.writeHandlerError(w, r, err)
		return
	}
	e := scimError(err)
	w.Header().Set("Content-Type", scimproto.MediaType)
	w.WriteHeader(e.Status)
	if encodeErr := jsonwire.Encode(w, e.Body()); encodeErr != nil {
		a.fault(r.Context(), "render a SCIM request error", encodeErr)
	}
}

// writeHandlerError renders a refusal a handler returned as an error. The cause
// is logged only where it is a fault: a 404 or a 409 is the system working.
//
// The log names the CONTRACT OPERATION rather than a hand-written label. Every
// handler that returned a bare error used to carry its own string ("local
// login", "list orgs"), which is a second name for the operation that can drift
// from the first; the contract already has the authoritative one.
func (a *API) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	policy := wireErrorFor(err)
	var refusal *deliveryRefusal
	if policy.code == apigen.ErrorCodeNotFound && errors.As(err, &refusal) {
		w.Header().Set(delivery.RefusalHeader, delivery.RefusalVersion)
	}
	op, ok := api.OperationFromContext(r.Context())
	name := op.ID
	if !ok {
		name = "unrouted request"
	}
	if policy.code == apigen.ErrorCodeInternal {
		a.fault(r.Context(), name, err)
	} else if cause, refused := adapter.ConnectionDiagnosis(err); refused && a.Log != nil {
		// The answer is from a fixed list, so the operator needs the cause to
		// help: the same error text a fault would log.
		a.Log.WarnContext(r.Context(), "connection test refused", "operation", name, "cause", cause)
	} else if a.Log != nil {
		// A refusal is the system working, so it is not a fault; but under
		// --dev the debug level is where an operator reading the access log
		// learns WHICH conflict a uniform 409 was. Only bounded, typed fields:
		// the operation id, the wire code, and the caller-safe detail that the
		// wire already carries (or "" when the refusal carries none). Never the
		// error chain: a service or provider error may quote request material.
		a.Log.DebugContext(r.Context(), "refusal", "operation", name, "code", string(policy.code), "detail", safeDetailOf(err))
	}
	// A service refusal may carry a caller-safe detail (the clone abort names
	// the stranded keys; a duplicate-item refusal names the duplicate; the
	// protected-destination refusal names the caller's own destination id).
	// errorBody honours it only for policies that explicitly allow safe detail, so
	// a detail on any other code is dropped — and detail is only ever set by an explicit
	// SafeDetail carrier, so a plain refusal on those codes still stays uniform.
	// A Surface-2 secret-scanning refusal (#74) carries a typed findings array
	// alongside the bad_request code: each blocked field's locator, rule id and a
	// fresh content-bound acknowledgement token. It is machine-consumable and
	// frozen; never the matched text.
	// A folder move that widens access through member access rules (ADR D9)
	// carries the count, and for a member manager who gains what, alongside
	// its conflict code. Decided after authorization.
	var wide interface {
		Widening() (int, []service.WideningGain)
	}
	if errors.As(err, &wide) && policy.code == apigen.ErrorCodeConflict {
		body := policy.body(err)
		body.Error.Widening = wireWidening(wide.Widening())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(policy.status)
		_ = jsonwire.Encode(w, body)
		return
	}
	var sf interface{ Findings() []service.Finding }
	if errors.As(err, &sf) {
		body := policy.body(err)
		if fs := wireScanFindings(sf.Findings()); len(fs) > 0 {
			body.Error.Findings = &fs
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(policy.status)
		_ = jsonwire.Encode(w, body)
		return
	}
	// A copy that failed part-way says what it had already committed. Never on
	// an unauthenticated refusal, which stays uniform.
	var partial *service.CopyPartialError
	if errors.As(err, &partial) && policy.code != apigen.ErrorCodeUnauthenticated {
		body := policy.body(err)
		committed := wireCopyResult(partial.Result)
		body.Error.PartialCopy = &committed
		writeErrorBody(w, policy, body)
		return
	}
	writeError(w, policy, safeDetailOf(err))
}

// ---------------------------------------------------------------------------
// Organisation — the by-id mutations
// ---------------------------------------------------------------------------

func (a *API) RenameOrg(ctx context.Context, req apigen.RenameOrgRequestObject) (apigen.RenameOrgResponseObject, error) {
	// Acknowledgements ignored: org names are not secret-scanned (#74).
	org, err := a.Orgs.Rename(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org), req.Body.Name)
	if err != nil {
		return nil, err
	}
	return apigen.RenameOrg200JSONResponse(wireOrg(org)), nil
}

func (a *API) DeleteOrg(ctx context.Context, req apigen.DeleteOrgRequestObject) (apigen.DeleteOrgResponseObject, error) {
	if err := a.Orgs.Delete(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org)); err != nil {
		return nil, err
	}
	return apigen.DeleteOrg204Response{}, nil
}

// ---------------------------------------------------------------------------
// Project
// ---------------------------------------------------------------------------

func (a *API) ListProjects(ctx context.Context, req apigen.ListProjectsRequestObject) (apigen.ListProjectsResponseObject, error) {
	projects, err := a.Projects.List(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org))
	if err != nil {
		return nil, err
	}
	items := make([]apigen.Project, 0, len(projects))
	for _, p := range projects {
		items = append(items, wireProject(p))
	}
	return apigen.ListProjects200JSONResponse{Items: items, Count: len(items)}, nil
}

func (a *API) CreateProject(ctx context.Context, req apigen.CreateProjectRequestObject) (apigen.CreateProjectResponseObject, error) {
	// Acknowledgements ignored: project names are not secret-scanned (#74).
	project, err := a.Projects.Create(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org), req.Body.Name)
	if err != nil {
		return nil, err
	}
	return apigen.CreateProject201JSONResponse(wireProject(project)), nil
}

func (a *API) GetProject(ctx context.Context, req apigen.GetProjectRequestObject) (apigen.GetProjectResponseObject, error) {
	project, err := a.Projects.Get(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	return apigen.GetProject200JSONResponse(wireProject(project)), nil
}

func (a *API) RenameProject(ctx context.Context, req apigen.RenameProjectRequestObject) (apigen.RenameProjectResponseObject, error) {
	// Acknowledgements ignored: project names are not secret-scanned (#74).
	project, err := a.Projects.Rename(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), req.Body.Name)
	if err != nil {
		return nil, err
	}
	return apigen.RenameProject200JSONResponse(wireProject(project)), nil
}

func (a *API) DeleteProject(ctx context.Context, req apigen.DeleteProjectRequestObject) (apigen.DeleteProjectResponseObject, error) {
	if err := a.Projects.Delete(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project)); err != nil {
		return nil, err
	}
	return apigen.DeleteProject204Response{}, nil
}

// ---------------------------------------------------------------------------
// Environment
// ---------------------------------------------------------------------------

func (a *API) ListEnvironments(ctx context.Context, req apigen.ListEnvironmentsRequestObject) (apigen.ListEnvironmentsResponseObject, error) {
	envs, err := a.Environments.List(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	return revalidatable(wireEnvironmentList(envs), req.Params.IfNoneMatch)
}

func (a *API) CreateEnvironment(ctx context.Context, req apigen.CreateEnvironmentRequestObject) (apigen.CreateEnvironmentResponseObject, error) {
	env, err := a.Environments.CreateConfirming(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), req.Body.Name, derefAcks(req.Body.Acknowledgements), confirmWidening(req.Body.ConfirmWidening))
	if err != nil {
		return nil, err
	}
	return apigen.CreateEnvironment201JSONResponse(wireEnvironment(env)), nil
}

func (a *API) ReorderEnvironments(ctx context.Context, req apigen.ReorderEnvironmentsRequestObject) (apigen.ReorderEnvironmentsResponseObject, error) {
	envs, err := a.Environments.Reorder(ctx, service.Bearer(bearer(ctx)),
		projectScope(req.Org, req.Project), req.Body.EnvironmentIds)
	if err != nil {
		return nil, err
	}
	return apigen.ReorderEnvironments200JSONResponse(wireEnvironmentList(envs)), nil
}

func (a *API) GetEnvironment(ctx context.Context, req apigen.GetEnvironmentRequestObject) (apigen.GetEnvironmentResponseObject, error) {
	env, err := a.Environments.Get(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment))
	if err != nil {
		return nil, err
	}
	return apigen.GetEnvironment200JSONResponse(wireEnvironment(env)), nil
}

func (a *API) RenameEnvironment(ctx context.Context, req apigen.RenameEnvironmentRequestObject) (apigen.RenameEnvironmentResponseObject, error) {
	env, err := a.Environments.RenameConfirming(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), req.Body.Name, derefAcks(req.Body.Acknowledgements), confirmWidening(req.Body.ConfirmWidening))
	if err != nil {
		return nil, err
	}
	return apigen.RenameEnvironment200JSONResponse(wireEnvironment(env)), nil
}

func (a *API) DeleteEnvironment(ctx context.Context, req apigen.DeleteEnvironmentRequestObject) (apigen.DeleteEnvironmentResponseObject, error) {
	err := a.Environments.DeleteConfirming(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment),
		confirmWidening(req.Params.ConfirmWidening))
	if err != nil {
		return nil, err
	}
	return apigen.DeleteEnvironment204Response{}, nil
}

// ---------------------------------------------------------------------------
// Folder
// ---------------------------------------------------------------------------

func (a *API) ListFolders(ctx context.Context, req apigen.ListFoldersRequestObject) (apigen.ListFoldersResponseObject, error) {
	folders, err := a.Folders.List(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	items := make([]apigen.Folder, 0, len(folders))
	for _, f := range folders {
		items = append(items, wireFolder(f))
	}
	return apigen.ListFolders200JSONResponse{Items: items, Count: len(items)}, nil
}

func (a *API) CreateFolder(ctx context.Context, req apigen.CreateFolderRequestObject) (apigen.CreateFolderResponseObject, error) {
	folder, err := a.Folders.Create(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), req.Body.Path, derefAcks(req.Body.Acknowledgements))
	if err != nil {
		return nil, err
	}
	return apigen.CreateFolder201JSONResponse(wireFolder(folder)), nil
}

func (a *API) GetFolder(ctx context.Context, req apigen.GetFolderRequestObject) (apigen.GetFolderResponseObject, error) {
	folder, err := a.Folders.Get(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), req.Folder)
	if err != nil {
		return nil, err
	}
	return apigen.GetFolder200JSONResponse(wireFolder(folder)), nil
}

func (a *API) RenameFolder(ctx context.Context, req apigen.RenameFolderRequestObject) (apigen.RenameFolderResponseObject, error) {
	folder, err := a.Folders.Rename(ctx, service.Bearer(bearer(ctx)),
		projectScope(req.Org, req.Project), req.Folder, req.Body.Path, derefAcks(req.Body.Acknowledgements))
	if err != nil {
		return nil, err
	}
	return apigen.RenameFolder200JSONResponse(wireFolder(folder)), nil
}

func (a *API) DeleteFolder(ctx context.Context, req apigen.DeleteFolderRequestObject) (apigen.DeleteFolderResponseObject, error) {
	err := a.Folders.Delete(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), req.Folder)
	if err != nil {
		return nil, err
	}
	return apigen.DeleteFolder204Response{}, nil
}
