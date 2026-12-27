package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"math/rand/v2"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// The revision transport (#51). Like every other file here it TRANSLATES and
// decides nothing; the two shapes worth reading twice are both disclosure
// boundaries:
//
//   - a signal cell emits `pending_version_id` only for the caller's OWN
//     draft. Another principal's draft flips `pending_by_others` and supplies
//     nothing else, because write-presence is the whole of what it may say.
//   - an exported value emits `value` only when the service says it was
//     revealed, so an unrevealed `secret` is a row with no value member rather
//     than an empty string a client could not tell from an empty value.

// heartbeat is the SSE keep-alive interval. Streams are not proxy-transparent
// by default -- intermediaries impose idle timeouts and nginx buffers
// responses unless told otherwise -- so the stream sends a comment on this
// interval to hold the connection open and to notice a dead peer.
const (
	heartbeat          = SSEHeartbeat
	advisoryRetryBase  = 2 * time.Second
	advisoryRetryRange = time.Second
)

// RevisionService is the domain surface this transport exposes.
type RevisionService interface {
	Diff(ctx context.Context, actor service.Actor, scope domain.Scope, leftRevision, rightRevision int64, keyID string) (service.RevisionDiff, error)
	PublishPlanned(ctx context.Context, actor service.Actor, scope domain.Scope, request service.PublishRequest) (service.PublishResult, error)
	Restore(ctx context.Context, actor service.Actor, scope domain.Scope, revision int64, keyName string) (service.RestoreResult, error)
	History(ctx context.Context, actor service.Actor, scope domain.Scope, beforeRevision int64, limit int) ([]service.RevisionView, error)
	Show(ctx context.Context, actor service.Actor, scope domain.Scope, revision int64) (service.RevisionDetail, error)
	Signals(ctx context.Context, actor service.Actor, scope domain.Scope) (service.EnvironmentSignals, error)
	PendingDrafts(ctx context.Context, actor service.Actor, scope domain.Scope) ([]service.PendingDraft, error)
	ExportWithParameters(ctx context.Context, actor service.Actor, scope domain.Scope, revision int64, reveal bool, supplied map[string]string) ([]service.ExportedValue, int64, error)
	Watch(ctx context.Context, actor service.Actor, scope domain.Scope) (<-chan service.AdvisoryEvent, error)
	RotateTokenKey(ctx context.Context, actor service.Actor) (service.TokenKeyRotation, error)
	RotateScanningKey(ctx context.Context, actor service.Actor) (service.ScanningKeyRotation, error)
}

type PinService interface {
	Set(ctx context.Context, actor service.Actor, scope domain.Scope, request service.SetPinRequest) (service.SetPinResult, error)
	List(ctx context.Context, actor service.Actor, scope domain.Scope) ([]service.PinView, error)
	Release(ctx context.Context, actor service.Actor, scope domain.Scope, workloadPrincipalID domain.PrincipalID) (service.ReleasePinResult, error)
}

func (a *API) DiscardPendingDrafts(ctx context.Context, req apigen.DiscardPendingDraftsRequestObject) (apigen.DiscardPendingDraftsResponseObject, error) {
	discarded, err := a.Values.Discard(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), req.Body.VersionIds)
	if err != nil {
		return nil, err
	}
	return apigen.DiscardPendingDrafts200JSONResponse(apigen.DiscardDraftsResult{VersionIds: discarded}), nil
}

func (a *API) PublishPendingChanges(ctx context.Context, req apigen.PublishPendingChangesRequestObject) (apigen.PublishPendingChangesResponseObject, error) {
	previewToken := ""
	if req.Body.PreviewToken != nil {
		previewToken = *req.Body.PreviewToken
	}
	confirmedProtected := []string{}
	if req.Body.ConfirmedProtectedEnvironments != nil {
		confirmedProtected = make([]string, 0, len(*req.Body.ConfirmedProtectedEnvironments))
		for _, envID := range *req.Body.ConfirmedProtectedEnvironments {
			confirmedProtected = append(confirmedProtected, string(envID))
		}
	}
	var versionIDs []string
	if req.Body.VersionIds != nil {
		versionIDs = *req.Body.VersionIds
	}
	publishReq := service.PublishRequest{
		VersionIDs:                     versionIDs,
		PreviewToken:                   previewToken,
		ConfirmedProtectedEnvironments: confirmedProtected,
	}
	// Secret-change approvals (#151): merge/bypass an existing request, or carry
	// the requester's purpose for a covered publish that stages one.
	if req.Body.ApprovalRequestId != nil {
		publishReq.ApprovalRequestID = string(*req.Body.ApprovalRequestId)
	}
	if req.Body.Bypass != nil {
		publishReq.Bypass = &service.ApprovalBypass{Reason: req.Body.Bypass.Reason}
	}
	if req.Body.Purpose != nil {
		publishReq.Purpose = *req.Body.Purpose
	}
	result, err := a.Revisions.PublishPlanned(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), publishReq)
	if err != nil {
		return nil, err
	}
	// A covered publish with no approval presented staged a request instead of
	// publishing a revision: answer 202 with the request, not a publish result.
	if result.CreatedApprovalRequest != nil {
		return apigen.PublishPendingChanges202JSONResponse(apigen.ApprovalRequestSummary{
			Id:            result.CreatedApprovalRequest.ID,
			EnvironmentId: result.CreatedApprovalRequest.EnvironmentID,
			PolicyId:      result.CreatedApprovalRequest.PolicyID,
			State:         apigen.ApprovalRequestSummaryState(result.CreatedApprovalRequest.State),
			ExpiresAt:     result.CreatedApprovalRequest.ExpiresAt,
		}), nil
	}
	out := apigen.PublishResult{
		Published: emptyIfNil(result.Published),
		ClosedIn:  emptyIfNil(result.ClosedIn),
	}
	for _, env := range result.Environments {
		out.Environments = append(out.Environments, apigen.PublishedEnvironment{
			EnvironmentId:  env.EnvironmentID,
			Revision:       env.Revision,
			SchemaRevision: env.SchemaRevision,
			ChangeToken:    env.ChangeToken,
			ChangedKeys:    wireChangedKeys(env.ChangedKeys),
		})
	}
	if out.Environments == nil {
		out.Environments = []apigen.PublishedEnvironment{}
	}
	return apigen.PublishPendingChanges200JSONResponse(out), nil
}

// emptyIfNil keeps a list-shaped field `[]` rather than JSON null: "nothing was
// closed in" is a fact the server knows exactly, and null would read as
// "unknown".
func emptyIfNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func wirePending(changes []service.StagedChange) []apigen.PendingChange {
	out := make([]apigen.PendingChange, 0, len(changes))
	for _, change := range changes {
		out = append(out, apigen.PendingChange{
			VersionId: change.VersionID, KeyId: change.KeyID, Name: change.Name,
			Classification:     apigen.KeyClassification(change.Classification),
			Operation:          apigen.PendingChangeOperation(change.Operation),
			StagedFromRevision: change.StagedFromRevision, CreatedAt: change.CreatedAt,
		})
	}
	return out
}

func (a *API) RollbackRevision(ctx context.Context, req apigen.RollbackRevisionRequestObject) (apigen.RollbackRevisionResponseObject, error) {
	key := ""
	if req.Body != nil && req.Body.Key != nil {
		key = string(*req.Body.Key)
	}
	result, err := a.Revisions.Restore(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), req.Revision, key)
	if err != nil {
		return nil, err
	}
	return apigen.RollbackRevision200JSONResponse(apigen.RollbackResult{
		Revision: result.Revision, Changes: wirePending(result.Changes), Preview: wireImpactPreview(result.Preview),
	}), nil
}

func wireImpactPreview(preview service.ImpactPreview) apigen.ImpactPreview {
	out := apigen.ImpactPreview{Token: preview.Token, Environments: []apigen.ImpactEnvironment{}}
	for _, env := range preview.Environments {
		wireEnv := apigen.ImpactEnvironment{
			EnvironmentId: env.EnvironmentID, BaseRevision: env.BaseRevision,
			SchemaRevision: env.SchemaRevision, Protected: env.Protected,
			Changes: []apigen.ImpactChange{},
		}
		for _, change := range env.Changes {
			wireEnv.Changes = append(wireEnv.Changes, apigen.ImpactChange{
				VersionId: change.VersionID, KeyId: change.KeyID, Name: change.Name,
				Classification: apigen.KeyClassification(change.Classification),
				Operation:      apigen.ImpactChangeOperation(change.Operation), Status: apigen.ImpactChangeStatus(change.Status),
				Before: change.Before, After: change.After,
			})
		}
		out.Environments = append(out.Environments, wireEnv)
	}
	return out
}

func wirePin(pin service.PinView) apigen.RevisionPin {
	return apigen.RevisionPin{
		Id: pin.ID, WorkloadPrincipalId: pin.WorkloadPrincipalID,
		Revision: pin.Revision, AuthorityPrincipalId: pin.AuthorityPrincipalID,
		ExpiresAt: pin.ExpiresAt, CreatedAt: pin.CreatedAt, AuthorizedAt: pin.AuthorizedAt,
		HistoryAuthorized: pin.HistoryAuthorized,
		SchemaOverride:    pin.SchemaOverride, Expired: pin.Expired,
		ReleaseRetentionConsequence: apigen.RetentionConsequence(pin.ReleaseRetentionConsequence),
	}
}

func (a *API) CreateRevisionPin(ctx context.Context, req apigen.CreateRevisionPinRequestObject) (apigen.CreateRevisionPinResponseObject, error) {
	request := service.SetPinRequest{
		WorkloadPrincipalID: domain.PrincipalID(req.Body.WorkloadPrincipalId), Revision: req.Body.Revision,
		OverrideSchema: derefBool(req.Body.OverrideSchema),
	}
	if req.Body.ExpiresAt != nil {
		request.ExpiresAt = *req.Body.ExpiresAt
	}
	result, err := a.Pins.Set(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), request)
	if err != nil {
		return nil, err
	}
	return apigen.CreateRevisionPin200JSONResponse(apigen.RevisionPinResult{
		Action: apigen.RevisionPinResultAction(result.Action), Pin: wirePin(result.Pin),
	}), nil
}

func (a *API) ListRevisionPins(ctx context.Context, req apigen.ListRevisionPinsRequestObject) (apigen.ListRevisionPinsResponseObject, error) {
	pins, err := a.Pins.List(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment))
	if err != nil {
		return nil, err
	}
	items := make([]apigen.RevisionPin, 0, len(pins))
	for _, pin := range pins {
		items = append(items, wirePin(pin))
	}
	return apigen.ListRevisionPins200JSONResponse(apigen.RevisionPinList{Items: items, Count: len(items)}), nil
}

func (a *API) ReleaseRevisionPin(ctx context.Context, req apigen.ReleaseRevisionPinRequestObject) (apigen.ReleaseRevisionPinResponseObject, error) {
	result, err := a.Pins.Release(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), domain.PrincipalID(req.WorkloadPrincipal))
	if err != nil {
		return nil, err
	}
	return apigen.ReleaseRevisionPin200JSONResponse(apigen.RevisionPinReleaseResult{
		Revision:             result.Revision,
		RetentionConsequence: apigen.RetentionConsequence(result.RetentionConsequence),
	}), nil
}

func wireChangedKeys(changes []service.ChangedKey) []apigen.ChangedKey {
	out := make([]apigen.ChangedKey, 0, len(changes))
	for _, change := range changes {
		out = append(out, apigen.ChangedKey{
			KeyId: change.KeyID, Name: change.Name,
			Change: apigen.ChangedKeyChange(change.Change),
		})
	}
	return out
}

// wireRevision is one lineage row.
//
// `collected_policy` appears ONLY beside a collected payload: the column
// carries a default while the payload is live, and emitting that would read as
// "the policy that collected this revision" about a revision nothing collected.
func wireRevision(rev service.RevisionView) apigen.Revision {
	item := apigen.Revision{
		Revision: rev.Revision, SchemaRevision: rev.SchemaRevision,
		PublishedBy: rev.PublishedBy, PublishedByName: optional(rev.PublishedByName), PublishedAt: rev.PublishedAt,
		ChangedKeys: wireChangedKeys(rev.ChangedKeys), PayloadPresent: rev.PayloadPresent,
	}
	if rev.CollectedPolicy != "" {
		policy := rev.CollectedPolicy
		item.CollectedPolicy = &policy
	}
	return item
}

// ListRevisions is one page of lineage. The contract validator has already
// bounded `limit` to the spec's range, so the defaults here are the only
// interpretation left: no cursor means "from the newest", no limit means the
// documented default page. `next_before` appears exactly when the page was
// full, so a client that pages until it is absent reads the whole history.
func (a *API) ListRevisions(ctx context.Context, req apigen.ListRevisionsRequestObject) (apigen.ListRevisionsResponseObject, error) {
	before := service.HistoryFromNewest
	if req.Params.Before != nil {
		before = *req.Params.Before
	}
	limit := service.DefaultHistoryLimit
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	history, err := a.Revisions.History(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), before, limit)
	if err != nil {
		return nil, err
	}
	items := make([]apigen.Revision, 0, len(history))
	for _, rev := range history {
		items = append(items, wireRevision(rev))
	}
	out := apigen.RevisionList{Items: items, Count: len(items)}
	if len(history) == limit {
		next := history[len(history)-1].Revision
		out.NextBefore = &next
	}
	return apigen.ListRevisions200JSONResponse(out), nil
}

func (a *API) GetRevision(ctx context.Context, req apigen.GetRevisionRequestObject) (apigen.GetRevisionResponseObject, error) {
	revision, err := parseRevision(req.Revision)
	if err != nil {
		return nil, err
	}
	detail, err := a.Revisions.Show(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment), revision)
	if err != nil {
		return nil, err
	}
	keys := make([]apigen.SnapshotKey, 0, len(detail.Keys))
	for _, key := range detail.Keys {
		keys = append(keys, apigen.SnapshotKey{
			KeyId: key.KeyID, Name: key.Name,
			Classification: apigen.KeyClassification(key.Classification),
			Sensitive:      key.Sensitive,
		})
	}
	return apigen.GetRevision200JSONResponse(apigen.RevisionDetail{
		Revision: detail.Revision, SchemaRevision: detail.SchemaRevision,
		PublishedBy: detail.PublishedBy, PublishedByName: optional(detail.PublishedByName), PublishedAt: detail.PublishedAt,
		ChangedKeys: wireChangedKeys(detail.ChangedKeys),
		ChangeToken: detail.ChangeToken, Keys: keys,
	}), nil
}

// parseRevision reads the path segment, which is a number or the literal
// `latest`. 0 means latest to the service.
func parseRevision(raw string) (int64, error) {
	if raw == "latest" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%w: a revision is a positive number or `latest`", domain.ErrInvalid)
	}
	return n, nil
}

func (a *API) GetEnvironmentSignals(ctx context.Context, req apigen.GetEnvironmentSignalsRequestObject) (apigen.GetEnvironmentSignalsResponseObject, error) {
	signals, err := a.Revisions.Signals(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment))
	if err != nil {
		return nil, err
	}
	sparse := req.Params.Sparse != nil && *req.Params.Sparse
	cells := make([]apigen.CellSignal, 0, len(signals.Cells))
	for _, cell := range signals.Cells {
		if sparse && cell.PendingVersionID == "" && !cell.PendingByOthers && cell.ChangedInRevision == 0 {
			continue
		}
		wire := apigen.CellSignal{
			KeyId: cell.KeyID, Name: cell.Name,
			Classification:  apigen.KeyClassification(cell.Classification),
			PendingByOthers: cell.PendingByOthers,
		}
		if cell.PendingVersionID != "" {
			versionID := cell.PendingVersionID
			operation := apigen.CellSignalPendingOperation(cell.PendingOperation)
			wire.PendingVersionId = &versionID
			wire.PendingOperation = &operation
		}
		if cell.ChangedInRevision > 0 {
			changed := cell.ChangedInRevision
			wire.ChangedInRevision = &changed
		}
		cells = append(cells, wire)
	}
	return apigen.GetEnvironmentSignals200JSONResponse(apigen.EnvironmentSignals{
		EnvironmentId: signals.EnvironmentID, Revision: signals.Revision, Cells: cells,
	}), nil
}

func (a *API) ListPendingDrafts(ctx context.Context, req apigen.ListPendingDraftsRequestObject) (apigen.ListPendingDraftsResponseObject, error) {
	drafts, err := a.Revisions.PendingDrafts(ctx, service.Bearer(bearer(ctx)),
		envScope(req.Org, req.Project, req.Environment))
	if err != nil {
		return nil, err
	}
	items := make([]apigen.PendingDraft, 0, len(drafts))
	for _, draft := range drafts {
		item := apigen.PendingDraft{
			VersionId: draft.VersionID, KeyId: draft.KeyID, Name: draft.Name,
			Classification:     apigen.KeyClassification(draft.Classification),
			Operation:          apigen.PendingDraftOperation(draft.Operation),
			StagedFromRevision: draft.StagedFromRevision, CreatedAt: draft.CreatedAt,
			Revealed: draft.Revealed,
			Advisory: &struct {
				OwnerId            apigen.ID `json:"owner_id"`
				Valid              bool      `json:"valid"`
				ValidationDeferred *bool     `json:"validation_deferred,omitzero"`
			}{OwnerId: apigen.ID(draft.OwnerID), Valid: draft.Valid, ValidationDeferred: &draft.ValidationDeferred},
		}
		if draft.Revealed {
			value := draft.Value
			item.Value = &value
		}
		items = append(items, item)
	}
	return apigen.ListPendingDrafts200JSONResponse(apigen.PendingDraftList{
		Items: items, Count: len(items),
	}), nil
}

func (a *API) ExportValues(ctx context.Context, req apigen.ExportValuesRequestObject) (apigen.ExportValuesResponseObject, error) {
	var revision int64
	var reveal bool
	if req.Body != nil {
		if req.Body.Revision != nil {
			revision = *req.Body.Revision
		}
		reveal = derefBool(req.Body.Reveal)
	}
	var supplied map[string]string
	if req.Body != nil && req.Body.Parameters != nil {
		supplied = *req.Body.Parameters
	}
	values, served, err := a.Revisions.ExportWithParameters(ctx, service.Bearer(bearer(ctx)), envScope(req.Org, req.Project, req.Environment), revision, reveal, supplied)
	if err != nil {
		return nil, err
	}
	items := make([]apigen.ExportedValue, 0, len(values))
	for _, value := range values {
		item := apigen.ExportedValue{
			Name: value.Name, Classification: apigen.KeyClassification(value.Classification),
			Revealed: value.Revealed,
		}
		if value.Revealed {
			plain := value.Value
			item.Value = &plain
		}
		if value.Deprecated {
			item.Deprecated = &value.Deprecated
		}
		items = append(items, item)
	}
	return apigen.ExportValues200JSONResponse(apigen.ExportedValues{
		Revision: served, Items: items, Count: len(items),
	}), nil
}

func (a *API) RotateTokenKey(ctx context.Context, _ apigen.RotateTokenKeyRequestObject) (apigen.RotateTokenKeyResponseObject, error) {
	rotation, err := a.Revisions.RotateTokenKey(ctx, service.Bearer(bearer(ctx)))
	if err != nil {
		return nil, err
	}
	return apigen.RotateTokenKey200JSONResponse(apigen.TokenKeyRotation{
		TokenKeyVersion: int64(rotation.Version),
	}), nil
}

func (a *API) RotateScanningKey(ctx context.Context, _ apigen.RotateScanningKeyRequestObject) (apigen.RotateScanningKeyResponseObject, error) {
	rotation, err := a.Revisions.RotateScanningKey(ctx, service.Bearer(bearer(ctx)))
	if err != nil {
		return nil, err
	}
	return apigen.RotateScanningKey200JSONResponse(apigen.ScanningKeyRotation{
		ScanningKeyVersion: int64(rotation.Version),
		DismissalsDropped:  rotation.DismissalsDropped,
	}), nil
}

// WatchProjectEvents streams the advisory channel.
//
// The events arrive already authorized and already projected -- the service
// evaluates the per-event, per-object check before anything reaches this
// channel -- so this function does transport and nothing else: headers,
// framing, flushing, heartbeats, and giving up when the peer goes away.
func (a *API) WatchProjectEvents(ctx context.Context, req apigen.WatchProjectEventsRequestObject) (apigen.WatchProjectEventsResponseObject, error) {
	events, err := a.Revisions.Watch(ctx, service.Bearer(bearer(ctx)),
		projectScope(req.Org, req.Project))
	if err != nil {
		return nil, err
	}
	retry := advisoryRetryBase + time.Duration(rand.Int64N(int64(advisoryRetryRange)))
	return eventStream{ctx: ctx, events: events, retry: retry, includeTopology: acceptsAdvisoryTopology(requestFrom(ctx))}, nil
}

// The original SPA requires an environment identity on every event. Send the
// additive project-only shape only to clients that explicitly accept it.
func acceptsAdvisoryTopology(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, value := range r.Header.Values("Accept") {
		for _, raw := range advisoryMediaRanges(value) {
			mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(raw))
			if err != nil || mediaType != "text/event-stream" || params["hikyo-topology"] != "1" {
				continue
			}
			if rawQuality, ok := params["q"]; ok {
				quality, err := strconv.ParseFloat(rawQuality, 64)
				if err != nil || !(quality > 0 && quality <= 1) {
					continue
				}
			}
			return true
		}
	}
	return false
}

// Commas inside quoted extension values separate neither media ranges nor an
// opt-in. Let mime.ParseMediaType validate each complete range afterwards.
func advisoryMediaRanges(value string) []string {
	var ranges []string
	start := 0
	quoted, escaped := false, false
	for i, c := range value {
		switch {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			ranges = append(ranges, value[start:i])
			start = i + 1
		}
	}
	return append(ranges, value[start:])
}

type eventStream struct {
	ctx             context.Context
	events          <-chan service.AdvisoryEvent
	retry           time.Duration
	includeTopology bool
}

func (s eventStream) VisitWatchProjectEventsResponse(w http.ResponseWriter) error {
	controller := http.NewResponseController(w)
	writeFrame := func(frame []byte) error {
		if err := controller.SetWriteDeadline(time.Now().Add(SSEWriteTimeout)); err != nil {
			return err
		}
		if _, err := w.Write(frame); err != nil {
			return err
		}
		if err := controller.Flush(); err != nil {
			return err
		}
		// HTTP/2 enforces the timer even while idle. Only an active frame may
		// carry a deadline; a healthy stream can wait for its next heartbeat.
		return controller.SetWriteDeadline(time.Time{})
	}
	w.Header().Set("Content-Type", "text/event-stream")
	// No storage and no proxy buffering: an intermediary that buffers a stream
	// turns it into a hang, and one that caches it turns it into a lie.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Accept")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "keep-alive")
	if err := writeFrame(fmt.Appendf(nil, "retry: %d\n\n", s.retry.Milliseconds())); err != nil {
		return err
	}

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-ticker.C:
			// A comment line: valid SSE, ignored by every client, and enough
			// to defeat an idle timeout and to notice a dead peer.
			if err := writeFrame([]byte(": heartbeat\n\n")); err != nil {
				return nil
			}
		case ev, ok := <-s.events:
			if !ok {
				// The subscriber fell behind or the instance is shutting down.
				// Ending the response is the right answer: the client
				// reconnects and refetches, and nothing was lost that the
				// signals endpoint cannot supply.
				return nil
			}
			if ev.Type == service.AdvisoryEnvironmentsChanged && !s.includeTopology {
				continue
			}
			payload, err := json.Marshal(wireAdvisory(ev), jsonwire.Stable)
			if err != nil {
				return err
			}
			if err := writeFrame(fmt.Appendf(nil, "event: %s\ndata: %s\n\n", ev.Type, payload)); err != nil {
				return nil
			}
		}
	}
}

// wireAdvisory is the event body: metadata only. There is no value field and
// no change-token field, and there must never be one.
func wireAdvisory(ev service.AdvisoryEvent) map[string]any {
	if ev.Type == service.AdvisoryEnvironmentsChanged {
		return map[string]any{"type": ev.Type, "project_id": ev.ProjectID}
	}
	out := map[string]any{
		"type":           ev.Type,
		"environment_id": ev.EnvironmentID,
	}
	if ev.KeyID != "" {
		out["key_id"] = ev.KeyID
		out["name"] = ev.KeyName
	}
	if ev.Revision > 0 {
		out["revision"] = ev.Revision
	}
	if ev.ActorID != "" {
		out["actor_id"] = ev.ActorID
	}
	return out
}
