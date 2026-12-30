package server

import (
	"context"
	"errors"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// The access transport (#55): grants, role templates, membership inspection
// and the two `project-settings` knobs.
//
// The grant's scope IS the addressed path, never a body field. A
// body-supplied scope would let a caller authorized at one depth write a
// grant at another — the whole authorization formula defeated by a JSON
// member — so the scope is built from the path parameters only, exactly as
// the hierarchy transport does, and the chokepoint refuses a depth mismatch.
//
// Like every other handler here these return a bare domain error on refusal
// and let the uniform writer decide the status: an unauthorized grant read
// answers byte-identically to a nonexistent org.

// GrantService is the domain surface this transport exposes.
type GrantService interface {
	Create(ctx context.Context, actor service.Actor, spec service.GrantSpec) (service.GrantResult, error)
	Revoke(ctx context.Context, actor service.Actor, spec service.GrantSpec) error
	List(ctx context.Context, actor service.Actor, scope domain.Scope) ([]service.Membership, error)
	CanResetCredential(ctx context.Context, actor service.Actor, scope domain.Scope) (bool, error)
	ApplyTemplate(ctx context.Context, actor service.Actor, template domain.Template, principal domain.PrincipalID, scope domain.Scope) ([]service.GrantResult, error)
	InviteMember(ctx context.Context, actor service.Actor, spec service.InviteSpec) (service.InvitationResult, error)
	RemoveMember(ctx context.Context, actor service.Actor, org domain.OrgID, target domain.PrincipalID) (service.RemovedMember, error)
}

// SettingsService is the `project-settings` surface.
type SettingsService interface {
	GetCapacity(ctx context.Context, actor service.Actor, scope domain.Scope) (service.ProjectCapacity, error)
	SetCapacity(ctx context.Context, actor service.Actor, scope domain.Scope, want service.CapacityUpdate) (service.ProjectCapacity, error)
	GetMachineReveal(ctx context.Context, actor service.Actor, scope domain.Scope) (service.MachineRevealSettings, error)
	SetMachineReveal(ctx context.Context, actor service.Actor, scope domain.Scope, enabled bool) (service.MachineRevealSettings, error)
	GetEnvironment(ctx context.Context, actor service.Actor, scope domain.Scope) (service.EnvironmentSettings, error)
	SetEnvironment(ctx context.Context, actor service.Actor, scope domain.Scope, want service.EnvironmentSettings) (service.EnvironmentSettings, error)
}

// RetentionSettingsService is the org cap and project override surface.
type RetentionSettingsService interface {
	GetOrg(ctx context.Context, actor service.Actor, orgID domain.OrgID) (service.RetentionPolicy, error)
	SetOrg(ctx context.Context, actor service.Actor, orgID domain.OrgID, want service.RetentionPolicy) (service.RetentionPolicy, error)
	GetProject(ctx context.Context, actor service.Actor, scope domain.Scope) (service.ProjectRetention, error)
	SetProject(ctx context.Context, actor service.Actor, scope domain.Scope, want *service.RetentionPolicy) (service.ProjectRetention, error)
	GetHealth(ctx context.Context, actor service.Actor) (service.PruneHealth, error)
}

// grantSpec builds the service request from a path scope and a body. There is
// one of these rather than four inlined literals so the "scope comes from the
// path" rule has a single site to be reviewed at.
func grantSpec(scope domain.Scope, principal, capability string) service.GrantSpec {
	return service.GrantSpec{
		Target:     domain.PrincipalID(principal),
		Capability: domain.Capability(capability),
		Scope:      scope,
	}
}

func wireGrantResult(r service.GrantResult, capability domain.Capability) (apigen.GrantResult, error) {
	if !r.Outcome.Valid() {
		return apigen.GrantResult{}, errors.New("invalid grant outcome")
	}
	return apigen.GrantResult{
		GrantId: r.GrantID, Capability: string(capability),
		Outcome: r.Outcome,
	}, nil
}

func wireGrantResults(results []service.GrantResult, caps []domain.Capability) (apigen.GrantResultList, error) {
	items := make([]apigen.GrantResult, 0, len(results))
	for i, r := range results {
		item, err := wireGrantResult(r, caps[i])
		if err != nil {
			return apigen.GrantResultList{}, err
		}
		items = append(items, item)
	}
	return apigen.GrantResultList{Items: items, Count: len(items)}, nil
}

func wireGrantScope(s domain.Scope) apigen.GrantScope {
	out := apigen.GrantScope{}
	if s.Org != "" {
		org := string(s.Org)
		out.OrgId = &org
	}
	if s.Project != "" {
		project := string(s.Project)
		out.ProjectId = &project
	}
	if s.Env != "" {
		env := string(s.Env)
		out.EnvironmentId = &env
	}
	return out
}

func wireMemberships(lines []service.Membership) apigen.GrantList {
	items := make([]apigen.Grant, 0, len(lines))
	for _, l := range lines {
		origins := make([]apigen.GrantOrigin, 0, len(l.Origins))
		for _, o := range l.Origins {
			origins = append(origins, apigen.GrantOrigin{
				Kind: string(o.Kind), Subject: o.Subject,
			})
		}
		items = append(items, apigen.Grant{
			Id: l.GrantID, PrincipalId: string(l.Principal), PrincipalName: optStr(l.PrincipalName),
			Capability: string(l.Capability), Scope: wireGrantScope(l.Scope),
			Origins: origins, CreatedAt: l.CreatedAt,
		})
	}
	return apigen.GrantList{Items: items, Count: len(items)}
}

// grantListWithReset is the organisation or instance membership listing with the
// caller's own credential-reset affordance. The listing authorizes first.
func (a *API) grantListWithReset(ctx context.Context, scope domain.Scope) (apigen.GrantList, error) {
	lines, err := a.Grants.List(ctx, service.Bearer(bearer(ctx)), scope)
	if err != nil {
		return apigen.GrantList{}, err
	}
	// The check only decides whether a button shows: a failure hides it rather
	// than withholding a listing the caller was authorized to read.
	held, err := a.Grants.CanResetCredential(ctx, service.Bearer(bearer(ctx)), scope)
	if err != nil {
		a.fault(ctx, "credential-reset affordance", err)
		held = false
	}
	out := wireMemberships(lines)
	out.CanResetCredential = &held
	return out, nil
}

// applyTemplate is the shared body of the four template handlers: they differ
// only in the scope their path addresses.
func (a *API) applyTemplate(ctx context.Context, scope domain.Scope, principal, template string) (apigen.GrantResultList, error) {
	tmpl := domain.Template(template)
	level, err := scope.Level()
	if err != nil {
		return apigen.GrantResultList{}, err
	}
	// Expanding here as well as in the service is not a duplicate rule: the
	// service's expansion is what is WRITTEN, this one only names the
	// capabilities for the response. A disagreement between the two is a
	// length mismatch, refused below rather than zipped into a response that
	// labels each result with the wrong capability.
	caps, err := domain.ExpandTemplate(tmpl, level)
	if err != nil {
		return apigen.GrantResultList{}, domain.ErrInvalid
	}
	results, err := a.Grants.ApplyTemplate(ctx, service.Bearer(bearer(ctx)), tmpl, domain.PrincipalID(principal), scope)
	if err != nil {
		return apigen.GrantResultList{}, err
	}
	if len(results) != len(caps) {
		return apigen.GrantResultList{}, domain.ErrInvalid
	}
	return wireGrantResults(results, caps)
}

// ---------------------------------------------------------------------------
// Instance scope
// ---------------------------------------------------------------------------

func (a *API) ListInstanceGrants(ctx context.Context, _ apigen.ListInstanceGrantsRequestObject) (apigen.ListInstanceGrantsResponseObject, error) {
	out, err := a.grantListWithReset(ctx, domain.Scope{})
	if err != nil {
		return nil, err
	}
	return apigen.ListInstanceGrants200JSONResponse(out), nil
}

func (a *API) CreateInstanceGrant(ctx context.Context, req apigen.CreateInstanceGrantRequestObject) (apigen.CreateInstanceGrantResponseObject, error) {
	spec := grantSpec(domain.Scope{}, req.Body.Principal, req.Body.Capability)
	res, err := a.Grants.Create(ctx, service.Bearer(bearer(ctx)), spec)
	if err != nil {
		return nil, err
	}
	out, err := wireGrantResult(res, spec.Capability)
	if err != nil {
		return nil, err
	}
	return apigen.CreateInstanceGrant200JSONResponse(out), nil
}

func (a *API) RevokeInstanceGrant(ctx context.Context, req apigen.RevokeInstanceGrantRequestObject) (apigen.RevokeInstanceGrantResponseObject, error) {
	spec := grantSpec(domain.Scope{}, req.Params.Principal, req.Params.Capability)
	if err := a.Grants.Revoke(ctx, service.Bearer(bearer(ctx)), spec); err != nil {
		return nil, err
	}
	return apigen.RevokeInstanceGrant204Response{}, nil
}

func (a *API) ApplyInstanceTemplate(ctx context.Context, req apigen.ApplyInstanceTemplateRequestObject) (apigen.ApplyInstanceTemplateResponseObject, error) {
	out, err := a.applyTemplate(ctx, domain.Scope{}, req.Body.Principal, string(req.Body.Template))
	if err != nil {
		return nil, err
	}
	return apigen.ApplyInstanceTemplate200JSONResponse(out), nil
}

// ---------------------------------------------------------------------------
// Organisation scope
// ---------------------------------------------------------------------------

func (a *API) ListOrgGrants(ctx context.Context, req apigen.ListOrgGrantsRequestObject) (apigen.ListOrgGrantsResponseObject, error) {
	out, err := a.grantListWithReset(ctx, domain.Scope{Org: domain.OrgID(req.Org)})
	if err != nil {
		return nil, err
	}
	return apigen.ListOrgGrants200JSONResponse(out), nil
}

func (a *API) CreateOrgGrant(ctx context.Context, req apigen.CreateOrgGrantRequestObject) (apigen.CreateOrgGrantResponseObject, error) {
	spec := grantSpec(domain.Scope{Org: domain.OrgID(req.Org)}, req.Body.Principal, req.Body.Capability)
	res, err := a.Grants.Create(ctx, service.Bearer(bearer(ctx)), spec)
	if err != nil {
		return nil, err
	}
	out, err := wireGrantResult(res, spec.Capability)
	if err != nil {
		return nil, err
	}
	return apigen.CreateOrgGrant200JSONResponse(out), nil
}

func (a *API) RevokeOrgGrant(ctx context.Context, req apigen.RevokeOrgGrantRequestObject) (apigen.RevokeOrgGrantResponseObject, error) {
	spec := grantSpec(domain.Scope{Org: domain.OrgID(req.Org)}, req.Params.Principal, req.Params.Capability)
	if err := a.Grants.Revoke(ctx, service.Bearer(bearer(ctx)), spec); err != nil {
		return nil, err
	}
	return apigen.RevokeOrgGrant204Response{}, nil
}

// RemoveOrgMember revokes everything one principal holds in the organisation, in
// one transaction (#1832).
func (a *API) RemoveOrgMember(ctx context.Context, req apigen.RemoveOrgMemberRequestObject) (apigen.RemoveOrgMemberResponseObject, error) {
	res, err := a.Grants.RemoveMember(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org), domain.PrincipalID(req.Principal))
	if err != nil {
		return nil, err
	}
	values := make([]apigen.PersonalValueLocation, len(res.PersonalValues))
	for i, v := range res.PersonalValues {
		values[i] = apigen.PersonalValueLocation{
			ProjectId: v.ProjectID, ProjectName: v.ProjectName, EnvironmentId: v.EnvironmentID, EnvironmentName: v.EnvironmentName,
			KeyId: v.KeyID, KeyName: v.KeyName, UpdatedAt: v.UpdatedAt,
		}
	}
	return apigen.RemoveOrgMember200JSONResponse{
		Grants: res.Grants, Rules: res.Rules, TemporaryAccess: res.TemporaryAccess,
		DeveloperCredentials: res.DeveloperCredentials, PersonalValues: values,
	}, nil
}

func (a *API) ApplyOrgTemplate(ctx context.Context, req apigen.ApplyOrgTemplateRequestObject) (apigen.ApplyOrgTemplateResponseObject, error) {
	out, err := a.applyTemplate(ctx, domain.Scope{Org: domain.OrgID(req.Org)}, req.Body.Principal, string(req.Body.Template))
	if err != nil {
		return nil, err
	}
	return apigen.ApplyOrgTemplate200JSONResponse(out), nil
}

// ---------------------------------------------------------------------------
// Project scope
// ---------------------------------------------------------------------------

func (a *API) ListProjectGrants(ctx context.Context, req apigen.ListProjectGrantsRequestObject) (apigen.ListProjectGrantsResponseObject, error) {
	lines, err := a.Grants.List(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	return apigen.ListProjectGrants200JSONResponse(wireMemberships(lines)), nil
}

func (a *API) CreateProjectGrant(ctx context.Context, req apigen.CreateProjectGrantRequestObject) (apigen.CreateProjectGrantResponseObject, error) {
	spec := grantSpec(projectScope(req.Org, req.Project), req.Body.Principal, req.Body.Capability)
	res, err := a.Grants.Create(ctx, service.Bearer(bearer(ctx)), spec)
	if err != nil {
		return nil, err
	}
	out, err := wireGrantResult(res, spec.Capability)
	if err != nil {
		return nil, err
	}
	return apigen.CreateProjectGrant200JSONResponse(out), nil
}

func (a *API) RevokeProjectGrant(ctx context.Context, req apigen.RevokeProjectGrantRequestObject) (apigen.RevokeProjectGrantResponseObject, error) {
	spec := grantSpec(projectScope(req.Org, req.Project), req.Params.Principal, req.Params.Capability)
	if err := a.Grants.Revoke(ctx, service.Bearer(bearer(ctx)), spec); err != nil {
		return nil, err
	}
	return apigen.RevokeProjectGrant204Response{}, nil
}

func (a *API) ApplyProjectTemplate(ctx context.Context, req apigen.ApplyProjectTemplateRequestObject) (apigen.ApplyProjectTemplateResponseObject, error) {
	out, err := a.applyTemplate(ctx, projectScope(req.Org, req.Project), req.Body.Principal, string(req.Body.Template))
	if err != nil {
		return nil, err
	}
	return apigen.ApplyProjectTemplate200JSONResponse(out), nil
}

// ---------------------------------------------------------------------------
// Environment scope
// ---------------------------------------------------------------------------

func (a *API) CreateEnvGrant(ctx context.Context, req apigen.CreateEnvGrantRequestObject) (apigen.CreateEnvGrantResponseObject, error) {
	spec := grantSpec(envScope(req.Org, req.Project, req.Environment), req.Body.Principal, req.Body.Capability)
	res, err := a.Grants.Create(ctx, service.Bearer(bearer(ctx)), spec)
	if err != nil {
		return nil, err
	}
	out, err := wireGrantResult(res, spec.Capability)
	if err != nil {
		return nil, err
	}
	return apigen.CreateEnvGrant200JSONResponse(out), nil
}

func (a *API) RevokeEnvGrant(ctx context.Context, req apigen.RevokeEnvGrantRequestObject) (apigen.RevokeEnvGrantResponseObject, error) {
	spec := grantSpec(envScope(req.Org, req.Project, req.Environment), req.Params.Principal, req.Params.Capability)
	if err := a.Grants.Revoke(ctx, service.Bearer(bearer(ctx)), spec); err != nil {
		return nil, err
	}
	return apigen.RevokeEnvGrant204Response{}, nil
}

func (a *API) ApplyEnvTemplate(ctx context.Context, req apigen.ApplyEnvTemplateRequestObject) (apigen.ApplyEnvTemplateResponseObject, error) {
	out, err := a.applyTemplate(ctx, envScope(req.Org, req.Project, req.Environment), req.Body.Principal, string(req.Body.Template))
	if err != nil {
		return nil, err
	}
	return apigen.ApplyEnvTemplate200JSONResponse(out), nil
}

// ---------------------------------------------------------------------------
// project-settings
// ---------------------------------------------------------------------------

func wireSettings(s service.EnvironmentSettings) apigen.EnvironmentSettings {
	out := apigen.EnvironmentSettings{Protected: s.Protected}
	if s.HasWindow {
		// Seconds, not a duration string: the wire carries the same unit the
		// column does, and 0 is a legal value that must stay distinct from
		// "inherits the instance default" (which is the absent member).
		seconds := int(s.Window.Seconds())
		out.ReauthWindowSeconds = &seconds
	}
	return out
}

func (a *API) GetEnvironmentSettings(ctx context.Context, req apigen.GetEnvironmentSettingsRequestObject) (apigen.GetEnvironmentSettingsResponseObject, error) {
	got, err := a.Settings.GetEnvironment(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment))
	if err != nil {
		return nil, err
	}
	return apigen.GetEnvironmentSettings200JSONResponse(wireSettings(got)), nil
}

func (a *API) SetEnvironmentSettings(ctx context.Context, req apigen.SetEnvironmentSettingsRequestObject) (apigen.SetEnvironmentSettingsResponseObject, error) {
	want := service.EnvironmentSettings{Protected: req.Body.Protected, ExpectedProtected: req.Body.ExpectedProtected}
	if req.Body.ReauthWindowSeconds != nil {
		want.HasWindow = true
		want.Window = time.Duration(*req.Body.ReauthWindowSeconds) * time.Second
	}
	got, err := a.Settings.SetEnvironment(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment), want)
	if err != nil {
		return nil, err
	}
	return apigen.SetEnvironmentSettings200JSONResponse(wireSettings(got)), nil
}

func wireOrgRetention(policy service.RetentionPolicy) apigen.RetentionPolicy {
	out := apigen.RetentionPolicy{Mode: apigen.RetentionPolicyModeKeepIfEither}
	if policy.Unlimited {
		out.Mode = apigen.RetentionPolicyModeUnlimited
		return out
	}
	age, count := int(policy.MaxAge/time.Second), int(policy.LastRevisions)
	out.MaxAgeSeconds, out.LastRevisions = &age, &count
	return out
}

func wireProjectRetention(retention service.ProjectRetention) apigen.ProjectRetentionPolicy {
	org := wireOrgRetention(retention.Policy)
	out := apigen.ProjectRetentionPolicy{
		Inherited: retention.Inherited,
		Mode:      apigen.ProjectRetentionPolicyMode(org.Mode),
	}
	out.MaxAgeSeconds, out.LastRevisions = org.MaxAgeSeconds, org.LastRevisions
	return out
}

func parseOrgRetention(in apigen.RetentionPolicy) (service.RetentionPolicy, error) {
	if in.Mode == apigen.RetentionPolicyModeUnlimited {
		if in.MaxAgeSeconds != nil || in.LastRevisions != nil {
			return service.RetentionPolicy{}, domain.ErrInvalid
		}
		return service.RetentionPolicy{Unlimited: true}, nil
	}
	if in.Mode != apigen.RetentionPolicyModeKeepIfEither || in.MaxAgeSeconds == nil || in.LastRevisions == nil {
		return service.RetentionPolicy{}, domain.ErrInvalid
	}
	const maxDurationSeconds = int64((1<<63 - 1) / int64(time.Second))
	if int64(*in.MaxAgeSeconds) > maxDurationSeconds {
		return service.RetentionPolicy{}, domain.ErrInvalid
	}
	return service.RetentionPolicy{
		MaxAge:        time.Duration(*in.MaxAgeSeconds) * time.Second,
		LastRevisions: int64(*in.LastRevisions),
	}, nil
}

func parseProjectRetention(in apigen.SetProjectRetentionRequest) (*service.RetentionPolicy, error) {
	if in.Inherited {
		if in.MaxAgeSeconds != nil || in.LastRevisions != nil {
			return nil, domain.ErrInvalid
		}
		return nil, nil
	}
	policy, err := parseOrgRetention(apigen.RetentionPolicy{
		Mode:          apigen.RetentionPolicyModeKeepIfEither,
		MaxAgeSeconds: in.MaxAgeSeconds, LastRevisions: in.LastRevisions,
	})
	if err != nil {
		return nil, err
	}
	return &policy, nil
}

func (a *API) GetOrgRetention(ctx context.Context, req apigen.GetOrgRetentionRequestObject) (apigen.GetOrgRetentionResponseObject, error) {
	got, err := a.Retention.GetOrg(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org))
	if err != nil {
		return nil, err
	}
	return apigen.GetOrgRetention200JSONResponse(wireOrgRetention(got)), nil
}

func (a *API) SetOrgRetention(ctx context.Context, req apigen.SetOrgRetentionRequestObject) (apigen.SetOrgRetentionResponseObject, error) {
	want, err := parseOrgRetention(*req.Body)
	if err != nil {
		return nil, err
	}
	got, err := a.Retention.SetOrg(ctx, service.Bearer(bearer(ctx)), domain.OrgID(req.Org), want)
	if err != nil {
		return nil, err
	}
	return apigen.SetOrgRetention200JSONResponse(wireOrgRetention(got)), nil
}

func (a *API) GetProjectRetention(ctx context.Context, req apigen.GetProjectRetentionRequestObject) (apigen.GetProjectRetentionResponseObject, error) {
	got, err := a.Retention.GetProject(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	return apigen.GetProjectRetention200JSONResponse(wireProjectRetention(got)), nil
}

func (a *API) SetProjectRetention(ctx context.Context, req apigen.SetProjectRetentionRequestObject) (apigen.SetProjectRetentionResponseObject, error) {
	want, err := parseProjectRetention(*req.Body)
	if err != nil {
		return nil, err
	}
	got, err := a.Retention.SetProject(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), want)
	if err != nil {
		return nil, err
	}
	return apigen.SetProjectRetention200JSONResponse(wireProjectRetention(got)), nil
}

func (a *API) GetRetentionHealth(ctx context.Context, _ apigen.GetRetentionHealthRequestObject) (apigen.GetRetentionHealthResponseObject, error) {
	health, err := a.Retention.GetHealth(ctx, service.Bearer(bearer(ctx)))
	if err != nil {
		return nil, err
	}
	var last *time.Time
	if health.Recorded {
		at := health.LastSuccess
		last = &at
	}
	var pkiUnknown, pkiHeld *int
	if health.PKIKnown {
		unknown, held := int(health.PKI.UnknownCertificates), int(health.PKI.HeldIssuers)
		pkiUnknown, pkiHeld = &unknown, &held
	}
	out := apigen.GetRetentionHealth200JSONResponse{
		PkiCertificatesUnknown:  pkiUnknown,
		PkiIssuersOnHold:        pkiHeld,
		Diagnostics:             wireDiagnostics(health.Diagnostics.Findings),
		LastPruneSuccess:        last,
		Stale:                   health.Stale,
		StaleAfterSeconds:       apigen.RetentionHealthStaleAfterSeconds(service.PruneStaleAfter / time.Second),
		PeakProjectBytes:        int(health.PeakProjectBytes),
		StorageWarn:             health.StorageWarn,
		Backup:                  wireBackupHealth(health.Backup),
		AdapterTargetsFailed:    int(health.Adapters.TargetsFailed),
		AdapterTargetsPaused:    int(health.Adapters.TargetsPaused),
		AdapterTargetsAttention: int(health.Adapters.TargetsAttention),
		AdapterJobsQueued:       int(health.Adapters.JobsQueued),
	}
	if health.RotationKnown {
		r := health.Rotation
		quarantined, unknown, refused := int(r.Quarantined), int(r.UnknownOutcome), int(r.RevokeRefused)
		halted, held, overdue, expiring := int(r.Halted), int(r.RestoreHeld), int(r.Overdue), int(r.Expiring)
		out.RotationRunsQuarantined, out.RotationRunsUnknownOutcome, out.RotationRunsRevokeRefused = &quarantined, &unknown, &refused
		out.RotationHalted, out.RotationRestoreHeld, out.RotationOverdue, out.RotationCredentialsExpiring = &halted, &held, &overdue, &expiring
	}
	return out, nil
}

func wireDiagnostics(findings []service.DiagnosticFinding) *[]apigen.OpsDiagnosticFinding {
	out := make([]apigen.OpsDiagnosticFinding, 0, len(findings))
	for _, f := range findings {
		out = append(out, apigen.OpsDiagnosticFinding{Code: f.Code, Severity: apigen.OpsDiagnosticFindingSeverity(f.Severity), Message: f.Message})
	}
	return &out
}

// wireBackupHealth projects the DR verdicts (#145). Zero times become null
// rather than the epoch, so "never" is a structured fact on the wire.
func wireBackupHealth(b service.BackupHealth) apigen.BackupHealth {
	optional := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		at := t
		return &at
	}
	return apigen.BackupHealth{
		Scheduled:               b.Scheduled,
		LastSuccessAt:           optional(b.LastSuccessAt),
		ArtifactAgeSeconds:      int(b.ArtifactAge / time.Second),
		RpoSeconds:              int(b.RPO / time.Second),
		RpoExceeded:             b.RPOExceeded,
		LastFailureAt:           optional(b.LastFailureAt),
		LastFailureReason:       b.LastFailureReason,
		LastPruneAt:             optional(b.LastPruneAt),
		LastPruneAttemptAt:      optional(b.LastPruneAttemptAt),
		RetentionBreach:         b.RetentionBreach,
		RetentionReason:         b.RetentionReason,
		RetainedExpiredArchives: int(b.RetainedExpiredArchives),
		LastDrillAt:             optional(b.LastDrillAt),
		LastDrillOk:             b.LastDrillOK,
		DrillStale:              b.DrillStale,
	}
}

func (a *API) GetMachineReveal(ctx context.Context, req apigen.GetMachineRevealRequestObject) (apigen.GetMachineRevealResponseObject, error) {
	got, err := a.Settings.GetMachineReveal(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	return apigen.GetMachineReveal200JSONResponse{Enabled: got.Enabled}, nil
}

func (a *API) SetMachineReveal(ctx context.Context, req apigen.SetMachineRevealRequestObject) (apigen.SetMachineRevealResponseObject, error) {
	got, err := a.Settings.SetMachineReveal(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), req.Body.Enabled)
	if err != nil {
		return nil, err
	}
	return apigen.SetMachineReveal200JSONResponse{Enabled: got.Enabled}, nil
}

// ---------------------------------------------------------------------------
// Member invitation (#568)
// ---------------------------------------------------------------------------

// InviteOrgMember is the human-auth ADR's account-creation path at
// organisation scope. The authority is delivered in the HTTP response to the
// inviter, who hands it to the invitee out of band — the same delivery
// credential-reset uses. Every refusal goes through the one uniform writer:
// an unauthorized caller gets the tenant class's uniform 403/404.
func (a *API) InviteOrgMember(ctx context.Context, req apigen.InviteOrgMemberRequestObject) (apigen.InviteOrgMemberResponseObject, error) {
	res, err := a.Grants.InviteMember(ctx, service.Bearer(bearer(ctx)), inviteSpec(domain.Scope{Org: domain.OrgID(req.Org)}, req.Body))
	if err != nil {
		return nil, err
	}
	return apigen.InviteOrgMember201JSONResponse(wireInvitation(res)), nil
}

// InviteInstanceMember is the instance-scope form: the same transaction under
// `manage-members` held at instance scope.
func (a *API) InviteInstanceMember(ctx context.Context, req apigen.InviteInstanceMemberRequestObject) (apigen.InviteInstanceMemberResponseObject, error) {
	res, err := a.Grants.InviteMember(ctx, service.Bearer(bearer(ctx)), inviteSpec(domain.Scope{}, req.Body))
	if err != nil {
		return nil, err
	}
	return apigen.InviteInstanceMember201JSONResponse(wireInvitation(res)), nil
}

func inviteSpec(scope domain.Scope, body *apigen.InviteMemberRequest) service.InviteSpec {
	spec := service.InviteSpec{Scope: scope, Delivery: "response"}
	if body.Username != nil {
		spec.Username = *body.Username
	}
	if body.DisplayName != nil {
		spec.DisplayName = *body.DisplayName
	}
	if body.Template != nil {
		spec.Template = domain.Template(*body.Template)
	}
	return spec
}

func wireInvitation(res service.InvitationResult) apigen.InvitationResult {
	return apigen.InvitationResult{
		PrincipalId: string(res.PrincipalID),
		AccountId:   res.AccountID,
		Username:    res.Username,
		Authority:   res.Authority,
		ExpiresAt:   res.ExpiresAt,
	}
}
