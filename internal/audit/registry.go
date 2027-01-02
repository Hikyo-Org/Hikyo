package audit

import (
	"slices"

	"github.com/Hikyo-Org/hikyo/internal/delivery"
)

// EventType is one closed-registry entry, named category.action. An
// unregistered type cannot be written; an unvalidated payload cannot be
// written (CI invariant 1).
type EventType string

// The registered event types. This slice of the v1 catalogue covers every
// event today's operations emit: the audit trail's own events, the
// authorization denial, and scaffolding domain events for the walking
// skeleton's demonstration operations (their real catalogue rows land with
// the surfaces that replace them — #47/#48/#54/#55 — under the completeness
// invariant, which forces every newly registered operation to map here).
const (
	// config_rollout.authority_compat is the audited half of the DEC-05 downgrade:
	// one per server boot while the Ed25519-only rollout authority is in effect.
	EventConfigRolloutAuthorityCompat         EventType = "config_rollout.authority_compat"
	EventSelfConfigMigrated                   EventType = "self_config.migrated"
	EventTransportTLSDowngraded               EventType = "transport.tls_profile_downgraded"
	EventSelfConfigResumed                    EventType = "self_config.resumed"
	EventSelfConfigTargetCommitted            EventType = "self_config.target_committed"
	EventSelfConfigRecovered                  EventType = "self_config.recovered"
	EventSelfConfigStatusRead                 EventType = "self_config.status_read"
	EventSelfConfigAdopted                    EventType = "self_config.adopted"
	EventSelfConfigApplyRequested             EventType = "self_config.apply_requested"
	EventSelfConfigDeploymentRestoreRequested EventType = "self_config.deployment_restore_requested"
	EventSelfConfigTestRequested              EventType = "self_config.test_requested"
	EventSelfConfigTestCompleted              EventType = "self_config.test_completed"
	EventSelfConfigProjectPrepared            EventType = "self_config.project_prepared"
	EventSelfConfigApplied                    EventType = "self_config.applied"
	EventSelfConfigRecoveryFenced             EventType = "self_config.recovery_fenced"
	// grant.denied is the per-event authorization denial (#15's per-event
	// obligation; audit-model ADR § Denials). Resolvable denials land in the
	// tenant trail with the truthful resolved chain; unresolvable denials
	// land in the instance trail with the addressed identifiers preserved as
	// caller-asserted claims.
	EventGrantDenied EventType = "grant.denied"

	// audit.* — the trail watching itself (audit-model ADR § Storage and
	// export). One query event per trail query; INTENT/OUTCOME pair per
	// export.
	EventAuditQuery           EventType = "audit.query"
	EventAuditExportStarted   EventType = "audit.export_started"
	EventAuditExportCompleted EventType = "audit.export_completed"

	// auth.* — human authentication (#47, human-auth ADR § Propagations to
	// the audit-model ADR). Failures matter as much as successes, so every type
	// below licenses the failure outcome its path can produce.
	//
	// Note what these payloads deliberately do NOT carry: the presented
	// username. A human who types a password into the username field would
	// otherwise put it in a durable trail, which is the exact accident the
	// no-plaintext rule exists to prevent. Attribution is carried as the
	// resolved account id — definitively not a password, because it resolved
	// — plus a boolean saying whether resolution happened at all. Source IP
	// and user agent ride in the envelope, so incident response keeps the
	// signal it actually needs.
	EventAuthLogin      EventType = "auth.login"
	EventRequestRefused EventType = "auth.request_refused"
	EventAuthLogout     EventType = "auth.logout"
	// auth.artifact_class_refused records a valid authenticated identity whose
	// artifact class the addressed OpenAPI operation does not admit. The wire
	// response remains the uniform nonexistent shape; the named distinction is
	// visible only in the security trail.
	EventAuthArtifactClassRefused EventType = "auth.artifact_class_refused"
	// auth.session_created records the artifact minted and the assurance it
	// carries — the record the chokepoint will consult on every later request.
	EventAuthSessionCreated EventType = "auth.session_created"
	// EventAuthAdminPublicChannel is DEC-24 exception E-23.
	EventAuthAdminPublicChannel EventType = "auth.admin_public_channel"
	// auth.credential_authority_minted records a credential-establishment
	// authority coming into existence AND how it was delivered, because
	// delivery mode is the security property: a token that reached a log
	// shipper is a different event from one written to a root-owned file.
	EventAuthAuthorityMinted EventType = "auth.credential_authority_minted"
	// auth.credential_established is its consumption: exactly one initial
	// credential, atomically, and nothing more.
	EventAuthCredentialEstablished EventType = "auth.credential_established"
	// auth.credential_authority_refused covers failed presentation, expiry
	// and re-use — the ADR requires the failures, not just the successes.
	EventAuthAuthorityRefused EventType = "auth.credential_authority_refused"
	// auth.throttle_crossed fires when a per-account backoff threshold is
	// crossed, so a distributed attempt is visible rather than merely slowed.
	EventAuthThrottleCrossed EventType = "auth.throttle_crossed"

	// auth.* factor events (#54, human-auth ADR § Factors, § Account-security
	// mutations). A factor beyond a password exists, so the chokepoint enforces
	// the MFA-mandatory rule (assuranceInadequate at the authorize chokepoint).
	//
	// auth.factor_enrolled / auth.factor_removed record a TOTP factor coming
	// into or out of existence, naming the credential class that authorized the
	// account-security mutation.
	EventAuthFactorEnrolled EventType = "auth.factor_enrolled"
	EventAuthFactorRemoved  EventType = "auth.factor_removed"
	// auth.recovery_codes_generated records a display-once batch replacing the
	// previous one.
	EventAuthProfileUpdated         EventType = "auth.profile_updated"
	EventAuthRecoveryCodesGenerated EventType = "auth.recovery_codes_generated"
	// auth.recovery_code_consumed records the pre-auth break-in-glass path,
	// including its failures (the ADR requires the failures, uniform response
	// notwithstanding).
	EventAuthRecoveryCodeConsumed EventType = "auth.recovery_code_consumed"
	// auth.reauthenticated records a step-up: the acting session presented a
	// possession factor and gained a factor class.
	EventAuthReauthenticated EventType = "auth.reauthenticated"
	// A holder of reveal or reveal-history without read read an environment's
	// reveal window (#1540).
	EventAuthRevealWindowRead EventType = "auth.reveal_window_read"
	// auth.cli_reauth_handoff records each phase of the CLI/browser adapter
	// reauthentication transport. The payload carries only the internal row id
	// and public policy shape; front-channel artifacts never enter the trail.
	EventAuthCLIReauthHandoff EventType = "auth.cli_reauth_handoff"
	// auth.passkey_added / auth.passkey_removed record a WebAuthn credential
	// coming into or out of existence, naming the credential class that
	// authorized the account-security mutation (#54). auth.passkey_cloned is the
	// clone-detection security event: a real sign-count regression on a
	// non-backup credential disabled it and swept its sessions (B9).
	EventAuthPasskeyAdded   EventType = "auth.passkey_added"
	EventAuthPasskeyRemoved EventType = "auth.passkey_removed"
	EventAuthPasskeyCloned  EventType = "auth.passkey_cloned"

	// auth.* OIDC events (#54, human-auth ADR - Login methods, Identity
	// linking, The OIDC transaction). auth.oidc_login records a federated login
	// or reauth success with its method and the assurance the provider policy
	// yielded; auth.oidc_refused records every transaction failure BY CAUSE
	// (the ADR requires the failures, uniform response notwithstanding), with a
	// closed cause enum covering mix-up, nonce, purpose, state, issuer,
	// audience, signature, epoch and IdP-error refusals.
	EventAuthPasswordChanged EventType = "auth.password_changed"
	EventCredentialEstablish EventType = "auth.credential_establish"
	EventOAuth2Login         EventType = "auth.oauth2_login"
	EventOAuth2Refused       EventType = "auth.oauth2_refused"
	EventOIDCLogin           EventType = "auth.oidc_login"
	EventOIDCRefused         EventType = "auth.oidc_refused"
	// auth.identity_linked / auth.identity_unlinked record an external identity
	// bound to or removed from an account - account-security mutations both.
	EventIdentityLinked   EventType = "auth.identity_linked"
	EventIdentityUnlinked EventType = "auth.identity_unlinked"
	// auth.identity_unlinked_by_directory, auth.sessions_swept_by_directory and
	// auth.account_no_login_credential record the directory lifecycle events of
	// an OIDC provider (human-auth ADR, 2026-11-17 amendment). They carry a
	// system actor: the directory, not a Hikyo principal, caused them.
	EventIdentityUnlinkedByDirectory EventType = "auth.identity_unlinked_by_directory"
	EventSessionsSweptByDirectory    EventType = "auth.sessions_swept_by_directory"
	EventAccountNoLoginCredential    EventType = "auth.account_no_login_credential"
	// auth.provider_changed records a provider configuration change and the
	// count of federated sessions it swept (A3/A4). auth.provider_read records
	// the instance-scoped provider reads (audit-model default-deny refuses
	// audited:none to instance-class operations).
	EventOIDCProviderChanged EventType = "auth.provider_changed"
	EventOIDCProviderRead    EventType = "auth.provider_read"

	// auth.* SAML events (#72, saml-sp ADR). Login and reauth outcomes keep
	// their distinct ceremony semantics; provider, certificate, metadata and
	// SP-key lifecycle events make every trust-root transition attributable.
	EventSAMLLogin                 EventType = "auth.saml_login"
	EventSAMLReauth                EventType = "auth.saml_reauth"
	EventSAMLProviderConfigure     EventType = "auth.saml_provider_configure"
	EventSAMLProviderRefresh       EventType = "auth.saml_provider_refresh"
	EventSAMLProviderRemove        EventType = "auth.saml_provider_remove"
	EventSAMLCertChange            EventType = "auth.saml_cert_change"
	EventSAMLEmailNameIDOptIn      EventType = "auth.saml_nameid_email_optin"
	EventSAMLSPKey                 EventType = "auth.saml_sp_key"
	EventSAMLMetadataExpiryWarning EventType = "auth.saml_metadata_expiry_warning"

	// auth.credential_reset_issued records an administrator-issued or break-glass
	// credential-establishment authority minted for a target (#54, human-auth ADR
	// - Recovery), naming the issuer tier and whether it ran under network
	// (credential-reset) or local host (break-glass) authority.
	EventAuthCredentialResetIssued EventType = "auth.credential_reset_issued"
	// auth.instance_sessions_revoked records the local-host act that ends every
	// human session and developer delegation on the instance (DEC-22).
	EventAuthInstanceSessionsRevoked EventType = "auth.instance_sessions_revoked"
	// auth.effective_window_lowered records an environment's effective
	// reauthentication window being lowered, the count of windows it invalidated,
	// and the principals the transition strands (reveal holders there without a
	// WebAuthn authenticator), so the trail carries the surfaced list (#54 B6).
	EventAuthEffectiveWindowLowered EventType = "auth.effective_window_lowered"

	// settings.* — the hierarchy's own catalogue rows (#48): Organization,
	// Project, Environment, Folder lifecycle. Every mutation has its own type,
	// because "a project was renamed" and "a project was deleted" are different
	// facts for an investigator and collapsing them into one changed-event
	// would make the trail answer neither question.
	//
	// Reads are NOT here: a tenant-class bare-`read` operation takes the
	// audit-model ADR's audited-none permit, so the only read event is the
	// instance-scoped org enumeration below.
	EventOrgCreated EventType = "settings.org_created"
	EventOrgRenamed EventType = "settings.org_renamed"
	// settings.*_identity_changed records one edit of the chrome identity (hue,
	// mark, uploaded image). Previous and new hue, mark and image content-hash
	// version; NEVER image bytes.
	EventOrgIdentityChanged     EventType = "settings.org_identity_changed"
	EventProjectIdentityChanged EventType = "settings.project_identity_changed"
	EventOrgDeleted             EventType = "settings.org_deleted"
	// settings.org_read covers the instance-scoped org enumeration. The ADR's
	// default-deny rule refuses `audited: none` to instance-class
	// operations, and that is an operator read of cross-tenant metadata —
	// so it is audited, at the access retention class (read volume, not
	// grant history).
	EventOrgRead EventType = "settings.org_read"

	EventProjectCreated EventType = "settings.project_created"
	EventProjectRenamed EventType = "settings.project_renamed"
	EventProjectDeleted EventType = "settings.project_deleted"

	EventEnvCreated          EventType = "settings.environment_created"
	EventEnvParameterChanged EventType = "settings.environment_parameter_changed"
	EventEnvRenamed          EventType = "settings.environment_renamed"
	EventEnvDeleted          EventType = "settings.environment_deleted"
	// settings.environment_reordered records one authorized rewrite of a
	// project's whole display order, naming how many environments it covered.
	// The ids are the object of the operation, not free text, and the count is
	// what an investigator reads first.
	EventEnvReordered   EventType = "settings.environment_reordered"
	EventEnvNoteChanged EventType = "settings.environment_note_changed"

	EventFolderCreated EventType = "settings.folder_created"
	EventFolderRenamed EventType = "settings.folder_renamed"
	EventFolderDeleted EventType = "settings.folder_deleted"

	// grant.* — the permission model's own catalogue rows (#55). The ADR's
	// propagation to this one names created / modified / revoked with
	// self-grants distinguishable; the three map onto the origin model
	// exactly: a row that did not exist is created, a row an additional
	// origin joins is modified, and a row whose LAST origin was released is
	// revoked. `grant.template_applied` records one template expansion as a
	// single fact beside the per-capability rows it created — without it the
	// trail can say ten capabilities appeared but not that one administrator
	// performed one act.
	EventGrantCreated         EventType = "grant.created"
	EventGrantModified        EventType = "grant.modified"
	EventGrantRevoked         EventType = "grant.revoked"
	EventGrantTemplateApplied EventType = "grant.template_applied"
	// Member access rules (member-access-rules ADR). A rule is created and
	// revoked whole (an edit is revoke plus create). rule.revoked also records a
	// deletion path removing a rule whose only-list lost its last item.
	// rule.move_widening_confirmed records the confirmed set of principals a
	// key's folder move admitted through their rules (D9).
	// rule.env_widening_confirmed records the confirmed set of principals an
	// environment rename or create admitted through name-bound rules (#1447).
	// rule.split and rule.disabled are written only by the upgrade to
	// environment names (migration 00104): a split records the old rule id
	// and the per-project rules replacing it; a disabled rule failed closed
	// with a manager-facing reason.
	EventRuleCreated               EventType = "rule.created"
	EventRuleRevoked               EventType = "rule.revoked"
	EventRuleMoveWideningConfirmed EventType = "rule.move_widening_confirmed"
	EventRuleEnvWideningConfirmed  EventType = "rule.env_widening_confirmed"
	EventRuleSplit                 EventType = "rule.split"
	EventRuleDisabled              EventType = "rule.disabled"
	// grant.membership_read is the membership surface's read event. It is not
	// `audited: none`: that permit covers tenant-class bare-`read` operations,
	// and "who can reveal production secrets" is administrative information
	// under `manage-members`, not an object read. Access retention class —
	// read volume, not grant history.
	EventGrantMembershipRead EventType = "grant.membership_read"
	// member.invited records an invitation (#568): a human principal and its
	// account came to exist under a `manage-members` holder's authority, with
	// the optional template named. The minted authority is its own instance
	// event (auth.credential_authority_minted, issued_by=invitation); this one
	// lives on the scope's trail so an org administrator can answer "who
	// invited whom" without instance access.
	EventMemberInvited EventType = "member.invited"
	// member.email_invited, member.email_invitation_revoked and
	// member.email_invitation_accepted are the organisation-trail events of the
	// email invitation of an existing account (#1207). They carry only what the
	// administrator typed (address and template) and the acceptance's own
	// facts; none of them reveals whether the address matched an account. The
	// instance trail records that: member.email_invitation_dispatch (written in
	// the send transaction for every send, matched or not),
	// member.email_invitation_mail_outcome (the background send's result) and
	// member.email_invitation_refused (the cause of a uniform preview or accept
	// refusal).
	EventMemberEmailInvited              EventType = "member.email_invited"
	EventMemberEmailInvitationRevoked    EventType = "member.email_invitation_revoked"
	EventMemberEmailInvitationAccepted   EventType = "member.email_invitation_accepted"
	EventMemberEmailInvitationDispatch   EventType = "member.email_invitation_dispatch"
	EventMemberEmailInvitationMailResult EventType = "member.email_invitation_mail_outcome"
	EventMemberEmailInvitationRefused    EventType = "member.email_invitation_refused"
	// registration.* (#606, audit-model banner 2026-09-03). The policy events
	// land on the scope's trail (tenant for an org policy, instance for the
	// instance policy) and carry the authority reassignment every edit makes.
	// registration.signup_expired records a pending local sign-up removed
	// before verification: by the reaper (#608) or, here, by deleting the
	// policy that admitted it.
	EventRegistrationPolicyCreated EventType = "registration.policy_created"
	EventRegistrationPolicyUpdated EventType = "registration.policy_updated"
	EventRegistrationPolicyDeleted EventType = "registration.policy_deleted"
	EventRegistrationSignupExpired EventType = "registration.signup_expired"
	// The sign-up outcomes (#607 federated; #608 local): admitted (the
	// admission predicate passed, written before the account exists, actor
	// unauthenticated), refused by one closed cause (uncharged before the
	// `signup` budget, charged after it), and completed (actor = the new
	// principal). They land on the instance trail, the pre-authentication
	// plane the auth.* refusals share, carrying the policy id and scope. The
	// landing org's own trail records the grants the sign-up received
	// (grant.created / grant.template_applied, origin_kind registration).
	EventRegistrationSignupAdmitted  EventType = "registration.signup_admitted"
	EventRegistrationSignupRefused   EventType = "registration.signup_refused"
	EventRegistrationSignupCompleted EventType = "registration.signup_completed"
	EventRegistrationMailIntent      EventType = "registration.mail_intent"
	EventRegistrationMailOutcome     EventType = "registration.mail_outcome"
	EventRegistrationMailStatusRead  EventType = "registration.mail_status_read"

	// settings.reauthentication_window_changed and
	// settings.protected_flag_changed are the `project-settings` security
	// events the audit catalogue names — a widening and a protected-flag
	// clearing are the two changes an investigator looks for, so widening is
	// a field on the first and the direction is the whole of the second.
	EventReauthWindowChanged EventType = "settings.reauthentication_window_changed"
	EventProtectedFlagChange EventType = "settings.protected_flag_changed"
	// Retention policy changes are distinct at org and project scope. Both are
	// security-class because widening either bound lengthens value-bearing
	// history, while tightening makes payload loss imminent and unrestorable.
	EventOrgRetentionChanged     EventType = "settings.org_retention_changed"
	EventProjectRetentionChanged EventType = "settings.project_retention_changed"
	EventProjectCapacityChanged  EventType = "project.capacity_changed"
	// retention.health_read is the audited instance-level operational read.
	// retention.payload_gc records each irreversible tenant payload collection;
	// retention.prune_run records the scheduler sweep outcome.
	EventAuditRetentionChanged EventType = "retention.audit_policy_changed"
	EventAuditRetentionPruned  EventType = "retention.audit_pruned"
	EventRetentionHealthRead   EventType = "retention.health_read"
	EventRetentionPayloadGC    EventType = "retention.payload_gc"
	EventRetentionPruneRun     EventType = "retention.prune_run"
	EventUpdateStatusRead      EventType = "system.update_status_read"
	EventUpdateRequested       EventType = "system.update_requested"
	EventUpdateOutcome         EventType = "system.update_outcome"

	// recovery.break_glass_grant records a grant issued under local host
	// authority — the one authorization path not evaluated against a grant.
	EventBreakGlassGrant EventType = "recovery.break_glass_grant"

	// recovery.instance_step_up_changed records the DEC-24 posture changing
	// under local host authority.
	EventInstanceStepUpChanged EventType = "recovery.instance_step_up_changed"

	// approval.* — the secret-change approval engine (#151). All tenant-trail,
	// all SECURITY retention: who may commit a change to a sensitive scope, and
	// under whose review, is exactly the evidence a compliance audit starts
	// from. None carries any value plaintext, length or digest — only the
	// change set's identity and the review outcome. approval.bypassed is the
	// high-signal one (the emergency path), carrying the operator's reason.
	EventApprovalPolicyChanged EventType = "approval.policy_changed"
	EventApprovalPolicyRead    EventType = "approval.policy_read"
	EventApprovalRequested     EventType = "approval.requested"
	EventApprovalVoted         EventType = "approval.voted"
	EventApprovalMerged        EventType = "approval.merged"
	EventApprovalInvalidated   EventType = "approval.invalidated"
	EventApprovalExpired       EventType = "approval.expired"
	EventApprovalBypassed      EventType = "approval.bypassed"

	// access.* - approval-mediated temporary access (#152). All tenant-trail,
	// all SECURITY retention: who held which capability in which environment,
	// from when until when, and on whose approval, is the evidence an access
	// review starts from. access.bypassed is the high-signal one (the
	// emergency path), carrying the requester's reason. None carries value
	// material.
	EventAccessPolicyChanged EventType = "access.policy_changed"
	EventAccessPolicyRead    EventType = "access.policy_read"
	EventAccessRequested     EventType = "access.requested"
	EventAccessVoted         EventType = "access.voted"
	EventAccessGranted       EventType = "access.granted"
	EventAccessCancelled     EventType = "access.cancelled"
	EventAccessInvalidated   EventType = "access.invalidated"
	EventAccessRevoked       EventType = "access.revoked"
	EventAccessExpired       EventType = "access.expired"
	EventAccessBypassed      EventType = "access.bypassed"

	// backup.* / restore.* — the operator lifecycle (#76, encryption-model ADR
	// § Propagations "export and restore are auditable events"; ops spec § 11).
	// All four are instance-trail, local host authority, and all four are
	// SECURITY retention: a backup is a copy of every ciphertext in the
	// instance, and the record of one being taken, skipped, or replayed into a
	// new instance is exactly the evidence an incident starts from.
	//
	// backup.exported records an artifact coming into existence and WHERE it
	// went, because a backup nobody can find is a backup that does not exist.
	// It deliberately records the recipient MODE and count, never a recipient
	// value: the public recipients are not secret, but naming them in every
	// event would put the operator's escrow topology in the trail.
	EventBackupExported EventType = "backup.exported"
	// backup.export_skipped is the loud half of the ops spec's "automatic
	// pre-migration export when public recipients are configured, LOUD SKIP
	// otherwise". A skip that only warned to a log would be invisible the
	// morning after a migration went wrong.
	EventBackupExportSkipped EventType = "backup.export_skipped"
	// restore.completed records an instance being reconstructed from an
	// archive: the credential epoch it advanced to, and therefore the moment
	// every pre-restore artifact in the restored state became inert.
	EventRestoreCompleted EventType = "restore.completed"
	// restore.principal_reconciled records ONE principal's re-activation. One
	// event per principal is the point — the ADR's per-principal assertion has
	// to leave a per-principal record, and a single "reconciliation completed"
	// event would be exactly the bulk accept the surface refuses to offer.
	EventRestorePrincipalReconciled EventType = "restore.principal_reconciled"
	// EventBackupExportFailed is the scheduled export's loud failure (#145):
	// a configured policy that was not honoured, on the instance trail so
	// it survives the morning after. The reason is a bounded class, never a
	// path that could carry a secret.
	EventBackupExportFailed EventType = "backup.export_failed"
	// EventRestoreDrillCompleted records one isolated restore drill (#145):
	// archive identity, versions, elapsed time and the RTO verdict. Never
	// key material, never the decrypted sample.
	EventRestoreDrillCompleted EventType = "restore.drill_completed"
	// settings.key_* — the key catalogue's lifecycle (#49). The catalogue IS
	// the project's schema, so these are schema events; they are named
	// `settings.*` like the rest of the definitions surface because an
	// investigator asks "who changed the project's definitions?", not "which
	// subsystem owned the row".
	//
	// NO PAYLOAD HERE EVER CARRIES A VALUE, A DECLARATION BODY, OR AN
	// INSTANCE-DERIVED PATH. Key NAMES are schema and are recorded; a folder
	// path is recorded as `namespace`, because the #48 convention reserves
	// every *_path spelling for instance-derived JSON pointers into a value.
	EventKeyCreated EventType = "settings.key_created"
	EventKeyRenamed EventType = "settings.key_renamed"
	EventKeyDeleted EventType = "settings.key_deleted"
	// settings.key_declaration_changed records a semantic schema change: the
	// value-dependent rules, the presence rules, or both. It carries the
	// resulting schema revision, because "the validation guarantee moved" is
	// the fact a later snapshot pins.
	EventKeyDeclarationChanged EventType = "settings.key_declaration_changed"
	// settings.key_metadata_changed records the NON-semantic half. It exists
	// separately precisely because it materializes nothing and moves no
	// revision — collapsing it into the declaration event would make the trail
	// unable to answer which changes could have affected delivery.
	EventKeyMetadataChanged EventType = "settings.key_metadata_changed"
	// settings.key_reclassified records the ceremony in both directions,
	// recorded under the STRICTER of the pre- and post-change classification
	// so neither direction lands under the laxer regime.
	EventKeyReclassified EventType = "settings.key_reclassified"
	// settings.key_reveal_gate_attempt is the disclosure-class record of EVERY
	// reveal-gated attempt on a `secret` key — a value-dependent rule change or
	// a declassification — whatever its outcome: allowed (success), refused
	// (denied), or rate-limited (failure). The schema-model ADR's obligation is
	// "every attempt is audited", so the denied and limited cases matter most,
	// and both roll their transaction back; the row therefore rides the
	// rollback-surviving settlement path rather than an in-transaction insert.
	//
	// The before-commit disclosure record the ADR separately requires for
	// declassification is settings.key_reclassified, which IS written inside
	// the committing transaction ahead of the classification write.
	EventKeyRevealGateAttempt EventType = "settings.key_reveal_gate_attempt"

	// Definitions Git flow (#70, source-of-truth ADR § Propagations). plan_created
	// and applied are COMMITTED acts written inside their transaction; the three
	// *_refused events record acts that ROLL THEIR TRANSACTION BACK — a stale-pin
	// apply, a refused deletion, a refused additive modification — so they ride
	// the rollback-surviving settlement path (az.CaptureAudit) and carry only
	// schema vocabulary, never a value or a bundle body.
	EventDefinitionsPlanCreated                 EventType = "definitions.plan_created"
	EventDefinitionsApplied                     EventType = "definitions.applied"
	EventDefinitionsApplyRejectedStale          EventType = "definitions.apply_rejected_stale"
	EventDefinitionsDeletionRefused             EventType = "definitions.deletion_refused"
	EventDefinitionsAdditiveModificationRefused EventType = "definitions.additive_modification_refused"
	// settings.definitions_source_changed is the git/db flip, audited in both
	// directions like the protected-flag flip it sits beside.
	EventSettingsDefinitionsSourceChanged EventType = "settings.definitions_source_changed"
	// settings.machine_reveal_changed is the per-project machine-reveal
	// opt-in flip (source-of-truth ADR), audited in both directions: enabling
	// it admits a standing decryption capability onto machine principals,
	// withdrawing it makes every such grant inert on the next fetch.
	EventSettingsMachineRevealChanged EventType = "settings.machine_reveal_changed"

	// value.* and disclosure.* — the flat value model (#50). Both categories
	// are the audit catalogue's own: `value` holds the acts that change what
	// an environment delivers, `disclosure` holds the acts that move stored
	// material to a principal or to another environment.
	//
	// NO PAYLOAD HERE EVER CARRIES A VALUE, IN ANY FORM — not the plaintext,
	// not a length, not a hash, not a "changed from" marker. A key name and
	// its classification are schema and are recorded; everything derived from
	// the material itself is exactly what the trail must not hold, because the
	// trail is readable under `audit-read` and `audit-read` is not `reveal`.
	//
	// value.set records a cell beginning to deliver material the actor
	// SUPPLIED (typed, piped, or read from a file they named). Material the
	// actor did not supply arrives through disclosure.value_copied instead —
	// the two are different authorization stories (supply needs no `reveal`,
	// duplication does), so they are different events.
	EventValueSet EventType = "value.set"
	// value.cleared records the `set` → `absent` transition. With no
	// inheritance there is nothing underneath, so this event means delivery of
	// that key in that environment STOPPED — which is why it is its own event
	// and not a `value.set` with an empty payload.
	EventValueCleared EventType = "value.cleared"
	// disclosure.value_revealed is one event per key per environment whose
	// current `secret` plaintext was opened under the caller's authority.
	// `surface` says where: `cell` and `diff` are reads rendered to the
	// principal, `copy` and `clone` are the source side of a duplication. The
	// audit-model ADR lists these as separate disclosure entries; they are one type
	// with a field because they disclose exactly the same thing, and an
	// investigator filtering "who read this key" must not have to know four
	// spellings.
	EventValueRevealed EventType = "disclosure.value_revealed"
	// Public export inputs are recorded once per successful parameterized export.
	// Ordinary config exports remain unaudited; per-key export disclosure records
	// remain exclusive to secrets.
	EventValuesExported EventType = "disclosure.values_exported"
	// Personal values (#1235, personal-values ADR, Audit and limits). None
	// carries plaintext or a fingerprint. `owner_principal_id` names whose
	// value it was; the actor is the event's principal.
	EventPersonalValueSet         EventType = "personal_value.set"
	EventPersonalValueRevealed    EventType = "personal_value.revealed"
	EventPersonalValueDelivered   EventType = "personal_value.delivered"
	EventPersonalValueDeleted     EventType = "personal_value.deleted"
	EventPersonalValueHoldersRead EventType = "personal_value.holders_read"
	// counts_read and offboarding_report_read are metadata reads under
	// manage-members (and audit-read for the report): names and counts only.
	EventPersonalValueCountsRead       EventType = "personal_value.counts_read"
	EventPersonalOffboardingReportRead EventType = "personal_value.offboarding_report_read"
	// value.staged records an edit landing in the actor's own WORKING STATE
	// (#51). It is deliberately its own type rather than a `value.set` with a
	// flag: a draft delivers nothing, so an investigator asking "when did this
	// environment start delivering X" must not have to filter staged edits out
	// of the answer. It carries the immutable version id, which is what a
	// later revision.published names, so the two events chain without either
	// carrying material.
	EventValueStaged EventType = "value.staged"
	// value.discarded records an owner dropping their own pending draft. Like
	// the stage it undoes, it never carries the value.
	EventValueDiscarded EventType = "value.discarded"
	// value.change_validated records a proposed change being evaluated
	// against the current schema, presence rules, and scanner without being
	// staged (mcp-write ADR § 1). It carries the verdict and counts, never
	// the proposed material or the problem text.
	EventValueChangeValidated EventType = "value.change_validated"
	// mcp.read records one successful MCP read page: tool, scope and number of
	// keys, never a value or a key's content (#1825).
	EventMCPRead EventType = "mcp.read"
	// revision.published records ONE environment advancing to a new revision.
	// Every materialization emits it -- a selective publish, a declare, a copy,
	// a clone, an environment's creation, and a semantic schema change's
	// fan-out -- with `trigger` saying which act produced it. It records
	// numbers, never keys' values: `changed_keys` is a COUNT, because the names
	// live in the revision lineage, which has its own permanent retention.
	EventRevisionPublished     EventType = "revision.published"
	EventRevisionRestoreStaged EventType = "revision.restore_staged"
	EventPinCreated            EventType = "pin.created"
	EventPinReassigned         EventType = "pin.reassigned"
	EventPinRenewed            EventType = "pin.renewed"
	EventPinReleased           EventType = "pin.released"
	EventPinExpiryRefused      EventType = "pin.expiry_refused"
	// crypto.token_key_rotated records `rotate-token-key`. Instance trail,
	// because the root token key is instance-scoped crypto material; the
	// payload is the new version and nothing else, since a token key is never
	// exported, displayed or compared.
	EventTokenKeyRotated EventType = "crypto.token_key_rotated"
	// crypto.scanning_key_rotated records `rotate-scanning-key` (#74,
	// secret-scanning ADR section 4), exactly parallel to token_key_rotated:
	// instance trail, security retention, the new key version and nothing else,
	// since a scanning key is never exported, displayed or compared. Spelled
	// `key_version` for the same invariant-4 name-shape reason.
	EventScanningKeyRotated EventType = "crypto.scanning_key_rotated"

	// scanning.* (#74, secret-scanning ADR section 5) — the four finding events.
	// Their emitters are wired at the value-write and declaration-ingress
	// chokepoints, so the closure invariant (a registered type must be emittable)
	// holds and the specs live directly in the registry map below.
	EventScanningFindingWarned     EventType = "scanning.finding_warned"
	EventScanningFindingDismissed  EventType = "scanning.finding_dismissed"
	EventScanningFindingBlocked    EventType = "scanning.finding_blocked"
	EventScanningFindingOverridden EventType = "scanning.finding_overridden"
	// crypto.dek_rotated records `rotate-dek` for one project or the instance
	// scope: a new DEK version is active and the previous one is retiring until
	// reencrypt walks its ciphertext. Instance trail — DEKs are instance-scoped
	// crypto material — carrying only the scope and the new version, never key
	// bytes.
	EventDEKRotated EventType = "crypto.dek_rotated"
	// crypto.reencrypt_completed records a finished reencrypt pass over one
	// scope: every ciphertext is on the active DEK version and the superseded
	// versions are retired. rows_moved is the count re-sealed this run. Tenant
	// trail for a project scope, instance trail for the instance scope.
	EventReencryptCompleted EventType = "crypto.reencrypt_completed"
	// crypto.master_key_rotated records `rotate-master-key`: a new master now
	// wraps every tier-3 key and the old master is retired. Instance trail,
	// payload the new master version only.
	EventMasterKeyRotated EventType = "crypto.master_key_rotated"
	// crypto.unused_project_keys_deleted records the local-host act that deletes
	// the keys of projects that do not exist. Counts only, never key bytes.
	EventUnusedProjectKeysDeleted EventType = "crypto.unused_project_keys_deleted"
	// The three crypto.root_key_* events record the crash-safe root rotation
	// protocol — prepare stores the dual wrapper at the new epoch, verify
	// confirms the operator installed the new root at the primary source,
	// finalize retires the old wrapper. Payload the epoch only, never key bytes.
	EventRootEscrowVerified       EventType = "crypto.root_escrow_verified"
	EventRootKeyRotationPrepared  EventType = "crypto.root_key_rotation_prepared"
	EventRootKeyRotationVerified  EventType = "crypto.root_key_rotation_verified"
	EventRootKeyRotationFinalized EventType = "crypto.root_key_rotation_finalized"
	// disclosure.value_copied is one event per key per DESTINATION for every
	// server-side duplication: copy-to, bulk-apply and clone-at-creation. It
	// records the source environment, because "material this environment's
	// publisher did not supply" is the fact the re-delivery gate exists to
	// make auditable.
	EventValueCopied EventType = "disclosure.value_copied"
	// value.imported records one `values import` RUN against one environment
	// (#68). It sits BESIDE the per-key value.set events the run's writes emit,
	// not instead of them: "who set this value" must be answerable without
	// knowing how the value arrived, and "was there a migration, when, from
	// what, against which reviewed state" must be answerable without
	// reconstructing it from a burst of writes. The payload is the run's shape
	// — how many keys landed, how many were skipped, whether a manifest bound
	// the run — and never a key's material.
	EventValueImported EventType = "value.imported"

	EventKeyGroupCreated EventType = "settings.key_group_created"
	EventKeyGroupRenamed EventType = "settings.key_group_renamed"
	EventKeyGroupDeleted EventType = "settings.key_group_deleted"
	// settings.key_group_membership_changed records a key joining or leaving a
	// group. Membership is coupling, and coupling is a schema change.
	EventKeyGroupMembershipChanged EventType = "settings.key_group_membership_changed"

	// identity.* — machine identities (#61, machine-identities ADR §
	// Audit attribution). Every credential-lifecycle transition is here
	// because the forensic question after a leak is "which token", and one
	// service account holds several.
	//
	// identity.service_account_created / _deleted bracket the principal's
	// life; the deletion event carries the blast radius it took with it (the
	// credentials revoked and the grants released in the same transaction).
	EventServiceAccountCreated EventType = "identity.service_account_created"
	EventServiceAccountDeleted EventType = "identity.service_account_deleted"
	// identity.credential_minted records a credential coming into existence
	// AND the environments the authorizing formula ranged over, per authority
	// class — the delivery mode itself is the CLI's to record, since the
	// server never sees where the value went.
	EventCredentialMinted                 EventType = "identity.credential_minted"
	EventDeveloperCredentialMintRefused   EventType = "identity.developer_credential_mint_refused"
	EventDeveloperCredentialMinted        EventType = "identity.developer_credential_minted"
	EventDeveloperCredentialRevoked       EventType = "identity.developer_credential_revoked"
	EventDeveloperCredentialsListed       EventType = "identity.developer_credentials_listed"
	EventDeveloperCredentialPolicyRead    EventType = "identity.developer_credential_policy_read"
	EventDeveloperCredentialPolicyChanged EventType = "identity.developer_credential_policy_changed"

	// identity.credential_revoked is the incident-response half. It is
	// reachable under the PLAIN capability, with no reveal gate, because
	// gating revocation on disclosure rights is a self-inflicted delay.
	EventCredentialRevoked EventType = "identity.credential_revoked"
	// Allowed networks (machine-identities ADR, amendment). A list change
	// carries the old and new list and whether it widened. A refusal is a
	// valid credential presented from outside its account's list, so it means
	// a theft or a workload that moved; above the per-minute limit the
	// refusals are summarised per credential instead.
	EventServiceAccountNetworksChanged EventType = "identity.service_account_networks_changed"
	EventNetworkRefused                EventType = "identity.network_refused"
	EventNetworkRefusalsSummarized     EventType = "identity.network_refusals_summarized"
	// identity.grant_widened records a grant mutation on a MACHINE principal
	// that made plaintext newly reachable. It is a separate event from
	// grant.created because it is a separate fact: a grant landing on a
	// machine principal re-scopes every credential already in circulation,
	// instantly, with nobody re-presenting anything.
	EventMachineGrantWidened EventType = "identity.grant_widened"
	// identity.lifetime_policy_changed records the instance lifetime
	// controls moving, with the credentials the change clamped or stranded —
	// the enumeration the actor was shown before it committed.
	EventCredentialPolicyChanged EventType = "identity.lifetime_policy_changed"
	// identity.credentials_listed is the metadata read. It is audited rather
	// than `audited: none` for the same reason grant.membership_read is:
	// reading which credentials can reach production is not a bare tenant
	// read.
	EventCredentialsListed EventType = "identity.credentials_listed"
	// identity.lifetime_policy_read is the instance-scoped read of the
	// lifetime controls. Instance-class operations cannot be `audited: none`
	// under the audit-model ADR's default-deny permit rule, and this is the
	// same shape auth.provider_read already has for OIDC configuration.
	EventCredentialPolicyRead EventType = "identity.lifetime_policy_read"

	// identity.* — OIDC federation and the machine delivery surface (#62,
	// machine-identities ADR § Federation, § JWKS, § Restore, § Audit
	// attribution).
	//
	// identity.binding_created records a federated binding coming into
	// existence, and — when it replaced one — which. There is deliberately no
	// `binding_modified`: a binding is IMMUTABLE, so every change is a
	// replacement, and an event type for an operation that cannot happen would
	// suggest it can. The predecessor's death is recorded by
	// identity.credential_revoked with `cause: replaced`, at the same
	// cardinality an ordinary revoke has.
	EventBindingCreated EventType = "identity.binding_created"
	// identity.binding_reactivated records a restore-time RE-VALIDATION of one
	// binding. It carries the `reactivated_at` instant and the clock-skew
	// margin, because together they are the permanent predicate every later
	// token is measured against — an investigator asking "why was this token
	// refused" needs both numbers, and only this row has them.
	EventBindingReactivated EventType = "identity.binding_reactivated"
	// identity.federation_issuer_changed records an instance-scoped issuer
	// configuration coming into existence, moving, or going away. The ADR names
	// "federation issuer configuration" in its audit propagation, and the
	// reason is the blast radius: an issuer is an external authority the
	// instance trusts to name principals.
	EventFederationIssuerChanged EventType = "identity.federation_issuer_changed"
	// identity.federation_issuer_read is the instance-scoped read. Not
	// `audited: none`: the audit-model ADR's default-deny permit rule admits
	// only tenant-class bare-`read` operations, and reading which external
	// authorities the instance trusts is neither.
	EventFederationIssuerRead EventType = "identity.federation_issuer_read"
	// identity.federation_refused records a federated presentation failing, BY
	// CAUSE, with a closed enum covering not-a-token, unknown issuer,
	// unavailable and stale keys, signature, token age and span, audience,
	// claim, the CI event rule, the restore predicate, and an unbound identity.
	//
	// #61 deliberately registered no machine authentication-failure event. This
	// is one of two exceptions (the other is identity.network_refused, a live
	// credential used from the wrong place), and what changed is that the asymmetry it would have
	// claimed is now real: a federated refusal has causes a human session
	// refusal does not have — an unreachable issuer, a rotated key, a pinned
	// claim that moved — and an operator debugging a fleet that stopped
	// authenticating has no other way to tell them apart. Aggregation is
	// permitted for failure floods and for nothing else, per #16.
	EventFederationRefused EventType = "identity.federation_refused"
	// identity.jwks_refresh_failed records both halves of the ADR's JWKS
	// obligation: a refresh failure the cache ABSORBED by serving keys inside
	// the staleness window, and the staleness-bound BREACH that fails closed.
	// One type, discriminated by `served_stale` and `staleness_breached`,
	// because they are the same fact about the same object at two severities
	// and splitting them would make a reader join two streams to answer "was
	// this issuer reachable".
	EventJWKSRefreshFailed EventType = "identity.jwks_refresh_failed"
	// identity.delivery_fetched is the machine fetch record. `disposition`
	// distinguishes a full authorized delivery from a "current" answer, and the
	// ADR requires exactly one immutable record per conditional fetch that
	// delivered nothing — never aggregated, never a counter, never a mutable
	// last-seen field.
	EventDeliveryFetched EventType = "identity.delivery_fetched"
	// Delivery-target condition reporting (#788, k8s-condition-reporting ADR
	// D8): a new row, a tombstone, a purge and each refused report. An
	// accepted repeat report emits nothing.
	EventDeliveryTargetCreated    EventType = "identity.delivery_target_created"
	EventDeliveryTargetTombstoned EventType = "identity.delivery_target_tombstoned"
	EventDeliveryTargetPurged     EventType = "identity.delivery_target_purged"
	EventDeliveryTargetRefused    EventType = "identity.delivery_target_refused"
	// identity.offline_records_reconciled is one access-class envelope per
	// reconciliation call; per-key disclosures remain separate immutable events.
	EventOfflineRecordsReconciled EventType = "identity.offline_records_reconciled"

	// identity.disclosure is the per-VALUE disclosure event on a machine fetch
	// (#64, machine-identities ADR § Audit attribution). #15's locked
	// cardinality holds: one immutable event per delivered value, never
	// collapsed, never counted. It fires only for keys whose PLAINTEXT actually
	// crossed — a `config` value under `read`, a `secret` value under
	// `read ∧ reveal` (or `read ∧ reveal-history` for a pinned non-current
	// revision) — so a presence-only key emits nothing, because no value
	// crossed, and a `current` answer emits nothing at all. Each event
	// references the fetch record (identity.delivery_fetched) by correlation
	// id: the fetch is the envelope, the per-value events are its contents
	// (audit-model ADR § envelope).
	EventDisclosure EventType = "identity.disclosure"

	// NOT REGISTERED HERE, deliberately: a machine AUTHENTICATION-FAILURE event.
	// A failed machine presentation today rides the SAME silent path a failed
	// human session does at the chokepoint; giving machines a failure event
	// humans do not have would claim an asymmetry the system does not
	// implement. It lands with the pre-authentication admission wiring.

	// scim.* — SCIM provisioning (#73, scim-provisioning ADR §10). The set is
	// CLOSED at that ADR's lock, with a versioned v1 payload schema per entry
	// declared here rather than deferred: every field required unless the
	// schema says otherwise, ids are the rows' own ids, IdP-originated strings
	// are sanitized and bounded free text, and the derived subject NEVER
	// appears in plaintext. `subject_digest` is a per-event privately blinded
	// HMAC-SHA256 commitment, not a guessable bare subject hash. Immutable
	// resource/account IDs provide correlation. Historical bare hashes remain
	// sensitive; new commitments retain the same 64-character hex spelling.
	//
	// One entry the ADR table names is deliberately ABSENT: `scim.binding_updated`.
	// See the handoff — the locked administration surface fixes no
	// binding-mutation verb (the subject source and NameID profile are
	// immutable at creation, §5.1, and the provider reference is read-only,
	// §1), so the binding row has no field a human can address. Registering an
	// event with no emitter is exactly what the registry-closure invariant
	// forbids.
	EventSCIMUserProvisioned EventType = "scim.user_provisioned"
	EventSCIMUserUpdated     EventType = "scim.user_updated"
	// scim.account_linked is the instance trail's half of a provisioning: whether
	// the account already existed is a fact about the instance, not the org.
	EventSCIMAccountLinked     EventType = "scim.account_linked"
	EventSCIMUserDeprovisioned EventType = "scim.user_deprovisioned"
	EventSCIMUserDeleted       EventType = "scim.user_deleted"

	EventSCIMGroupCreated    EventType = "scim.group_created"
	EventSCIMGroupUpdated    EventType = "scim.group_updated"
	EventSCIMGroupDeleted    EventType = "scim.group_deleted"
	EventSCIMGroupMembership EventType = "scim.group_membership_changed"

	// The lockout pair (§2.4). Entry names the retained grant and the cause;
	// the cure event is its own registered name, not a flag on the first.
	EventSCIMLockoutRetention         EventType = "scim.lockout_retention"
	EventSCIMLockoutRetentionReleased EventType = "scim.lockout_retention_released"

	EventSCIMBindingCreated EventType = "scim.binding_created"
	EventSCIMBindingDeleted EventType = "scim.binding_deleted"

	EventSCIMMappingCreated EventType = "scim.mapping_created"
	EventSCIMMappingUpdated EventType = "scim.mapping_updated"
	EventSCIMMappingDeleted EventType = "scim.mapping_deleted"

	// `scim.credential_rotated` is not a second verb: overlap rotation IS
	// mint-new-then-revoke-old, so a mint that joins an already-live credential
	// is the rotation and says so, while the first mint of a binding's life is
	// a plain mint.
	EventSCIMCredentialMinted  EventType = "scim.credential_minted"
	EventSCIMCredentialRotated EventType = "scim.credential_rotated"
	EventSCIMCredentialRevoked EventType = "scim.credential_revoked"

	EventSCIMAttentionEntered EventType = "scim.attention_entered"
	EventSCIMAttentionCleared EventType = "scim.attention_cleared"

	// The authenticated read/list/filter stream. `access` class, like the fetch
	// stream: the ADR withdraws by name the earlier claim that every SCIM
	// operation is mutating. The discovery endpoints are the one SCIM surface
	// carrying no tenant data and are annotated as a probe class rather than
	// being silently unaudited.
	EventSCIMDirectoryRead EventType = "scim.directory_read"

	// scim.admin_read is the ADMINISTRATION surface's read stream. It is a
	// separate name rather than a widened `scim.directory_read` because §10
	// closes that event's `resource_type` to `{user, group, discovery}` — the
	// identity provider's own wire — and a binding, mapping or credential
	// listing is a human reading configuration, not the IdP walking a
	// directory. Same `access` retention class.
	EventSCIMAdminRead EventType = "scim.admin_read"

	// scim.credential_refused records an authentication failure on the wire —
	// today, the credential-versus-binding-path mismatch §8 requires to be
	// audited. The RESPONSE is the uniform 401 either way; the trail is where
	// the distinction lives, which is the whole point of auditing it.
	EventSCIMCredentialRefused EventType = "scim.credential_refused"
	// remote.* — multi-instance (#71, multi-instance ADR § Audit). Both sides
	// of the relationship land in the INSTANCE trail: a remote entry, a
	// connection credential and an origin allowlist are all instance
	// configuration, and the directory listing addresses no tenant.
	//
	// Viewing side. remote.added carries the pin digest because the pin IS the
	// trust decision a human made interactively, and an audit trail that
	// recorded the URL but not the key the operator confirmed would record the
	// wrong half.
	EventRemotePairingPrepared      EventType = "remote.pairing_prepared"
	EventRemotePairingInviteCreated EventType = "remote.pairing_invite_created"
	EventRemotePairingInvitesListed EventType = "remote.pairing_invites_listed"
	EventRemotePairingInviteRevoked EventType = "remote.pairing_invite_revoked"
	EventRemotePairingFinished      EventType = "remote.pairing_finished"
	EventRemotePairingFailed        EventType = "remote.pairing_failed"
	EventRemoteAdded                EventType = "remote.added"
	EventRemoteRemoved              EventType = "remote.removed"
	EventRemoteRenamed              EventType = "remote.renamed"
	// remote.fetch_failed carries the closed outcome enum, never a raw
	// transport error: unreachable / credential-rejected / pin-mismatch /
	// redirect-refused / identity-conflict / self-connected. The operator's fix
	// differs per outcome, which is the whole reason the enum is closed rather
	// than a message.
	EventRemoteFetchFailed EventType = "remote.fetch_failed"
	// remote.directory_viewed is the listing read, audited because it is
	// FOREIGN STRUCTURE and `instance-directory` is a read-is-power grant — the
	// audit-model ADR's own argument applied to this ADR's own data. Successful
	// fetches ride this event: the fetch happens because of the view, so they
	// are not separately per-remote evented.
	EventRemoteDirectoryViewed EventType = "remote.directory_viewed"

	// Serving side.
	EventRemoteCredentialMinted  EventType = "remote.credential_minted"
	EventRemoteCredentialRevoked EventType = "remote.credential_revoked"
	// remote.directory_served is one event per authenticated listing serve,
	// actor = the instance-connection principal, in the ACCESS retention class
	// because it is the machine-fetch stream shape.
	EventRemoteDirectoryServed EventType = "remote.directory_served"
	// remote.origin_allowlist_changed brackets the consent list, and the
	// removal event carries the count of workspace sessions the same
	// transaction killed — de-allowlisting is a kill switch, and a trail that
	// recorded the config change but not its blast radius would understate it.
	EventRemoteOriginAllowlistChanged EventType = "remote.origin_allowlist_changed"
	// Workspace lifecycle. Each carries the normalized requesting origin and
	// the handoff transaction id; the session artifact id is present where a
	// session exists. A FAILED handoff predates any session, so its session
	// field is explicitly nullable and the transaction id is the correlating
	// key.
	EventRemoteWorkspaceSessionIssued  EventType = "remote.workspace_session_issued"
	EventRemoteWorkspaceSessionRevoked EventType = "remote.workspace_session_revoked"
	EventRemoteHandoffFailed           EventType = "remote.handoff_failed"

	// The three read events below are NOT in the multi-instance ADR's § Audit
	// enumeration, and they are here anyway because the AUDIT ADR forces them:
	// its default-deny permit rule admits `audited: none` only for tenant-class
	// bare-`read` operations, and each of these is an instance-class read of
	// custody or ceremony state. Registering them is the same disposition #54
	// took when it added auth.provider_read for exactly this collision, and #61
	// repeated for identity.lifetime_policy_read. Flagged for review as a #71
	// addition rather than smuggled in as if the ADR had named them.
	EventRemoteCredentialsListed   EventType = "remote.credentials_listed"
	EventRemoteOriginAllowlistRead EventType = "remote.origin_allowlist_read"
	// remote.workspace_handoff_read is the approve page reading a live
	// transaction's authoritative purpose and any step-up binding by state. It
	// is an authenticated human read of ceremony state, so it cannot take the
	// silent permit rule — and a caller can read then close the popup, producing
	// neither an approval nor an issuance, so no other event subsumes it.
	EventRemoteWorkspaceHandoffRead EventType = "remote.workspace_handoff_read"

	// adapter.* — deployment-module configuration, provider inspection and
	// durable per-request external-effect linkage (#65).
	EventAdapterConfigure         EventType = "adapter.configure"
	EventAdapterCredentialReplace EventType = "adapter.credential_replace"
	EventAdapterCredentialRevoke  EventType = "adapter.credential_revoke"
	EventAdapterAdopt             EventType = "adapter.adopt"
	EventAdapterInspect           EventType = "adapter.inspect"
	EventAdapterPlan              EventType = "adapter.plan"
	EventAdapterTest              EventType = "adapter.test"
	EventAdapterSyncRequested     EventType = "adapter.sync_requested"
	EventAdapterPushIntent        EventType = "adapter.push_intent"
	EventAdapterPushOutcome       EventType = "adapter.push_outcome"
	EventAdapterKeyDelivered      EventType = "adapter.key_delivered"
	EventAdapterAbort             EventType = "adapter.abort"
	EventAdapterScrub             EventType = "adapter.scrub"
	EventAdapterSuperseded        EventType = "adapter.superseded"

	// Generic file destinations (#164): configuration of a pull-class target,
	// its metadata read, and each change the bound client reports applying.
	// No path, format or value ever appears: the server never learns them.
	EventFileTargetConfigured EventType = "file_target.configured"
	EventFileTargetInspected  EventType = "file_target.inspected"
	EventFileTargetApplied    EventType = "file_target.applied"

	// Dynamic secrets (#147).
	EventDynamicProviderConfigured        EventType = "dynamic.provider_configured"
	EventDynamicProviderCredentialReplace EventType = "dynamic.provider_credential_replace"
	EventDynamicProviderCredentialRevoke  EventType = "dynamic.provider_credential_revoke"
	EventDynamicProviderDeleted           EventType = "dynamic.provider_deleted"
	EventDynamicProviderInspected         EventType = "dynamic.provider_inspected"
	EventDynamicLeaseTransitionIntent     EventType = "dynamic.lease_transition_intent"
	EventDynamicLeaseTransitionOutcome    EventType = "dynamic.lease_transition_outcome"
	EventDynamicLeaseDisclosed            EventType = "dynamic.lease_disclosed"
	EventDynamicLeaseSettleRequested      EventType = "dynamic.lease_settle_requested"
	// Scheduled credential rotation configuration (#148, S1). One event covers
	// create, pause, resume and delete; action says which. Run events arrive
	// with the run state machine (S2).
	EventRotationConfigured EventType = "rotation.configured"
	// A manual run requested (#148, S2b-1): run_id is the run the executor will
	// start, skip_overlap whether it revokes right after the publish.
	EventRotationRunNow EventType = "rotation.run_now"
	// Rotation run transitions (#148, S2): an INTENT before each provider
	// side effect, an OUTCOME after, and a quarantine when a candidate or
	// superseded role may be live and unconfirmed.
	EventRotationRunIntent   EventType = "rotation.run_intent"
	EventRotationRunOutcome  EventType = "rotation.run_outcome"
	EventRotationQuarantined EventType = "rotation.quarantined"
	// SSH user certificates (#155).
	EventSSHCAConfigured       EventType = "ssh.ca_configured"
	EventSSHCARotated          EventType = "ssh.ca_rotated"
	EventSSHCAKeyRetired       EventType = "ssh.ca_key_retired"
	EventSSHCADeleted          EventType = "ssh.ca_deleted"
	EventSSHProfileConfigured  EventType = "ssh.profile_configured"
	EventSSHProfileDeleted     EventType = "ssh.profile_deleted"
	EventSSHCertificateIssued  EventType = "ssh.certificate_issued"
	EventSSHCertificateRevoked EventType = "ssh.certificate_revoked"

	// Transit (#156, transit ADR D8). Every event records a decision about a
	// key: its id, versions, states and policy values. No schema below has a
	// field that can carry plaintext, ciphertext, context, signatures, MACs,
	// digests, data keys or key material.
	EventTransitKeyCreated      EventType = "transit.key_created"
	EventTransitKeyConfigured   EventType = "transit.key_configured"
	EventTransitKeyRotated      EventType = "transit.key_rotated"
	EventTransitKeyStateChanged EventType = "transit.key_state_changed"
	EventTransitKeyTrimmed      EventType = "transit.key_trimmed"
	EventTransitKeyDestroyed    EventType = "transit.key_destroyed"
	EventTransitOperation       EventType = "transit.operation"
	// Private PKI (#154, docs/adr/pki.md).
	EventPKIInventoryRead                EventType = "pki.inventory_read"
	EventPKIIssuer                       EventType = "pki.issuer"
	EventPKIProfile                      EventType = "pki.profile"
	EventPKICertificateTransitionIntent  EventType = "pki.certificate_transition_intent"
	EventPKICertificateTransitionOutcome EventType = "pki.certificate_transition_outcome"
	EventPKICertificateKeyDisclosed      EventType = "pki.certificate_key_disclosed"
	EventPKICRLPublished                 EventType = "pki.crl_published"

	// remote.* — the multi-instance categories (#71, multi-instance ADR §
	// Audit) ARE registered above, every one of them that has an honest
	// emitter, including remote.directory_served; its audited_exemptions.json
	// pin is gone with the serving surface that now emits it, and
	// remote_e2e_test.go asserts on both engines that no registered remote.*
	// type is declared without being emitted.
	//
	// TWO of that category are deliberately unregistered, because neither has a
	// moment at which this build could truthfully emit it.
	//
	// The dedicated remote.auth_failed type remains unregistered. Rejected
	// directory credentials use #1034's bounded auth.request_refused summaries
	// at the canonical boundary; an extra remote event would duplicate them.

	// The second, and this is the one acceptance
	// criterion #71 does not meet: remote.workspace_session_expired. Expiry is
	// passive, with no per-workspace expiry job. A session
	// authentication miss now has a bounded generic summary, without claiming
	// that an unverified artifact existed or passively expired. No moment
	// exists at which this instance could
	// truthfully emit it, and the closure invariant below refuses a type with
	// no emitter — rightly, because registering it would be dead catalogue
	// asserting a guarantee nothing upholds. It lands with a scheduler, the way
	// #64's per-value disclosure event landed with the value-delivering fetch.
)

// TypeSpec is one registry row: the payload schema with its version, the
// retention class (exactly one — CI invariant 10), the licensed outcomes
// (CI invariant 12) and the trails the type may land in.
type TypeSpec struct {
	SchemaVersion int
	Retention     RetentionClass
	Outcomes      map[Outcome]bool
	Trails        map[Trail]bool
	Schema        Schema
}

// filterSchema is the normalized filter structure recorded on audit.* events
// — the parsed filter parameters, never the raw query string (audit-model
// ADR § Free-text hygiene).
var filterSchema = Schema{
	"filter_from":      {Kind: KindString},
	"filter_to":        {Kind: KindString},
	"filter_after_seq": {Kind: KindInt},
	// The session ceiling an interactive query pins (#502); absent on exports.
	"filter_to_seq": {Kind: KindInt},
	"filter_limit":  {Kind: KindInt, Required: true},
	// The equality selectors (#502): parsed, normalized values — the acting
	// principal, the operation (event type), the outcome, the resource, and the
	// correlation that links an act's INTENT and OUTCOME — never a raw query
	// string. Present only when the caller set them.
	"filter_actor":          {Kind: KindString},
	"filter_actor_name":     {Kind: KindString},
	"filter_type":           {Kind: KindString},
	"filter_outcome":        {Kind: KindString},
	"filter_outcomes":       {Kind: KindStringList},
	"filter_object_type":    {Kind: KindString},
	"filter_object_id":      {Kind: KindString},
	"filter_correlation_id": {Kind: KindString},
	"filter_key":            {Kind: KindString},
	// Present only for a newest-first read.
	"filter_newest_first": {Kind: KindBool},
}

func merged(a, b Schema) Schema {
	out := Schema{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

var pinMutationSchema = Schema{
	"workload_principal_id": {Kind: KindString, Required: true},
	"revision":              {Kind: KindInt, Required: true},
	"expires_at":            {Kind: KindString, Required: true},
	"schema_override":       {Kind: KindBool, Required: true},
	"history_authorized":    {Kind: KindBool, Required: true},
}

// registry is the closed catalogue, unexported so closure holds
// structurally, not by convention — consumers read through Spec/Types.
// Every emitted event type exists here with a payload schema, version and
// retention class; growth happens only alongside the operation that emits
// the new type (completeness is CI invariant 2, wired to the
// probe-classification registry).
var registry = map[EventType]TypeSpec{
	EventRequestRefused: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"window_start":    {Kind: KindInt, Required: true, NonNegative: true},
			"window_end":      {Kind: KindInt, Required: true, NonNegative: true},
			"stage":           {Kind: KindString, Required: true, Enum: []string{"artifact", "credential-conflict", "proof", "csrf", "admission"}},
			"count":           {Kind: KindInt, Required: true, AtLeast: 1},
			"unsampled_count": {Kind: KindInt, Required: true, NonNegative: true},
			"samples": {Kind: KindObjectList, Required: true, MaxLen: RefusalSampleLimit, ObjectSchema: Schema{
				"source_ip":  {Kind: KindString, Required: true, MaxBytes: 45},
				"request_id": {Kind: KindString, Required: true, MaxBytes: 36},
				"operation":  {Kind: KindString, Required: true, MaxBytes: 128},
			}},
		},
	},
	EventSelfConfigMigrated: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{
		"migration_version": {Kind: KindInt, Required: true, NonNegative: true}, "owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, Required: true, NonNegative: true}, "generation": {Kind: KindInt, Required: true, NonNegative: true},
	}},
	// A selected, or possibly unprotected, transport profile below strict (#1127).
	EventTransportTLSDowngraded: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true, TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "source": {Kind: KindString, Required: true, Enum: []string{"environment", "managed_apply", "host_recovery"}},
		"cause": {Kind: KindString, Required: true, Enum: []string{"profile_selected", "certificate_removed", "certificate_unproven"}},
	}},
	EventSelfConfigRecovered: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, Required: true, NonNegative: true}, "generation": {Kind: KindInt, Required: true, NonNegative: true}}},
	EventSelfConfigStatusRead: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigAdopted: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigTargetCommitted: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigResumed: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigDeploymentRestoreRequested: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, Required: true, NonNegative: true}, "generation": {Kind: KindInt, Required: true, NonNegative: true}, "job_id": {Kind: KindString, Required: true}, "plan_digest": {Kind: KindString, Required: true},
	}},

	EventSelfConfigApplyRequested: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "cancelled", "none"}},
	}},

	EventSelfConfigTestRequested: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigTestCompleted: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigProjectPrepared: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigApplied: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "activation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventSelfConfigRecoveryFenced: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true}, Schema: Schema{
		"owner_instance_id": {Kind: KindString, Required: true}, "revision": {Kind: KindInt, NonNegative: true}, "generation": {Kind: KindInt, NonNegative: true}, "job_id": {Kind: KindString}, "node_id": {Kind: KindString}, "error_code": {Kind: KindString, Enum: []string{"invalid_config", "incompatible_schema", "preparation_failed", "preparation_timeout", "convergence_timeout", "restored", "transport_failed", "none"}},
	}},

	EventAuthProfileUpdated: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		// Failure: a rename refused because the username is taken.
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{"account_id": {Kind: KindString, Required: true}},
	},
	EventPrivacySubjectCorrected:  privacySubjectSpec,
	EventPrivacySubjectReleased:   privacySubjectSpec,
	EventPrivacySubjectExported:   privacySubjectSpec,
	EventPrivacySubjectRestricted: privacySubjectSpec,
	EventPrivacySubjectErased:     privacySubjectSpec,

	EventIncidentOpened:             incidentSpecs[EventIncidentOpened],
	EventIncidentItemIntent:         incidentSpecs[EventIncidentItemIntent],
	EventIncidentItemOutcome:        incidentSpecs[EventIncidentItemOutcome],
	EventIncidentClosed:             incidentSpecs[EventIncidentClosed],
	EventIncidentPrincipalContained: incidentSpecs[EventIncidentPrincipalContained],
	EventIncidentPrincipalReleased:  incidentSpecs[EventIncidentPrincipalReleased],

	EventGrantDenied: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeDenied: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			// The operation attempted and the formula that failed, by name —
			// never a missing-grant enumeration (authorization oracle).
			"operation":  {Kind: KindString, Required: true},
			"formula":    {Kind: KindString, Required: true},
			"resolution": {Kind: KindString, Required: true, Enum: []string{"resolvable", "unresolvable"}},
			// Set when the caller holds the authority but this session owes a
			// TOTP step-up before it may use instance-admin authority (DEC-24).
			"reason": {Kind: KindString, Enum: []string{"instance-step-up", "admin-channel"}},
			// Unresolvable denials only: the addressed identifiers as
			// caller-asserted claims — no chain exists, so none is recorded.
			"claimed_org":     {Kind: KindFreeText},
			"claimed_project": {Kind: KindFreeText},
			"claimed_env":     {Kind: KindFreeText},
		},
	},
	EventAuditQuery: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: merged(filterSchema, Schema{
			"row_count": {Kind: KindInt, Required: true},
		}),
	},
	EventAuditExportStarted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeIntent: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema:        filterSchema,
	},
	EventAuditExportCompleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes: map[Outcome]bool{
			OutcomeSuccess: true, OutcomeFailure: true, OutcomeDisconnected: true,
		},
		Trails: map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"rows_streamed": {Kind: KindInt, Required: true},
			"cause":         {Kind: KindString},
		},
	},
	EventAuthLogin: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"method":           {Kind: KindString, Required: true}, // local-password | …
			"artifact":         {Kind: KindString, Required: true, Enum: []string{"cli", "browser"}},
			"subject_resolved": {Kind: KindBool, Required: true},
			"account_id":       {Kind: KindString},
			"assurance":        {Kind: KindString, Enum: []string{"single-factor", "multi-factor"}},
			"cause":            {Kind: KindString}, // failures only, by class never by detail
			// challenge_id names the login challenge issued when the password step
			// passes but a second factor still stands (#760); the session it will
			// mint is recorded by its own session_created event on the finish op.
			"challenge_id": {Kind: KindString},
		},
	},
	EventAuthLogout: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"session_id": {Kind: KindString, Required: true},
			"artifact":   {Kind: KindString, Required: true},
		},
	},
	EventAuthArtifactClassRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"operation":      {Kind: KindString, Required: true},
			"artifact_class": {Kind: KindString, Required: true},
			"cause": {Kind: KindString, Required: true,
				Enum: []string{"class-mismatch", "enrolment-required", "invalid-developer-credential"}},
		},
	},
	EventAuthAdminPublicChannel: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"session_id": {Kind: KindString, Required: true},
			"exception":  {Kind: KindString, Required: true, Enum: []string{"E-23"}},
		},
	},
	EventAuthSessionCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"session_id": {Kind: KindString, Required: true},
			"artifact":   {Kind: KindString, Required: true},
			"method":     {Kind: KindString, Required: true},
			"assurance":  {Kind: KindString, Required: true},
		},
	},
	EventAuthAuthorityMinted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"authority_id": {Kind: KindString, Required: true},
			"account_id":   {Kind: KindString, Required: true},
			"issued_by":    {Kind: KindString, Required: true, Enum: []string{"bootstrap", "credential-reset", "break-glass", "recovery", "invitation"}},
			"delivery":     {Kind: KindString, Required: true, Enum: []string{"file", "terminal", "stdout", "response"}},
		},
	},
	EventAuthCredentialEstablished: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"kind": {Kind: KindString, Enum: []string{"oidc", "oauth2"}},
			// Recorded at every consumption (#610): the password path and a
			// federated claim of either kind.
			"established_credential_kind": {Kind: KindString, Enum: []string{"password", "oidc", "oauth2"}},
			"identity_id":                 {Kind: KindString}, "provider_id": {Kind: KindString},
			"authority_id": {Kind: KindString, Required: true},
			"account_id":   {Kind: KindString, Required: true},
			"credential":   {Kind: KindString, Required: true}, // the credential class established
		},
	},
	EventAuthAuthorityRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// By class, never by detail, so the trail does not become the
			// oracle the response deliberately is not. `purpose` is a claim
			// refusal (#610): a recovery-issued authority, or an account that
			// already holds a credential.
			"cause": {Kind: KindString, Required: true, Enum: []string{"malformed", "unknown", "consumed", "expired", "epoch-superseded", "purpose", "linked-identity", "instance-step-up"}},
		},
	},
	EventAuthThrottleCrossed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"scope":            {Kind: KindString, Required: true, Enum: []string{"account", "source-ip", "instance"}},
			"subject_resolved": {Kind: KindBool, Required: true},
			"account_id":       {Kind: KindString},
		},
	},
	EventAuthFactorEnrolled: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"factor":                 {Kind: KindString, Required: true}, // totp
			"account_id":             {Kind: KindString, Required: true},
			"authorizing_credential": {Kind: KindString, Required: true}, // the proof class
		},
	},
	EventAuthFactorRemoved: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"factor":                 {Kind: KindString, Required: true},
			"account_id":             {Kind: KindString, Required: true},
			"authorizing_credential": {Kind: KindString, Required: true},
		},
	},
	EventAuthRecoveryCodesGenerated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"account_id":             {Kind: KindString, Required: true},
			"count":                  {Kind: KindInt, Required: true},
			"authorizing_credential": {Kind: KindString, Required: true},
		},
	},
	EventAuthRecoveryCodeConsumed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"subject_resolved": {Kind: KindBool, Required: true},
			"account_id":       {Kind: KindString},
			"authority_id":     {Kind: KindString}, // success only
			"factors_retired":  {Kind: KindBool},   // success only
			"passkeys_retired": {Kind: KindInt},    // success only
			"cause":            {Kind: KindString}, // failures only, by class
		},
	},
	EventAuthReauthenticated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"session_id": {Kind: KindString, Required: true},
			"factor":     {Kind: KindString, Required: true}, // totp
		},
	},
	EventAuthCLIReauthHandoff: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"phase": {Kind: KindString, Required: true, Enum: []string{"start", "inspect", "approve", "redeem"}},
			// Unknown or malformed front-channel artifacts cannot be resolved to
			// a row; optional fields are populated only after the internal row is
			// known. They never contain state, code, verifier, bearer or credential.
			"handoff_id":      {Kind: KindString},
			"operation":       {Kind: KindString},
			"environment_ids": {Kind: KindStringList},
			"cause": {Kind: KindString, Enum: []string{
				"invalid_request", "unauthenticated", "unauthorized", "invalid_or_expired",
				"reauth_required", "pkce_mismatch", "already_consumed",
			}},
		},
	},
	EventAuthPasskeyAdded: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"account_id":             {Kind: KindString, Required: true},
			"credential_id":          {Kind: KindString, Required: true}, // the surrogate row id
			"authorizing_credential": {Kind: KindString, Required: true}, // the proof class
			"discoverable":           {Kind: KindBool, Required: true},   // login-capable (B13)
		},
	},
	EventAuthPasskeyRemoved: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"account_id":             {Kind: KindString, Required: true},
			"credential_id":          {Kind: KindString, Required: true},
			"authorizing_credential": {Kind: KindString, Required: true},
		},
	},
	EventAuthPasskeyCloned: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"account_id":     {Kind: KindString, Required: true},
			"credential_id":  {Kind: KindString, Required: true},
			"sessions_swept": {Kind: KindInt, Required: true},
		},
	},
	EventAuthPasswordChanged: {
		SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{"account_id": {Kind: KindString, Required: true}, "first": {Kind: KindBool, Required: true}, "authorizing_credential": {Kind: KindString, Required: true, Enum: []string{"password", "totp", "establish"}}},
	},
	EventCredentialEstablish: {
		SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{"account_id": {Kind: KindString, Required: true}, "identity_id": {Kind: KindString, Required: true}, "provider_id": {Kind: KindString, Required: true}, "kind": {Kind: KindString, Required: true, Enum: []string{"oidc", "oauth2"}}, "purpose": {Kind: KindString, Required: true, Enum: []string{"account-security"}}},
	},

	EventOAuth2Login: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"method":               {Kind: KindString, Required: true}, // oidc:<issuer>
			"purpose":              {Kind: KindString, Required: true, Enum: []string{"login", "claim"}},
			"account_id":           {Kind: KindString, Required: true},
			"assurance":            {Kind: KindString, Required: true, Enum: []string{"single-factor"}},
			"provider_id":          {Kind: KindString, Required: true},
			"provider_row_version": {Kind: KindInt, Required: true}, // policy read in the mint tx (A12)
			// The login's recorded intent and sign-up scope (#604 d8);
			// absent on reauth.
			"intent":     {Kind: KindString, Enum: []string{"sign-in", "sign-up"}},
			"signup_org": {Kind: KindString},
		},
	},
	EventOAuth2Refused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// Closed cause enum, by class never by detail.
			"cause":       {Kind: KindString, Required: true, Enum: []string{"mixup", "state", "purpose", "idp-error", "expired", "unknown-identity", "binding", "reconciliation", "epoch", "downgrade", "userinfo-error", "identity-exists"}},
			"purpose":     {Kind: KindString, Enum: []string{"login", "link", "claim", "establish", "reauth"}},
			"provider_id": {Kind: KindString},
			// A refused login's recorded intent and sign-up scope (#604 d8).
			"intent":     {Kind: KindString, Enum: []string{"sign-in", "sign-up"}},
			"signup_org": {Kind: KindString},
		},
	},
	EventOIDCLogin: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"method":               {Kind: KindString, Required: true}, // oidc:<issuer>
			"purpose":              {Kind: KindString, Required: true, Enum: []string{"login", "reauth", "claim"}},
			"account_id":           {Kind: KindString, Required: true},
			"assurance":            {Kind: KindString, Required: true, Enum: []string{"single-factor", "multi-factor"}},
			"provider_id":          {Kind: KindString, Required: true},
			"acr":                  {Kind: KindString},              // provider-asserted, raw (A12)
			"amr":                  {Kind: KindString},              // provider-asserted, raw joined (A12)
			"provider_row_version": {Kind: KindInt, Required: true}, // policy read in the mint tx (A12)
			// The login's recorded intent and sign-up scope (#604 d8);
			// absent on reauth.
			"intent":     {Kind: KindString, Enum: []string{"sign-in", "sign-up"}},
			"signup_org": {Kind: KindString},
		},
	},
	EventOIDCRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// Closed cause enum, by class never by detail.
			"cause": {Kind: KindString, Required: true, Enum: []string{
				"mixup", "nonce", "purpose", "state", "issuer", "audience", "signature", "epoch",
				"idp-error", "expired", "unknown-identity", "no-assurance-policy", "no-auth-time", "binding",
				"reconciliation", "window-zero", "no-possession", "downgrade", "identity-exists",
			}},
			// The refused transaction's purpose, recorded once it resolved.
			"purpose":     {Kind: KindString, Enum: []string{"login", "link", "reauth", "claim", "establish"}},
			"provider_id": {Kind: KindString},
			// A refused login's recorded intent and sign-up scope (#604 d8).
			"intent":     {Kind: KindString, Enum: []string{"sign-in", "sign-up"}},
			"signup_org": {Kind: KindString},
		},
	},
	EventIdentityLinked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"kind":                   {Kind: KindString, Required: true},
			"account_id":             {Kind: KindString, Required: true},
			"identity_id":            {Kind: KindString, Required: true},
			"provider_id":            {Kind: KindString, Required: true},
			"authorizing_credential": {Kind: KindString, Required: true},
		},
	},
	EventIdentityUnlinked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"kind":                   {Kind: KindString, Required: true},
			"account_id":             {Kind: KindString, Required: true},
			"identity_id":            {Kind: KindString, Required: true},
			"authorizing_credential": {Kind: KindString, Required: true},
		},
	},
	EventIdentityUnlinkedByDirectory: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"kind":            {Kind: KindString, Required: true},
			"account_id":      {Kind: KindString, Required: true},
			"identity_id":     {Kind: KindString, Required: true},
			"provider_id":     {Kind: KindString, Required: true},
			"lifecycle_event": {Kind: KindString, Required: true, Enum: []string{"user.deleted"}},
			"sessions_swept":  {Kind: KindInt, Required: true},
		},
	},
	EventSessionsSweptByDirectory: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"account_id":      {Kind: KindString, Required: true},
			"identity_id":     {Kind: KindString, Required: true},
			"provider_id":     {Kind: KindString, Required: true},
			"lifecycle_event": {Kind: KindString, Required: true, Enum: []string{"user.updated.banned"}},
			"sessions_swept":  {Kind: KindInt, Required: true},
		},
	},
	EventAccountNoLoginCredential: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"account_id": {Kind: KindString, Required: true},
			"cause":      {Kind: KindString, Required: true, Enum: []string{"directory-user-deleted"}},
		},
	},

	EventOIDCProviderChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"kind":           {Kind: KindString, Enum: []string{"oidc", "saml", "oauth2"}},
			"provider_id":    {Kind: KindString, Required: true},
			"change":         {Kind: KindString, Required: true, Enum: []string{"created", "updated", "deleted"}},
			"sessions_swept": {Kind: KindInt, Required: true}, // federated sessions deleted (A3/A4)
		},
	},
	EventOIDCProviderRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"kind":      {Kind: KindString, Enum: []string{"oidc", "saml", "oauth2"}},
			"query":     {Kind: KindString, Required: true, Enum: []string{"get", "list"}},
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventSAMLLogin:             samlCeremonyEvent(),
	EventSAMLReauth:            samlCeremonyEvent(),
	EventSAMLProviderConfigure: samlProviderEvent(),
	EventSAMLProviderRefresh:   samlProviderEvent(),
	EventSAMLProviderRemove:    samlProviderEvent(),
	EventSAMLCertChange: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"provider_id": {Kind: KindString, Required: true},
			"entity_id":   {Kind: KindString, Required: true},
			"change":      {Kind: KindString, Required: true},
			"fingerprint": {Kind: KindString, Required: true},
		},
	},
	EventSAMLEmailNameIDOptIn: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"provider_id": {Kind: KindString, Required: true},
			"entity_id":   {Kind: KindString, Required: true},
			"state":       {Kind: KindString, Required: true},
		},
	},
	EventSAMLSPKey: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"action":                {Kind: KindString, Required: true},
			"key_fingerprint":       {Kind: KindString, Required: true},
			"prior_key_fingerprint": {Kind: KindString},
		},
	},
	EventSAMLMetadataExpiryWarning: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"provider_id": {Kind: KindString, Required: true},
			"entity_id":   {Kind: KindString, Required: true},
			"valid_until": {Kind: KindString, Required: true},
			"threshold":   {Kind: KindString, Required: true},
		},
	},
	EventAuthInstanceSessionsRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"principals":                    {Kind: KindInt, Required: true},
			"sessions_revoked":              {Kind: KindInt, Required: true},
			"developer_credentials_revoked": {Kind: KindInt, Required: true},
		},
	},
	EventAuthCredentialResetIssued: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		// Failures are audited too (ADR - Recovery: "including failures"): a
		// network reset of an instance-capability target, or of an unknown
		// principal, records the attempt with its cause while the wire stays
		// uniform. The mint-specific fields are success-only.
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"target_principal": {Kind: KindString, Required: true},
			"issued_by":        {Kind: KindString, Required: true, Enum: []string{"credential-reset", "break-glass"}},
			"authority":        {Kind: KindString, Required: true, Enum: []string{"network", "local-host"}},
			"target_account":   {Kind: KindString}, // absent for an unknown-target failure
			"authority_id":     {Kind: KindString}, // success only
			"delivery":         {Kind: KindString}, // success only
			"sessions_revoked": {Kind: KindBool},   // success only
			"factors_cleared":  {Kind: KindBool},   // local-host --factors only
			"cause":            {Kind: KindString}, // failures only, by class
		},
	},
	EventAuthEffectiveWindowLowered: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"environment_id":      {Kind: KindString, Required: true},
			"new_window_seconds":  {Kind: KindInt, Required: true},
			"windows_invalidated": {Kind: KindInt, Required: true},
			"stranded_count":      {Kind: KindInt, Required: true},
			// The stranded-principal list the ADR requires the event to carry.
			// Principal ids are trusted vocabulary (prefixed UUIDs), joined with a
			// comma; empty when nothing is stranded.
			"stranded_principals": {Kind: KindString},
		},
	},
	EventOrgRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"query":     {Kind: KindString, Required: true, Enum: []string{"get", "list", "count"}},
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventOrgCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"org_id":   {Kind: KindString, Required: true},
			"org_name": {Kind: KindFreeText, Required: true},
			// How the org came to exist (#585 d11): an operator's create, or
			// a sign-up under a registration policy (actor = its authority).
			"origin":    {Kind: KindString, Required: true, Enum: []string{"manual", "registration"}},
			"policy_id": {Kind: KindString},
		},
	},
	EventProjectCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"name": {Kind: KindFreeText, Required: true},
		},
	},
	EventEnvCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"name": {Kind: KindFreeText, Required: true},
		},
	},
	EventEnvNoteChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        Schema{},
	},

	// The rest of the hierarchy's lifecycle (#48). All tenant-trail,
	// security-class, success-only: each row records a committed mutation, and
	// a refusal is either the uniform nonexistent response (no event — the
	// denial writer covers authorization) or a constraint refusal that
	// rolled back, leaving nothing to record.
	//
	// A rename carries BOTH names: "renamed to prod" without the previous name
	// makes the trail unable to answer what the operator actually changed.
	EventOrgRenamed:             hierarchyEvent(renameSchema("name")),
	EventOrgIdentityChanged:     hierarchyEvent(identitySchema()),
	EventProjectIdentityChanged: hierarchyEvent(identitySchema()),
	EventOrgDeleted:             hierarchyEvent(Schema{"name": {Kind: KindFreeText, Required: true}}),
	EventProjectRenamed:         hierarchyEvent(renameSchema("name")),
	EventProjectDeleted:         hierarchyEvent(Schema{"name": {Kind: KindFreeText, Required: true}}),
	EventEnvParameterChanged: hierarchyEvent(Schema{
		"name":    {Kind: KindFreeText, Required: true},
		"pattern": {Kind: KindFreeText},
		"action":  {Kind: KindString, Required: true, Enum: []string{"add", "delete"}},
	}),
	EventEnvRenamed: hierarchyEvent(renameSchema("name")),
	EventEnvDeleted: hierarchyEvent(Schema{"name": {Kind: KindFreeText, Required: true}, "purged_certificates": {Kind: KindInt, NonNegative: true}}),
	// The resulting order, not only its length: an investigator must be able to
	// tell "production and staging swapped" from any other permutation of the
	// same set. audit.Schema has no list kind, so the order is one
	// comma-joined string of server-minted ids — trusted vocabulary, not free
	// text, so no free-text bound applies.
	EventEnvReordered: hierarchyEvent(Schema{
		"environment_count": {Kind: KindInt, Required: true},
		"environment_order": {Kind: KindString, Required: true},
	}),
	// The folder payload field is `namespace`, not `path`: the forbidden-content
	// guard reserves every *_path spelling for instance-derived JSON pointers
	// into a value, and a folder path is not one — it is the namespace the
	// domain model calls it. Keeping the guard intact is worth the rename.
	EventFolderCreated: hierarchyEvent(Schema{"namespace": {Kind: KindFreeText, Required: true}}),
	EventFolderRenamed: hierarchyEvent(renameSchema("namespace")),
	EventFolderDeleted: hierarchyEvent(Schema{"namespace": {Kind: KindFreeText, Required: true}}),

	// The key catalogue (#49). Tenant-trail, security-class, success-only, for
	// the same reason as the hierarchy rows: each records a COMMITTED mutation,
	// and a refusal is either the uniform nonexistent response (the denial
	// writer covers authorization) or a constraint refusal that rolled back.
	//
	// `classification` is a schema-typed enum, not free text: `secret|config`
	// is trusted vocabulary. `name` is the key's name, which is schema and
	// therefore recordable — values never are.
	EventKeyCreated: hierarchyEvent(Schema{
		"name":           {Kind: KindFreeText, Required: true},
		"classification": {Kind: KindString, Required: true},
		"namespace":      {Kind: KindFreeText, Required: true},
	}),
	EventKeyRenamed: hierarchyEvent(renameSchema("name")),
	EventKeyDeleted: hierarchyEvent(Schema{"name": {Kind: KindFreeText, Required: true}}),
	// `rules_changed` and `presence_changed` are separate booleans rather than
	// one "changed" flag, because the two halves have different authorization
	// stories: value-dependent rules on a `secret` key are reveal-gated,
	// presence rules never are. An investigator must be able to tell which of
	// the two a given commit moved.
	EventKeyDeclarationChanged: hierarchyEvent(Schema{
		"name":             {Kind: KindFreeText, Required: true},
		"schema_revision":  {Kind: KindInt, Required: true},
		"rules_changed":    {Kind: KindBool, Required: true},
		"presence_changed": {Kind: KindBool, Required: true},
		// The `personal_required_in` setting (#1235). Optional: events
		// recorded before it existed carry only `presence_changed`.
		"personal_required_changed": {Kind: KindBool},
	}),
	EventKeyMetadataChanged: hierarchyEvent(Schema{
		"name":      {Kind: KindFreeText, Required: true},
		"namespace": {Kind: KindFreeText, Required: true},
	}),
	EventKeyReclassified: hierarchyEvent(Schema{
		"name":                    {Kind: KindFreeText, Required: true},
		"previous_classification": {Kind: KindString, Required: true},
		"classification":          {Kind: KindString, Required: true},
	}),
	// Three licensed outcomes, one per attempt disposition. No declaration
	// body and no instance data: these rows are written outside the operation's
	// own authorization scope, so they carry only schema vocabulary — the key's
	// id and name, and which gate was attempted.
	EventKeyRevealGateAttempt: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes: map[Outcome]bool{
			OutcomeSuccess: true, OutcomeDenied: true, OutcomeFailure: true,
		},
		Trails: map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"key_id": {Kind: KindString, Required: true},
			"name":   {Kind: KindFreeText, Required: true},
			// value-dependent-rule-change | declassification
			"gate": {Kind: KindString, Required: true},
		},
	},
	// Definitions Git flow (#70). plan_created/applied are committed successes;
	// provenance labels ride the applied event as free text. The three refusals
	// are denied-outcome rows written on the rollback path, so they carry only
	// the plan id (or, for the pre-plan additive refusal, the offending key name).
	EventDefinitionsPlanCreated: hierarchyEvent(Schema{
		"plan_id":           {Kind: KindString, Required: true},
		"additive":          {Kind: KindBool, Required: true},
		"deletions_present": {Kind: KindBool, Required: true},
	}),
	EventDefinitionsApplied: hierarchyEvent(Schema{
		"plan_id":  {Kind: KindString, Required: true},
		"revision": {Kind: KindInt, Required: true},
		"commit":   {Kind: KindFreeText, Required: false},
		"ref":      {Kind: KindFreeText, Required: false},
		"actor":    {Kind: KindFreeText, Required: false},
	}),
	EventDefinitionsApplyRejectedStale: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeDenied: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"plan_id": {Kind: KindString, Required: true},
			// digest | schema-revision | env-revision | topology | protected-set
			"moved": {Kind: KindString, Required: true},
		},
	},
	EventDefinitionsDeletionRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeDenied: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        Schema{"plan_id": {Kind: KindString, Required: true}},
	},
	EventDefinitionsAdditiveModificationRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeDenied: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        Schema{"name": {Kind: KindFreeText, Required: true}},
	},
	EventSettingsDefinitionsSourceChanged: hierarchyEvent(Schema{
		"previous_source": {Kind: KindString, Required: true},
		"source":          {Kind: KindString, Required: true},
	}),
	EventProjectCapacityChanged: hierarchyEvent(Schema{
		"previous_mode":            {Kind: KindString, Required: true},
		"previous_override":        {Kind: KindInt, Required: true},
		"mode":                     {Kind: KindString, Required: true},
		"override":                 {Kind: KindInt, Required: true},
		"previous_effective_limit": {Kind: KindInt, Required: true},
		"effective_limit":          {Kind: KindInt, Required: true},
		"instance_default":         {Kind: KindInt, Required: true},
		"instance_maximum":         {Kind: KindInt, Required: true},
	}),
	EventSettingsMachineRevealChanged: hierarchyEvent(Schema{
		"previous_enabled": {Kind: KindBool, Required: true},
		"enabled":          {Kind: KindBool, Required: true},
	}),
	// The flat value model (#50). Tenant trail, security class, success-only:
	// each records a COMMITTED act, and a refusal is either the uniform
	// nonexistent response or a rollback.
	EventValueSet: hierarchyEvent(Schema{
		"key_id":         {Kind: KindString, Required: true},
		"name":           {Kind: KindFreeText, Required: true},
		"classification": {Kind: KindString, Required: true},
	}),
	EventValueCleared: hierarchyEvent(Schema{
		"key_id":         {Kind: KindString, Required: true},
		"name":           {Kind: KindFreeText, Required: true},
		"classification": {Kind: KindString, Required: true},
	}),
	EventPersonalValueSet: hierarchyEvent(Schema{
		"key_id":             {Kind: KindString, Required: true},
		"name":               {Kind: KindFreeText, Required: true},
		"owner_principal_id": {Kind: KindString, Required: true},
	}),
	EventPersonalValueRevealed: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"key_id":             {Kind: KindString, Required: true},
			"name":               {Kind: KindFreeText, Required: true},
			"owner_principal_id": {Kind: KindString, Required: true},
		},
	},
	// Who holds a personal value for a key is metadata an administrator reads
	// under manage-members, so the read is on the tenant trail like grant lists.
	EventPersonalValueHoldersRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"key_id": {Kind: KindString, Required: true},
			"name":   {Kind: KindFreeText, Required: true},
			"count":  {Kind: KindInt, Required: true},
		},
	},
	EventPersonalValueCountsRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"keys": {Kind: KindInt, Required: true},
		},
	},
	EventPersonalOffboardingReportRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"subject_principal_id": {Kind: KindString, Required: true},
			"received":             {Kind: KindInt, Required: true},
			"service_accounts":     {Kind: KindInt, Required: true},
		},
	},
	// One per key per delivery, under the fetch envelope's correlation.
	EventPersonalValueDelivered: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"key": {Kind: KindFreeText, Required: true},
			// Optional because rows written before it existed carry only the name.
			"key_id":             {Kind: KindString},
			"owner_principal_id": {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			"scope":              {Kind: KindString, Required: true},
		},
	},
	// cause is `owner` when the owner removed it, else the notice cause. A
	// tenant record names one key; the instance record of a qualification
	// purge or a privacy erasure (cause `erasure`) counts every value the
	// owner lost across projects instead.
	EventPersonalValueDeleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"key_id":             {Kind: KindString},
			"name":               {Kind: KindFreeText},
			"count":              {Kind: KindInt},
			"owner_principal_id": {Kind: KindString, Required: true},
			"cause":              {Kind: KindString, Required: true},
		},
	},
	// cell | diff | copy | clone | export | delivery | offline-serve — where
	// the plaintext went. Never what it was. Offline-only provenance fields
	// preserve the serving credential even when it has since been revoked.
	EventValueRevealed: hierarchyEvent(Schema{
		"parameters":           {Kind: KindFreeTextMap, MaxLen: 32, MaxBytes: 256},
		"key_id":               {Kind: KindString, Required: true},
		"name":                 {Kind: KindFreeText, Required: true},
		"surface":              {Kind: KindString, Required: true},
		"revision":             {Kind: KindInt},
		"classification":       {Kind: KindString},
		"served_credential_id": {Kind: KindString},
		"generation":           {Kind: KindString},
		"served_from":          {Kind: KindString},
		"receipt_verified":     {Kind: KindBool},
		"snapshot_commitment":  {Kind: KindString},
	}),
	EventValuesExported: hierarchyEvent(Schema{
		"parameters": {Kind: KindFreeTextMap, MaxLen: 32, MaxBytes: 256, Required: true},
		"revision":   {Kind: KindInt, Required: true},
	}),
	// Drafts and publishing (#51).
	EventValueStaged: hierarchyEvent(Schema{
		"key_id":         {Kind: KindString, Required: true},
		"name":           {Kind: KindFreeText, Required: true},
		"classification": {Kind: KindString, Required: true},
		"operation":      {Kind: KindString, Required: true},
		"version_id":     {Kind: KindString, Required: true},
	}),
	EventValueDiscarded: hierarchyEvent(Schema{
		"key_id":         {Kind: KindString, Required: true},
		"name":           {Kind: KindFreeText, Required: true},
		"classification": {Kind: KindString, Required: true},
		"operation":      {Kind: KindString, Required: true, Enum: []string{"set", "unset"}},
		"version_id":     {Kind: KindString, Required: true},
	}),
	// Machine read traffic, so the access retention class (#1825).
	EventMCPRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"tool": {Kind: KindString, Required: true, Enum: []string{
				"hikyo_list_definitions", "hikyo_list_environments", "hikyo_inspect_configuration",
				"hikyo_list_pending_changes", "hikyo_list_revisions",
			}},
			"key_count": {Kind: KindInt, Required: true},
		},
	},
	EventValueChangeValidated: hierarchyEvent(Schema{
		"key_id":         {Kind: KindString, Required: true},
		"name":           {Kind: KindFreeText, Required: true},
		"classification": {Kind: KindString, Required: true},
		"operation":      {Kind: KindString, Required: true, Enum: []string{"set", "unset"}},
		"valid":          {Kind: KindBool, Required: true},
		"problems":       {Kind: KindInt, Required: true},
		"findings":       {Kind: KindInt, Required: true},
	}),
	EventRevisionPublished: hierarchyEvent(Schema{
		"revision":        {Kind: KindInt, Required: true},
		"schema_revision": {Kind: KindInt, Required: true},
		"changed_keys":    {Kind: KindInt, Required: true},
		"pending_count":   {Kind: KindInt, Required: true},
		"trigger":         {Kind: KindString, Required: true},
	}),
	EventRevisionRestoreStaged: hierarchyEvent(Schema{
		"revision":  {Kind: KindInt, Required: true},
		"key_count": {Kind: KindInt, Required: true},
		"key":       {Kind: KindString},
		"key_id":    {Kind: KindString},
	}),
	EventPinCreated:    hierarchyEvent(pinMutationSchema),
	EventPinReassigned: hierarchyEvent(pinMutationSchema),
	EventPinRenewed:    hierarchyEvent(pinMutationSchema),
	EventPinReleased: hierarchyEvent(Schema{
		"workload_principal_id": {Kind: KindString, Required: true},
		"revision":              {Kind: KindInt, Required: true},
	}),
	EventPinExpiryRefused: hierarchyFailureEvent(Schema{
		"workload_principal_id": {Kind: KindString, Required: true},
		"requested_expires_at":  {Kind: KindString, Required: true},
		"max_days":              {Kind: KindInt, Required: true},
		"cause":                 {Kind: KindString, Required: true},
	}),
	EventTokenKeyRotated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// Spelled `key_version`, not `token_key_version`: invariant 4's
			// schema half forbids a `token_`-prefixed payload field, and the
			// guard is a name-shape rule worth keeping literal rather than
			// carving an exception into.
			"key_version": {Kind: KindInt, Required: true},
		},
	},
	// crypto.scanning_key_rotated (#74) — the exact parallel of the token-key
	// rotation row, emitted by OpRotateScanningKey.
	EventScanningKeyRotated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"key_version": {Kind: KindInt, Required: true},
		},
	},
	// scanning.finding_* (#74, secret-scanning ADR section 5). All four are
	// tenant-trail, security-retention, success-only — the warn cannot fail
	// separately from the write it rides, and a block/refusal IS the event. The
	// scope class is caller-supplied (env for the value events, project for the
	// declaration events) and so is not part of the spec. Every payload carries
	// the rule ID and the finding's own coordinates and NOTHING derived from the
	// matched material: no matched text, offsets, length, excerpts, or
	// fingerprint — the closed schema makes them unrepresentable.
	//
	// A Surface-1 write or declassification returned a finding, one event per
	// finding. `surface` says which config-value ingress produced it.
	EventScanningFindingWarned: hierarchyEvent(Schema{
		"rule_id": {Kind: KindString, Required: true},
		"surface": {Kind: KindString, Required: true,
			Enum: []string{"value_write", "declassification", "import_value"}},
	}),
	// An explicit keep-as-config acknowledgement was recorded. `dismissal_id` is
	// an opaque reference to the dismissal row; the fingerprint itself never
	// appears (ADR section 5 — it is a stable equality token that would let
	// audit-read holders correlate by value equality).
	EventScanningFindingDismissed: hierarchyEvent(Schema{
		"rule_id":      {Kind: KindString, Required: true},
		"dismissal_id": {Kind: KindString, Required: true},
	}),
	// A declaration ingress was refused for a finding, one event per finding.
	// `ingress` says which declaration door.
	EventScanningFindingBlocked: hierarchyEvent(Schema{
		"rule_id": {Kind: KindString, Required: true},
		"ingress": {Kind: KindString, Required: true,
			Enum: []string{"edit", "plan", "apply"}},
	}),
	// An acknowledged resubmission committed, one event per acknowledged
	// finding. `acknowledgement_ref` is the opaque server reference to the
	// content-bound acknowledgement token (spelled to avoid the invariant-4
	// `token` name-shape ban, exactly as the token-key event dodges `token_`).
	EventScanningFindingOverridden: hierarchyEvent(Schema{
		"rule_id": {Kind: KindString, Required: true},
		"ingress": {Kind: KindString, Required: true,
			Enum: []string{"edit", "plan", "apply"}},
		"acknowledgement_ref": {Kind: KindString, Required: true},
	}),
	EventDEKRotated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// scope is "project" or "instance"; org_id/project_id name the
			// project scope and are empty for the instance DEK. All three are
			// schema metadata (never secret), consistent with the ADR's
			// exposed-names list.
			"scope":       {Kind: KindString, Required: true},
			"org_id":      {Kind: KindString, Required: false},
			"project_id":  {Kind: KindString, Required: false},
			"key_version": {Kind: KindInt, Required: true},
		},
	},
	EventMasterKeyRotated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"key_version": {Kind: KindInt, Required: true},
		},
	},
	EventUnusedProjectKeysDeleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"projects":     {Kind: KindInt, Required: true},
			"keys_in_use":  {Kind: KindInt, Required: true},
			"keys_deleted": {Kind: KindInt, Required: true},
		},
	},
	EventReencryptCompleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"scope":      {Kind: KindString, Required: true},
			"rows_moved": {Kind: KindInt, Required: true},
		},
	},
	EventConfigRolloutAuthorityCompat: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{"owner_instance_id": {Kind: KindString, Required: true}, "enrollment_id": {Kind: KindString, Required: true}},
	},
	EventRootEscrowVerified: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{"root_key_epoch": {Kind: KindInt, Required: true}, "separate_custody_asserted": {Kind: KindBool, Required: true}},
	},
	EventRootKeyRotationPrepared: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema:        Schema{"root_key_epoch": {Kind: KindInt, Required: true}},
	},
	EventRootKeyRotationVerified: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema:        Schema{"root_key_epoch": {Kind: KindInt, Required: true}},
	},
	EventRootKeyRotationFinalized: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema:        Schema{"root_key_epoch": {Kind: KindInt, Required: true}},
	},
	// `operation` is copy | bulk-apply | clone: the same formula authorizes
	// all three, and the trail still has to say which act it was.
	EventValueCopied: hierarchyEvent(Schema{
		"key_id":                {Kind: KindString, Required: true},
		"name":                  {Kind: KindFreeText, Required: true},
		"classification":        {Kind: KindString, Required: true},
		"source_environment_id": {Kind: KindString, Required: true},
		"operation":             {Kind: KindString, Required: true},
	}),
	// One `values import` run (#68). Counts and shape, never key material: the
	// per-key record is the value.set beside it. `manifest_bound` is the fact
	// that matters at incident time — an import that verified occurrence tokens
	// against reviewed state is a different act from one that did not.
	EventValueImported: hierarchyEvent(Schema{
		"imported_count": {Kind: KindInt, Required: true},
		"skipped_count":  {Kind: KindInt, Required: true},
		"manifest_bound": {Kind: KindBool, Required: true},
	}),

	EventKeyGroupCreated: hierarchyEvent(Schema{"name": {Kind: KindFreeText, Required: true}}),
	EventKeyGroupRenamed: hierarchyEvent(renameSchema("name")),
	EventKeyGroupDeleted: hierarchyEvent(Schema{
		"name": {Kind: KindFreeText, Required: true},
		// Deleting a group dissolves a coupling; how many keys it uncoupled is
		// the fact that matters, and the ids are the object of the event.
		"members_released": {Kind: KindInt, Required: true},
	}),
	// The group ids are server-minted vocabulary; "" spells "no group", which
	// is why both sides are optional rather than required.
	EventKeyGroupMembershipChanged: hierarchyEvent(Schema{
		"name":              {Kind: KindFreeText, Required: true},
		"previous_group_id": {Kind: KindString},
		"group_id":          {Kind: KindString},
	}),
	// The grant lifecycle (#55). Both trails: a grant at org/project/env
	// scope is tenant-trail work, an instance-scope grant has no tenant to
	// own it. Security retention — grant history is the ADR's named
	// counter-example to the unbounded machine-fetch stream.
	//
	// `self_grant` is a first-class field rather than something a reader
	// derives by comparing two ids: the ADR requires self-grants to be
	// DISTINGUISHABLE, and a derived property is one join away from being
	// missed. `unheld` records the org/instance escalation path being used —
	// a grantor handing out a capability they do not themselves hold, which
	// the ADR permits at org/instance scope and which an investigator must
	// be able to filter for.
	EventGrantCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema:        grantSchema,
	},
	EventGrantModified: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema:        grantSchema,
	},
	EventGrantRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: merged(grantSchema, Schema{
			// A revoke that released an origin without deleting the row is a
			// modification, and is recorded as one; this field says whether
			// the row survived so the two are never confused.
			"origins_remaining": {Kind: KindInt, Required: true},
			// Instance trail and SCIM releases only: elsewhere the answer would
			// tell an org that the person belongs to another one.
			"sessions_revoked": {Kind: KindBool},
		}),
	},
	EventRuleCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: merged(ruleSchema, Schema{
			"unheld": {Kind: KindBool, Required: true},
		}),
	},
	EventRuleRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: merged(ruleSchema, Schema{
			"cause": {Kind: KindString, Required: true, Enum: []string{"revoked", "emptied-by-deletion", "scope-deleted"}},
		}),
	},
	EventRuleMoveWideningConfirmed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"key_id":      {Kind: KindString, Required: true},
			"from_folder": {Kind: KindFreeText, Required: true},
			"to_folder":   {Kind: KindFreeText, Required: true},
			"principals":  {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
		},
	},
	EventRuleEnvWideningConfirmed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"env_id": {Kind: KindString, Required: true},
			// from_name is empty for a created environment, to_name for a
			// deleted one.
			"from_name":  {Kind: KindFreeText, Required: true},
			"to_name":    {Kind: KindFreeText, Required: true},
			"principals": {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
		},
	},
	EventRuleSplit: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"rule_id":          {Kind: KindString, Required: true},
			"target_principal": {Kind: KindString, Required: true},
			"capability":       {Kind: KindString, Required: true},
			"rule_ids":         {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
		},
	},
	EventRuleDisabled: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"rule_id":          {Kind: KindString, Required: true},
			"target_principal": {Kind: KindString, Required: true},
			"capability":       {Kind: KindString, Required: true},
			"reason":           {Kind: KindFreeText, Required: true},
			// The environment selection the upgrade removed, so a manager can
			// rebuild the rule: its mode, its items as "<project>/<env id>"
			// and the names of those that still existed. Both lists keep their
			// first 1000 entries in byte order; env_items counts every item
			// removed, so a count above 1000 marks them truncated.
			"env_mode":  {Kind: KindString, Required: true, Enum: []string{"all", "only"}},
			"env_items": {Kind: KindInt, Required: true, NonNegative: true},
			"env_ids":   {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
			"env_names": {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
		},
	},
	EventMemberInvited: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"principal_id":   {Kind: KindString, Required: true},
			"account_id":     {Kind: KindString, Required: true},
			"username":       {Kind: KindFreeText, Required: true},
			"scope":          {Kind: KindString, Required: true},
			"template":       {Kind: KindString},
			"grants_created": {Kind: KindInt, Required: true},
			"authority_id":   {Kind: KindString, Required: true},
			"delivery":       {Kind: KindString, Required: true, Enum: []string{"file", "terminal", "stdout", "response"}},
		},
	},
	EventMemberEmailInvited: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"invitation_id": {Kind: KindString, Required: true},
			"email":         {Kind: KindFreeText, Required: true},
			"template":      {Kind: KindString, Required: true},
			"expires_at":    {Kind: KindString, Required: true},
		},
	},
	EventMemberEmailInvitationRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"invitation_id": {Kind: KindString, Required: true},
			"email":         {Kind: KindFreeText, Required: true},
		},
	},
	EventMemberEmailInvitationAccepted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"invitation_id":  {Kind: KindString, Required: true},
			"principal_id":   {Kind: KindString, Required: true},
			"account_id":     {Kind: KindString, Required: true},
			"template":       {Kind: KindString, Required: true},
			"grants_created": {Kind: KindInt, Required: true},
		},
	},
	EventMemberEmailInvitationDispatch: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeIntent: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"invitation_id": {Kind: KindString, Required: true},
			"org_id":        {Kind: KindString, Required: true},
			"matched":       {Kind: KindBool, Required: true},
		},
	},
	EventMemberEmailInvitationMailResult: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"intent_id":     {Kind: KindString, Required: true},
			"invitation_id": {Kind: KindString, Required: true},
			// mail_sent is false for an unmatched address, which is never dialled.
			"mail_sent": {Kind: KindBool, Required: true},
		},
	},
	EventMemberEmailInvitationRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"cause": {Kind: KindString, Required: true, Enum: []string{
				"malformed", "unknown", "other-account", "unmatched", "expired",
				"epoch-superseded", "session", "org-gone", "inviter-unauthorized", "consumed",
				"incident-hold",
			}},
			"step":          {Kind: KindString, Required: true, Enum: []string{"preview", "accept"}},
			"invitation_id": {Kind: KindString},
			"org_id":        {Kind: KindString},
		},
	},
	EventRegistrationPolicyCreated: registrationPolicySpec(),
	EventRegistrationPolicyUpdated: registrationPolicySpec(),
	EventRegistrationPolicyDeleted: registrationPolicySpec(),
	EventRegistrationSignupExpired: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"signup_id": {Kind: KindString, Required: true},
			"policy_id": {Kind: KindString, Required: true},
			"cause":     {Kind: KindString, Required: true, Enum: []string{"expired", "policy-deleted"}},
		},
	},
	EventRegistrationMailStatusRead: {SchemaVersion: 1, Retention: RetentionAccess, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"configured": {Kind: KindBool, Required: true}}},
	EventRegistrationMailIntent:     {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeIntent: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"kind": {Kind: KindString, Required: true, Enum: []string{"verification", "existing-address", "test"}}, "recipient": {Kind: KindFreeText, Required: true}, "policy_id": {Kind: KindString}}},
	EventRegistrationMailOutcome:    {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"intent_id": {Kind: KindString, Required: true}}},

	EventRegistrationSignupAdmitted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"policy_id": {Kind: KindString, Required: true},
			"scope":     {Kind: KindString, Required: true},
			"landing":   {Kind: KindString, Required: true, Enum: []string{"org-template", "none", "fresh-org"}},
			// Federated: the kind, the pinned issuer, the provider row, the
			// asserted address and which assertion admitted it (#598 d9).
			"kind":        {Kind: KindString, Enum: []string{"oidc", "oauth2"}},
			"issuer":      {Kind: KindString},
			"provider_id": {Kind: KindString},
			"address":     {Kind: KindFreeText},
			"verified_by": {Kind: KindString, Enum: []string{"email_verified", "xms_edov", "github-primary"}},
		},
	},
	EventRegistrationSignupRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// The closed cause enum of the audit-model banner (2026-09-03).
			"cause": {Kind: KindString, Required: true, Enum: []string{
				"closed", "predicate", "precondition", "budget", "authority-lost", "identity-exists",
				"cap", "email-exists", "no-verified-email", "malformed", "unknown", "expired",
				"epoch-superseded", "incident-hold",
			}},
			"scope":       {Kind: KindString, Required: true},
			"policy_id":   {Kind: KindString},
			"kind":        {Kind: KindString, Enum: []string{"oidc", "oauth2"}},
			"provider_id": {Kind: KindString},
			// Set on a no-verified-email refusal only (#598 d9).
			"verified_by": {Kind: KindString, Enum: []string{"none"}},
		},
	},
	EventRegistrationSignupCompleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"policy_id":   {Kind: KindString, Required: true},
			"account_id":  {Kind: KindString, Required: true},
			"landing":     {Kind: KindString, Required: true, Enum: []string{"org-template", "none", "fresh-org"}},
			"org_id":      {Kind: KindString},
			"kind":        {Kind: KindString, Enum: []string{"oidc", "oauth2"}},
			"provider_id": {Kind: KindString},
			"address":     {Kind: KindFreeText},
			"verified_by": {Kind: KindString, Enum: []string{"email_verified", "xms_edov", "github-primary"}},
			// Where the new account's display name came from: the token's
			// `name` claim, or the opaque handle when that was absent or not
			// valid profile text.
			"display_name_from": {Kind: KindString, Enum: []string{"name-claim", "handle"}},
		},
	},
	EventGrantTemplateApplied: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"template":         {Kind: KindString, Required: true},
			"target_principal": {Kind: KindString, Required: true},
			"scope":            {Kind: KindString, Required: true},
			"capability_count": {Kind: KindInt, Required: true},
			"grants_created":   {Kind: KindInt, Required: true},
			// deduped is the total that did not create a row; joined and
			// unchanged split it, because "an existing row gained this
			// administrator as an origin" and "nothing happened at all" are
			// different facts and only the first is a state transition.
			"grants_deduped":   {Kind: KindInt, Required: true},
			"grants_joined":    {Kind: KindInt, Required: true},
			"grants_unchanged": {Kind: KindInt, Required: true},
			"self_grant":       {Kind: KindBool, Required: true},
			"capabilities":     {Kind: KindString, Required: true},
		},
	},

	// `project-settings` changes (#55). Instance trail is NOT licensed:
	// every environment has a tenant chain, so these are tenant-trail facts.
	EventReauthWindowChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"previous_window_seconds": {Kind: KindInt, Required: true},
			"window_seconds":          {Kind: KindInt, Required: true},
			// The STORED configuration either side, and whether the
			// environment inherited the instance default. An inheritance flip
			// changes no effective duration today and every one of them once
			// the instance default moves, so the trail records both.
			"previous_configured_seconds": {Kind: KindInt, Required: true},
			"configured_seconds":          {Kind: KindInt, Required: true},
			"previous_inherited":          {Kind: KindBool, Required: true},
			"inherited":                   {Kind: KindBool, Required: true},
			// Widening is the security-relevant direction, so it is its own
			// field rather than a subtraction the reader has to perform.
			"widened":   {Kind: KindBool, Required: true},
			"protected": {Kind: KindBool, Required: true},
		},
	},
	EventProtectedFlagChange: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"protected": {Kind: KindBool, Required: true},
			// Marking an environment protected CAPS its window at the
			// protected default; the capped value is part of the same fact.
			"window_seconds": {Kind: KindInt, Required: true},
		},
	},
	EventOrgRetentionChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"previous_policy": {Kind: KindString, Required: true},
			"policy":          {Kind: KindString, Required: true},
		},
	},
	EventProjectRetentionChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"previous_policy":    {Kind: KindString, Required: true},
			"policy":             {Kind: KindString, Required: true},
			"previous_inherited": {Kind: KindBool, Required: true},
			"inherited":          {Kind: KindBool, Required: true},
		},
	},
	EventRetentionHealthRead: {
		// SchemaVersion stays 1: the service emitter (newAuditEvent) stamps every
		// event v1 by design in this pre-1.0 system, and there is no released v1
		// contract to preserve nor any read-path revalidation of old rows. The
		// #185 storage fields are an additive extension of the one live shape.
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"recorded":            {Kind: KindBool, Required: true},
			"stale":               {Kind: KindBool, Required: true},
			"stale_after_seconds": {Kind: KindInt, Required: true},
			// Per-project storage high-water reported alongside prune health (#185).
			"peak_project_bytes": {Kind: KindInt, Required: true},
			"storage_warn":       {Kind: KindBool, Required: true},
		},
	},
	EventUpdateStatusRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"channel":         {Kind: KindString, Required: true, Enum: []string{"stable", "nightly", "off"}},
			"current_version": {Kind: KindString, Required: true},
		},
	},
	EventUpdateRequested: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeIntent: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"version": {Kind: KindString, Required: true},
			"backend": {Kind: KindString, Required: true, Enum: []string{"flux", "compose", "systemd", "disabled"}},
		},
	},
	EventUpdateOutcome: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"version":      {Kind: KindString, Required: true},
			"backend":      {Kind: KindString, Required: true, Enum: []string{"flux", "compose", "systemd", "disabled"}},
			"state":        {Kind: KindString, Required: true, Enum: []string{"succeeded", "failed", "rolled-back", "rollback-failed"}},
			"failure_code": {Kind: KindString},
		},
	},
	EventRetentionPayloadGC: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"org":          {Kind: KindString, Required: true},
			"project":      {Kind: KindString, Required: true},
			"environment":  {Kind: KindString, Required: true},
			"revision":     {Kind: KindInt, Required: true},
			"snapshot_id":  {Kind: KindString, Required: true},
			"policy":       {Kind: KindString, Required: true},
			"collected_at": {Kind: KindString, Required: true},
		},
	},
	EventAuditRetentionChanged: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"previous_access_days":   {Kind: KindInt, Required: true},
			"previous_security_days": {Kind: KindInt, Required: true},
			"access_days":            {Kind: KindInt, Required: true},
			"security_days":          {Kind: KindInt, Required: true},
		},
	},
	EventAuditRetentionPruned: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"trail":         {Kind: KindString, Required: true, Enum: []string{"tenant", "instance"}},
			"category":      {Kind: KindString, Required: true},
			"deleted":       {Kind: KindInt, Required: true, NonNegative: true},
			"from_time":     {Kind: KindString, Required: true},
			"through_time":  {Kind: KindString, Required: true},
			"access_days":   {Kind: KindInt, Required: true},
			"security_days": {Kind: KindInt, Required: true},
		},
	},
	EventRetentionPruneRun: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes: map[Outcome]bool{
			OutcomeSuccess: true,
			OutcomeFailure: true,
		},
		Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"started_at":  {Kind: KindString, Required: true},
			"finished_at": {Kind: KindString, Required: true},
			"candidates":  {Kind: KindInt, Required: true},
			"collected": {
				Kind: KindObject, Required: true,
				ObjectSchema: Schema{
					"revision_payloads": {Kind: KindInt, Required: true},
				},
			},
			"error_class": {Kind: KindString},
		},
	},

	EventInstanceStepUpChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"mode":      {Kind: KindString, Required: true, Enum: []string{"required", "compat"}},
			"authority": {Kind: KindString, Required: true}, // local-host
		},
	},
	// Break-glass grants (#55, permission-model ADR - Break-glass). Instance trail
	// only: local host authority has no session, no tenant actor and, by the
	// ADR's own words, no grant to be evaluated against.
	EventBreakGlassGrant: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"target_principal": {Kind: KindString, Required: true},
			"capability":       {Kind: KindString, Required: true},
			"scope":            {Kind: KindString, Required: true},
			"authority":        {Kind: KindString, Required: true}, // local-host
			"grant_created":    {Kind: KindBool, Required: true},
		},
	},

	// Secret-change approvals (#151). Tenant trail, SECURITY retention. The
	// object of every one is the environment or the request; the payload names
	// the change set's identity and the review outcome, never a value.
	EventApprovalPolicyChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"action":         {Kind: KindString, Required: true, Enum: []string{"created", "updated", "disabled", "deleted"}},
			"environment":    {Kind: KindString, Required: true}, // "" = all environments in the project
			"min_approvals":  {Kind: KindInt, Required: true, NonNegative: true},
			"self_approval":  {Kind: KindBool, Required: true},
			"enabled":        {Kind: KindBool, Required: true},
			"approver_count": {Kind: KindInt, Required: true, NonNegative: true},
			"bypasser_count": {Kind: KindInt, Required: true, NonNegative: true},
		},
	},
	// The admin inspect of the project's policies. project-settings is not a
	// read capability, so the inspect emits a listing event (OpCredentialList's
	// pattern) rather than being audited-none.
	EventApprovalPolicyRead: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"policy_count": {Kind: KindInt, Required: true, NonNegative: true},
		},
	},
	EventApprovalRequested: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"policy_id":      {Kind: KindString, Required: true},
			"policy_version": {Kind: KindInt, Required: true, NonNegative: true},
			"change_count":   {Kind: KindInt, Required: true, NonNegative: true},
			"base_revision":  {Kind: KindInt, Required: true, NonNegative: true},
			"preview_digest": {Kind: KindString, Required: true, Digest: true},
		},
	},
	EventApprovalVoted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"decision":      {Kind: KindString, Required: true, Enum: []string{"approve", "reject"}},
			"self_approval": {Kind: KindBool, Required: true},
		},
	},
	EventApprovalMerged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"revision":       {Kind: KindInt, Required: true, NonNegative: true},
			"approvals":      {Kind: KindInt, Required: true, NonNegative: true},
			"preview_digest": {Kind: KindString, Required: true, Digest: true},
		},
	},
	EventApprovalInvalidated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"cause": {Kind: KindString, Required: true, Enum: []string{"policy_changed", "draft_edited", "env_advanced", "approver_removed"}},
		},
	},
	EventApprovalExpired: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"policy_id":  {Kind: KindString, Required: true},
			"expired_at": {Kind: KindString, Required: true},
		},
	},
	// The high-signal emergency path. Its reason is caller free text, sanitized
	// and bounded like every other free-text field; it never carries a value.
	EventApprovalBypassed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"reason":         {Kind: KindFreeText, Required: true, MaxBytes: 512},
			"revision":       {Kind: KindInt, Required: true, NonNegative: true},
			"preview_digest": {Kind: KindString, Required: true, Digest: true},
		},
	},
	// Approval-mediated temporary access (#152). Tenant trail, SECURITY
	// retention. Objects are the policy or the request; payloads name
	// capabilities, durations and outcomes, never a value.
	EventAccessPolicyChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"action":               {Kind: KindString, Required: true, Enum: []string{"created", "updated", "deleted"}},
			"environment":          {Kind: KindString, Required: true}, // "" = all environments in the project
			"capabilities":         {Kind: KindStringList, Required: true},
			"max_duration_seconds": {Kind: KindInt, Required: true, NonNegative: true},
			"min_approvals":        {Kind: KindInt, Required: true, NonNegative: true},
			"self_approval":        {Kind: KindBool, Required: true},
			"enabled":              {Kind: KindBool, Required: true},
			"approver_count":       {Kind: KindInt, Required: true, NonNegative: true},
			"bypasser_count":       {Kind: KindInt, Required: true, NonNegative: true},
		},
	},
	EventAccessPolicyRead: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"policy_count": {Kind: KindInt, Required: true, NonNegative: true},
		},
	},
	EventAccessRequested: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"policy_id":        {Kind: KindString, Required: true},
			"policy_version":   {Kind: KindInt, Required: true, NonNegative: true},
			"capabilities":     {Kind: KindStringList, Required: true},
			"duration_seconds": {Kind: KindInt, Required: true, NonNegative: true},
			"reason":           {Kind: KindFreeText, Required: true, MaxBytes: 512},
		},
	},
	EventAccessVoted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"decision":      {Kind: KindString, Required: true, Enum: []string{"approve", "reject"}},
			"self_approval": {Kind: KindBool, Required: true},
		},
	},
	// The grant itself: which principal now holds which capabilities in the
	// request's environment, and the absolute instant they stop.
	EventAccessGranted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"target_principal": {Kind: KindString, Required: true},
			"capabilities":     {Kind: KindStringList, Required: true},
			"expires_at":       {Kind: KindString, Required: true},
			"approvals":        {Kind: KindInt, Required: true, NonNegative: true},
		},
	},
	EventAccessCancelled: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		// Set when someone else closed the request by ending the requester's
		// access in the org.
		Schema: Schema{"target_principal": {Kind: KindString}},
	},
	EventAccessInvalidated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"cause": {Kind: KindString, Required: true, Enum: []string{"policy_changed", "policy_disabled", "approver_removed"}},
		},
	},
	EventAccessRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"target_principal": {Kind: KindString, Required: true},
			"capabilities":     {Kind: KindStringList, Required: true},
			"released_rows":    {Kind: KindInt, Required: true, NonNegative: true},
			"self_revoked":     {Kind: KindBool, Required: true},
		},
	},
	// Emitted by the scheduler for an open request whose review window lapsed
	// (phase "review") and for granted access that reached its absolute expiry
	// (phase "grant").
	EventAccessExpired: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"phase":            {Kind: KindString, Required: true, Enum: []string{"review", "grant"}},
			"target_principal": {Kind: KindString, Required: true},
			"released_rows":    {Kind: KindInt, Required: true, NonNegative: true},
			"expired_at":       {Kind: KindString, Required: true},
		},
	},
	// The high-signal emergency path: time-bound like every temporary grant,
	// reauthenticated, and carrying the operator's reason.
	EventAccessBypassed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"policy_id":        {Kind: KindString, Required: true},
			"policy_version":   {Kind: KindInt, Required: true, NonNegative: true},
			"capabilities":     {Kind: KindStringList, Required: true},
			"duration_seconds": {Kind: KindInt, Required: true, NonNegative: true},
			"expires_at":       {Kind: KindString, Required: true},
			"reason":           {Kind: KindFreeText, Required: true, MaxBytes: 512},
		},
	},
	// Backup and restore (#76). Instance trail only: every one of these runs
	// under local host authority, which has no session and no tenant actor.
	EventBackupExported: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		// Success only: an export that failed produced no artifact to record,
		// and the failure surfaces as a refusal on the operator's terminal or
		// as the migration's own loud error. Declaring an outcome nothing can
		// emit is the same smell as declaring a type nothing emits.
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// Why the export ran: `manual` or `pre-migration`.
			"trigger": {Kind: KindString, Required: true},
			// The recipient MODE, never a recipient value.
			"recipient_mode":  {Kind: KindString, Required: true},
			"recipient_count": {Kind: KindInt, Required: true},
			"engine":          {Kind: KindString, Required: true},
			"schema_version":  {Kind: KindInt, Required: true},
			"artifact_bytes":  {Kind: KindInt, Required: true},
			// The path the artifact was published to. It is operator
			// infrastructure, not tenant data, and an export nobody can
			// locate afterwards is not a backup.
			"destination": {Kind: KindFreeText, Required: true},
		},
	},
	EventBackupExportSkipped: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"trigger": {Kind: KindString, Required: true},
			"reason":  {Kind: KindString, Required: true},
		},
	},
	EventRestoreCompleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"engine":         {Kind: KindString, Required: true},
			"schema_version": {Kind: KindInt, Required: true},
			// The epoch every pre-restore artifact is now behind, and the
			// count of principals the operator must reconcile before their
			// grants authorize anything again.
			"credential_epoch":   {Kind: KindInt, Required: true},
			"restore_epoch":      {Kind: KindInt, Required: true},
			"pending_principals": {Kind: KindInt, Required: true},
			"authority":          {Kind: KindString, Required: true}, // local-host
		},
	},
	EventRestorePrincipalReconciled: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"target_principal":   {Kind: KindString, Required: true},
			"restore_epoch":      {Kind: KindInt, Required: true},
			"pending_principals": {Kind: KindInt, Required: true},
			"authority":          {Kind: KindString, Required: true}, // local-host
		},
	},
	EventBackupExportFailed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// Why the export ran: `scheduled`.
			"trigger": {Kind: KindString, Required: true},
			// A bounded failure class (`destination`, `datastore`, `container`,
			// `deadline`, `canceled`, `internal`), never the error text: an
			// error string can quote a path, and a path can name a mount an
			// operator considers private.
			"error_class": {Kind: KindString, Required: true},
		},
	},
	EventRestoreDrillCompleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// The archive by base name and manifest digest; never its contents.
			"archive":         {Kind: KindString, Required: true},
			"archive_digest":  {Kind: KindString, Required: true},
			"engine":          {Kind: KindString, Required: true},
			"schema_version":  {Kind: KindInt, Required: true},
			"binary_version":  {Kind: KindString, Required: true},
			"elapsed_ms":      {Kind: KindInt, Required: true},
			"rto_target_ms":   {Kind: KindInt, Required: true},
			"rto_met":         {Kind: KindBool, Required: true},
			"values_readable": {Kind: KindBool, Required: true},
			// The single principal the drill reconciled, and whether a fresh
			// machine credential was minted and revoked in the scratch instance.
			"reconciled_principal": {Kind: KindString, Required: true},
			"credential_minted":    {Kind: KindBool, Required: true},
			// Which step failed, empty on success.
			"failed_step": {Kind: KindString, Required: true},
			"authority":   {Kind: KindString, Required: true}, // local-host
		},
	},

	EventGrantMembershipRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"scope":     {Kind: KindString, Required: true},
			"row_count": {Kind: KindInt, Required: true},
		},
	},

	// Machine identities (#61). `principal_class` rides every one of these:
	// the ADR requires machine principals to be visibly distinct from humans
	// in audit attribution, and the distinction has to be a field an exporter
	// can filter on, not an inference from the id's prefix.
	EventServiceAccountCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			"name":               {Kind: KindFreeText, Required: true},
		},
	},
	EventServiceAccountDeleted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			// The blast radius the deletion took with it, in one transaction.
			"credentials_revoked": {Kind: KindInt, Required: true},
		},
	},
	EventDeveloperCredentialMintRefused: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"cause": {Kind: KindString, Required: true}, "scope": {Kind: KindString, Required: true}}},
	EventDeveloperCredentialMinted: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"credential_id":              {Kind: KindString, Required: true},
			"target_principal":           {Kind: KindString, Required: true},
			"human_authority":            {Kind: KindString, Required: true},
			"lifetime_seconds":           {Kind: KindInt, Required: true},
			"consent_current_and_future": {Kind: KindBool, Required: true},
			"expires_at":                 {Kind: KindString, Required: true},
		},
	},
	EventDeveloperCredentialRevoked: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"credential_id":    {Kind: KindString, Required: true},
			"target_principal": {Kind: KindString, Required: true},
			"human_authority":  {Kind: KindString, Required: true},
			"cause":            {Kind: KindString, Required: true},
			"scope":            {Kind: KindString, Required: true},
		},
	},
	EventDeveloperCredentialsListed: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema:   Schema{"row_count": {Kind: KindInt, Required: true}},
	},
	EventDeveloperCredentialPolicyRead: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true}, Schema: Schema{},
	},
	EventDeveloperCredentialPolicyChanged: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"max_lifetime_seconds": {Kind: KindInt, Required: true},
			"clamped_count":        {Kind: KindInt, Required: true},
		},
	},
	EventCredentialMinted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			"credential_kind":    {Kind: KindString, Required: true},
			"lifetime":           {Kind: KindString, Required: true},
			"expires_at":         {Kind: KindString},
			// Whether the instance ceiling shortened what the caller asked
			// for. A clamp that is invisible in the trail is a surprise
			// waiting for the day the credential dies early.
			"clamped": {Kind: KindBool, Required: true},
			// The two authority classes the formula ranged over, kept
			// separate here for the same reason they are computed separately:
			// collapsing them loses which disclosure right was exercised.
			"reveal_environments":         {Kind: KindStringList, Required: true},
			"reveal_history_environments": {Kind: KindStringList, Required: true},
		},
	},
	EventServiceAccountNetworksChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			"old_networks":       {Kind: KindStringList, Required: true},
			"new_networks":       {Kind: KindStringList, Required: true},
			"widened":            {Kind: KindBool, Required: true},
		},
	},
	EventNetworkRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			"credential_kind":    {Kind: KindString, Required: true},
			// "" when the transport saw no address at all.
			"address": {Kind: KindString, Required: true},
		},
	},
	EventNetworkRefusalsSummarized: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			"window_start":       {Kind: KindInt, Required: true},
			"window_end":         {Kind: KindInt, Required: true},
			// Every refusal of this credential in the window, of which
			// separate_count also have events of their own.
			"count":          {Kind: KindInt, Required: true},
			"separate_count": {Kind: KindInt, Required: true},
			// Addresses of the refusals without an event, bounded.
			"addresses":          {Kind: KindStringList, Required: true},
			"addresses_complete": {Kind: KindBool, Required: true},
		},
	},
	EventCredentialRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			// `expire` distinguishes a credential the operator killed from
			// one the clock did, which is the difference between an incident
			// and a Tuesday. `replaced` is the third: a binding is immutable,
			// so a re-pin kills its predecessor, and that is neither an
			// incident nor the clock.
			"cause": {Kind: KindString, Required: true},
			// Which KIND died. Optional because #61's revoke path did not
			// record it and the trail must stay readable across the two; every
			// #62 emitter sets it. The forensic question after a leak is not
			// only which credential but what sort of thing it was — a bearer
			// value someone may still hold, or a binding that held nothing.
			"credential_kind": {Kind: KindString},
		},
	},
	EventMachineGrantWidened: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"target_principal": {Kind: KindString, Required: true},
			"principal_class":  {Kind: KindString, Required: true},
			"capability":       {Kind: KindString, Required: true},
			"scope":            {Kind: KindString, Required: true},
			// The DELTA, per class. These are the newly reachable sets — not
			// the post-state — because the delta is what the actor's own
			// disclosure rights had to cover.
			// Optional: events recorded before #1630 carry no config class.
			"newly_reachable_config":     {Kind: KindStringList},
			"newly_reachable_current":    {Kind: KindStringList, Required: true},
			"newly_reachable_historical": {Kind: KindStringList, Required: true},
		},
	},
	EventCredentialPolicyChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"max_finite_lifetime_seconds": {Kind: KindInt, Required: true},
			"allow_indefinite":            {Kind: KindBool, Required: true},
			"max_live_credentials":        {Kind: KindInt, Required: true},
			// The enumeration the actor was shown BEFORE the change
			// committed, carried into the trail so the surfaced list and the
			// recorded one cannot differ.
			"affected_credentials": {Kind: KindStringList, Required: true},
			"clamped_count":        {Kind: KindInt, Required: true},
		},
	},
	EventCredentialsListed: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"scope":     {Kind: KindString, Required: true},
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventCredentialPolicyRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema:        Schema{},
	},

	// OIDC federation (#62). `subject` and `audience` are FreeText because they
	// are externally chosen strings — a Kubernetes namespace, a repository path,
	// an audience URI — so they ride the free-text bound and the sanitizer like
	// every other operator-supplied label. The pinned claim NAMES are recorded;
	// their VALUES are not. A pinned value is usually schema-ish (a repository
	// id, a workflow ref) but it is whatever an operator chose to pin, and a
	// durable trail is not the place to discover that it was something else.
	EventBindingCreated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			"issuer_id":          {Kind: KindString, Required: true},
			"issuer":             {Kind: KindFreeText, Required: true},
			"issuer_type":        {Kind: KindString, Required: true},
			"subject":            {Kind: KindFreeText, Required: true},
			"audience":           {Kind: KindFreeText, Required: true},
			"pinned_claims":      {Kind: KindStringList, Required: true},
			"lifetime":           {Kind: KindString, Required: true},
			"expires_at":         {Kind: KindString},
			"clamped":            {Kind: KindBool, Required: true},
			// The predecessor this mint superseded, "" for a first issue. It is
			// required-and-possibly-empty rather than optional so a reader never
			// has to decide whether an absent member means "not a replacement"
			// or "the emitter forgot".
			"replaces": {Kind: KindString, Required: true},
			// The two authority classes the formula ranged over, kept separate
			// for the same reason the bearer mint keeps them separate.
			"reveal_environments":         {Kind: KindStringList, Required: true},
			"reveal_history_environments": {Kind: KindStringList, Required: true},
		},
	},
	EventBindingReactivated: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"service_account_id": {Kind: KindString, Required: true},
			"target_principal":   {Kind: KindString, Required: true},
			"principal_class":    {Kind: KindString, Required: true},
			"credential_id":      {Kind: KindString, Required: true},
			// Both numbers, because together they ARE the permanent predicate:
			// every later token must carry an `iat` strictly greater than
			// reactivated_at + skew_seconds. An investigator asking why a token
			// was refused needs the pair, and only this row has it.
			"reactivated_at": {Kind: KindString, Required: true},
			"skew_seconds":   {Kind: KindInt, Required: true},
		},
	},
	EventFederationIssuerChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"issuer_id":   {Kind: KindString, Required: true},
			"issuer":      {Kind: KindFreeText, Required: true},
			"issuer_type": {Kind: KindString, Required: true},
			// created | updated | deleted.
			"change":           {Kind: KindString, Required: true},
			"jwks_mode":        {Kind: KindString, Required: true},
			"ca_bundle_sha256": {Kind: KindString},
			// The refused-audience list is recorded because it IS the
			// default-audience defence: an operator who narrowed it narrowed the
			// rule, and that has to be visible without diffing configuration.
			"refused_audiences": {Kind: KindStringList, Required: true},
		},
	},
	EventFederationIssuerRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventFederationRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		// Failure only: a successful federated presentation is recorded by the
		// operation it went on to perform, and a second success row here would
		// be the login event this path does not have.
		Outcomes: map[Outcome]bool{OutcomeFailure: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// "" when the presentation was not even a token, so the member is
			// required-and-possibly-empty rather than optional.
			"issuer": {Kind: KindFreeText, Required: true},
			"cause":  {Kind: KindString, Required: true},
			// The scope the request named, recorded once a valid token reached
			// binding resolution. Caller-asserted, like a denial's.
			"claimed_org":     {Kind: KindFreeText},
			"claimed_project": {Kind: KindFreeText},
		},
	},
	EventJWKSRefreshFailed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"issuer":      {Kind: KindFreeText, Required: true},
			"age_seconds": {Kind: KindInt, Required: true},
			// The three discriminators. `served_stale` is the tolerated window
			// in use — the ADR's explicit refusal to fail closed on a blip;
			// `staleness_breached` is the bound reached, which DID fail closed;
			// `refresh_throttled` is the unknown-`kid` rate limit refusing an
			// outbound fetch, which is a different fact from the issuer being
			// unreachable and must not read as one.
			"served_stale":       {Kind: KindBool, Required: true},
			"staleness_breached": {Kind: KindBool, Required: true},
			"refresh_throttled":  {Kind: KindBool, Required: true},
		},
	},
	// remote.* (#71). Every row lands in the instance trail only: nothing here
	// addresses a tenant, and the directory listing crosses org boundaries by
	// design.
	EventRemoteAdded: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"remote_id": {Kind: KindString, Required: true},
			"name":      {Kind: KindFreeText, Required: true},
			"url":       {Kind: KindString, Required: true},
			// The pin the human confirmed interactively. Recording the URL
			// without it would record the wrong half of the trust decision.
			"spki_pin": {Kind: KindString, Required: true},
			// The remote's own opaque identity, as returned by the verifying
			// fetch `remote add` performs before committing the entry.
			"remote_identity": {Kind: KindString, Required: true},
		},
	},
	EventRemoteRemoved: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"remote_id": {Kind: KindString, Required: true},
			"name":      {Kind: KindFreeText, Required: true},
			"url":       {Kind: KindString, Required: true},
		},
	},
	EventRemoteRenamed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"remote_id": {Kind: KindString, Required: true},
			"old_name":  {Kind: KindFreeText, Required: true},
			"new_name":  {Kind: KindFreeText, Required: true},
		},
	},
	EventRemoteFetchFailed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"remote_id": {Kind: KindString, Required: true},
			"name":      {Kind: KindFreeText, Required: true},
			// The closed FETCH outcome enum, by name and never by detail: a
			// raw transport error here would be foreign bytes on the trail.
			// Named `fetch_outcome` and not `outcome` because the envelope
			// already carries an Outcome and a payload field may not shadow
			// it — these are different facts (the envelope says the operation
			// failed, this says HOW the connection failed).
			"fetch_outcome": {Kind: KindString, Required: true},
		},
	},
	EventRemoteDirectoryViewed: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"remote_count": {Kind: KindInt, Required: true},
			// How many of the listed entries were served from a snapshot
			// rather than a live fetch — the freshness question an
			// investigation actually asks of a directory read.
			"stale_count": {Kind: KindInt, Required: true},
		},
	},
	EventRemotePairingPrepared:      {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"invite_id": {Kind: KindString}, "exchange_id": {Kind: KindString}, "row_count": {Kind: KindInt}}},
	EventRemotePairingInviteCreated: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"invite_id": {Kind: KindString}, "exchange_id": {Kind: KindString}, "row_count": {Kind: KindInt}}},
	EventRemotePairingInvitesListed: {SchemaVersion: 1, Retention: RetentionAccess, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"invite_id": {Kind: KindString}, "exchange_id": {Kind: KindString}, "row_count": {Kind: KindInt}}},
	EventRemotePairingInviteRevoked: {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"invite_id": {Kind: KindString}, "exchange_id": {Kind: KindString}, "row_count": {Kind: KindInt}}},
	EventRemotePairingFinished:      {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"invite_id": {Kind: KindString}, "exchange_id": {Kind: KindString}, "row_count": {Kind: KindInt}}},
	EventRemotePairingFailed:        {SchemaVersion: 1, Retention: RetentionSecurity, Outcomes: map[Outcome]bool{OutcomeFailure: true}, Trails: map[Trail]bool{TrailInstance: true}, Schema: Schema{"invite_id": {Kind: KindString}, "exchange_id": {Kind: KindString}, "row_count": {Kind: KindInt}}},
	EventRemoteCredentialMinted: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"connection_id":    {Kind: KindString, Required: true},
			"target_principal": {Kind: KindString, Required: true},
			// Free text: the label names the INTENDED peer and is descriptive,
			// not enforced — the serving instance cannot verify who holds the
			// token and does not pretend to.
			"label":           {Kind: KindFreeText, Required: true},
			"credential_kind": {Kind: KindString, Required: true},
			"lifetime":        {Kind: KindString, Required: true},
			"expires_at":      {Kind: KindString},
			"clamped":         {Kind: KindBool, Required: true},
		},
	},
	EventRemoteCredentialRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"connection_id":    {Kind: KindString, Required: true},
			"target_principal": {Kind: KindString, Required: true},
			"label":            {Kind: KindFreeText, Required: true},
		},
	},
	EventRemoteCredentialsListed: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventRemoteDirectoryServed: {
		SchemaVersion: 1,
		// Access, not security: this is the machine-fetch stream shape, one
		// event per authenticated serve.
		//
		// THE ACTOR IS THE AUTHENTICATED PRINCIPAL, WHICH IS NOT ALWAYS A
		// CONNECTION. `instance-directory` is a grantable atom on the HUMAN
		// side — the ADR grants "the hop to exactly the humans who work across
		// instances" — so a human reading this listing through the UI reaches
		// the same operation and produces the same event, with no connection
		// row behind them. Declaring the actor as "the connection principal"
		// described only half the emitters and left the other half looking like
		// a bug.
		//
		// `principal_class` is what keeps the two legible in one stream:
		// `instance-connection` for a foreign installation's credential,
		// `human` for a person. `connection_id` and `label` are empty exactly
		// in the human case, which is why they are not the answer to "who".
		Retention: RetentionAccess,
		Outcomes:  map[Outcome]bool{OutcomeSuccess: true},
		Trails:    map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"connection_id":   {Kind: KindString, Required: true},
			"label":           {Kind: KindFreeText, Required: true},
			"principal_class": {Kind: KindString, Required: true},
			"org_count":       {Kind: KindInt, Required: true},
			"project_count":   {Kind: KindInt, Required: true},
		},
	},
	EventRemoteOriginAllowlistChanged: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"origin": {Kind: KindString, Required: true},
			"change": {Kind: KindString, Required: true, Enum: []string{"added", "removed"}},
			// Removal only: the workspace sessions the SAME transaction
			// killed. A trail recording the config change without its blast
			// radius would understate a kill switch.
			"sessions_revoked": {Kind: KindInt, Required: true},
		},
	},
	EventRemoteOriginAllowlistRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventRemoteWorkspaceHandoffRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// The correlating key and the origin the read came from. Never the
			// key set, the environment or any value — the trail records THAT the
			// human read the transaction's shape, not the shape itself.
			"handoff_id": {Kind: KindString, Required: true},
			"origin":     {Kind: KindString, Required: true},
		},
	},
	EventRemoteWorkspaceSessionIssued: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"session_id": {Kind: KindString, Required: true},
			"origin":     {Kind: KindString, Required: true},
			"handoff_id": {Kind: KindString, Required: true},
			"purpose":    {Kind: KindString, Required: true},
		},
	},
	EventRemoteWorkspaceSessionRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"session_id": {Kind: KindString, Required: true},
			"origin":     {Kind: KindString, Required: true},
			// explicit | origin-removed. The two are the same fact with
			// different causes, and an incident review needs the cause.
			"cause": {Kind: KindString, Required: true},
		},
	},
	EventRemoteHandoffFailed: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			// The transaction id is the CORRELATING KEY: a failed handoff
			// predates any session, so there is no session field at all here
			// rather than a nullable one nobody fills.
			"handoff_id": {Kind: KindString, Required: true},
			"origin":     {Kind: KindString, Required: true},
			"stage":      {Kind: KindString, Required: true, Enum: []string{"start", "callback", "redeem"}},
			"cause":      {Kind: KindString, Required: true}, // by class, never by detail
		},
	},
	EventDeliveryTargetCreated: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"target_id":     {Kind: KindString, Required: true},
			"cluster_id":    {Kind: KindString, Required: true, MaxBytes: 36},
			"instance_uid":  {Kind: KindString, Required: true, MaxBytes: 36},
			"target_uid":    {Kind: KindString, Required: true, MaxBytes: 36},
			"namespace":     {Kind: KindString, Required: true, MaxBytes: 63},
			"name":          {Kind: KindString, Required: true, MaxBytes: 253},
			"reporter":      {Kind: KindString, Required: true, Enum: []string{"kubernetes-operator"}},
			"vocabulary":    {Kind: KindInt, Required: true, AtLeast: 1},
			"credential_id": {Kind: KindString, Required: true},
			"scope":         {Kind: KindString, Required: true},
		},
	},
	EventDeliveryTargetTombstoned: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"target_id":     {Kind: KindString, Required: true},
			"credential_id": {Kind: KindString, Required: true},
			"scope":         {Kind: KindString, Required: true},
		},
	},
	EventDeliveryTargetPurged: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"target_id":        {Kind: KindString, Required: true},
			"principal_id":     {Kind: KindString, Required: true},
			"last_received_at": {Kind: KindString, Required: true},
		},
	},
	EventDeliveryTargetRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeDenied: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			// The closed refusal cause; never the refused value.
			"cause": {Kind: KindString, Required: true, Enum: []string{"ordering", "quota", "size", "vocabulary"}},
			// The JSON member a vocabulary refusal names.
			"field": {Kind: KindString, MaxBytes: 64},
			// Present only when the refusal is tied to an existing row.
			"target_id":     {Kind: KindString},
			"credential_id": {Kind: KindString, Required: true},
			"scope":         {Kind: KindString, Required: true},
		},
	},
	EventDeliveryFetched: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"parameters": {Kind: KindFreeTextMap, MaxLen: 32, MaxBytes: 256},
			// full | current. A "current" answer delivers nothing and is not a
			// disclosure; a full answer delivers the authorized projection. One
			// immutable record either way, never aggregated, never a counter.
			"disposition": {Kind: KindString, Required: true},
			// Which credential asked. The forensic question after a leak is
			// which token, and one service account holds several.
			"credential_id":   {Kind: KindString, Required: true},
			"credential_kind": {Kind: KindString, Required: true},
			"principal_class": {Kind: KindString, Required: true},
			"scope":           {Kind: KindString, Required: true},
			// The delivered key count, and NOT the key names: a "current" answer
			// delivers no names, so recording them on the full answer only would
			// make the two rows different shapes for one operation. Under
			// `config-only` it counts the config-only projection.
			"key_count": {Kind: KindInt, Required: true},
			// The projection this fetch was served under: `full` or
			// `config-only`. It is a server-side authorized term and part of the
			// cursor's bind-tuple, so recording it makes "which projection was in
			// force" answerable from the trail.
			"projection": {Kind: KindString, Required: true, Enum: []string{"full", "config-only"}},
			// The file target (#164) whose selection narrowed this delivery;
			// empty for an unbound caller.
			"file_target": {Kind: KindString, MaxBytes: 64},
			// The loader-control keys the consumer acknowledged, RECORDED AS
			// PRESENTED — not sorted, not deduped — because the audit answer the
			// ADR wants is "which acknowledgement was in force for this delivery"
			// (k8s ADR § Loader-control). REQUIRED: the contract records the
			// presented list on every fetch, an empty list included, so a payload
			// that omits the member is rejected rather than recording a silent
			// absence — an empty list passes because present-and-empty is not
			// omission. The list may be empty. Key names are schema, never values,
			// so recording them is safe. MaxLen shares delivery's single source of
			// truth with the service's up-front refusal, so the bound the service
			// enforces and the one this write demands cannot drift apart.
			"acknowledged_keys": {Kind: KindStringList, Required: true, MaxLen: delivery.MaxAcknowledgedKeys, MaxBytes: 128},
			// The number of VALUES actually delivered — config values plus the
			// secret values this caller was authorized to receive. It is the
			// count of identity.disclosure rows this fetch emitted, and it is
			// distinct from key_count because a full delivery can carry
			// presence-only keys that delivered no value.
			"delivered_count": {Kind: KindInt, Required: true},
			// The change token version prefix, so a consumer's comparison
			// failure can be traced to a scheme change rather than guessed at.
			"change_token_version": {Kind: KindString, Required: true},
			// Whether the caller presented a cursor at all. Repeated
			// cursor-LESS fetching by one credential is itself a signal worth
			// surfacing (§ Audit attribution's honest bound), and it is not
			// derivable from the disposition: a stale cursor and no cursor both
			// produce a full delivery.
			"cursor_presented": {Kind: KindBool, Required: true},
		},
	},
	EventOfflineRecordsReconciled: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"accepted":      {Kind: KindInt, Required: true},
			"duplicates":    {Kind: KindInt, Required: true},
			"credential_id": {Kind: KindString, Required: true},
			"scope":         {Kind: KindString, Required: true},
		},
	},
	EventDisclosure: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			// The key whose plaintext crossed, its classification, and the
			// revision that supplied it (pinned or latest). Names and
			// classifications are schema and are recorded; nothing derived from
			// the material itself ever appears — the disclosure is that a value
			// was delivered, never what it was.
			"key": {Kind: KindFreeText, Required: true},
			// Optional because rows written before it existed carry only the name.
			"key_id":         {Kind: KindString},
			"classification": {Kind: KindString, Required: true},
			"revision":       {Kind: KindInt, Required: true},
			// Which credential received it — the forensic answer to "which token
			// read this", the same attribution the fetch envelope carries.
			"credential_id":   {Kind: KindString, Required: true},
			"credential_kind": {Kind: KindString, Required: true},
			"principal_class": {Kind: KindString, Required: true},
			"scope":           {Kind: KindString, Required: true},
			// The projection in force, so a config-only delivery's disclosures
			// are legible as such without joining back to the envelope.
			"projection": {Kind: KindString, Required: true, Enum: []string{"full", "config-only"}},
		},
	},

	// --- SCIM provisioning (#73) ---------------------------------------------
	// §10's field list for these two is "org, provider ref, actor". `org` is on
	// the payload as well as the envelope's chain because the trail is read
	// per-event and the ADR names it; `provider_ref` is the provider ROW id,
	// which is what §10's "provider row UUIDv7" means — a slug is a mutable
	// address, and a binding whose provider was recreated under the same slug
	// would otherwise read as if nothing had changed.
	// §10's list for these two is exactly "org, provider ref, actor". The
	// binding id is the event OBJECT, not a payload field, and the teardown
	// counts that used to ride here are already in the `grant.*` events the
	// teardown emits — recorded once, where the ADR puts them.
	EventSCIMBindingCreated:    scimAdminEvent(scimBindingSchema),
	EventSCIMBindingDeleted:    scimAdminEvent(scimBindingSchema),
	EventSCIMMappingCreated:    scimAdminEvent(scimMappingSchema),
	EventSCIMMappingUpdated:    scimAdminEvent(scimMappingSchema),
	EventSCIMMappingDeleted:    scimAdminEvent(scimMappingSchema),
	EventSCIMCredentialMinted:  scimAdminEvent(scimCredentialSchema),
	EventSCIMCredentialRotated: scimAdminEvent(scimCredentialSchema),
	EventSCIMCredentialRevoked: scimAdminEvent(scimCredentialSchema),

	EventSCIMUserProvisioned: scimWireEvent(Schema{
		"binding":     {Kind: KindString, Required: true},
		"resource_id": {Kind: KindString, Required: true},
		"account_id":  {Kind: KindString, Required: true},
		// The SHA-256 hex of the derived subject. The subject itself is
		// identity material and never appears in plaintext anywhere.
		// §10: the subject never appears in plaintext; this is its SHA-256 hex,
		// and the shape is enforced so a plaintext subject cannot be written here.
		"subject_digest": {Kind: KindString, Required: true, Digest: true},
	}),
	// Which of create and attach happened is recorded for the instance's
	// operators only (#23): an org's trail must not say that an account existed.
	EventSCIMAccountLinked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"org":         {Kind: KindString, Required: true},
			"binding":     {Kind: KindString, Required: true},
			"resource_id": {Kind: KindString, Required: true},
			"account_id":  {Kind: KindString, Required: true},
			"disposition": {Kind: KindString, Required: true, Enum: []string{"create", "attach"}},
		},
	},
	EventSCIMUserUpdated: scimWireEvent(Schema{
		"binding":     {Kind: KindString, Required: true},
		"resource_id": {Kind: KindString, Required: true},
		// Attribute NAMES only, never values: bounded at 50 entries, each
		// sanitized and bounded by the emitter. `path` is not usable as a field
		// name (the registry forbids it), and `attribute` says the same thing.
		"changed_attributes": {Kind: KindStringList, Required: true, MaxLen: 50, MaxBytes: 256},
	}),
	EventSCIMUserDeprovisioned: scimWireEvent(scimDeprovisionSchema),
	EventSCIMUserDeleted: scimWireEvent(merged(scimDeprovisionSchema, Schema{
		"member_references_removed": {Kind: KindInt, Required: true, NonNegative: true},
	})),
	EventSCIMGroupCreated: scimWireEvent(scimGroupSchema),
	EventSCIMGroupUpdated: scimWireEvent(scimGroupSchema),
	EventSCIMGroupDeleted: scimWireEvent(scimGroupSchema),
	EventSCIMGroupMembership: scimWireEvent(Schema{
		"binding":  {Kind: KindString, Required: true},
		"group_id": {Kind: KindString, Required: true},
		// §10 caps these lists at 200 ids.
		"added_accounts":   {Kind: KindStringList, Required: true, MaxLen: 200, MaxBytes: 256},
		"removed_accounts": {Kind: KindStringList, Required: true, MaxLen: 200, MaxBytes: 256},
	}),

	// The lockout pair is registered for BOTH trails, unlike every other
	// `scim.*` entry. A retention SURVIVES its binding (§6 step 2) and its cure
	// can arrive from a path with no tenant proof at all — break-glass under
	// local host authority, which is the way back into an org that has no
	// member manager left. Same shape as `grant.created`/`grant.revoked`, which
	// are on both trails for the same reason.
	EventSCIMLockoutRetention: scimLockoutEvent(Schema{
		"binding":   {Kind: KindString, Required: true},
		"principal": {Kind: KindString, Required: true},
		"grant_id":  {Kind: KindString, Required: true},
		"cause": {Kind: KindString, Required: true, Enum: []string{
			"deprovision", "user_deleted", "member_removed",
			"group_deleted", "mapping_deleted", "binding_deleted",
		}},
	}),
	EventSCIMLockoutRetentionReleased: scimLockoutEvent(Schema{
		"binding":   {Kind: KindString, Required: true},
		"principal": {Kind: KindString, Required: true},
		"grant_id":  {Kind: KindString, Required: true},
		"cause": {Kind: KindString, Required: true, Enum: []string{
			"deprovision", "user_deleted", "member_removed",
			"group_deleted", "mapping_deleted", "binding_deleted",
		}},
		// The grant whose creation cured the lockout — the other half of the
		// pair, so a reader can join entry to exit without guessing.
		"curing_grant_id": {Kind: KindString, Required: true},
	}),

	EventSCIMAttentionEntered: scimWireEvent(scimAttentionSchema),
	EventSCIMAttentionCleared: scimWireEvent(scimAttentionSchema),

	EventSCIMDirectoryRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"binding": {Kind: KindString, Required: true},
			// CLOSED to the identity provider's own resources (§10).
			"resource_type": {Kind: KindString, Required: true, Enum: []string{"user", "group", "discovery"}},
			"filter_shape": {Kind: KindString, Required: true,
				Enum: []string{"none", "userName_eq", "externalId_eq", "displayName_eq"}},
			"page": {Kind: KindObject, Required: true, ObjectSchema: scimPageSchema},
		},
	},
	EventSCIMCredentialRefused: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		// Instance trail: a refused authentication has no proof and therefore
		// no resolved tenant chain to write against.
		Trails: map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"binding":       {Kind: KindString, Required: true},
			"credential_id": {Kind: KindString, Required: true},
			"cause": {Kind: KindString, Required: true,
				Enum: []string{"binding-mismatch"}},
		},
	},
	EventSCIMAdminRead: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"org":     {Kind: KindString, Required: true},
			"binding": {Kind: KindString},
			"resource_type": {Kind: KindString, Required: true,
				Enum: []string{"binding", "mapping", "credential", "directory"}},
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventAdapterPushIntent: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeIntent: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"surface":        {Kind: KindString, Required: true, Enum: []string{"secret", "variable", "environment"}},
			"effective_name": {Kind: KindString, Required: true},
			"disposition":    {Kind: KindString, Required: true, Enum: []string{"create", "update", "delete"}},
			"input_revision": {Kind: KindInt, NonNegative: true},
		},
	},
	EventAdapterPushOutcome: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true, OutcomeUnknown: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"surface":        {Kind: KindString, Required: true, Enum: []string{"secret", "variable", "environment"}},
			"effective_name": {Kind: KindString, Required: true},
			"disposition":    {Kind: KindString, Required: true, Enum: []string{"create", "update", "delete"}},
		},
	},
	EventAdapterConfigure: adapterLifecycleEvent(Schema{
		"mutation":           {Kind: KindString, Required: true},
		"previous_authority": {Kind: KindString}, "authority": {Kind: KindString, Required: true},
		// GitLab adapter creation (#159): the public SPKI pin and the
		// protected personal-token opt-in are recorded when set.
		"spki_pin": {Kind: KindString}, "personal_credential_accepted": {Kind: KindBool},
	}),
	EventAdapterCredentialReplace: adapterLifecycleEvent(Schema{
		"credential_present": {Kind: KindBool, Required: true},
		"previous_authority": {Kind: KindString, Required: true},
		"authority":          {Kind: KindString, Required: true},
	}),
	EventAuthRevealWindowRead: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true}, Schema: Schema{
			"capability": {Kind: KindString, Required: true, Enum: []string{"reveal", "reveal-history"}},
		},
	},
	EventAdapterCredentialRevoke: adapterLifecycleEvent(Schema{
		"credential_present": {Kind: KindBool, Required: true},
		// Set only when the caller abandoned cleanup that needed the credential.
		"abandoned_scrub_count": {Kind: KindInt},
		"abandoned_move_count":  {Kind: KindInt},
	}),
	EventAdapterAdopt: adapterLifecycleEvent(Schema{
		"artifact_id": {Kind: KindString, Required: true}, "target_generation": {Kind: KindInt, Required: true},
		"entries": {Kind: KindStringList, Required: true},
	}),
	EventAdapterInspect: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true},
		Trails:   map[Trail]bool{TrailTenant: true}, Schema: Schema{"row_count": {Kind: KindInt, Required: true}},
	},

	// --- Generic file destinations (#164) ------------------------------------
	EventFileTargetConfigured: adapterLifecycleEvent(Schema{
		"mutation":           {Kind: KindString, Required: true, Enum: []string{"create", "update", "delete"}},
		"environment_id":     {Kind: KindString, Required: true},
		"service_account_id": {Kind: KindString, Required: true},
		"generation":         {Kind: KindInt, Required: true},
		"key_count":          {Kind: KindInt, Required: true},
	}),
	EventFileTargetInspected: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true},
		Trails:   map[Trail]bool{TrailTenant: true}, Schema: Schema{"row_count": {Kind: KindInt, Required: true}},
	},
	// One event per reported CHANGE (a new state, revision or stamp), never
	// per heartbeat: the condition-reporting ADR's D8 volume rule.
	EventFileTargetApplied: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"state":      {Kind: KindString, Required: true, Enum: []string{"applied", "current", "offline", "refused", "failed"}},
			"revision":   {Kind: KindInt, Required: true},
			"generation": {Kind: KindInt, Required: true},
			"stamp":      {Kind: KindString, MaxBytes: 35},
		},
	},

	// --- Dynamic secrets (#147) ----------------------------------------------
	// Provider lifecycle mirrors the adapter lifecycle shape. No provider
	// credential, origin secret, or minted password ever appears in a payload:
	// these events record that a transition happened, never the material.
	EventDynamicProviderConfigured: adapterLifecycleEvent(Schema{
		"kind":      {Kind: KindString, Required: true, Enum: []string{"postgres"}},
		"authority": {Kind: KindString, Required: true},
	}),
	EventDynamicProviderCredentialReplace: adapterLifecycleEvent(Schema{
		"credential_present": {Kind: KindBool, Required: true},
	}),
	EventDynamicProviderCredentialRevoke: adapterLifecycleEvent(Schema{
		"credential_present": {Kind: KindBool, Required: true},
		// Set only when the caller abandoned cleanup that needed the credential.
		"abandoned_lease_count":        {Kind: KindInt},
		"abandoned_rotation_run_count": {Kind: KindInt},
	}),
	EventDynamicProviderDeleted: adapterLifecycleEvent(Schema{
		"revoked_lease_count": {Kind: KindInt, Required: true},
	}),
	// A rotation's configuration lifecycle. The payload names the rotation, its
	// key ids and bounds and the recorded authority principal; no credential,
	// candidate handle or password is ever in it (none exists in S1). A pause the
	// system causes rather than a person (provider delete or credential revoke,
	// environment protected, approval policy enabled) records each rotation it
	// pauses with reason set (#148).
	EventRotationConfigured: adapterLifecycleEvent(Schema{
		"action":                   {Kind: KindString, Required: true, Enum: []string{"created", "paused", "resumed", "deleted", "halted", "hold_released"}},
		"rotation_id":              {Kind: KindString, Required: true},
		"provider_id":              {Kind: KindString, Required: true},
		"key_id":                   {Kind: KindString, Required: true},
		"username_key_id":          {Kind: KindString, Required: true},
		"interval_seconds":         {Kind: KindInt, Required: true},
		"revocation_delay_seconds": {Kind: KindInt, Required: true},
		"authority_principal_id":   {Kind: KindString, Required: true},
		"generation":               {Kind: KindInt, Required: true},
		// environment_id names the rotation's environment and is set on every
		// action; reason is set only on a cascade pause.
		"environment_id": {Kind: KindString},
		"reason":         {Kind: KindString, Enum: []string{"provider_deleted", "provider_credential_revoked", "environment_protected", "approval_policy_enabled", "retries_exhausted", "authority_lost", "gate_failed", "incident_contained"}},
		// credential_expires_at is the delivered role's VALID UNTIL when one is
		// known, so a pause or delete says when the live credential lapses.
		"credential_expires_at": {Kind: KindString},
		// credential_expires_possibly_until is set while an extend is unsettled:
		// the delivered role may then stay valid this long.
		"credential_expires_possibly_until": {Kind: KindString},
	}),
	EventRotationRunNow: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"run_id":       {Kind: KindString, Required: true},
			"skip_overlap": {Kind: KindBool, Required: true},
		},
	},
	// A run's INTENT is written before the provider side effect (or the
	// publish) and its OUTCOME after. handle is the candidate's role name, public
	// metadata, never the password. phase is the transition: mint, publish,
	// drop_candidate, revoke, extend.
	EventRotationRunIntent: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeIntent: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"run_id": {Kind: KindString, Required: true},
			"phase":  {Kind: KindString, Required: true, Enum: rotationRunPhases},
			"handle": {Kind: KindString, Required: true},
		},
	},
	EventRotationRunOutcome: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true, OutcomeUnknown: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"run_id":     {Kind: KindString, Required: true},
			"phase":      {Kind: KindString, Required: true, Enum: rotationRunPhases},
			"handle":     {Kind: KindString, Required: true},
			"error_code": {Kind: KindString},
			// revision is the catalogue revision a publish outcome produced.
			"revision": {Kind: KindInt},
			// not_converged_adapter_targets is the revoke outcome's count of adapter
			// targets still on the superseded revision (#148, S2b-1).
			"not_converged_adapter_targets": {Kind: KindInt},
		},
	},
	EventRotationQuarantined: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"run_id":            {Kind: KindString, Required: true},
			"candidate_handle":  {Kind: KindString, Required: true},
			"superseded_handle": {Kind: KindString},
		},
	},
	EventDynamicProviderInspected: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true},
		Trails:   map[Trail]bool{TrailTenant: true}, Schema: Schema{"row_count": {Kind: KindInt, Required: true}},
	},
	// A lease transition's INTENT is written before the provider call; the
	// OUTCOME after. kind is the transition; provider_handle is the role name,
	// which is public metadata, never the password.
	EventDynamicLeaseTransitionIntent: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeIntent: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"kind":            {Kind: KindString, Required: true, Enum: []string{"mint", "renew", "revoke", "expire"}},
			"provider_handle": {Kind: KindString, Required: true},
		},
	},
	EventDynamicLeaseTransitionOutcome: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true, OutcomeUnknown: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"kind":            {Kind: KindString, Required: true, Enum: []string{"mint", "renew", "revoke", "expire"}},
			"provider_handle": {Kind: KindString, Required: true},
		},
	},
	// The display-once disclosure: one per mint. It records THAT a credential
	// crossed to a principal, never the credential.
	EventDynamicLeaseDisclosed: {
		SchemaVersion: 1,
		Retention:     RetentionAccess,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"provider_handle": {Kind: KindString, Required: true},
			"principal_class": {Kind: KindString, Required: true},
			"expires_at":      {Kind: KindString},
		},
	},
	// An operator (or the workload) asked an uncertain lease to be re-probed and
	// settled. The worker's subsequent transition events record the settlement;
	// this records the request.
	EventDynamicLeaseSettleRequested: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"provider_handle": {Kind: KindString, Required: true},
		},
	},
	// --- SSH user certificates (#155) ------------------------------------------
	// No private key (CA or user) ever appears in a payload. Fingerprints,
	// serials and principals are public certificate content.
	EventSSHCAConfigured: adapterLifecycleEvent(Schema{
		"origin":      {Kind: KindString, Required: true, Enum: []string{"generated", "imported"}},
		"algorithm":   {Kind: KindString, Required: true, Enum: []string{"ed25519", "ecdsa-p256", "rsa-3072"}},
		"fingerprint": {Kind: KindString, Required: true},
		"authority":   {Kind: KindString, Required: true},
	}),
	EventSSHCARotated: adapterLifecycleEvent(Schema{
		"origin":               {Kind: KindString, Required: true, Enum: []string{"generated", "imported"}},
		"algorithm":            {Kind: KindString, Required: true, Enum: []string{"ed25519", "ecdsa-p256", "rsa-3072"}},
		"fingerprint":          {Kind: KindString, Required: true},
		"previous_fingerprint": {Kind: KindString, Required: true},
		"overlap_seconds":      {Kind: KindInt, Required: true},
	}),
	EventSSHCAKeyRetired: adapterLifecycleEvent(Schema{
		"fingerprint": {Kind: KindString, Required: true},
	}),
	EventSSHCADeleted: adapterLifecycleEvent(Schema{
		"name": {Kind: KindString, Required: true},
	}),
	EventSSHProfileConfigured: adapterLifecycleEvent(Schema{
		"mutation":        {Kind: KindString, Required: true, Enum: []string{"create", "update"}},
		"enabled":         {Kind: KindBool, Required: true},
		"requester_count": {Kind: KindInt, Required: true},
		"max_ttl_seconds": {Kind: KindInt, Required: true},
	}),
	EventSSHProfileDeleted: adapterLifecycleEvent(Schema{
		"revoked_certificate_count": {Kind: KindInt, Required: true},
	}),
	// The issuance record: one per certificate. key_origin=generated means a
	// private key crossed to the requester once; it is never stored.
	EventSSHCertificateIssued: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"serial":          {Kind: KindString, Required: true},
			"profile_id":      {Kind: KindString, Required: true},
			"principals":      {Kind: KindStringList, Required: true},
			"key_origin":      {Kind: KindString, Required: true, Enum: []string{"generated", "supplied"}},
			"key_fingerprint": {Kind: KindString, Required: true},
			"principal_class": {Kind: KindString, Required: true},
			"valid_before":    {Kind: KindString, Required: true},
		},
	},
	// A cryptographic revocation: the serial enters the CA's KRL. The sweeper
	// writes it with the system actor when a requester's authority lapses.
	EventSSHCertificateRevoked: {
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"serial": {Kind: KindString, Required: true},
			"reason": {Kind: KindString, Required: true, Enum: []string{"explicit", "authority-withdrawn", "profile-deleted"}},
		},
	},
	// --- Transit (#156) --------------------------------------------------------
	EventTransitKeyCreated: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"algorithm":               {Kind: KindString, Required: true, Enum: TransitAlgorithmValues},
			"custody":                 {Kind: KindString, Required: true, Enum: []string{"software", "external"}},
			"allowed_operations":      {Kind: KindStringList, Required: true, MaxLen: len(TransitOperationValues), MaxBytes: 32},
			"rotation_period_seconds": {Kind: KindInt, Required: true},
			"caller_count":            {Kind: KindInt, Required: true},
		},
	},
	EventTransitKeyConfigured: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"min_encrypt_version":     {Kind: KindInt, Required: true},
			"min_decrypt_version":     {Kind: KindInt, Required: true},
			"rotation_period_seconds": {Kind: KindInt, Required: true},
			"caller_count":            {Kind: KindInt, Required: true},
			"callers_changed":         {Kind: KindBool, Required: true},
		},
	},
	// Emitted by an operator rotation (actor = the principal) and by the
	// scheduler's automatic rotation (actor class system).
	EventTransitKeyRotated: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"version": {Kind: KindInt, Required: true},
			"trigger": {Kind: KindString, Required: true, Enum: []string{"operator", "schedule"}},
		},
	},
	EventTransitKeyStateChanged: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"action":                      {Kind: KindString, Required: true, Enum: TransitLifecycleActions},
			"from_state":                  {Kind: KindString, Required: true, Enum: TransitKeyStates},
			"to_state":                    {Kind: KindString, Required: true, Enum: TransitKeyStates},
			"deletion_after":              {Kind: KindString},
			"compromised_through_version": {Kind: KindInt},
		},
	},
	EventTransitKeyTrimmed: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"min_decrypt_version": {Kind: KindInt, Required: true},
			"versions_deleted":    {Kind: KindInt, Required: true},
		},
	},
	// The scheduler's purge after the deletion delay (actor class system).
	EventTransitKeyDestroyed: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"custody":         {Kind: KindString, Required: true, Enum: []string{"software", "external"}},
			"versions_erased": {Kind: KindInt, Required: true},
		},
	},
	// One event per data-plane operation: the decision, never the data. A
	// refusal after the formula passed is recorded as denied with its closed
	// cause; a custody failure as failure.
	EventTransitOperation: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true, OutcomeFailure: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"operation":     {Kind: KindString, Required: true, Enum: TransitOperationValues},
			"key_version":   {Kind: KindInt},
			"input_bytes":   {Kind: KindInt, Required: true},
			"output_bytes":  {Kind: KindInt, Required: true},
			"credential_id": {Kind: KindString},
			"refusal":       {Kind: KindString, Enum: TransitRefusalCauses},
		},
	},
	// --- Private PKI (#154) --------------------------------------------------
	// No payload ever carries key material: issuer events name the version and
	// its public-key fingerprint; certificate events name the serial and the
	// issuer version. The generated private key's disclosure is recorded as a
	// fact (pki.certificate_key_disclosed), never as the key.
	EventPKIInventoryRead: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"object":    {Kind: KindString, Required: true, Enum: []string{"issuer", "profile", "crl"}},
			"query":     {Kind: KindString, Required: true, Enum: []string{"list", "show"}},
			"row_count": {Kind: KindInt, Required: true},
		},
	},
	EventPKIIssuer: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"action":                {Kind: KindString, Required: true, Enum: []string{"create", "install", "rotate", "retire", "revoke", "release-hold"}},
			"name":                  {Kind: KindString, Required: true},
			"version":               {Kind: KindInt, Required: true},
			"kind":                  {Kind: KindString, Required: true, Enum: []string{"root", "intermediate"}},
			"state":                 {Kind: KindString, Required: true, Enum: []string{"pending", "active", "retiring", "retired", "revoked"}},
			"key_fingerprint":       {Kind: KindString, Required: true},
			"prior_key_fingerprint": {Kind: KindString},
			"certificates_revoked":  {Kind: KindInt},
		},
	},
	EventPKIProfile: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"action":              {Kind: KindString, Required: true, Enum: []string{"create", "update", "delete", "bind", "unbind"}},
			"name":                {Kind: KindString, Required: true},
			"binding_org":         {Kind: KindString},
			"binding_project":     {Kind: KindString},
			"binding_environment": {Kind: KindString},
		},
	},
	// Issue and renew write the INTENT (serial reserved, state issuing) before
	// signing and the OUTCOME after the issuer fence; revoke and expiry write
	// the OUTCOME only. An issuing row the worker finds past its deadline gets
	// an `unknown` OUTCOME and is published on the CRL (ADR D6).
	EventPKICertificateTransitionIntent: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeIntent: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"kind":    {Kind: KindString, Required: true, Enum: []string{"issue", "renew"}},
			"serial":  {Kind: KindString, Required: true},
			"issuer":  {Kind: KindString, Required: true},
			"profile": {Kind: KindString, Required: true},
		},
	},
	EventPKICertificateTransitionOutcome: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true, OutcomeUnknown: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"kind":   {Kind: KindString, Required: true, Enum: []string{"issue", "renew", "revoke", "expire"}},
			"serial": {Kind: KindString, Required: true},
			"issuer": {Kind: KindString, Required: true},
			"state":  {Kind: KindString, Required: true, Enum: []string{"issued", "renewed", "revoked", "expired", "unknown", "failed"}},
			"reason": {Kind: KindString, Enum: []string{"unspecified", "key-compromise", "ca-compromise", "affiliation-changed", "superseded", "cessation-of-operation", "privilege-withdrawn"}},
		},
	},
	EventPKICertificateKeyDisclosed: {
		SchemaVersion: 1, Retention: RetentionAccess,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"serial":          {Kind: KindString, Required: true},
			"key_algorithm":   {Kind: KindString, Required: true, Enum: []string{"ecdsa-p256", "ecdsa-p384", "ed25519", "rsa-2048", "rsa-3072", "rsa-4096", "mldsa65"}},
			"principal_class": {Kind: KindString, Required: true},
		},
	},
	EventPKICRLPublished: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true},
		Trails:   map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"issuer":     {Kind: KindString, Required: true},
			"version":    {Kind: KindInt, Required: true},
			"crl_number": {Kind: KindInt, Required: true},
			"entries":    {Kind: KindInt, Required: true},
		},
	},
	EventAdapterPlan: adapterLifecycleEvent(Schema{
		"changes": {Kind: KindStringList, Required: true},
	}),
	EventAdapterTest: adapterLifecycleEvent(Schema{
		"version": {Kind: KindString}, "destination_id": {Kind: KindInt},
	}),
	EventAdapterSyncRequested: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true},
		Trails:   map[Trail]bool{TrailTenant: true}, Schema: Schema{
			"trigger": {Kind: KindString, Required: true, Enum: []string{"manual", "on-publish", "resume"}},
		},
	},
	EventAdapterKeyDelivered: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailTenant: true},
		Schema: Schema{
			"key_id": {Kind: KindString, Required: true}, "surface": {Kind: KindString, Required: true, Enum: []string{"secret", "variable"}},
			"effective_name": {Kind: KindString, Required: true},
		},
	},
	EventAdapterAbort: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeFailure: true}, Trails: map[Trail]bool{TrailTenant: true},
		Schema: Schema{"cause": {Kind: KindString, Required: true, Enum: []string{"authority", "generation"}}},
	},
	EventAdapterScrub: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:   map[Trail]bool{TrailTenant: true},
		Schema:   Schema{"orphaned": {Kind: KindStringList, Required: true}},
	},
	EventAdapterSuperseded: {
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true}, Trails: map[Trail]bool{TrailTenant: true},
		Schema: Schema{"previous_job_id": {Kind: KindString, Required: true}, "job_id": {Kind: KindString, Required: true}},
	},
}

func adapterLifecycleEvent(schema Schema) TypeSpec {
	return TypeSpec{
		SchemaVersion: 1, Retention: RetentionSecurity,
		Outcomes: map[Outcome]bool{OutcomeSuccess: true, OutcomeDenied: true, OutcomeFailure: true},
		Trails:   map[Trail]bool{TrailTenant: true}, Schema: schema,
	}
}

// grantSchema is the shared shape of the three grant-lifecycle rows. The
// scope is a rendered string rather than three chain columns because the
// event's own chain columns already carry the tenant address; this field
// answers "at which level was it granted", which the chain cannot.
// ruleSchema is the common payload of the rule lifecycle events: who holds
// what where. Projects and keys are stable ids; environments, which rules
// select by name since #1447, are "name:<name>" (earlier events hold ids).
var ruleSchema = Schema{
	"target_principal": {Kind: KindString, Required: true},
	"capability":       {Kind: KindString, Required: true},
	// project_mode is the project axis (#1446): "all" covers every project of
	// the org, including later ones, and then "projects" is empty.
	"project_mode": {Kind: KindString, Required: true, Enum: []string{"all", "only"}},
	"projects":     {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
	"env_mode":     {Kind: KindString, Required: true, Enum: []string{"all", "only"}},
	"envs":         {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 256},
	"key_mode":     {Kind: KindString, Required: true, Enum: []string{"all", "only"}},
	"keys":         {Kind: KindStringList, Required: true, MaxLen: 1000, MaxBytes: 1024},
}

var grantSchema = Schema{
	"target_principal": {Kind: KindString, Required: true},
	"capability":       {Kind: KindString, Required: true},
	"scope":            {Kind: KindString, Required: true},
	"origin_kind":      {Kind: KindString, Required: true},
	"self_grant":       {Kind: KindBool, Required: true},
	"unheld":           {Kind: KindBool, Required: true},
	"target_class":     {Kind: KindString, Required: true},
	"template":         {Kind: KindString},
	// Origin fields (#73, scim-provisioning ADR §10): origin arithmetic on a SURVIVING row
	// is visible — a `grant.modified` carrying these three says which binding,
	// which mapping row and which IdP group moved. They are optional because a
	// manual grant has no binding to name, and answering "why can they?" is
	// exactly what they exist for.
	"origin_binding":     {Kind: KindString},
	"origin_mapping_row": {Kind: KindString},
	"origin_group":       {Kind: KindString},
}

// scimAdminEvent is the shape of every SCIM event a HUMAN causes: binding,
// mapping and credential lifecycle, administered under `manage-members(org)`.
func scimAdminEvent(schema Schema) TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        schema,
	}
}

// scimWireEvent is the shape of every SCIM event the PROVISIONING CONNECTION
// causes, plus the origin-arithmetic events its releases produce. Same trail,
// same retention; the actor is what differs, and the actor rides the envelope.
func scimWireEvent(schema Schema) TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        schema,
	}
}

// scimLockoutEvent is the lockout pair's shape: both trails, because the cure
// can arrive from local host authority, which has no tenant proof to bind to.
func scimLockoutEvent(schema Schema) TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema:        schema,
	}
}

// scimScopeSchema is §10's `scope` type: a `(level, scope id)` pair. A rendered
// string ("org/project/env") is lossy — a reader cannot tell which id is which
// level without re-parsing a format nothing pins — so the SCIM rows carry the
// pair. The `grant.*` rows keep #55's string spelling, which that ADR fixed.
var scimScopeSchema = Schema{
	"level":    {Kind: KindString, Required: true, Enum: []string{"org", "project", "environment"}},
	"scope_id": {Kind: KindString, Required: true},
}

// §10: "binding, group id, template, scope, actor". The mapping row's own id is
// the event OBJECT; the origins the authoring transaction created or released
// are the `grant.*` events it emits in the same transaction.
var scimMappingSchema = Schema{
	"binding":  {Kind: KindString, Required: true},
	"group_id": {Kind: KindString, Required: true},
	"template": {Kind: KindString, Required: true},
	"scope":    {Kind: KindObject, Required: true, ObjectSchema: scimScopeSchema},
	"actor":    {Kind: KindString, Required: true},
}

// §10: "org, provider ref, actor".
var scimBindingSchema = Schema{
	"org":          {Kind: KindString, Required: true},
	"provider_ref": {Kind: KindString, Required: true},
	"actor":        {Kind: KindString, Required: true},
}

// §10: "binding, credential id, actor".
var scimCredentialSchema = Schema{
	"binding":       {Kind: KindString, Required: true},
	"credential_id": {Kind: KindString, Required: true},
	"actor":         {Kind: KindString, Required: true},
}

// §10: "binding, group id, displayName". What a group DELETE released and made
// inert is carried by the `grant.*` and `scim.attention_entered` events it
// emits in the same transaction, not duplicated here.
var scimGroupSchema = Schema{
	"binding":  {Kind: KindString, Required: true},
	"group_id": {Kind: KindString, Required: true},
	// IdP-supplied: sanitized, `ew_`-redacted and bounded by the emitter.
	// §10 bounds IdP-originated strings at 256 bytes, tighter than the
	// trail-wide free-text bound.
	"display_name": {Kind: KindFreeText, Required: true, MaxBytes: 256},
}

var scimDeprovisionSchema = Schema{
	"binding":               {Kind: KindString, Required: true},
	"resource_id":           {Kind: KindString, Required: true},
	"account_id":            {Kind: KindString, Required: true},
	"released_origin_count": {Kind: KindInt, Required: true, NonNegative: true},
	// Manual grants in this org survive only while another active user of the
	// same account in this binding keeps them (ADR §5.3).
	"manual_grants_remain": {Kind: KindBool, Required: true},
}

// §10: "binding, state, cause". WHICH object the state is about is the event
// OBJECT — a grant for lockout retention, a mapping row for an inert mapping,
// the binding itself for a binding-wide state.
var scimAttentionSchema = Schema{
	"binding": {Kind: KindString, Required: true},
	"state": {Kind: KindString, Required: true, Enum: []string{
		"provider_unavailable", "lockout_retention", "manual_grants_remain",
		"inert_mapping", "stale", "post_restore",
	}},
	// "" is admitted beside the closed causes: several states (staleness, a
	// disabled provider) have no single triggering operation. "reactivation"
	// is an EXIT-only cause — no retention is created under it, so it appears
	// here and not in the lockout schemas.
	"cause": {Kind: KindString, Required: true, Enum: []string{
		"", "deprovision", "user_deleted", "member_removed",
		"group_deleted", "mapping_deleted", "binding_deleted", "reactivation",
	}},
}

var scimPageSchema = Schema{
	"start_index": {Kind: KindInt, Required: true, AtLeast: 1},
	"count":       {Kind: KindInt, Required: true, NonNegative: true},
}

func samlCeremonyEvent() TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"provider_id":                {Kind: KindString, Required: true},
			"entity_id":                  {Kind: KindString, Required: true},
			"purpose":                    {Kind: KindString, Required: true},
			"transaction_id":             {Kind: KindString, Required: true},
			"pinned_certificate_expired": {Kind: KindBool},
			"cause":                      {Kind: KindString},
			"name_id_format":             {Kind: KindString},
			"authn_context_class_ref":    {Kind: KindString},
		},
	}
}

func samlProviderEvent() TypeSpec {
	diffSchema := Schema{
		"endpoints_added":   {Kind: KindStringList, Required: true},
		"endpoints_removed": {Kind: KindStringList, Required: true},
		"certs_added_fps":   {Kind: KindStringList, Required: true},
		"certs_removed_fps": {Kind: KindStringList, Required: true},
		"valid_until":       {Kind: KindString},
	}
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true, OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailInstance: true},
		Schema: Schema{
			"provider_id":   {Kind: KindString, Required: true},
			"entity_id":     {Kind: KindString, Required: true},
			"source":        {Kind: KindString, Required: true},
			"signed":        {Kind: KindBool, Required: true},
			"diff":          {Kind: KindObject, Required: true, ObjectSchema: diffSchema},
			"confirmed_fps": {Kind: KindStringList, Required: true},
			"cause":         {Kind: KindString},
		},
	}
}

// hierarchyEvent is the shared shape of every hierarchy-lifecycle row. It
// exists so the fifteen rows differ in exactly the thing that differs — their
// payload — rather than repeating four identical lines each and inviting one
// of them to drift.
func hierarchyEvent(schema Schema) TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        schema,
	}
}

func hierarchyFailureEvent(schema Schema) TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeFailure: true},
		Trails:        map[Trail]bool{TrailTenant: true},
		Schema:        schema,
	}
}

// registrationPolicySpec is the shared row of the three policy events (spec
// section 5): the policy, its landing, and the authority the write recorded,
// with the authority it replaced when an edit reassigned it.
func registrationPolicySpec() TypeSpec {
	return TypeSpec{
		SchemaVersion: 1,
		Retention:     RetentionSecurity,
		Outcomes:      map[Outcome]bool{OutcomeSuccess: true},
		Trails:        map[Trail]bool{TrailTenant: true, TrailInstance: true},
		Schema: Schema{
			"policy_id":                       {Kind: KindString, Required: true},
			"scope":                           {Kind: KindString, Required: true},
			"landing":                         {Kind: KindString, Required: true, Enum: []string{"org-template", "none", "fresh-org"}},
			"authority_principal_id":          {Kind: KindString, Required: true},
			"previous_authority_principal_id": {Kind: KindString},
		},
	}
}

// renameSchema is the two-name payload: what it was called, and what it is
// called now.
func renameSchema(field string) Schema {
	return Schema{
		"previous_" + field: {Kind: KindFreeText, Required: true},
		field:               {Kind: KindFreeText, Required: true},
	}
}

// identitySchema is the chrome-identity transition: the hue, the mark as free
// text (it is caller text), and the image only as its content-hash version. The
// image bytes are never a payload field.
func identitySchema() Schema {
	return Schema{
		"previous_hue":           {Kind: KindInt, Required: true, NonNegative: true},
		"hue":                    {Kind: KindInt, Required: true, NonNegative: true},
		"previous_mark":          {Kind: KindFreeText},
		"mark":                   {Kind: KindFreeText},
		"previous_image_version": {Kind: KindString, Digest: true},
		"image_version":          {Kind: KindString, Digest: true},
	}
}

// Spec returns a type's registry row, reporting whether the type is
// registered at all.
func Spec(t EventType) (TypeSpec, bool) {
	spec, ok := registry[t]
	return spec, ok
}

// Types returns the registered types sorted, for the invariant tests.
func Types() []EventType {
	out := make([]EventType, 0, len(registry))
	for t := range registry {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// The closed transit vocabularies (#156, transit ADR). They live here, the leaf
// the service and the audit schemas both import, so an enum in a payload and
// the service's own vocabulary cannot drift apart.
var (
	TransitAlgorithmValues = []string{"xchacha20-poly1305", "ed25519", "hmac-sha256", "mldsa65"}
	TransitOperationValues = []string{
		"encrypt", "decrypt", "rewrap", "datakey", "datakey-plaintext",
		"sign", "verify", "hmac", "hmac-verify",
	}
	TransitKeyStates        = []string{"active", "retired", "disabled", "pending-deletion", "destroyed"}
	TransitLifecycleActions = []string{"disable", "enable", "retire", "compromise", "schedule-deletion", "cancel-deletion"}
	// TransitRefusalCauses: the key's state forbids the operation; the version
	// is outside the key's window; the version is compromised; the per-key
	// caller entries exclude the caller; the key does not allow the operation;
	// the custody provider is unavailable; the input was malformed or failed
	// verification is NOT a refusal (verify answers valid=false).
	TransitRefusalCauses = []string{"state", "version", "compromised", "caller", "operation", "custody-unavailable", "invalid-input"}
)

// rotationRunPhases are the transitions a rotation run records: the provider
// side effects and the publish, and abandon, the operator closing a run that
// owes nothing (an outcome row only; no provider call is bracketed by it).
var rotationRunPhases = []string{"mint", "publish", "drop_candidate", "revoke", "extend", "abandon"}
