package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// auditExportPageSize bounds each page the export reads from the store. It is
// well under the store's own 1000-row cap so a single export page is a bounded
// unit of work and memory; the ops spec owns the ceiling, this is the read
// granularity the transport asks for.
const auditExportPageSize = 500

// auditQueryFilter builds the store filter from the paged query parameters. An
// absent limit defaults to 100; the store clamps anything above its cap.
func auditQueryFilter(from, to *time.Time, afterSeq, toSeq *int64, limit *int, actor, actorName, operation, outcome, objectType, objectID, correlation *string, outcomes []string) service.AuditFilter {
	f := auditFilterFields(from, to, actor, actorName, operation, outcome, objectType, objectID, correlation, outcomes)
	f.Limit = 100
	if afterSeq != nil {
		f.AfterSeq = *afterSeq
	}
	if toSeq != nil {
		f.ToSeq = *toSeq
	}
	if limit != nil {
		f.Limit = *limit
	}
	return f
}

// auditFilterFields sets the equality and time-range fields shared by query and
// export. The store applies the equality fields after the authorized page read.
func auditFilterFields(from, to *time.Time, actor, actorName, operation, outcome, objectType, objectID, correlation *string, outcomes []string) service.AuditFilter {
	var f service.AuditFilter
	if from != nil {
		f.From = *from
	}
	if to != nil {
		f.To = *to
	}
	if actor != nil {
		f.Actor = *actor
	}
	if actorName != nil {
		f.ActorName = *actorName
	}
	if operation != nil {
		f.Type = *operation
	}
	f.Outcomes = mergeOutcomes(outcome, outcomes)
	if objectType != nil {
		f.ObjectType = *objectType
	}
	if objectID != nil {
		f.ObjectID = *objectID
	}
	if correlation != nil {
		f.CorrelationID = *correlation
	}
	return f
}

// mergeOutcomes folds the singular `outcome` param and the repeatable
// `outcomes` param into one de-duplicated set. Both are kept on the wire:
// `outcome` is the original single-value filter, `outcomes` the multi-select
// added for the trail UI. A caller may send either or both. Every value is a
// member of the closed AuditOutcome enum by the time it reaches here — the
// contract validator (api.MatchedRequest.Validate → openapi3filter) refuses a
// stranger, on both the scalar and each repeated array item, before the handler
// runs — so this only de-duplicates the union.
func mergeOutcomes(outcome *string, outcomes []string) []string {
	if outcome == nil && len(outcomes) == 0 {
		return nil
	}
	merged := make([]string, 0, len(outcomes)+1)
	seen := make(map[string]bool, len(outcomes)+1)
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		merged = append(merged, v)
	}
	if outcome != nil {
		add(*outcome)
	}
	for _, v := range outcomes {
		add(v)
	}
	return merged
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// derefStrings unwraps an optional repeated query parameter (apigen renders it
// as *[]string) to a plain slice; absent becomes nil. Enum membership of each
// element is validated against the closed set by request validation before the
// handler runs.
func derefStrings(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

// outcomeStr narrows a generated, per-operation outcome enum pointer to a plain
// string pointer for the shared filter builder. The enum members are validated
// against the closed set by request validation before the handler runs.
func outcomeStr[T ~string](p *T) *string {
	if p == nil {
		return nil
	}
	s := string(*p)
	return &s
}

// wireAuditPage renders a service page as the wire response. It unmarshals each
// event's stored payload so additive members render rather than fail.
func wireAuditPage(page service.AuditPage) (apigen.AuditPage, error) {
	items := make([]apigen.AuditEvent, 0, len(page.Events))
	for _, e := range page.Events {
		wire, err := wireAuditEvent(e)
		if err != nil {
			return apigen.AuditPage{}, err
		}
		wire.ActorName = optStr(page.ActorNames[e.Actor.ID])
		items = append(items, wire)
	}
	return apigen.AuditPage{
		Items:        items,
		Count:        len(items),
		NextAfterSeq: page.NextSeq,
		UpperSeq:     page.UpperSeq,
		Exhausted:    page.Exhausted,
	}, nil
}

func wireAuditEvent(e service.AuditEvent) (apigen.AuditEvent, error) {
	payload := map[string]interface{}{}
	if e.RawPayload != "" {
		if err := json.Unmarshal([]byte(e.RawPayload), &payload); err != nil {
			return apigen.AuditEvent{}, fmt.Errorf("server: audit event %s: stored payload is not an object: %w", e.ID, err)
		}
	}
	return apigen.AuditEvent{
		Seq:               e.Seq,
		Id:                e.ID,
		Type:              string(e.Type),
		SchemaVersion:     e.SchemaVersion,
		OccurredAt:        e.OccurredAt,
		OccurredAsserted:  e.OccurredAsserted,
		RecordedAt:        e.RecordedAt,
		ActorId:           optStr(e.Actor.ID),
		ActorClass:        string(e.Actor.Class),
		ActorCredentialId: optStr(e.Actor.CredentialID),
		AuthorityId:       optStr(e.AuthorityID),
		ScopeClass:        e.ScopeClass,
		OrgId:             optStr(e.OrgID),
		ProjectId:         optStr(e.ProjectID),
		EnvId:             optStr(e.EnvID),
		ObjectType:        optStr(e.Object.Type),
		ObjectId:          optStr(e.Object.ID),
		Outcome:           string(e.Outcome),
		CorrelationId:     optStr(e.CorrelationID),
		SourceIp:          optStr(e.SourceIP),
		UserAgent:         optStr(e.UserAgent),
		Origin:            string(e.Origin),
		Payload:           payload,
	}, nil
}

// --- query handlers ---

func (a *API) QueryOrgAudit(ctx context.Context, req apigen.QueryOrgAuditRequestObject) (apigen.QueryOrgAuditResponseObject, error) {
	p := req.Params
	f := auditQueryFilter(p.From, p.To, p.AfterSeq, p.ToSeq, p.Limit, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	f.Newest = p.Order != nil && *p.Order == "newest"
	page, err := a.Audits.QueryActor(ctx, service.Bearer(bearer(ctx)), domain.Scope{Org: domain.OrgID(req.Org)}, f)
	if err != nil {
		return nil, err
	}
	wire, err := wireAuditPage(page)
	if err != nil {
		return nil, err
	}
	return apigen.QueryOrgAudit200JSONResponse(wire), nil
}

func (a *API) QueryProjectAudit(ctx context.Context, req apigen.QueryProjectAuditRequestObject) (apigen.QueryProjectAuditResponseObject, error) {
	p := req.Params
	f := auditQueryFilter(p.From, p.To, p.AfterSeq, p.ToSeq, p.Limit, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	f.Newest = p.Order != nil && *p.Order == "newest"
	page, err := a.Audits.QueryActor(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), f)
	if err != nil {
		return nil, err
	}
	wire, err := wireAuditPage(page)
	if err != nil {
		return nil, err
	}
	return apigen.QueryProjectAudit200JSONResponse(wire), nil
}

func (a *API) QueryEnvAudit(ctx context.Context, req apigen.QueryEnvAuditRequestObject) (apigen.QueryEnvAuditResponseObject, error) {
	p := req.Params
	f := auditQueryFilter(p.From, p.To, p.AfterSeq, p.ToSeq, p.Limit, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	f.Newest = p.Order != nil && *p.Order == "newest"
	page, err := a.Audits.QueryActor(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment), f)
	if err != nil {
		return nil, err
	}
	wire, err := wireAuditPage(page)
	if err != nil {
		return nil, err
	}
	return apigen.QueryEnvAudit200JSONResponse(wire), nil
}

func (a *API) QueryInstanceAudit(ctx context.Context, req apigen.QueryInstanceAuditRequestObject) (apigen.QueryInstanceAuditResponseObject, error) {
	p := req.Params
	f := auditQueryFilter(p.From, p.To, p.AfterSeq, p.ToSeq, p.Limit, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	f.Newest = p.Order != nil && *p.Order == "newest"
	page, err := a.Audits.InstanceQueryActor(ctx, service.Bearer(bearer(ctx)), f)
	if err != nil {
		return nil, err
	}
	wire, err := wireAuditPage(page)
	if err != nil {
		return nil, err
	}
	return apigen.QueryInstanceAudit200JSONResponse(wire), nil
}

// --- export handlers ---

func (a *API) ExportOrgAudit(ctx context.Context, req apigen.ExportOrgAuditRequestObject) (apigen.ExportOrgAuditResponseObject, error) {
	p := req.Params
	f := auditFilterFields(p.From, p.To, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	return auditExportStream{
		export: func(w io.Writer) (service.ExportReceipt, error) {
			return a.Audits.ExportActor(ctx, service.Bearer(bearer(ctx)), domain.Scope{Org: domain.OrgID(req.Org)}, f, auditExportPageSize, w)
		},
		filename: auditFilename(req.Org),
		receipt:  p.Receipt != nil && *p.Receipt == apigen.ExportOrgAuditParamsReceiptV1,
	}, nil
}

func (a *API) ExportProjectAudit(ctx context.Context, req apigen.ExportProjectAuditRequestObject) (apigen.ExportProjectAuditResponseObject, error) {
	p := req.Params
	f := auditFilterFields(p.From, p.To, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	return auditExportStream{
		export: func(w io.Writer) (service.ExportReceipt, error) {
			return a.Audits.ExportActor(ctx, service.Bearer(bearer(ctx)), projectScope(req.Org, req.Project), f, auditExportPageSize, w)
		},
		filename: auditFilename(req.Org, req.Project),
		receipt:  p.Receipt != nil && *p.Receipt == apigen.ExportProjectAuditParamsReceiptV1,
	}, nil
}

func (a *API) ExportEnvAudit(ctx context.Context, req apigen.ExportEnvAuditRequestObject) (apigen.ExportEnvAuditResponseObject, error) {
	p := req.Params
	f := auditFilterFields(p.From, p.To, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	return auditExportStream{
		export: func(w io.Writer) (service.ExportReceipt, error) {
			return a.Audits.ExportActor(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment), f, auditExportPageSize, w)
		},
		filename: auditFilename(req.Org, req.Project, req.Environment),
		receipt:  p.Receipt != nil && *p.Receipt == apigen.ExportEnvAuditParamsReceiptV1,
	}, nil
}

func (a *API) ExportInstanceAudit(ctx context.Context, req apigen.ExportInstanceAuditRequestObject) (apigen.ExportInstanceAuditResponseObject, error) {
	p := req.Params
	f := auditFilterFields(p.From, p.To, p.Actor, p.ActorName, p.Operation, outcomeStr(p.Outcome), p.ObjectType, p.ObjectId, p.CorrelationId, derefStrings(p.Outcomes))
	f.Key = deref(p.Key)
	return auditExportStream{
		export: func(w io.Writer) (service.ExportReceipt, error) {
			return a.Audits.InstanceExportActorReceipt(ctx, service.Bearer(bearer(ctx)), f, auditExportPageSize, w)
		},
		filename: auditFilename("instance"),
		receipt:  p.Receipt != nil && *p.Receipt == apigen.ExportInstanceAuditParamsReceiptV1,
	}, nil
}

func auditFilename(parts ...string) string {
	name := "hikyo-audit"
	for _, p := range parts {
		name += "-" + p
	}
	return name + ".jsonl"
}

// auditExportStream streams the service export straight to the response body,
// so neither the server nor (via a native browser download) the client holds
// the whole trail in memory. The export writes its own INTENT/OUTCOME audit
// events regardless; a pre-stream refusal (authorization or budget) becomes
// the normal status because no byte was written yet. After the 200 is sent, a
// client that opted in with `receipt=v1` gets one final receipt line that
// tells how the export ended; without the opt-in, a mid-stream failure leaves
// the body truncated and its cause durable only in the trail.
type auditExportStream struct {
	export   func(w io.Writer) (service.ExportReceipt, error)
	filename string
	receipt  bool
}

func (s auditExportStream) visit(w http.ResponseWriter) error {
	tw := &auditExportWriter{w: w, filename: s.filename, receipt: s.receipt}
	receipt, err := s.export(tw)
	if err != nil && !tw.wrote {
		// Pre-stream refusal: no byte on the wire yet, so the usual status
		// mapping still applies.
		writeError(w, wireErrorFor(err), "")
		return nil
	}
	if !s.receipt {
		if !tw.wrote {
			// A successful export that matched nothing still owes the caller
			// the headers and an empty 200 body.
			tw.writeHeader()
		}
		return nil
	}
	line, err := receiptLine(receipt)
	if err != nil {
		return err
	}
	// Best effort: after a sink failure this write fails too, and the missing
	// receipt is itself the client's truncation signal.
	_, _ = tw.Write(line)
	return nil
}

func receiptLine(r service.ExportReceipt) ([]byte, error) {
	wire := apigen.AuditExportReceipt{
		Version:         apigen.AuditExportReceiptV1,
		StartedEventId:  r.StartedEventID,
		SnapshotTime:    r.SnapshotTime,
		RowsStreamed:    int64(r.RowsStreamed),
		Outcome:         apigen.AuditExportReceiptOutcome(r.Outcome),
		OutcomeRecorded: r.OutcomeRecorded,
	}
	if r.Cause != "" {
		cause := apigen.AuditExportReceiptCause(r.Cause)
		wire.Cause = &cause
	}
	b, err := json.Marshal(apigen.AuditExportReceiptLine{ExportReceipt: wire}, jsonwire.Stable)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (s auditExportStream) VisitExportOrgAuditResponse(w http.ResponseWriter) error {
	return s.visit(w)
}

func (s auditExportStream) VisitExportProjectAuditResponse(w http.ResponseWriter) error {
	return s.visit(w)
}

func (s auditExportStream) VisitExportEnvAuditResponse(w http.ResponseWriter) error {
	return s.visit(w)
}

func (s auditExportStream) VisitExportInstanceAuditResponse(w http.ResponseWriter) error {
	return s.visit(w)
}

// auditExportWriter defers the 200 header and download headers until the first
// byte, so a refusal the service raises before it streams anything can still
// set a non-200 status.
type auditExportWriter struct {
	w         http.ResponseWriter
	filename  string
	receipt   bool
	wrote     bool
	startedID string
	snapshot  time.Time
}

func (a *auditExportWriter) BeginAuditExport(id string, snapshot time.Time) {
	a.startedID, a.snapshot = id, snapshot
}

func (a *auditExportWriter) writeHeader() {
	a.wrote = true
	a.w.Header().Set("Content-Type", "application/x-ndjson")
	a.w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", a.filename))
	a.w.Header().Set("X-Content-Type-Options", "nosniff")
	if a.receipt {
		a.w.Header().Set("Hikyo-Audit-Receipt", string(apigen.AuditReceiptV1))
		a.w.Header().Set("Hikyo-Audit-Export-ID", a.startedID)
		a.w.Header().Set("Hikyo-Audit-Snapshot-Time", a.snapshot.UTC().Format(time.RFC3339Nano))
	}
	a.w.WriteHeader(http.StatusOK)
}

func (a *auditExportWriter) Write(b []byte) (int, error) {
	if !a.wrote {
		a.writeHeader()
	}
	return a.w.Write(b)
}
