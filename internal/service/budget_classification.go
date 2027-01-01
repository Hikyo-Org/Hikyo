package service

import "github.com/Hikyo-Org/hikyo/internal/authz"

// The §179 budget totality map: every authorization operation is classified as
// carrying a NAMED expensive-path category, the fail-closed DEFAULT (an
// expensive operation with no named category), or EXEMPT (not a §179 fan-out —
// its frequency is governed by the §10 authenticated-API budget, or a tighter
// mechanism named in the reason).
//
// This map is a LEDGER, not a dispatcher: the charge for a named or default
// operation happens at that operation's own service method (there is no
// once-per-operation post-authorization chokepoint — Authorize runs per-env and
// per-page). What the map buys is the build-time guarantee the ops-spec demands
// ("no path is unbudgeted by omission", §179): the conformance totality test
// fails the build unless EVERY registered operation appears here exactly once,
// so a new operation cannot be added without a deliberate budget decision. It is
// the same shape as the metrics-label grep and the keyword-allowlist diff — an
// omission is a red build, not a silent gap.

type budgetClass int

const (
	// budgetClassNamed: charged by a named §179 category at its service method
	// (export / publish / adapter sync / machine-fetch / schema-revision).
	budgetClassNamed budgetClass = iota
	// budgetClassDefaultExpensive: an expensive operation with no named category,
	// charged the §179 fail-closed default (budgetDefaultConc + budgetDefaultRate)
	// at its service method.
	budgetClassDefaultExpensive
	// budgetClassExempt: not a §179 expensive fan-out; the reason names what
	// governs its frequency instead.
	budgetClassExempt
)

type budgetClassification struct {
	class  budgetClass
	reason string
}

// operationBudgetClass classifies every authz operation. Exported for the
// operationBudgetClass is consulted at runtime by chargeDefaultAtEntry
// (budget.go) to confirm an operation is default-expensive before charging, and
// enumerated at build time by the conformance totality test via BudgetClassOf.
var operationBudgetClass = buildBudgetClassification()

// BudgetClassOf reports an operation's classification and whether it is known.
// For the conformance totality test only.
func BudgetClassOf(op authz.Operation) (reason string, known bool) {
	c, ok := operationBudgetClass[op]
	return c.reason, ok
}

// buildBudgetClassification assigns budget categories and reasons to operations.
// It panics if an operation is assigned more than once.
func buildBudgetClassification() map[authz.Operation]budgetClassification {
	m := map[authz.Operation]budgetClassification{}
	add := func(class budgetClass, reason string, ops ...authz.Operation) {
		for _, op := range ops {
			if _, dup := m[op]; dup {
				panic("service: operation classified twice in the budget totality map: " + string(op))
			}
			m[op] = budgetClassification{class, reason}
		}
	}

	// ---- NAMED §179 categories (charged at the owning service method) ----
	add(budgetClassNamed, "export §179: Audits.Export/InstanceExport (2/org·6/instance, 5/min·principal)",
		authz.OpAuditExportOrg, authz.OpAuditExportProject, authz.OpAuditExportEnv, authz.OpAuditInstanceExport)
	add(budgetClassNamed, "export §179: Revisions.Export (shares the export budget)",
		authz.OpValueExport, authz.OpValueExportReveal, authz.OpValueExportRevealHistory)
	add(budgetClassNamed, "publish §179: Revisions.PublishPlanned (4/org, 10/min·principal)",
		authz.OpValuePublish)
	add(budgetClassNamed, "adapter sync/trigger §179: SyncTarget + UpdateTarget enqueue (4/org, 10/min·principal)",
		authz.OpAdapterSync, authz.OpAdapterConfigure)
	add(budgetClassNamed, "machine-fetch §179: Delivery.FetchAs (300/min·org + 1000/min·instance)",
		authz.OpDeliveryFetch)
	add(budgetClassNamed, "delivery-target and file-target reports: separate bucket, 60/min·principal + 300/min·org, charged after authorization (k8s-condition-reporting ADR D8)",
		authz.OpDeliveryTargetReport, authz.OpDeliveryTargetTombstone, authz.OpFileTargetReport)
	add(budgetClassNamed, "transit §179 (transit ADR D9): Transit.use (600/min·principal + 6000/min·org), installation-wide under HA",
		authz.OpTransitUse)
	add(budgetClassNamed, "schema-revision §151: chargeOnce before BumpSchemaRevision (60/h·project)",
		authz.OpKeyCreate, authz.OpKeyRename, authz.OpKeyUpdateDeclaration, authz.OpKeyUpdateMetadata,
		authz.OpKeySetGroup, authz.OpKeyDelete, authz.OpKeyReclassify,
		authz.OpKeyGroupCreate, authz.OpKeyGroupRename, authz.OpKeyGroupDelete,
		authz.OpEnvParameterSet, authz.OpEnvCreate, authz.OpEnvRename, authz.OpEnvDelete, authz.OpDefinitionsApply)
	add(budgetClassNamed, "schema-revision §151: internal per-environment proofs share the owning schema mutation's single charge before BumpSchemaRevision (60/h·project)",
		authz.OpKeySchemaPublishEmpty, authz.OpKeySchemaPublishValues)

	// ---- DEFAULT-EXPENSIVE (charged budgetDefault at the owning service method) ----
	add(budgetClassDefaultExpensive, "crypto rewrap proportional to every stored/historical row",
		authz.OpReencryptProject, authz.OpReencryptInstance)
	add(budgetClassDefaultExpensive, "draft discard authorizes each of up to 100 ids on its own key (charged after the first)",
		authz.OpValueDiscard)
	add(budgetClassDefaultExpensive, "bulk value fan-out across environments/keys",
		authz.OpValueImport,
		authz.OpValueCopySource, authz.OpValueCopyDestination, authz.OpValueCopyDestinationConfig)
	add(budgetClassDefaultExpensive, "whole-project materialization / bulk offline flush",
		authz.OpDefinitionsExport, authz.OpDefinitionsCheck, authz.OpDeliveryReconcileOffline)
	add(budgetClassDefaultExpensive, "master-key rotation rewraps every project DEK (project-proportional)",
		authz.OpRotateMasterKey)
	add(budgetClassDefaultExpensive, "root-key rotation reads privileged sources and contends for the process-wide hierarchy lock; authorization and budget precede phase inspection",
		authz.OpRotateRootKey)
	add(budgetClassDefaultExpensive, "dynamic secret: in-request external PostgreSQL round-trip (provider connection test / synchronous lease mint)",
		authz.OpDynamicProviderConfigure, authz.OpDynamicProviderCredentialSet, authz.OpLeaseMint)
	add(budgetClassDefaultExpensive, "ssh certificates: in-request key generation (RSA-3072 is the costly case) and signing",
		authz.OpSSHCAConfigure, authz.OpSSHCARotate, authz.OpSSHCertIssue)
	add(budgetClassDefaultExpensive, "private PKI: in-request signing, and key generation for a generated-key issuance (#154)",
		authz.OpCertificateIssue, authz.OpCertificateRenew)

	// ---- EXEMPT ----
	add(budgetClassExempt, "remote pairing preparation: bounded secret generation, one Ed25519 key and one sealed continuation, no remote call or fan-out; §10 authenticated API admission",
		authz.OpRemotePairingPrepare)
	add(budgetClassExempt, "remote pairing invitation: one deadline-bounded configured-origin TLS probe and one finite invitation, analogous to remote.add's bounded peer verification; §10 authenticated API admission and live invitation cap",
		authz.OpRemotePairingCreate)
	add(budgetClassExempt, "remote pairing completion: one peer's bounded PAKE exchange and verified directory fetch, not a §179 fan-out; §10 authenticated API admission, with remote preauth admission and durable invitation attempt limits",
		authz.OpRemotePairingComplete)
	add(budgetClassExempt, "remote pairing invitation metadata: administrative listing or single-invitation revocation, no remote call or PAKE work; §10 authenticated API admission",
		authz.OpRemotePairingList, authz.OpRemotePairingRevoke)
	add(budgetClassExempt, "mail-test: shared instance lease, 5/hour/principal, 15-second send deadline", authz.OpMailTest)
	add(budgetClassExempt, "static mail predicate: authenticated API admission bounds reads", authz.OpMailGet)
	add(budgetClassExempt, "self-configuration: one unresolved durable apply, 10 intents/minute/instance and 30-second preparation deadline",
		authz.OpSelfConfigApply)
	add(budgetClassExempt, "self-configuration: shared instance mail-test lease, 5/hour/principal and 15-second delivery deadline",
		authz.OpSelfConfigTest)
	add(budgetClassExempt, "self-configuration: fixed nine-key catalogue and atomic one-time adoption; authenticated API admission bounds preview/status",
		authz.OpSelfConfigStatus, authz.OpSelfConfigPreview, authz.OpSelfConfigAdopt, authz.OpSelfConfigProvisionProject)
	add(budgetClassExempt, "SSE admission caps (§10, 4/32/128) own concurrency; per-event authz must not be budgeted",
		authz.OpAdvisoryWatch, authz.OpAdvisoryEvent)
	add(budgetClassExempt, "reveal ceremony (a live reauthentication window per environment, single-decision only at a 0 window) + §10 authenticated API bound it",
		authz.OpValueReveal)
	add(budgetClassExempt, "personal set/reveal: one own cell behind the reveal ceremony (a live possession-only reauthentication window per environment, single-decision only at a 0 window) + §10 authenticated API",
		authz.OpPersonalValueSet, authz.OpPersonalValueReveal)
	add(budgetClassExempt, "delivery-target list: one environment, at most 100 rows per reporting principal (§10 authenticated API)",
		authz.OpDeliveryTargetList)
	add(budgetClassExempt, "file-target configuration and inspection: project-scoped admin metadata, one row per workload service account (§10 authenticated API)",
		authz.OpFileTargetCreate, authz.OpFileTargetUpdate, authz.OpFileTargetDelete, authz.OpFileTargetInspect)
	add(budgetClassExempt, "who-can resolve: one project-sized read (the project's grant and rule rows, rules bounded by MaxRulesPerOrg) evaluated per listed principal in one transaction, like the project listings; no value or crypto work (§10 authenticated API)",
		authz.OpRuleResolve)
	add(budgetClassExempt, "paged audit read ≤1000/page (§2/§10)",
		authz.OpAuditQueryOrg, authz.OpAuditQueryProject, authz.OpAuditQueryEnv, authz.OpAuditInstanceQuery)
	add(budgetClassExempt, "outbox worker push; §12 outbox concurrency (1/target, 4/org) bounds it",
		authz.OpAdapterPush)
	add(budgetClassExempt, "O(1) key-hierarchy rotation (one DEK / the master / one token key); the row-proportional rework is the separately-budgeted reencrypt (OpReencrypt*). Master-key rotation, which rewraps every project DEK, is default-expensive above",
		authz.OpRotateDEK,
		authz.OpRotateTokenKey, authz.OpRotateScanningKey)

	// The large remainder: single-row or paged CRUD/reads and admin config
	// mutations whose frequency is governed by the §10 authenticated-API budget
	// (300/min per session, burst 600). None is a per-value or per-environment
	// fan-out, so none earns the tighter §179 default.
	add(budgetClassExempt, "§10 authenticated API 300/min per session; single-row/paged CRUD, not a §179 fan-out",
		// orgs / projects / environments / folders (structure CRUD)
		authz.OpOrgCreate, authz.OpOrgGet, authz.OpOrgList, authz.OpOrgRename, authz.OpOrgDelete,
		authz.OpOrgIdentitySet, authz.OpOrgIdentityImageSet, authz.OpOrgIdentityImageClear,
		authz.OpOrgRetentionRead, authz.OpOrgRetentionUpdate,
		authz.OpProjectCreate, authz.OpProjectGet, authz.OpProjectList, authz.OpProjectRename, authz.OpProjectDelete,
		authz.OpProjectIdentitySet, authz.OpProjectIdentityImageSet, authz.OpProjectIdentityImageClear, authz.OpProjectIdentityImageGet,
		authz.OpProjectRetentionRead, authz.OpProjectRetentionUpdate,
		authz.OpProjectMachineRevealGet, authz.OpProjectMachineRevealSet,
		authz.OpProjectCapacityRead, authz.OpProjectCapacitySet,
		authz.OpEnvRead, authz.OpEnvList, authz.OpEnvReorder, authz.OpEnvUpdateNote,
		authz.OpEnvSettingsRead, authz.OpEnvSettingsUpdate,
		authz.OpFolderCreate, authz.OpFolderGet, authz.OpFolderList, authz.OpFolderRename, authz.OpFolderDelete,
		// import presence/occurrence PREVIEW (Values.Occurrences); the bulk write
		// authorizes OpValueImport (default-expensive) which carries the charge
		authz.OpImportPresence,
		// key / key-group reads (the mutating ones are schema-revision above)
		authz.OpKeyGet, authz.OpKeyList, authz.OpKeyDeclassify, authz.OpKeySecretRuleChange,
		authz.OpKeyGroupGet, authz.OpKeyGroupList,
		// definitions (non-apply, non-export, non-check): single-plan writes and reads
		authz.OpDefinitionsPlanCreate, authz.OpDefinitionsPlanGet,
		authz.OpDefinitionsSettingsGet, authz.OpDefinitionsSettingsSet,
		// values (non-export, non-copy, non-import, non-publish): single-cell reads/writes
		authz.OpValueRead, authz.OpValueList, authz.OpValueSet, authz.OpValueClear,
		authz.OpValueStage, authz.OpValueInitialize, authz.OpValueValidate, authz.OpMCPReadRecordProject, authz.OpMCPReadRecordEnvironment, authz.OpValuePendingList, authz.OpRevealWindowRead, authz.OpRevealWindowReadReveal, authz.OpRevealWindowReadHistory,
		// personal values: the caller's own names, one own cell, or one key's holder metadata
		authz.OpPersonalValueList, authz.OpPersonalValueDelete, authz.OpPersonalValueMembers, authz.OpPersonalValueDeleteMember,
		// personal counts: one environment's per-key counts; offboarding report: one person's retained audit trail in one project
		authz.OpPersonalValueCounts, authz.OpPersonalOffboardingReport,
		// revisions / pins: paged reads and single-revision restores
		authz.OpRevisionList, authz.OpRevisionShow, authz.OpRevisionSignals,
		authz.OpRevisionRestore, authz.OpRevisionRestoreHistory, authz.OpRevisionRestoreCurrent,
		authz.OpPinSet, authz.OpPinSetHistory, authz.OpPinList, authz.OpPinRelease,
		// secret-change approvals (#151): policy admin, review-queue reads, and
		// voting are cheap single-row acts; merge/bypass ride OpValuePublish's
		// own §179 budget, so no approval op takes a separate expensive slot.
		authz.OpApprovalPolicyWrite, authz.OpApprovalPolicyRead, authz.OpApprovalRequestRead,
		authz.OpApprovalVote, authz.OpApprovalBypass,
		// temporary access (#152): policy admin, request, vote, cancel, revoke and
		// emergency access are bounded single-request acts (a grant writes at
		// most one row per requestable capability).
		authz.OpAccessPolicyWrite, authz.OpAccessPolicyRead, authz.OpAccessRequestCreate,
		authz.OpAccessRequestRead, authz.OpAccessVote, authz.OpAccessCancel,
		authz.OpAccessRevoke, authz.OpAccessBypass,
		// grants
		authz.OpGrantCreateEnv, authz.OpGrantCreateProject, authz.OpGrantCreateOrg, authz.OpGrantCreateInstance,
		authz.OpGrantListProject, authz.OpGrantListOrg, authz.OpGrantListInstance,
		authz.OpGrantRevokeEnv, authz.OpGrantRevokeProject, authz.OpGrantRevokeOrg, authz.OpGrantRevokeInstance,
		// member access rules: one rule row per create or revoke, bounded by
		// MaxRuleItems and MaxRulesPerOrg; the listings are project- or org-sized reads
		authz.OpRuleCreate, authz.OpRuleRevoke, authz.OpRuleListOrg, authz.OpRuleListProject,
		// machine identities / credentials / bindings / service accounts
		authz.OpServiceAccountCreate, authz.OpServiceAccountList, authz.OpServiceAccountDelete,
		authz.OpCredentialMint, authz.OpCredentialList, authz.OpCredentialRevoke,
		authz.OpServiceAccountNetworksSet,
		authz.OpCredentialReset, authz.OpCredentialResetInstance,
		// incident ledger (#1039): one incident row and a bounded page of items
		// per call; the lease listings are bounded pages
		authz.OpIncidentOrg, authz.OpIncidentInstance, authz.OpIncidentLeasesProject, authz.OpIncidentLeasesInstance, authz.OpIncidentAdapterWork,
		authz.OpIncidentRotationsOrg, authz.OpIncidentRotationsInstance, authz.OpIncidentRotationHalt,
		authz.OpCredentialPolicyRead, authz.OpCredentialPolicyUpdate,
		authz.OpBindingCreate,
		// Bounded developer delegation: authenticated API budget governs lifecycle
		// metadata and fixed-cap minting, matching existing credential governance.
		authz.OpDeveloperCredentialMint, authz.OpDeveloperCredentialListProject, authz.OpDeveloperCredentialRevokeProject,
		authz.OpDeveloperCredentialPolicyRead, authz.OpDeveloperCredentialPolicyUpdate,
		// federation issuers
		authz.OpFederationIssuerCreate, authz.OpFederationIssuerList,
		authz.OpFederationIssuerUpdate, authz.OpFederationIssuerDelete,
		// providers (OIDC)
		authz.OpProviderGet, authz.OpProviderList, authz.OpProviderPut, authz.OpProviderDelete,
		authz.OpOAuth2ProviderGet, authz.OpOAuth2ProviderList, authz.OpOAuth2ProviderPut, authz.OpOAuth2ProviderDelete,
		// SAML providers + SP keys
		authz.OpSAMLProviderGet, authz.OpSAMLProviderList, authz.OpSAMLProviderPut,
		authz.OpSAMLProviderPatch, authz.OpSAMLProviderDelete, authz.OpSAMLProviderRefreshMetadata,
		authz.OpSAMLSPKeyList, authz.OpSAMLSPKeyRotate, authz.OpSAMLSPKeyRetire, authz.OpSAMLSPKeyCompromiseRetire,
		// private PKI issuers and profiles (#154): instance-config, human
		// session, the SAML SP key custody shape
		authz.OpPKIIssuerInspect, authz.OpPKIIssuerCreate, authz.OpPKIIssuerInstall, authz.OpPKIIssuerRotate,
		authz.OpPKIIssuerRetire, authz.OpPKIIssuerRevoke, authz.OpPKIIssuerReleaseHold, authz.OpPKIIssuerPublishCRL,
		authz.OpPKIProfileInspect, authz.OpPKIProfileCreate, authz.OpPKIProfileUpdate, authz.OpPKIProfileDelete,
		authz.OpPKIProfileBind, authz.OpPKIProfileUnbind,
		// SCIM (provisioning bindings, credentials, mappings, and the provisioning verbs)
		authz.OpSCIMBindingCreate, authz.OpSCIMBindingGet, authz.OpSCIMBindingList, authz.OpSCIMBindingDelete,
		authz.OpSCIMCredentialMint, authz.OpSCIMCredentialGet, authz.OpSCIMCredentialList, authz.OpSCIMCredentialRevoke,
		authz.OpSCIMMappingCreate, authz.OpSCIMMappingList, authz.OpSCIMMappingUpdate, authz.OpSCIMMappingDelete,
		authz.OpSCIMUserCreate, authz.OpSCIMUserGet, authz.OpSCIMUserList, authz.OpSCIMUserPatch,
		authz.OpSCIMUserReplace, authz.OpSCIMUserDelete, authz.OpSCIMUserEndAccess,
		authz.OpSCIMGroupCreate, authz.OpSCIMGroupGet, authz.OpSCIMGroupList, authz.OpSCIMGroupPatch,
		authz.OpSCIMGroupReplace, authz.OpSCIMGroupDelete,
		authz.OpSCIMDirectoryUsers, authz.OpSCIMDirectoryGroups, authz.OpSCIMDiscovery, authz.OpSCIMUnsupported,
		// remotes (multi-instance directory) + workspace origins
		authz.OpRemoteAdd, authz.OpRemoteList, authz.OpRemoteShow, authz.OpRemoteRename, authz.OpRemoteRemove,
		authz.OpRemoteDirectoryServe,
		authz.OpRemoteCredentialCreate, authz.OpRemoteCredentialList,
		authz.OpRemoteCredentialShow, authz.OpRemoteCredentialRevoke,
		authz.OpWorkspaceOriginAdd, authz.OpWorkspaceOriginList, authz.OpWorkspaceOriginRemove,
		// adapters: config / inspect / test / plan / adopt / delete / credential (non-sync)
		authz.OpAdapterAdopt, authz.OpAdapterDelete, authz.OpAdapterInspect, authz.OpAdapterPlan,
		authz.OpAdapterTest, authz.OpAdapterCredentialSet, authz.OpAdapterCredentialRevoke,
		// templates
		authz.OpTemplateApplyEnv, authz.OpTemplateApplyProject, authz.OpTemplateApplyOrg, authz.OpTemplateApplyInstance,
		// member invitation (#568): one account row, one template expansion, one
		// authority mint; frequency governed by the §10 authenticated-API budget
		// exactly as the template and credential-reset operations beside it.
		authz.OpMemberInviteOrg, authz.OpMemberInviteInstance,
		// member removal (#1832): bounded by what one person holds in one org.
		authz.OpMemberRemoveOrg, authz.OpMemberCancelAccessRequest,
		// email invitation of an existing account (#1207): one pending row per
		// call. The send is additionally bounded by its own 30/hour per-org
		// budget and the 200-pending cap, charged at the service method.
		authz.OpEmailInvitationSend, authz.OpEmailInvitationList,
		authz.OpEmailInvitationRevoke, authz.OpEmailInvitationAccept,
		// registration policy (#606): one policy row and its child rows per
		// scope. The sign-up legs the policy opens are charged to the named
		// `signup` category at their own charge points (#607, #608), never here.
		authz.OpRegistrationPolicyGetOrg, authz.OpRegistrationPolicyPutOrg, authz.OpRegistrationPolicyDeleteOrg,
		authz.OpRegistrationPolicyGetInstance, authz.OpRegistrationPolicyPutInstance, authz.OpRegistrationPolicyDeleteInstance,
		// instance operational reads
		authz.OpRetentionHealthRead, authz.OpUpdateStatusRead, authz.OpUpdateRequest, authz.OpUpdateJobRead,
		// dynamic secrets: reads, revoke/delete, and the enqueue-only lease
		// transitions (the worker does the external call under its own fenced
		// concurrency cap; the request itself only writes a row)
		authz.OpDynamicProviderInspect, authz.OpDynamicProviderCredentialRevoke, authz.OpDynamicProviderDelete,
		authz.OpLeaseInspect, authz.OpLeaseRenew, authz.OpLeaseRevoke, authz.OpLeaseSettle,
		// scheduled credential rotation configuration (#148): single-row
		// lifecycle writes and reads with no external call or fan-out
		authz.OpRotationCreate, authz.OpRotationInspect, authz.OpRotationPause,
		authz.OpRotationResume, authz.OpRotationDelete, authz.OpRotationRunNow, authz.OpRotationReleaseHold, authz.OpRotationRuns,
		// the executor's own publish transaction (#148, S2): never a request
		// path, charged under the publish categories by PublishPlanned itself
		authz.OpRotationRun,
		// ssh certificates (#155): bounded reads of one environment's CAs,
		// profiles and certificates (the KRL read is capped at its serial
		// bound), and single-row lifecycle writes with no external call
		authz.OpSSHCAInspect, authz.OpSSHCARetireKey, authz.OpSSHCADelete,
		authz.OpSSHProfileConfigure, authz.OpSSHProfileInspect, authz.OpSSHProfileDelete,
		authz.OpSSHCertInspect, authz.OpSSHCertRevoke,
		// transit key management (#156): one key row and its version, state
		// or caller rows per call; the data plane is the named `transit`
		// category above
		authz.OpTransitKeyCreate, authz.OpTransitKeyInspect, authz.OpTransitKeyConfigure,
		authz.OpTransitKeyRotate, authz.OpTransitKeyLifecycle, authz.OpTransitKeyTrim,
		// private PKI (#154): certificate reads and revocation write one row
		// and sign nothing; the CRL is re-signed by the worker, not the request
		authz.OpCertificateInspect, authz.OpCertificateRevoke,
	)

	return m
}
