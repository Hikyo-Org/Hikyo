package audit

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/freetext"
)

// --- token-grammar redaction (CI invariant 4: round-trip over the hik_
// grammar including embedded-in-noise cases) ---

func TestRedactTokens(t *testing.T) {
	token := "hik_1_wl_" + strings.Repeat("Ab3", 15) + "x9"
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"bare token", token, freetext.RedactionMarker},
		{"embedded in user agent", "curl/8.1 (auth: " + token + ") linux", "curl/8.1 (auth: " + freetext.RedactionMarker + ") linux"},
		{"embedded in noise no delimiters", "xx" + token, "xx" + freetext.RedactionMarker},
		{"two tokens", token + " and " + token, freetext.RedactionMarker + " and " + freetext.RedactionMarker},
		{"automation type", "hik_1_au_" + strings.Repeat("Z", 40), freetext.RedactionMarker},
		{"bootstrap type", "hik_2_bs_" + strings.Repeat("k", 30), freetext.RedactionMarker},
		{"scim type (amended grammar)", "hik_1_scim_" + strings.Repeat("q", 30), freetext.RedactionMarker},
		{"handoff state type", "hik_1_hs_" + strings.Repeat("h", 43), freetext.RedactionMarker},
		{"handoff code type", "hik_1_hc_" + strings.Repeat("c", 43), freetext.RedactionMarker},
		{"sign-up token type", "hik_1_su_" + strings.Repeat("s", 43), freetext.RedactionMarker},
		{"sign-up token in a fragment", "https://hikyo.test/signup#token=hik_1_su_" + strings.Repeat("s", 43) + "&landing=none", "https://hikyo.test/signup#token=" + freetext.RedactionMarker + "&landing=none"},
		{"legacy artifact remains secret", "ew_1_wl_" + strings.Repeat("L", 40), freetext.RedactionMarker},
		{"prose mentioning hik_ is kept", "the hik_ prefix marks tokens", "the hik_ prefix marks tokens"},
		{"short body is not a token", "hik_1_wl_short", "hik_1_wl_short"},
		{"no match", "ordinary free text", "ordinary free text"},
	}
	for _, c := range cases {
		if got := RedactTokens(c.in); got != c.want {
			t.Errorf("%s: RedactTokens(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestSanitizeFreeText(t *testing.T) {
	if got := SanitizeFreeText("a\x00b\r\nc"); got != "abc" {
		t.Errorf("control characters survive: %q", got)
	}
	if got := SanitizeFreeText("bad\xffutf8"); got != "bad�utf8" {
		t.Errorf("invalid UTF-8 not replaced: %q", got)
	}
	long := strings.Repeat("é", freetext.FreeTextBound) // 2 bytes each: must cut on a rune boundary
	got := SanitizeFreeText(long)
	if len(got) > freetext.FreeTextBound {
		t.Errorf("bound not applied: %d bytes", len(got))
	}
	if !strings.HasSuffix(got, "é") {
		t.Errorf("truncation split a rune: %q", got[len(got)-4:])
	}
	// Idempotence: the write boundary re-checks by comparing against a
	// second sanitization pass, so the function must be a fixpoint.
	inputs := []string{"plain", "tok hik_1_wl_" + strings.Repeat("A", 40), strings.Repeat("x", 2*freetext.FreeTextBound), "c\x01c"}
	for _, in := range inputs {
		once := SanitizeFreeText(in)
		if twice := SanitizeFreeText(once); twice != once {
			t.Errorf("not idempotent on %q: %q != %q", in, twice, once)
		}
	}
}

// --- registry well-formedness (CI invariants 1, 10, 12) ---

func TestRegistryWellFormed(t *testing.T) {
	for _, typ := range Types() {
		spec, _ := Spec(typ)
		cat, action, ok := strings.Cut(string(typ), ".")
		if !ok || cat == "" || action == "" {
			t.Errorf("%s: not category.action shaped", typ)
		}
		if spec.SchemaVersion < 1 {
			t.Errorf("%s: schema version %d", typ, spec.SchemaVersion)
		}
		// Class totality (invariant 10): exactly one retention class.
		if spec.Retention != RetentionAccess && spec.Retention != RetentionSecurity {
			t.Errorf("%s: unclassed retention %q", typ, spec.Retention)
		}
		if len(spec.Outcomes) == 0 {
			t.Errorf("%s: no licensed outcomes", typ)
		}
		if len(spec.Trails) == 0 {
			t.Errorf("%s: no trail declared", typ)
		}
		// Outcome licensing (invariant 12): intent / unknown / disconnected
		// only where the envelope section licenses them.
		if spec.Outcomes[OutcomeIntent] && typ != EventRegistrationMailIntent && typ != EventMemberEmailInvitationDispatch && typ != EventAuditExportStarted && typ != EventAdapterPushIntent && typ != EventUpdateRequested && typ != EventDynamicLeaseTransitionIntent && typ != EventPKICertificateTransitionIntent && typ != EventIncidentItemIntent && typ != EventRotationRunIntent {
			t.Errorf("%s: intent outcome licensed outside the INTENT-phase set", typ)
		}
		if spec.Outcomes[OutcomeUnknown] && typ != EventAdapterPushOutcome && typ != EventDynamicLeaseTransitionOutcome && typ != EventPKICertificateTransitionOutcome && typ != EventIncidentItemOutcome && typ != EventRotationRunOutcome {
			t.Errorf("%s: unknown outcome licensed outside adapter.push_outcome", typ)
		}
		if spec.Outcomes[OutcomeDisconnected] && typ != EventAuditExportCompleted {
			t.Errorf("%s: disconnected outcome licensed outside audit.export_completed", typ)
		}
	}

	source, err := os.ReadFile("registry.go")
	if err != nil {
		t.Fatalf("read registry source: %v", err)
	}
	for i, line := range strings.Split(string(source), "\n") {
		if !strings.Contains(line, "Kind: KindString") || !strings.Contains(line, "//") || !strings.Contains(line, "|") || strings.Contains(line, "Enum:") {
			continue
		}
		// Authentication methods are intentionally open: OIDC and SAML values
		// include provider-controlled issuer/entity identifiers.
		if strings.Contains(line, `"method":`) {
			continue
		}
		t.Errorf("registry.go:%d: KindString field closes values only in prose: %s", i+1, strings.TrimSpace(line))
	}
}

func TestAdapterCatalogueIsClosedAndLicensesExternalEffectPhases(t *testing.T) {
	want := map[EventType]bool{
		EventAdapterConfigure: true, EventAdapterCredentialReplace: true, EventAdapterCredentialRevoke: true,
		EventAdapterAdopt: true, EventAdapterInspect: true, EventAdapterPlan: true, EventAdapterTest: true,
		EventAdapterSyncRequested: true, EventAdapterPushIntent: true, EventAdapterPushOutcome: true,
		EventAdapterKeyDelivered: true, EventAdapterAbort: true, EventAdapterScrub: true, EventAdapterSuperseded: true,
	}
	for _, typ := range Types() {
		if strings.HasPrefix(string(typ), "adapter.") {
			if !want[typ] {
				t.Errorf("unexpected adapter event %q", typ)
			}
			delete(want, typ)
		}
	}
	for missing := range want {
		t.Errorf("missing adapter event %q", missing)
	}
	intent, _ := Spec(EventAdapterPushIntent)
	outcome, _ := Spec(EventAdapterPushOutcome)
	if len(intent.Outcomes) != 1 || !intent.Outcomes[OutcomeIntent] {
		t.Errorf("push intent outcomes = %v", intent.Outcomes)
	}
	if !outcome.Outcomes[OutcomeUnknown] || outcome.Outcomes[OutcomeIntent] {
		t.Errorf("push outcome outcomes = %v", outcome.Outcomes)
	}
	exact := map[EventType][]Outcome{
		EventAdapterConfigure:         {OutcomeSuccess, OutcomeDenied, OutcomeFailure},
		EventAdapterCredentialReplace: {OutcomeSuccess, OutcomeDenied, OutcomeFailure},
		EventAdapterCredentialRevoke:  {OutcomeSuccess, OutcomeDenied, OutcomeFailure},
		EventAdapterAdopt:             {OutcomeSuccess, OutcomeDenied, OutcomeFailure},
		EventAdapterInspect:           {OutcomeSuccess, OutcomeDenied},
		EventAdapterPlan:              {OutcomeSuccess, OutcomeDenied, OutcomeFailure},
		EventAdapterTest:              {OutcomeSuccess, OutcomeDenied, OutcomeFailure},
		EventAdapterSyncRequested:     {OutcomeSuccess, OutcomeDenied},
		EventAdapterPushIntent:        {OutcomeIntent},
		EventAdapterPushOutcome:       {OutcomeSuccess, OutcomeFailure, OutcomeUnknown},
		EventAdapterKeyDelivered:      {OutcomeSuccess},
		EventAdapterAbort:             {OutcomeFailure},
		EventAdapterScrub:             {OutcomeSuccess, OutcomeFailure},
		EventAdapterSuperseded:        {OutcomeSuccess},
	}
	for typ, allowed := range exact {
		spec, _ := Spec(typ)
		if len(spec.Outcomes) != len(allowed) {
			t.Errorf("%s outcomes = %v, want exactly %v", typ, spec.Outcomes, allowed)
			continue
		}
		for _, value := range allowed {
			if !spec.Outcomes[value] {
				t.Errorf("%s outcomes = %v, missing %s", typ, spec.Outcomes, value)
			}
		}
	}
}

func TestAdapterAuthorityAuditSchemasAreClosed(t *testing.T) {
	credential, _ := Spec(EventAdapterCredentialReplace)
	wantCredential := map[string]bool{"credential_present": true, "previous_authority": true, "authority": true}
	if len(credential.Schema) != len(wantCredential) {
		t.Fatalf("credential_replace fields=%v, want exactly %v", credential.Schema, wantCredential)
	}
	for field := range wantCredential {
		got, ok := credential.Schema[field]
		if !ok || !got.Required {
			t.Errorf("credential_replace field %q=%+v, want required", field, got)
		}
	}
	configure, _ := Spec(EventAdapterConfigure)
	if got := configure.Schema["previous_authority"]; got.Required {
		t.Fatalf("configure previous_authority=%+v, narrowing must be able to omit it", got)
	}
	if got := configure.Schema["authority"]; !got.Required {
		t.Fatalf("configure authority=%+v, want required", got)
	}
}

func TestCLIReauthHandoffAuditSchemaIsClosed(t *testing.T) {
	spec, ok := Spec(EventAuthCLIReauthHandoff)
	if !ok {
		t.Fatal("auth.cli_reauth_handoff is not registered")
	}
	if len(spec.Outcomes) != 2 || !spec.Outcomes[OutcomeSuccess] || !spec.Outcomes[OutcomeFailure] {
		t.Fatalf("outcomes=%v, want exactly success|failure", spec.Outcomes)
	}
	want := map[string]bool{
		"phase": true, "handoff_id": false, "operation": false,
		"environment_ids": false, "cause": false,
	}
	if len(spec.Schema) != len(want) {
		t.Fatalf("fields=%v, want exactly %v", spec.Schema, want)
	}
	for field, required := range want {
		got, ok := spec.Schema[field]
		if !ok || got.Required != required {
			t.Errorf("field %q=%+v, required=%t", field, got, required)
		}
	}
	if got := spec.Schema["phase"].Enum; !slices.Equal(got, []string{"start", "inspect", "approve", "redeem"}) {
		t.Errorf("phase enum=%v", got)
	}
	if got := spec.Schema["cause"].Enum; !slices.Equal(got, []string{"invalid_request", "unauthenticated", "unauthorized", "invalid_or_expired", "reauth_required", "pkce_mismatch", "already_consumed"}) {
		t.Errorf("cause enum=%v", got)
	}
	for _, forbidden := range []string{"state", "code", "verifier", "bearer", "credential"} {
		if _, ok := spec.Schema[forbidden]; ok {
			t.Errorf("forbidden handoff payload field %q is registered", forbidden)
		}
	}
}

// TestDeliveryFetchedRecordsAcknowledgedKeys pins the k8s ADR § Loader-control
// obligation: the presented acknowledgement list is recorded on EVERY fetch, an
// empty list included, so the closed schema requires the member and rejects a
// payload that omits it. Present-and-empty is not omission — an empty list must
// still validate, because a fetch that acknowledged nothing records exactly that.
func TestDeliveryFetchedRecordsAcknowledgedKeys(t *testing.T) {
	spec, ok := Spec(EventDeliveryFetched)
	if !ok {
		t.Fatal("identity.delivery_fetched is not registered")
	}
	ack, ok := spec.Schema["acknowledged_keys"]
	if !ok || !ack.Required {
		t.Fatalf("acknowledged_keys spec = %+v, want Required", ack)
	}

	// A complete payload carrying an EMPTY list validates: the acknowledgement
	// was present, it was just empty.
	full := Payload{
		"disposition":          "full",
		"credential_id":        "mcr_1",
		"credential_kind":      "bearer",
		"principal_class":      "workload",
		"scope":                "org_a/prj_a1/env_a1",
		"key_count":            2,
		"projection":           "full",
		"acknowledged_keys":    []string{},
		"delivered_count":      1,
		"change_token_version": "v1",
		"cursor_presented":     false,
	}
	if err := spec.Schema.validate(EventDeliveryFetched, full); err != nil {
		t.Fatalf("a complete payload with an empty acknowledged_keys was rejected: %v", err)
	}

	// Omitting the member is REJECTED (fail-closed): a fetch record without the
	// acknowledgement is a silent absence the contract does not permit.
	delete(full, "acknowledged_keys")
	if err := spec.Schema.validate(EventDeliveryFetched, full); err == nil {
		t.Fatal("a payload omitting acknowledged_keys validated; the member must be required")
	}
}

// TestRegistryForbiddenPayloadContent is invariant 4's schema half: no
// registered payload schema may declare a field whose name suggests it
// carries the forbidden content classes (secret plaintext, bearer/credential
// material, password/MFA material, instance-derived JSON paths).
func TestRegistryForbiddenPayloadContent(t *testing.T) {
	forbidden := []string{
		"value", "plaintext", "secret", "token", "bearer", "password",
		"verifier", "mfa", "seed", "recovery_code", "json_path", "path",
	}
	for _, typ := range Types() {
		for field := range mustSpec(typ).Schema {
			lower := strings.ToLower(field)
			for _, bad := range forbidden {
				if lower == bad || strings.HasSuffix(lower, "_"+bad) || strings.HasPrefix(lower, bad+"_") {
					t.Errorf("%s: payload field %q matches forbidden content class %q", typ, field, bad)
				}
			}
		}
	}
}

// TestRegistryNoOutcomeShadow: no payload field may shadow the envelope
// outcome (invariant 12).
func TestRegistryNoOutcomeShadow(t *testing.T) {
	for _, typ := range Types() {
		for field := range mustSpec(typ).Schema {
			if strings.EqualFold(field, "outcome") {
				t.Errorf("%s: payload field %q shadows the envelope outcome", typ, field)
			}
		}
	}
}

// --- envelope validation ---

func validEvent() (Event, domain.Scope) {
	return Event{
		ID:            "evt_0198b6de-0000-7000-8000-000000000001",
		Type:          EventGrantDenied,
		SchemaVersion: 1,
		OccurredAt:    time.Now().UTC(),
		Actor:         Actor{ID: "usr_a", Class: ActorHuman, CredentialID: "ses_a"},
		Outcome:       OutcomeDenied,
		Origin:        OriginAPI,
		Payload: Payload{
			"operation":  "environment.read",
			"formula":    "read@environment",
			"resolution": "resolvable",
		},
	}, domain.Scope{Org: "org_a"}
}

func TestValidateAccepts(t *testing.T) {
	e, scope := validEvent()
	if err := Validate(e, TrailTenant, scope); err != nil {
		t.Fatalf("valid event refused: %v", err)
	}
}

func TestValidateRefusals(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(*Event, *domain.Scope)
		trail Trail
		want  string
	}{
		{"unregistered type", func(e *Event, _ *domain.Scope) { e.Type = "nope.nope" }, TrailTenant, "closed registry"},
		{"missing id", func(e *Event, _ *domain.Scope) { e.ID = "" }, TrailTenant, "without an id"},
		{"schema version drift", func(e *Event, _ *domain.Scope) { e.SchemaVersion = 2 }, TrailTenant, "schema version"},
		{"unlicensed outcome", func(e *Event, _ *domain.Scope) { e.Outcome = OutcomeSuccess }, TrailTenant, "not licensed"},
		{"zero occurred_at", func(e *Event, _ *domain.Scope) { e.OccurredAt = time.Time{} }, TrailTenant, "occurred_at"},
		{"unknown actor class", func(e *Event, _ *domain.Scope) { e.Actor.Class = "robot" }, TrailTenant, "actor class"},
		{"unauthenticated with principal", func(e *Event, _ *domain.Scope) { e.Actor = Actor{ID: "x", Class: ActorUnauthenticated} }, TrailTenant, "unauthenticated"},
		{"unknown origin", func(e *Event, _ *domain.Scope) { e.Origin = "carrier-pigeon" }, TrailTenant, "origin"},
		{"tenant event without chain", func(_ *Event, s *domain.Scope) { *s = domain.Scope{} }, TrailTenant, "org chain"},
		{"gapped chain", func(_ *Event, s *domain.Scope) { *s = domain.Scope{Org: "o", Env: "e"} }, TrailTenant, "scope"},
		{"instance event with chain", func(e *Event, _ *domain.Scope) { e.Payload["resolution"] = "unresolvable" }, TrailInstance, "tenant chain"},
		{"unregistered payload field", func(e *Event, _ *domain.Scope) { e.Payload["grants_missing"] = "reveal" }, TrailTenant, "not in the registered schema"},
		{"missing required field", func(e *Event, _ *domain.Scope) { delete(e.Payload, "formula") }, TrailTenant, "required field"},
		{"kind mismatch", func(e *Event, _ *domain.Scope) { e.Payload["operation"] = 7 }, TrailTenant, "want string"},
		{"unsanitized free text", func(e *Event, _ *domain.Scope) { e.Payload["claimed_org"] = "org\x00evil" }, TrailTenant, "sanitized"},
		{"token in free text", func(e *Event, _ *domain.Scope) { e.Payload["claimed_org"] = "hik_1_wl_" + strings.Repeat("A", 40) }, TrailTenant, "sanitized"},
		{"unsanitized user agent", func(e *Event, _ *domain.Scope) { e.UserAgent = "agent\x07" }, TrailTenant, "user_agent"},
	}
	for _, c := range cases {
		e, scope := validEvent()
		c.mut(&e, &scope)
		err := Validate(e, c.trail, scope)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not mention %q", c.name, err, c.want)
		}
	}
}

func TestValidateRefusesValuesOutsideClosedTaxonomies(t *testing.T) {
	cases := []struct {
		name    string
		typ     EventType
		outcome Outcome
		trail   Trail
		scope   domain.Scope
		field   string
		payload Payload
		want    []string
	}{
		{"grant resolution", EventGrantDenied, OutcomeDenied, TrailTenant, domain.Scope{Org: "org_a"}, "resolution",
			Payload{"operation": "environment.read", "formula": "read@environment", "resolution": "resolvable"},
			[]string{"resolvable", "unresolvable"}},
		{"login artifact", EventAuthLogin, OutcomeSuccess, TrailInstance, domain.Scope{}, "artifact",
			Payload{"method": "local-password", "artifact": "browser", "subject_resolved": true},
			[]string{"cli", "browser"}},
		{"login assurance", EventAuthLogin, OutcomeSuccess, TrailInstance, domain.Scope{}, "assurance",
			Payload{"method": "local-password", "artifact": "browser", "subject_resolved": true, "assurance": "single-factor"},
			[]string{"single-factor", "multi-factor"}},
		{"authority issuer", EventAuthAuthorityMinted, OutcomeSuccess, TrailInstance, domain.Scope{}, "issued_by",
			Payload{"authority_id": "cea_a", "account_id": "acc_a", "issued_by": "bootstrap", "delivery": "terminal"},
			[]string{"bootstrap", "credential-reset", "break-glass", "recovery", "invitation"}},
		{"authority delivery", EventAuthAuthorityMinted, OutcomeSuccess, TrailInstance, domain.Scope{}, "delivery",
			Payload{"authority_id": "cea_a", "account_id": "acc_a", "issued_by": "bootstrap", "delivery": "stdout"},
			[]string{"file", "terminal", "stdout", "response"}},
		{"throttle scope", EventAuthThrottleCrossed, OutcomeFailure, TrailInstance, domain.Scope{}, "scope",
			Payload{"scope": "account", "subject_resolved": true},
			[]string{"account", "source-ip", "instance"}},
		{"OIDC purpose", EventOIDCLogin, OutcomeSuccess, TrailInstance, domain.Scope{}, "purpose",
			Payload{"method": "oidc:issuer", "purpose": "login", "account_id": "acc_a", "assurance": "single-factor", "provider_id": "idp_a", "provider_row_version": 1},
			[]string{"login", "reauth", "claim"}},
		{"OIDC assurance", EventOIDCLogin, OutcomeSuccess, TrailInstance, domain.Scope{}, "assurance",
			Payload{"method": "oidc:issuer", "purpose": "login", "account_id": "acc_a", "assurance": "single-factor", "provider_id": "idp_a", "provider_row_version": 1},
			[]string{"single-factor", "multi-factor"}},
		{"OIDC refusal cause", EventOIDCRefused, OutcomeFailure, TrailInstance, domain.Scope{}, "cause",
			Payload{"cause": "mixup"},
			[]string{"mixup", "nonce", "purpose", "state", "issuer", "audience", "signature", "epoch", "idp-error", "expired", "unknown-identity", "no-assurance-policy", "no-auth-time", "binding", "reconciliation", "window-zero", "no-possession", "downgrade", "identity-exists"}},
		{"OIDC refusal purpose", EventOIDCRefused, OutcomeFailure, TrailInstance, domain.Scope{}, "purpose",
			Payload{"cause": "identity-exists", "purpose": "claim"},
			[]string{"login", "link", "reauth", "claim", "establish"}},
		{"authority refusal cause", EventAuthAuthorityRefused, OutcomeFailure, TrailInstance, domain.Scope{}, "cause",
			Payload{"cause": "purpose"},
			[]string{"malformed", "unknown", "consumed", "expired", "epoch-superseded", "purpose", "linked-identity", "instance-step-up"}},
		{"established credential kind", EventAuthCredentialEstablished, OutcomeSuccess, TrailInstance, domain.Scope{}, "established_credential_kind",
			Payload{"authority_id": "cea_a", "account_id": "acc_a", "credential": "oidc", "established_credential_kind": "oidc"},
			[]string{"password", "oidc", "oauth2"}},
		{"provider change", EventOIDCProviderChanged, OutcomeSuccess, TrailInstance, domain.Scope{}, "change",
			Payload{"provider_id": "idp_a", "change": "created", "sessions_swept": 0},
			[]string{"created", "updated", "deleted"}},
		{"provider query", EventOIDCProviderRead, OutcomeSuccess, TrailInstance, domain.Scope{}, "query",
			Payload{"query": "get", "row_count": 1},
			[]string{"get", "list"}},
		{"reset issuer", EventAuthCredentialResetIssued, OutcomeFailure, TrailInstance, domain.Scope{}, "issued_by",
			Payload{"target_principal": "usr_a", "issued_by": "credential-reset", "authority": "network"},
			[]string{"credential-reset", "break-glass"}},
		{"reset authority", EventAuthCredentialResetIssued, OutcomeFailure, TrailInstance, domain.Scope{}, "authority",
			Payload{"target_principal": "usr_a", "issued_by": "credential-reset", "authority": "network"},
			[]string{"network", "local-host"}},
		{"organization query", EventOrgRead, OutcomeSuccess, TrailInstance, domain.Scope{}, "query",
			Payload{"query": "count", "row_count": 1},
			[]string{"get", "list", "count"}},
		{"origin allowlist change", EventRemoteOriginAllowlistChanged, OutcomeSuccess, TrailInstance, domain.Scope{}, "change",
			Payload{"origin": "https://example.com", "change": "added", "sessions_revoked": 0},
			[]string{"added", "removed"}},
		{"handoff stage", EventRemoteHandoffFailed, OutcomeFailure, TrailInstance, domain.Scope{}, "stage",
			Payload{"handoff_id": "hnd_a", "origin": "https://example.com", "stage": "start", "cause": "origin-not-allowed"},
			[]string{"start", "callback", "redeem"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec, ok := Spec(c.typ)
			if !ok {
				t.Fatalf("%s is not registered", c.typ)
			}
			if got := spec.Schema[c.field].Enum; !slices.Equal(got, c.want) {
				t.Fatalf("%s field %q enum = %v, want %v", c.typ, c.field, got, c.want)
			}

			e := Event{
				ID:            "evt_0198b6de-0000-7000-8000-000000000001",
				Type:          c.typ,
				SchemaVersion: 1,
				OccurredAt:    time.Now().UTC(),
				Actor:         Actor{Class: ActorSystem},
				Outcome:       c.outcome,
				Origin:        OriginSystem,
				Payload:       c.payload,
			}
			if err := Validate(e, c.trail, c.scope); err != nil {
				t.Fatalf("valid event refused: %v", err)
			}
			e.Payload[c.field] = "outside-taxonomy"
			if err := Validate(e, c.trail, c.scope); err == nil || !strings.Contains(err.Error(), "outside the closed set") {
				t.Fatalf("invalid %s accepted or returned wrong error: %v", c.field, err)
			}
		})
	}
}

func TestValidateWrongTrail(t *testing.T) {
	e, _ := validEvent()
	e.Type = EventProjectCreated
	e.Payload = Payload{"name": "proj"}
	e.Outcome = OutcomeSuccess
	if err := Validate(e, TrailInstance, domain.Scope{}); err == nil {
		t.Fatal("tenant-only type accepted on the instance trail")
	}
}

func TestScopeClass(t *testing.T) {
	for _, c := range []struct {
		scope domain.Scope
		trail Trail
		want  string
	}{
		{domain.Scope{}, TrailInstance, "instance"},
		{domain.Scope{Org: "o"}, TrailTenant, "org"},
		{domain.Scope{Org: "o", Project: "p"}, TrailTenant, "project"},
		{domain.Scope{Org: "o", Project: "p", Env: "e"}, TrailTenant, "env"},
	} {
		got, err := ScopeClass(c.trail, c.scope)
		if err != nil || got != c.want {
			t.Errorf("ScopeClass(%v, %v) = %q, %v; want %q", c.trail, c.scope, got, err, c.want)
		}
	}
	if _, err := ScopeClass(TrailTenant, domain.Scope{}); err == nil {
		t.Error("empty tenant scope accepted")
	}
}

// TestScanningKeyRotatedSchema pins the registered crypto.scanning_key_rotated
// row as the exact parallel of crypto.token_key_rotated (#74).
func TestScanningKeyRotatedSchema(t *testing.T) {
	spec, ok := Spec(EventScanningKeyRotated)
	if !ok {
		t.Fatal("crypto.scanning_key_rotated is not registered")
	}
	if spec.Retention != RetentionSecurity {
		t.Errorf("retention = %q, want security", spec.Retention)
	}
	if len(spec.Outcomes) != 1 || !spec.Outcomes[OutcomeSuccess] {
		t.Errorf("outcomes = %v, want exactly success", spec.Outcomes)
	}
	if len(spec.Trails) != 1 || !spec.Trails[TrailInstance] {
		t.Errorf("trails = %v, want exactly instance", spec.Trails)
	}
	want := map[string]bool{"key_version": true}
	if len(spec.Schema) != len(want) {
		t.Fatalf("fields = %v, want exactly %v", spec.Schema, want)
	}
	if got := spec.Schema["key_version"]; got.Kind != KindInt || !got.Required {
		t.Errorf("key_version = %+v, want required int", got)
	}
}

// TestScanningFindingSpecsAreClosed proves the four scanning.* finding events
// (#74, ADR section 5) are registered and that their closed schemas make
// matched content unrepresentable: no field name carries matched material, and
// validate() refuses a payload that smuggles it in (SS4). The per-field shapes
// are covered by the registry's own well-formedness validation.
func TestScanningFindingSpecsAreClosed(t *testing.T) {
	finding := []EventType{
		EventScanningFindingWarned, EventScanningFindingDismissed,
		EventScanningFindingBlocked, EventScanningFindingOverridden,
	}
	for _, et := range finding {
		spec, ok := Spec(et)
		if !ok {
			t.Errorf("%s is not in the live registry, but its emitter is wired", et)
			continue
		}
		for _, forbidden := range []string{"match", "matched_text", "offset", "length", "excerpt", "fingerprint", "value"} {
			if _, ok := spec.Schema[forbidden]; ok {
				t.Errorf("%s schema declares forbidden field %q", et, forbidden)
			}
		}
		if err := spec.Schema.validate(et, Payload{"rule_id": "x", "matched_text": "AKIA..."}); err == nil {
			t.Errorf("%s accepted a payload carrying matched_text — the closed schema must reject it", et)
		}
	}
}

func mustSpec(t EventType) TypeSpec {
	spec, ok := Spec(t)
	if !ok {
		panic("unregistered type in test: " + string(t))
	}
	return spec
}

// TestTransitSchemasCannotCarryMaterial pins transit ADR invariant 6: every
// transit.* schema is closed, declares no field that could carry plaintext,
// ciphertext, context, signature, MAC, digest, data key or key material, and
// validate() refuses a payload that tries to smuggle one in.
func TestTransitSchemasCannotCarryMaterial(t *testing.T) {
	transit := map[EventType]Payload{
		EventTransitKeyCreated:      {"algorithm": "xchacha20-poly1305", "custody": "software", "allowed_operations": []string{"encrypt"}, "rotation_period_seconds": int64(0), "caller_count": int64(0)},
		EventTransitKeyConfigured:   {"min_encrypt_version": int64(1), "min_decrypt_version": int64(1), "rotation_period_seconds": int64(0), "caller_count": int64(0), "callers_changed": false},
		EventTransitKeyRotated:      {"version": int64(2), "trigger": "operator"},
		EventTransitKeyStateChanged: {"action": "disable", "from_state": "active", "to_state": "disabled"},
		EventTransitKeyTrimmed:      {"min_decrypt_version": int64(2), "versions_deleted": int64(1)},
		EventTransitKeyDestroyed:    {"custody": "software", "versions_erased": int64(1)},
		EventTransitOperation:       {"operation": "encrypt", "key_version": int64(2), "input_bytes": int64(5), "output_bytes": int64(80)},
	}
	forbidden := []string{
		"plaintext", "ciphertext", "context", "associated_data", "input", "output",
		"signature", "mac", "hmac", "digest", "hash", "data_key", "datakey",
		"key_material", "material", "public_key", "message", "value",
	}
	for et, valid := range transit {
		spec, ok := Spec(et)
		if !ok {
			t.Errorf("%s is not registered", et)
			continue
		}
		if err := spec.Schema.validate(et, valid); err != nil {
			t.Fatalf("%s refused its valid baseline: %v", et, err)
		}
		for _, f := range forbidden {
			if _, ok := spec.Schema[f]; ok {
				t.Errorf("%s schema declares forbidden field %q", et, f)
			}
			payload := make(Payload, len(valid)+1)
			for field, value := range valid {
				payload[field] = value
			}
			payload[f] = "c2VjcmV0"
			if err := spec.Schema.validate(et, payload); err == nil {
				t.Errorf("%s accepted a payload carrying %q", et, f)
			}
		}
	}
	op := mustSpec(EventTransitOperation)
	if err := op.Schema.validate(EventTransitOperation, Payload{
		"operation": "encrypt", "key_version": int64(2), "input_bytes": int64(5), "output_bytes": int64(80),
	}); err != nil {
		t.Fatalf("a well-formed transit.operation payload was refused: %v", err)
	}
	if err := op.Schema.validate(EventTransitOperation, Payload{
		"operation": "export", "input_bytes": int64(0), "output_bytes": int64(0),
	}); err == nil {
		t.Fatal("an operation outside the closed set was accepted")
	}
}

// TestIncidentItemEventsAdmitOnlyTheClosedVocabulary: the catalogue, not the
// emitter, refuses an owner function or object kind outside the ledger's
// vocabulary.
func TestIncidentItemEventsAdmitOnlyTheClosedVocabulary(t *testing.T) {
	event := func(owner, kind string) Event {
		e, _ := validEvent()
		e.Type, e.Outcome, e.Origin = EventIncidentItemIntent, OutcomeIntent, OriginSystem
		e.Object = Object{Type: "incident", ID: "inc_x"}
		e.CorrelationID = "inc_x"
		e.Payload = Payload{"item_id": "itm_x", "owner_function": owner, "object_kind": kind, "object_id": "ses_x"}
		return e
	}
	if err := Validate(event(domain.OwnerSessionRevoke, domain.ObjectKindSession), TrailInstance, domain.Scope{}); err != nil {
		t.Fatalf("a vocabulary pair was refused: %v", err)
	}
	for name, e := range map[string]Event{
		"owner outside the vocabulary": event("grant.revoke", domain.ObjectKindSession),
		"kind outside the vocabulary":  event(domain.OwnerSessionRevoke, "grant"),
	} {
		if Validate(e, TrailInstance, domain.Scope{}) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
