package authz

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// Operation names one entry in the operation registry — the single table
// mapping each operation to its authorization formula (permission-model ADR: per
// operation formulas, never "the capability for this endpoint"). authorize()
// evaluates the named formula and the proof records which operation it was
// minted for; the store boundary rejects a proof minted for a different
// operation.
type Operation string

// The registered operations. Service code names operations through these
// constants; the registry below is keyed by them.
const (
	OpRemotePairingPrepare       Operation = "remote-pairing.prepare"
	OpRemotePairingCreate        Operation = "remote-pairing.create"
	OpRemotePairingList          Operation = "remote-pairing.list"
	OpRemotePairingRevoke        Operation = "remote-pairing.revoke"
	OpRemotePairingComplete      Operation = "remote-pairing.complete"
	OpMailGet                    Operation = "mail.get"
	OpMailTest                   Operation = "mail.test"
	OpSelfConfigPreview          Operation = "self-config.preview"
	OpSelfConfigStatus           Operation = "self-config.status"
	OpSelfConfigAdopt            Operation = "self-config.adopt"
	OpSelfConfigApply            Operation = "self-config.apply"
	OpSelfConfigTest             Operation = "self-config.test"
	OpSelfConfigProvisionProject Operation = "self-config.provision-project"
	// The hierarchy surface (#48): Organization, Project, Environment, Folder.
	//
	// Org creation and enumeration are instance-scoped — a create has no
	// parent tenant and a list spans all of them — while every BY-ID org
	// operation is tenant-class at org depth, so an org the caller may not
	// reach answers exactly like one that is not there (mvp-boundary C1).
	OpOrgCreate Operation = "org.create"
	OpOrgGet    Operation = "org.get"
	OpOrgList   Operation = "org.list"
	OpOrgRename Operation = "org.rename"
	// The chrome identity (hue, mark, uploaded image) of an org and a project.
	// The org image READ is deliberately not an operation: it follows the
	// listMyOrgs visibility (see Orgs.IdentityImage).
	OpOrgIdentitySet        Operation = "org.identity-set"
	OpOrgIdentityImageSet   Operation = "org.identity-image-set"
	OpOrgIdentityImageClear Operation = "org.identity-image-clear"
	OpOrgDelete             Operation = "org.delete"

	OpProjectCreate             Operation = "project.create"
	OpProjectGet                Operation = "project.get"
	OpProjectList               Operation = "project.list"
	OpProjectRename             Operation = "project.rename"
	OpProjectIdentitySet        Operation = "project.identity-set"
	OpProjectIdentityImageSet   Operation = "project.identity-image-set"
	OpProjectIdentityImageClear Operation = "project.identity-image-clear"
	OpProjectIdentityImageGet   Operation = "project.identity-image-get"
	OpProjectDelete             Operation = "project.delete"

	OpEnvCreate       Operation = "environment.create"
	OpEnvRead         Operation = "environment.read"
	OpEnvList         Operation = "environment.list"
	OpEnvParameterSet Operation = "environment.parameter-set"
	OpEnvRename       Operation = "environment.rename"
	OpEnvReorder      Operation = "environment.reorder"
	OpEnvDelete       Operation = "environment.delete"
	OpEnvUpdateNote   Operation = "environment.update-note"

	// The key catalogue (#49, schema-model ADR). Every operation addresses
	// PROJECT depth: a key is declared once per project and the scope lattice
	// has no key level (permission-model ADR: no key-scoped grants in v1).
	//
	// The atom is `definitions-edit`, which the permission-model ADR fixes as the
	// definitions bundle — "keys, rules, folder paths, and environment
	// topology" — and which explicitly RETIRES the schema-model ADR's earlier
	// `schema-edit` name for the same grant.
	OpKeyCreate              Operation = "key.create"
	OpKeyGet                 Operation = "key.get"
	OpKeyList                Operation = "key.list"
	OpKeyRename              Operation = "key.rename"
	OpKeyUpdateDeclaration   Operation = "key.update-declaration"
	OpKeyUpdateMetadata      Operation = "key.update-metadata"
	OpKeySetGroup            Operation = "key.set-group"
	OpKeyDelete              Operation = "key.delete"
	OpKeyReclassify          Operation = "key.reclassify"
	OpKeySchemaPublishEmpty  Operation = "key.schema-publish-empty"
	OpKeySchemaPublishValues Operation = "key.schema-publish-values"

	// The two reveal gates. They are OPERATIONS rather than an inline
	// capability check because the chokepoint is the only place authorization
	// is evaluated: a second authorize() call against a registered formula
	// gets the denial writer, the assurance leg, the formula pin and the
	// probe contract for free, where a hand-rolled grant lookup would get none
	// of them and would be a parallel authorization path.
	//
	// Both are evaluated BEFORE any evaluation of the changed rule against a
	// value, per the schema-model ADR's load-bearing security rule: the operation is
	// rejected without evaluating, because timing and abort/success are
	// themselves the channel.
	OpKeySecretRuleChange Operation = "key.secret-rule-change"
	OpKeyDeclassify       Operation = "key.declassify"

	// Definitions Git flow (#70, source-of-truth ADR). export and check are pure
	// reads (`read@project`, audited-none); plan and apply carry
	// `definitions-edit@project`, with apply additionally fanning out
	// `publish@environment` immediately before commit. Settings read is
	// `read@project`; settings write rides `project-settings@project`,
	// deliberately off the definitions-edit path so a blocked editor cannot
	// disable its own git-mode guard (permission-model ADR §84).
	OpDefinitionsExport      Operation = "definitions.export"
	OpDefinitionsCheck       Operation = "definitions.check"
	OpDefinitionsPlanCreate  Operation = "definitions.plan"
	OpDefinitionsPlanGet     Operation = "definitions.plan.get"
	OpDefinitionsApply       Operation = "definitions.apply"
	OpDefinitionsSettingsGet Operation = "definitions.settings.get"
	OpDefinitionsSettingsSet Operation = "definitions.settings.set"
	// Project capacity is governed by project-settings authority.
	OpProjectCapacityRead Operation = "project.capacity.read"
	OpProjectCapacitySet  Operation = "project.capacity.set"
	// The per-project machine-reveal opt-in (source-of-truth ADR).
	OpProjectMachineRevealGet Operation = "project.machine-reveal.get"
	OpProjectMachineRevealSet Operation = "project.machine-reveal.set"

	// The flat value model (#50, flat-model ADR + permission-model ADR's
	// locked formula table). Every operation addresses ENVIRONMENT depth: a
	// value attaches to a (key, environment) and there are no other layers,
	// so there is no shallower thing to address.
	//
	// The formulas, and why each is what it is:
	//
	//   - read      → `read(E)`. The permission-model ADR's `read` carries "the
	//                 project key catalogue … validation status, diffs
	//                 (write-presence only for `secret` keys); **`config`
	//                 values**". Presence is write-presence; `config`
	//                 plaintext rides `read` because classification IS the
	//                 sensitivity boundary.
	//   - reveal    → `read(E) ∧ reveal(E)`, the locked disclosure row for
	//                 current `secret` material, with one audit event per
	//                 disclosed key.
	//   - write     → `edit(E) ∧ publish(E)`. `edit` alone is the ADR's
	//                 working-state atom and "creates no revision"; this slice
	//                 has no working state, so a write here IS delivered
	//                 material the moment it commits. Requiring `publish` as
	//                 well is the fail-closed reading of the same table that
	//                 puts `publish(destination)` on every operation that
	//                 makes an environment start delivering something. When
	//                 #51 lands drafts, the draft write is `edit` alone and
	//                 this pair moves to the publish step.
	//   - copy      → the locked row, split across the two scopes it names,
	//                 because a formula is evaluated against ONE addressed
	//                 scope and this one spans two: `reveal(source E)` on the
	//                 source and `reveal(destination E) ∧ publish(destination
	//                 E)` on each destination. Clone-at-creation and
	//                 bulk-apply are the same pair — the ADR's three
	//                 ergonomic operations differ in what they copy, never in
	//                 what authorizes it.
	//
	// `reveal-history(source E)` — the historical-material half of the locked
	// row — has no operation here because this slice stores no historical
	// material: revisions are #51's. It joins when its material does.
	OpValueRead   Operation = "value.read"
	OpValueList   Operation = "value.list"
	OpValueReveal Operation = "value.reveal"
	// The reveal guard's own read (#58). It answers "will disclosing here
	// prompt me, and with which factor" — the window state, the protected
	// flag, and whether TOTP may open a window at all. Its formula is `read`
	// ALONE and deliberately not `reveal`: the browser has to render the
	// ceremony modal's shape before it holds any disclosure, and the answer is
	// project settings plus the caller's own session state, never material.
	OpRevealWindowRead Operation = "reveal.window_read"
	// The same read for a holder of reveal or reveal-history without read (#1540).
	OpRevealWindowReadReveal  Operation = "reveal.window_read_reveal"
	OpRevealWindowReadHistory Operation = "reveal.window_read_history"
	OpValueSet                Operation = "value.set"
	OpValueClear              Operation = "value.clear"
	// The copy pair. Both are reached by copy-to, bulk-apply AND
	// clone-at-creation: one authorization story for every server-side
	// duplication of stored material, which is exactly what the flat model's
	// closed trigger list asks for.
	OpValueCopySource      Operation = "value.copy-source"
	OpValueCopyDestination Operation = "value.copy-destination"
	// The destination leg for `config` material, which is NOT reveal-gated on
	// either side. One surface, two registry rows, because one formula cannot
	// express two authorization stories — the same shape credential-reset's
	// org/instance pair takes.
	//
	// This is not a softening of the locked row; it is the only reading under
	// which the locked row's own consequences are reachable. Grants inherit
	// DOWNWARD only, so `reveal` on an environment that does not exist yet can
	// come only from a project-or-wider grant — which necessarily covers every
	// source environment in that project. Requiring destination `reveal` for
	// `config` material would therefore make source-`reveal` always hold at a
	// clone, and the flat-model ADR's "creation proceeds and the uncopied
	// secrets land absent, enumerated by name" — and mvp-boundary C2's "a clone
	// that would leave a `mode: all` required secret absent aborts naming the
	// keys" — would be unreachable text. The gate is classification-scoped in
	// its own wording ("begin delivering a **`secret`** value occurrence the
	// publisher did not supply"), and the permission-model ADR puts `config` values
	// under `read`.
	OpValueCopyDestinationConfig Operation = "value.copy-destination-config"

	// The import path (#68, import-paths ADR). Two operations, one per phase.
	//
	// `import.presence` is phase 1's ONLY server-side contact: it reads the
	// project's declared keys and, per key, the two-state presence in ONE
	// environment plus the server-minted occurrence token naming the exact
	// resolved state. The ADR's formula, exactly: structure reads carry the
	// project-scoped `read` the member already holds, and PRESENCE READS
	// REQUIRE `read(E)` for every environment whose presence is consulted —
	// which for an environment-depth operation is this environment. The
	// operation therefore carries both atoms: read@project for structure and
	// read@environment for presence. It never
	// requires `reveal`, never compares values and never writes; it is
	// audited-none like every other proof-scoped pure read.
	//
	// `value.import` is phase 2's batch write: one transaction, one
	// environment, the manifest precondition, and then ordinary value writes.
	// Its formula is `value.set`'s, unchanged — the writes it lands ARE
	// ordinary value writes, and an import that could write where `values set`
	// cannot would be a second write path with a weaker gate.
	OpImportPresence Operation = "import.presence"
	OpValueImport    Operation = "value.import"

	// Drafts, publishing and revisions (#51, revision-model ADR).
	OpValueStage       Operation = "value.stage"
	OpValueDiscard     Operation = "value.discard"
	OpValuePendingList Operation = "value.pending-list"
	// `value.validate` evaluates a proposed change without staging it
	// (mcp-write ADR § 1). It carries `edit@env`, the authority to make the
	// change it validates, and it is audited: an authority-bearing action,
	// not a pure read whose result the trail would duplicate.
	OpValueValidate Operation = "value.validate"

	// The audit row of a successful MCP read (#1825). The reads themselves stay
	// pure; these two hold only the right to record one at their scope.
	OpMCPReadRecordProject     Operation = "mcp.read-record-project"
	OpMCPReadRecordEnvironment Operation = "mcp.read-record-environment"

	OpValuePublish    Operation = "value.publish"
	OpValueInitialize Operation = "value.initialize"
	// The one bulk-disclosure verb and its two material halves. `values export`
	// carries `read ∧ reveal` for CURRENT material and `read ∧ reveal-history`
	// for historical material; a mixed export evaluates each formula over
	// exactly the material it governs, which one formula cannot express.
	OpValueExport              Operation = "value.export"
	OpValueExportReveal        Operation = "value.export-reveal"
	OpValueExportRevealHistory Operation = "value.export-reveal-history"

	OpRevisionList           Operation = "revision.list"
	OpRevisionShow           Operation = "revision.show"
	OpRevisionSignals        Operation = "revision.signals"
	OpRevisionRestore        Operation = "revision.restore"
	OpRevisionRestoreHistory Operation = "revision.restore-reveal-history"
	OpRevisionRestoreCurrent Operation = "revision.restore-reveal-current"

	OpPinSet        Operation = "pin.set"
	OpPinSetHistory Operation = "pin.set-reveal-history"
	OpPinList       Operation = "pin.list"
	OpPinRelease    Operation = "pin.release"

	// Secret-change approvals (#151). Policy administration is project-scoped
	// (project-settings). Reading and voting are environment-scoped (publish@env:
	// only a principal who could publish here may see or vote on the review
	// queue). OpApprovalVote and OpApprovalBypass are the operations the two new
	// reauthentication purposes bind to; the merge/bypass DECISION rides the
	// ordinary OpValuePublish chokepoint with an added live conjunct, never a
	// second publish path.
	OpApprovalPolicyWrite Operation = "approval.policy-write"
	OpApprovalPolicyRead  Operation = "approval.policy-read"
	OpApprovalRequestRead Operation = "approval.request-read"
	OpApprovalVote        Operation = "approval.vote"
	OpApprovalBypass      Operation = "approval.bypass"

	// Approval-mediated temporary access (#152). Policy administration is
	// member management (manage-members@project). Everything request-side is
	// environment-scoped under read@env: a requester can only ask to be lifted
	// inside an environment they can already see, so a request is never a
	// discovery oracle. The approver's and revoker's authority beyond read is a
	// post-grant check in the service (eligibility, grantability), refused with
	// a reachable 403.
	OpAccessPolicyWrite   Operation = "access.policy-write"
	OpAccessPolicyRead    Operation = "access.policy-read"
	OpAccessRequestCreate Operation = "access.request-create"
	OpAccessRequestRead   Operation = "access.request-read"
	OpAccessVote          Operation = "access.vote"
	OpAccessCancel        Operation = "access.cancel"
	OpAccessRevoke        Operation = "access.revoke"
	OpAccessBypass        Operation = "access.bypass"

	// The advisory channel's two checks: one at connect, over the project, and
	// one PER EVENT over the environment the event names.
	OpAdvisoryWatch Operation = "advisory.watch"
	OpAdvisoryEvent Operation = "advisory.event"

	// `rotate-token-key` rides `rotate-dek`: the permission-model ADR's capability
	// set is CLOSED and names four rotation atoms for five rotation verbs, and
	// the root token key is a tier-3 key alongside the DEKs -- same master,
	// same one-active-per-scope index, same retirement path.
	OpRotateTokenKey Operation = "crypto.rotate-token-key"

	// `rotate-scanning-key` is the rotation inventory's sixth member
	// (secret-scanning ADR section 4): outright replacement of the tier-3
	// scanning-fingerprint key with no version keyring and no reencrypt walk,
	// dropping every dismissal row in the same transaction. It rides the same
	// `rotate-dek` authority as the other tier-3 rotations for the same reason
	// `rotate-token-key` does.
	OpRotateScanningKey Operation = "crypto.rotate-scanning-key"
	// rotate-dek appends a DEK version for one project or the instance scope
	// (#75, encryption-model ADR § Rotation), its own instance-level capability.
	OpRotateDEK Operation = "crypto.rotate-dek"
	// rotate-master-key generates a new master and re-wraps every tier-3 key
	// under it, retiring the old master after a fenced zero-reference check.
	OpRotateMasterKey Operation = "crypto.rotate-master-key"
	// rotate-root-key replaces the operator-held root through the crash-safe
	// dual-wrapped protocol (--prepare / --verify / --finalize), one capability
	// across all three phases.
	OpRotateRootKey Operation = "crypto.rotate-root-key"
	// reencrypt walks a scope's ciphertext onto the active DEK version and
	// retires the old (#75 + #187). Split by scope class: the project walk is
	// tenant-class (it reads/writes a project's tenant-owned value rows), the
	// instance walk is instance-class. Both ride the instance-level reencrypt
	// capability — an operator authority over every scope.
	OpReencryptProject  Operation = "crypto.reencrypt-project"
	OpReencryptInstance Operation = "crypto.reencrypt-instance"

	OpKeyGroupCreate Operation = "key-group.create"
	OpKeyGroupGet    Operation = "key-group.get"
	OpKeyGroupList   Operation = "key-group.list"
	OpKeyGroupRename Operation = "key-group.rename"
	OpKeyGroupDelete Operation = "key-group.delete"

	OpFolderCreate Operation = "folder.create"
	OpFolderGet    Operation = "folder.get"
	OpFolderList   Operation = "folder.list"
	OpFolderRename Operation = "folder.rename"
	OpFolderDelete Operation = "folder.delete"

	// OIDC provider administration (#54, human-auth ADR - Login methods).
	// Instance-config operations, MFA-mandatory like every instance capability.
	OpOAuth2ProviderPut    Operation = "oauth2-provider.put"
	OpOAuth2ProviderGet    Operation = "oauth2-provider.get"
	OpOAuth2ProviderList   Operation = "oauth2-provider.list"
	OpOAuth2ProviderDelete Operation = "oauth2-provider.delete"
	OpProviderPut          Operation = "oidc-provider.put"
	OpProviderGet          Operation = "oidc-provider.get"
	OpProviderList         Operation = "oidc-provider.list"
	OpProviderDelete       Operation = "oidc-provider.delete"

	// SAML provider administration (#72, saml-sp ADR). These join the same
	// instance-config capability surface as OIDC. Metadata refresh is an action
	// on the provider resource, not a new authority or noun family.
	OpSAMLProviderPut             Operation = "saml-provider.put"
	OpSAMLProviderPatch           Operation = "saml-provider.patch"
	OpSAMLProviderGet             Operation = "saml-provider.get"
	OpSAMLProviderList            Operation = "saml-provider.list"
	OpSAMLProviderDelete          Operation = "saml-provider.delete"
	OpSAMLProviderRefreshMetadata Operation = "saml-provider.refresh-metadata"
	OpSAMLSPKeyList               Operation = "saml-sp-key.list"
	OpSAMLSPKeyRotate             Operation = "saml-sp-key.rotate"
	OpSAMLSPKeyRetire             Operation = "saml-sp-key.retire"
	OpSAMLSPKeyCompromiseRetire   Operation = "saml-sp-key.compromise-retire"

	// Administrator-issued credential reset (#54, human-auth ADR - Recovery).
	// The capability is credential-reset, valid at org and instance scope only.
	// One route dispatches between these two by the target's grant
	// classification: an org-bounded target (grants within one org, no instance
	// capability) is reached through the org-scoped operation — an org-scope OR
	// instance-scope credential-reset grant covers it by downward inheritance; a
	// multi-org (no instance capability) target has no single org to address and
	// is reached only at instance scope. Instance-capability targets have no
	// network path at all (break-glass only). Both are MFA-mandatory (the atom
	// is in MFAMandatory) and audit through the resolution surface.
	OpCredentialReset         Operation = "credential-reset.org"
	OpCredentialResetInstance Operation = "credential-reset.instance"

	// The incident ledger (#1039, O5): opening, reading and working an incident
	// needs the credential-reset capability at the incident's scope, with no new
	// capability atom. An account, project or adapter incident resolves to its
	// org and uses the org operation; the instance operation covers a target
	// that spans orgs. The two lease listings are the enumeration's bounded
	// reads of non-terminal dynamic leases and run under the same formula.
	OpIncidentOrg            Operation = "incident.org"
	OpIncidentInstance       Operation = "incident.instance"
	OpIncidentLeasesProject  Operation = "incident.leases-project"
	OpIncidentLeasesInstance Operation = "incident.leases-instance"
	// OpIncidentAdapterWork is the enumeration's bounded read of one project's
	// non-terminal route moves and pending scrub jobs.
	OpIncidentAdapterWork Operation = "incident.adapter-work"
	// The rotation listings and the halt (#1471): an account incident lists the
	// scheduled rotations whose recorded authority principal is the contained
	// account, and halts each one under the incident's credential-reset.
	OpIncidentRotationsOrg      Operation = "incident.rotations-org"
	OpIncidentRotationsInstance Operation = "incident.rotations-instance"
	OpIncidentRotationHalt      Operation = "incident.rotation-halt"

	// Audit trail reads (#45, audit-model ADR). One operation per addressed
	// depth — the registry pins one depth per tenant operation, so the three
	// depths are three rows sharing one service implementation; the formula
	// atom is audit-read at the addressed depth (grants inherit downward, so
	// an org-level audit-read covers all three). The instance trail is read
	// under an instance-scope audit-read grant — grant-evaluated like every
	// instance operation, never route-implied.
	OpAuditQueryOrg       Operation = "audit.query-org"
	OpAuditQueryProject   Operation = "audit.query-project"
	OpAuditQueryEnv       Operation = "audit.query-env"
	OpAuditExportOrg      Operation = "audit.export-org"
	OpAuditExportProject  Operation = "audit.export-project"
	OpAuditExportEnv      Operation = "audit.export-env"
	OpAuditInstanceQuery  Operation = "audit.instance-query"
	OpAuditInstanceExport Operation = "audit.instance-export"

	// The grant surface (#55, permission-model ADR). One operation per
	// ADDRESSED depth, as with audit reads and credential-reset: the registry
	// pins one depth per tenant operation, so the four depths are four rows
	// sharing one service implementation.
	//
	// The formula atom sits at the depth `manage-members` is grantable at,
	// which is NOT always the addressed depth. Granting `read` on one
	// environment is authorized by `manage-members(project)` — the atom's
	// level truncates the resolved chain, so an env-addressed grant asks the
	// project question. That is the ADR's own rule ("manage-members at org /
	// project: create, modify and revoke grants at or below that scope")
	// expressed in the formula rather than in service code.
	OpGrantCreateOrg      Operation = "grant.create-org"
	OpGrantCreateProject  Operation = "grant.create-project"
	OpGrantCreateEnv      Operation = "grant.create-env"
	OpGrantCreateInstance Operation = "grant.create-instance"
	// Member invitation (#568): account creation under manage-members, the
	// human-auth ADR's named path. Two operations because the formula differs
	// per depth exactly as grant.create does; each route names one.
	OpMemberInviteOrg      Operation = "member.invite-org"
	OpMemberInviteInstance Operation = "member.invite-instance"
	// Removing a member from an org in one transaction (#1832). Project and
	// environment grants, rules and temporary access are released under their own
	// revoke operations, so removal needs no less authority than doing each by
	// hand. The second operation closes the leaver's open access requests, which
	// hold no authority yet: member management at the project is enough, or a
	// request filed where the remover cannot read would block the removal.
	OpMemberRemoveOrg           Operation = "member.remove-org"
	OpMemberCancelAccessRequest Operation = "member.cancel-access-request"
	// Email invitation of an existing account (#1207). Send, list and revoke
	// are manage-members at the org; accept re-authorizes the INVITER at the
	// org with the same formula the template operation carries, so the
	// template writer's events and the acceptance record share one proof.
	OpEmailInvitationSend   Operation = "email-invitation.send"
	OpEmailInvitationList   Operation = "email-invitation.list"
	OpEmailInvitationRevoke Operation = "email-invitation.revoke"
	OpEmailInvitationAccept Operation = "email-invitation.accept"
	// Registration policy (#606, #579): one policy per scope, administered by
	// the scope's manage-members holder. One operation per depth and verb,
	// the member.invite shape; the mutations are reauth-gated in the service.

	OpRegistrationPolicyGetOrg         Operation = "registration-policy.get-org"
	OpRegistrationPolicyPutOrg         Operation = "registration-policy.put-org"
	OpRegistrationPolicyDeleteOrg      Operation = "registration-policy.delete-org"
	OpRegistrationPolicyGetInstance    Operation = "registration-policy.get-instance"
	OpRegistrationPolicyPutInstance    Operation = "registration-policy.put-instance"
	OpRegistrationPolicyDeleteInstance Operation = "registration-policy.delete-instance"

	OpGrantRevokeOrg     Operation = "grant.revoke-org"
	OpGrantRevokeProject Operation = "grant.revoke-project"
	// Member access rules (member-access-rules ADR). A rule may span several
	// projects of one org; the service authorizes each project it names, so
	// these address PROJECT depth. The atom is legacy `manage-members`: rules
	// themselves never satisfy it (it is inert on rules until delegation
	// containment exists), so only a grant-holding member manager edits rules.
	OpRuleCreate Operation = "rule.create"
	OpRuleRevoke Operation = "rule.revoke"
	// The rule listing mirrors the grant listing: one operation per addressed
	// depth, legacy `manage-members` at that depth.
	OpRuleListOrg         Operation = "rule.list-org"
	OpRuleListProject     Operation = "rule.list-project"
	OpRuleResolve         Operation = "rule.resolve"
	OpGrantRevokeEnv      Operation = "grant.revoke-env"
	OpGrantRevokeInstance Operation = "grant.revoke-instance"

	// Listing the membership surface is `manage-members` too, not `read`:
	// who holds which capability is administrative information, and the ADR
	// puts every grant read and write under the same atom ("create, modify
	// and revoke grants at or below that scope" is the administration of the
	// list the surface shows).
	OpGrantListOrg      Operation = "grant.list-org"
	OpGrantListProject  Operation = "grant.list-project"
	OpGrantListInstance Operation = "grant.list-instance"

	// Template application is grant creation with a name attached: the
	// expansion happens AT GRANT TIME and produces ordinary grants, so it
	// carries the same formula as a create at the same depth.
	OpTemplateApplyOrg      Operation = "grant.template-org"
	OpTemplateApplyProject  Operation = "grant.template-project"
	OpTemplateApplyEnv      Operation = "grant.template-env"
	OpTemplateApplyInstance Operation = "grant.template-instance"

	// The protected-environment flag and the per-environment reauthentication
	// window (#55). `project-settings` is deliberately split out of
	// `definitions-edit` — these exist to restrain the definitions editor, and
	// a guard whose off-switch sits in the hand it restrains is not a guard.
	// The read is bare `read(E)`: an environment's protection state is part of
	// its public shape, and hiding it from a reader would make the reveal
	// ceremony inexplicable.
	OpEnvSettingsRead        Operation = "environment.settings-read"
	OpEnvSettingsUpdate      Operation = "environment.settings-update"
	OpOrgRetentionRead       Operation = "retention.org-read"
	OpOrgRetentionUpdate     Operation = "retention.org-update"
	OpProjectRetentionRead   Operation = "retention.project-read"
	OpProjectRetentionUpdate Operation = "retention.project-update"
	OpRetentionHealthRead    Operation = "retention.health-read"
	OpUpdateStatusRead       Operation = "update.status-read"
	OpUpdateRequest          Operation = "update.request"
	OpUpdateJobRead          Operation = "update.job-read"

	// Machine identities (#61). Every one of these asks
	// `manage-identities(project)` and nothing more, because that is the
	// whole of what the CHOKEPOINT decides here.
	//
	// The mint and widen formulas' reveal conjuncts are deliberately NOT in
	// this table, and that is the load-bearing part: they range over a set
	// computed from the RESULTING STATE — every environment reachable in the
	// post-state for a mint, only the newly reachable set for a grant
	// mutation — which no static (capability, level) atom can express. They
	// are evaluated in service.Identities, in the same transaction, against
	// the same grant rows, and refuse before any row is written. A formula
	// atom here would have been a claim the registry could not keep.
	OpServiceAccountCreate             Operation = "identity.service-account-create"
	OpServiceAccountList               Operation = "identity.service-account-list"
	OpServiceAccountDelete             Operation = "identity.service-account-delete"
	OpCredentialMint                   Operation = "identity.credential-mint"
	OpCredentialList                   Operation = "identity.credential-list"
	OpCredentialRevoke                 Operation = "identity.credential-revoke"
	OpServiceAccountNetworksSet        Operation = "identity.service-account-networks-set"
	OpCredentialPolicyRead             Operation = "identity.credential-policy-read"
	OpCredentialPolicyUpdate           Operation = "identity.credential-policy-update"
	OpDeveloperCredentialMint          Operation = "developer-credential.mint"
	OpDeveloperCredentialListProject   Operation = "developer-credential.list-project"
	OpDeveloperCredentialRevokeProject Operation = "developer-credential.revoke-project"
	OpDeveloperCredentialPolicyRead    Operation = "developer-credential.policy-read"
	OpDeveloperCredentialPolicyUpdate  Operation = "developer-credential.policy-update"

	// OIDC federation (#62). Issuer configuration is INSTANCE-scoped under
	// `instance-config`, never org- or project-scoped: #16 fixed this exact
	// argument for human providers, because an org-scoped issuer would let an
	// org admin add a provider and mint identities authenticating into the
	// instance.
	OpFederationIssuerCreate Operation = "federation.issuer-create"
	OpFederationIssuerList   Operation = "federation.issuer-list"
	OpFederationIssuerUpdate Operation = "federation.issuer-update"
	OpFederationIssuerDelete Operation = "federation.issuer-delete"

	// Creating a federated binding is a MINT, so it sits beside
	// identity.credential-mint and carries the same capability half here and the
	// same post-state disclosure conjunct in the service. There is no
	// binding-UPDATE operation, and that absence is the immutability rule
	// expressed in the registry: a change is a replacement mint through this
	// same row, carrying the full formula, and an operation for editing in place
	// would be the authority-laundering path #15 closed for adapters.
	//
	// Binding DELETE and LIST reuse identity.credential-revoke and
	// identity.credential-list: a binding IS a credential row, so a second pair
	// of operations over the same rows would be two places for one formula to
	// drift. Reactivation (§ Restore) rides credential-revoke too, because it
	// only ever NARROWS what the binding accepts.
	OpBindingCreate Operation = "identity.binding-create"

	// The machine delivery surface (#62; ADR § Authentication, authorization
	// and the fetch path). Tenant-class at ENVIRONMENT depth under bare `read`,
	// which is what makes a caller who lost `read` receive the
	// uniform-nonexistent answer rather than "current" — the conditional path
	// authorizes exactly like the delivering path.
	//
	// It is NOT `audited: none` despite being a bare-`read` tenant operation:
	// the ADR requires one immutable access record per fetch, including the
	// conditional fetch that delivers nothing.
	OpDeliveryFetch Operation = "delivery.fetch"
	// Personal values (#1235, personal-values ADR). No capability atom reaches
	// another person's value: every owner operation binds the owner from the
	// proof, so the formula decides only whether the caller may act on their
	// own value in this environment. Set and reveal carry the reveal gate's
	// `read ∧ reveal`; list and delete need `read`. Members and member delete
	// return and remove metadata only and never read ciphertext.
	OpPersonalValueList         Operation = "personal-value.list"
	OpPersonalValueSet          Operation = "personal-value.set"
	OpPersonalValueReveal       Operation = "personal-value.reveal"
	OpPersonalValueDelete       Operation = "personal-value.delete"
	OpPersonalValueMembers      Operation = "personal-value.members"
	OpPersonalValueDeleteMember Operation = "personal-value.delete-member"
	OpPersonalValueCounts       Operation = "personal-value.counts"
	OpPersonalOffboardingReport Operation = "personal-value.offboarding-report"
	// Offline disclosure records are accepted only through a live machine
	// presentation holding the same environment read authority as delivery.
	OpDeliveryReconcileOffline Operation = "delivery.reconcile-offline"
	// Delivery-target condition reporting (#788, k8s-condition-reporting ADR).
	// Report and tombstone are the machine half: `report-delivery-status` at
	// environment depth, the workload's one value-free write (D1). List is the
	// human half: bare `read` on the environment (D7), so rows of an
	// environment the viewer cannot read are absent, never redacted.
	OpDeliveryTargetReport    Operation = "delivery-target.report"
	OpDeliveryTargetTombstone Operation = "delivery-target.tombstone"
	OpDeliveryTargetList      Operation = "delivery-target.list"
	// Generic file destinations (#164). Create, update and delete bind a
	// workload service account's delivery to one environment and key
	// selection, so they need both the adapter and the identity authority of
	// the project. Inspect is adapter metadata. Report is the bound workload's
	// value-free write, under the integration-neutral `report-delivery-status`
	// atom the condition-reporting ADR introduced for exactly this shape.
	OpFileTargetCreate  Operation = "file-target.create"
	OpFileTargetUpdate  Operation = "file-target.update"
	OpFileTargetDelete  Operation = "file-target.delete"
	OpFileTargetInspect Operation = "file-target.inspect"
	OpFileTargetReport  Operation = "file-target.report"
	// SCIM provisioning (#73, scim-provisioning ADR). Two families, two
	// formulas, one depth.
	//
	// The ADMINISTRATION family is `manage-members(org)` AT ORG SCOPE EXACTLY
	// (§1): a mapping row causes grants the author need not hold, and
	// unheld-capability granting is an org/instance power under the locked
	// escalation asymmetry — a project-scope member manager must not reach it
	// through SCIM. The atom sits at LevelOrg rather than the capability's own
	// deepest level for exactly that reason.
	//
	// The WIRE family is `scim-provision(org)`, the machine-only atom the
	// provisioning connection holds structurally. There is no ambient routing
	// by credential: the presented credential must match the binding in the
	// path, and the org in the path is what the formula resolves against.
	OpSCIMBindingCreate Operation = "scim-binding.create"
	OpSCIMBindingGet    Operation = "scim-binding.get"
	OpSCIMBindingList   Operation = "scim-binding.list"
	OpSCIMBindingDelete Operation = "scim-binding.delete"

	OpSCIMMappingCreate Operation = "scim-mapping.create"
	OpSCIMMappingUpdate Operation = "scim-mapping.update"
	OpSCIMMappingDelete Operation = "scim-mapping.delete"
	OpSCIMMappingList   Operation = "scim-mapping.list"

	OpSCIMCredentialMint   Operation = "scim-credential.mint"
	OpSCIMCredentialGet    Operation = "scim-credential.get"
	OpSCIMCredentialList   Operation = "scim-credential.list"
	OpSCIMCredentialRevoke Operation = "scim-credential.revoke"

	OpSCIMDirectoryUsers  Operation = "scim-directory.users"
	OpSCIMDirectoryGroups Operation = "scim-directory.groups"

	OpSCIMUserCreate  Operation = "scim-user.create"
	OpSCIMUserGet     Operation = "scim-user.get"
	OpSCIMUserList    Operation = "scim-user.list"
	OpSCIMUserReplace Operation = "scim-user.replace"
	OpSCIMUserPatch   Operation = "scim-user.patch"
	OpSCIMUserDelete  Operation = "scim-user.delete"
	// OpSCIMUserEndAccess ends one environment's access request or temporary
	// access while a deactivation ends everything the person holds (#1831).
	OpSCIMUserEndAccess Operation = "scim-user.end-access"

	OpSCIMGroupCreate  Operation = "scim-group.create"
	OpSCIMGroupGet     Operation = "scim-group.get"
	OpSCIMGroupList    Operation = "scim-group.list"
	OpSCIMGroupReplace Operation = "scim-group.replace"
	OpSCIMGroupPatch   Operation = "scim-group.patch"
	OpSCIMGroupDelete  Operation = "scim-group.delete"

	// Discovery (ServiceProviderConfig / ResourceTypes / Schemas) is static
	// protocol documentation carrying no tenant data, but it still runs under
	// the binding's authentication and admission — so it is an operation like
	// any other rather than an unauthenticated hole in the mount.
	OpSCIMDiscovery Operation = "scim-discovery.read"

	// OpSCIMUnsupported is the authenticated refusal of Bulk, /Me and the
	// `.search` POST query. They are routes rather than 404s because the ADR
	// requires each to be refused with the RFC 7644 error shape, and they
	// authenticate like every other wire operation so an unauthenticated caller
	// gets the uniform refusal rather than a 501 confirming the binding exists.
	OpSCIMUnsupported Operation = "scim-unsupported.refuse"
	// Multi-instance, the serving side (#71). The directory-serve operation is
	// what an instance-connection credential presents against, and — per the
	// ADR's amendment to the artifact-eligibility matrix — the ONLY operation
	// it may reach. The embedded OpenAPI operation's `instance-credential`
	// declaration is the other half of the confinement; the formula alone
	// would not carry it, because a later
	// operation adopting the same formula would widen every existing token.
	//
	// It is an instance-scope read that crosses org boundaries BY DESIGN: the
	// listing is instance identity, version, health, and the names and counts
	// of orgs and projects. That is why it is registered as its own operation
	// and probe-classified instance-scope rather than riding any tenant read —
	// there is no single tenant it addresses, and pretending otherwise would
	// put a cross-org read behind a per-org probe contract.
	OpRemoteDirectoryServe Operation = "remote.directory-serve"

	// Multi-instance, the VIEWING side (#71). The split follows the ADR's own
	// reasoning: CUSTODY of connections — add, remove, credential storage — is
	// instance configuration and rides `instance-config`; VIEWING the directory
	// is `instance-directory`, its own grantable atom, because reading is power
	// and is never bundled. The org/project NAMES in the listing are the reason
	// that gate exists: they are foreign structure, and the remote cannot scope
	// them per-viewer without the proxy machinery the ADR rejects.
	OpRemoteAdd    Operation = "remote.add"
	OpRemoteList   Operation = "remote.list"
	OpRemoteShow   Operation = "remote.show"
	OpRemoteRename Operation = "remote.rename"
	OpRemoteRemove Operation = "remote.remove"

	// Multi-instance, the SERVING side (#71). Credential custody and the origin
	// allowlist are both instance configuration.
	OpRemoteCredentialCreate Operation = "remote-credential.create"
	OpRemoteCredentialList   Operation = "remote-credential.list"
	OpRemoteCredentialShow   Operation = "remote-credential.show"
	OpRemoteCredentialRevoke Operation = "remote-credential.revoke"

	OpWorkspaceOriginList   Operation = "workspace-origin.list"
	OpWorkspaceOriginAdd    Operation = "workspace-origin.add"
	OpWorkspaceOriginRemove Operation = "workspace-origin.remove"

	// Deployment adapters (#65). The registry carries the plain
	// manage-adapters half; service code adds reveal over every affected
	// environment and reauthentication for configure/widen/adopt/sync.
	OpAdapterConfigure        Operation = "adapter.configure"
	OpAdapterCredentialSet    Operation = "adapter.credential-set"
	OpAdapterCredentialRevoke Operation = "adapter.credential-revoke"
	OpAdapterAdopt            Operation = "adapter.adopt"
	OpAdapterInspect          Operation = "adapter.inspect"
	OpAdapterPlan             Operation = "adapter.plan"
	OpAdapterTest             Operation = "adapter.test"
	OpAdapterSync             Operation = "adapter.sync"
	OpAdapterDelete           Operation = "adapter.delete"
	OpAdapterPush             Operation = "adapter.push"

	// Dynamic secrets (#147). Provider configuration is project-scoped standing
	// authority (manage-identities); a lease is an environment-scoped
	// short-lived credential. Mint carries read+reveal so the machine-reveal
	// opt-in and pin rules apply unchanged. OpLeaseRenew is the worker's
	// per-transition re-authorization for renew (mint re-auths through
	// OpLeaseMint); revoke/expire are the fail-safe direction and re-check no
	// grants.
	OpDynamicProviderConfigure        Operation = "dynamic-provider.configure"
	OpDynamicProviderInspect          Operation = "dynamic-provider.inspect"
	OpDynamicProviderCredentialSet    Operation = "dynamic-provider.credential-set"
	OpDynamicProviderCredentialRevoke Operation = "dynamic-provider.credential-revoke"
	OpDynamicProviderDelete           Operation = "dynamic-provider.delete"
	OpLeaseMint                       Operation = "lease.mint"
	OpLeaseInspect                    Operation = "lease.inspect"
	OpLeaseRenew                      Operation = "lease.renew"
	OpLeaseRevoke                     Operation = "lease.revoke"
	OpLeaseSettle                     Operation = "lease.settle"

	// Scheduled credential rotation (#148, S1: configuration only). Create
	// records the creating human as the rotation's authority principal, so it
	// needs the full chain the S2 run will later re-check: edit and publish to
	// stage and publish the new value, reveal to read the key. Pause, resume
	// and delete change the schedule of an existing rotation and need
	// publish@env; inspect (list and show) is a bare read.
	OpRotationCreate  Operation = "rotation.create"
	OpRotationInspect Operation = "rotation.inspect"
	OpRotationPause   Operation = "rotation.pause"
	OpRotationResume  Operation = "rotation.resume"
	OpRotationDelete  Operation = "rotation.delete"
	// OpRotationRunNow asks for a run now (#148, S2b-1): it requests the run, the
	// executor drives it through the same Gate and authority as a scheduled one.
	// edit, publish and reveal at env (resume's formula) plus a publish ceremony.
	OpRotationRunNow Operation = "rotation.run_now"
	// OpRotationReleaseHold clears the restore hold a restore put on a rotation
	// (#148, S2b-2): resume's formula plus a publish ceremony, human only.
	OpRotationReleaseHold Operation = "rotation.release_hold"
	// OpRotationRuns lists a rotation's runs (read@env, a bare read).
	OpRotationRuns Operation = "rotation.runs"
	// OpRotationRun is the executor's own publish transaction (#148, S2): not a
	// wire operation. It binds the run row write to the recorded authority's
	// publish@env proof, beside the staged values and the revision.
	OpRotationRun Operation = "rotation.run"

	// SSH user certificates (#155). Everything is environment-scoped. CA and
	// profile management is manage-identities@project; reads of public trust
	// material and metadata are read@environment (machine-holdable, so a host
	// holding a workload credential fetches its trust bundle and KRL). Issue
	// is read@environment like lease.mint; the per-profile requester list and
	// the human mint ceremony are its service-side conjuncts. Revoke is
	// read@environment plus "requester or manage-identities" in the service.
	OpSSHCAConfigure      Operation = "ssh-ca.configure"
	OpSSHCAInspect        Operation = "ssh-ca.inspect"
	OpSSHCARotate         Operation = "ssh-ca.rotate"
	OpSSHCARetireKey      Operation = "ssh-ca.retire-key"
	OpSSHCADelete         Operation = "ssh-ca.delete"
	OpSSHProfileConfigure Operation = "ssh-profile.configure"
	OpSSHProfileInspect   Operation = "ssh-profile.inspect"
	OpSSHProfileDelete    Operation = "ssh-profile.delete"
	OpSSHCertIssue        Operation = "ssh-cert.issue"
	OpSSHCertInspect      Operation = "ssh-cert.inspect"
	OpSSHCertRevoke       Operation = "ssh-cert.revoke"
	// Transit (#156, transit ADR D7). Key management rides crypto-manage at
	// project scope (human-only); the data plane rides crypto-use at
	// environment scope (workload and automation may hold it). Inspection is
	// the bare `read@environment` metadata read, audited-none. transit.use
	// carries postGrantForbidden: key policy (state, version window, per-key
	// caller entries, allowed operations) refuses after the formula passes.
	OpTransitKeyCreate    Operation = "transit.key-create"
	OpTransitKeyInspect   Operation = "transit.key-inspect"
	OpTransitKeyConfigure Operation = "transit.key-configure"
	OpTransitKeyRotate    Operation = "transit.key-rotate"
	OpTransitKeyLifecycle Operation = "transit.key-lifecycle"
	OpTransitKeyTrim      Operation = "transit.key-trim"
	OpTransitUse          Operation = "transit.use"

	// Private PKI (#154, pki ADR). Issuers and profiles are instance policy
	// (`instance-config`); issuance is an environment act under the
	// `issue-certificate` atom, machine-holdable under the profile's
	// machine_issuance opt-in, which the service applies per caller class (the
	// lease.mint shape). Inspect is the audit-free certificate read.
	OpPKIIssuerInspect     Operation = "pki-issuer.inspect"
	OpPKIIssuerCreate      Operation = "pki-issuer.create"
	OpPKIIssuerInstall     Operation = "pki-issuer.install"
	OpPKIIssuerRotate      Operation = "pki-issuer.rotate"
	OpPKIIssuerRetire      Operation = "pki-issuer.retire"
	OpPKIIssuerRevoke      Operation = "pki-issuer.revoke"
	OpPKIIssuerReleaseHold Operation = "pki-issuer.release-hold"
	OpPKIIssuerPublishCRL  Operation = "pki-issuer.publish-crl"
	OpPKIProfileInspect    Operation = "pki-profile.inspect"
	OpPKIProfileCreate     Operation = "pki-profile.create"
	OpPKIProfileUpdate     Operation = "pki-profile.update"
	OpPKIProfileDelete     Operation = "pki-profile.delete"
	OpPKIProfileBind       Operation = "pki-profile.bind"
	OpPKIProfileUnbind     Operation = "pki-profile.unbind"
	OpCertificateIssue     Operation = "certificate.issue"
	OpCertificateRenew     Operation = "certificate.renew"
	OpCertificateRevoke    Operation = "certificate.revoke"
	OpCertificateInspect   Operation = "certificate.inspect"

	// NOT REGISTERED, deliberately: the active-session listing and its revoke
	// (#71 criterion 5). Both are SELF-SCOPED — they address the caller's own
	// principal and nothing else — so they take the shape /api/v1/me/orgs
	// already takes: no operation, no capability, wire-classified
	// `unauthenticated` for enumeration uniformity, and the principal conjunct
	// lives in the SQL rather than in a formula. Requiring a grant to end one's
	// own session would make incident response depend on an authority an
	// attacker may have just taken away.
)

// StoreOp names one store method in the trusted query registry. Every store
// method is registered to the operation(s) it serves (invariant 6); the
// boundary check consults this registry on every call.
type StoreOp string

const (
	StoreSelfConfigSeedInputs          StoreOp = "selfconfig.SeedInputs"
	StoreSelfConfigHostSeedInputs      StoreOp = "selfconfig.HostSeedInputs"
	StoreSelfConfigPutSeedInput        StoreOp = "selfconfig.PutSeedInput"
	StoreSelfConfigRecoverTarget       StoreOp = "selfconfig.RecoverTarget"
	StoreSelfConfigBinding             StoreOp = "selfconfig.Binding"
	StoreSelfConfigPreviousRevision    StoreOp = "selfconfig.PreviousRevision"
	StoreSelfConfigRollout             StoreOp = "selfconfig.Rollout"
	StoreSelfConfigPutRollout          StoreOp = "selfconfig.PutRollout"
	StoreSelfConfigNextRolloutSequence StoreOp = "selfconfig.NextRolloutSequence"
	StoreSelfConfigJobs                StoreOp = "selfconfig.Jobs"
	StoreSelfConfigJob                 StoreOp = "selfconfig.Job"
	StoreSelfConfigJobByIdempotencyKey StoreOp = "selfconfig.JobByIdempotencyKey"
	StoreSelfConfigNodes               StoreOp = "selfconfig.Nodes"
	StoreSelfConfigRetained            StoreOp = "selfconfig.Retained"
	StoreSelfConfigCreateBinding       StoreOp = "selfconfig.CreateBinding"
	StoreSelfConfigBeginJob            StoreOp = "selfconfig.BeginJob"
	StoreSelfConfigCommitJob           StoreOp = "selfconfig.CommitJob"
	StoreSelfConfigFinishJob           StoreOp = "selfconfig.FinishJob"
	StoreSelfConfigPutNode             StoreOp = "selfconfig.PutNode"
	StoreSelfConfigFenceRestored       StoreOp = "selfconfig.FenceRestored"
	StoreKeysInsertInitialProjectDEK   StoreOp = "keys.InsertInitialProjectDEK"
	StoreOrgsCreate                    StoreOp = "orgs.Create"
	StoreOrgsGet                       StoreOp = "orgs.Get"
	StoreOrgsList                      StoreOp = "orgs.List"
	StoreOrgsListIDs                   StoreOp = "orgs.ListIDs"
	StoreOrgsCount                     StoreOp = "orgs.Count"
	StoreOrgsRename                    StoreOp = "orgs.Rename"
	StoreOrgsSetIdentity               StoreOp = "orgs.SetIdentity"
	StoreOrgsSetIdentityImage          StoreOp = "orgs.SetIdentityImage"
	StoreOrgsLock                      StoreOp = "orgs.Lock"
	StoreOrgsSetRetention              StoreOp = "orgs.SetRetention"
	StoreOrgsDelete                    StoreOp = "orgs.Delete"

	StoreProjectsCreate      StoreOp = "projects.Create"
	StoreProjectsGet         StoreOp = "projects.Get"
	StoreProjectsGetCapacity StoreOp = "projects.GetCapacity"
	StoreProjectsSetCapacity StoreOp = "projects.SetCapacity"
	StoreProjectsList        StoreOp = "projects.List"
	StoreProjectsListIDs     StoreOp = "projects.ListIDs"
	// StoreProjectsListAll is the cross-org enumeration the multi-instance
	// directory serves (#71). It belongs to instance-scope operations only.
	StoreProjectsListAll StoreOp = "projects.ListAll"
	StoreProjectsLock    StoreOp = "projects.Lock"
	StoreProjectsRename  StoreOp = "projects.Rename"
	// The chrome identity (hue, mark, uploaded image) of a project.
	StoreProjectsSetIdentity      StoreOp = "projects.SetIdentity"
	StoreProjectsSetIdentityImage StoreOp = "projects.SetIdentityImage"
	StoreProjectsGetIdentityImage StoreOp = "projects.GetIdentityImage"
	StoreProjectsSetRetention     StoreOp = "projects.SetRetention"
	// StoreProjectsSetDefinitionsSource flips the git/db definitions mode (#70).
	// It rides project-settings authority, off the definitions-edit path.
	StoreProjectsSetDefinitionsSource StoreOp = "projects.SetDefinitionsSource"
	// StoreProjectsSetMachineReveal flips the per-project machine-reveal
	// opt-in (source-of-truth ADR), a project-settings write.
	StoreProjectsSetMachineReveal StoreOp = "projects.SetMachineReveal"
	StoreProjectsDelete           StoreOp = "projects.Delete"

	// The definitions plan ledger (#70). CreatePlan/MarkPlanApplied/PruneExpired
	// mutate; GetPlan/CountOpenPlans/LatestAppliedPlan read.
	StoreDefinitionsPlanCreate        StoreOp = "definitions.CreatePlan"
	StoreDefinitionsPlanGet           StoreOp = "definitions.GetPlan"
	StoreDefinitionsPlanCountOpen     StoreOp = "definitions.CountOpenPlans"
	StoreDefinitionsPlanApply         StoreOp = "definitions.MarkPlanApplied"
	StoreDefinitionsPlanPrune         StoreOp = "definitions.PruneExpiredPlans"
	StoreDefinitionsLatestAppliedPlan StoreOp = "definitions.LatestAppliedPlan"

	StoreEnvironmentParametersGet StoreOp = "environments.Parameters"
	StoreEnvironmentParametersSet StoreOp = "environments.SetParameters"
	StoreEnvironmentsCreate       StoreOp = "environments.Create"
	StoreEnvironmentsGet          StoreOp = "environments.Get"
	StoreEnvironmentsList         StoreOp = "environments.List"
	// StoreEnvironmentsListPage is the MCP-bounded keyset environment read (#629).
	StoreEnvironmentsListPage   StoreOp = "environments.ListPage"
	StoreEnvironmentsCount      StoreOp = "environments.Count"
	StoreEnvironmentsNextOrder  StoreOp = "environments.NextOrder"
	StoreEnvironmentsUpdateNote StoreOp = "environments.UpdateNote"
	StoreEnvironmentsRename     StoreOp = "environments.Rename"
	StoreEnvironmentsSetOrder   StoreOp = "environments.SetOrder"
	StoreEnvironmentsDelete     StoreOp = "environments.Delete"
	// The protected flag and per-environment window (#55).
	StoreEnvironmentsGetSettings StoreOp = "environments.Settings"
	StoreEnvironmentsSetSettings StoreOp = "environments.SetSettings"
	// StoreEnvironmentsListProtection is the project-scoped protected-flag read
	// behind the definitions plan/apply protected-set pin (#70).
	StoreEnvironmentsListProtection StoreOp = "environments.ListProtection"

	// The key catalogue (#49). Named `catalogue.*` and not `keys.*`: that
	// prefix is the KEYRING's (#43, wrapped crypto material), and two unrelated
	// senses of "key" sharing an operation prefix is how a proof minted for one
	// would look admissible for the other.
	StoreCatalogueCreate StoreOp = "catalogue.Create"
	StoreCatalogueGet    StoreOp = "catalogue.Get"
	StoreCatalogueList   StoreOp = "catalogue.List"
	// The ids of the deprecated keys, for a delivery to flag.
	StoreCatalogueDeprecatedIDs StoreOp = "catalogue.DeprecatedIDs"
	// The MCP-bounded catalogue reads (#629): a keyset key page, a page's keys
	// resolved by id, and their presence rows.
	StoreCatalogueListPage          StoreOp = "catalogue.ListPage"
	StoreCatalogueListByID          StoreOp = "catalogue.ListByID"
	StoreCataloguePresenceForKeys   StoreOp = "catalogue.PresenceForKeys"
	StoreCatalogueCount             StoreOp = "catalogue.Count"
	StoreCatalogueAdapterPins       StoreOp = "catalogue.AdapterPins"
	StoreCatalogueRename            StoreOp = "catalogue.Rename"
	StoreCatalogueUpdateMetadata    StoreOp = "catalogue.UpdateMetadata"
	StoreCatalogueUpdateDeclaration StoreOp = "catalogue.UpdateDeclaration"
	StoreCatalogueSetClassification StoreOp = "catalogue.SetClassification"
	StoreCatalogueSetGroup          StoreOp = "catalogue.SetGroup"
	StoreCatalogueDelete            StoreOp = "catalogue.Delete"
	StoreCatalogueGroupCreate       StoreOp = "catalogue.CreateGroup"
	StoreCatalogueGroupGet          StoreOp = "catalogue.GetGroup"
	StoreCatalogueGroupList         StoreOp = "catalogue.ListGroups"
	StoreCatalogueGroupCount        StoreOp = "catalogue.CountGroups"
	StoreCatalogueGroupRename       StoreOp = "catalogue.RenameGroup"
	StoreCatalogueGroupDelete       StoreOp = "catalogue.DeleteGroup"
	StoreCatalogueGroupClearMembers StoreOp = "catalogue.ClearGroupMembers"
	StoreCataloguePresenceList      StoreOp = "catalogue.ListPresence"
	StoreCataloguePresenceReplace   StoreOp = "catalogue.ReplacePresence"
	// personal_required_in rows (#1235): no rows is `none`, rows are `explicit`.
	StoreCataloguePersonalRequiredList    StoreOp = "catalogue.PersonalRequired"
	StoreCataloguePersonalRequiredReplace StoreOp = "catalogue.ReplacePersonalRequired"
	StoreCataloguePresenceCascade         StoreOp = "catalogue.DeletePresenceForEnvironment"
	StoreCatalogueRevisionGet             StoreOp = "catalogue.SchemaRevision"

	StoreAdaptersTarget StoreOp = "adapters.Target"
	// Incident confirmation: whether a target id exists anywhere in the instance.
	StoreAdaptersTargetExistsInInstance StoreOp = "adapters.TargetExistsInInstance"
	StoreAdaptersGet                    StoreOp = "adapters.Get"
	StoreAdaptersConfiguration          StoreOp = "adapters.Configuration"
	StoreAdaptersConfigurationForUpdate StoreOp = "adapters.ConfigurationForUpdate"
	StoreAdaptersList                   StoreOp = "adapters.List"
	StoreAdaptersListTargets            StoreOp = "adapters.ListTargets"
	StoreAdaptersTargetKeyIDs           StoreOp = "adapters.TargetKeyIDs"
	StoreAdaptersCreate                 StoreOp = "adapters.Create"
	StoreAdaptersAddTarget              StoreOp = "adapters.AddTarget"
	StoreAdaptersRecordCredentialExpiry StoreOp = "adapters.RecordCredentialExpiry"
	StoreAdaptersBeginConfigureEffect   StoreOp = "adapters.BeginConfigureEffect"
	StoreAdaptersFinishConfigureEffect  StoreOp = "adapters.FinishConfigureEffect"
	StoreAdaptersUpdateTarget           StoreOp = "adapters.UpdateTarget"
	StoreAdaptersMoveTarget             StoreOp = "adapters.MoveTarget"
	StoreAdaptersMoveOrigin             StoreOp = "adapters.MoveOrigin"
	StoreAdaptersMove                   StoreOp = "adapters.Move"
	StoreAdaptersListOpenMoves          StoreOp = "adapters.ListOpenMoves"
	StoreAdaptersListScrubs             StoreOp = "adapters.ListScrubs"
	StoreAdaptersListOrphanedMoves      StoreOp = "adapters.ListOrphanedMoves"
	// Reencrypt walk over the two adapter credential columns.
	StoreAdaptersListForReencrypt      StoreOp = "adapters.ListAdaptersForReencrypt"
	StoreAdaptersReencrypt             StoreOp = "adapters.ReencryptAdapter"
	StoreAdaptersListMovesForReencrypt StoreOp = "adapters.ListRouteMovesForReencrypt"
	StoreAdaptersReencryptMove         StoreOp = "adapters.ReencryptRouteMove"
	StoreAdaptersCancelMove            StoreOp = "adapters.CancelMove"
	StoreAdaptersReplaceMoveTarget     StoreOp = "adapters.ReplaceMoveTarget"
	StoreAdaptersReplaceMoveOrigin     StoreOp = "adapters.ReplaceMoveOrigin"
	StoreAdaptersMapping               StoreOp = "adapters.Mapping"
	StoreAdaptersPlanMaterial          StoreOp = "adapters.PlanMaterial"
	StoreAdaptersTargetEnvironments    StoreOp = "adapters.TargetEnvironments"
	StoreAdaptersEnvironments          StoreOp = "adapters.Environments"
	StoreAdaptersConflicts             StoreOp = "adapters.Conflicts"
	StoreAdaptersRecordPlan            StoreOp = "adapters.RecordPlan"
	StoreAdaptersAdopt                 StoreOp = "adapters.Adopt"
	StoreAdaptersEnqueuePublished      StoreOp = "adapters.EnqueuePublished"
	StoreAdaptersTeardownTarget        StoreOp = "adapters.TeardownTarget"
	StoreAdaptersTeardownAdapter       StoreOp = "adapters.TeardownAdapter"
	StoreAdaptersReplaceCredential     StoreOp = "adapters.ReplaceCredential"
	StoreAdaptersRevokeCredential      StoreOp = "adapters.RevokeCredential"
	StoreAdaptersEnqueueManual         StoreOp = "adapters.EnqueueManual"
	StoreAdaptersTargetKeys            StoreOp = "adapters.TargetKeys"
	StoreAdaptersPauseTarget           StoreOp = "adapters.PauseTarget"
	StoreAdaptersResumeTarget          StoreOp = "adapters.ResumeTarget"
	StoreAdaptersHealthCounts          StoreOp = "adapters.HealthCounts"
	StoreCatalogueRevisionBump         StoreOp = "catalogue.BumpSchemaRevision"

	// Dynamic secrets (#147). Request-path (proof-carrying) store methods; the
	// worker's lease-transition SQL runs through the proof-free DynamicRuntime
	// (the domain-specific outbox pattern, like AdapterRuntime).
	StoreDynamicProvidersCreate               StoreOp = "dynamic.CreateProvider"
	StoreDynamicProvidersGet                  StoreOp = "dynamic.GetProvider"
	StoreDynamicProvidersCredentialCiphertext StoreOp = "dynamic.ProviderCredentialCiphertext"
	StoreDynamicProvidersList                 StoreOp = "dynamic.ListProviders"
	StoreDynamicProvidersReplaceCredential    StoreOp = "dynamic.ReplaceProviderCredential"
	StoreDynamicProvidersRevokeCredential     StoreOp = "dynamic.RevokeProviderCredential"
	StoreDynamicProvidersDelete               StoreOp = "dynamic.DeleteProvider"
	StoreDynamicProvidersListForReencrypt     StoreOp = "dynamic.ListProvidersForReencrypt"
	StoreDynamicProvidersReencrypt            StoreOp = "dynamic.ReencryptProvider"
	StoreDynamicLeasesActiveIDsForProvider    StoreOp = "dynamic.ActiveLeaseIDsForProvider"
	// The incident enumeration's two bounded lease listings: one project, and
	// every org (instance-scoped proof only).
	StoreDynamicLeasesListNonTerminalProject  StoreOp = "dynamic.ListNonTerminalLeasesInProject"
	StoreDynamicLeasesListNonTerminalInstance StoreOp = "dynamic.ListNonTerminalLeasesInInstance"
	// Incident confirmation: whether a lease id exists anywhere in the instance.
	StoreDynamicLeaseExistsInInstance   StoreOp = "dynamic.LeaseExistsInInstance"
	StoreDynamicLeasesCreate            StoreOp = "dynamic.CreateLease"
	StoreDynamicLeasesGet               StoreOp = "dynamic.GetLease"
	StoreDynamicLeasesList              StoreOp = "dynamic.ListLeasesForEnvironment"
	StoreDynamicLeasesFinishMint        StoreOp = "dynamic.FinishMint"
	StoreDynamicLeasesEnqueueTransition StoreOp = "dynamic.EnqueueTransition"
	// StoreDynamicLeasesPurgeEnvironment removes a deleted environment's terminal
	// lease and effect rows, refusing while a lease is live (#1420).
	StoreDynamicLeasesPurgeEnvironment StoreOp = "dynamic.PurgeEnvironment"

	// Scheduled credential rotation configuration (#148, S1). Proof-carrying,
	// environment-bound; the run state machine (S2) adds its own ops.
	StoreRotationsCreate StoreOp = "rotations.Create"
	StoreRotationsGet    StoreOp = "rotations.Get"
	StoreRotationsList   StoreOp = "rotations.List"
	// StoreRotationsSummarize reads the run summary (last run, owed-drop counts) of
	// the rotations a response returns (#148 S4). Only the operations whose response
	// carries a rotation hold it; the executor and the gates never do.
	StoreRotationsSummarize     StoreOp = "rotations.Summarize"
	StoreRotationsSetState      StoreOp = "rotations.SetState"
	StoreRotationsCountOpenRuns StoreOp = "rotations.CountOpenRuns"
	// StoreRotationsPurgeEnvironment removes a deleted environment's rotation
	// rows; StoreRotationsPauseForProvider pauses a project's active rotations
	// that mint from a provider being deleted or losing its credential.
	StoreRotationsPurgeEnvironment StoreOp = "rotations.PurgeEnvironment"
	StoreRotationsPauseForProvider StoreOp = "rotations.PauseForProvider"
	// The incident ledger lists a principal's live rotations by their recorded
	// authority (#1471) and halts one under the incident's own authority.
	StoreRotationsListByAuthorityInOrg      StoreOp = "rotations.ListByAuthorityInOrg"
	StoreRotationsListByAuthorityInInstance StoreOp = "rotations.ListByAuthorityInInstance"
	StoreRotationsHaltForIncident           StoreOp = "rotations.HaltForIncident"
	// Incident confirmation: whether a rotation id exists anywhere in the instance.
	StoreRotationsExistsInInstance StoreOp = "rotations.ExistsInInstance"
	// StoreRotationsPauseForEnvironment pauses the active rotations of an
	// environment, or of the whole project, that became protected or gained an
	// approval policy.
	StoreRotationsPauseForEnvironment StoreOp = "rotations.PauseForEnvironment"
	// StoreRotationsBeginRunPublish and StoreRotationsRecordRunPublish are the run
	// row's fenced writes inside the executor's publish transaction;
	// StoreRotationsAbandonOpenRuns is the delete --abandon quarantine;
	// StoreRotationsProviderLiveRuns is the provider delete guard (#148, S2).
	StoreRotationsBeginRunPublish  StoreOp = "rotations.BeginRunPublish"
	StoreRotationsRecordRunPublish StoreOp = "rotations.RecordRunPublish"
	StoreRotationsAbandonOpenRuns  StoreOp = "rotations.AbandonOpenRuns"
	StoreRotationsProviderLiveRuns StoreOp = "rotations.ProviderLiveRuns"
	// StoreRotationsRequestRun records a run-now request; StoreRotationsListRuns
	// is the runs inspection read (#148, S2b-1).
	StoreRotationsRequestRun StoreOp = "rotations.RequestRun"
	StoreRotationsListRuns   StoreOp = "rotations.ListRuns"
	// StoreRotationsReleaseHold clears a rotation's restore hold (#148, S2b-2).
	StoreRotationsReleaseHold StoreOp = "rotations.ReleaseHold"

	// SSH user certificates (#155). Proof-carrying, environment-bound; the
	// sweeper's revocation SQL runs through the proof-free SSHRuntime.
	StoreSSHCreateCA                  StoreOp = "ssh.CreateCA"
	StoreSSHInsertCAKey               StoreOp = "ssh.InsertCAKey"
	StoreSSHGetCA                     StoreOp = "ssh.GetCA"
	StoreSSHListCAs                   StoreOp = "ssh.ListCAs"
	StoreSSHActiveCAKey               StoreOp = "ssh.ActiveCAKey"
	StoreSSHRetireActiveCAKey         StoreOp = "ssh.RetireActiveCAKey"
	StoreSSHRetireCAKey               StoreOp = "ssh.RetireCAKey"
	StoreSSHDeleteCA                  StoreOp = "ssh.DeleteCA"
	StoreSSHCountLiveProfilesForCA    StoreOp = "ssh.CountLiveProfilesForCA"
	StoreSSHActiveKeyLastExpiry       StoreOp = "ssh.ActiveKeyLastExpiry"
	StoreSSHGetProfile                StoreOp = "ssh.GetProfile"
	StoreSSHListProfiles              StoreOp = "ssh.ListProfiles"
	StoreSSHCreateProfile             StoreOp = "ssh.CreateProfile"
	StoreSSHUpdateProfile             StoreOp = "ssh.UpdateProfile"
	StoreSSHDeleteProfile             StoreOp = "ssh.DeleteProfile"
	StoreSSHIsRequester               StoreOp = "ssh.IsRequester"
	StoreSSHInsertCertificate         StoreOp = "ssh.InsertCertificate"
	StoreSSHGetCertificate            StoreOp = "ssh.GetCertificate"
	StoreSSHListCertificates          StoreOp = "ssh.ListCertificates"
	StoreSSHRevokeCertificate         StoreOp = "ssh.RevokeCertificate"
	StoreSSHRevokeProfileCertificates StoreOp = "ssh.RevokeProfileCertificates"
	StoreSSHRevokedSerials            StoreOp = "ssh.RevokedSerials"
	StoreSSHListCAKeysForReencrypt    StoreOp = "ssh.ListCAKeysForReencrypt"
	StoreSSHReencryptCAKey            StoreOp = "ssh.ReencryptCAKey"
	StoreSSHPurgeEnvironment          StoreOp = "ssh.PurgeEnvironment"
	// Transit (#156, transit ADR). Request-path, proof-carrying store methods;
	// the scheduler reaches the rotation and purge doors under scoped system
	// authority.
	StoreTransitKeysList                 StoreOp = "transit.ListKeys"
	StoreTransitKeysGet                  StoreOp = "transit.GetKey"
	StoreTransitKeysGetForUse            StoreOp = "transit.GetKeyForUse"
	StoreTransitKeysCount                StoreOp = "transit.CountKeys"
	StoreTransitKeysCreate               StoreOp = "transit.CreateKey"
	StoreTransitKeysConfigure            StoreOp = "transit.Configure"
	StoreTransitKeysChangeState          StoreOp = "transit.ChangeState"
	StoreTransitKeysCompromise           StoreOp = "transit.Compromise"
	StoreTransitVersionsList             StoreOp = "transit.ListVersions"
	StoreTransitVersionMaterial          StoreOp = "transit.VersionMaterial"
	StoreTransitVersionsAppend           StoreOp = "transit.AppendVersion"
	StoreTransitVersionsTrim             StoreOp = "transit.Trim"
	StoreTransitVersionsFenceTrim        StoreOp = "transit.FenceTrim"
	StoreTransitVersionsListForReencrypt StoreOp = "transit.ListVersionsForReencrypt"
	StoreTransitVersionsReencrypt        StoreOp = "transit.ReencryptVersion"
	StoreTransitCallersList              StoreOp = "transit.ListCallers"
	StoreTransitSelectDeletionDue        StoreOp = "transit.SelectDeletionDue"
	StoreTransitSelectRotationDue        StoreOp = "transit.SelectRotationDue"
	StoreTransitDestroyVersions          StoreOp = "transit.DestroyVersions"
	StoreTransitDestroy                  StoreOp = "transit.Destroy"

	// Private PKI (#154). Request-path store methods; the worker's expiry,
	// unknown and CRL sweeps run through the proof-free PKIRuntime.
	StorePKIIssuersList                 StoreOp = "pki.ListIssuers"
	StorePKIIssuersGet                  StoreOp = "pki.GetIssuer"
	StorePKIIssuersKey                  StoreOp = "pki.IssuerKey"
	StorePKIIssuersCreate               StoreOp = "pki.CreateIssuer"
	StorePKIIssuersInstall              StoreOp = "pki.InstallIssuerCertificate"
	StorePKIIssuersTransition           StoreOp = "pki.TransitionIssuer"
	StorePKIIssuersDestroyKey           StoreOp = "pki.DestroyIssuerKey"
	StorePKIIssuersHold                 StoreOp = "pki.SetIssuerHold"
	StorePKIIssuersPublishCRL           StoreOp = "pki.PublishCRL"
	StorePKIIssuersPublic               StoreOp = "pki.IssuerPublic"
	StorePKIIssuersActivePublic         StoreOp = "pki.ActiveIssuerPublic"
	StorePKIIssuersSigning              StoreOp = "pki.IssuerForSigning"
	StorePKIIssuersFence                StoreOp = "pki.FenceIssuance"
	StorePKIProfilesList                StoreOp = "pki.ListProfiles"
	StorePKIProfilesGet                 StoreOp = "pki.GetProfile"
	StorePKIProfilesCreate              StoreOp = "pki.CreateProfile"
	StorePKIProfilesUpdate              StoreOp = "pki.UpdateProfile"
	StorePKIProfilesDelete              StoreOp = "pki.DeleteProfile"
	StorePKIProfilesBound               StoreOp = "pki.BoundProfile"
	StorePKIProfilesBoundList           StoreOp = "pki.BoundProfiles"
	StorePKIBindingsList                StoreOp = "pki.ListBindings"
	StorePKIBindingsListAll             StoreOp = "pki.ListAllBindings"
	StorePKIBindingsCreate              StoreOp = "pki.CreateBinding"
	StorePKIBindingsDelete              StoreOp = "pki.DeleteBinding"
	StorePKICertificatesGet             StoreOp = "pki.GetCertificate"
	StorePKICertificatesList            StoreOp = "pki.ListCertificates"
	StorePKICertificatesCreate          StoreOp = "pki.CreateCertificate"
	StorePKICertificatesFinish          StoreOp = "pki.FinishCertificate"
	StorePKICertificatesFail            StoreOp = "pki.FailCertificate"
	StorePKICertificatesClaimRenewal    StoreOp = "pki.ClaimRenewal"
	StorePKICertificatesCompleteRenewal StoreOp = "pki.CompleteRenewal"
	StorePKICertificatesReleaseRenewal  StoreOp = "pki.ReleaseRenewal"
	StorePKICertificatesRevoke          StoreOp = "pki.RevokeCertificate"
	StorePKICertificatesCountLive       StoreOp = "pki.CountLiveCertificates"
	StorePKICertificatesRevokeLive      StoreOp = "pki.RevokeLiveCertificates"
	StorePKICertificatesRevokedEntries  StoreOp = "pki.RevokedEntries"
	// StorePKICertificatesPurgeEnvironment purges an environment's terminal
	// certificate history with its delete, refusing while one is live (#1420).
	StorePKICertificatesPurgeEnvironment StoreOp = "pki.PurgeEnvironment"
	// StoreAdaptersGuardEnvironmentDelete refuses an environment delete while it
	// holds adapter targets or configure fences (#1420).
	StoreAdaptersGuardEnvironmentDelete StoreOp = "adapters.GuardEnvironmentDelete"
	// StoreDynamicProvidersPurgeProject removes a deleted project's tombstoned
	// providers, refusing while one is active (#1420).
	StoreDynamicProvidersPurgeProject StoreOp = "dynamic.PurgeProjectProviders"

	StoreFoldersCreate StoreOp = "folders.Create"
	StoreFoldersGet    StoreOp = "folders.Get"
	StoreFoldersList   StoreOp = "folders.List"
	StoreFoldersRename StoreOp = "folders.Rename"
	StoreFoldersDelete StoreOp = "folders.Delete"

	// The flat value model (#50). `values.*` rather than `value.*` to match
	// the CLI noun and to keep the prefix distinct from `catalogue.*` (the
	// key DECLARATIONS) and `keys.*` (the KEYRING, #43) — three neighbouring
	// senses of "key" that must never share a store-op prefix.
	StoreValuesGet                   StoreOp = "values.Get"
	StoreValuesList                  StoreOp = "values.List"
	StoreValuesListForKeys           StoreOp = "values.ListForKeys"
	StoreValuesEnvironmentsWithValue StoreOp = "values.EnvironmentsWithValue"
	StoreValuesPut                   StoreOp = "values.Put"
	// The reencrypt walk's project-wide page + in-place re-seal of value rows.
	StoreValuesListForReencrypt StoreOp = "values.ListForReencrypt"
	StoreValuesReencrypt        StoreOp = "values.Reencrypt"
	StoreValuesClear            StoreOp = "values.Clear"
	StoreValuesClearEnvironment StoreOp = "values.ClearEnvironment"
	// StoreValuesCountEnvironment is the project-scoped live-occurrence count
	// behind the definitions-apply environment-delete refusal (#70).
	StoreValuesCountEnvironment StoreOp = "values.CountEnvironmentValues"
	// StoreValuesClearKey clears a key's occurrences project-wide when
	// definitions apply deletes the key with --allow-delete (#70).
	StoreValuesClearKey StoreOp = "values.ClearKey"

	// Drafts and published revisions (#51). `pending.*` is the per-user
	// working state; `snapshots.*` is the published state, its lineage and
	// its payload — one aggregate because a revision, its resolved map and
	// its changed-key rows are written in one act and must never drift.
	StorePendingListForOwner              StoreOp = "pending.ListForOwner"
	StorePendingListForOwnerInEnvironment StoreOp = "pending.ListForOwnerInEnvironment"
	// StorePendingListForOwnerInEnvironmentPage is the MCP-bounded keyset draft
	// read (#629).
	StorePendingListForOwnerInEnvironmentPage StoreOp = "pending.ListForOwnerInEnvironmentPage"
	StorePendingListMarkers                   StoreOp = "pending.ListMarkers"
	StorePendingStage                         StoreOp = "pending.Stage"
	StorePendingListForReencrypt              StoreOp = "pending.ListForReencrypt"
	StorePendingReencrypt                     StoreOp = "pending.Reencrypt"
	StorePendingDiscard                       StoreOp = "pending.Discard"
	StorePendingDiscardEnvironment            StoreOp = "pending.DiscardEnvironment"
	StorePendingDiscardKey                    StoreOp = "pending.DiscardKey"
	// StorePendingCountForProjectExcludingCell is the per-project pending-cap
	// read taken during a stage: the project's pending total, less the cell
	// being staged (ops-spec §8, ≤100 pending versions per project).
	StorePendingCountForProjectExcludingCell StoreOp = "pending.CountForProjectExcludingCell"

	StoreSnapshotsLatest            StoreOp = "snapshots.Latest"
	StoreSnapshotsParameterContract StoreOp = "snapshots.ParameterContract"
	// StoreSnapshotsProjectRevisions is the project-scoped per-environment latest
	// revision behind the definitions plan/apply value-snapshot pin (#70).
	StoreSnapshotsProjectRevisions StoreOp = "snapshots.ProjectRevisions"
	StoreSnapshotsAtRevision       StoreOp = "snapshots.AtRevision"
	// StoreSnapshotsList is the whole-environment header read behind the pin
	// retention consequence; history surfaces page through ListPage instead.
	StoreSnapshotsList StoreOp = "snapshots.List"
	// StoreSnapshotsListPage is the bounded keyset revision-history read (#629):
	// the API, CLI and MCP history surfaces all page through it.
	StoreSnapshotsListPage         StoreOp = "snapshots.ListPage"
	StoreSnapshotsEntries          StoreOp = "snapshots.Entries"
	StoreSnapshotsListForReencrypt StoreOp = "snapshots.ListForReencrypt"
	StoreSnapshotsReencrypt        StoreOp = "snapshots.Reencrypt"
	StoreSnapshotsChanges          StoreOp = "snapshots.Changes"
	// StoreSnapshotsChangesInRange is the history page's lineage read: the
	// change rows of every revision on one page in one statement.
	StoreSnapshotsChangesInRange StoreOp = "snapshots.ChangesInRange"
	StoreSnapshotsInsert         StoreOp = "snapshots.Insert"
	StoreSnapshotsInsertEntry    StoreOp = "snapshots.InsertEntry"
	// StoreSnapshotsSecretValueOccurrenceIDsIn is the point membership read of
	// the sticky sensitivity lineage for a handful of named value entries.
	StoreSnapshotsSecretValueOccurrenceIDsIn  StoreOp = "snapshots.SecretValueOccurrenceIDsIn"
	StoreSnapshotsRecordSecretValueOccurrence StoreOp = "snapshots.RecordSecretValueOccurrence"
	StoreSnapshotsInsertChange                StoreOp = "snapshots.InsertChange"
	StoreSnapshotsDeleteEnvironment           StoreOp = "snapshots.DeleteEnvironment"

	StorePinsGetForWorkload    StoreOp = "pins.GetForWorkload"
	StorePinsList              StoreOp = "pins.List"
	StorePinsCountProject      StoreOp = "pins.CountProject"
	StorePinsInsert            StoreOp = "pins.Insert"
	StorePinsDelete            StoreOp = "pins.Delete"
	StorePinsDeleteEnvironment StoreOp = "pins.DeleteEnvironment"

	StoreDeliveryTargetsGet            StoreOp = "deliverytargets.Get"
	StoreDeliveryTargetsList           StoreOp = "deliverytargets.List"
	StoreDeliveryTargetsQuotaNotices   StoreOp = "deliverytargets.QuotaNotices"
	StoreDeliveryTargetsLastFetch      StoreOp = "deliverytargets.LastFetchAt"
	StoreDeliveryTargetsCountPrincipal StoreOp = "deliverytargets.CountForPrincipal"
	StoreDeliveryTargetsInsert         StoreOp = "deliverytargets.Insert"
	StoreDeliveryTargetsUpdate         StoreOp = "deliverytargets.Update"
	StoreDeliveryTargetsRecordRefusal  StoreOp = "deliverytargets.RecordRefusal"
	StoreDeliveryTargetsDelete         StoreOp = "deliverytargets.Delete"
	StoreDeliveryTargetsRecordQuota    StoreOp = "deliverytargets.RecordQuotaRefusal"
	// The hourly 30-day purge (ADR D6): scheduler authority only.
	StoreDeliveryTargetsSelectExpired StoreOp = "deliverytargets.SelectExpired"
	StoreDeliveryTargetsPurge         StoreOp = "deliverytargets.Purge"

	StoreFileTargetsList           StoreOp = "filetargets.List"
	StoreFileTargetsGet            StoreOp = "filetargets.Get"
	StoreFileTargetsKeys           StoreOp = "filetargets.Keys"
	StoreFileTargetsKeysForTargets StoreOp = "filetargets.KeysForTargets"
	StoreFileTargetsForPrincipal   StoreOp = "filetargets.ForPrincipal"
	StoreFileTargetsCreate         StoreOp = "filetargets.Create"
	StoreFileTargetsReplaceKeys    StoreOp = "filetargets.ReplaceKeys"
	StoreFileTargetsDelete         StoreOp = "filetargets.Delete"
	StoreFileTargetsRecordReport   StoreOp = "filetargets.RecordReport"

	StoreRetentionAuditPolicy    StoreOp = "retention.AuditPolicy"
	StoreRetentionSetAuditPolicy StoreOp = "retention.SetAuditPolicy"
	StoreRetentionExpiredAudit   StoreOp = "retention.ExpiredAuditUnits"
	StoreRetentionPruneAuditUnit StoreOp = "retention.PruneAuditUnit"
	StoreRetentionEligible       StoreOp = "retention.Eligible"
	StoreRetentionSnapshotLock   StoreOp = "retention.LockSnapshot"
	StoreRetentionMarkCollected  StoreOp = "retention.MarkCollected"
	StoreRetentionDeleteEntries  StoreOp = "retention.DeleteCollectedEntries"
	StoreRetentionLastSuccess    StoreOp = "retention.LastPruneSuccess"
	StoreRetentionSetLastSuccess StoreOp = "retention.SetLastPruneSuccess"
	StoreOpsDiagnosticsRead      StoreOp = "retention.Diagnostics"
	StoreEscrowVerificationWrite StoreOp = "retention.RecordEscrow"
	StoreReencryptSuccessWrite   StoreOp = "retention.RecordReencryptSuccess"

	// Disaster-recovery health row (#145, ops-spec section 11). Instance
	// operational state, no tenant chain: the scheduler's export and prune
	// jobs write it, the restore drill writes its verdict, and the audited
	// health read plus the /metrics scrape read it.
	StoreBackupStateGet              StoreOp = "backupstate.Get"
	StoreBackupStateSetExportSuccess StoreOp = "backupstate.SetExportSuccess"
	StoreBackupStateSetExportFailure StoreOp = "backupstate.SetExportFailure"
	StoreBackupStateSetPruneResult   StoreOp = "backupstate.SetPruneResult"
	StoreBackupStateSetDrill         StoreOp = "backupstate.SetDrill"
	// The restore drill's decrypt proof reads ONE stored secret cell,
	// ciphertext only, across the instance (#145). Opening it needs the
	// keyring the drill is handed separately; the read alone discloses nothing.
	StoreValuesSampleSecretEntry StoreOp = "values.SampleSecretEntry"

	// Per-project storage high-water (#185, ops-spec section 8 / section 141).
	// The two project-scoped byte sums are read at publish to refuse a project
	// already at the 4 GiB high-water; the two instance-scoped by-project sums
	// back the operator storage surface (doctor warn at 1 GiB, metric).
	StoreValuesPayloadBytesForProject      StoreOp = "values.PayloadBytesForProject"
	StoreSnapshotsPayloadBytesForProject   StoreOp = "snapshots.PayloadBytesForProject"
	StoreValuesInstancePayloadByProject    StoreOp = "values.InstancePayloadByProject"
	StoreSnapshotsInstancePayloadByProject StoreOp = "snapshots.InstancePayloadByProject"

	// Keyring persistence (#43). These carry no tenant chain: wrapped-key
	// rows are instance-scoped crypto material, and the scope a tier-3 key
	// belongs to is part of its AAD, not a tenant predicate.
	StoreKeysActiveMasterWrappers     StoreOp = "keys.ActiveMasterWrappers"
	StoreKeysActiveTier3              StoreOp = "keys.ActiveTier3"
	StoreKeysActiveTokenKeyForReceipt StoreOp = "keys.ActiveTokenKeyForReceipt"
	StoreKeysTier3Versions            StoreOp = "keys.Tier3Versions"
	StoreKeysAllOpenableTier3         StoreOp = "keys.AllOpenableTier3"
	// StoreKeysAssertActiveDEKVersion is the writer fence, invoked inside every
	// ciphertext-writing operation's transaction — a read (+ FOR SHARE lock on
	// postgres) of the sealed DEK version's state. It is in the store sets of the
	// operations that write ciphertext, not the boot set.
	StoreKeysAssertActiveDEKVersion     StoreOp = "keys.AssertActiveDEKVersion"
	StoreKeysAcquireHierarchyGeneration StoreOp = "keys.AcquireHierarchyGeneration"
	StoreKeysInsertMaster               StoreOp = "keys.InsertMaster"
	StoreKeysInsertTier3                StoreOp = "keys.InsertTier3"
	StoreKeysRotateTokenKey             StoreOp = "keys.RotateTokenKey"
	StoreKeysRotateScanningKey          StoreOp = "keys.RotateScanningKey"
	StoreKeysRotateDEK                  StoreOp = "keys.RotateDEK"
	StoreKeysRotateMasterKey            StoreOp = "keys.RotateMasterKey"
	StoreKeysRetireRetiringTier3        StoreOp = "keys.RetireRetiringTier3"

	// The instance-credential reencrypt surface (#75/#187), one ReencryptRepo.
	StoreReencryptListPasswordCreds        StoreOp = "reencrypt.ListPasswordCredsForReencrypt"
	StoreReencryptPasswordCred             StoreOp = "reencrypt.ReencryptPasswordCred"
	StoreReencryptListTotpCreds            StoreOp = "reencrypt.ListTotpCredsForReencrypt"
	StoreReencryptTotpCred                 StoreOp = "reencrypt.ReencryptTotpCred"
	StoreReencryptListRecoveryCodes        StoreOp = "reencrypt.ListRecoveryCodesForReencrypt"
	StoreReencryptRecoveryCodes            StoreOp = "reencrypt.ReencryptRecoveryCodes"
	StoreReencryptListOidcProviders        StoreOp = "reencrypt.ListOidcProvidersForReencrypt"
	StoreReencryptOidcProvider             StoreOp = "reencrypt.ReencryptOidcProvider"
	StoreReencryptListOauth2Providers      StoreOp = "reencrypt.ListOauth2ProvidersForReencrypt"
	StoreReencryptOauth2Provider           StoreOp = "reencrypt.ReencryptOauth2Provider"
	StoreReencryptListSelfConfigSeedInputs StoreOp = "reencrypt.ListSelfConfigSeedInputsForReencrypt"
	StoreReencryptSelfConfigSeedInput      StoreOp = "reencrypt.ReencryptSelfConfigSeedInput"
	StoreReencryptListSamlKeys             StoreOp = "reencrypt.ListSamlKeysForReencrypt"
	StoreReencryptSamlKey                  StoreOp = "reencrypt.ReencryptSamlKey"
	StoreReencryptListPairingInvites       StoreOp = "reencrypt.ListPairingInvitesForReencrypt"
	StoreReencryptPairingInvites           StoreOp = "reencrypt.ReencryptPairingInvites"
	StoreReencryptListPairedConnections    StoreOp = "reencrypt.ListPairedConnectionsForReencrypt"
	StoreReencryptPairedConnections        StoreOp = "reencrypt.ReencryptPairedConnections"
	StoreReencryptListOidcLifecycleSecrets StoreOp = "reencrypt.ListOidcLifecycleSecretsForReencrypt"
	StoreReencryptOidcLifecycleSecret      StoreOp = "reencrypt.ReencryptOidcLifecycleSecret"
	StoreReencryptListRemotes              StoreOp = "reencrypt.ListRemotesForReencrypt"
	StoreReencryptRemote                   StoreOp = "reencrypt.ReencryptRemote"
	StoreReencryptListPkiIssuers           StoreOp = "reencrypt.ListPkiIssuersForReencrypt"
	StoreReencryptPkiIssuer                StoreOp = "reencrypt.ReencryptPkiIssuer"
	StoreKeysAssertRootKeyEpoch            StoreOp = "keys.AssertRootKeyEpoch"
	StoreKeysRootRotatePrepare             StoreOp = "keys.RootKeyRotatePrepare"
	StoreKeysRootRotateFinalize            StoreOp = "keys.RootKeyRotateFinalize"
	StoreKeysInsertScopeGeneration         StoreOp = "keys.InsertScopeGeneration"
	StoreKeysCountProjectKeys              StoreOp = "keys.CountProjectKeys"
	StoreKeysDeleteUnusedProjectKeys       StoreOp = "keys.DeleteUnusedProjectKeys"

	// Secret-scanning dismissal rows (#74, secret-scanning ADR section 4). The
	// "keep as config" sticky-dismissal surface. Insert/Exists ride the
	// environment-scoped config-value write; DeleteByKey rides key deletion and
	// reclassification-to-secret; DeleteByProject rides project deletion;
	// DeleteAll rides `rotate-scanning-key` (instance-scoped, cross-tenant).
	StoreScanningDismissalsInsert          StoreOp = "scanningdismissals.Insert"
	StoreScanningDismissalsExists          StoreOp = "scanningdismissals.Exists"
	StoreScanningDismissalsDeleteByKey     StoreOp = "scanningdismissals.DeleteByKey"
	StoreScanningDismissalsDeleteByProject StoreOp = "scanningdismissals.DeleteByProject"
	StoreScanningDismissalsDeleteAll       StoreOp = "scanningdismissals.DeleteAll"

	// Personal values (#1235). The Own doors bind the owner from the proof;
	// Holders and DeleteMember name an owner but never return ciphertext.
	StorePersonalValuesPut          StoreOp = "personalvalues.Put"
	StorePersonalValuesGetOwn       StoreOp = "personalvalues.GetOwn"
	StorePersonalValuesListOwn      StoreOp = "personalvalues.ListOwn"
	StorePersonalValuesDeleteOwn    StoreOp = "personalvalues.DeleteOwn"
	StorePersonalValuesCountProject StoreOp = "personalvalues.CountProject"
	// The definitions plan reports how many personal values an environment
	// deletion removes.
	StorePersonalValuesCountEnvironment StoreOp = "personalvalues.CountForEnvironment"
	StorePersonalValuesHolders          StoreOp = "personalvalues.Holders"
	StorePersonalValuesDeleteMember     StoreOp = "personalvalues.DeleteMember"
	StorePersonalValuesCellsForKey      StoreOp = "personalvalues.CellsForKey"
	StorePersonalValuesDeleteForKey     StoreOp = "personalvalues.DeleteForKey"
	// DeleteForEnvironment also clears that environment's notices.
	StorePersonalValuesDeleteForEnv  StoreOp = "personalvalues.DeleteForEnvironment"
	StorePersonalValuesReencryptList StoreOp = "personalvalues.ListForReencrypt"
	StorePersonalValuesReencrypt     StoreOp = "personalvalues.Reencrypt"
	StorePersonalValueNoticesListOwn StoreOp = "personalvalues.NoticesOwn"
	StorePersonalValueNoticesDismiss StoreOp = "personalvalues.DismissNotice"
	StorePersonalValueNoticesForKey  StoreOp = "personalvalues.NoticesForKeyName"
	StorePersonalValueNoticesRecord  StoreOp = "personalvalues.RecordNotice"
	// Matrix counts and the offboarding report (#1235): counts, key names,
	// environment ids and timestamps, never a value or an audit payload.
	StorePersonalReportCounts     StoreOp = "personalreport.Counts"
	StorePersonalReportReceipts   StoreOp = "personalreport.Receipts"
	StorePersonalReportKeyChanges StoreOp = "personalreport.KeyChanges"
	StorePersonalReportEvidence   StoreOp = "personalreport.Evidence"
	StorePersonalReportMemberSeen StoreOp = "personalreport.MemberSeen"
	StorePersonalReportHeldInOrg  StoreOp = "personalreport.HeldInOrg"
	// The retention sweep (scheduler): an installation-wide metadata page, then
	// tenant-scoped suspend/resume and expiry deletes per row.
	StorePersonalValuesRetentionList   StoreOp = "personalvalues.RetentionPage"
	StorePersonalValuesRetentionMark   StoreOp = "personalvalues.MarkSuspended"
	StorePersonalValuesRetentionDelete StoreOp = "personalvalues.DeleteExpired"
	// The forbidden_in cascade: one key's personal values in one environment.
	StorePersonalValuesDeleteForKeyInEnv StoreOp = "personalvalues.DeleteForKeyInEnvironment"

	// Secret-change approvals (#151). The policy-bound review-and-merge engine's
	// store doors. Policy CRUD and its child approver/bypasser sets are
	// project-scoped; requests and votes are environment-scoped. The two
	// expiry-sweep doors are cross-tenant and ride scheduler authority.
	StoreApprovalPolicyInsert        StoreOp = "approvals.InsertPolicy"
	StoreApprovalPolicyGet           StoreOp = "approvals.GetPolicy"
	StoreApprovalPolicyCovering      StoreOp = "approvals.CoveringPolicy"
	StoreApprovalPolicyList          StoreOp = "approvals.ListPolicies"
	StoreApprovalPolicyUpdate        StoreOp = "approvals.UpdatePolicy"
	StoreApprovalPolicyDelete        StoreOp = "approvals.DeletePolicy"
	StoreApprovalApproverInsert      StoreOp = "approvals.InsertApprover"
	StoreApprovalApproverList        StoreOp = "approvals.ListApprovers"
	StoreApprovalApproverClear       StoreOp = "approvals.ClearApprovers"
	StoreApprovalBypasserInsert      StoreOp = "approvals.InsertBypasser"
	StoreApprovalBypasserList        StoreOp = "approvals.ListBypassers"
	StoreApprovalBypasserClear       StoreOp = "approvals.ClearBypassers"
	StoreApprovalBypasserGet         StoreOp = "approvals.IsBypasser"
	StoreApprovalRequestInsert       StoreOp = "approvals.InsertRequest"
	StoreApprovalRequestGet          StoreOp = "approvals.GetRequest"
	StoreApprovalRequestList         StoreOp = "approvals.ListRequests"
	StoreApprovalRequestUpdateState  StoreOp = "approvals.UpdateRequestState"
	StoreApprovalRequestSelectExpiry StoreOp = "approvals.SelectExpired"
	StoreApprovalRequestMarkExpired  StoreOp = "approvals.MarkExpired"
	StoreApprovalRequestCounts       StoreOp = "approvals.OperationalCounts"
	StoreApprovalVoteInsert          StoreOp = "approvals.InsertVote"
	StoreApprovalVoteGet             StoreOp = "approvals.GetVote"
	StoreApprovalVoteList            StoreOp = "approvals.ListVotes"

	// Approval-mediated temporary access (#152). Policy CRUD and its child
	// sets are project-scoped; requests and votes are environment-scoped. The
	// sweep and metric doors are cross-tenant and ride scheduler authority. The
	// time-bound grant rows are NOT here: they are on the resolution surface.
	StoreAccessPolicyInsert       StoreOp = "access.InsertPolicy"
	StoreAccessPolicyGet          StoreOp = "access.GetPolicy"
	StoreAccessPolicyCovering     StoreOp = "access.CoveringPolicy"
	StoreAccessPolicyRead         StoreOp = "access.ReadPolicy"
	StoreAccessPolicyReadCovering StoreOp = "access.ReadCoveringPolicy"
	StoreAccessPolicyList         StoreOp = "access.ListPolicies"
	StoreAccessPolicyUpdate       StoreOp = "access.UpdatePolicy"
	StoreAccessPolicyDelete       StoreOp = "access.DeletePolicy"
	StoreAccessApproverInsert     StoreOp = "access.InsertApprover"
	StoreAccessApproverList       StoreOp = "access.ListApprovers"
	StoreAccessApproverClear      StoreOp = "access.ClearApprovers"
	StoreAccessBypasserInsert     StoreOp = "access.InsertBypasser"
	StoreAccessBypasserList       StoreOp = "access.ListBypassers"
	StoreAccessBypasserClear      StoreOp = "access.ClearBypassers"
	StoreAccessBypasserGet        StoreOp = "access.IsBypasser"
	StoreAccessRequestInsert      StoreOp = "access.InsertRequest"
	StoreAccessRequestGet         StoreOp = "access.GetRequest"
	StoreAccessRequestList        StoreOp = "access.ListRequests"
	StoreAccessRequestActiveInOrg StoreOp = "access.ActiveRequestsInOrg"
	StoreAccessRequestGrant       StoreOp = "access.GrantRequest"
	StoreAccessRequestResolve     StoreOp = "access.ResolveRequest"
	StoreAccessRequestSelectDue   StoreOp = "access.SelectDue"
	StoreAccessRequestMarkExpired StoreOp = "access.MarkExpired"
	StoreAccessRequestCounts      StoreOp = "access.OperationalCounts"
	StoreAccessVoteInsert         StoreOp = "access.InsertVote"
	StoreAccessVoteGet            StoreOp = "access.GetVote"
	StoreAccessVoteList           StoreOp = "access.ListVotes"
	StoreAccessVoteListBatch      StoreOp = "access.ListVotesForRequests"

	// Audit trails (#45). INSERT and SELECT only — the append-only invariant
	// lives at the query layer; these are the only store doors to it. The
	// denial writer does NOT pass through these: it is the authorization
	// package's own enumerated write path (audit-model ADR amendment part 4)
	// and runs with no proof to verify.
	// Multi-instance, the VIEWING side (#71). These are class=instance rows —
	// instance-scope configuration and foreign structure at rest — so unlike
	// the connection tables they ride the proof-gated repositories and need
	// registry entries. Reaching the sealed credential is its own StoreOp so
	// that an operation licensed to LIST remotes is not thereby licensed to
	// present one.
	StoreRemotesCreate    StoreOp = "remotes.Create"
	StoreRemotesList      StoreOp = "remotes.List"
	StoreRemotesGet       StoreOp = "remotes.Get"
	StoreRemotesGetByName StoreOp = "remotes.GetByName"
	StoreRemotesCount     StoreOp = "remotes.Count"
	StoreRemotesRename    StoreOp = "remotes.Rename"
	StoreRemotesDelete    StoreOp = "remotes.Delete"
	StoreRemotesSealed    StoreOp = "remotes.SealedCredential"
	StoreRemotesKind      StoreOp = "remotes.RecordConnectionKind"

	StoreRemoteSnapshotsList  StoreOp = "remotes.Snapshots"
	StoreRemoteSnapshotsGet   StoreOp = "remotes.Snapshot"
	StoreRemoteSnapshotsWrite StoreOp = "remotes.WriteSnapshot"
	StoreRemoteSnapshotsFail  StoreOp = "remotes.RecordFetchFailure"

	StoreAuditTenantInsert       StoreOp = "audit.InsertTenant"
	StoreAuditInstanceInsert     StoreOp = "audit.InsertInstance"
	StoreAuditClaimOfflineRecord StoreOp = "audit.ClaimOfflineRecord"
	StoreAuditTenantPage         StoreOp = "audit.PageTenant"
	StoreAuditInstancePage       StoreOp = "audit.PageInstance"
	StoreAuditTenantMaxSeq       StoreOp = "audit.MaxTenantSeq"
	StoreAuditInstanceMaxSeq     StoreOp = "audit.MaxInstanceSeq"

	// SCIM provisioning (#73). One StoreOp per method on store.SCIMRepo, as
	// invariant 6 requires: the registry is reflected against the repository
	// bundle, so a method without a row here — or a row here without a method —
	// fails the build. Grouping several methods behind one coarse op would have
	// been shorter and would have let an operation authorized to read the
	// directory write it.
	StoreSCIMLockBinding StoreOp = "scim.LockBinding"

	StoreSCIMCreateCredential StoreOp = "scim.CreateCredential"
	StoreSCIMCredential       StoreOp = "scim.Credential"
	// Incident confirmation: one credential of the org by id, any binding.
	StoreSCIMCredentialInOrg             StoreOp = "scim.CredentialInOrg"
	StoreSCIMCredentials                 StoreOp = "scim.Credentials"
	StoreSCIMRevokeCredential            StoreOp = "scim.RevokeCredential"
	StoreSCIMRevokeCredentialsForBinding StoreOp = "scim.RevokeCredentialsForBinding"
	StoreSCIMDeleteCredentialsForBinding StoreOp = "scim.DeleteCredentialsForBinding"

	StoreSCIMCreateBinding StoreOp = "scim.CreateBinding"
	StoreSCIMBinding       StoreOp = "scim.Binding"
	StoreSCIMBindings      StoreOp = "scim.Bindings"
	StoreSCIMTouchBinding  StoreOp = "scim.TouchBinding"
	StoreSCIMDeleteBinding StoreOp = "scim.DeleteBinding"
	// StoreSCIMRetireConnection removes a binding's provisioning connection,
	// scoped by the proof's org AND the binding row that owns it.
	StoreSCIMRetireConnection StoreOp = "scim.RetireConnectionPrincipal"

	StoreSCIMCreateMapping            StoreOp = "scim.CreateMapping"
	StoreSCIMMapping                  StoreOp = "scim.Mapping"
	StoreSCIMMappings                 StoreOp = "scim.Mappings"
	StoreSCIMMappingsForGroup         StoreOp = "scim.MappingsForGroup"
	StoreSCIMSetMappingInert          StoreOp = "scim.SetMappingInert"
	StoreSCIMUpdateMappingTemplate    StoreOp = "scim.UpdateMappingTemplate"
	StoreSCIMDeleteMapping            StoreOp = "scim.DeleteMapping"
	StoreSCIMDeleteMappingsForBinding StoreOp = "scim.DeleteMappingsForBinding"

	StoreSCIMCreateUser            StoreOp = "scim.CreateUser"
	StoreSCIMUser                  StoreOp = "scim.User"
	StoreSCIMUsersByID             StoreOp = "scim.UsersByID"
	StoreSCIMUserByUserName        StoreOp = "scim.UserByUserName"
	StoreSCIMPageUsers             StoreOp = "scim.PageUsers"
	StoreSCIMUserBySubject         StoreOp = "scim.UserBySubject"
	StoreSCIMUserByAccount         StoreOp = "scim.UserByAccount"
	StoreSCIMUsers                 StoreOp = "scim.Users"
	StoreSCIMUpdateUser            StoreOp = "scim.UpdateUser"
	StoreSCIMDeleteUser            StoreOp = "scim.DeleteUser"
	StoreSCIMDeleteUsersForBinding StoreOp = "scim.DeleteUsersForBinding"

	StoreSCIMCreateGroup            StoreOp = "scim.CreateGroup"
	StoreSCIMGroup                  StoreOp = "scim.Group"
	StoreSCIMPageGroups             StoreOp = "scim.PageGroups"
	StoreSCIMGroups                 StoreOp = "scim.Groups"
	StoreSCIMUpdateGroup            StoreOp = "scim.UpdateGroup"
	StoreSCIMDeleteGroup            StoreOp = "scim.DeleteGroup"
	StoreSCIMDeleteGroupsForBinding StoreOp = "scim.DeleteGroupsForBinding"

	StoreSCIMAddGroupMember               StoreOp = "scim.AddGroupMember"
	StoreSCIMGroupMembers                 StoreOp = "scim.GroupMembers"
	StoreSCIMMembershipsForUser           StoreOp = "scim.MembershipsForUser"
	StoreSCIMRemoveGroupMember            StoreOp = "scim.RemoveGroupMember"
	StoreSCIMClearGroupMembers            StoreOp = "scim.ClearGroupMembers"
	StoreSCIMRemoveMembershipsForUser     StoreOp = "scim.RemoveMembershipsForUser"
	StoreSCIMDeleteGroupMembersForBinding StoreOp = "scim.DeleteGroupMembersForBinding"

	StoreSCIMEnterAttention            StoreOp = "scim.EnterAttention"
	StoreSCIMAttention                 StoreOp = "scim.Attention"
	StoreSCIMClearAttention            StoreOp = "scim.ClearAttention"
	StoreSCIMDeleteAttentionForBinding StoreOp = "scim.DeleteAttentionForBinding"
)

// readOnlyStoreOps pins which store operations mutate nothing — the
// machine-checked half of the `audited: none` permit rule (audit-model ADR
// CI invariant 2): an operation may skip audit mapping only when every store
// op it can invoke is in this set. A wrongly listed op is caught by review
// of this pinned table, exactly like the formula pins.
var readOnlyStoreOps = map[StoreOp]bool{
	StorePersonalValuesGetOwn:           true,
	StorePersonalValuesListOwn:          true,
	StorePersonalValuesCountProject:     true,
	StorePersonalValuesCountEnvironment: true,
	StorePersonalValuesHolders:          true,
	StorePersonalValuesCellsForKey:      true,
	StorePersonalValuesReencryptList:    true,
	StorePersonalValueNoticesListOwn:    true,
	StorePersonalValueNoticesForKey:     true,
	StoreOrgsGet:                        true,
	StorePersonalReportCounts:           true,
	StorePersonalReportReceipts:         true,
	StorePersonalReportKeyChanges:       true,
	StorePersonalReportEvidence:         true,
	StorePersonalReportMemberSeen:       true,
	StorePersonalReportHeldInOrg:        true,
	StoreOrgsList:                       true,
	StoreOrgsListIDs:                    true,
	StoreOrgsCount:                      true,
	StorePersonalValuesRetentionList:    true,
	StoreCataloguePersonalRequiredList:  true,
	// Lease inspect is a bare-read (`read@env`), so its two reads are pinned
	// read-only for the auditedNone check (#147).
	StoreDynamicLeasesGet:  true,
	StoreDynamicLeasesList: true,
	// Rotation inspect is a bare-read (`read@env`) (#148).
	StoreRotationsGet:           true,
	StoreRotationsList:          true,
	StoreRotationsSummarize:     true,
	StoreRotationsCountOpenRuns: true,
	StoreRotationsListRuns:      true,
	// The incident placement probes answer one count (#1039).
	StoreDynamicLeaseExistsInInstance:   true,
	StoreAdaptersTargetExistsInInstance: true,
	StoreRotationsExistsInInstance:      true,
	StoreSCIMCredentialInOrg:            true,
	// SSH reads of public trust material and certificate metadata (#155).
	StoreSSHGetCA:            true,
	StoreSSHListCAs:          true,
	StoreSSHRevokedSerials:   true,
	StoreSSHGetProfile:       true,
	StoreSSHListProfiles:     true,
	StoreSSHGetCertificate:   true,
	StoreSSHListCertificates: true,
	// Transit key inspection is a bare-read (`read@env`) of metadata only (#156).
	StoreTransitKeysList:          true,
	StoreTransitKeysGet:           true,
	StoreTransitVersionsList:      true,
	StoreTransitCallersList:       true,
	StoreProjectsGet:              true,
	StoreProjectsGetIdentityImage: true,
	StoreProjectsGetCapacity:      true,
	StoreProjectsList:             true,
	StoreProjectsListIDs:          true,
	StoreProjectsListAll:          true,
	// Private PKI (#154) public reads. Sealed CA key reads remain excluded:
	// in-process signing still requires an audited operation.
	StorePKIIssuersList: true, StorePKIIssuersGet: true,
	StorePKIIssuersPublic: true, StorePKIIssuersActivePublic: true,
	StorePKIProfilesList: true, StorePKIProfilesGet: true, StorePKIProfilesBound: true,
	StorePKIProfilesBoundList: true, StorePKIBindingsList: true, StorePKIBindingsListAll: true, StorePKICertificatesGet: true,
	StorePKICertificatesList: true, StorePKICertificatesCountLive: true, StorePKICertificatesRevokedEntries: true,
	// The definitions-settings read is `read@project`, audited-none; its only
	// non-project store op is the latest-applied-plan lookup (#70).
	StoreDefinitionsLatestAppliedPlan: true,
	StoreRemotesList:                  true,
	StoreRemotesGet:                   true,
	StoreRemotesGetByName:             true,
	StoreRemotesCount:                 true,
	StoreRemoteSnapshotsList:          true,
	StoreRemoteSnapshotsGet:           true,
	// StoreRemotesSealed is deliberately ABSENT even though it mutates
	// nothing. This set's only job is to license `audited: none`, and reading a
	// stored credential is not something an unaudited operation may do — the
	// fetch that presents it rides remote.list/show, which carry their own
	// events.
	StoreEnvironmentsGet:                      true,
	StoreEnvironmentParametersGet:             true,
	StoreEnvironmentsList:                     true,
	StoreEnvironmentsListPage:                 true,
	StoreEnvironmentsCount:                    true,
	StoreEnvironmentsNextOrder:                true,
	StoreFoldersGet:                           true,
	StoreFoldersList:                          true,
	StoreEnvironmentsGetSettings:              true,
	StoreCatalogueGet:                         true,
	StoreCatalogueList:                        true,
	StoreCatalogueDeprecatedIDs:               true,
	StoreCatalogueListPage:                    true,
	StoreCatalogueListByID:                    true,
	StoreCataloguePresenceForKeys:             true,
	StoreCatalogueCount:                       true,
	StoreAdaptersTarget:                       true,
	StoreAdaptersGet:                          true,
	StoreAdaptersConfiguration:                true,
	StoreAdaptersList:                         true,
	StoreAdaptersListTargets:                  true,
	StoreAdaptersTargetKeyIDs:                 true,
	StoreAdaptersTargetKeys:                   true,
	StoreAdaptersHealthCounts:                 true,
	StoreAdaptersMapping:                      true,
	StoreAdaptersPlanMaterial:                 true,
	StoreAdaptersTargetEnvironments:           true,
	StoreAdaptersEnvironments:                 true,
	StoreAdaptersConflicts:                    true,
	StoreAdaptersMove:                         true,
	StoreAdaptersListOpenMoves:                true,
	StoreAdaptersListScrubs:                   true,
	StoreAdaptersListOrphanedMoves:            true,
	StoreCatalogueGroupGet:                    true,
	StoreCatalogueGroupList:                   true,
	StoreCatalogueGroupCount:                  true,
	StoreCataloguePresenceList:                true,
	StoreCatalogueRevisionGet:                 true,
	StoreKeysActiveMasterWrappers:             true,
	StoreKeysActiveTier3:                      true,
	StoreKeysActiveTokenKeyForReceipt:         true,
	StoreKeysCountProjectKeys:                 true,
	StoreKeysTier3Versions:                    true,
	StoreKeysAllOpenableTier3:                 true,
	StoreKeysAssertActiveDEKVersion:           true,
	StoreValuesListForReencrypt:               true,
	StoreSnapshotsListForReencrypt:            true,
	StorePendingListForReencrypt:              true,
	StoreAdaptersListForReencrypt:             true,
	StoreAdaptersListMovesForReencrypt:        true,
	StoreReencryptListPasswordCreds:           true,
	StoreReencryptListTotpCreds:               true,
	StoreReencryptListRecoveryCodes:           true,
	StoreReencryptListOidcProviders:           true,
	StoreReencryptListOauth2Providers:         true,
	StoreReencryptListSamlKeys:                true,
	StoreReencryptListPairingInvites:          true,
	StoreReencryptListPairedConnections:       true,
	StoreReencryptListRemotes:                 true,
	StoreReencryptListPkiIssuers:              true,
	StoreAuditTenantPage:                      true,
	StoreAuditInstancePage:                    true,
	StoreAuditTenantMaxSeq:                    true,
	StoreAuditInstanceMaxSeq:                  true,
	StoreValuesGet:                            true,
	StoreValuesList:                           true,
	StoreValuesListForKeys:                    true,
	StoreValuesEnvironmentsWithValue:          true,
	StorePendingListForOwner:                  true,
	StorePendingListForOwnerInEnvironment:     true,
	StorePendingListForOwnerInEnvironmentPage: true,
	StorePendingListMarkers:                   true,
	StorePendingCountForProjectExcludingCell:  true,
	StoreValuesInstancePayloadByProject:       true,
	StoreSnapshotsInstancePayloadByProject:    true,
	StoreValuesSampleSecretEntry:              true,
	StoreBackupStateGet:                       true,
	StoreSnapshotsLatest:                      true,
	StoreSnapshotsAtRevision:                  true,
	StoreSnapshotsList:                        true,
	StoreSnapshotsListPage:                    true,
	StoreSnapshotsEntries:                     true,
	StoreSnapshotsParameterContract:           true,
	StoreSnapshotsSecretValueOccurrenceIDsIn:  true,
	StoreSnapshotsChanges:                     true,
	StoreSnapshotsChangesInRange:              true,
	StorePinsGetForWorkload:                   true,
	StorePinsList:                             true,
	StoreDeliveryTargetsGet:                   true,
	StoreDeliveryTargetsList:                  true,
	StoreDeliveryTargetsQuotaNotices:          true,
	StoreDeliveryTargetsLastFetch:             true,
	StoreDeliveryTargetsCountPrincipal:        true,
	StoreFileTargetsList:                      true,
	StoreFileTargetsGet:                       true,
	StoreFileTargetsKeys:                      true,
	StoreFileTargetsKeysForTargets:            true,
	StoreFileTargetsForPrincipal:              true,
	// Secret-change approvals (#151): the read-only doors, licensed on the
	// audited-none request-read operation and the scheduler expiry read.
	StoreApprovalPolicyGet:           true,
	StoreApprovalPolicyList:          true,
	StoreApprovalPolicyCovering:      true,
	StoreApprovalApproverList:        true,
	StoreApprovalBypasserList:        true,
	StoreApprovalBypasserGet:         true,
	StoreApprovalRequestGet:          true,
	StoreApprovalRequestList:         true,
	StoreApprovalVoteList:            true,
	StoreApprovalRequestSelectExpiry: true,
	StoreApprovalRequestCounts:       true,
	StoreSCIMUserByAccount:           true,
	StoreSCIMMembershipsForUser:      true,
	// Approval-mediated temporary access (#152): the read-only doors.
	StoreAccessPolicyGet:          true,
	StoreAccessPolicyList:         true,
	StoreAccessPolicyCovering:     true,
	StoreAccessPolicyRead:         true,
	StoreAccessPolicyReadCovering: true,
	StoreAccessApproverList:       true,
	StoreAccessBypasserList:       true,
	StoreAccessBypasserGet:        true,
	StoreAccessRequestGet:         true,
	StoreAccessRequestList:        true,
	StoreAccessRequestActiveInOrg: true,
	StoreAccessVoteGet:            true,
	StoreAccessVoteList:           true,
	StoreAccessVoteListBatch:      true,
	StoreAccessRequestSelectDue:   true,
	StoreAccessRequestCounts:      true,
}

// bootKeyringOps is boot's closed operation set: the keyring surface the
// tenant-isolation ADR names verbatim ("boot to its pragma/keyring checks"),
// plus one instance audit insert for config_rollout.authority_compat. The keyring
// reaches the store under a SystemProof minted at SiteBoot, not under an
// ambient exemption. Widening this set reopens the ADR (invariant 11).
var bootKeyringOps = map[StoreOp]bool{
	StoreKeysActiveMasterWrappers:       true,
	StoreKeysActiveTier3:                true,
	StoreKeysTier3Versions:              true,
	StoreKeysAllOpenableTier3:           true,
	StoreKeysAcquireHierarchyGeneration: true,
	StoreKeysInsertMaster:               true,
	StoreKeysInsertTier3:                true,
	StoreKeysInsertScopeGeneration:      true,
	// The one boot audit row: config_rollout.authority_compat (tenant-isolation
	// amendment 2026-12-04). systemSiteEvents confines it to that type.
	StoreAuditInstanceInsert: true,
}

// Class is the probe classification (tenant-isolation ADR § enforcement
// machinery): every operation carries exactly one, and each class has its
// own probe contract. Classification is the completeness mechanism.
type Class int

const (
	// ClassTenant: cross-tenant probes, uniform nonexistent response.
	ClassTenant Class = iota
	// ClassInstance: probed for grant refusal, not tenancy.
	ClassInstance
	// ClassUnauthenticated: pre-auth contracts (enumeration uniformity), and
	// self-service routes whose authority is the session itself (#1863).
	ClassUnauthenticated
	// ClassSystem: no network route may exist; local-authority preconditions.
	ClassSystem
	// ClassDynamic: the service chooses the required authority from the target.
	// Human-session only; a foreign-org target answers byte-identically to a
	// nonexistent one, and every dynamic route has a probe.
	ClassDynamic
)

// Atom is one conjunct of an authorization formula: the principal must hold
// Cap at the resolved chain truncated to level At, or at any scope above it
// (grants inherit downward; permission-model ADR § scope lattice).
type Atom struct {
	Cap domain.Capability
	At  domain.Level
}

// Formula is a conjunction of atoms over dynamically resolved scopes.
type Formula []Atom

// opSpec is one operation registry row.
type opSpec struct {
	class    Class
	level    domain.Level // tenant ops: the depth the request must address
	formula  Formula
	storeOps map[StoreOp]bool
	// destructive marks an operation that can destroy or overwrite state
	// rather than only add to it. The MCP surface advertises it as
	// destructiveHint; a dry run such as value.validate is not destructive
	// even though it writes an audit event.
	destructive bool
	// postGrantForbidden records a dynamic refusal that is evaluated only
	// after the static formula succeeds. Adapter configure/credential/adopt/
	// sync then evaluate the full affected environment set and its bound
	// reauthentication windows; failure is a reachable, non-enumerating 403.
	postGrantForbidden bool

	// events maps the operation to the audit event type(s) it emits. Exactly one
	// audit disposition holds per row: events, auditedNone, or reviewExempt.
	// auditedNone declares a proof-scoped pure read whose result the trail would
	// only duplicate; it is default-deny (audit-model ADR CI invariant 2), the
	// completeness invariant permitting it only for tenant-class, non-empty
	// read-only formulas mutating nothing. reviewExempt marks the handful of rows
	// the ADR exempts by name (definitions.plan.get, scim-discovery.read): they
	// emit no event yet fail the audited-none permit rule, so the completeness
	// invariant pins them in testdata/audited_exemptions.json. The marker makes
	// that reviewed disposition explicit in the row rather than implicit in the
	// absence of the other two.
	events       []audit.EventType
	auditedNone  bool
	reviewExempt bool
}

// Registry is the validated, immutable operation registry. newRegistry is the
// only way to build one, and mustNewRegistry installs it at package init, so a
// malformed policy table aborts initialization instead of surfacing later as a
// runtime authorization anomaly. Production lookups read this, never the raw
// table.
type Registry struct {
	ops map[Operation]opSpec
}

// authorizationSpec is the read-only portion needed to mint a proof. Its only
// mutable field is defensively copied by authorizationSpec(), so a caller
// cannot alter the installed registry after validation.
type authorizationSpec struct {
	class   Class
	level   domain.Level
	formula Formula
}

func (r *Registry) authorizationSpec(op Operation) (authorizationSpec, bool) {
	spec, ok := r.ops[op]
	if !ok {
		return authorizationSpec{}, false
	}
	return authorizationSpec{
		class:   spec.class,
		level:   spec.level,
		formula: append(Formula(nil), spec.formula...),
	}, true
}

// permitsStoreOp keeps the mutable store-op set inside Registry. Unknown
// operations and store ops both return false, preserving fail-closed lookups.
func (r *Registry) permitsStoreOp(operation Operation, storeOp StoreOp) bool {
	spec, ok := r.ops[operation]
	return ok && spec.storeOps[storeOp]
}

// permitsEvent keeps the mutable event slice inside Registry. Unknown
// operations and events both return false.
func (r *Registry) permitsEvent(operation Operation, event audit.EventType) bool {
	spec, ok := r.ops[operation]
	return ok && slices.Contains(spec.events, event)
}

// registrableClasses is the set of classes an operation registry row may carry.
// Production mints only tenant- and instance-class operations; the
// unauthenticated, system, dynamic and stub classes are wire/verb classifications
// (classify.go), never operation rows, so a row bearing one is a registry
// programming error.
var registrableClasses = map[Class]bool{
	ClassTenant:   true,
	ClassInstance: true,
}

// tenantLevel reports whether l is a chain depth a tenant operation may address.
func tenantLevel(l domain.Level) bool {
	return l == domain.LevelOrg || l == domain.LevelProject || l == domain.LevelEnv
}

// validLevel reports whether l is one of the four scope depths.
func validLevel(l domain.Level) bool {
	return l == domain.LevelNone || tenantLevel(l)
}

// validateSpec enforces every in-package registry invariant for one row.
func validateSpec(op Operation, spec opSpec) error {
	if !registrableClasses[spec.class] {
		return fmt.Errorf("authz registry: operation %q has unregisterable class %d", op, spec.class)
	}
	// Class/level pairing: a tenant operation addresses one of the three tenant
	// depths; an instance operation addresses no tenant object, so its level is
	// none.
	switch spec.class {
	case ClassTenant:
		if !tenantLevel(spec.level) {
			return fmt.Errorf("authz registry: tenant operation %q has non-tenant level %d", op, spec.level)
		}
	case ClassInstance:
		if spec.level != domain.LevelNone {
			return fmt.Errorf("authz registry: instance operation %q must address level none, has %d", op, spec.level)
		}
	}
	// Deny-by-default: no formula, no operation.
	if len(spec.formula) == 0 {
		return fmt.Errorf("authz registry: operation %q has an empty formula", op)
	}
	for _, atom := range spec.formula {
		if !domain.IsCapability(atom.Cap) {
			return fmt.Errorf("authz registry: operation %q names unknown capability %q", op, atom.Cap)
		}
		if !validLevel(atom.At) {
			return fmt.Errorf("authz registry: operation %q has an atom at invalid level %d", op, atom.At)
		}
		// An atom cannot sit deeper than the capability's own deepest grantable
		// level or the chain the operation addresses. Instance operations address
		// LevelNone, so this also keeps every InstanceProof formula instance-scoped.
		if deepest, _ := domain.DeepestLevel(atom.Cap); atom.At > deepest && !allowsEnvironmentDefinitionsAtom(op, atom) {
			return fmt.Errorf("authz registry: operation %q has capability %q at level %d deeper than its deepest %d", op, atom.Cap, atom.At, deepest)
		}
		if atom.At > spec.level {
			return fmt.Errorf("authz registry: operation %q (depth %d) has an atom at deeper level %d", op, spec.level, atom.At)
		}
	}
	// Store ops: presence in the map must mean licensed (no `false` entries).
	// That every named StoreOp is a real store method is invariant 6's
	// reflection cross-check (internal/isolation), which needs internal/store
	// this package must not import.
	for so, licensed := range spec.storeOps {
		if !licensed {
			return fmt.Errorf("authz registry: operation %q has a false store-op entry %q — presence must mean licensed", op, so)
		}
	}
	if err := validateAuditDisposition(op, spec); err != nil {
		return err
	}
	return nil
}

// allowsEnvironmentDefinitionsAtom keeps the selected-environment exception
// limited to schema publication and initial value drafts.
func allowsEnvironmentDefinitionsAtom(op Operation, atom Atom) bool {
	return atom.Cap == domain.CapDefinitionsEdit && atom.At == domain.LevelEnv &&
		(op == OpKeySchemaPublishValues || op == OpValueInitialize)
}

// validateAuditDisposition requires exactly one audit disposition — events,
// auditedNone, or reviewExempt — and enforces the shape rules that go with each.
func validateAuditDisposition(op Operation, spec opSpec) error {
	n := 0
	if len(spec.events) > 0 {
		n++
	}
	if spec.auditedNone {
		n++
	}
	if spec.reviewExempt {
		n++
	}
	if n != 1 {
		return fmt.Errorf("authz registry: operation %q must carry exactly one audit disposition (events, audited-none, or reviewed exemption), has %d", op, n)
	}
	if spec.reviewExempt && op != OpDefinitionsPlanGet && op != OpSCIMDiscovery && op != OpProjectCapacityRead {
		return fmt.Errorf("authz registry: operation %q claims an unreviewed audit exemption", op)
	}
	// Each declared event must be a non-empty, registered type, and no type may
	// be declared twice. Registration is the closed audit registry (audit.Spec).
	seen := map[audit.EventType]bool{}
	for _, et := range spec.events {
		if et == "" {
			return fmt.Errorf("authz registry: operation %q declares an empty audit event type", op)
		}
		if _, ok := audit.Spec(et); !ok {
			return fmt.Errorf("authz registry: operation %q declares unregistered audit event %q", op, et)
		}
		if seen[et] {
			return fmt.Errorf("authz registry: operation %q declares duplicate audit event %q", op, et)
		}
		seen[et] = true
	}
	// audited-none only under the default-deny permit rule: tenant class, a
	// non-empty read-only conjunction, mutating nothing.
	if spec.auditedNone {
		if spec.class != ClassTenant {
			return fmt.Errorf("authz registry: operation %q is audited-none on a non-tenant class", op)
		}
		for _, atom := range spec.formula {
			if atom.Cap != domain.CapRead {
				return fmt.Errorf("authz registry: operation %q is audited-none with a non-read atom %q", op, atom.Cap)
			}
		}
		for so := range spec.storeOps {
			if !readOnlyStoreOps[so] {
				return fmt.Errorf("authz registry: operation %q is audited-none but mutates through %q", op, so)
			}
		}
	}
	return nil
}

// cloneSpec deep-copies the mutable fields of a spec so the immutable registry
// shares no slice or map with operationTable or a caller's fixture: a later
// mutation of the source cannot reach through into an installed row.
func cloneSpec(spec opSpec) opSpec {
	out := spec
	out.formula = append(Formula(nil), spec.formula...)
	out.events = append([]audit.EventType(nil), spec.events...)
	if spec.storeOps != nil {
		out.storeOps = make(map[StoreOp]bool, len(spec.storeOps))
		for so, v := range spec.storeOps {
			out.storeOps[so] = v
		}
	}
	return out
}

// newRegistry validates the policy table and returns the immutable registry.
// Adding an operation therefore meets every invariant here, in one place. Key
// uniqueness is enforced one step earlier: operationTable is a map literal, so
// the compiler rejects a duplicate operation key.
func newRegistry(table map[Operation]opSpec) (*Registry, error) {
	ops := make(map[Operation]opSpec, len(table))
	for op, spec := range table {
		if op == "" {
			return nil, fmt.Errorf("authz registry: empty operation key")
		}
		if err := validateSpec(op, spec); err != nil {
			return nil, err
		}
		ops[op] = cloneSpec(spec)
	}
	return &Registry{ops: ops}, nil
}

func mustNewRegistry(table map[Operation]opSpec) *Registry {
	r, err := newRegistry(table)
	if err != nil {
		panic(err)
	}
	return r
}

// registry is the one installed operation registry. A validation failure here
// aborts package initialization, so no importer can wire up an invalid registry.
var registry = mustNewRegistry(operationTable)

// operationTable is the reviewable operation policy table. Every formula is
// built from capability atoms the permission-model ADR already fixes — this
// ticket adds no atom and invents no capability. Registry completeness is
// invariant 6. The table is never read directly: newRegistry validates it into
// the immutable registry below, so no lookup can observe an unvalidated row.
var operationTable = map[Operation]opSpec{
	OpPersonalValueList: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePersonalValuesListOwn: true, StorePersonalValueNoticesListOwn: true,
			// The checklist of keys personal_required_in the environment.
			StoreCataloguePersonalRequiredList: true,
		},
		auditedNone: true,
	},
	OpPersonalValueSet: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePersonalValuesPut: true, StorePersonalValuesCountProject: true,
			StoreProjectsLock: true, StorePersonalValuesGetOwn: true,
			// A key forbidden_in the environment is refused.
			StoreCataloguePresenceList:         true,
			StoreCataloguePersonalRequiredList: true,
			StorePersonalValueNoticesDismiss:   true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPersonalValueSet},
	},
	OpPersonalValueReveal: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePersonalValuesGetOwn: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPersonalValueRevealed},
	},
	OpPersonalValueDelete: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePersonalValuesDeleteOwn: true, StorePersonalValueNoticesDismiss: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPersonalValueDeleted},
	},
	OpPersonalValueMembers: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePersonalValuesHolders: true, StorePersonalValueNoticesForKey: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPersonalValueHoldersRead},
	},
	// Matrix marks: per-key holder and notice counts, never a value.
	OpPersonalValueCounts: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreAuditTenantInsert: true,
			StorePersonalReportCounts: true,
		},
		events: []audit.EventType{audit.EventPersonalValueCountsRead},
	},
	// Offboarding report (personal-values ADR, Offboarding 3): names only.
	OpPersonalOffboardingReport: {
		class: ClassTenant,
		level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapManageMembers, At: domain.LevelProject},
			{Cap: domain.CapAuditRead, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{
			StoreAuditTenantInsert: true, StoreEnvironmentsList: true,
			StorePersonalReportReceipts: true, StorePersonalReportKeyChanges: true,
			StorePersonalReportEvidence: true, StorePersonalReportMemberSeen: true,
		},
		events: []audit.EventType{audit.EventPersonalOffboardingReportRead},
	},
	OpPersonalValueDeleteMember: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePersonalValuesHolders: true, StorePersonalValueNoticesForKey: true,
			StorePersonalValuesDeleteMember: true, StorePersonalValueNoticesRecord: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPersonalValueDeleted},
	},
	OpRemotePairingPrepare:  {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true, StoreKeysAssertActiveDEKVersion: true}, events: []audit.EventType{audit.EventRemotePairingPrepared}},
	OpRemotePairingCreate:   {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventRemotePairingInviteCreated}},
	OpRemotePairingList:     {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventRemotePairingInvitesListed}},
	OpRemotePairingRevoke:   {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventRemotePairingInviteRevoked}},
	OpRemotePairingComplete: {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreRemotesCount: true, StoreRemotesList: true, StoreRemoteSnapshotsList: true, StoreRemotesCreate: true, StoreRemoteSnapshotsWrite: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventRemoteAdded}},

	OpMailGet:           {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventRegistrationMailStatusRead}},
	OpMailTest:          {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventRegistrationMailIntent, audit.EventRegistrationMailOutcome}},
	OpSelfConfigPreview: {class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}, {Cap: domain.CapManageMembers, At: domain.LevelNone}}, storeOps: map[StoreOp]bool{StoreSelfConfigBinding: true, StoreSelfConfigSeedInputs: true, StoreAuditInstanceInsert: true}, events: []audit.EventType{audit.EventSelfConfigStatusRead}},
	OpSelfConfigStatus: {
		class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreSelfConfigBinding: true, StoreSelfConfigRollout: true, StoreSelfConfigJobs: true, StoreSelfConfigJob: true, StoreSelfConfigNodes: true, StoreSelfConfigRetained: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventSelfConfigStatusRead},
	},
	OpSelfConfigAdopt: {
		class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}, {Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreSelfConfigBinding: true, StoreSelfConfigSeedInputs: true, StoreSelfConfigCreateBinding: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventSelfConfigAdopted},
	},
	OpSelfConfigApply: {
		class: ClassTenant, level: domain.LevelEnv, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}, {Cap: domain.CapRead, At: domain.LevelEnv}, {Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreSelfConfigBinding: true, StoreSelfConfigRollout: true, StoreSelfConfigPutRollout: true, StoreSelfConfigNextRolloutSequence: true, StoreSelfConfigJobs: true, StoreSelfConfigJob: true, StoreSelfConfigJobByIdempotencyKey: true, StoreSelfConfigNodes: true, StoreSelfConfigBeginJob: true, StoreSelfConfigCommitJob: true, StoreSelfConfigFinishJob: true, StoreSnapshotsAtRevision: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSelfConfigDeploymentRestoreRequested, audit.EventSelfConfigApplyRequested, audit.EventSelfConfigTargetCommitted, audit.EventSelfConfigResumed, audit.EventTransportTLSDowngraded},
	},
	OpSelfConfigTest: {
		class: ClassTenant, level: domain.LevelEnv, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}, {Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreSelfConfigBinding: true, StoreSnapshotsAtRevision: true, StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true, StoreCatalogueList: true, StoreCatalogueRevisionGet: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSelfConfigTestRequested, audit.EventSelfConfigTestCompleted},
	},
	OpSelfConfigProvisionProject: {
		class: ClassTenant, level: domain.LevelProject, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}, {Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreKeysInsertInitialProjectDEK: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSelfConfigProjectPrepared},
	},

	// The Org aggregate (#48). Creation and enumeration are instance-scoped: a
	// create has no parent tenant to authorize against, and an enumeration of
	// every org is cross-tenant by definition. Creation also needs
	// manage-members because it atomically grants the creator org-admin access.
	OpOrgCreate: {
		class: ClassInstance,
		formula: Formula{
			{Cap: domain.CapInstanceConfig, At: domain.LevelNone},
			{Cap: domain.CapManageMembers, At: domain.LevelNone},
		},
		storeOps: map[StoreOp]bool{StoreOrgsCreate: true, StoreAuditInstanceInsert: true},
		// Org names are not secret-scanned (#74, ADR §2 Surface 2 is bundle
		// content; an org is not) — no scanning.* event is emitted here.
		events: []audit.EventType{audit.EventOrgCreated},
	},
	OpOrgList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreOrgsList: true, StoreOrgsListIDs: true, StoreOrgsCount: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOrgRead},
	},
	// Every BY-ID org operation is tenant-class at org depth, which is what
	// mvp-boundary C1 requires of "each level": an org the caller cannot reach
	// answers byte-identically to one that does not exist. Reading it is bare
	// `read`, so it takes the audited-none permit like environment.read does.
	OpOrgGet: {
		class:       ClassTenant,
		level:       domain.LevelOrg,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelOrg}},
		storeOps:    map[StoreOp]bool{StoreOrgsGet: true},
		auditedNone: true,
	},
	// Renaming follows organisation membership administration (#617). Deleting
	// remains instance operator work. Both retain tenant-scoped audit trails.
	// Rename and Delete read the row first, in the same transaction, so the
	// trail records the transition that actually happened rather than only the
	// value the caller asked for. That read is part of the operation, hence the
	// Get store op beside the mutation.
	OpOrgRename: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreOrgsGet: true, StoreOrgsRename: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventOrgRenamed}, // org names not scanned (#74)
	},
	// The chrome identity is org administration like the name: the same
	// formula as org.rename. Each write reads the row first, in the same
	// transaction, so the trail records the transition that actually happened.
	OpOrgIdentitySet: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreOrgsGet: true, StoreOrgsLock: true, StoreOrgsSetIdentity: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventOrgIdentityChanged},
	},
	OpOrgIdentityImageSet: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreOrgsGet: true, StoreOrgsLock: true, StoreOrgsSetIdentityImage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventOrgIdentityChanged},
	},
	OpOrgIdentityImageClear: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreOrgsGet: true, StoreOrgsLock: true, StoreOrgsSetIdentityImage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventOrgIdentityChanged},
	},
	OpOrgDelete: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreOrgsGet: true, StoreOrgsDelete: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventRuleRevoked, audit.EventOrgDeleted},
	},

	// OIDC provider administration (#54). Instance-config, MFA-mandatory. The
	// provider table is class=authn, so the read and the mutation ride the
	// proof-free resolution surface (like the session lifecycle) AFTER this
	// operation authorizes the caller; only the audit write is a store op here.
	// The put/delete paths also sweep federated sessions on the resolution
	// surface (A4).
	OpOAuth2ProviderPut: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysAssertActiveDEKVersion: true, StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventOIDCProviderChanged},
	},
	OpOAuth2ProviderGet: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderRead},
	},
	OpOAuth2ProviderList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderRead},
	},
	OpOAuth2ProviderDelete: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderChanged},
	},
	OpProviderPut: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysAssertActiveDEKVersion: true, StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventOIDCProviderChanged},
	},
	OpProviderGet: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderRead},
	},
	OpProviderList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderRead},
	},
	OpProviderDelete: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderChanged},
	},

	// SAML provider administration (#72). Provider storage and session sweeps
	// are proof-free authentication-resolution operations after this gate, just
	// like OIDC administration; the operation registry therefore owns the
	// instance-config proof and audit linkage, not those storage calls.
	OpSAMLProviderPut: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysAssertActiveDEKVersion: true, StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{
			audit.EventSAMLProviderConfigure,
			audit.EventSAMLCertChange,
			audit.EventSAMLEmailNameIDOptIn,
			audit.EventSAMLSPKey,
			audit.EventSAMLMetadataExpiryWarning,
		},
	},
	OpSAMLProviderPatch: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events: []audit.EventType{
			audit.EventSAMLProviderConfigure,
			audit.EventSAMLEmailNameIDOptIn,
		},
	},
	OpSAMLProviderGet: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		// auth.provider_read is protocol-neutral on the wire even though its Go
		// constant predates SAML; the locked SAML event list adds no second read
		// event, and instance reads cannot take audited-none.
		events: []audit.EventType{audit.EventOIDCProviderRead, audit.EventSAMLMetadataExpiryWarning},
	},
	OpSAMLProviderList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderRead, audit.EventSAMLMetadataExpiryWarning},
	},
	OpSAMLProviderDelete: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventSAMLProviderRemove},
	},
	OpSAMLProviderRefreshMetadata: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events: []audit.EventType{
			audit.EventSAMLProviderRefresh,
			audit.EventSAMLCertChange,
			audit.EventSAMLMetadataExpiryWarning,
		},
	},
	OpSAMLSPKeyList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventOIDCProviderRead},
	},
	OpSAMLSPKeyRotate: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventSAMLSPKey},
	},
	OpSAMLSPKeyRetire: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventSAMLSPKey},
	},
	OpSAMLSPKeyCompromiseRetire: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventSAMLSPKey},
	},

	// Credential reset (#54). The formula IS the ADR's org-bounded rule: at the
	// target's org, an org-scoped credential-reset grant covers it and an
	// instance-scoped one covers it by inheritance, while an org-P grant (P != the
	// target's org) does not. The instance variant is for multi-org targets, which
	// only an instance-scope holder can reach. Writes (generation advance, session
	// revocation, authority mint) and the audit event ride the resolution surface,
	// so there is no store op here; the event is declared for completeness.
	OpCredentialReset: {
		class:   ClassTenant,
		level:   domain.LevelOrg,
		formula: Formula{{Cap: domain.CapCredentialReset, At: domain.LevelOrg}},
		events:  []audit.EventType{audit.EventAuthCredentialResetIssued},
	},
	OpCredentialResetInstance: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapCredentialReset, At: domain.LevelNone}},
		events:  []audit.EventType{audit.EventAuthCredentialResetIssued},
	},

	// The incident ledger (#1039). The formula is the credential-reset formula
	// itself, so whoever may reset a credential at a scope may open and work an
	// incident there and nobody else. The ledger rides the resolution surface
	// and the events ride the instance trail. Its store ops are the read-only
	// placement probes: a lease or target absent from the item's placement is
	// confirmed only when it is gone from the instance, not held by another
	// project or org.
	OpIncidentOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapCredentialReset, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreDynamicLeaseExistsInInstance: true, StoreAdaptersTargetExistsInInstance: true},
		events: []audit.EventType{
			audit.EventIncidentOpened, audit.EventIncidentItemIntent, audit.EventIncidentItemOutcome, audit.EventIncidentClosed, audit.EventIncidentPrincipalContained, audit.EventIncidentPrincipalReleased,
		},
	},
	OpIncidentInstance: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapCredentialReset, At: domain.LevelNone}},
		// The incident owners' existence checks at a placement org that no longer
		// resolves (owner decision B of the #1538 review).
		storeOps: map[StoreOp]bool{StoreDynamicLeaseExistsInInstance: true, StoreAdaptersTargetExistsInInstance: true},
		events: []audit.EventType{
			audit.EventIncidentOpened, audit.EventIncidentItemIntent, audit.EventIncidentItemOutcome, audit.EventIncidentClosed, audit.EventIncidentPrincipalContained, audit.EventIncidentPrincipalReleased,
		},
	},
	// The project listing addresses the project and takes the org-level
	// credential-reset atom, the way project lifecycle takes manage-projects at
	// the org. The lease read is the enumeration of an incident the operation
	// above opened, so it declares that incident's opening event.
	OpIncidentLeasesProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapCredentialReset, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreDynamicLeasesListNonTerminalProject: true},
		events:   []audit.EventType{audit.EventIncidentOpened},
	},
	OpIncidentLeasesInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapCredentialReset, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreDynamicLeasesListNonTerminalInstance: true},
		events:   []audit.EventType{audit.EventIncidentOpened},
	},

	// The adapter work read runs under the adapter inspect formula: the
	// enumeration reaches it only for a caller who may inspect adapters, so the
	// moves and scrubs are read under the same authority as the adapter list.
	OpIncidentAdapterWork: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersListOpenMoves: true, StoreAdaptersListScrubs: true, StoreAdaptersListOrphanedMoves: true},
		events:   []audit.EventType{audit.EventIncidentOpened},
	},

	// Scheduled rotations by authority principal (#1471, incident-containment
	// ADR amendment: rotation is an account-scope object kind). The listings are
	// the enumeration of an incident the operations above opened; the halt is the
	// owner function of that ledger item and runs on the rotation's environment
	// under the org-level credential-reset atom, the way the lease listing does.
	OpIncidentRotationsOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapCredentialReset, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreRotationsListByAuthorityInOrg: true, StoreRotationsExistsInInstance: true},
		events:   []audit.EventType{audit.EventIncidentOpened},
	},
	OpIncidentRotationsInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapCredentialReset, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreRotationsListByAuthorityInInstance: true, StoreRotationsExistsInInstance: true},
		events:   []audit.EventType{audit.EventIncidentOpened},
	},
	OpIncidentRotationHalt: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapCredentialReset, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreRotationsHaltForIncident: true, StoreRotationsGet: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRotationConfigured},
	},

	// The Project aggregate (#48). `manage-projects` is the permission-model ADR's
	// own wording for project lifecycle ("create and delete projects"), and a
	// rename is lifecycle too — identity is the immutable id, so a rename
	// changes the label an org administrator owns, nothing a reader depends on.
	OpProjectCreate: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageProjects, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreProjectsCreate: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventProjectCreated}, // project names not scanned (#74)
	},
	OpProjectGet: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreProjectsGet: true},
		auditedNone: true,
	},
	OpProjectList: {
		class:       ClassTenant,
		level:       domain.LevelOrg,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelOrg}},
		storeOps:    map[StoreOp]bool{StoreProjectsList: true, StoreProjectsListIDs: true},
		auditedNone: true,
	},
	OpProjectRename: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageProjects, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreProjectsRename: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventProjectRenamed}, // project names not scanned (#74)
	},
	// Project chrome identity: project lifecycle authority like the rename.
	OpProjectIdentitySet: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageProjects, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreProjectsLock: true, StoreProjectsSetIdentity: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventProjectIdentityChanged},
	},
	OpProjectIdentityImageSet: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageProjects, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreProjectsLock: true, StoreProjectsSetIdentityImage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventProjectIdentityChanged},
	},
	OpProjectIdentityImageClear: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageProjects, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreProjectsLock: true, StoreProjectsSetIdentityImage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventProjectIdentityChanged},
	},
	// The avatar read is bare `read` like project.get, so it takes the same
	// audited-none permit.
	OpProjectIdentityImageGet: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreProjectsGetIdentityImage: true},
		auditedNone: true,
	},
	OpProjectDelete: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapManageProjects, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsDelete: true, StoreAuditTenantInsert: true,
			// A project's dismissals are removed with it (#74, ADR section 4
			// lifecycle).
			StoreScanningDismissalsDeleteByProject: true,
			// Tombstoned dynamic providers go with it; an active one refuses.
			StoreDynamicProvidersPurgeProject: true,
		},
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventRuleRevoked, audit.EventProjectDeleted},
	},

	// The Environment aggregate (#48). `definitions-edit` is the permission
	// ADR's atom for "environment topology (create/delete environments)", and
	// rename and reorder are topology under the same authority. Creation reads
	// the count inside its own transaction: the ops-spec environment cap is
	// enforced where the row is written, never checked earlier and hoped for.
	OpEnvCreate: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// StoreProjectsGet is the git-mode guard's read. Creating an
			// environment is definitions-bundle desired state, so #70 advances
			// the catalogue revision here (StoreCatalogueRevisionBump) — a
			// revision used as a bundle base must detect a new environment.
			StoreProjectsGet: true, StoreProjectsLock: true, StoreEnvironmentsCount: true,
			// Configuration-time resolved-cell admission reads the key count
			// under the same project lock as environment creation.
			StoreCatalogueCount:        true,
			StoreEnvironmentsNextOrder: true, StoreEnvironmentsCreate: true,
			StoreCatalogueRevisionBump: true, StoreAuditTenantInsert: true,
		},
		// A name an access rule selects widens it once confirmed (#1447),
		// and a gaining machine passes the widening gate.
		events: []audit.EventType{audit.EventEnvCreated, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden,
			audit.EventRuleEnvWideningConfirmed, audit.EventMachineGrantWidened},
	},
	OpEnvRead: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreEnvironmentsGet: true, StoreEnvironmentParametersGet: true},
		// A proof-scoped pure read whose result the trail would only
		// duplicate — the exact (and only) shape the default-deny permit
		// rule accepts.
		auditedNone: true,
	},
	OpEnvList: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreEnvironmentsList: true, StoreEnvironmentsListPage: true},
		auditedNone: true,
	},
	OpEnvParameterSet: {
		class: ClassTenant, level: domain.LevelEnv,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsLock: true,
			StoreEnvironmentParametersGet: true, StoreEnvironmentParametersSet: true,
			StoreCatalogueRevisionBump: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventEnvParameterChanged},
	},

	OpEnvRename: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		// StoreProjectsGet is the git-mode guard's read; the rename now advances
		// the catalogue revision (#70), so it takes the project lock and the bump
		// like every other definitions-bundle change.
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsLock: true,
			StoreEnvironmentsGet: true, StoreEnvironmentsRename: true,
			StoreCatalogueRevisionBump: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventEnvRenamed, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden,
			audit.EventRuleEnvWideningConfirmed, audit.EventMachineGrantWidened},
	},
	// Reorder addresses the PROJECT: it rewrites the whole ordered set in one
	// transaction, so no caller can observe a duplicate or a gap, and there is
	// no per-environment write that could race another.
	OpEnvReorder: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		// Reorder is guarded (StoreProjectsGet) but is NOT a bundle change:
		// display order is not definitional, so it advances no revision.
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsLock: true, StoreEnvironmentsList: true,
			StoreEnvironmentsSetOrder: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventEnvReordered},
	},
	// Deleting an environment now also cascades its id out of every explicit
	// presence set, in the SAME transaction (#49, schema-model ADR § Presence).
	// The project row is taken first because environment lifecycle and presence
	// rules are one serialization domain: without it, this delete and a
	// concurrent `required_in` edit naming the same environment can both read a
	// consistent world and both commit into an inconsistent one.
	OpEnvDelete: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StorePersonalValuesDeleteForEnv: true,
			StoreProjectsGet:                true, StoreProjectsLock: true, StoreEnvironmentsGet: true,
			// The cascade reads the project's presence rows and its keys,
			// collapses any explicit set it empties, and advances the catalogue
			// revision — the catalogue changed, so its revision must.
			StoreCataloguePresenceList: true, StoreCataloguePresenceCascade: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueList:                 true, StoreCatalogueUpdateDeclaration: true,
			StoreCatalogueRevisionBump: true,
			// The environment's own values go with it (#50): they attach to
			// this environment and nothing else, the composite foreign key
			// would refuse the delete while they existed, and there is no
			// other environment for them to survive in.
			StoreValuesClearEnvironment:    true,
			StorePendingDiscardEnvironment: true, StoreSnapshotsDeleteEnvironment: true,
			StorePinsDeleteEnvironment: true,
			// SSH rows (#155) go with the environment, but only once no live
			// CA remains: the purge refuses otherwise.
			StoreSSHPurgeEnvironment: true,
			// Rotation rows (#148) go with it too, but only once no rotation
			// is live and no run is in flight: the purge refuses otherwise.
			StoreRotationsPurgeEnvironment: true,
			// Terminal dynamic leases go with it (#1420); a live lease, any
			// certificate row or any adapter target or configure fence refuses.
			StoreDynamicLeasesPurgeEnvironment:   true,
			StorePKICertificatesPurgeEnvironment: true, StoreAdaptersGuardEnvironmentDelete: true,
			StoreEnvironmentsDelete: true, StoreAuditTenantInsert: true,
		},
		// Deleting the last environment an `all` rule excepts widens it once
		// confirmed (#1447), and a gaining machine passes the widening gate.
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventRuleRevoked, audit.EventEnvDeleted, audit.EventGrantRevoked, audit.EventPersonalValueDeleted,
			audit.EventRuleEnvWideningConfirmed, audit.EventMachineGrantWidened},
	},
	OpEnvUpdateNote: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapEdit, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreEnvironmentsUpdateNote: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventEnvNoteChanged, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},

	// The key catalogue (#49). Every mutation takes the project row first
	// (StoreProjectsLock): the schema-model ADR binds ONE serialization domain per
	// project covering the schema, environment create/delete and presence
	// cascades, and the named race is a presence rule naming an environment
	// another transaction is deleting.
	//
	// Reads take the audited-none permit (tenant class, bare `read`, mutating
	// nothing) exactly as the hierarchy reads do. The permission-model ADR's
	// "any environment-scoped grant implies visibility of the project's key
	// names, descriptions and schemas" is why the read atom sits at project
	// depth: the key catalogue is project-scoped, values are not.
	OpKeyCreate: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGetCapacity: true,
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			// The managed key cap can reach the resolved-cell budget, so
			// admission counts environments under the project write lock.
			StoreEnvironmentsCount: true,
			StoreProjectsGet:       true, StoreProjectsLock: true, StoreCatalogueCount: true,
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueGroupGet:             true, StoreCatalogueCreate: true,
			StoreCataloguePresenceReplace: true, StoreCatalogueRevisionBump: true,
			StoreCataloguePersonalRequiredReplace: true,
			StoreAuditTenantInsert:                true,
		},
		events: []audit.EventType{audit.EventKeyCreated, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	OpKeyGet: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueGet: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
		},
		auditedNone: true,
	},
	OpKeyList: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueRevisionGet:          true,
			// The MCP-bounded key page (#629) reads the catalogue by keyset and
			// resolves its keys' presence under this same read authorization.
			StoreCatalogueListPage: true, StoreCataloguePresenceForKeys: true,
		},
		auditedNone: true,
	},
	// A rename changes the delivered payload's KEY SET, so it is a
	// content-affecting schema change and advances the revision — unlike the
	// hierarchy renames, which change a label nothing is delivered under.
	OpKeyRename: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StorePersonalValuesCellsForKey: true, StorePersonalValuesDeleteForKey: true, StorePersonalValueNoticesRecord: true,
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGet: true, StoreCatalogueRename: true,
			StoreCatalogueAdapterPins:  true,
			StoreCatalogueRevisionBump: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreAuditTenantInsert:             true,
		},
		events: []audit.EventType{audit.EventPersonalValueDeleted, audit.EventKeyRenamed, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	OpKeyUpdateDeclaration: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGet: true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreCatalogueUpdateDeclaration: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCataloguePresenceReplace:      true, StoreCatalogueRevisionBump: true,
			StoreCataloguePersonalRequiredReplace: true,
			// The resulting revision is read back inside the same transaction:
			// the audit record names the revision the change LANDED at, not the
			// one it started from.
			StoreCatalogueRevisionGet: true, StoreAuditTenantInsert: true,
			// A key made forbidden_in an environment loses its personal values
			// there, each owner left a `forbidden` notice (#1235).
			StorePersonalValuesCellsForKey: true, StorePersonalValuesDeleteForKeyInEnv: true, StorePersonalValueNoticesRecord: true,
		},
		events: []audit.EventType{audit.EventKeyDeclarationChanged, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden, audit.EventPersonalValueDeleted},
	},
	// Metadata is the schema-model ADR's one delivery exemption: description,
	// deprecated, deprecation_note and folder path change nothing an environment
	// delivers or validates, so they need `definitions-edit` alone and take no
	// reveal gate. They ARE definitions-bundle desired state, though, so #70
	// advances the revision here too — a revision used as a bundle base must be
	// able to detect a folder-path or deprecation move — but they materialize no
	// snapshot, so there is no publish fan-out. StoreProjectsGet is the git-mode
	// guard's read.
	OpKeyUpdateMetadata: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsLock: true,
			StoreCatalogueGet: true, StoreCatalogueUpdateMetadata: true,
			StoreCatalogueRevisionBump: true,
			StoreCataloguePresenceList: true, StoreAuditTenantInsert: true,
			StoreCataloguePersonalRequiredList: true,
			// A folder move enumerates the project's environments for the
			// member-access widening census (ADR D9).
			StoreEnvironmentsList: true,
		},
		events: []audit.EventType{audit.EventRuleMoveWideningConfirmed, audit.EventKeyMetadataChanged, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	OpKeySetGroup: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGet: true, StoreCatalogueGroupGet: true,
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueSetGroup:             true, StoreCatalogueRevisionBump: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventKeyGroupMembershipChanged},
	},
	OpKeyDelete: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StorePersonalValuesCellsForKey: true, StorePersonalValuesDeleteForKey: true, StorePersonalValueNoticesRecord: true,
			// Deleting a key collects every draft that referenced it.
			StorePendingDiscardKey: true,
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGet: true,
			StoreCataloguePresenceReplace: true, StoreCatalogueDelete: true,
			// A key that any environment still holds a value for is REFUSED
			// (#50), naming those environments: destroying delivered material
			// needs the per-affected-environment `publish` leg, which is the
			// publish pipeline's to define (#51). Reading which environments
			// those are is what this store op is for.
			StoreValuesEnvironmentsWithValue: true,
			StoreCatalogueRevisionBump:       true, StoreAuditTenantInsert: true,
			// A key's dismissals reference it (composite FK), so they must be
			// dropped before the key row goes (#74, ADR section 4 lifecycle).
			StoreScanningDismissalsDeleteByKey: true,
		},
		events: []audit.EventType{audit.EventPersonalValueDeleted, audit.EventDeveloperCredentialRevoked, audit.EventRuleRevoked, audit.EventKeyDeleted},
	},
	// Reclassification is a DISTINCT operation, never a field of an ordinary
	// update: the ceremony's gates and its disclosure-class audit exist only
	// on this path, and an update that could carry a classification would be a
	// way around both.
	OpKeyReclassify: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGet: true,
			StoreCatalogueSetClassification: true, StoreCatalogueRevisionBump: true,
			StoreCatalogueAdapterPins:  true,
			StoreCataloguePresenceList: true, StoreAuditTenantInsert: true,
			StoreCataloguePersonalRequiredList: true,
			// Reclassifying a key to secret makes its dismissals moot and drops
			// them (#74, ADR section 4 lifecycle).
			StoreScanningDismissalsDeleteByKey: true,
			// Declassifying (secret → config) re-materialises the key's existing
			// occurrences and scans them warn-only (#74, ADR §2 Surface 1): the
			// ceremony enumerates the environments holding a value; each value is
			// read under a per-environment OpValueList proof.
			StoreValuesEnvironmentsWithValue: true,
		},
		events: []audit.EventType{audit.EventKeyReclassified, audit.EventScanningFindingWarned},
	},
	// The reveal gates. Their formula is `reveal` alone: the acting principal
	// has ALREADY passed `definitions-edit` on the operation this gate guards,
	// and repeating that atom here would only make the denial record ambiguous
	// about which half failed.
	//
	// They are tenant-class, so a refusal is the uniform ErrNotFound — a
	// definitions-edit holder without reveal gets the same answer as for a key
	// that is not there. That is the correct outcome twice over: it is the
	// project's standing unauthorized-≡-nonexistent rule, and a distinguishable
	// refusal would itself be a one-bit oracle about the gate.
	//
	// They reach NO store operation at all: the gate decides, and its attempt
	// record rides the rollback-surviving settlement path rather than the
	// proof-carrying store surface — because the outcomes worth recording are
	// exactly the ones that roll their transaction back. The mutation a passed
	// gate guards runs under its own operation's proof.
	OpKeySecretRuleChange: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapReveal, At: domain.LevelProject}},
		events:  []audit.EventType{audit.EventKeyRevealGateAttempt},
	},
	OpKeyDeclassify: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapReveal, At: domain.LevelProject}},
		events:  []audit.EventType{audit.EventKeyRevealGateAttempt},
	},

	// Definitions Git flow (#70). export/check are pure reads under the same
	// `read@project` the key list uses — "no permission gate" means no ADDITIONAL
	// gate, not no authorization — so both take the audited-none permit. plan and
	// apply carry `definitions-edit@project`; apply additionally fans out
	// `publish@environment` per environment immediately before commit, exactly as
	// the key mutations do, so it lists StoreEnvironmentsList (the fan-out's own
	// read) while the per-environment publish store ops ride OpValuePublish.
	OpDefinitionsExport: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreEnvironmentsList: true,
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueGroupList:            true, StoreCatalogueRevisionGet: true,
		},
		auditedNone: true,
	},
	OpDefinitionsCheck: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreEnvironmentsList: true,
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueGroupList:            true, StoreCatalogueRevisionGet: true,
		},
		auditedNone: true,
	},
	// A plan reads current state, pins it, and persists an immutable plan row.
	// It is read-shaped but writes the plan ledger, so it is NOT audited-none;
	// it emits plan_created on success and the additive-modification refusal on
	// the rollback path.
	OpDefinitionsPlanCreate: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGetCapacity: true,
			StoreProjectsLock:        true, StoreProjectsGet: true,
			StoreEnvironmentsList: true, StoreEnvironmentsListProtection: true,
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueGroupList:            true, StoreCatalogueRevisionGet: true,
			StoreSnapshotsProjectRevisions:      true,
			StoreValuesCountEnvironment:         true,
			StorePersonalValuesCountEnvironment: true,
			StoreValuesEnvironmentsWithValue:    true,
			StoreDefinitionsPlanCountOpen:       true, StoreDefinitionsPlanCreate: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{
			audit.EventDefinitionsPlanCreated,
			audit.EventDefinitionsAdditiveModificationRefused,
			// Surface-2 block/override at the plan chokepoint (#74 SS3, ADR §7 (b)).
			audit.EventScanningFindingBlocked,
			audit.EventScanningFindingOverridden,
		},
	},
	// A plan read is authorized under `definitions-edit` (the diff is edit-class
	// visibility), writes nothing, and duplicates no act — its creation and its
	// apply carry the events — so it is name-pinned in the audit exemption fixture
	// rather than emitting a read event once per poll.
	OpDefinitionsPlanGet: {
		class:        ClassTenant,
		level:        domain.LevelProject,
		formula:      Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps:     map[StoreOp]bool{StoreDefinitionsPlanGet: true},
		reviewExempt: true, // audited_exemptions.json — immutable plan read, no event
	},
	// Apply is the one write path a git-mode project allows. It executes the
	// whole final definition set through the STORE layer inside one transaction,
	// bumps the revision once, and fans schema publish out over every environment.
	// Its store-op set is the union of the definition-write ops it drives plus the
	// plan ledger and the protected-set/live-occurrence reads; the per-environment
	// publish ops ride OpValuePublish, re-authorized immediately before commit.
	OpDefinitionsApply: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StorePersonalValuesCellsForKey: true, StorePersonalValuesDeleteForKey: true, StorePersonalValueNoticesRecord: true,
			// A key made forbidden_in an environment loses its personal values there.
			StorePersonalValuesDeleteForKeyInEnv: true,
			StoreProjectsGetCapacity:             true,
			StoreProjectsLock:                    true, StoreProjectsGet: true,
			StoreEnvironmentsList: true, StoreEnvironmentsListProtection: true,
			StoreEnvironmentsCount: true, StoreEnvironmentsNextOrder: true,
			StoreEnvironmentsCreate: true, StoreEnvironmentsRename: true,
			StoreEnvironmentsDelete: true,
			StoreCatalogueList:      true, StoreCatalogueGet: true,
			StoreCatalogueCount: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueGroupList:            true, StoreCatalogueGroupGet: true,
			StoreCatalogueRevisionGet: true, StoreCatalogueRevisionBump: true,
			StoreCatalogueCreate: true, StoreCatalogueRename: true,
			StoreCatalogueUpdateMetadata: true, StoreCatalogueUpdateDeclaration: true,
			StoreCatalogueSetClassification: true, StoreCatalogueSetGroup: true,
			StoreCatalogueDelete: true, StoreCatalogueAdapterPins: true,
			StoreCataloguePresenceReplace: true, StoreCataloguePresenceCascade: true,
			StoreCataloguePersonalRequiredReplace: true,
			StoreCatalogueGroupCreate:             true, StoreCatalogueGroupRename: true,
			StoreCatalogueGroupDelete: true, StoreCatalogueGroupClearMembers: true,
			StoreValuesCountEnvironment: true, StoreValuesEnvironmentsWithValue: true,
			StoreValuesClearKey:                true,
			StorePendingDiscardKey:             true,
			StoreScanningDismissalsDeleteByKey: true,
			StoreSnapshotsProjectRevisions:     true, StoreSnapshotsDeleteEnvironment: true,
			StorePinsDeleteEnvironment: true, StoreSSHPurgeEnvironment: true,
			StoreRotationsPurgeEnvironment:       true,
			StoreDynamicLeasesPurgeEnvironment:   true,
			StorePKICertificatesPurgeEnvironment: true, StoreAdaptersGuardEnvironmentDelete: true,
			StoreDefinitionsPlanGet: true, StoreDefinitionsPlanApply: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPersonalValueDeleted, audit.EventRuleMoveWideningConfirmed, audit.EventDeveloperCredentialRevoked, audit.EventRuleRevoked,
			audit.EventRuleEnvWideningConfirmed, audit.EventMachineGrantWidened,
			audit.EventDefinitionsApplied, audit.EventGrantRevoked,
			audit.EventDefinitionsApplyRejectedStale,
			audit.EventDefinitionsDeletionRefused,
			audit.EventEnvCreated, audit.EventEnvRenamed, audit.EventEnvDeleted,
			audit.EventKeyGroupCreated, audit.EventKeyGroupRenamed, audit.EventKeyGroupDeleted,
			audit.EventKeyCreated, audit.EventKeyRenamed, audit.EventKeyDeleted,
			audit.EventKeyMetadataChanged, audit.EventKeyDeclarationChanged,
			audit.EventKeyReclassified, audit.EventKeyGroupMembershipChanged,
			// Surface-2 re-scan on ruleset skew (#74 SS3, ADR §7 (c)).
			audit.EventScanningFindingBlocked,
			audit.EventScanningFindingOverridden,
		},
	},
	OpDefinitionsSettingsGet: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreDefinitionsLatestAppliedPlan: true,
			// The caller's `can_declare_keys` affordance asks about `publish`
			// on each environment a declaration would fan out to.
			StoreEnvironmentsList: true,
		},
		auditedNone: true,
	},
	OpDefinitionsSettingsSet: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapProjectSettings, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsSetDefinitionsSource: true,
			StoreDefinitionsLatestAppliedPlan: true,
			StoreAuditTenantInsert:            true,
		},
		events: []audit.EventType{audit.EventSettingsDefinitionsSourceChanged},
	},

	OpProjectCapacityRead: {
		class:        ClassTenant,
		level:        domain.LevelProject,
		formula:      Formula{{Cap: domain.CapProjectSettings, At: domain.LevelProject}},
		storeOps:     map[StoreOp]bool{StoreProjectsGetCapacity: true, StoreCatalogueCount: true, StoreEnvironmentsCount: true},
		reviewExempt: true, // Project-settings read is pinned in audited_exemptions.json.
	},
	OpProjectCapacitySet: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapProjectSettings, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreProjectsLock: true, StoreProjectsGetCapacity: true, StoreProjectsSetCapacity: true, StoreCatalogueCount: true, StoreEnvironmentsCount: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventProjectCapacityChanged},
	},

	// The per-project machine-reveal opt-in (source-of-truth ADR: "an explicit,
	// documented, per-project operator opt-in"). The read is `read@project`,
	// audited-none like the definitions-settings read; the write is a
	// project-settings act carrying a `reveal` conjunct, because enabling it
	// admits a standing decryption capability onto machine principals and the
	// permission model lets nobody confer plaintext reach they do not hold.
	// `reveal` is MFA-mandatory, so the write takes an adequate session too.
	OpProjectMachineRevealGet: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreProjectsGet: true},
		auditedNone: true,
	},
	OpProjectMachineRevealSet: {
		class: ClassTenant,
		level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapProjectSettings, At: domain.LevelProject},
			{Cap: domain.CapReveal, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{
			StoreProjectsGet: true, StoreProjectsSetMachineReveal: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventSettingsMachineRevealChanged},
	},

	// The flat value model (#50). Every mutation takes the project row first,
	// for the same reason the catalogue does: a value is validated against the
	// key's declaration, and a concurrent declaration change would otherwise
	// let a value commit against rules that no longer exist. It costs
	// per-project write serialization on values, which is the same ceiling the
	// schema already pays and is nowhere near binding for the write rate a
	// configuration store sees.
	//
	// Reads resolve the key by NAME through the catalogue list, so every value
	// operation carries StoreCatalogueList: `values set DATABASE_URL` is the
	// spelling the CLI ADR fixes, and the id is server vocabulary.
	OpValueRead: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreValuesGet: true,
		},
		// Write-presence and `config` plaintext, mutating nothing: the exact
		// shape the audited-none permit rule accepts. A `secret` plaintext
		// read is NOT this operation — it is OpValueReveal, which audits.
		auditedNone: true,
	},
	OpValueList: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentParametersGet: true,
			// Values().ListForKeys joins List because the `config` half of a copy
			// and of a clone reads its material under THIS operation: `config`
			// values are `read`-class material, so duplicating them needs no
			// reveal-gated read anywhere.
			StoreCatalogueList: true, StoreValuesList: true, StoreValuesGet: true, StoreValuesListForKeys: true,
			// The presence rules are project schema, which the permission-model ADR
			// puts under `read` along with the rest of the catalogue. The
			// clone preflight reads them here to answer "would this leave a
			// required secret absent?" before anything is written.
			StoreCataloguePresenceList:         true,
			StoreCataloguePersonalRequiredList: true,
			// The MCP-bounded inspect page (#629) walks the catalogue by keyset
			// and resolves its keys' cells with Values().ListForKeys.
			StoreCatalogueListPage: true,
		},
		auditedNone: true,
	},
	// The reveal guard's state (#58). Reads nothing from the tenant store: the
	// window, the protected flag and the effective window are resolved through
	// the authorization package's own enumerated resolution surface, which is
	// the same seam every window opener already uses. It mutates nothing and
	// its formula is bare `read`, which is exactly the audited-none permit
	// rule's shape — and recording "someone looked at whether they would be
	// prompted" would bury the disclosures themselves in noise.
	//
	// The two rows after it admit a holder of reveal or reveal-history who holds
	// no read: a history-only machine widening still needs their ceremony (#1540).
	// The audit-model ADR allows audited-none only to a `read` formula, so their
	// window read is recorded.
	OpRevealWindowReadReveal: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapReveal, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuthRevealWindowRead},
	},
	OpRevealWindowReadHistory: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRevealHistory, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuthRevealWindowRead},
	},
	OpRevealWindowRead: {
		class:       ClassTenant,
		level:       domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{},
		auditedNone: true,
	},
	// The disclosure operation. `read ∧ reveal` is the permission-model ADR's locked
	// row for current `secret` material; the MFA-mandatory rule rides along
	// automatically, because `reveal` is in MFAMandatory and the chokepoint
	// evaluates that after the grant check.
	OpValueReveal: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreValuesGet: true, StoreValuesList: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueRevealed},
	},
	OpValueSet: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentParametersGet: true,
			StoreProjectsLock:             true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreValuesPut: true,
			StoreCataloguePersonalRequiredList: true,
			StoreKeysAssertActiveDEKVersion:    true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueSet, audit.EventScanningFindingWarned},
	},
	// Initial supplied values use Define keys plus Publish, only while the
	// target cell is absent. Ordinary replacements retain Edit plus Publish.
	OpValueInitialize: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelEnv}, {Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreProjectsLock: true, StoreCatalogueList: true,
			StoreValuesGet: true, StoreSnapshotsLatest: true,
			// The advisory verdict the stage answers with (#1799).
			StoreCataloguePresenceList: true,
			StorePendingStage:          true, StoreAuditTenantInsert: true,
			StorePendingCountForProjectExcludingCell: true,
			// The environment-scoped Surface-1 config-value ingress is where the
			// scanner runs (#74, ADR section 7 warn transaction): the sticky-match
			// lookup that suppresses a re-warn, and the "keep as config" dismissal
			// this same principal records under the write authority they already
			// hold. The full scan/dismiss wiring lands with the scanning stream;
			// this is the store authority that write path needs.
			StoreScanningDismissalsExists: true, StoreScanningDismissalsInsert: true,
			StoreKeysAssertActiveDEKVersion: true,
		},
		events: []audit.EventType{audit.EventValueStaged, audit.EventScanningFindingWarned, audit.EventScanningFindingDismissed},
	},
	OpValueClear: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreProjectsLock: true, StoreCatalogueList: true,
			// A key `required_in` this environment refuses to be cleared, so
			// the presence rows are an input to the clear as much as to the
			// write.
			StoreCataloguePresenceList:         true,
			StoreCataloguePersonalRequiredList: true,
			StoreValuesClear:                   true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueCleared},
	},
	// The source half of the locked copy row. It records one disclosure event
	// per `secret` key whose plaintext it opened — the source-side fact the
	// destination-side `value_copied` event does not carry. The open is always
	// reached only once no in-transaction abort can roll it back: copy authorizes
	// every destination (formula and protected-destination ceremony) BEFORE
	// opening any source secret (see service.Copy), and clone runs its
	// born-invalid abort against a plan that opens nothing, opening the material
	// only after the abort cannot fire (see service.cloneInto). So this event is
	// only ever written for material genuinely read, and never written-then-rolled-
	// back. `config` material opens no event, because reading it discloses nothing
	// beyond the `read` the caller has.
	//
	// It is NOT audited-none: the permit rule is bare `read` and nothing more,
	// and this formula is `reveal`.
	OpValueCopySource: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapReveal, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreValuesList: true, StoreValuesListForKeys: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueRevealed},
	},
	// The destination half for SECRET material: `reveal ∧ publish` on the
	// environment that is about to start delivering material its publisher did
	// not supply. Reached by copy-to, bulk-apply and clone-at-creation alike.
	OpValueCopyDestination: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapReveal, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentParametersGet: true,
			StoreProjectsLock:             true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreEnvironmentsGetSettings: true,
			StoreCataloguePersonalRequiredList: true,
			StoreApprovalPolicyCovering:        true,
			StoreValuesPut:                     true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueCopied},
	},
	// The destination half for CONFIG material: `publish` alone. Classification
	// IS the sensitivity boundary, so duplicating a value that any reader of
	// the destination could already read discloses nothing; what it does do is
	// change what the environment delivers, which is `publish`.
	OpValueCopyDestinationConfig: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentParametersGet: true,
			StoreProjectsLock:             true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreEnvironmentsGetSettings: true,
			StoreCataloguePersonalRequiredList: true,
			StoreApprovalPolicyCovering:        true,
			StoreValuesPut:                     true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
		},
		// The config leg is where a copied/cloned config value is scanned
		// warn-only (#74, Surface 1); the secret leg never scans.
		events: []audit.EventType{audit.EventValueCopied, audit.EventScanningFindingWarned},
	},

	// Phase 1's read. HUMAN-ONLY: `import` joins `adopt`, `scaffold`,
	// `values import` and `login` on the human-only list, so a machine
	// credential is refused here rather than being allowed to author a
	// migration's artifacts.
	OpImportPresence: {
		class: ClassTenant,
		level: domain.LevelEnv,
		// The import-paths ADR's split formula is project-scoped structure read ∧
		// read(E) per consulted environment. Grants inherit downward, so
		// read@project subsumes read@environment on the same chain — the env
		// conjunct is never independently deniable and the registry carries
		// the minimal equivalent: read@project alone. An environment-only
		// reader still fails it, which is what keeps the response's
		// project-schema facts (declared types, catalogue revision, token
		// movement) off the environment-scoped read surface.
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreValuesList: true,
			// The catalogue revision is the definitions revision the run
			// manifest pins: phase 2 refuses a run whose declarations moved.
			StoreCatalogueRevisionGet: true,
		},
		auditedNone: true,
	},
	// Phase 2's write. Same formula as `value.set`, same store surface, plus
	// the catalogue revision the precondition compares. Human-only and strict.
	OpValueImport: {
		class: ClassTenant,
		level: domain.LevelEnv,
		// read@project on top of value.set's formula: strict import's response
		// (imported / skipped / rejected-by-name) is a presence-and-catalogue
		// read even without a manifest, and presence is read-gated everywhere
		// else — a write-only editor (edit ∧ publish, no read) must not be
		// able to enumerate declarations or set/absent state by probing the
		// import verb. Write-only rotation keeps `values set`, which answers
		// nothing about prior state.
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelProject},
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentParametersGet: true,
			StoreProjectsLock:             true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreCatalogueRevisionGet: true,
			StoreCataloguePersonalRequiredList: true,
			StoreValuesList:                    true, StoreValuesPut: true,
			StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
		},
		// The writes land as ordinary value writes, so they emit the ordinary
		// event: a trail that spelled an imported write differently would make
		// "which principal set this value" answerable only by knowing how it
		// arrived. The import as a RUN is recorded by its own event beside it.
		events: []audit.EventType{audit.EventValueSet, audit.EventValueImported, audit.EventScanningFindingWarned},
	},

	// DRAFTS AND PUBLISHING (#51).
	//
	// `edit` ALONE stages. The permission-model ADR is explicit that `edit` confers
	// no delivery power and that a draft is never a disclosure, so staging must
	// not require `publish` -- edit-without-publish is the zero-machinery
	// propose-and-review baseline. #151 adds a policy-bound approval ENGINE on
	// top (declared amendment 3, mvp-boundary): staging is still `edit@env`
	// only; a covering policy gates the PUBLISH, never the stage.
	OpValueStage: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapEdit, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreProjectsLock: true, StoreCatalogueList: true,
			StoreValuesGet: true, StoreSnapshotsLatest: true,
			// The advisory verdict the stage answers with (#1799).
			StoreCataloguePresenceList: true,
			StorePendingStage:          true, StoreAuditTenantInsert: true,
			StorePendingCountForProjectExcludingCell: true,
			// The environment-scoped Surface-1 config-value ingress is where the
			// scanner runs (#74, ADR section 7 warn transaction): the sticky-match
			// lookup that suppresses a re-warn, and the "keep as config" dismissal
			// this same principal records under the write authority they already
			// hold. The full scan/dismiss wiring lands with the scanning stream;
			// this is the store authority that write path needs.
			StoreScanningDismissalsExists: true, StoreScanningDismissalsInsert: true,
			StoreKeysAssertActiveDEKVersion: true,
		},
		destructive: true,
		events:      []audit.EventType{audit.EventValueStaged, audit.EventScanningFindingWarned, audit.EventScanningFindingDismissed},
	},
	// `value.discard` removes the caller's own pending drafts. It is `edit`,
	// like the stage it undoes, and it moves no published state.
	OpValueDiscard: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapEdit, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreProjectsLock: true, StoreCatalogueList: true,
			StorePendingListForOwnerInEnvironment: true, StorePendingDiscard: true,
			StoreAuditTenantInsert: true,
		},
		destructive: true,
		events:      []audit.EventType{audit.EventValueDiscarded},
	},
	// The audit row of a successful MCP read (#1825), at the reads' own formula
	// and, like the project metadata reads, reachable by metadata navigation.
	OpMCPReadRecordProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventMCPRead},
	},
	OpMCPReadRecordEnvironment: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventMCPRead},
	},
	// `value.validate` runs the publish-time schema and presence checks and
	// the Surface-1 scanner over a caller-supplied proposed change and reports
	// the verdict; it stages nothing, mints no acknowledgement, and records no
	// dismissal. Its only write is its own audit event, which is why it derives
	// ReadOnly=false rather than being pinned read-only (mcp-write ADR).
	OpValueValidate: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapEdit, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreCataloguePresenceList: true,
			StoreCataloguePersonalRequiredList: true,
			StoreEnvironmentParametersGet:      true, StoreAuditTenantInsert: true,
		},
		destructive: false,
		events:      []audit.EventType{audit.EventValueChangeValidated},
	},
	// `publish` alone commits. It reaches everything a materialization touches
	// because it IS the materialization: the published cells, the immutable
	// snapshot, its entries, its lineage, and the drafts it consumes.
	OpValuePublish: {
		class:              ClassTenant,
		level:              domain.LevelEnv,
		formula:            Formula{{Cap: domain.CapPublish, At: domain.LevelEnv}},
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreProjectsLock: true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreCatalogueRevisionGet: true,
			StoreCataloguePersonalRequiredList: true,
			StoreValuesList:                    true, StoreValuesPut: true, StoreValuesClear: true,
			StorePendingListForOwner: true, StorePendingListMarkers: true,
			StorePendingDiscard:  true,
			StoreSnapshotsLatest: true, StoreSnapshotsEntries: true,
			StoreSnapshotsInsert: true, StoreSnapshotsInsertEntry: true, StoreEnvironmentParametersGet: true,
			StoreSnapshotsRecordSecretValueOccurrence: true,
			StoreSnapshotsInsertChange:                true,
			StoreAdaptersEnqueuePublished:             true,
			StoreKeysAssertActiveDEKVersion:           true,
			StoreAuditTenantInsert:                    true,
			// Per-project storage high-water (#185): the two byte sums read
			// before the project's payload advances, to refuse a publish into a
			// project already at the 4 GiB high-water.
			StoreValuesPayloadBytesForProject:    true,
			StoreSnapshotsPayloadBytesForProject: true,
			// Secret-change approvals (#151): the covering-policy lookup that
			// gates the publish, request creation when a policy covers the env
			// but no completed approval is presented, and the merge / bypass
			// resolution when one is. All ride THIS chokepoint so approval is
			// never a second mutation path. The SCIM reads re-resolve a
			// group-approver's live eligibility at merge time.
			StoreApprovalPolicyCovering:     true,
			StoreApprovalPolicyGet:          true,
			StoreApprovalRequestInsert:      true,
			StoreApprovalRequestGet:         true,
			StoreApprovalRequestUpdateState: true,
			StoreApprovalVoteList:           true,
			StoreApprovalApproverList:       true,
			StoreApprovalBypasserGet:        true,
			StoreSCIMUserByAccount:          true,
			StoreSCIMMembershipsForUser:     true,
		},
		events: []audit.EventType{
			audit.EventRevisionPublished,
			// The per-key delivery facts: a publish is where a cell starts and
			// stops delivering, so the two transition events are emitted here.
			audit.EventValueSet, audit.EventValueCleared,
			audit.EventAdapterSyncRequested, audit.EventAdapterSuperseded,
			// The declassification warn (#74, ADR §5): a secret→config
			// reclassification re-materialises the key's occurrences as config and
			// scans each warn-only. §5 fixes finding_warned at ENV scope (the
			// value's owning environment), so the event commits under a
			// per-environment publish proof — the same env-scoped `publish`
			// authority the reclassification's fan-out already exercises — not the
			// project-scoped reclassify proof.
			audit.EventScanningFindingWarned,
			// Secret-change approvals (#151): a publish into a policy-covered
			// environment either creates a request, merges an approved one,
			// invalidates a stale one, or is an emergency bypass. Every one of
			// those outcomes is recorded from this chokepoint.
			audit.EventApprovalRequested,
			audit.EventApprovalMerged,
			audit.EventApprovalInvalidated,
			audit.EventApprovalBypassed,
		},
	},

	// Internal schema refreshes never consume drafts or write values. Empty
	// target cells additionally require an absence check at the chokepoint.
	OpKeySchemaPublishEmpty: {
		class: ClassTenant, level: domain.LevelEnv,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreCataloguePresenceList: true, StoreCatalogueRevisionGet: true,
			StoreCataloguePersonalRequiredList: true,
			StoreValuesList:                    true, StoreSnapshotsLatest: true, StoreSnapshotsEntries: true,
			StoreSnapshotsInsert: true, StoreSnapshotsInsertEntry: true,
			StoreSnapshotsRecordSecretValueOccurrence: true, StoreSnapshotsInsertChange: true,
			StoreEnvironmentParametersGet: true, StoreAdaptersEnqueuePublished: true,
			StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
			StoreValuesPayloadBytesForProject: true, StoreSnapshotsPayloadBytesForProject: true,
		},
		events: []audit.EventType{audit.EventRevisionPublished, audit.EventValueSet, audit.EventValueCleared, audit.EventAdapterSyncRequested, audit.EventAdapterSuperseded},
	},
	OpKeySchemaPublishValues: {
		class: ClassTenant, level: domain.LevelEnv,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelEnv}, {Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StoreCataloguePresenceList: true, StoreCatalogueRevisionGet: true,
			StoreCataloguePersonalRequiredList: true,
			StoreValuesList:                    true, StoreSnapshotsLatest: true, StoreSnapshotsEntries: true,
			StoreSnapshotsInsert: true, StoreSnapshotsInsertEntry: true,
			StoreSnapshotsRecordSecretValueOccurrence: true, StoreSnapshotsInsertChange: true,
			StoreEnvironmentParametersGet: true, StoreAdaptersEnqueuePublished: true,
			StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
			StoreValuesPayloadBytesForProject: true, StoreSnapshotsPayloadBytesForProject: true,
		},
		events: []audit.EventType{audit.EventRevisionPublished, audit.EventValueSet, audit.EventValueCleared, audit.EventAdapterSyncRequested, audit.EventAdapterSuperseded},
	},

	// SECRET-CHANGE APPROVALS (#151).
	//
	// The engine adds NO new authorization scope and NO new disclosure path.
	// Policy administration is `project-settings`; a request read and a vote are
	// gated by `publish@env` (only a principal who could publish here may see or
	// act on the review queue). The merge and the emergency bypass DECISIONS are
	// not operations here at all: they ride the ordinary OpValuePublish
	// chokepoint with an added live conjunct (approvalGate), exactly as
	// machineRevealWithdrawn adds a conjunct to reveal. OpApprovalVote and
	// OpApprovalBypass exist as the operations the two new reauthentication
	// purposes bind to and as the carriers for their audit events.
	OpApprovalPolicyWrite: {
		class: ClassTenant,
		level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapProjectSettings, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{
			StoreApprovalPolicyInsert: true, StoreApprovalPolicyGet: true,
			StoreApprovalPolicyList: true, StoreApprovalPolicyUpdate: true,
			StoreApprovalPolicyDelete:   true,
			StoreApprovalApproverInsert: true, StoreApprovalApproverList: true,
			StoreApprovalApproverClear:  true,
			StoreApprovalBypasserInsert: true, StoreApprovalBypasserList: true,
			StoreApprovalBypasserClear: true,
			// An enabled policy pauses the covered environments' active rotations
			// (#148): an unattended publish would become an approval request.
			StoreRotationsPauseForEnvironment: true,
			StoreAuditTenantInsert:            true,
		},
		// A policy change bumps its version; every active request pinned to the
		// old version fails closed and is invalidated the next time it is voted
		// on or merged (the invalidated event is emitted there, under the
		// env-scoped proof those paths carry). The project-scoped policy proof
		// deliberately does not reach into env-scoped request rows.
		events: []audit.EventType{
			audit.EventApprovalPolicyChanged, audit.EventRotationConfigured,
		},
	},
	OpApprovalPolicyRead: {
		class: ClassTenant,
		level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapProjectSettings, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{
			StoreApprovalPolicyGet: true, StoreApprovalPolicyList: true,
			StoreApprovalApproverList: true, StoreApprovalBypasserList: true,
			StoreAuditTenantInsert: true,
		},
		// project-settings is not a read capability, so this inspect cannot be
		// audited-none; it emits a listing event like OpCredentialList does.
		events: []audit.EventType{audit.EventApprovalPolicyRead},
	},
	// Reading the review queue for an environment is gated by read@env -- anyone
	// who may see the environment may see whether a change to it is under review
	// and who has signed off; the queue carries no value plaintext. A pure read
	// under a read conjunction, so audited-none like every other such read.
	OpApprovalRequestRead: {
		class:       ClassTenant,
		level:       domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		auditedNone: true,
		storeOps: map[StoreOp]bool{
			StoreApprovalRequestGet: true, StoreApprovalRequestList: true,
			StoreApprovalVoteList: true, StoreApprovalPolicyGet: true,
			StoreApprovalPolicyCovering: true, StoreApprovalApproverList: true,
			StoreApprovalBypasserList: true,
			StoreSCIMUserByAccount:    true, StoreSCIMMembershipsForUser: true,
		},
	},
	OpApprovalVote: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		// A caller who holds publish@env but is not a currently-eligible
		// approver, or is the requester under a no-self-approval policy, is
		// refused AFTER the grant check with ErrUnauthorized (403). That is a
		// post-grant refusal, so the 403 the contract declares is reachable.
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreApprovalRequestGet: true, StoreApprovalRequestUpdateState: true,
			StoreApprovalVoteGet: true, StoreApprovalVoteInsert: true,
			StoreApprovalVoteList: true, StoreApprovalPolicyGet: true,
			StoreApprovalApproverList: true,
			// A vote recomputes the requester's exact live publish preview before
			// recording the decision, then invalidates the request on drift.
			StorePendingListForOwner: true, StorePendingListMarkers: true,
			StoreCatalogueList: true, StoreCatalogueRevisionGet: true,
			StoreSnapshotsLatest: true,
			// Live eligibility for a SCIM-group approver: the voter's account,
			// their provisioned user in the binding, and its group memberships.
			StoreSCIMUserByAccount: true, StoreSCIMMembershipsForUser: true,
			StoreAuditTenantInsert: true,
		},
		// A vote on a request whose policy version has moved (or whose selection
		// no longer matches) invalidates it and fails closed, emitting the
		// invalidated event from this env-scoped proof.
		events: []audit.EventType{audit.EventApprovalVoted, audit.EventApprovalInvalidated},
	},
	// OpApprovalBypass is the reauthentication purpose + audit carrier for the
	// emergency bypass. The publish itself authorizes OpValuePublish; the bypass
	// conjunct checks named-bypasser membership and consumes a PurposeBypass
	// ceremony. It is registered with the same publish formula so the reauth
	// binding resolves, and its events are emitted from the publish bypass path.
	OpApprovalBypass: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreApprovalBypasserGet: true, StoreApprovalRequestGet: true,
			StoreApprovalRequestUpdateState: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventApprovalBypassed},
	},

	// APPROVAL-MEDIATED TEMPORARY ACCESS (#152).
	//
	// Temporary access adds NO new authorization scope and no new capability:
	// an approved request writes environment-scoped rows of existing
	// capabilities, with an absolute expiry, into access_grants, which the
	// chokepoint's own grant lookup reads (expired rows are filtered by the
	// transaction clock). The grant writes ride the resolution surface under
	// the operation proved here, exactly as grant.create's do.
	OpAccessPolicyWrite: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreAccessPolicyInsert: true, StoreAccessPolicyGet: true,
			StoreAccessPolicyList: true, StoreAccessPolicyUpdate: true,
			StoreAccessPolicyDelete: true, StoreAccessPolicyCovering: true,
			StoreAccessApproverInsert: true, StoreAccessApproverList: true,
			StoreAccessApproverClear:  true,
			StoreAccessBypasserInsert: true, StoreAccessBypasserList: true,
			StoreAccessBypasserClear: true,
			StoreAuditTenantInsert:   true,
		},
		// A policy change bumps its version; open requests pinned to the old
		// version are invalidated at their next decision (from the env-scoped
		// proof those paths carry). Granted access keeps its absolute expiry.
		events: []audit.EventType{audit.EventAccessPolicyChanged},
	},
	// manage-members is not a read capability, so the administrative inspect
	// emits a listing event rather than being audited-none.
	OpAccessPolicyRead: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreAccessPolicyGet: true, StoreAccessPolicyList: true,
			StoreAccessApproverList: true, StoreAccessBypasserList: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventAccessPolicyRead},
	},
	OpAccessRequestCreate: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		// A request the covering policy does not admit (no policy, disabled,
		// capability not requestable, duration over the cap) is refused after
		// the grant check, by name.
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreAccessPolicyCovering: true, StoreAccessRequestInsert: true,
			StoreAccessRequestGet: true, StoreAccessVoteList: true,
			StoreAccessPolicyRead: true, StoreAccessApproverList: true,
			StoreSCIMUserByAccount: true, StoreSCIMMembershipsForUser: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventAccessRequested},
	},
	// The request queue and the covering policy summary are visible to anyone
	// who may see the environment; they carry no value material. A pure read
	// under a read conjunction, so audited-none.
	OpAccessRequestRead: {
		class:       ClassTenant,
		level:       domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		auditedNone: true,
		storeOps: map[StoreOp]bool{
			StoreAccessRequestGet: true, StoreAccessRequestList: true,
			StoreAccessVoteListBatch: true, StoreAccessPolicyRead: true,
			StoreAccessPolicyReadCovering: true, StoreAccessApproverList: true,
			StoreAccessBypasserGet: true,
			StoreSCIMUserByAccount: true, StoreSCIMMembershipsForUser: true,
		},
	},
	// A vote. The voter must additionally be a currently-eligible approver and
	// able to grant every requested capability themselves; otherwise a
	// reachable 403 after the grant check. The quorum-reaching approve writes
	// the time-bound grant rows in this same transaction.
	OpAccessVote: {
		class:              ClassTenant,
		level:              domain.LevelEnv,
		formula:            Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreAccessRequestGet: true, StoreAccessRequestGrant: true,
			StoreAccessRequestResolve: true, StoreAccessVoteGet: true,
			StoreAccessVoteInsert: true, StoreAccessVoteList: true,
			StoreAccessPolicyRead: true, StoreAccessPolicyCovering: true, StoreAccessApproverList: true,
			StoreSCIMUserByAccount: true, StoreSCIMMembershipsForUser: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{
			audit.EventAccessVoted, audit.EventAccessGranted, audit.EventAccessInvalidated,
		},
	},
	// The requester withdraws their own open request.
	OpAccessCancel: {
		class:              ClassTenant,
		level:              domain.LevelEnv,
		formula:            Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreAccessRequestGet: true, StoreAccessRequestResolve: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventAccessCancelled},
	},
	// Early revocation of granted access: by the holder, by an eligible
	// approver of the policy, or by a member manager of the project. Narrowing
	// authority settles the holder's sessions in the same transaction.
	OpAccessRevoke: {
		class:              ClassTenant,
		level:              domain.LevelEnv,
		formula:            Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreAccessRequestGet: true, StoreAccessRequestResolve: true,
			StoreAccessPolicyRead: true, StoreAccessApproverList: true,
			StoreSCIMUserByAccount: true, StoreSCIMMembershipsForUser: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventAccessRevoked},
	},
	// Emergency access: a named bypasser takes the policy's capabilities
	// without the quorum, with current reauthentication and a reason, for a
	// bounded duration. The reauthentication purpose `access` binds here.
	OpAccessBypass: {
		class:              ClassTenant,
		level:              domain.LevelEnv,
		formula:            Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		postGrantForbidden: true,
		storeOps: map[StoreOp]bool{
			StoreAccessPolicyCovering: true, StoreAccessPolicyReadCovering: true, StoreAccessBypasserGet: true,
			StoreAccessRequestInsert: true, StoreAccessRequestGet: true,
			StoreCatalogueList:     true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventAccessBypassed},
	},

	// The export triple. `read` alone exports `config` plaintext and `secret`
	// write-presence; the reveal legs are evaluated only where the material
	// they govern is actually present.
	OpValueExport: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreSnapshotsLatest: true, StoreSnapshotsAtRevision: true,
			StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true,
			StoreSnapshotsSecretValueOccurrenceIDsIn: true, StoreCatalogueList: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValuesExported},
	},
	OpValueExportReveal: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreSnapshotsLatest: true, StoreSnapshotsAtRevision: true,
			StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true,
			StoreSnapshotsSecretValueOccurrenceIDsIn: true, StoreCatalogueList: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueRevealed, audit.EventValuesExported},
	},
	OpValueExportRevealHistory: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapRevealHistory, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreSnapshotsLatest: true, StoreSnapshotsAtRevision: true,
			StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true,
			StoreSnapshotsSecretValueOccurrenceIDsIn: true, StoreCatalogueList: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventValueRevealed, audit.EventValuesExported},
	},
	// History is lineage: numbers, publishers, timestamps and which keys moved.
	// It never carries a value, so it rides `read` like any other browse verb.
	// `rotate-token-key` is instance-class: the root token key belongs to the
	// instance, not to a tenant, so there is no tenant object whose
	// nonexistence a refusal could mimic.
	OpRotateTokenKey: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapRotateDEK, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysRotateTokenKey:  true,
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventTokenKeyRotated},
	},
	// `rotate-scanning-key` (secret-scanning ADR section 4), modelled precisely
	// on rotate-token-key: same instance class, same `rotate-dek` authority. It
	// retires the scanning-fingerprint key and drops EVERY dismissal row in the
	// one transaction — old fingerprints are unrecomputable under the new key,
	// so keeping the rows would silently suppress warns that must now re-fire.
	OpRotateScanningKey: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapRotateDEK, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysRotateScanningKey:       true,
			StoreScanningDismissalsDeleteAll: true,
			StoreAuditInstanceInsert:         true,
		},
		events: []audit.EventType{audit.EventScanningKeyRotated},
	},
	// rotate-dek is instance-class for the same reason rotate-token-key is: a
	// DEK belongs to the instance's crypto hierarchy, not to a tenant, so a
	// refusal mimics no tenant object's nonexistence. Its own capability,
	// separate grant — the post-compromise recovery order runs each rotation
	// under a distinct authority.
	OpRotateDEK: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapRotateDEK, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysRotateDEK:       true,
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventDEKRotated},
	},
	// reencrypt --project: tenant-class, project depth, instance-level reencrypt
	// capability (an operator holding reencrypt@instance may walk any project).
	// The @None atom truncates the chain to empty, so the instance grant covers
	// it; the resolved project chain still binds the value store ops.
	OpReencryptProject: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapReencrypt, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StorePersonalValuesReencryptList:      true,
			StorePersonalValuesReencrypt:          true,
			StoreValuesListForReencrypt:           true,
			StoreValuesReencrypt:                  true,
			StoreSnapshotsListForReencrypt:        true,
			StoreSnapshotsReencrypt:               true,
			StorePendingListForReencrypt:          true,
			StorePendingReencrypt:                 true,
			StoreAdaptersListForReencrypt:         true,
			StoreAdaptersReencrypt:                true,
			StoreAdaptersListMovesForReencrypt:    true,
			StoreAdaptersReencryptMove:            true,
			StoreDynamicProvidersListForReencrypt: true,
			StoreDynamicProvidersReencrypt:        true,
			StoreSSHListCAKeysForReencrypt:        true,
			StoreSSHReencryptCAKey:                true,
			StoreTransitVersionsListForReencrypt:  true,
			StoreTransitVersionsReencrypt:         true,
			StoreKeysAssertActiveDEKVersion:       true,
			StoreKeysRetireRetiringTier3:          true,
			StoreReencryptSuccessWrite:            true,
			StoreAuditTenantInsert:                true,
		},
		events: []audit.EventType{audit.EventReencryptCompleted},
	},
	// reencrypt --instance: instance-class (the six credential tables carry no
	// tenant chain), instance-level reencrypt capability.
	OpReencryptInstance: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapReencrypt, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreReencryptListPasswordCreds: true, StoreReencryptPasswordCred: true,
			StoreReencryptListTotpCreds: true, StoreReencryptTotpCred: true,
			StoreReencryptListRecoveryCodes: true, StoreReencryptRecoveryCodes: true,
			StoreReencryptListOidcProviders: true, StoreReencryptOidcProvider: true,
			StoreReencryptListOidcLifecycleSecrets: true, StoreReencryptOidcLifecycleSecret: true,
			StoreReencryptListOauth2Providers: true, StoreReencryptOauth2Provider: true,
			StoreReencryptListSamlKeys: true, StoreReencryptSamlKey: true,
			StoreReencryptListSelfConfigSeedInputs: true, StoreReencryptSelfConfigSeedInput: true,
			StoreReencryptListPairingInvites: true, StoreReencryptPairingInvites: true,

			StoreReencryptListPairedConnections: true, StoreReencryptPairedConnections: true,
			StoreReencryptListRemotes: true, StoreReencryptRemote: true,
			StoreReencryptListPkiIssuers: true, StoreReencryptPkiIssuer: true,
			StoreKeysAssertActiveDEKVersion: true,
			StoreKeysRetireRetiringTier3:    true,
			StoreReencryptSuccessWrite:      true,
			StoreAuditInstanceInsert:        true,
		},
		events: []audit.EventType{audit.EventReencryptCompleted},
	},
	// rotate-master-key is instance-class: the master belongs to the instance's
	// crypto hierarchy. Its own capability, distinct from rotate-dek — the
	// recovery order runs master rotation under its own grant.
	OpRotateMasterKey: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapRotateMasterKey, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysRotateMasterKey: true,
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventMasterKeyRotated},
	},
	// rotate-root-key is instance-class: the root is the instance's, and one
	// capability authorizes all three phases. The store set carries prepare and
	// finalize; verify writes only its audit event.
	OpRotateRootKey: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapRotateRootKey, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreKeysRootRotatePrepare:  true,
			StoreKeysAssertRootKeyEpoch: true,
			StoreKeysRootRotateFinalize: true,
			StoreAuditInstanceInsert:    true,
		},
		events: []audit.EventType{
			audit.EventRootKeyRotationPrepared,
			audit.EventRootKeyRotationVerified,
			audit.EventRootKeyRotationFinalized,
		},
	},
	OpRevisionList: {
		class:       ClassTenant,
		level:       domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreSnapshotsListPage: true, StoreSnapshotsChangesInRange: true},
		auditedNone: true,
	},
	// `revision show` returns the change token, which is NON-SECRET metadata by
	// construction: keyed, un-invertible, and designed to travel in pod
	// annotations. It is not a reveal, and gating it on one would make the
	// operator's own change-detection value harder to read than the annotation
	// it lands in.
	OpRevisionShow: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreSnapshotsLatest: true, StoreSnapshotsAtRevision: true,
			StoreSnapshotsEntries: true, StoreSnapshotsChanges: true,
			StoreSnapshotsSecretValueOccurrenceIDsIn: true,
		},
		auditedNone: true,
	},
	// The caller-owned pending-draft preview. Ownership is a SQL filter, not
	// the authorization gate: config material is read-class exactly like its
	// published counterpart. Secret material is evaluated for its owner-only
	// advisory but never returned.
	OpValuePendingList: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentParametersGet: true,
			StoreCatalogueList:            true, StoreCataloguePresenceList: true, StorePendingListForOwnerInEnvironment: true,
			StoreCataloguePersonalRequiredList: true,
			// The MCP-bounded pending page (#629) reads the caller's drafts by
			// keyset and resolves its keys' names and classifications with
			// ListByID, both under this read authorization.
			StorePendingListForOwnerInEnvironmentPage: true, StoreCatalogueListByID: true, StoreCataloguePresenceForKeys: true,
		},
		auditedNone: true,
	},
	// The matrix signals, and the advisory channel's documented polling
	// fallback. Both signals degrade to write-presence for `secret` keys, which
	// is what `read` already covers.
	OpRevisionSignals: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueList: true, StorePendingListMarkers: true,
			StoreSnapshotsLatest: true, StoreSnapshotsChanges: true,
		},
		auditedNone: true,
	},
	OpRevisionRestore: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapEdit, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreProjectsLock: true, StoreCatalogueList: true,
			StoreCatalogueRevisionGet: true,
			StoreValuesList:           true, StoreSnapshotsLatest: true,
			StoreSnapshotsAtRevision: true, StoreSnapshotsEntries: true,
			StoreSnapshotsSecretValueOccurrenceIDsIn: true,
			StorePendingListForOwner:                 true, StorePendingListMarkers: true,
			StorePendingStage:               true,
			StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{
			audit.EventValueStaged, audit.EventRevisionRestoreStaged, audit.EventValueRevealed,
		},
	},
	OpRevisionRestoreHistory: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapRevealHistory, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{},
		events:   []audit.EventType{audit.EventValueStaged, audit.EventRevisionRestoreStaged},
	},
	OpRevisionRestoreCurrent: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapRead, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{},
		events:   []audit.EventType{audit.EventValueStaged, audit.EventRevisionRestoreStaged},
	},
	OpPinSet: {
		class: ClassTenant,
		level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapPin, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{
			StoreSnapshotsParameterContract: true,
			StoreOrgsGet:                    true, StoreProjectsGet: true, StoreProjectsLock: true, StoreCatalogueList: true,
			StoreCataloguePresenceList: true, StoreSnapshotsLatest: true,
			StoreCataloguePersonalRequiredList: true,
			StoreSnapshotsAtRevision:           true, StoreSnapshotsEntries: true, StoreSnapshotsList: true,
			StoreSnapshotsSecretValueOccurrenceIDsIn: true,
			StorePinsGetForWorkload:                  true, StorePinsCountProject: true,
			StorePinsInsert: true, StorePinsDelete: true, StorePinsList: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{
			audit.EventPinCreated, audit.EventPinReassigned, audit.EventPinRenewed,
			audit.EventPinExpiryRefused, audit.EventValueRevealed,
		},
	},
	OpPinSetHistory: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRevealHistory, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{},
		events: []audit.EventType{
			audit.EventPinCreated, audit.EventPinReassigned, audit.EventPinRenewed,
		},
	},
	OpPinList: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreOrgsGet: true, StoreProjectsGet: true, StoreSnapshotsList: true, StorePinsList: true,
		},
		auditedNone: true,
	},
	OpPinRelease: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapPin, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreOrgsGet: true, StoreOrgsLock: true, StoreProjectsGet: true, StoreProjectsLock: true,
			StoreSnapshotsList: true, StorePinsGetForWorkload: true, StorePinsList: true, StorePinsDelete: true,
			StoreRetentionSnapshotLock: true,
			StoreAuditTenantInsert:     true,
		},
		events: []audit.EventType{audit.EventPinReleased},
	},
	// The advisory channel touches no store operation at all: the events are
	// metadata the server already emitted, and every one of them is authorized
	// here before it is written to a stream.
	OpAdvisoryWatch: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{},
		auditedNone: true,
	},
	OpAdvisoryEvent: {
		class:       ClassTenant,
		level:       domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{},
		auditedNone: true,
	},

	OpKeyGroupCreate: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGroupCount: true,
			StoreCatalogueGroupCreate: true, StoreCatalogueRevisionBump: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventKeyGroupCreated, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	OpKeyGroupGet: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueGroupGet: true, StoreCatalogueList: true,
		},
		auditedNone: true,
	},
	OpKeyGroupList: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreCatalogueGroupList: true, StoreCatalogueList: true,
		},
		auditedNone: true,
	},
	OpKeyGroupRename: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGroupGet: true,
			StoreCatalogueGroupRename: true, StoreCatalogueList: true,
			// A group name is bundle desired state, so #70 advances the revision.
			StoreCatalogueRevisionBump: true,
			StoreAuditTenantInsert:     true,
		},
		events: []audit.EventType{audit.EventKeyGroupRenamed, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	// Deleting a group dissolves a coupling and releases its members; it never
	// deletes the keys it coupled, which is why ClearGroupMembers sits beside
	// the delete rather than a cascade doing it invisibly.
	OpKeyGroupDelete: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			// The semantic schema fan-out enumerates the project's
			// environments; each one is then authorized for `publish`
			// separately, immediately before commit.
			StoreEnvironmentsList: true,
			StoreProjectsGet:      true, StoreProjectsLock: true, StoreCatalogueGroupGet: true,
			StoreCatalogueList: true, StoreCatalogueGroupClearMembers: true,
			StoreCatalogueGroupDelete: true, StoreCatalogueRevisionBump: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventKeyGroupDeleted},
	},

	// The Folder aggregate (#48). Folders are organizational only: the
	// permission-model ADR forbids folder-scoped grants outright, and names the
	// folder path as `definitions-edit` territory. Every folder operation
	// therefore addresses PROJECT depth — there is no folder scope to address.
	// Folders are guarded by git-mode (StoreProjectsGet) like every other
	// definitions-edit write, but a folder is NOT a bundle entity — a folder path
	// rides on its keys — so folder writes advance no revision.
	OpFolderCreate: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreFoldersCreate: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFolderCreated, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	OpFolderGet: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreFoldersGet: true},
		auditedNone: true,
	},
	OpFolderList: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreFoldersList: true},
		auditedNone: true,
	},
	OpFolderRename: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreFoldersGet: true, StoreFoldersRename: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFolderRenamed, audit.EventScanningFindingBlocked, audit.EventScanningFindingOverridden},
	},
	OpFolderDelete: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapDefinitionsEdit, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreProjectsGet: true, StoreFoldersGet: true, StoreFoldersDelete: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFolderDeleted},
	},

	// Audit trail reads and exports (#45). Reading the trail is itself
	// audited, unconditionally — no toggle exists (audit-model ADR): the
	// query op emits its own event in the same transaction, the export pair
	// takes the INTENT/OUTCOME shape.
	OpAuditQueryOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantPage: true, StoreAuditTenantMaxSeq: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuditQuery},
	},
	OpAuditQueryProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantPage: true, StoreAuditTenantMaxSeq: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuditQuery},
	},
	OpAuditQueryEnv: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreAuditTenantPage: true, StoreAuditTenantMaxSeq: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuditQuery},
	},
	OpAuditExportOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantPage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuditExportStarted, audit.EventAuditExportCompleted},
	},
	OpAuditExportProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantPage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuditExportStarted, audit.EventAuditExportCompleted},
	},
	OpAuditExportEnv: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreAuditTenantPage: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAuditExportStarted, audit.EventAuditExportCompleted},
	},
	OpAuditInstanceQuery: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstancePage: true, StoreAuditInstanceMaxSeq: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventAuditQuery},
	},
	OpAuditInstanceExport: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapAuditRead, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstancePage: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventAuditExportStarted, audit.EventAuditExportCompleted},
	},

	// The grant surface (#55). The grant table is class=authn, so the writes
	// ride the enumerated resolution surface — authorize() reads grants to
	// mint a proof, and a grant write gated behind one would be a cycle. What
	// IS a store op here is the audit insert: the grant trail is tenant-owned
	// at org/project/env scope, instance-owned above it.
	OpGrantCreateOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: withCure(map[StoreOp]bool{StoreAuditTenantInsert: true}),
		// §2.4's deterministic cure runs inside this transaction, so its
		// events are reachable from this operation.
		events: append([]audit.EventType{
			audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},
	OpGrantCreateProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
			// A widening on a MACHINE principal is a second, separate fact:
			// the grant re-scopes every credential already in circulation.
			audit.EventMachineGrantWidened,
		},
	},
	// Env-addressed grants ask the PROJECT question: `manage-members` is not
	// grantable at environment scope, so the atom truncates the chain.
	OpGrantCreateEnv: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
			// A widening on a MACHINE principal is a second, separate fact:
			// the grant re-scopes every credential already in circulation.
			audit.EventMachineGrantWidened,
		},
	},
	OpGrantCreateInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		// §2.4's deterministic cure runs inside this transaction; an
		// INSTANCE-scope `manage-members` grant cures every org at once.
		events: append([]audit.EventType{
			audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},

	OpGrantRevokeOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		// A release that leaves the row alive (another origin kind still holds
		// it) is a MODIFICATION; only the release that deleted the row is a
		// revocation. Both are reachable from this operation.
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified},
	},
	OpRuleCreate: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		// A machine rule that makes plaintext newly reachable is a second
		// fact, as on the grant routes.
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventRuleCreated, audit.EventMachineGrantWidened},
	},
	OpRuleRevoke: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventRuleRevoked},
	},
	// Listing rules is the membership surface's other half and is audited
	// like the grant listing, with the membership read event.
	OpRuleListOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	OpRuleListProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	// "Who can...?" (ADR D10) discloses membership like the rule listing,
	// with the same authority and the same membership read event.
	OpRuleResolve: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	OpGrantRevokeProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		// A release that leaves the row alive (another origin kind still holds
		// it) is a MODIFICATION; only the release that deleted the row is a
		// revocation. Both are reachable from this operation.
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified},
	},
	OpGrantRevokeEnv: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		// A release that leaves the row alive (another origin kind still holds
		// it) is a MODIFICATION; only the release that deleted the row is a
		// revocation. Both are reachable from this operation.
		events: []audit.EventType{audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified},
	},
	OpGrantRevokeInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventGrantRevoked, audit.EventGrantModified},
	},

	// Listing is not `audited: none`: the permit rule admits only tenant-class
	// bare-`read` operations, and reading who can reach production secrets is
	// not that. It is audited as an ordinary trail query would be — through
	// the surrounding operation's own event, which for a pure list is the
	// grant.list event the service emits.
	OpGrantListOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	OpGrantListProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	OpGrantListInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},

	// Template application. Same formula as a create at the same depth,
	// because that is exactly what it is: the template name exists only
	// inside the expansion, and what lands is ordinary grants.
	OpTemplateApplyOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: withCure(map[StoreOp]bool{StoreAuditTenantInsert: true}),
		// §2.4's deterministic cure runs inside this transaction, so its
		// events are reachable from this operation.
		events: append([]audit.EventType{
			audit.EventGrantTemplateApplied, audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},
	OpTemplateApplyProject: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventGrantTemplateApplied, audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
			// A widening on a MACHINE principal is a second, separate fact:
			// the grant re-scopes every credential already in circulation.
			audit.EventMachineGrantWidened,
		},
	},
	OpTemplateApplyEnv: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventGrantTemplateApplied, audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
			// A widening on a MACHINE principal is a second, separate fact:
			// the grant re-scopes every credential already in circulation.
			audit.EventMachineGrantWidened,
		},
	},
	OpTemplateApplyInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		// §2.4's deterministic cure runs inside this transaction; an
		// INSTANCE-scope `manage-members` grant cures every org at once.
		events: append([]audit.EventType{
			audit.EventGrantTemplateApplied, audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},

	// Member invitation (#568). The optional template rides the SAME writer
	// the template operations use, so its events — and §2.4's cure — must be
	// reachable from these operations too: each is a superset of the template
	// operation at its depth plus the invitation record itself.
	OpMemberInviteOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: withCure(map[StoreOp]bool{StoreAuditTenantInsert: true}),
		events: append([]audit.EventType{
			audit.EventMemberInvited, audit.EventGrantTemplateApplied,
			audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},
	OpMemberRemoveOrg: {
		class:   ClassTenant,
		level:   domain.LevelOrg,
		formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{
			StoreAccessRequestActiveInOrg: true, StorePersonalReportHeldInOrg: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventGrantRevoked, audit.EventDeveloperCredentialRevoked},
	},
	OpMemberCancelAccessRequest: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAccessRequestResolve: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAccessCancelled},
	},
	OpMemberInviteInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events: append([]audit.EventType{
			audit.EventMemberInvited, audit.EventGrantTemplateApplied,
			audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},

	// Email invitation of an existing account (#1207). The table is class=authn,
	// so the reads and writes ride the proof-free resolution surface after the
	// operation authorizes; only the organisation-trail audit write is a store
	// op. The list is not audited-none: it is administrative information under
	// manage-members, recorded as the membership-surface read.
	OpEmailInvitationSend: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventMemberEmailInvited},
	},
	OpEmailInvitationList: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	OpEmailInvitationRevoke: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventMemberEmailInvitationRevoked},
	},
	OpEmailInvitationAccept: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: withCure(map[StoreOp]bool{StoreAuditTenantInsert: true}),
		events: append([]audit.EventType{
			audit.EventMemberEmailInvitationAccepted, audit.EventGrantTemplateApplied,
			audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
		}, grantCureEvents...),
	},

	// Registration policy (#606). The policy tables are class=authn, so the
	// read and the mutation ride the proof-free resolution surface AFTER the
	// operation authorizes the caller (provider administration's shape); only
	// the audit write is a store op. Neither read may be audited-none (the
	// formula is manage-members, not read), and the audit-model banner names
	// no registration read event, so the reads record the membership-surface
	// read the Members panel is part of.

	OpRegistrationPolicyGetOrg: {class: ClassTenant, level: domain.LevelOrg, formula: Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}}, storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true}, events: []audit.EventType{audit.EventGrantMembershipRead}},

	OpRegistrationPolicyPutOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRegistrationPolicyCreated, audit.EventRegistrationPolicyUpdated},
	},
	OpRegistrationPolicyDeleteOrg: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRegistrationPolicyDeleted, audit.EventRegistrationSignupExpired},
	},
	OpRegistrationPolicyGetInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventGrantMembershipRead},
	},
	OpRegistrationPolicyPutInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRegistrationPolicyCreated, audit.EventRegistrationPolicyUpdated},
	},
	OpRegistrationPolicyDeleteInstance: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapManageMembers, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRegistrationPolicyDeleted, audit.EventRegistrationSignupExpired},
	},

	// The protected flag and the per-environment reauthentication window.
	OpEnvSettingsRead: {
		class:       ClassTenant,
		level:       domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreEnvironmentsGetSettings: true},
		auditedNone: true,
	},
	OpEnvSettingsUpdate: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapProjectSettings, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreEnvironmentsGetSettings: true, StoreEnvironmentsSetSettings: true,
			StoreRotationsPauseForEnvironment: true,
			StoreAuditTenantInsert:            true,
		},
		// auth.effective_window_lowered is emitted by the LowerEffectiveWindow
		// library this knob calls (#54 B6) — declared here because #55 is the
		// caller the completeness invariant was waiting for.
		// Protecting an environment pauses its active rotations (#148): their
		// publishes would need a per-publish ceremony an unattended run cannot give.
		events: []audit.EventType{
			audit.EventReauthWindowChanged, audit.EventProtectedFlagChange,
			audit.EventAuthEffectiveWindowLowered, audit.EventRotationConfigured,
		},
	},
	OpOrgRetentionRead: {
		class:       ClassTenant,
		level:       domain.LevelOrg,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelOrg}},
		storeOps:    map[StoreOp]bool{StoreOrgsGet: true},
		auditedNone: true,
	},
	OpOrgRetentionUpdate: {
		class:   ClassTenant,
		level:   domain.LevelOrg,
		formula: Formula{{Cap: domain.CapProjectSettings, At: domain.LevelOrg}},
		storeOps: map[StoreOp]bool{
			StoreOrgsGet: true, StoreOrgsLock: true, StoreOrgsSetRetention: true, StoreProjectsList: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventOrgRetentionChanged},
	},
	OpProjectRetentionRead: {
		class:       ClassTenant,
		level:       domain.LevelProject,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelProject}},
		storeOps:    map[StoreOp]bool{StoreOrgsGet: true, StoreProjectsGet: true},
		auditedNone: true,
	},
	OpProjectRetentionUpdate: {
		class:   ClassTenant,
		level:   domain.LevelProject,
		formula: Formula{{Cap: domain.CapProjectSettings, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{
			StoreOrgsGet: true, StoreOrgsLock: true, StoreProjectsGet: true,
			StoreProjectsSetRetention: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventProjectRetentionChanged},
	},
	OpRetentionHealthRead: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreRetentionLastSuccess: true,
			StoreOpsDiagnosticsRead:   true,
			StoreAuditInstanceInsert:  true,
			// Adapter health counts (#157): the same operator read feeds
			// `hikyo doctor` and the label-free adapter gauges.
			StoreAdaptersHealthCounts: true,
			// Per-project storage high-water (#185): the operator health read
			// also reports the instance's peak stored project, for the 1 GiB warn.
			StoreValuesInstancePayloadByProject:    true,
			StoreSnapshotsInstancePayloadByProject: true,
			// Disaster-recovery health (#145): the same operator read reports
			// the latest export, the RPO verdict and the latest restore drill.
			StoreBackupStateGet: true,
		},
		events: []audit.EventType{audit.EventRetentionHealthRead},
	},
	OpUpdateStatusRead: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventUpdateStatusRead},
	},
	OpUpdateRequest: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventUpdateRequested, audit.EventUpdateOutcome},
	},
	OpUpdateJobRead: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventUpdateOutcome},
	},

	// Machine identities (#61). The service-account and credential tables are
	// class=authn, so their reads and writes ride the resolution surface for
	// the same reason grants do; what IS a store op is the audit insert.
	OpServiceAccountCreate: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventServiceAccountCreated},
	},
	// Listing is not `audited: none`: the permit rule admits only
	// tenant-class bare-`read` operations, and reading which credentials can
	// reach production is not that.
	OpServiceAccountList: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventCredentialsListed},
	},
	// Deletion is a NARROWING, so it stays under the plain capability with no
	// reveal conjunct — the ADR's symmetric limit, so incident response is
	// never gated on disclosure rights.
	OpServiceAccountDelete: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventServiceAccountDeleted, audit.EventCredentialRevoked,
		},
	},
	// Minting is where the reveal conjunct and the reauthentication conjunct
	// live, both evaluated in service.Identities over the resulting
	// post-state. This row is only the capability half.
	OpCredentialMint: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventCredentialMinted},
	},
	// The list replacement. This row is the capability half and the whole of
	// narrowing; widening additionally takes the mint's disclosure and
	// reauthentication conjuncts in service.Identities. The refusal events are
	// written by authentication, which has no operation yet; they are listed
	// here because this is the surface that causes them.
	OpServiceAccountNetworksSet: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventServiceAccountNetworksChanged, audit.EventNetworkRefused,
			audit.EventNetworkRefusalsSummarized,
		},
	},
	OpCredentialList: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventCredentialsListed},
	},
	// Revocation, and — via the same row — federated-binding DELETION and
	// restore-time RE-ACTIVATION. All three are narrowings over the same rows:
	// a binding is a credential, deleting one is revoking it, and re-activating
	// one only ever refuses tokens it would otherwise have accepted. One
	// formula, one place for it to be wrong.
	OpCredentialRevoke: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventCredentialRevoked, audit.EventBindingReactivated,
		},
	},
	// Not `audited: none`: the default-deny permit rule admits only
	// tenant-class bare-`read` operations, and reading the instance's
	// credential governance is neither. Same shape as the OIDC provider read.
	OpDeveloperCredentialMint: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}, {Cap: domain.CapReveal, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true, StoreSnapshotsLatest: true, StoreSnapshotsEntries: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialMinted, audit.EventDeveloperCredentialMintRefused},
	},
	OpDeveloperCredentialListProject: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialsListed},
	},
	OpDeveloperCredentialRevokeProject: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialRevoked},
	},
	OpDeveloperCredentialPolicyRead: {
		class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialPolicyRead},
	},
	OpDeveloperCredentialPolicyUpdate: {
		class: ClassInstance, formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventDeveloperCredentialPolicyChanged},
	},
	OpCredentialPolicyRead: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventCredentialPolicyRead},
	},
	OpCredentialPolicyUpdate: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		// Two events, because this operation has two outcomes. A TIGHTENING
		// the actor has not confirmed changes no policy but enumerates every
		// live credential in the instance to them, and an instance-wide
		// credential enumeration with no record of who asked is the gap that
		// event closes.
		events: []audit.EventType{
			audit.EventCredentialPolicyChanged, audit.EventCredentialPolicyRead,
		},
	},

	// OIDC federation (#62). The issuer rows are instance-class under
	// `instance-config`, like every other instance knob; the federation tables
	// are class=authn, so their reads and writes ride the resolution surface and
	// what IS a store op is the audit insert.
	OpFederationIssuerCreate: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventFederationIssuerChanged},
	},
	OpFederationIssuerUpdate: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventFederationIssuerChanged},
	},
	OpFederationIssuerDelete: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventFederationIssuerChanged},
	},
	// Not `audited: none`: the permit rule admits only tenant-class bare-`read`
	// operations, and reading which external authorities the instance trusts to
	// name principals is neither.
	OpFederationIssuerList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventFederationIssuerRead},
	},
	// The binding mint. This row is the capability half only: the post-state
	// disclosure conjunct and the reauthentication conjunct are evaluated in
	// service.Federation, over a set computed from the resulting state, which no
	// static (capability, level) atom can express.
	OpBindingCreate: {
		class:    ClassTenant,
		level:    domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventBindingCreated, audit.EventCredentialRevoked,
		},
	},
	// The machine fetch. Bare `read` at environment depth — the same formula the
	// delivering path uses, because they ARE the same path: a caller who lost
	// `read` gets the uniform nonexistent answer, never "current".
	//
	// It reads the key catalogue through the proof-carrying store, so those
	// store ops are named here as well as the audit insert.
	OpDeliveryFetch: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreKeysActiveTokenKeyForReceipt: true,
			StoreSnapshotsLatest:              true, StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true,
			StoreSnapshotsAtRevision: true, StorePinsGetForWorkload: true,
			// A workload bound to a file target (#164) is delivered that
			// target's key selection only.
			StoreFileTargetsForPrincipal: true, StoreFileTargetsKeys: true,
			StoreCatalogueList:                 true,
			StoreCatalogueDeprecatedIDs:        true,
			StoreCataloguePresenceList:         true,
			StoreCataloguePersonalRequiredList: true,
			StoreCatalogueRevisionGet:          true,
			StoreAuditTenantInsert:             true,
			// The personal overlay (#1235): only a developer credential's proof
			// carries an owner whose rows these return.
			StorePersonalValuesListOwn: true, StorePersonalValueNoticesListOwn: true,
		},
		events: []audit.EventType{audit.EventDeliveryFetched, audit.EventDisclosure, audit.EventPersonalValueDelivered},
	},
	OpDeliveryReconcileOffline: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreKeysActiveTokenKeyForReceipt: true,
			StoreAuditClaimOfflineRecord:      true,
			StoreAuditTenantInsert:            true,
		},
		events: []audit.EventType{
			audit.EventOfflineRecordsReconciled, audit.EventValueRevealed,
		},
	},
	// Delivery-target reports (#788). The report upserts one latest-state row;
	// the tombstone deletes it. Neither emits an event for an accepted repeat
	// report (ADR D8): only a new row, a tombstone and each refusal are
	// recorded. An authorization refusal is the chokepoint's own denial.
	OpDeliveryTargetReport: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapReportDeliveryStatus, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreDeliveryTargetsGet: true, StoreDeliveryTargetsCountPrincipal: true,
			StoreDeliveryTargetsInsert: true, StoreDeliveryTargetsUpdate: true,
			StoreDeliveryTargetsRecordRefusal: true, StoreDeliveryTargetsRecordQuota: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventDeliveryTargetCreated, audit.EventDeliveryTargetRefused},
	},
	OpDeliveryTargetTombstone: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapReportDeliveryStatus, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreDeliveryTargetsGet: true, StoreDeliveryTargetsDelete: true,
			StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventDeliveryTargetTombstoned},
	},
	// The list is metadata under `read` (D7) and a pure read: the trail would
	// only duplicate it.
	OpDeliveryTargetList: {
		class:   ClassTenant,
		level:   domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StoreDeliveryTargetsList: true, StoreDeliveryTargetsQuotaNotices: true,
			StoreDeliveryTargetsLastFetch: true,
		},
		auditedNone: true,
	},
	// --- SCIM provisioning (#73) ---------------------------------------------
	//
	// Every row below is ClassTenant at org depth: a binding a caller may not
	// reach answers byte-identically to one that is not there, which is what
	// keeps the mount from being a cross-org oracle.
	//
	// The store-op sets are COMPOSED from named groups rather than enumerated
	// per row. One SCIM operation touches a dozen store methods — the binding
	// read, the attention bookkeeping every path shares, the directory reads a
	// render needs — and enumerating them per row is how one row silently ends
	// up narrower than the code it authorizes, which shows up as a runtime
	// boundary refusal rather than a compile error.

	// A binding lets the org attach any account that signs in through an
	// instance-wide provider, so creating one also takes the authority that
	// administers providers. Everything after creation is the org's own.
	OpSCIMBindingCreate: {
		class: ClassTenant,
		level: domain.LevelOrg,
		formula: Formula{
			{Cap: domain.CapInstanceConfig, At: domain.LevelNone},
			{Cap: domain.CapManageMembers, At: domain.LevelOrg},
		},
		storeOps: scimOps(scimBase, scimAttentionReadOps, map[StoreOp]bool{StoreSCIMCreateBinding: true}),
		events: []audit.EventType{
			audit.EventSCIMBindingCreated, audit.EventGrantCreated,
			audit.EventSCIMAttentionEntered,
		},
	},
	OpSCIMBindingGet: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimAttentionReadOps),
		events:   []audit.EventType{audit.EventSCIMAdminRead, audit.EventSCIMAttentionEntered, audit.EventSCIMAttentionCleared},
	},
	OpSCIMBindingList: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimAttentionReadOps, map[StoreOp]bool{StoreSCIMBindings: true}),
		events:   []audit.EventType{audit.EventSCIMAdminRead, audit.EventSCIMAttentionEntered, audit.EventSCIMAttentionCleared},
	},
	// The §6 state machine, in one transaction and in the ADR's order:
	// credentials dead, origins released, connection retired, directory and
	// mapping table gone, binding row gone. Identity links are untouched — they
	// are account property, exactly as they would be had the user been invited.
	OpSCIMBindingDelete: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimDirectoryOps, scimTeardownOps, scimCredentialOps),
		events: []audit.EventType{
			audit.EventSCIMBindingDeleted, audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified,
			audit.EventSCIMLockoutRetention, audit.EventSCIMAttentionEntered,
			audit.EventSCIMAttentionCleared,
		},
	},

	// Mapping authoring is where the blast-radius moment lives (§3): the same
	// transaction that shows the human the consequence language creates the
	// origins for every member the group ALREADY has.
	OpSCIMMappingCreate: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimDirectoryOps, scimMappingWriteOps),
		events: []audit.EventType{
			audit.EventSCIMMappingCreated, audit.EventGrantCreated, audit.EventGrantModified,
			audit.EventSCIMLockoutRetentionReleased, audit.EventSCIMAttentionCleared,
		},
	},
	OpSCIMMappingUpdate: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimDirectoryOps, scimMappingWriteOps),
		events: []audit.EventType{
			audit.EventSCIMMappingUpdated, audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified,
			audit.EventGrantRevoked, audit.EventSCIMLockoutRetention,
			audit.EventSCIMLockoutRetentionReleased, audit.EventSCIMAttentionEntered,
			audit.EventSCIMAttentionCleared,
		},
	},
	OpSCIMMappingDelete: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimDirectoryOps, scimMappingWriteOps),
		events: []audit.EventType{
			audit.EventSCIMMappingDeleted, audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified,
			audit.EventSCIMLockoutRetention, audit.EventSCIMAttentionEntered,
			audit.EventSCIMAttentionCleared,
		},
	},
	OpSCIMMappingList: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, map[StoreOp]bool{StoreSCIMMappings: true}),
		events:   []audit.EventType{audit.EventSCIMAdminRead},
	},

	// Credential administration. The credential rows are class=authn and ride
	// the resolution surface after this gate — the same shape OIDC and SAML
	// provider administration take — so the store ops here are the binding read
	// and the attention bookkeeping, plus the audit write.
	OpSCIMCredentialMint: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimCredentialOps),
		events: []audit.EventType{
			audit.EventSCIMCredentialMinted, audit.EventSCIMCredentialRotated,
		},
	},
	OpSCIMCredentialGet: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimCredentialOps),
		events:   []audit.EventType{audit.EventSCIMAdminRead},
	},
	OpSCIMCredentialList: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimCredentialOps),
		events:   []audit.EventType{audit.EventSCIMAdminRead},
	},
	// The incident owner confirms a revoke by one by-id read of the org's
	// credential under this operation (#1039).
	OpSCIMCredentialRevoke: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimCredentialOps, map[StoreOp]bool{StoreSCIMCredentialInOrg: true}),
		events:   []audit.EventType{audit.EventSCIMCredentialRevoked},
	},

	OpSCIMDirectoryUsers: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimDirectoryOps),
		events:   []audit.EventType{audit.EventSCIMAdminRead},
	},
	OpSCIMDirectoryGroups: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimAdminFormula,
		storeOps: scimOps(scimBase, scimDirectoryOps),
		events:   []audit.EventType{audit.EventSCIMAdminRead},
	},

	// --- the wire ------------------------------------------------------------

	OpSCIMUserCreate: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimUserWriteOps),
		// A create with `active:false` also deactivates.
		events: []audit.EventType{
			audit.EventSCIMUserProvisioned, audit.EventSCIMAccountLinked, audit.EventSCIMUserDeprovisioned,
			audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified, audit.EventGrantRevoked, audit.EventRuleRevoked,
			audit.EventSCIMLockoutRetention, audit.EventSCIMAttentionEntered,
			audit.EventSCIMAttentionCleared,
		},
	},
	OpSCIMUserGet: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps),
		events:   []audit.EventType{audit.EventSCIMDirectoryRead, audit.EventSCIMAttentionCleared},
	},
	OpSCIMUserList: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps),
		events:   []audit.EventType{audit.EventSCIMDirectoryRead, audit.EventSCIMAttentionCleared},
	},
	OpSCIMUserReplace: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimUserWriteOps),
		events:   scimUserMutationEvents,
	},
	OpSCIMUserPatch: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimUserWriteOps),
		events:   scimUserMutationEvents,
	},
	OpSCIMUserDelete: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimUserWriteOps),
		events: []audit.EventType{
			audit.EventSCIMUserDeleted, audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified, audit.EventRuleRevoked,
			audit.EventSCIMLockoutRetention, audit.EventSCIMAttentionEntered,
			audit.EventSCIMAttentionCleared,
		},
	},
	OpSCIMUserEndAccess: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  scimWireFormula,
		storeOps: map[StoreOp]bool{StoreAccessRequestResolve: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAccessCancelled, audit.EventAccessRevoked},
	},

	OpSCIMGroupCreate: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimGroupWriteOps),
		events: []audit.EventType{
			audit.EventSCIMGroupCreated, audit.EventSCIMGroupMembership,
			audit.EventGrantCreated, audit.EventGrantModified, audit.EventSCIMAttentionCleared,
		},
	},
	OpSCIMGroupGet: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps),
		events:   []audit.EventType{audit.EventSCIMDirectoryRead, audit.EventSCIMAttentionCleared},
	},
	OpSCIMGroupList: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps),
		events:   []audit.EventType{audit.EventSCIMDirectoryRead, audit.EventSCIMAttentionCleared},
	},
	OpSCIMGroupReplace: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimGroupWriteOps),
		events:   scimGroupMutationEvents,
	},
	OpSCIMGroupPatch: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimGroupWriteOps),
		events:   scimGroupMutationEvents,
	},
	OpSCIMGroupDelete: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase, scimDirectoryOps, scimGroupWriteOps, scimMappingWriteOps),
		events: []audit.EventType{
			audit.EventSCIMGroupDeleted, audit.EventSCIMGroupMembership,
			audit.EventDeveloperCredentialRevoked, audit.EventGrantRevoked, audit.EventGrantModified,
			audit.EventSCIMLockoutRetention, audit.EventSCIMAttentionEntered,
			audit.EventSCIMAttentionCleared,
		},
	},

	// Discovery carries no tenant data, but it is neither unaudited nor
	// unauthenticated: it runs under the binding's credential and its read is
	// recorded with `resource_type: discovery`, which is the explicit registry
	// annotation the ADR asks for instead of silence.
	OpSCIMUnsupported: {
		class:    ClassTenant,
		level:    domain.LevelOrg,
		formula:  scimWireFormula,
		storeOps: scimOps(scimBase, scimWireBase),
		events:   []audit.EventType{audit.EventSCIMDirectoryRead, audit.EventSCIMAttentionCleared},
	},
	// Discovery is the ONE SCIM operation that emits nothing (ADR §10): the
	// three documents are static protocol documentation carrying no tenant data,
	// so a `scim.directory_read` per probe would record the server's own manual
	// being read. It cannot take `auditedNone` — the default-deny permit rule
	// admits only bare-`read` non-mutating operations, and this one authenticates
	// a provisioning credential and records contact — so the ADR's "explicit
	// registry annotation on their probe class, not silence" is the name-pinned
	// exemption entry: one for this operation and one per discovery route, each
	// carrying its reason, each failing the build if removed without a mapping.
	OpSCIMDiscovery: {
		class:        ClassTenant,
		level:        domain.LevelOrg,
		formula:      scimWireFormula,
		storeOps:     scimDiscoveryOps(),
		reviewExempt: true, // audited_exemptions.json — discovery docs carry no tenant data
	},
	// The serving side of the directory tier (#71). The formula is bare
	// `instance-directory` at instance scope, evaluated on the CONNECTION
	// PRINCIPAL's own grant — the viewing instance's grants confer nothing
	// here, and the human on the other side is not a party to this call at all.
	//
	// One event per authenticated serve, in the access retention class: it is
	// the machine-fetch stream shape, not a security event, and giving it
	// security retention would bury the trail it shares with fetch traffic.
	OpRemoteDirectoryServe: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceDirector, At: domain.LevelNone}},
		// The listing is org and project NAMES and counts, so it reads both
		// instance-scoped enumerations. Counts are len() of what it already
		// read - a separate COUNT query would be a second read of the same
		// fact that could disagree with the names beside it.
		storeOps: map[StoreOp]bool{
			StoreOrgsList:            true,
			StoreProjectsListAll:     true,
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventRemoteDirectoryServed},
	},

	// The viewing side. `instance-config` for custody, `instance-directory`
	// for the reads — the ADR's split, following the audit-model ADR's precedent
	// that reading is power and is never bundled.
	//
	// Both READS carry two events, not one: the directory view itself and, per
	// failing remote, a named fetch failure. They are on the same operation
	// because the fetch happens BECAUSE of the view — a successful fetch is
	// not separately evented, and a failing one is, precisely because the
	// operator's fix differs per outcome.
	OpRemoteAdd: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		// The list and snapshot reads are here because DUPLICATE-IDENTITY
		// REFUSAL needs them: an add must know which instance identities the
		// existing entries already name, or the ADR's "same identity from two
		// entries" case is undetectable at the moment it can still be refused.
		storeOps: map[StoreOp]bool{
			StoreRemotesCount:               true,
			StoreRemotesList:                true,
			StoreRemoteSnapshotsList:        true,
			StoreRemotesCreate:              true,
			StoreRemoteSnapshotsWrite:       true,
			StoreKeysAssertActiveDEKVersion: true,
			StoreAuditInstanceInsert:        true,
		},
		events: []audit.EventType{audit.EventRemoteAdded},
	},
	OpRemoteList: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceDirector, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreRemotesList:          true,
			StoreRemotesSealed:        true,
			StoreRemotesKind:          true,
			StoreRemoteSnapshotsList:  true,
			StoreRemoteSnapshotsWrite: true,
			StoreRemoteSnapshotsFail:  true,
			StoreAuditInstanceInsert:  true,
		},
		events: []audit.EventType{audit.EventRemoteDirectoryViewed, audit.EventRemoteFetchFailed},
	},
	OpRemoteShow: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceDirector, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreRemotesGet:           true,
			StoreRemotesGetByName:     true,
			StoreRemotesSealed:        true,
			StoreRemotesKind:          true,
			StoreRemoteSnapshotsGet:   true,
			StoreRemoteSnapshotsWrite: true,
			StoreRemoteSnapshotsFail:  true,
			StoreAuditInstanceInsert:  true,
		},
		events: []audit.EventType{audit.EventRemoteDirectoryViewed, audit.EventRemoteFetchFailed},
	},
	OpRemoteRename: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreRemotesGet:          true,
			StoreRemotesGetByName:    true,
			StoreRemotesRename:       true,
			StoreRemoteSnapshotsGet:  true,
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventRemoteRenamed},
	},
	OpRemoteRemove: {
		class:   ClassInstance,
		formula: Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{
			StoreRemotesGet:          true,
			StoreRemotesGetByName:    true,
			StoreRemotesDelete:       true,
			StoreAuditInstanceInsert: true,
		},
		events: []audit.EventType{audit.EventRemoteRemoved},
	},

	// The serving side. The connection principal and its credential live on
	// the resolution surface (they decide WHO a caller is), so these
	// operations touch no proof-gated store method except the audit insert —
	// the authorization still happens here, at the chokepoint, before the
	// resolution-surface write runs.
	OpRemoteCredentialCreate: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRemoteCredentialMinted},
	},
	// Not `audited: none`: the permit rule admits only tenant-class bare-read
	// operations, and reading which foreign installations may read this one's
	// directory is not that.
	OpRemoteCredentialList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRemoteCredentialsListed},
	},
	OpRemoteCredentialShow: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRemoteCredentialsListed},
	},
	OpRemoteCredentialRevoke: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRemoteCredentialRevoked},
	},

	// The origin allowlist. Removal additionally revokes every workspace
	// session bound to the origin, in the SAME transaction — which is why the
	// remove operation carries the session-revoked event too.
	OpWorkspaceOriginList: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRemoteOriginAllowlistRead},
	},
	OpWorkspaceOriginAdd: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventRemoteOriginAllowlistChanged},
	},
	OpWorkspaceOriginRemove: {
		class:    ClassInstance,
		formula:  Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}},
		storeOps: map[StoreOp]bool{StoreAuditInstanceInsert: true},
		events: []audit.EventType{
			audit.EventRemoteOriginAllowlistChanged,
			audit.EventRemoteWorkspaceSessionRevoked,
		},
	},
	OpAdapterConfigure: {
		class: ClassTenant, level: domain.LevelProject, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersCreate: true, StoreAdaptersAddTarget: true, StoreAdaptersBeginConfigureEffect: true, StoreAdaptersFinishConfigureEffect: true, StoreAdaptersUpdateTarget: true, StoreAdaptersMoveTarget: true, StoreAdaptersMoveOrigin: true, StoreAdaptersCancelMove: true, StoreAdaptersReplaceMoveTarget: true, StoreAdaptersReplaceMoveOrigin: true, StoreAdaptersMove: true, StoreAdaptersConfiguration: true, StoreAdaptersConfigurationForUpdate: true, StoreAdaptersTarget: true, StoreAdaptersTargetKeyIDs: true, StoreAdaptersTargetKeys: true, StoreAdaptersPauseTarget: true, StoreAdaptersEnvironments: true, StoreCatalogueList: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterConfigure, audit.EventAdapterSyncRequested, audit.EventAdapterSuperseded, audit.EventAdapterScrub, audit.EventAdapterPushIntent, audit.EventAdapterPushOutcome},
	},
	OpAdapterCredentialSet: {
		class: ClassTenant, level: domain.LevelProject, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersEnvironments: true, StoreAdaptersReplaceCredential: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterCredentialReplace},
	},
	OpAdapterCredentialRevoke: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersConfiguration: true, StoreAdaptersRevokeCredential: true, StoreAdaptersListScrubs: true, StoreAdaptersListOpenMoves: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterCredentialRevoke, audit.EventIncidentItemOutcome},
	},
	OpAdapterAdopt: {
		class: ClassTenant, level: domain.LevelProject, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersTarget: true, StoreAdaptersTargetEnvironments: true, StoreAdaptersConflicts: true, StoreAdaptersAdopt: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterAdopt, audit.EventAdapterSuperseded},
	},
	OpAdapterInspect: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersGet: true, StoreAdaptersList: true, StoreAdaptersListTargets: true, StoreAdaptersTarget: true, StoreAdaptersTargetKeys: true, StoreAdaptersMapping: true, StoreAdaptersTargetEnvironments: true, StoreAdaptersConflicts: true, StoreAdaptersMove: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterInspect},
	},
	OpAdapterPlan: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersTarget: true, StoreAdaptersPlanMaterial: true, StoreAdaptersConflicts: true, StoreAdaptersRecordPlan: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterPlan},
	},
	OpAdapterTest: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersPlanMaterial: true, StoreAdaptersTarget: true, StoreAdaptersRecordCredentialExpiry: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterTest},
	},
	OpAdapterSync: {
		class: ClassTenant, level: domain.LevelProject, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersTarget: true, StoreAdaptersEnvironments: true, StoreAdaptersEnqueueManual: true, StoreAdaptersResumeTarget: true, StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventAdapterSyncRequested, audit.EventAdapterPushIntent, audit.EventAdapterPushOutcome,
			audit.EventAdapterKeyDelivered, audit.EventAdapterAbort, audit.EventAdapterSuperseded,
		},
	},
	OpAdapterDelete: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAdaptersTeardownTarget: true, StoreAdaptersTeardownAdapter: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventAdapterConfigure, audit.EventAdapterScrub, audit.EventAdapterPushIntent, audit.EventAdapterPushOutcome, audit.EventAdapterAbort, audit.EventAdapterSuperseded},
	},
	OpAdapterPush: {
		class: ClassTenant, level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapManageAdapters, At: domain.LevelProject},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventAdapterPushIntent, audit.EventAdapterPushOutcome, audit.EventAdapterKeyDelivered,
			audit.EventAdapterAbort, audit.EventAdapterScrub, audit.EventAdapterSuperseded,
		},
	},

	// --- Generic file destinations (#164) ------------------------------------
	//
	// A file target narrows a workload service account's delivery, so its
	// configuration needs the identity authority as well as the adapter one.
	// There is no provider effect and no ceremony: nothing leaves Hikyo but
	// through the bound account's own authorized fetch.
	OpFileTargetCreate: {
		class: ClassTenant, level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapManageAdapters, At: domain.LevelProject},
			{Cap: domain.CapManageIdentities, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{StoreFileTargetsCreate: true, StoreFileTargetsGet: true, StoreFileTargetsKeys: true, StoreCatalogueList: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFileTargetConfigured},
	},
	OpFileTargetUpdate: {
		class: ClassTenant, level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapManageAdapters, At: domain.LevelProject},
			{Cap: domain.CapManageIdentities, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{StoreFileTargetsGet: true, StoreFileTargetsKeys: true, StoreFileTargetsReplaceKeys: true, StoreCatalogueList: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFileTargetConfigured},
	},
	OpFileTargetDelete: {
		class: ClassTenant, level: domain.LevelProject,
		formula: Formula{
			{Cap: domain.CapManageAdapters, At: domain.LevelProject},
			{Cap: domain.CapManageIdentities, At: domain.LevelProject},
		},
		storeOps: map[StoreOp]bool{StoreFileTargetsGet: true, StoreFileTargetsKeys: true, StoreFileTargetsDelete: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFileTargetConfigured},
	},
	// Metadata only (no values, no paths), audited like adapter.inspect.
	OpFileTargetInspect: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageAdapters, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreFileTargetsList: true, StoreFileTargetsGet: true, StoreFileTargetsKeys: true, StoreFileTargetsKeysForTargets: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFileTargetInspected},
	},
	// The bound workload's report. The store write is conditioned on the
	// bound principal and the target's environment; a repeat report emits no
	// event (condition-reporting ADR D8), a changed one does.
	OpFileTargetReport: {
		class:    ClassTenant,
		level:    domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapReportDeliveryStatus, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreFileTargetsGet: true, StoreFileTargetsRecordReport: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventFileTargetApplied},
	},

	// --- Dynamic secrets (#147) ----------------------------------------------
	OpDynamicProviderConfigure: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreDynamicProvidersCreate: true, StoreDynamicProvidersGet: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDynamicProviderConfigured},
	},
	OpDynamicProviderInspect: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreDynamicProvidersGet: true, StoreDynamicProvidersList: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDynamicProviderInspected},
	},
	OpDynamicProviderCredentialSet: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreDynamicProvidersGet: true, StoreDynamicProvidersReplaceCredential: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDynamicProviderCredentialReplace},
	},
	OpDynamicProviderCredentialRevoke: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreDynamicProvidersGet: true, StoreDynamicProvidersRevokeCredential: true, StoreDynamicLeasesActiveIDsForProvider: true, StoreRotationsProviderLiveRuns: true, StoreRotationsPauseForProvider: true, StoreAuditTenantInsert: true},
		// A rotation minting from the provider is paused with it (#148).
		events: []audit.EventType{audit.EventDynamicProviderCredentialRevoke, audit.EventRotationConfigured, audit.EventIncidentItemOutcome},
	},
	OpDynamicProviderDelete: {
		class: ClassTenant, level: domain.LevelProject,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreDynamicProvidersGet: true, StoreDynamicProvidersDelete: true, StoreDynamicLeasesActiveIDsForProvider: true, StoreDynamicLeasesGet: true, StoreDynamicLeasesEnqueueTransition: true, StoreRotationsPauseForProvider: true, StoreRotationsProviderLiveRuns: true, StoreAuditTenantInsert: true},
		// A rotation minting from the provider is paused with it (#148).
		events: []audit.EventType{audit.EventDynamicProviderDeleted, audit.EventDynamicLeaseTransitionIntent, audit.EventRotationConfigured},
	},
	OpLeaseMint: {
		class: ClassTenant, level: domain.LevelEnv, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreDynamicProvidersGet: true, StoreDynamicProvidersCredentialCiphertext: true, StoreDynamicLeasesCreate: true, StoreDynamicLeasesGet: true, StoreDynamicLeasesFinishMint: true, StoreAuditTenantInsert: true},
		events: []audit.EventType{
			audit.EventDynamicLeaseTransitionIntent, audit.EventDynamicLeaseTransitionOutcome, audit.EventDynamicLeaseDisclosed,
		},
	},
	OpLeaseInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreDynamicLeasesGet: true, StoreDynamicLeasesList: true},
		auditedNone: true,
	},
	OpLeaseRenew: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreDynamicLeasesGet: true, StoreDynamicLeasesEnqueueTransition: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDynamicLeaseTransitionIntent},
	},
	OpLeaseRevoke: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreDynamicLeasesGet: true, StoreDynamicLeasesEnqueueTransition: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDynamicLeaseTransitionIntent},
	},
	OpLeaseSettle: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreDynamicLeasesGet: true, StoreDynamicLeasesEnqueueTransition: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventDynamicLeaseSettleRequested},
	},

	// --- Scheduled credential rotation (#148, S1) -----------------------------
	OpRotationCreate: {
		class: ClassTenant, level: domain.LevelEnv,
		formula: Formula{
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		storeOps: map[StoreOp]bool{StoreRotationsCreate: true, StoreRotationsGet: true, StoreDynamicProvidersGet: true, StoreCatalogueGet: true, StoreApprovalPolicyCovering: true, StorePendingListForOwnerInEnvironment: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRotationConfigured},
	},
	OpRotationInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsList: true, StoreRotationsSummarize: true},
		auditedNone: true,
	},
	OpRotationPause: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsSummarize: true, StoreRotationsSetState: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRotationConfigured},
	},
	OpRotationResume: {
		class: ClassTenant, level: domain.LevelEnv,
		// Resume is the human act that re-arms a standing delegation, so it needs
		// the full formula (edit, publish and reveal): the per-key checks (the caller's, and the recorded
		// authority's) run under this operation, so a denial is recorded as a
		// rotation.resume denial.
		formula: Formula{
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		// Resume consumes the publish reauthentication window over the keys after
		// the grant passes; its refusal is a reachable 403.
		postGrantForbidden: true,
		// Resume re-checks the provider can mint and both keys still exist and are
		// secret-classified before the per-key authority checks.
		storeOps: map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsSummarize: true, StoreRotationsSetState: true, StoreDynamicProvidersGet: true, StoreCatalogueGet: true, StoreApprovalPolicyCovering: true, StorePendingListForOwnerInEnvironment: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRotationConfigured},
	},
	OpRotationDelete: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsSummarize: true, StoreRotationsSetState: true, StoreRotationsCountOpenRuns: true, StoreRotationsAbandonOpenRuns: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRotationConfigured, audit.EventRotationQuarantined, audit.EventRotationRunOutcome},
	},
	OpRotationRunNow: {
		class: ClassTenant, level: domain.LevelEnv,
		// Run-now is resume's equivalent, so it needs resume's formula (edit,
		// publish and reveal), authorized on both stored keys as keys: a denial is
		// recorded as a rotation.run_now denial.
		formula: Formula{
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		// Run-now consumes the publish reauthentication window over the rotation's
		// keys after the grant passes; its refusal is a reachable 403.
		postGrantForbidden: true,
		storeOps:           map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsCountOpenRuns: true, StoreRotationsRequestRun: true, StoreAuditTenantInsert: true},
		events:             []audit.EventType{audit.EventRotationRunNow},
	},
	OpRotationReleaseHold: {
		class: ClassTenant, level: domain.LevelEnv,
		// Releasing the hold lets a restored rotation mint again, so it needs
		// resume's formula, authorized on both stored keys, and consumes the
		// publish reauthentication window over them. For an active rotation it first
		// runs the Gate's own checks (unattended environment, provider, keys, the
		// recorded authority, no authority draft), hence those store reads.
		formula: Formula{
			{Cap: domain.CapEdit, At: domain.LevelEnv},
			{Cap: domain.CapPublish, At: domain.LevelEnv},
			{Cap: domain.CapReveal, At: domain.LevelEnv},
		},
		postGrantForbidden: true,
		storeOps:           map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsSummarize: true, StoreRotationsReleaseHold: true, StoreDynamicProvidersGet: true, StoreCatalogueGet: true, StoreApprovalPolicyCovering: true, StorePendingListForOwnerInEnvironment: true, StoreAuditTenantInsert: true},
		events:             []audit.EventType{audit.EventRotationConfigured},
	},
	OpRotationRuns: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsListRuns: true},
		auditedNone: true,
	},
	OpRotationRun: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapPublish, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreRotationsGet: true, StoreRotationsBeginRunPublish: true, StoreRotationsRecordRunPublish: true, StoreDynamicProvidersGet: true, StoreCatalogueGet: true, StoreApprovalPolicyCovering: true, StorePendingListForOwnerInEnvironment: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventRotationRunIntent, audit.EventRotationRunOutcome, audit.EventRotationQuarantined},
	},

	// --- SSH user certificates (#155) -----------------------------------------
	OpSSHCAConfigure: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreSSHCreateCA: true, StoreSSHInsertCAKey: true, StoreSSHGetCA: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHCAConfigured},
	},
	OpSSHCAInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreSSHGetCA: true, StoreSSHListCAs: true, StoreSSHRevokedSerials: true},
		auditedNone: true,
	},
	OpSSHCARotate: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreSSHGetCA: true, StoreSSHActiveKeyLastExpiry: true, StoreSSHRetireActiveCAKey: true, StoreSSHInsertCAKey: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHCARotated},
	},
	OpSSHCARetireKey: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreSSHGetCA: true, StoreSSHRetireCAKey: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHCAKeyRetired},
	},
	OpSSHCADelete: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreSSHGetCA: true, StoreSSHCountLiveProfilesForCA: true, StoreSSHDeleteCA: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHCADeleted},
	},
	OpSSHProfileConfigure: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreSSHGetCA: true, StoreSSHGetProfile: true, StoreSSHCreateProfile: true, StoreSSHUpdateProfile: true, StoreSSHRevokeProfileCertificates: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHProfileConfigured, audit.EventSSHCertificateRevoked},
	},
	OpSSHProfileInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreSSHGetProfile: true, StoreSSHListProfiles: true},
		auditedNone: true,
	},
	OpSSHProfileDelete: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapManageIdentities, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreSSHGetProfile: true, StoreSSHDeleteProfile: true, StoreSSHRevokeProfileCertificates: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHProfileDeleted, audit.EventSSHCertificateRevoked},
	},
	OpSSHCertIssue: {
		class: ClassTenant, level: domain.LevelEnv, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreSSHGetProfile: true, StoreSSHIsRequester: true, StoreSSHActiveCAKey: true, StoreSSHInsertCertificate: true, StoreSSHGetCertificate: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHCertificateIssued},
	},
	OpSSHCertInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreSSHGetCertificate: true, StoreSSHListCertificates: true},
		auditedNone: true,
	},
	OpSSHCertRevoke: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreSSHGetCertificate: true, StoreSSHRevokeCertificate: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventSSHCertificateRevoked},
	},
	// --- Transit (#156) --------------------------------------------------------
	OpTransitKeyCreate: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapCryptoManage, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreTransitKeysCount: true, StoreTransitKeysCreate: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventTransitKeyCreated},
	},
	OpTransitKeyInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:     Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps:    map[StoreOp]bool{StoreTransitKeysList: true, StoreTransitKeysGet: true, StoreTransitVersionsList: true, StoreTransitCallersList: true},
		auditedNone: true,
	},
	OpTransitKeyConfigure: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapCryptoManage, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true, StoreTransitCallersList: true, StoreTransitKeysConfigure: true, StoreTransitKeysGet: true, StoreTransitVersionsList: true},
		events:   []audit.EventType{audit.EventTransitKeyConfigured},
	},
	OpTransitKeyRotate: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapCryptoManage, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true, StoreKeysAssertActiveDEKVersion: true, StoreTransitCallersList: true, StoreTransitKeysGet: true, StoreTransitVersionsAppend: true, StoreTransitVersionsList: true},
		events:   []audit.EventType{audit.EventTransitKeyRotated},
	},
	OpTransitKeyLifecycle: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapCryptoManage, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true, StoreTransitCallersList: true, StoreTransitKeysChangeState: true, StoreTransitKeysCompromise: true, StoreTransitKeysGet: true, StoreTransitVersionsList: true},
		events:   []audit.EventType{audit.EventTransitKeyStateChanged},
	},
	OpTransitKeyTrim: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  Formula{{Cap: domain.CapCryptoManage, At: domain.LevelProject}},
		storeOps: map[StoreOp]bool{StoreAuditTenantInsert: true, StoreTransitCallersList: true, StoreTransitKeysGet: true, StoreTransitVersionMaterial: true, StoreTransitVersionsFenceTrim: true, StoreTransitVersionsList: true, StoreTransitVersionsTrim: true},
		events:   []audit.EventType{audit.EventTransitKeyTrimmed},
	},
	OpTransitUse: {
		class: ClassTenant, level: domain.LevelEnv, postGrantForbidden: true,
		formula:  Formula{{Cap: domain.CapCryptoUse, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{StoreTransitKeysGetForUse: true, StoreTransitVersionMaterial: true, StoreTransitCallersList: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventTransitOperation},
	},
	// --- Private PKI (#154) ---------------------------------------------------
	OpPKIIssuerInspect: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIInventoryRead},
	},
	OpPKIIssuerCreate: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKIIssuersActivePublic: true, StorePKIIssuersKey: true, StorePKIIssuersCreate: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIIssuer},
	},
	OpPKIIssuerInstall: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKIIssuersInstall: true, StorePKIIssuersTransition: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIIssuer},
	},
	OpPKIIssuerRotate: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKIIssuersActivePublic: true, StorePKIIssuersKey: true, StorePKIIssuersCreate: true, StorePKIIssuersTransition: true, StoreKeysAssertActiveDEKVersion: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIIssuer},
	},
	OpPKIIssuerRetire: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKICertificatesCountLive: true, StorePKIIssuersDestroyKey: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIIssuer},
	},
	OpPKIIssuerRevoke: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKICertificatesRevokeLive: true, StorePKIIssuersDestroyKey: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIIssuer},
	},
	OpPKIIssuerReleaseHold: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKIIssuersHold: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIIssuer},
	},
	OpPKIIssuerPublishCRL: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIIssuersGet: true, StorePKIIssuersKey: true, StorePKICertificatesRevokedEntries: true, StorePKIIssuersPublishCRL: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKICRLPublished},
	},
	OpPKIProfileInspect: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIProfilesList: true, StorePKIProfilesGet: true, StorePKIBindingsList: true, StorePKIBindingsListAll: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIInventoryRead},
	},
	OpPKIProfileCreate: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIProfilesGet: true, StorePKIProfilesCreate: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIProfile},
	},
	OpPKIProfileUpdate: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIIssuersList: true, StorePKIProfilesGet: true, StorePKIProfilesUpdate: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIProfile},
	},
	OpPKIProfileDelete: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIProfilesGet: true, StorePKIProfilesDelete: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIProfile},
	},
	OpPKIProfileBind: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIProfilesGet: true, StorePKIBindingsList: true, StorePKIBindingsCreate: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIProfile},
	},
	OpPKIProfileUnbind: {
		class: ClassInstance, formula: pkiOperatorFormula,
		storeOps: map[StoreOp]bool{StorePKIProfilesGet: true, StorePKIBindingsList: true, StorePKIBindingsDelete: true, StoreAuditInstanceInsert: true},
		events:   []audit.EventType{audit.EventPKIProfile},
	},
	OpCertificateIssue: {
		class: ClassTenant, level: domain.LevelEnv, postGrantForbidden: true,
		formula: pkiIssueFormula,
		storeOps: map[StoreOp]bool{
			StorePKIProfilesBound: true, StorePKIIssuersActivePublic: true, StorePKIIssuersSigning: true,
			StorePKIIssuersFence: true, StorePKICertificatesCreate: true, StorePKICertificatesFinish: true,
			StorePKICertificatesFail: true, StorePKICertificatesGet: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{
			audit.EventPKICertificateTransitionIntent, audit.EventPKICertificateTransitionOutcome, audit.EventPKICertificateKeyDisclosed,
		},
	},
	OpCertificateRenew: {
		class: ClassTenant, level: domain.LevelEnv, postGrantForbidden: true,
		formula: pkiIssueFormula,
		storeOps: map[StoreOp]bool{
			StorePKICertificatesGet: true, StorePKIProfilesBound: true, StorePKIIssuersActivePublic: true,
			StorePKIIssuersPublic: true, StorePKIIssuersSigning: true, StorePKIIssuersFence: true, StorePKICertificatesCreate: true,
			StorePKICertificatesFinish: true, StorePKICertificatesFail: true, StorePKICertificatesClaimRenewal: true,
			StorePKICertificatesCompleteRenewal: true, StorePKICertificatesReleaseRenewal: true, StoreAuditTenantInsert: true,
		},
		events: []audit.EventType{audit.EventPKICertificateTransitionIntent, audit.EventPKICertificateTransitionOutcome},
	},
	OpCertificateRevoke: {
		class: ClassTenant, level: domain.LevelEnv,
		formula:  pkiIssueFormula,
		storeOps: map[StoreOp]bool{StorePKICertificatesGet: true, StorePKIIssuersPublic: true, StorePKICertificatesRevoke: true, StoreAuditTenantInsert: true},
		events:   []audit.EventType{audit.EventPKICertificateTransitionOutcome},
	},
	// Certificate metadata, public certificates and the stored CRL are an
	// environment metadata read (`read`, the lease.inspect shape), audit-free.
	OpCertificateInspect: {
		class: ClassTenant, level: domain.LevelEnv,
		formula: Formula{{Cap: domain.CapRead, At: domain.LevelEnv}},
		storeOps: map[StoreOp]bool{
			StorePKICertificatesGet: true, StorePKICertificatesList: true, StorePKIProfilesBoundList: true,
			StorePKIIssuersPublic: true, StorePKIIssuersActivePublic: true,
		},
		auditedNone: true,
	},
}

// pkiOperatorFormula governs issuers and profiles: instance policy, never a
// tenant grant (pki ADR D1).
var pkiOperatorFormula = Formula{{Cap: domain.CapInstanceConfig, At: domain.LevelNone}}

// pkiIssueFormula is the certificate lifecycle's single atom (pki ADR D4).
var pkiIssueFormula = Formula{{Cap: domain.CapIssueCertificate, At: domain.LevelEnv}}

// scimAdminFormula is `manage-members` AT ORG SCOPE EXACTLY (ADR §1). The atom
// sits at LevelOrg rather than at `manage-members`' own deepest level because
// a project-scope member manager must not reach the SCIM surface: a mapping row
// causes grants its author need not hold, which is an org/instance power.
var scimAdminFormula = Formula{{Cap: domain.CapManageMembers, At: domain.LevelOrg}}

// scimWireFormula is the machine-only atom the provisioning connection holds
// structurally. No human session can hold it (the grant API refuses it by
// name), and no other principal class may (the normative allowlist has one row).
var scimWireFormula = Formula{{Cap: domain.CapSCIMProvision, At: domain.LevelOrg}}

// grantCureEvents are the events §2.4's DETERMINISTIC CURE emits from inside
// whatever transaction created a `manage-members` grant. A grant writer is the
// only thing that can cure a lockout retention, so these ride every grant
// operation that can create one — and without them the audit write boundary
// (VerifyEvent binds event type to the minting operation) refuses the cure's
// own record, failing the very transaction §2.4 requires to succeed.
var grantCureEvents = []audit.EventType{
	audit.EventSCIMLockoutRetentionReleased,
	audit.EventSCIMAttentionCleared,
	audit.EventGrantRevoked,
}

// grantCureStoreOps is the cure's OTHER reach: it clears the binding's
// `lockout_retention` attention row through the audited exit path, in the same
// transaction, so a warning cannot outlive the retention it describes.
var grantCureStoreOps = map[StoreOp]bool{
	StoreSCIMAttention:      true,
	StoreSCIMClearAttention: true,
}

func withCure(base map[StoreOp]bool) map[StoreOp]bool {
	out := make(map[StoreOp]bool, len(base)+len(grantCureStoreOps))
	for k := range base {
		out[k] = true
	}
	for k := range grantCureStoreOps {
		out[k] = true
	}
	return out
}

var scimUserMutationEvents = []audit.EventType{
	audit.EventSCIMUserUpdated, audit.EventSCIMUserDeprovisioned,
	audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified, audit.EventGrantRevoked, audit.EventRuleRevoked,
	audit.EventSCIMLockoutRetention, audit.EventSCIMAttentionEntered,
	audit.EventSCIMAttentionCleared,
}

// PUT and PATCH reach exactly the same state and therefore the same events:
// both apply desired state to one resource, and the transition table (§5.4) is
// written about the STATE they reach, never about which verb reached it.
var scimGroupMutationEvents = []audit.EventType{
	audit.EventSCIMGroupUpdated, audit.EventSCIMGroupMembership,
	audit.EventDeveloperCredentialRevoked, audit.EventGrantCreated, audit.EventGrantModified, audit.EventGrantRevoked,
	audit.EventSCIMLockoutRetention, audit.EventSCIMLockoutRetentionReleased,
	audit.EventSCIMAttentionEntered, audit.EventSCIMAttentionCleared,
}

// SystemSite is a SystemProof mint site. The set is closed by the
// tenant-isolation ADR (invariant 11): boot, migration, recovery-mode
// reconciliation, break-glass local host authority — the ADR names the
// existing no-principal set, it adds no new authority. Growth of this set,
// or of any site's operation set, fails the build until the ADR is amended.
type SystemSite string

const (
	SiteSelfConfigSeed     SystemSite = "self-config-seed"
	SiteSelfConfigRecovery SystemSite = "self-config-recovery"
	SiteSelfConfigRuntime  SystemSite = "self-config-runtime"
	SiteEscrow             SystemSite = "local-escrow-verification"
	SiteBoot               SystemSite = "boot"
	SiteMigration          SystemSite = "migration"
	SiteRecoveryReconcile  SystemSite = "recovery-mode-reconciliation"
	SiteBreakGlass         SystemSite = "break-glass"
	SiteScheduler          SystemSite = "scheduler"
)

// systemSites maps each mint site to the store operations it may invoke. A
// SystemProof presented for any operation outside its site's set is rejected
// fail-closed, exactly like an operation-mismatched ordinary proof. Boot
// carries the keyring set the ADR names verbatim ("boot to its pragma/
// keyring checks") plus the one config_rollout.authority_compat audit
// insert; migration's DDL runs below the store-method surface,
// and recovery reconciliation arrives with #54. For those two an empty set is
// the fail-closed default. Break-glass carries only the clean up of unused
// project keys; its other verbs write through the authorizer.
var systemSites = map[SystemSite]map[StoreOp]bool{
	SiteSelfConfigSeed:     {StoreSelfConfigSeedInputs: true, StoreSelfConfigHostSeedInputs: true, StoreSelfConfigPutSeedInput: true},
	SiteSelfConfigRecovery: {StoreSelfConfigBinding: true, StoreSelfConfigJobs: true, StoreSelfConfigNodes: true, StoreSelfConfigRetained: true, StoreSelfConfigRecoverTarget: true, StoreSnapshotsAtRevision: true, StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true, StoreCatalogueList: true, StoreCatalogueRevisionGet: true, StoreAuditTenantInsert: true},
	SiteSelfConfigRuntime:  {StoreSelfConfigBinding: true, StoreSelfConfigPreviousRevision: true, StoreSelfConfigRollout: true, StoreSelfConfigPutRollout: true, StoreSelfConfigNextRolloutSequence: true, StoreSelfConfigJobs: true, StoreSelfConfigJob: true, StoreSelfConfigNodes: true, StoreSelfConfigRetained: true, StoreSelfConfigPutNode: true, StoreSelfConfigFinishJob: true, StoreSelfConfigFenceRestored: true, StoreSnapshotsAtRevision: true, StoreSnapshotsEntries: true, StoreSnapshotsParameterContract: true, StoreCatalogueList: true, StoreCatalogueRevisionGet: true, StoreAuditTenantInsert: true},
	SiteEscrow:             {StoreKeysActiveMasterWrappers: true, StoreKeysAllOpenableTier3: true, StoreKeysAcquireHierarchyGeneration: true, StoreEscrowVerificationWrite: true, StoreAuditInstanceInsert: true},
	SiteBoot:               bootKeyringOps,
	SiteMigration:          {},
	SiteRecoveryReconcile:  {},
	// `hikyo admin project-keys` (tenant-isolation amendment 2026-12-25).
	SiteBreakGlass: {StoreKeysCountProjectKeys: true, StoreKeysDeleteUnusedProjectKeys: true, StoreAuditInstanceInsert: true},
	SiteScheduler: {
		StoreOpsDiagnosticsRead: true,
		StoreRetentionEligible:  true, StoreRetentionMarkCollected: true,
		StoreRetentionDeleteEntries: true, StoreRetentionLastSuccess: true,
		StoreRetentionSetLastSuccess: true, StoreAuditTenantInsert: true,
		StoreRetentionAuditPolicy: true, StoreRetentionSetAuditPolicy: true, StoreRetentionExpiredAudit: true, StoreRetentionPruneAuditUnit: true,
		StoreAuditInstanceInsert: true,
		// The hourly GC also prunes expired, unapplied definitions plans (#70).
		StoreDefinitionsPlanPrune: true,
		// The hourly GC sweeps expired change-approval requests (#151): the
		// installation-wide read and the per-request fail-closed mark, plus the
		// tenant-trail expiry event emitted per request under scoped authority.
		StoreApprovalRequestSelectExpiry: true,
		StoreApprovalRequestMarkExpired:  true,
		StoreApprovalRequestCounts:       true,
		// The same hourly GC sweeps temporary access (#152): open requests past
		// their review window and granted requests past their expiry. Expiry is
		// already enforced by the chokepoint's row filter; the sweep releases
		// the rows, settles the holder's sessions and records the event.
		StoreAccessRequestSelectDue:   true,
		StoreAccessRequestMarkExpired: true,
		StoreAccessRequestCounts:      true,
		// The unauthenticated /metrics scrape rides scheduler authority to read
		// the same operational storage high-water the audited health read serves
		// (#185): a shared door, like the retention health read beside it.
		StoreValuesInstancePayloadByProject:    true,
		StoreSnapshotsInstancePayloadByProject: true,
		// Disaster-recovery program (#145). The scheduled export and prune
		// jobs write the DR health row under scheduler authority; the
		// unauthenticated /metrics scrape reads it through the same shared
		// door as the storage high-water (#185), and the audited health read
		// reaches it via retention.health-read. The restore drill is a
		// host-local operator verb of the same class as `restore run`; it
		// rides scheduler authority for its DR-row write and for the ONE
		// ciphertext sample it decrypts under the separately supplied root
		// key, rather than minting a new system site (tenant-isolation ADR).
		StoreBackupStateGet:              true,
		StoreBackupStateSetExportSuccess: true,
		StoreBackupStateSetExportFailure: true,
		StoreBackupStateSetPruneResult:   true,
		StoreBackupStateSetDrill:         true,
		StoreValuesSampleSecretEntry:     true,
		// Deployment-adapter health counts (#157) ride the same door: the
		// label-free gauges and `hikyo doctor` read them beside the storage
		// high-water.
		StoreAdaptersHealthCounts: true,
		// The delivery-target 30-day purge (#788): the installation-wide read
		// and the per-row guarded delete, plus the tenant-trail purge event
		// emitted per row under scoped authority.
		StoreDeliveryTargetsSelectExpired: true,
		StoreDeliveryTargetsPurge:         true,
		// Transit maintenance (#156, tenant-isolation amendment 2026-09-26):
		// the installation-wide due reads, the guarded automatic-rotation
		// append (plus the DEK writer fence its sealed material needs), and
		// the guarded purge that erases material and tombstones the key.
		StoreTransitSelectDeletionDue:   true,
		StoreTransitSelectRotationDue:   true,
		StoreTransitVersionsAppend:      true,
		StoreTransitDestroyVersions:     true,
		StoreTransitDestroy:             true,
		StoreKeysAssertActiveDEKVersion: true,
		// The personal-value retention sweep (#1235, personal-values ADR):
		// the installation-wide metadata page, then per row the suspend or
		// resume mark and, 14 days on, the guarded delete with the owner's
		// `retention` notice, all under scoped authority.
		StorePersonalValuesRetentionList:   true,
		StorePersonalValuesRetentionMark:   true,
		StorePersonalValuesRetentionDelete: true,
		StorePersonalValueNoticesRecord:    true,
	},
}

var systemSiteEvents = map[SystemSite][]audit.EventType{
	// Managed-data migration emits below the runtime store surface, under the
	// exact SchemaApplied session fence. SiteMigration retains no runtime doors.
	// Migration 00104 (#1447) splits or disables rules it cannot keep by
	// name, recording each in the tenant trail.
	SiteMigration:          {audit.EventSelfConfigMigrated, audit.EventRuleSplit, audit.EventRuleDisabled},
	SiteBoot:               {audit.EventConfigRolloutAuthorityCompat},
	SiteSelfConfigRecovery: {audit.EventSelfConfigRecovered, audit.EventTransportTLSDowngraded},
	SiteSelfConfigRuntime:  {audit.EventSelfConfigApplied, audit.EventSelfConfigRecoveryFenced, audit.EventSelfConfigTestCompleted},
	SiteEscrow:             {audit.EventRootEscrowVerified},
	SiteBreakGlass:         {audit.EventUnusedProjectKeysDeleted},
	SiteScheduler: {
		audit.EventAuditRetentionChanged, audit.EventAuditRetentionPruned,
		audit.EventRetentionPayloadGC,
		audit.EventRetentionPruneRun,
		audit.EventUpdateOutcome,
		// Expired change-approval requests swept by the hourly GC (#151).
		audit.EventApprovalExpired,
		// Temporary access requests and grants swept by the hourly GC (#152).
		audit.EventAccessExpired, audit.EventDeveloperCredentialRevoked,
		// The scheduled export's loud failure (#145): the scheduler is the
		// only emitter, so it is registered here rather than on an operation.
		audit.EventBackupExportFailed,
		// The delivery-target 30-day purge (#788).
		audit.EventDeliveryTargetPurged,
		// Transit automatic rotation and deletion purge (#156).
		audit.EventTransitKeyRotated, audit.EventTransitKeyDestroyed,
		// Personal values deleted by the retention sweep (#1235).
		audit.EventPersonalValueDeleted,
		// A boot whose environment selects compat TLS over a strict install default (#1127).
		audit.EventTransportTLSDowngraded,
	},
}

// Registry exposes read-only registry facts to the invariant tests (registry
// completeness, classification totality, system-site enumeration) without
// exposing mutation. Production code has no business calling these.
type RegistryFacts struct{}

// NetworkOperationPolicy is the narrow immutable projection used by network
// adapters to prove that their compiled contract matches the authorization
// registry. It contains no handler or datastore authority.
type NetworkOperationPolicy struct {
	Formula     []string
	AuditedNone bool
	ReadOnly    bool
	Destructive bool
}

// LookupNetworkOperationPolicy returns the registered formula and successful
// audit disposition for one authorization operation.
func LookupNetworkOperationPolicy(name string) (NetworkOperationPolicy, bool) {
	spec, ok := registry.ops[Operation(name)]
	if !ok {
		return NetworkOperationPolicy{}, false
	}
	policy := NetworkOperationPolicy{AuditedNone: spec.auditedNone, ReadOnly: true, Destructive: spec.destructive}
	for _, atom := range spec.formula {
		policy.Formula = append(policy.Formula, string(atom.Cap)+"@"+levelNames[atom.At])
	}
	for storeOp := range spec.storeOps {
		if !readOnlyStoreOps[storeOp] {
			policy.ReadOnly = false
		}
	}
	return policy, true
}

// Operations lists every registered operation and its class.
func (RegistryFacts) Operations() map[Operation]Class {
	out := make(map[Operation]Class, len(registry.ops))
	for op, spec := range registry.ops {
		out[op] = spec.class
	}
	return out
}

// TenantOperations lists each tenant-class operation with the chain depth it
// addresses, for registry well-formedness checks.
func (RegistryFacts) TenantOperations() map[Operation]domain.Level {
	out := map[Operation]domain.Level{}
	for op, spec := range registry.ops {
		if spec.class == ClassTenant {
			out[op] = spec.level
		}
	}
	return out
}

// StoreOps returns the union of store operations reachable through the
// operation registry, keyed by which operations may invoke them.
func (RegistryFacts) StoreOps() map[StoreOp][]Operation {
	out := make(map[StoreOp][]Operation)
	for op, spec := range registry.ops {
		for so := range spec.storeOps {
			out[so] = append(out[so], op)
		}
	}
	return out
}

// Formulas returns each operation's formula; a registered operation with an
// empty formula fails invariant 6.
func (RegistryFacts) Formulas() map[Operation]Formula {
	out := make(map[Operation]Formula, len(registry.ops))
	for op, spec := range registry.ops {
		out[op] = append(Formula(nil), spec.formula...)
	}
	return out
}

// SystemSites returns the closed mint-site enumeration and each site's
// operation set.
func (RegistryFacts) SystemSites() map[SystemSite][]StoreOp {
	out := make(map[SystemSite][]StoreOp, len(systemSites))
	for site, ops := range systemSites {
		list := make([]StoreOp, 0, len(ops))
		for op := range ops {
			list = append(list, op)
		}
		out[site] = list
	}
	return out
}

// SystemSiteEvents returns the event types each no-principal mint site may
// emit. Keeping this visible to the audit closure invariant prevents a system
// event from becoming dead catalogue merely because it has no human operation.
func (RegistryFacts) SystemSiteEvents() map[SystemSite][]audit.EventType {
	out := make(map[SystemSite][]audit.EventType, len(systemSiteEvents))
	for site, events := range systemSiteEvents {
		out[site] = append([]audit.EventType(nil), events...)
	}
	return out
}

// AuditMapping is one operation's audit linkage, for the completeness
// invariant (audit-model ADR CI invariant 2).
type AuditMapping struct {
	Class       Class
	Formula     Formula
	Events      []audit.EventType
	AuditedNone bool
	// ReadOnly reports whether every store op the operation can invoke is in
	// the pinned read-only set — the mutates-nothing half of the
	// `audited: none` permit rule.
	ReadOnly bool
}

// AuditMappings returns every registered operation's audit linkage.
func (RegistryFacts) AuditMappings() map[Operation]AuditMapping {
	out := make(map[Operation]AuditMapping, len(registry.ops))
	for op, spec := range registry.ops {
		ro := true
		for so := range spec.storeOps {
			if !readOnlyStoreOps[so] {
				ro = false
			}
		}
		out[op] = AuditMapping{
			Class:       spec.class,
			Formula:     append(Formula(nil), spec.formula...),
			Events:      append([]audit.EventType(nil), spec.events...),
			AuditedNone: spec.auditedNone,
			ReadOnly:    ro,
		}
	}
	return out
}

// FormulaPin is one row of the pinned operation registry (invariant 6's
// anti-widening half): silently changing an operation's formula — say
// environment.update-note from edit(E) to read(E) — widens authority
// without failing any probe whose fixtures happen to hold both. The pin
// makes every such change a reviewed fixture diff.
type FormulaPin struct {
	Operation          string   `json:"operation"`
	Class              string   `json:"class"`
	Level              string   `json:"level"`
	Formula            []string `json:"formula"`
	PostGrantForbidden bool     `json:"post_grant_forbidden,omitzero"`
}

var classNames = map[Class]string{
	ClassTenant: "tenant", ClassInstance: "instance",
	ClassUnauthenticated: "unauthenticated", ClassSystem: "system", ClassStub: "stub",
	ClassDynamic: "dynamic",
}

var levelNames = map[domain.Level]string{
	domain.LevelNone: "instance", domain.LevelOrg: "org",
	domain.LevelProject: "project", domain.LevelEnv: "environment",
}

// FormulaPins returns the whole operation registry in a stable, diffable
// shape, sorted by operation name.
func (RegistryFacts) FormulaPins() []FormulaPin {
	out := make([]FormulaPin, 0, len(registry.ops))
	for op, spec := range registry.ops {
		pin := FormulaPin{
			Operation:          string(op),
			Class:              classNames[spec.class],
			Level:              levelNames[spec.level],
			PostGrantForbidden: spec.postGrantForbidden,
		}
		for _, atom := range spec.formula {
			pin.Formula = append(pin.Formula, string(atom.Cap)+"@"+levelNames[atom.At])
		}
		out = append(out, pin)
	}
	slices.SortFunc(out, func(a, b FormulaPin) int { return strings.Compare(a.Operation, b.Operation) })
	return out
}

// scimOps unions the named store-op groups one SCIM operation reaches. The
// audit write is in every set because every SCIM operation is audited: the ADR
// permits no `audited: none` here, and the discovery endpoints are annotated
// rather than silent.
func scimOps(groups ...map[StoreOp]bool) map[StoreOp]bool {
	out := map[StoreOp]bool{StoreAuditTenantInsert: true}
	for _, g := range groups {
		for op := range g {
			out[op] = true
		}
	}
	return out
}

// scimCredentialOps is the administration surface's credential access.
var scimCredentialOps = map[StoreOp]bool{
	StoreSCIMCreateCredential:            true,
	StoreSCIMCredential:                  true,
	StoreSCIMCredentials:                 true,
	StoreSCIMRevokeCredential:            true,
	StoreSCIMRevokeCredentialsForBinding: true,
	StoreSCIMDeleteCredentialsForBinding: true,
}

// scimBase is what EVERY SCIM operation touches: the binding read that proves
// the addressed binding is this org's, plus the attention bookkeeping that
// keeps §9's states honest in both directions.
var scimBase = map[StoreOp]bool{
	StoreSCIMLockBinding:    true,
	StoreSCIMBinding:        true,
	StoreSCIMAttention:      true,
	StoreSCIMEnterAttention: true,
	StoreSCIMClearAttention: true,
}

// scimAttentionReadOps is what refreshBindingAttention reads on every
// administration view of a binding: the credential set, so §9.1's post-restore
// state can be raised from the one observable trace a restore leaves (every
// credential minted under an older instance epoch), and nothing else.
var scimAttentionReadOps = map[StoreOp]bool{StoreSCIMCredentials: true}

// scimWireBase is what every WIRE operation additionally touches: the
// last-contact record that makes the staleness warning mean something.
var scimWireBase = map[StoreOp]bool{StoreSCIMTouchBinding: true}

// scimDiscoveryOps is the discovery probe's whole store surface, declared apart
// from scimOps because it is the one SCIM operation that inserts no audit row:
// the binding read that proves the addressed binding is this org's, and the
// contact record that makes staleness mean something. No attention write, no
// directory read, no audit insert.
func scimDiscoveryOps() map[StoreOp]bool {
	return map[StoreOp]bool{StoreSCIMBinding: true, StoreSCIMTouchBinding: true}
}

// scimDirectoryOps is every directory READ. A render needs the resource, its
// memberships and the groups they name; a filter needs the lookup columns.
var scimDirectoryOps = map[StoreOp]bool{
	// The mapping surface's ancestry check (§1): a row naming a project outside
	// the binding's org is refused at authoring AND at every sync.
	StoreProjectsList:           true,
	StoreSCIMUser:               true,
	StoreSCIMUsersByID:          true,
	StoreSCIMUsers:              true,
	StoreSCIMUserByUserName:     true,
	StoreSCIMPageUsers:          true,
	StoreSCIMUserBySubject:      true,
	StoreSCIMUserByAccount:      true,
	StoreSCIMGroup:              true,
	StoreSCIMGroups:             true,
	StoreSCIMPageGroups:         true,
	StoreSCIMGroupMembers:       true,
	StoreSCIMMembershipsForUser: true,
	StoreSCIMMappings:           true,
	StoreSCIMMappingsForGroup:   true,
	StoreSCIMMapping:            true,
}

var scimUserWriteOps = map[StoreOp]bool{
	StoreSCIMCreateUser:               true,
	StoreSCIMUpdateUser:               true,
	StoreSCIMDeleteUser:               true,
	StoreSCIMRemoveMembershipsForUser: true,
	StoreAccessRequestActiveInOrg:     true,
}

var scimGroupWriteOps = map[StoreOp]bool{
	StoreSCIMCreateGroup:       true,
	StoreSCIMUpdateGroup:       true,
	StoreSCIMDeleteGroup:       true,
	StoreSCIMAddGroupMember:    true,
	StoreSCIMRemoveGroupMember: true,
	StoreSCIMClearGroupMembers: true,
}

var scimMappingWriteOps = map[StoreOp]bool{
	StoreSCIMCreateMapping:         true,
	StoreSCIMUpdateMappingTemplate: true,
	StoreSCIMDeleteMapping:         true,
	StoreSCIMSetMappingInert:       true,
}

// scimTeardownOps is §6's step-by-step demolition, which no other operation
// may reach: a binding's whole directory going away is a lifecycle act, not a
// side effect of editing it.
var scimTeardownOps = map[StoreOp]bool{
	StoreSCIMDeleteGroupMembersForBinding: true,
	StoreSCIMDeleteGroupsForBinding:       true,
	StoreSCIMDeleteUsersForBinding:        true,
	StoreSCIMDeleteMappingsForBinding:     true,
	StoreSCIMDeleteAttentionForBinding:    true,
	StoreSCIMDeleteBinding:                true,
	StoreSCIMRetireConnection:             true,
}
