import { CeremonyNotice } from '../ui/CeremonyNotice.tsx';
import { zRuleCapability } from '@hikyo/zod';
import { Fragment, useId, useState, type ReactNode } from 'react';
import { generatePath, Link, useParams, useSearchParams } from 'react-router';

import { useSensitiveState } from '../api/sensitiveMutation.ts';
import {
  blastRadius,
  capabilitiesAt,
  defaultScopeValue,
  expandTemplate,
  grantFailureText,
  grantOutcomeSummary,
  grantScopeLabel,
  membershipFailureText,
  resetCredential,
  resetFailureText,
  membershipRows,
  optionByValue,
  ROLE_TEMPLATES,
  revokeOutcomeText,
  scopeOf,
  scopeOptions,
  scopeValue,
  templatesAt,
  useApplyTemplate,
  GrantPartialFailure,
  useCreateGrants,
  useInstanceGrants,
  useOrgGrants,
  useRevokeGrant,
  whoCan,
  type GrantOutcomeView,
  type GrantFailureContext,
  type IssuedAuthority,
  type Names,
  type ProjectNode,
  type ScopeOption,
} from '../api/access.ts';
import { templateLabel } from '../api/access-templates.ts';
import { ApiError } from '../api/client.ts';
import type { Grant } from '../api/identities.ts';
import { runPasskeyCeremony } from '../api/values.ts';
import { instanceOrigin } from '../app/shell.ts';
import { useCeremonyTask } from './useCeremonyTask.ts';
import { useResetOnChange } from '../app/useResetOnChange.ts';
import { Alert } from '../ui/Alert.tsx';
import { Badge } from '../ui/Badge.tsx';
import { surfaceById } from '../app/navigation.ts';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { Dialog } from '../ui/Dialog.tsx';
import { Input } from '../ui/Input.tsx';
import { Radio } from '../ui/Radio.tsx';
import { Glyph } from '../ui/Glyph.tsx';
import { Select } from '../ui/Select.tsx';
import { ExistingAccessCard } from './accessRules/ExistingAccess.tsx';
import { AccessGlossary } from './accessRules/AccessGlossary.tsx';
import {
  isKeyLimited,
  KEY_LIMITED_LABEL,
  kindOfId,
  newRule,
  rulesFromGrants,
  rulesFromServer,
  savePlan,
  type Person,
  type Rule,
  type World,
} from './accessRules/model.ts';
import { RemoveMemberDialog } from './RemoveMemberDialog.tsx';
import { RuleEditorDialog } from './accessRules/RuleEditorDialog.tsx';
import { MachineBadge } from './accessRules/parts.tsx';
import { RulesPanel } from './accessRules/RulesPanel.tsx';
import { WhoCan, type Question } from './accessRules/WhoCan.tsx';

/**
 * wideningEnvironment reads the environment a reauth-required grant refusal
 * names, or null when the refusal is anything else. The detail is the
 * server's own caller-safe carrier (`… then retry (env_…)`), the same token the
 * CLI's inline ceremony keys on; nothing is inferred from a status alone.
 */
function wideningEnvironment(error: unknown): string | null {
  if (!(error instanceof ApiError) || error.status !== 409 || error.detail === undefined) {
    return null;
  }
  const match = /reauthenticate over the environments this operation makes reachable, then retry \((env_[^)]+)\)/.exec(error.detail);
  return match?.[1] ?? null;
}
import {
  ruleFailureText,
  RuleSaveFailure,
  rulesListingText,
  useKeyCatalogues,
  useRuleMutations,
  useRules,
  useAccessAnswers,
} from '../api/rules.ts';
import { useOrg, useOrgTopology } from '../api/settings.ts';
import { useAuth } from '../app/AuthProvider.tsx';
import { EmailInvitations } from './EmailInvitations.tsx';
import { EmailInviteDialog } from './EmailInviteDialog.tsx';
import { InviteDialog, IssuedAuthorityDialog } from './InviteDialog.tsx';
import { OpenRegistrationPanel } from './OpenRegistration.tsx';
import { useInSystemScope } from './SystemScope.tsx';
import { CapabilityTag } from './capabilityTags.tsx';
import { Explain, Panel, SectionTabs } from './Sections.tsx';
import { SidePanel } from '../ui/SidePanel.tsx';
import { useFeedback } from './useFeedback.ts';
import { Sep } from '../ui/Sep.tsx';
import { OriginText, withoutDirectionControls } from '../ui/NamedId.tsx';
import { dotted } from './dotted.tsx';

const prototypeMode = import.meta.env.MODE === 'prototype';
const prototypeDefaultPrincipal = 'prn_44444444-4444-4444-8444-444444444444';

const prototypePrincipalNames = prototypeMode
  ? new Map([
      ['prn_11111111-1111-4111-8111-111111111111', 'alex'],
      ['prn_44444444-4444-4444-8444-444444444444', 'dana'],
      ['prn_55555555-5555-4555-8555-555555555555', 'sam'],
      ['prn_66666666-6666-4666-8666-666666666666', 'priya'],
    ])
  : null;

const projectInspectorCapabilities = [
  'reveal',
  'read',
  'publish',
  'edit',
  'manage-members',
  'audit-read',
];

const projectGrantCapabilities = [
  'read',
  'edit',
  'publish',
  'reveal',
  'reveal-history',
  'definitions-edit',
  'project-settings',
  'manage-members',
  'audit-read',
];

/**
 * Members & grants (registry surface `members`, #55 + #60; locked prototype
 * app-chrome iteration 18).
 *
 * One surface for the whole organisation, and that is a decision rather than a
 * shortcut: `listOrgGrants` answers org-, project- AND environment-scoped
 * lines in one read, and there is deliberately no `grant.list-env`, "who can
 * reach this environment" has to include the lines above it, so an
 * environment-only listing could only answer a narrower question while looking
 * like the whole one. Project settings therefore links to a filtered projection
 * of this same organisation-wide read rather than growing a second permission
 * editor.
 *
 * What the listing does NOT contain is stated on the page, not only here:
 * instance-scope grants reach this organisation by inheritance and are absent
 * by design, because revoking an instance operator from a page with no
 * authority over one is a trap.
 */
/**
 * The scope a Members surface administers (#567). `org` reads the organisation
 * from the route and the optional `?project=` projection from the query, so
 * deep links keep working; `instance` reads no route data at all.
 */
export type MembersScope = { readonly kind: 'org' } | { readonly kind: 'instance' };

export function Members({ scope }: { scope: MembersScope }) {
  const params = useParams();
  const [search] = useSearchParams();
  const instance = scope.kind === 'instance';
  const org = instance ? '' : params.org === undefined ? '' : params.org;
  const projectId = instance ? '' : search.get('project') ?? '';
  const orgQuery = useOrg(org);
  const orgGrants = useOrgGrants(org);
  const instanceGrants = useInstanceGrants(instance);
  const grants = instance ? instanceGrants : orgGrants;
  const topology = useOrgTopology(org);
  // The system organisation refuses every rule operation, whatever the caller holds.
  const systemScope = useInSystemScope(org, null);
  const systemOrg = systemScope === 'system';
  // A project rule listing admits narrowed managers independently of the
  // organisation grant listing, and returns only rules they may delegate.
  const rules = useRules(org, projectId, !instance && (projectId !== '' || grants.isSuccess));
  const ruleMutations = useRuleMutations(org);
  // A narrowed manager need not hold See. The authoritative rule listing
  // already discloses these selector IDs; reuse only those IDs when directory
  // metadata is unavailable, keeping names and protection state unknown.
  const selectorTopologyOnly = projectId !== '' && !grants.isSuccess && rules.isSuccess
    && !rules.isFetching && !topology.ready;
  const disclosedEnvironmentIDs = [...new Set((rules.data?.items ?? []).flatMap((rule) =>
    rule.where.environments.items.filter((item) => item.project === projectId).map((item) => item.environment),
  ))];
  const memberProjects: readonly ProjectNode[] = selectorTopologyOnly
    ? [{ id: projectId, name: projectId, environments: disclosedEnvironmentIDs.map((id) => ({ id, name: id, isProtected: null })) }]
    : topology.projects;
  const askable = instance
    ? []
    : projectId === ''
      ? memberProjects.map((p) => p.id)
      : memberProjects.filter((p) => p.id === projectId).map((p) => p.id);
  // Org-wide, askable is the organisation's project list as shown: the editor
  // offers "All projects" and a save sends that list (#1446).
  const orgWide = !instance && projectId === '' && !selectorTopologyOnly;
  const catalogues = useKeyCatalogues(org, askable);
  const [find, setFind] = useState('');
  // The two reference tools open in the side panel from the row above the
  // tabs, so the page itself is the member list.
  const [aside, setAside] = useState<'whocan' | 'glossary' | null>(null);
  // Kept here, not in the panel: closing it to edit a rule keeps the question.
  const [whoCanAsked, setWhoCanAsked] = useState<Partial<Question>>({ perm: 'reveal' });
  const [editing, setEditing] = useState<{ readonly before: Rule | null; readonly draft: Rule } | null>(null);
  if (rules.isError && editing !== null) setEditing(null);
  const [existingAccessKey, setExistingAccessKey] = useState<string | null>(null);
  const [editorFailure, setEditorFailure] = useState<string | null>(null);
  const auth = useAuth();
  const revoke = useRevokeGrant();
  const feedback = useFeedback(membersFailureText);
  const [modal, setModal] = useState<'none' | 'grant' | 'blast' | 'invite' | 'invite-email'>('none');
  // Reset credential (#568): a plain async call and component state, never a
  // mutation cache, so the display-once authority lives exactly as long as
  // the dialog that shows it.
  const [resetPending, setResetPending] = useState<string | null>(null);
  const [resetIssued, setResetIssued] = useSensitiveState<
    { principal: string; issued: IssuedAuthority & { username: string } } | null
  >(null);

  const orgName = orgQuery.isError ? org : orgQuery.data?.name ?? org;
  const project = memberProjects.find((candidate) => candidate.id === projectId);
  const projectName = project?.name ?? projectId;
  const scopeName = instance ? 'Instance' : projectId === '' ? orgName : projectName;
  // Instance-scope lines never name an organisation (`listInstanceGrants`
  // returns instance rows only), so no MFA-mandatory org directory read is
  // provoked here; the org name is the addressed org's.
  const names = {
    org: () => orgName,
    project: (id: string) => memberProjects.find((p) => p.id === id)?.name ?? id,
    environment: (id: string) =>
      memberProjects.flatMap((p) => p.environments).find((e) => e.id === id)?.name ?? id,
  };
  // Instance scope has exactly one option: there is nothing narrower to prefer,
  // and the modal's level-driven capability and template lists follow from it.
  const instanceOption: ScopeOption = {
    value: scopeValue({ kind: 'instance' }),
    label: 'This instance (every organisation)',
    scope: { kind: 'instance' },
    level: 'instance',
    group: 'Instance',
    isProtected: null,
  };
  const allOptions = instance
    ? [instanceOption]
    : scopeOptions(orgQuery.data?.id ?? org, orgName, memberProjects);
  // No topology gates an instance grant: the scope is the whole instance.
  const topologyReady = instance || topology.ready || selectorTopologyOnly;
  const topologyPending = !instance && !selectorTopologyOnly && topology.isPending;
  const topologyError = !instance && !selectorTopologyOnly && topology.isError;
  const projectOptions = projectId === ''
    ? []
    : allOptions.filter((option) =>
        (option.scope.kind === 'project' || option.scope.kind === 'environment') &&
        option.scope.project === projectId,
      );
  const inspectOptions = instance
    ? allOptions
    : projectId === ''
    ? prototypeMode
      ? prototypeProjectOptions(allOptions, names, ['production', 'staging', 'project', 'org'])
      : allOptions
    : prototypeMode
      ? prototypeProjectOptions(projectOptions, names, ['production', 'staging', 'project'])
      : projectOptions;
  const grantOptions = instance
    ? allOptions
    : projectId === ''
    ? allOptions
    : prototypeMode
      ? prototypeProjectOptions(
          [...projectOptions, ...allOptions.filter((option) => option.scope.kind === 'org')],
          names,
          ['staging', 'production', 'project', 'org'],
        )
      : [...projectOptions, ...allOptions.filter((option) => option.scope.kind === 'org')];
  // A refused listing blanks everything derived from it: react-query keeps the
  // last successful page in `data` across a failed refetch, and a manager whose
  // second factor has lapsed must not keep seeing (or acting on) rows the
  // server just declined to show.
  const lines = grants.isError ? [] : (grants.data?.items ?? []);
  const visibleLines = projectId === ''
    ? lines
    : lines.filter((grant) => {
        const scope = scopeOf(grant);
        return scope.kind !== 'instance' && scope.kind !== 'org' && scope.project === projectId;
      });
  const rows = membershipRows(visibleLines, names);
  const existingAccess = rows.find((row) => row.key === existingAccessKey) ?? null;
  const me = auth.identity?.principal.id ?? '';
  const ruleItems = rules.isError ? [] : (rules.data?.items ?? []);
  const listingsRevision = `${rules.dataUpdatedAt}:${grants.dataUpdatedAt}`;
  const memberName = (id: string) =>
    lines.find((line) => line.principal_id === id)?.principal_name ??
    ruleItems.find((rule) => rule.principal_id === id)?.principal_name ??
    principalLabel(id, lines);
  const nameBesideId = (id: string) => (memberName(id) === id ? id : `\u2068${withoutDirectionControls(memberName(id))}\u2069 (${id})`);
  const principals = [...new Set([...lines.map((line) => line.principal_id), ...ruleItems.map((rule) => rule.principal_id)])];
  // The rules and the grants as one model: grants join the evaluation as rules
  // with no key limits, so Who can...? answers over both.
  const world: World = {
    people: principals.map((id): Person => ({ id, kind: kindOfId(id), name: memberName(id) })),
    projects: memberProjects.map((p) => ({
      id: p.id,
      name: p.name,
      envs: p.environments.map((e) => ({ id: e.id, name: e.name, protected: e.isProtected })),
      keys: catalogues.keys.get(p.id) ?? null,
    })),
    rules: [...rulesFromServer(ruleItems), ...rulesFromGrants(lines)],
  };
  // Search (DESIGN.md review rule 14) narrows the grant lines and the rules by member.
  const needle = find.trim().toLocaleLowerCase();
  const matchesFind = (id: string) =>
    needle === '' || id.toLocaleLowerCase().includes(needle) || memberName(id).toLocaleLowerCase().includes(needle);
  const rulePeople = world.people.filter(
    (person) =>
      matchesFind(person.id) &&
      (projectId === '' ||
        visibleLines.some((line) => line.principal_id === person.id) ||
        ruleItems.some((rule) => rule.principal_id === person.id)),
  );
  const rulesPanelVisible = !instance && (projectId !== '' || grants.isSuccess);
  const scopedRulesOnly = projectId !== '' && !grants.isSuccess && rules.isSuccess;
  const canEditRules = rulesPanelVisible && rules.isSuccess && !rules.isFetching && topologyReady
    && !ruleMutations.save.isPending && !ruleMutations.remove.isPending;
  // The prototype's compact project presentation never applies at instance
  // scope: there is no project to be compact about.
  const compactPresentation = projectId !== '' || (prototypeMode && !instance);
  // `manage-members` is MFA-mandatory at every scope, so a 403 here is the
  // second-factor refusal and nothing else (grantFailureText documents the pin);
  // a 404 is the uniform nonexistent shape: no manage-members, or no such scope.
  const secondFactorRefused =
    grants.error instanceof ApiError && grants.error.status === 403;
  const nondisclosed = grants.error instanceof ApiError && grants.error.status === 404;
  // Either refusal leaves nothing to grant, invite or reset from here, so those
  // actions are absent rather than dead; the second-factor case keeps its
  // recovery path (the step-up banner) in the sentence above the list.
  const noManageMembers = secondFactorRefused || nondisclosed;
  const registrationVisible = projectId === '' && grants.isSuccess && !noManageMembers;

  const [draft, setDraft] = useState<GrantDraft>({
    principal: '',
    capabilities: [],
    template: '',
    mode: 'capabilities',
    scope: '',
  });

  // The safe default is computed from the topology, so it can only settle once
  // the environments, and their protection, have actually been read.
  // Instance scope has one option and nothing narrower to prefer, so it IS the
  // safe default; everywhere else the narrowest confirmed-unprotected
  // environment wins, or nothing does ('').
  const safeGrantScope =
    grantOptions.length === 0 ? '' : instance ? instanceOption.value : defaultScopeValue(grantOptions);
  // The grant modal's scope defaults to the safe topology-derived option, but
  // only once the topology has been read (a premature default is exactly what
  // the guard prevented). A user's explicit pick — the raw draft.scope — always
  // wins; the raw draft stays untouched so clearing it falls back to the
  // default again, as the old effect did on re-fire.
  const effectiveScope = draft.scope || (topologyReady ? safeGrantScope : '');

  const onRevoke = (grant: Grant) => {
    feedback.clear();
    revoke.mutate(
      { grant },
      {
        onSuccess: async () => {
          const refreshed = await grants.refetch();
          if (refreshed.data === undefined || refreshed.isError) {
            feedback.ok(
              `The revoke was accepted, but the membership listing could not be refreshed. Reload before deciding whether ${grant.capability} remains effective.`,
            );
            return;
          }
          const address = scopeValue(scopeOf(grant));
          const survivor = refreshed.data.items.find(
            (candidate) =>
              candidate.principal_id === grant.principal_id &&
              candidate.capability === grant.capability &&
              scopeValue(scopeOf(candidate)) === address,
          );
          feedback.ok(revokeOutcomeText(grant, survivor, names, nameBesideId));
        },
        onError: (error) => feedback.report(new GrantRefusal(error, {
          operation: 'revoke',
          scope: scopeOf(grant).kind,
        })),
      },
    );
  };

  const openEditor = (before: Rule | null, member = '') => {
    feedback.clear();
    setEditorFailure(null);
    setEditing({ before, draft: before ?? newRule(member) });
  };

  const [removing, setRemoving] = useState<{ readonly route: string; readonly org: string; readonly orgName: string; readonly id: string; readonly name: string } | null>(null);
  // This page stays mounted when only the organisation changes: a removal asked in one must never reach another.
  if (removing !== null && removing.route !== org) setRemoving(null);

  const onReset = async (principal: string) => {
    feedback.clear();
    setResetPending(principal);
    try {
      const issued = await resetCredential(principal);
      setResetIssued({ principal, issued });
    } catch (error) {
      feedback.report(new ResetRefusal(error));
    } finally {
      setResetPending(null);
    }
  };

  return (
    <div className="page page--chrome page--members">
      <h1>Members<Sep />{scopeName}</h1>
      <p className="page__lede">
        Each card gives a member permissions on projects, environments and keys. Access adds up
        across cards; an except narrows only its own rule.
      </p>

      {rulesPanelVisible ? (
        <div className="actions">
          <Button type="button" readOnlySafe onClick={() => setAside('whocan')}>
            Who can reach one key?
          </Button>
          <Button type="button" readOnlySafe onClick={() => setAside('glossary')}>
            Glossary
          </Button>
        </div>
      ) : null}

      {secondFactorRefused ? (
        <Alert>
          {instance ? 'Instance grants' : 'Managing members'} require{instance ? '' : 's'} a second
          factor. Present your authenticator code or passkey in the banner above, then reload.
        </Alert>
      ) : nondisclosed ? (
        <p role="status">
          {instance
            ? 'Instance grants are not disclosed to this session.'
            : projectId !== ''
              ? 'Scope-wide access is not disclosed to this session. The project rule list shows only access you may delegate.'
              : 'You hold no manage-members here: this list shows only what you are allowed to see.'}
        </p>
      ) : grants.isError ? (
        <Alert>{membershipFailureText(grants.error)}</Alert>
      ) : null}
      {!instance && orgQuery.isError && !selectorTopologyOnly ? (
        <Alert>The organisation could not be read. Reload before managing its grants.</Alert>
      ) : null}
      {feedback.failure !== null ? <Alert>{feedback.failure}</Alert> : null}
      {feedback.done !== null ? <Alert tone="done">{feedback.done}</Alert> : null}

      <SectionTabs
        label="Members sections"
        idPrefix="members"
        sections={[
          { id: 'members-list', label: 'Members', anchors: ['members-rules'], content: (
            <>
              <div className="access-filter">
                <Input
                  label="Find a member"
                  type="search"
                  hint="By name or id."
                  value={find}
                  onChange={(event) => setFind(event.target.value)}
                />
              </div>
              <Panel id="members-list" title="Members">
                {selectorTopologyOnly ? <p role="status">Project and environment IDs come from the disclosed rules. Names and protection settings are unavailable without See; existing selectors can still be edited.</p> : null}
                {instance ? (
                  <p>
                    Every grant written at instance scope. These inherit downward into every organisation;
                    each origin and its subject remain visible so incident provenance is not reduced to a
                    colour.
                  </p>
                ) : null}
                {!instance && projectId === '' ? (
                  <p className="visually-hidden">
                    Every grant line scoped inside {orgName}. Instance-scope grants reach this organisation
                    by inheritance and are deliberately absent: this page has no authority over an instance
                    administrator, so it does not offer to revoke one.
                  </p>
                ) : null}

                {noManageMembers || !grants.isSuccess || grants.isFetching ? null : (
                <div className="actions">
                  {topologyPending ? (
                    <p role="status">Loading the complete organisation topology before a new grant can open…</p>
                  ) : topologyError ? (
                    <Alert>The organisation topology could not be read completely. Reload before granting anything.</Alert>
                  ) : null}
                  <Button
                    type="button"
                    variant="primary"
                    disabled={!topologyReady}
                    onClick={() => {
                      feedback.clear();
                      setDraft(freshDraft(
                        grantOptions,
                        projectId !== '' && prototypeMode ? prototypeDefaultPrincipal : '',
                      ));
                      setModal('grant');
                    }}
                  >
                    Add access
                  </Button>
                  {/* Invite (#568) lives at organisation and instance scope only: a
                      project has no accounts of its own, and the org page is one
                      click up from the project projection. */}
                  {projectId === '' ? (
                    <Button
                      type="button"
                      onClick={() => {
                        feedback.clear();
                        setModal('invite');
                      }}
                    >
                      Invite
                    </Button>
                  ) : null}
                  {/* Email invitation of an existing account (#1207): organisation scope only. */}
                  {projectId === '' && !instance ? (
                    <Button
                      type="button"
                      onClick={() => {
                        feedback.clear();
                        setModal('invite-email');
                      }}
                    >
                      Invite by email
                    </Button>
                  ) : null}
                </div>
                )}

                {!instance && projectId === '' && !noManageMembers && grants.isSuccess ? (
                  <EmailInvitations
                    org={orgQuery.data?.id ?? org}
                    invitedByName={(principal) => (principal === me ? 'you' : principalLabel(principal, lines))}
                    onRevoked={(email) => feedback.ok(`Revoked the pending invitation for ${email}.`)}
                  />
                ) : null}

                {grants.isPending ? <p role="status">Loading members…</p> : null}

                {grants.isSuccess || rulesPanelVisible ? (
                  <div id="members-rules">
                    {rulesPanelVisible && rules.isError ? <Alert>{rulesListingText(rules.error, systemOrg)}</Alert> : null}
                    {rulesPanelVisible && !rules.isSuccess && !rules.isError ? <p role="status">Loading access rules…</p> : null}
                    {rulePeople.length === 0 ? (
                      grants.isSuccess || rules.isSuccess ? <p role="status">{needle === '' ? scopedRulesOnly ? 'No delegable rules are disclosed here.' : 'No members with access here yet.' : `No member matches “${find.trim()}”.`}</p> : null
                    ) : (
                      <RulesPanel
                        world={world}
                        people={rulePeople}
                        you={me}
                        canEdit={canEditRules}
                        showReach={!selectorTopologyOnly}
                        onEdit={(rule) => openEditor(rule)}
                        onAdd={(person) => openEditor(null, person)}
                        existingAccess={(person) => rows.filter((row) => row.principal === person).map((row) => (
                          <ExistingAccessCard
                            person={memberName}
                            key={row.key}
                            access={row}
                            names={names}
                            revoking={revoke.isPending && row.grants.some((grant) => grant.id === revoke.variables?.grant.id)
                              ? revoke.variables?.grant.capability : undefined}
                            protectedScope={row.grants.some((grant) => {
                              const scope = scopeOf(grant);
                              return scope.kind === 'environment' && memberProjects.some((p) => p.environments.some(
                                (env) => env.id === scope.environment && env.isProtected === true,
                              ));
                            })}
                            onEdit={grants.isFetching || revoke.isPending ? undefined : () => {
                              feedback.clear();
                              setExistingAccessKey(row.key);
                            }}
                          />
                        ))}
                        personActions={!grants.isSuccess || grants.isFetching ? undefined : (person) => (
                          <>
                            {/* The grant first, the credential reset under it. */}
                            <Button type="button" variant="quiet" disabled={!topologyReady || grants.isFetching} onClick={() => {
                              feedback.clear();
                              setDraft(freshDraft(grantOptions, person.id));
                              setModal('grant');
                            }}>
                              Add scope-wide access<span className="visually-hidden"> for {person.name}</span>
                            </Button>
                            {!compactPresentation && person.kind === 'person' && person.id !== me && grants.data.can_reset_credential !== false ? (
                              <Button
                                type="button"
                                variant="quiet"
                                disabled={resetPending !== null}
                                aria-busy={resetPending === person.id ? true : undefined}
                                aria-label={`Reset credential for ${person.name}`}
                                onClick={() => void onReset(person.id)}
                              >
                                {resetPending === person.id ? 'Resetting…' : 'Reset credential'}
                              </Button>
                            ) : null}
                            {/* Membership is an organisation fact: the project and instance pages never offer it. */}
                            {!instance && projectId === '' && person.kind === 'person' ? (
                              <Button type="button" variant="quiet" aria-label={`Remove member ${person.name}`} onClick={() => {
                                feedback.clear();
                                setRemoving({ route: org, org: orgQuery.data?.id ?? org, orgName, id: person.id, name: person.name });
                              }}>
                                Remove member
                              </Button>
                            ) : null}
                            {projectId !== '' && person.kind === 'person' ? (
                              <Link
                                className="btn btn--quiet"
                                to={`${generatePath(surfaceById('offboarding-report').path, { org, project: projectId })}?member=${encodeURIComponent(person.id)}`}
                              >
                                Offboarding report<span className="visually-hidden"> for {person.name}</span>
                              </Link>
                            ) : null}
                          </>
                        )}
                      />
                    )}
                  </div>
                ) : null}


              </Panel>
            </>
          ) },
          { id: 'members-inspect', label: 'Who can…?', content: (open) => (
            <Inspect
              open={open}
              options={inspectOptions}
              grants={lines}
              names={names}
              // Until the system scope is known, the tab cannot tell whether to ask the server.
              grantsPending={grants.isPending || systemScope === 'pending'}
              grantsSucceeded={grants.isSuccess && systemScope !== 'pending'}
              systemOrg={systemOrg}
              projectContext={compactPresentation}
              level={instance ? 'instance' : 'org'}
              org={org}
              projects={memberProjects}
              revision={listingsRevision}
            />
          ) },
          /* Open registration (#606, #579 d10): beside invite, at organisation
             and instance scope only (a project has no sign-up of its own), and
             only for a caller the membership listing admitted. */
          registrationVisible && { id: 'members-registration', label: 'Open registration', content: (
            <OpenRegistrationPanel
              scope={instance ? { kind: 'instance' } : { kind: 'org', org: orgQuery.data?.id ?? org }}
              scopeName={scopeName}
              origin={instanceOrigin()}
              authorityName={(principal) =>
                principal === '' ? 'no one' : principal === me ? 'you' : principalLabel(principal, lines)}
              onChanged={(text) => {
                feedback.clear();
                feedback.ok(text);
              }}
            />
          ) },
        ]}
      />

      {rulesPanelVisible && aside === 'whocan' ? (
        <SidePanel title="Who can reach one key?" onClose={() => setAside(null)}>
          <div id="members-whocan" className="members__aside">
            <p>
              The server answers over grants and access rules. Grants reach every key of their
              scope; a rule can leave keys, folders or environments out.
            </p>
            {scopedRulesOnly ? (
              <p role="status">This list contains only rules inside your delegated access. Scope-wide grants and other rules are not disclosed, so it cannot answer who has access across the project.</p>
            ) : rules.isError ? (
              <Alert>{rulesListingText(rules.error, systemOrg)}</Alert>
            ) : !rules.isSuccess || !topologyReady || catalogues.isPending ? (
              <p role="status">Loading the grants, rules, topology and key names before answering…</p>
            ) : (
              <WhoCan
                org={org}
                revision={listingsRevision}
                world={world}
                projects={askable}
                asked={whoCanAsked}
                onAsk={setWhoCanAsked}
                onEditRule={canEditRules ? (rule) => openEditor(rule) : undefined}
              />
            )}
          </div>
        </SidePanel>
      ) : null}

      {rulesPanelVisible && aside === 'glossary' ? (
        <SidePanel title="Glossary" onClose={() => setAside(null)}>
          <AccessGlossary />
        </SidePanel>
      ) : null}

      {existingAccess === null || !grants.isSuccess || grants.isFetching ? null : (
        <Dialog
          title={`Edit access for ${memberName(existingAccess.principal)}`}
          lede={`Permissions on ${existingAccess.scopeLabel}. Removing a permission applies immediately, and they may have to sign in again; other origins may keep it effective.`}
          onCancel={(event) => { event.preventDefault(); setExistingAccessKey(null); }}
          actions={
            <>
              <Button type="button" onClick={() => setExistingAccessKey(null)}>Close</Button>
              <Button type="button" disabled={!topologyReady} onClick={() => {
                const first = existingAccess.grants[0];
                if (first === undefined) return;
                setDraft({ ...freshDraft(grantOptions, existingAccess.principal), scope: scopeValue(scopeOf(first)) });
                setExistingAccessKey(null);
                setModal('grant');
              }}>Add permissions</Button>
            </>
          }
        >
          <ul className="capabilities">
            {existingAccess.grants.map((grant) => (
              <li key={grant.id} className="capability">
                <CapabilityTag id={grant.capability} />
                {grant.origins.map((origin) => (
                  <Badge mono key={`${origin.kind}:${origin.subject}`}>
                    <OriginText kind={origin.kind} subject={origin.subject} name={memberName(origin.subject)} />
                  </Badge>
                ))}
                <Button type="button" variant="quiet" disabled={revoke.isPending}
                  aria-label={`Revoke ${grant.capability} on ${existingAccess.scopeLabel} for ${memberName(existingAccess.principal)}`}
                  onClick={() => { setExistingAccessKey(null); onRevoke(grant); }}>
                  Revoke
                </Button>
              </li>
            ))}
          </ul>
        </Dialog>
      )}

      {editing === null || !rules.isSuccess || rules.isFetching ? null : (
        <RuleEditorDialog
          world={world}
          rule={editing.draft}
          showReach={!selectorTopologyOnly}
          topologyOnly={selectorTopologyOnly}
          projects={askable}
          allProjects={orgWide}
          busy={ruleMutations.save.isPending || ruleMutations.remove.isPending}
          failure={editorFailure}
          onCancel={() => setEditing(null)}
          onRemove={(rule) => {
            setEditorFailure(null);
            ruleMutations.remove.mutate(rule, {
              onSuccess: () => {
                setEditing(null);
                feedback.ok(`Removed the rule from ${memberName(rule.member)}. The change applies immediately; they may have to sign in again.`);
              },
              onError: (error) => {
                setEditing(null);
                feedback.report(new RuleRefusal(error));
              },
            });
          }}
          onSave={(draft) => {
            setEditorFailure(null);
            const before = editing.before;
            const revokes = savePlan(before, draft).revoke.length > 0;
            ruleMutations.save.mutate(
              { before, draft, orgProjects: orgWide ? askable : [] },
              {
                onSuccess: () => {
                  setEditing(null);
                  feedback.ok(
                    `${before === null ? 'Added a rule for' : 'Saved the rule of'} ${memberName(draft.member)}.${revokes ? ' The change applies immediately; they may have to sign in again.' : ''}`,
                  );
                },
                onError: (error) => {
                  // An atomic change can commit before its response is lost.
                  // Never retry the old IDs or draft; reopen the refreshed listing.
                  if (error instanceof RuleSaveFailure) {
                    setEditing(null);
                    feedback.report(new RuleRefusal(error));
                    return;
                  }
                  setEditorFailure(ruleFailureText(error));
                },
              },
            );
          }}
        />
      )}

      {removing === null ? null : (
        <RemoveMemberDialog
          org={removing.org}
          orgName={removing.orgName}
          member={removing}
          self={removing.id === me}
          onClose={(done) => {
            setRemoving(null);
            if (done) feedback.ok(`Removed ${removing.name} from ${removing.orgName}.`);
          }}
        />
      )}

      {modal === 'invite' ? (
        <InviteDialog
          scope={instance ? { kind: 'instance' } : { kind: 'org', org: orgQuery.data?.id ?? org }}
          scopeName={scopeName}
          origin={instanceOrigin()}
          onDone={(text) => {
            feedback.ok(text);
            setModal('none');
            void grants.refetch();
          }}
          onCancel={() => setModal('none')}
        />
      ) : null}
      {modal === 'invite-email' ? (
        <EmailInviteDialog
          // Keyed by the organisation so a draft typed for one is never submitted to another.
          key={orgQuery.data?.id ?? org}
          org={orgQuery.data?.id ?? org}
          scopeName={scopeName}
          onDone={() => setModal('none')}
          onCancel={() => setModal('none')}
        />
      ) : null}
      {resetIssued === null ? null : (
        <IssuedAuthorityDialog
          title={`Credential reset for ${principalLabel(resetIssued.principal, lines)}`}
          lede="Their sessions are revoked. Hand this authority to them out of band; it is shown once and only ever establishes a new password."
          username={resetIssued.issued.username}
          principalId={resetIssued.principal}
          issued={resetIssued.issued}
          origin={instanceOrigin()}
          onClose={() => {
            feedback.ok(
              `Reset the credential for ${principalLabel(resetIssued.principal, lines)}. The authority was shown once.`,
            );
            setResetIssued(null);
          }}
        />
      )}
      {modal === 'none' || modal === 'invite' || modal === 'invite-email' ? null : (
        <GrantModal
          orgName={scopeName}
          options={grantOptions}
          projectContext={compactPresentation}
          draft={draft}
          effectiveScope={effectiveScope}
          stage={modal}
          projects={memberProjects}
          topologyReady={topologyReady}
          topologyPending={topologyPending}
          topologyError={topologyError}
          known={[...new Set(lines.map((line) => line.principal_id))]}
          principalName={(id) => principalLabel(id, lines)}
          onDraft={setDraft}
          onStage={setModal}
          onDone={(text) => {
            feedback.ok(text);
            setModal('none');
          }}
        />
      )}
    </div>
  );
}

// --- who can …? -------------------------------------------------------------

function Inspect({
  open,
  options,
  grants,
  names,
  grantsPending,
  grantsSucceeded,
  systemOrg,
  projectContext,
  level,
  org,
  projects,
  revision,
}: {
  /** Whether this tab is the one shown. */
  open: boolean;
  options: readonly ScopeOption[];
  grants: readonly Grant[];
  names: Names;
  grantsPending: boolean;
  grantsSucceeded: boolean;
  /** The server refuses `rule.resolve` there and access rules do not apply. */
  systemOrg: boolean;
  projectContext: boolean;
  level: 'org' | 'instance';
  org: string;
  projects: readonly ProjectNode[];
  revision: string;
}) {
  const capabilityId = useId();
  const scopeId = useId();
  const [capability, setCapability] = useState('reveal');
  const [scope, setScope] = useState('');

  const fallback = projectContext
    ? options.find((option) => option.isProtected === true) ?? options[0]
    : options[0];
  const chosen = optionByValue(options, scope) ?? fallback;
  const answer = chosen === undefined ? [] : whoCan(grants, capability, chosen.scope);
  // A permission a rule can carry, on a project or environment: rules may give
  // it, so the server answers (`rule.resolve`), one environment at a time.
  const rulePerm = zRuleCapability.safeParse(capability);
  const target = level === 'org' && !systemOrg && rulePerm.success && (chosen?.scope.kind === 'project' || chosen?.scope.kind === 'environment') ? chosen.scope : undefined;
  const environments = target === undefined
    ? []
    : target.kind === 'environment'
      ? [target.environment]
      : (projects.find((p) => p.id === target.project)?.environments.map((e) => e.id) ?? []);
  // Every answer is an audited membership read: ask only while this tab is shown.
  const resolved = useAccessAnswers(org, target?.project ?? '', open && grantsSucceeded ? environments : [], rulePerm.data ?? 'read', '', revision);
  const capabilityOptions = projectContext
    ? projectInspectorCapabilities.flatMap((id) =>
        capabilitiesAt('org').filter((atom) => atom.id === id),
      )
    : capabilitiesAt(level);

  return (
    <Panel id="members-inspect" title="Who can…?">
      {projectContext ? null : level === 'instance' ? (
        <p>
          Answered by inspection over the instance-scope access cards above. Grants inherit downward, so
          every line here reaches every organisation, project and environment.
        </p>
      ) : systemOrg ? (
        <p>
          Answered by inspection over the access cards above, including the ones ABOVE the scope you pick.
        </p>
      ) : (
        <p>
          On a project or environment the server answers over grants and access rules. Grants ABOVE
          the scope you pick count too: an organisation-scoped grant answers for every environment in
          it.
        </p>
      )}
      <div className="inspect">
        <div className="field">
          <label htmlFor={capabilityId}>Capability</label>
          <select
            id={capabilityId}
            value={capability}
            onChange={(event) => setCapability(event.target.value)}
          >
            {capabilityOptions.map((atom) => (
              <option key={atom.id} value={atom.id}>
                {atom.id}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor={scopeId}>{projectContext ? 'On scope' : 'On'}</label>
          <select
            id={scopeId}
            value={chosen === undefined ? '' : chosen.value}
            onChange={(e) => setScope(e.target.value)}
          >
            {options.map((option) => (
              <option key={option.value} value={option.value}>
                {projectContext ? compactScopeLabel(option) : option.label}
              </option>
            ))}
          </select>
        </div>
      </div>
      {!grantsSucceeded ? (
        grantsPending ? (
          <p className="inspect__answer" role="status">
            Loading grants before answering who can reach this scope…
          </p>
        ) : null
      ) : chosen !== undefined && resolved.length > 0 ? (
        <ResolvedAnswer
          answers={resolved}
          capability={capability}
          environments={environments}
          environmentText={(environment) => {
            const option = options.find((o) => o.scope.kind === 'environment' && o.scope.environment === environment);
            if (option === undefined) return names.environment(environment);
            return projectContext ? dotted(compactScopeLabel(option)) : option.label;
          }}
          grants={grants}
          names={names}
        />
      ) : (
        <p className="inspect__answer" role="status">
          {chosen === undefined ? (
            'This organisation holds no scope to inspect yet.'
          ) : projectContext && answer.length !== 0 ? (
            <>
              <strong className="mono">{capability}</strong> on{' '}
              <strong className="mono">{dotted(compactScopeLabel(chosen))}</strong> →{' '}
              {answer.map((grant, index) => (
                <span key={grant.id}>
                  {index === 0 ? null : ', '}
                  <strong>{principalLabel(grant.principal_id, grants)}</strong>{' '}
                  <span className="chrome-meta">
                    (via {dotted(compactGrantScopeLabel([grant], grantScopeLabel(grant, names), names))})
                  </span>
                </span>
              ))}
            </>
          ) : projectContext ? (
            <>
              <strong className="mono">{capability}</strong> on{' '}
              <strong className="mono">{dotted(compactScopeLabel(chosen))}</strong> →{' '}
              <strong>nobody</strong>
            </>
          ) : answer.length === 0 && level === 'instance' ? (
          <>
            <strong>Nobody</strong> holds <span className="mono">{capability}</span> at instance
            scope.
          </>
        ) : answer.length === 0 ? (
          <>
            <strong>Nobody</strong> holds <span className="mono">{capability}</span> on{' '}
            {chosen.label} through a grant inside this organisation. An instance-scope holder would
            not appear here.
          </>
        ) : (
          <>
            <strong>{answer.length}</strong> grant {answer.length === 1 ? 'line' : 'lines'} give{' '}
            <span className="mono">{capability}</span> on {chosen.label}:{' '}
            {answer
              .map((grant) => `${principalLabel(grant.principal_id, grants)} (via ${grantScopeLabel(grant, names)})`)
              .join(', ')}
            .
          </>
        )}
        </p>
      )}
      {grantsSucceeded && target !== undefined && environments.length === 0 ? (
        <p className="chrome-meta">Access rules are not counted: this project has no environment to ask about yet.</p>
      ) : null}
    </Panel>
  );
}

/**
 * The server's answer per environment of the scope asked about: who holds the
 * permission, who has a folder- or key-limited rule, and who has Reveal without
 * See. Each environment is its own `rule.resolve` read with no shared policy
 * revision, so the answers are never joined into a project-wide one (#1912).
 */
function ResolvedAnswer({
  answers,
  capability,
  environments,
  environmentText,
  grants,
  names,
}: {
  answers: ReturnType<typeof useAccessAnswers>;
  capability: string;
  /** The environment each answer was asked about, in the same order. */
  environments: readonly string[];
  environmentText: (environment: string) => ReactNode;
  grants: readonly Grant[];
  names: Names;
}) {
  type Holder = NonNullable<(typeof answers)[number]['data']>['can'][number];
  const name = (h: Holder) => (
    <>
      {h.principal_name ?? principalLabel(h.principal_id, grants)}
      {h.kind === 'machine' ? <> <MachineBadge /></> : null}
    </>
  );
  const named = (holders: readonly Holder[]) =>
    holders.map((holder, index) => (
      <Fragment key={holder.principal_id}>
        {index === 0 ? null : ', '}
        {name(holder)}
      </Fragment>
    ));
  const via = (h: Holder) =>
    [...new Set([...h.grants.map((scope) => grantScopeLabel({ scope }, names)), ...(h.rules.length === 0 ? [] : ['an access rule'])])].join(', ');
  const line = (environment: string, query: (typeof answers)[number]) => {
    const question = (
      <>
        <strong className="mono">{capability}</strong> on <strong className="mono">{environmentText(environment)}</strong> →{' '}
      </>
    );
    // Plain text, not Alert: the surrounding status region announces it.
    if (query.isError) {
      return (
        <p className="inspect__answer">
          <Glyph name="alert" className="alert__glyph" /> {names.environment(environment)}: {membersFailureText(query.error)}
        </p>
      );
    }
    const answer = query.data;
    if (answer === undefined) return <p className="inspect__answer">{question}Asking the server who can…</p>;
    const limited = answer.excepted.filter(isKeyLimited);
    return (
      <>
        <p className="inspect__answer">
          {question}
          {answer.can.length === 0 ? (
            <>
              <strong>nobody</strong> through a grant or access rule inside this organisation. An
              instance-scope holder would not appear here.
            </>
          ) : (
            answer.can.map((holder, index) => {
              const sources = via(holder);
              return (
                <Fragment key={holder.principal_id}>
                  {index === 0 ? null : ', '}
                  <strong>{name(holder)}</strong>
                  {sources === '' ? null : <> <span className="chrome-meta">(via {sources})</span></>}
                </Fragment>
              );
            })
          )}
        </p>
        {limited.length === 0 ? null : (
          <p className="chrome-meta">
            {KEY_LIMITED_LABEL} in {names.environment(environment)}: {named(limited)}. Use Who can reach one key?
          </p>
        )}
        {answer.needs_see.length === 0 ? null : (
          <p className="chrome-meta">
            Has {capability} without See in {names.environment(environment)}, so cannot show a value there:{' '}
            {named(answer.needs_see)}.
          </p>
        )}
      </>
    );
  };
  return (
    <div role="status">
      {environments.length > 1 ? (
        <p className="chrome-meta">Each environment was asked separately, so this is not one view of the whole project.</p>
      ) : null}
      {environments.map((environment, index) => {
        const query = answers[index];
        return query === undefined ? null : (
          <div key={environment} role="group" aria-label={names.environment(environment)}>
            {line(environment, query)}
          </div>
        );
      })}
    </div>
  );
}

function compactScopeLabel(option: ScopeOption): string {
  if (option.scope.kind === 'environment') {
    return `env · ${option.label.replace(/ \((?:protected|protection unreadable)\)$/, '')}`;
  }
  if (option.scope.kind === 'project') {
    return `project · ${option.label.replace(/ \(every environment\)$/, '')}`;
  }
  return option.label;
}

function compactGrantOptionLabel(option: ScopeOption, orgName: string): string {
  if (option.scope.kind === 'org') return `org · ${orgName}`;
  return compactScopeLabel(option);
}

function prototypeProjectOptions(
  options: readonly ScopeOption[],
  names: Names,
  order: readonly ('production' | 'staging' | 'project' | 'org')[],
): readonly ScopeOption[] {
  const key = (option: ScopeOption) => {
    if (option.scope.kind === 'environment') return names.environment(option.scope.environment);
    return option.scope.kind;
  };
  return order.flatMap((name) => options.filter((option) => key(option) === name));
}

function compactGrantScopeLabel(
  grants: readonly Grant[],
  fallback: string,
  names: Names,
): string {
  const grant = grants[0];
  if (grant === undefined) return fallback;
  const scope = scopeOf(grant);
  if (scope.kind === 'environment') return `env · ${names.environment(scope.environment)}`;
  if (scope.kind === 'project') return `project · ${names.project(scope.project)}`;
  if (scope.kind === 'org') return `org · ${names.org(scope.org)}`;
  return fallback;
}

/**
 * ResetRefusal carries a reset failure through the page's one feedback slot,
 * which voices grant refusals; the wrapper is what lets `grantFailureText`
 * hand the sentence to `resetFailureText` instead.
 */
class ResetRefusal extends Error {
  constructor(cause: unknown) {
    super(resetFailureText(cause), { cause });
    this.name = 'ResetRefusal';
  }
}

/** RuleRefusal carries a rule save that half-landed through the same feedback slot. */
class RuleRefusal extends Error {
  constructor(cause: unknown) {
    super(ruleFailureText(cause), { cause });
    this.name = 'RuleRefusal';
  }
}

class GrantRefusal extends Error {
  constructor(cause: unknown, context: GrantFailureContext) {
    super(grantFailureText(cause, context), { cause });
    this.name = 'GrantRefusal';
  }
}

function membersFailureText(error: unknown): string {
  return error instanceof ResetRefusal || error instanceof RuleRefusal || error instanceof GrantRefusal ? error.message : grantFailureText(error);
}

function principalLabel(principal: string, grants: readonly Grant[]): string {
  return grants.find((grant) => grant.principal_id === principal)?.principal_name
    ?? prototypePrincipalNames?.get(principal) ?? principal;
}

// --- the grant modal --------------------------------------------------------

type GrantDraft = {
  principal: string;
  capabilities: string[];
  template: string;
  mode: 'capabilities' | 'template';
  scope: string;
};

function freshDraft(options: readonly ScopeOption[], principal = ''): GrantDraft {
  return {
    principal,
    capabilities: [],
    template: '',
    mode: 'capabilities',
    scope: defaultScopeValue(options),
  };
}

/**
 * GrantModal is the composition and its org-scope warning, in one component so
 * that "back, change scope" PRESERVES what was composed.
 *
 * That was iteration 13's fix and it is not cosmetic: a warning that threw the
 * composition away would train people to click through it, which is the exact
 * opposite of what a blast-radius warning is for.
 */
export function GrantModal({
  orgName,
  options,
  draft,
  effectiveScope,
  stage,
  projects,
  topologyReady,
  topologyPending,
  topologyError,
  known,
  principalName,
  onDraft,
  onStage,
  onDone,
  projectContext,
}: {
  orgName: string;
  options: readonly ScopeOption[];
  draft: GrantDraft;
  /** The parent's topology-defaulted scope: raw draft.scope, else the safe default once ready. */
  effectiveScope: string;
  stage: 'grant' | 'blast';
  projects: ReturnType<typeof useOrgTopology>['projects'];
  topologyReady: boolean;
  topologyPending: boolean;
  topologyError: boolean;
  known: readonly string[];
  principalName: (id: string) => string;
  onDraft: (draft: GrantDraft) => void;
  onStage: (stage: 'none' | 'grant' | 'blast') => void;
  onDone: (text: string) => void;
  projectContext: boolean;
}) {
  const [failure, setFailure] = useState<string | null>(null);
  const create = useCreateGrants();
  const applyTemplate = useApplyTemplate();
  const principalId = useId();
  const [enterPrincipalId, setEnterPrincipalId] = useState(false);
  const [workflowPending, setWorkflowPending] = useState(false);
  const workflow = useCeremonyTask([orgName, effectiveScope, draft.principal, draft.mode, draft.template, ...draft.capabilities]);
  useResetOnChange(workflow.scopeKey, () => setWorkflowPending(false));

  const chosen = optionByValue(options, effectiveScope);
  const atoms = projectContext && prototypeMode
    ? projectGrantCapabilities.flatMap((id) =>
        capabilitiesAt('org').filter((atom) => atom.id === id),
      )
    : chosen === undefined ? [] : capabilitiesAt(chosen.level);
  const templates = chosen === undefined ? [] : templatesAt(chosen.level);
  const mutationPending = workflowPending || create.isPending || applyTemplate.isPending;
  const submitBlocked = mutationPending || !topologyReady;

  const selectedTemplate = ROLE_TEMPLATES.find((template) => template.id === draft.template);
  const composed =
    draft.mode === 'template' && selectedTemplate !== undefined && chosen !== undefined
      ? expandTemplate(selectedTemplate.id, chosen.level).join(', ')
      : draft.capabilities.join(', ');

  const submit = () => {
    setFailure(null);
    if (draft.principal.trim() === '') {
      setFailure('Name the principal this grant is for: a human or a service-account id.');
      return;
    }
    if (chosen === undefined) {
      setFailure(
        'Choose a scope. Nothing is preselected when no environment could be confirmed unprotected.',
      );
      return;
    }
    if (!topologyReady && topologyPending) {
      setFailure(
        'The organisation topology is still loading. Wait for every project and environment before confirming this scope.',
      );
      return;
    }
    if (!topologyReady && topologyError) {
      setFailure('The organisation topology could not be read completely. Reload before granting anything.');
      return;
    }
    if (!topologyReady) {
      setFailure('The organisation topology is not ready. Reload before granting anything.');
      return;
    }
    if (draft.mode === 'capabilities' && draft.capabilities.length === 0) {
      setFailure('Pick at least one capability. Each one becomes its own revocable line.');
      return;
    }
    if (draft.mode === 'template' && draft.template === '') {
      setFailure('Pick a role template, or switch back to choosing capabilities.');
      return;
    }
    if (chosen.level === 'org' && stage !== 'blast') {
      onStage('blast');
      return;
    }
    perform();
  };

  const perform = () => {
    if (chosen === undefined) {
      return;
    }
    const scope = chosen.scope;
    const principal = draft.principal.trim();
    if (draft.mode === 'template') {
      applyTemplate.mutate(
        { scope, principal, template: draft.template },
        {
          onSuccess: (result) =>
            onDone(
              `Applied ${templateLabel(draft.template)} to ${principalName(principal)} on ${chosen.label}: ${grantOutcomeSummary(result.items)} Each grant line remains independently revocable.`,
            ),
          onError: (error) => {
            onStage('grant');
            setFailure(grantFailureText(error, { operation: 'create', scope: scope.kind }));
          },
        },
      );
      return;
    }
    void (async () => {
      const task = workflow.begin([principal, ...draft.capabilities]);
      setWorkflowPending(true);
      try {
        // A grant that newly lets a MACHINE principal decrypt an environment is a
        // widening: the server refuses it until this session has reauthenticated
        // over exactly that environment (grants.go checkMachineWidening), naming
        // the environment in the refusal. Answer each named environment with the
        // mint-purpose passkey ceremony the machine-access page uses, then retry
        // the capabilities that have not landed yet; completed lines stay live.
        // Bounded by the DISTINCT environments the refusals name: an environment
        // named twice means the ceremony did not satisfy the server, and asking
        // the human again would be a loop, not a remedy.
        let pending: readonly string[] = draft.capabilities;
        const done: GrantOutcomeView[] = [];
        const reauthenticated = new Set<string>();
        const total = draft.capabilities.length;
        const refused = (capability: string, text: string) =>
          done.length === 0
            ? text
            : `Completed ${String(done.length)} of ${String(total)} (live and listed below). ${grantOutcomeSummary(done)} ${capability} was refused: ${text}`;
        for (;;) {
          if (!workflow.isCurrent(task)) return;
          try {
            done.push(...(await create.mutateAsync({ scope, principal, capabilities: pending })));
            if (!workflow.isCurrent(task)) return;
            onDone(
              `Grant results for ${principalName(principal)} on ${chosen.label}: ${grantOutcomeSummary(done)} Each grant line remains independently revocable.`,
            );
            return;
          } catch (error) {
            if (!workflow.isCurrent(task)) return;
            const partial = error instanceof GrantPartialFailure ? error : null;
            const cause = partial === null ? error : partial.cause;
            if (partial !== null) {
              done.push(...partial.completed);
              pending = pending.slice(partial.completed.length);
            }
            const capability = pending[0] ?? '';
            const widened = wideningEnvironment(cause);
            if (widened === null) {
              onStage('grant');
              setFailure(refused(capability, grantFailureText(cause, { operation: 'create', scope: scope.kind })));
              return;
            }
            if (reauthenticated.has(widened)) {
              onStage('grant');
              setFailure(
                refused(capability, 'The reauthentication over that environment was not accepted for this grant. Reload and try again.'),
              );
              return;
            }
            reauthenticated.add(widened);
            try {
              await runPasskeyCeremony({ operation: 'mint', environmentId: widened, keyIds: [] });
              if (!workflow.isCurrent(task)) return;
            } catch (ceremonyError) {
              if (!workflow.isCurrent(task)) return;
              onStage('grant');
              setFailure(refused(capability, grantFailureText(ceremonyError, { operation: 'create', scope: scope.kind })));
              return;
            }
          }
        }
      } finally {
        if (workflow.commit(task, () => setWorkflowPending(false))) workflow.finish(task);
      }
    })();
  };

  if (stage === 'blast') {
    return (
      <Dialog
        title="Organisation-scoped grant: check the blast radius"
        lede={
          <>
            <strong>{principalName(draft.principal)}</strong> would get <span className="mono">{composed}</span> on{' '}
            <strong>every project and environment in {orgName}</strong>, current and future. Grants
            inherit automatically, with no further decision, and there are no deny rules, so there is
            no per-project exception under an organisation grant.
          </>
        }
        onCancel={(event) => {
          event.preventDefault();
          if (!mutationPending) {
            onStage('none');
          }
        }}
        actions={
          <>
            <Button type="button" disabled={mutationPending} onClick={() => onStage('none')}>
              Cancel
            </Button>
            <Button type="button" disabled={mutationPending} onClick={() => onStage('grant')}>
              Back, change scope
            </Button>
            <Button type="button" variant="danger" disabled={submitBlocked} onClick={perform}>
              Grant at organisation scope
            </Button>
          </>
        }
      >
        {topologyPending ? (
          <p role="status" aria-live="polite">
            Loading every project, environment, and protection state before showing the blast radius…
          </p>
        ) : topologyError ? (
          <Alert>The full organisation topology could not be read. Reload before confirming this grant.</Alert>
        ) : (
          <ul className="blast__list" aria-label="What an organisation-scoped grant reaches">
            {blastRadius(projects).map((line) => (
              <li key={line.project}>
                <span className="blast__project">{line.project}</span>
                <span className="blast__envs">{line.environments}</span>
              </li>
            ))}
          </ul>
        )}
        <CeremonyNotice>
          Narrower option: grant on one project, or on one environment. Production protection
          rests on granting narrowly, not on the protected flag alone.
        </CeremonyNotice>
        {failure !== null ? <Alert>{failure}</Alert> : null}
      </Dialog>
    );
  }

  return (
    <Dialog
      title="Add scope-wide access"
      size="wide"
      lede={
        projectContext && prototypeMode ? (
          <>Each checked capability becomes its <strong>own revocable grant</strong>. Roles are templates doing exactly this with a preset checklist.</>
        ) : (
          <>Pick any number of capabilities: each becomes its <strong>own revocable line</strong> at this scope, never a bundle. A role template does exactly this with a preset list.</>
        )
      }
      onCancel={(event) => {
        event.preventDefault();
        if (!mutationPending) {
          onStage('none');
        }
      }}
      actions={
        <>
          <Button type="button" disabled={mutationPending} onClick={() => onStage('none')}>
            Cancel
          </Button>
          <Button type="button" variant="primary" disabled={submitBlocked} onClick={submit}>
            {mutationPending ? 'Granting…' : 'Grant'}
          </Button>
        </>
      }
    >

      {failure !== null ? <Alert>{failure}</Alert> : null}
      {topologyPending ? (
        <p role="status" aria-live="polite">
          Loading every project, environment, and protection state before a grant can be submitted…
        </p>
      ) : topologyError ? (
        <Alert>The organisation topology could not be read completely. Reload before granting anything.</Alert>
      ) : null}

      <div className="field">
        <label htmlFor={principalId}>Principal</label>
        {projectContext && prototypeMode ? (
          <select
            id={principalId}
            disabled={mutationPending}
            value={draft.principal}
            onChange={(event) => onDraft({ ...draft, principal: event.target.value })}
          >
            {known.flatMap((id) => {
              const label = prototypePrincipalNames?.get(id);
              return label === undefined || label === 'alex'
                ? []
                : [<option key={id} value={id}>{label}</option>];
            })}
          </select>
        ) : (
          <>
            {enterPrincipalId ? (
              <input
                id={principalId}
                disabled={mutationPending}
                value={draft.principal}
                autoComplete="off"
                spellCheck={false}
                onChange={(event) => onDraft({ ...draft, principal: event.target.value })}
              />
            ) : (
              <select
                id={principalId}
                disabled={mutationPending}
                value={draft.principal}
                onChange={(event) => onDraft({ ...draft, principal: event.target.value })}
              >
                <option value="">Choose a member…</option>
                {known.map((id) => (
                  <option key={id} value={id}>
                    {principalName(id)}
                    {known.some((other) => other !== id && principalName(other) === principalName(id)) ? ` (${id})` : ''}
                  </option>
                ))}
              </select>
            )}
            <Button type="button" variant="quiet" disabled={mutationPending} onClick={() => {
              setEnterPrincipalId(!enterPrincipalId);
              onDraft({ ...draft, principal: '' });
            }}>
              {enterPrincipalId ? 'Choose an existing member' : 'Enter an ID for another principal'}
            </Button>
            <p className="field__hint">
              {enterPrincipalId
                ? 'Enter the exact ID of a person or service account outside this member list.'
                : 'Choose a person or service account already holding access here. Invite a new person from Members.'}
            </p>
          </>
        )}
      </div>

      {projectContext ? null : (
        <fieldset className="grant-modal__mode" disabled={mutationPending}>
          <legend>What to grant</legend>
          <Radio
            name="grant-mode"
            label="Choose capabilities"
            checked={draft.mode === 'capabilities'}
            onChange={() => onDraft({ ...draft, mode: 'capabilities' })}
          />
          <Radio
            name="grant-mode"
            label="Apply a role template"
            checked={draft.mode === 'template'}
            onChange={() => onDraft({ ...draft, mode: 'template' })}
          />
        </fieldset>
      )}

      {projectContext || draft.mode === 'capabilities' ? (
        <ul className="capgrid" aria-label="Capabilities to grant">
          {atoms.map((atom) => (
            <li className="capitem" key={atom.id}>
              <Checkbox
                label={<CapabilityTag id={atom.id} />}
                disabled={mutationPending}
                checked={draft.capabilities.includes(atom.id)}
                onChange={(event) =>
                  onDraft({
                    ...draft,
                    capabilities: event.target.checked
                      ? [...draft.capabilities, atom.id]
                      : draft.capabilities.filter((id) => id !== atom.id),
                  })
                }
              />
              <Explain label={atom.id} text={atom.covers} />
            </li>
          ))}
        </ul>
      ) : (
        <Select
          label="Role template"
          disabled={mutationPending}
          value={draft.template}
          onChange={(event) => onDraft({ ...draft, template: event.target.value })}
          hint={
            draft.template === '' || selectedTemplate === undefined || chosen === undefined
              ? 'A template is expanded by the server at grant time; what lands is grants.'
              : `Seeds: ${expandTemplate(selectedTemplate.id, chosen.level).join(', ')}.`
          }
        >
          <option value="">Choose a template…</option>
          {templates.map((template) => (
            <option key={template.id} value={template.id}>
              {templateLabel(template.id)}
            </option>
          ))}
        </Select>
      )}

      <Select
        label="Scope"
        disabled={mutationPending}
        value={effectiveScope}
        onChange={(event) => {
          const next = optionByValue(options, event.target.value);
          if (next === undefined) {
            onDraft({ ...draft, scope: '', capabilities: [], template: '' });
            return;
          }
          onDraft({
            ...draft,
            scope: next.value,
            capabilities: draft.capabilities.filter((id) =>
              capabilitiesAt(next.level).some((atom) => atom.id === id),
            ),
            template: templatesAt(next.level).some((template) => template.id === draft.template)
              ? draft.template
              : '',
          });
        }}
        hint={
          projectContext && prototypeMode
            ? undefined
            : chosen?.level === 'instance'
              ? 'Instance scope reaches every organisation, current and future.'
              : 'Narrowest first. A protected environment is last in its project and is never preselected; an organisation scope reaches every project, current and future.'
        }
      >
        {projectContext && prototypeMode ? null : <option value="">Choose a scope…</option>}
        {[...new Set(options.map((option) => option.group))].map((group) => (
          <optgroup key={group} label={group}>
            {options
              .filter((option) => option.group === group)
              .map((option) => (
                <option key={option.value} value={option.value}>
                  {projectContext && prototypeMode
                    ? compactGrantOptionLabel(option, orgName)
                    : option.label}
                </option>
              ))}
          </optgroup>
        ))}
      </Select>

    </Dialog>
  );
}
