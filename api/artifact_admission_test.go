package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func TestOperationForDerivesArtifactEligibilityFromEmbeddedContract(t *testing.T) {
	req := &http.Request{
		Method: http.MethodGet,
		URL: &url.URL{Path: PathPrefix +
			"/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fee/projects/" +
			"prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fdd/environments/" +
			"env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fcc/values"},
		Header: http.Header{},
	}
	matched, err := MatchRequest(req)
	if err != nil {
		t.Fatalf("embedded contract did not resolve the values-list operation: %v", err)
	}
	op := matched.Operation()
	if op.ID != "listValues" {
		t.Fatalf("operation id = %q, want listValues", op.ID)
	}
	artifacts := op.Artifacts()
	if len(artifacts) != 1 || artifacts[0] != "human-session" {
		t.Fatalf("artifact eligibility = %v, want [human-session]", artifacts)
	}
}

func TestAuthorizationOperationArtifactEligibilityDerivesFromEmbeddedContract(t *testing.T) {
	tests := []struct {
		operation string
		artifact  string
		want      bool
	}{
		{"remote.directory-serve", ArtifactInstanceCredential, true},
		{"remote.list", ArtifactInstanceCredential, false},
		{"delivery.fetch", ArtifactMachineCredential, true},
		{"delivery.fetch", ArtifactHumanSession, false},
		{"audit.query-project", ArtifactMachineCredential, true},
		{"audit.export-project", ArtifactMachineCredential, true},
		{"audit.query-env", ArtifactMachineCredential, true},
		{"audit.export-env", ArtifactMachineCredential, true},
		{"audit.query-org", ArtifactMachineCredential, false},
		{"audit.export-org", ArtifactMachineCredential, false},
		{"audit.instance-query", ArtifactMachineCredential, false},
		{"audit.instance-export", ArtifactMachineCredential, false},
	}
	for _, tt := range tests {
		t.Run(tt.operation+"/"+tt.artifact, func(t *testing.T) {
			got, described := AuthorizationOperationAdmitsArtifact(tt.operation, tt.artifact)
			if !described {
				t.Fatalf("authorization operation %q is absent from embedded contract", tt.operation)
			}
			if got != tt.want {
				t.Fatalf("admitted = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestWorkloadRevealHistoryWireSurfaceStaysPinBound(t *testing.T) {
	loadOnce.Do(load)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	// This is intentionally set equality over every machine-credential route.
	// All routes except delivery are non-value-bearing for a read-only workload;
	// delivery's post-release presence-only behavior is proved end-to-end in
	// TestWorkloadRevealHistoryPinSQLite/Postgres.
	wantMachine := map[string]string{
		"queryProjectAudit":          "metadata audit reader; audit-read is automation-only",
		"exportProjectAudit":         "metadata audit export; audit-read is automation-only",
		"queryEnvAudit":              "metadata audit reader; audit-read is automation-only",
		"exportEnvAudit":             "metadata audit export; audit-read is automation-only",
		"listEnvironments":           "non-value-bearing environment metadata",
		"getEnvironment":             "non-value-bearing environment metadata",
		"createEnvironment":          "not reachable with workload read",
		"cloneEnvironment":           "not reachable with workload read; copy disclosure gates preserved",
		"deleteEnvironment":          "not reachable with workload read; protected deletion refused",
		"setValue":                   "write-only new draft, not reachable with workload read",
		"clearValue":                 "write-only absent draft, not reachable with workload read",
		"copyValues":                 "not reachable with workload read; source and destination reveal plus publish required for secrets",
		"listRevisionPins":           "non-value-bearing pin metadata",
		"listEnvironmentParameters":  "non-value-bearing public parameter declarations",
		"changeEnvironmentParameter": "not reachable with workload read; definitions-edit required",

		"exportDefinitions":       "non-value-bearing definitions",
		"checkDefinitions":        "non-value-bearing definitions",
		"createDefinitionsPlan":   "not reachable with workload read",
		"getDefinitionsPlan":      "not reachable with workload read",
		"applyDefinitionsPlan":    "not reachable with workload read",
		"getDefinitionsSettings":  "non-value-bearing settings",
		"getMachineReveal":        "non-value-bearing settings",
		"fetchDelivery":           "pin-bound value delivery",
		"reconcileOfflineRecords": "write-only disclosure records",
		// Delivery-target reports (#788): the value-free, closed-vocabulary
		// status write, never reachable with workload read alone.
		"reportDeliveryTarget":    "value-free status report, report-delivery-status required",
		"tombstoneDeliveryTarget": "value-free status tombstone, report-delivery-status required",
		// Generic file destinations (#164): the bound client's value-free report.
		"reportFileTarget":      "value-free file-target report, report-delivery-status required",
		"publishPendingChanges": "not reachable with workload read",
		"discardPendingDrafts":  "value-free draft removal, needs edit",
		"getRevision":           "non-value-bearing revision metadata",
		// Dynamic secrets (#147): a workload mints and manages its OWN leased
		// credential. Mint discloses a freshly created credential once (never a
		// stored Hikyo value); the rest carry lease metadata, no stored value.
		"mintLease":   "display-once leased credential mint",
		"renewLease":  "lease lifecycle, no stored value",
		"revokeLease": "lease lifecycle, no stored value",
		"listLeases":  "non-value-bearing lease metadata",
		"showLease":   "non-value-bearing lease metadata",
		// SSH user certificates (#155): a workload requests certificates only
		// through a profile that names it; a generated private key is created
		// for this response and disclosed once, never a stored value. Reads are
		// public trust material and certificate metadata.
		"issueSshCertificate":  "display-once generated SSH key or signature over a supplied key, requester list required",
		"revokeSshCertificate": "certificate lifecycle, no stored value",
		"listSshCertificates":  "non-value-bearing certificate metadata",
		"showSshCertificate":   "non-value-bearing certificate metadata",
		"listSshCas":           "public CA keys and metadata",
		"showSshCa":            "public CA keys and metadata",
		"getSshTrustedKeys":    "public CA keys",
		"getSshKrl":            "public revocation list",
		"listSshProfiles":      "non-value-bearing profile metadata",
		"showSshProfile":       "non-value-bearing profile metadata",
		// Transit (#156): the data plane computes over caller-supplied inputs
		// and the key the caller may use; it never returns a stored Hikyo value.
		// Decrypt authorizes by key, not by who encrypted: it returns plaintext
		// that any crypto-use holder on the same key encrypted (per-key caller
		// entries narrow this), and a plaintext data key is freshly generated
		// and display-once.
		"listTransitKeys":   "non-value-bearing key metadata",
		"showTransitKey":    "non-value-bearing key metadata",
		"transitEncrypt":    "caller-supplied input, crypto-use required",
		"transitDecrypt":    "plaintext sealed under this key by any permitted caller, crypto-use required",
		"transitRewrap":     "no plaintext returned, crypto-use required",
		"transitDataKey":    "fresh display-once data key, crypto-use required",
		"transitSign":       "caller-supplied input, crypto-use required",
		"transitVerify":     "verification verdict only, crypto-use required",
		"transitHMAC":       "caller-supplied input, crypto-use required",
		"transitVerifyHMAC": "verification verdict only, crypto-use required",
		// Private PKI (#154): a workload requests and manages its OWN service
		// certificate. A generated key is created for the caller and disclosed
		// once (never a stored Hikyo value); the rest is public certificate
		// material and metadata.
		"issueCertificate":        "display-once generated key or CSR certificate issuance",
		"renewCertificate":        "certificate lifecycle, no stored value",
		"revokeCertificate":       "certificate lifecycle, no stored value",
		"listCertificates":        "public certificates and metadata",
		"showCertificate":         "public certificate and metadata",
		"getCertificateCrl":       "public CRL",
		"listCertificateProfiles": "bound profile policy, no stored value",
	}
	seen := make(map[string]bool, len(wantMachine))
	for _, operation := range operations {
		if !operation.AdmitsArtifact(ArtifactMachineCredential) {
			continue
		}
		classification, expected := wantMachine[operation.ID]
		if !expected {
			t.Fatalf("unclassified machine-credential operation %s (%s %s)", operation.ID, operation.Method, operation.Path)
		}
		if classification == "" {
			t.Fatalf("machine-credential operation %s has an empty workload disclosure classification", operation.ID)
		}
		seen[operation.ID] = true
	}
	for operation := range wantMachine {
		if !seen[operation] {
			t.Fatalf("classified workload operation %s no longer admits machine credentials", operation)
		}
	}

	for _, operation := range operations {
		if operation.ID == "rollbackRevision" || operation.ID == "createRevisionPin" || operation.ID == "exportValues" {
			if operation.AdmitsArtifact(ArtifactMachineCredential) {
				t.Fatalf("historical value-control operation %s admits machine credentials", operation.ID)
			}
		}
	}
}

func TestCollectOperationsRejectsMissingOrEmptyArtifactEligibility(t *testing.T) {
	const base = `
openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /api/v1/test:
    get:
      operationId: testOperation
      x-hikyo-class: tenant
      ARTIFACTS
      x-hikyo-min-revision: 1
      responses:
        "200": {description: ok}
`
	for name, declaration := range map[string]string{
		"missing": "",
		"empty":   "x-hikyo-artifacts: []",
	} {
		t.Run(name, func(t *testing.T) {
			loader := &openapi3.Loader{IsExternalRefsAllowed: false}
			doc, err := loader.LoadFromData([]byte(strings.Replace(base, "ARTIFACTS", declaration, 1)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := collectOperations(doc); err == nil || !strings.Contains(err.Error(), "x-hikyo-artifacts") {
				t.Fatalf("collect operations error = %v, want named artifact declaration refusal", err)
			}
		})
	}
}
