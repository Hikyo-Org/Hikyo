import { Fragment, useId, useState, type ReactNode } from 'react';

import { useAccessAnswers, type AccessResolution } from '../../api/rules.ts';
import { commonRefusalText, statusText } from '../../api/statusText.ts';
import { Alert } from '../../ui/Alert.tsx';
import { Button } from '../../ui/Button.tsx';
import { Disclosure } from '../../ui/Disclosure.tsx';
import { Glyph, type GlyphName } from '../../ui/Glyph.tsx';
import { Select } from '../../ui/Select.tsx';
import { envName, isKeyLimited, isKeyLimitOnly, itemLabel, KEY_LIMITED_LABEL, KEY_LIMITED_WHY, keyItemOf, label, MACHINE_RULE_HINT, perm, PERM_GROUPS, PERMS, projectById, reach, rulesFromGrants, type Person, type PermId, type Rule, type World } from './model.ts';
import { Lock, MachineBadge, RulePerms, RuleWhere } from './parts.tsx';

export type Question = { readonly perm: PermId; readonly project: string; readonly env: string; readonly key: string };

/** Only permissions a rule may hold on a key are asked about one key. */
const ASKABLE = PERMS.filter((p) => p.shape !== 'project');

/** `rule` is absent only for a holder through access above the organisation. */
type Row = { person: Person; rule: Rule | undefined; note?: ReactNode };

type Holder = AccessResolution['can'][number];

/**
 * Who can...? over grants AND rules (ADR D10), in dependency order:
 * permission, project, environment, key (the project decides the other two).
 * The server answers (`rule.resolve`); the page only finds the names and the
 * rule cards behind it. Answered as tables in the Members page's anatomy, one per outcome: the
 * member, the deciding rule or grant, and for a rule an action that opens it
 * in the editor. People and machines both answer, machines marked; a
 * machine's rule opens on Machine access, not here (D11). Members nothing
 * reaches appear in a collapsed outcome, alongside the other reasons.
 *
 * Key names come from the project's key catalogue, which needs See; without
 * it the question falls back to the whole environment and says so.
 */
export function WhoCan({
  org,
  revision = '',
  world,
  projects,
  onEditRule,
  asked: liftedAsked,
  onAsk,
}: {
  org: string;
  /** When the page last read its listings, so a change asks again. */
  revision?: string;
  world: World;
  /** The projects this surface may ask about. */
  projects: readonly string[];
  /** Opens a rule in the editor; absent where rules cannot be edited from here. */
  onEditRule?: (rule: Rule) => void;
  /** The question, when the caller keeps it across this form's unmounting (a side panel closing). */
  asked?: Partial<Question>;
  onAsk?: (asked: Partial<Question>) => void;
}) {
  const [ownAsked, setOwnAsked] = useState<Partial<Question>>({ perm: 'reveal' });
  const asked = liftedAsked ?? ownAsked;
  const setAsked = onAsk ?? setOwnAsked;
  const permId = asked.perm ?? 'reveal';
  const project = projects.includes(asked.project ?? '') ? (asked.project ?? '') : (projects[0] ?? '');
  const node = projectById(world, project);
  const envs = node?.envs ?? [];
  const keys = node?.keys ?? null;
  // A project switch keeps the question askable: a protected environment first, then the first one.
  const env = envs.some((e) => e.id === asked.env) ? (asked.env ?? '') : (envs.find((e) => e.protected === true)?.id ?? envs[0]?.id ?? '');
  const keyId = keys?.some((k) => k.id === asked.key) === true ? (asked.key ?? '') : (keys?.[0]?.id ?? '');
  const key = keys?.find((k) => k.id === keyId);
  const envNode = envs.find((e) => e.id === env);
  const permLabel = label(permId);
  const [query] = useAccessAnswers(org, project, envNode === undefined ? [] : [env], permId, keyId, revision);
  const answer = query?.data;

  return (
    <>
      <div className="access-ask" role="search" aria-label="The question">
        <Select
          label="Permission"
          hint={perm(permId).desc}
          value={permId}
          onChange={(e) => {
            const next = ASKABLE.find((p) => p.id === e.target.value);
            if (next !== undefined) setAsked({ ...asked, perm: next.id });
          }}
        >
          {PERM_GROUPS.map((group) => (
            <optgroup key={group} label={group}>
              {ASKABLE.filter((p) => p.group === group).map((p) => (
                <option key={p.id} value={p.id}>
                  {p.label}
                </option>
              ))}
            </optgroup>
          ))}
        </Select>
        <Select label="Project" value={project} onChange={(e) => setAsked({ ...asked, project: e.target.value })}>
          {projects.map((p) => (
            <option key={p} value={p}>
              {projectById(world, p)?.name ?? p}
            </option>
          ))}
        </Select>
        <Select label="Environment" value={env} onChange={(e) => setAsked({ ...asked, env: e.target.value })}>
          {envs.map((e) => (
            <option key={e.id} value={e.id}>
              {e.name}
              {e.protected === true ? ' (protected)' : ''}
            </option>
          ))}
        </Select>
        <Select
          label="Key"
          mono
          value={keyId}
          disabled={keys === null}
          hint={keys === null ? 'Key names need See in this project, which you do not hold: answered for the whole environment.' : undefined}
          onChange={(e) => setAsked({ ...asked, key: e.target.value })}
        >
          {keys === null ? <option value="">(every key)</option> : null}
          {[...new Set((keys ?? []).map((k) => k.folder))].sort().map((folder) => (
            <optgroup key={folder} label={folder === '' ? '(no folder)' : `${folder}/`}>
              {(keys ?? [])
                .filter((k) => k.folder === folder)
                .map((k) => (
                  <option key={k.id} value={k.id}>
                    {k.name}
                    {k.secret ? ' (secret)' : ''}
                  </option>
                ))}
            </optgroup>
          ))}
        </Select>
      </div>

      {envNode === undefined ? (
        <p className="access-hint" role="status">
          {projects.length === 0 ? 'No project to ask about yet.' : 'This project has no environment to ask about yet.'}
        </p>
      ) : (
        <>
          <p className="access-answer__question" aria-live="polite">
            Who has <strong>{permLabel}</strong> on <strong className="mono">{key?.name ?? 'every key'}</strong>
            {key?.secret === true ? <Lock word="secret" /> : null} in{' '}
            <strong>
              {node?.name ?? project} {envNode.name}
            </strong>
            ?
          </p>
          {query?.isError === true ? (
            <Alert>{statusText(query.error, {
              401: commonRefusalText.sessionEnded,
              403: 'Answering this needs Manage access on the project.',
              404: 'This question has no answer you can read: the project, environment or key is gone, or you do not manage its members.',
              429: commonRefusalText.attempts,
            }, 'The server could not answer who can.')}</Alert>
          ) : answer === undefined ? (
            <p className="access-hint" role="status">Asking the server who can…</p>
          ) : (
            <Answer answer={answer} world={world} permId={permId} project={project} env={env} keyId={keyId} onEditRule={onEditRule} />
          )}
        </>
      )}
    </>
  );
}

/** The server's four groups, each principal with the rule card or grant behind it. */
function Answer({
  answer,
  world,
  permId,
  project,
  env,
  keyId,
  onEditRule,
}: {
  answer: AccessResolution;
  world: World;
  permId: PermId;
  project: string;
  env: string;
  keyId: string;
  onEditRule: ((rule: Rule) => void) | undefined;
}) {
  const permLabel = label(permId);
  const key = projectById(world, project)?.keys?.find((k) => k.id === keyId);
  const personOf = (holder: Holder): Person =>
    world.people.find((p) => p.id === holder.principal_id) ??
    { id: holder.principal_id, kind: holder.kind === 'machine' ? 'machine' : 'person', name: holder.principal_name ?? holder.principal_id };
  const ruleWith = (id: string | undefined) => world.rules.find((r) => r.source.kind === 'rule' && r.source.parts.some((part) => part.id === id));
  /** The card of the first rule the server named, else of the first grant scope it named. */
  const deciding = (holder: Holder): Rule | undefined => {
    const named = ruleWith(holder.rules[0]);
    if (named !== undefined) return named;
    const [grant] = rulesFromGrants(holder.grants.slice(0, 1).map((scope) => ({ principal_id: holder.principal_id, capability: permId, scope })));
    // The page's card for that scope carries every permission granted there.
    return world.rules.find((r) => r.id === grant?.id) ?? grant;
  };

  const yes: Row[] = answer.can.map((holder) => {
    const rule = deciding(holder);
    // D4: say so when another of their rules leaves this place out.
    const also = world.rules
      .filter((r) => r.member === holder.principal_id && r.id !== rule?.id)
      .map((r) => reach(world, r, permId, project, env, key))
      .find((r) => r.hit && !r.ok);
    const note = also?.hit !== true || also.ok ? undefined
      : also.why === KEY_LIMITED_WHY ? <>Another of their rules has {also.why}, which takes nothing from what this one gives.</>
        : <>Another of their rules has <bdi>{also.why}</bdi>, but an except only narrows its own rule.</>;
    return { person: personOf(holder), rule, note };
  });
  const leftOut = (holder: Holder): Row => {
    // The row shows the first rule's card; the note names every rule's except, as the CLI does.
    // A key-limited holder's row leads with that rule, under whose caption it is listed.
    const excepts = [...holder.excepts].sort((a, b) => Number(isKeyLimitOnly(b)) - Number(isKeyLimitOnly(a)));
    const note = excepts.map((except, index) => {
      const left = [
        ...except.environments.map((id) => envName(world, id)),
        ...except.keys.map((item) => itemLabel(world, keyItemOf(item)).text),
      ].join(', ');
      // A key limit alone leaves nothing out: it is not yet known what the rule reaches.
      const limitedOnly = isKeyLimitOnly(except);
      const why = [
        ...(left === '' ? [] : [`has except ${left}`]),
        ...(except.key_limited ? ['is limited by a folder or key restriction'] : []),
      ].join(' and ');
      const lead = index > 0 ? ' Another rule ' : limitedOnly ? 'This rule ' : 'Left out: this rule ';
      return (
        <Fragment key={except.rule}>
          {lead}
          <bdi>{why}</bdi>.
        </Fragment>
      );
    });
    return {
      person: personOf(holder),
      rule: ruleWith(excepts[0]?.rule),
      note: isKeyLimited(holder) ? <>{note} Pick a key to check its reach.</> : note,
    };
  };
  const excepted = answer.excepted.filter((holder) => !isKeyLimited(holder)).map(leftOut);
  const limited = answer.excepted.filter(isKeyLimited).map(leftOut);
  const needsSee: Row[] = answer.needs_see.map((holder) => ({
    person: personOf(holder),
    rule: deciding(holder),
    note: `Gives ${permLabel}, but showing a secret needs See here too.`,
  }));
  const notReached = answer.none.map(personOf);

  return (
    <>
      <AnswerTable glyph="check" tone="yes" caption={`Yes: ${yes.length}`} rows={yes} world={world} onEditRule={onEditRule} empty="· no one" />
      {excepted.length > 0 ? (
        <AnswerTable glyph="cross" tone="except" caption={`No, left out by an except: ${excepted.length}`} rows={excepted} world={world} onEditRule={onEditRule} />
      ) : null}
      {limited.length > 0 ? (
        <AnswerTable glyph="warn" tone="warn" caption={`${KEY_LIMITED_LABEL}: ${limited.length}`} rows={limited} world={world} onEditRule={onEditRule} />
      ) : null}
      {needsSee.length > 0 ? (
        <AnswerTable glyph="warn" tone="warn" caption={`No, has ${permLabel} but not See: ${needsSee.length}`} rows={needsSee} world={world} onEditRule={onEditRule} />
      ) : null}
      <Disclosure label={`No, no rule reaches: ${notReached.length}`}>
        {notReached.length === 0 ? <p className="access-hint">· no one</p> : (
          <ul>
            {notReached.map((person) => (
              <li key={person.id}>
                <strong>{person.name}</strong>{person.kind === 'machine' ? <> <MachineBadge /></> : null}
                <p className="access-hint">None of their rules or scope-wide access gives {permLabel} here.</p>
              </li>
            ))}
          </ul>
        )}
      </Disclosure>
    </>
  );
}

/**
 * One outcome as a table, in the Members page's `.grants` anatomy: member,
 * the deciding rule's permissions, its Where (with the why as a second line).
 * The wrapper scrolls sideways on a phone, and is focusable so a keyboard can
 * scroll it too.
 */
function AnswerTable({
  glyph,
  tone,
  caption,
  rows,
  world,
  onEditRule,
  empty,
}: {
  glyph: GlyphName;
  tone: 'yes' | 'except' | 'warn';
  caption: string;
  rows: readonly Row[];
  world: World;
  onEditRule: ((rule: Rule) => void) | undefined;
  empty?: ReactNode;
}) {
  const captionId = useId();
  return (
    <div className="access-table" role="region" aria-labelledby={captionId} tabIndex={0}>
      <table className="grants">
        <caption id={captionId} className="access-table__caption">
          <Glyph name={glyph} className={`access-answer__glyph--${tone}`} /> {caption}
        </caption>
        <thead>
          <tr>
            <th scope="col">Member</th>
            <th scope="col">Permissions</th>
            <th scope="col">Where</th>
            <th scope="col">
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.length === 0 ? (
            <tr>
              <td colSpan={4} className="access-hint">
                {empty}
              </td>
            </tr>
          ) : null}
          {rows.map(({ person, rule, note }) => (
            <tr key={person.id}>
              <th scope="row">
                <span className="access-table__member">
                  {person.name}
                  {person.kind === 'machine' ? <MachineBadge /> : null}
                </span>
              </th>
              <td>
                {rule === undefined ? '-' : <RulePerms rule={rule} />}
              </td>
              <td>
                {rule === undefined ? <p className="access-table__note">Not named in what you can manage.</p> : <RuleWhere world={world} rule={rule} />}
                {note === undefined ? null : <p className="access-table__note">{note}</p>}
                {rule?.source.kind === 'grant' ? <p className="access-table__note">Scope-wide access: edit its card in Members.</p> : null}
                {rule?.source.kind === 'rule' && person.kind === 'machine' ? <p className="access-table__note">{MACHINE_RULE_HINT}</p> : null}
              </td>
              <td>
                {onEditRule !== undefined && rule?.source.kind === 'rule' && !rule.source.otherProjects && person.kind === 'person' ? (
                  <Button type="button" variant="quiet" onClick={() => onEditRule(rule)}>
                    Edit rule<span className="visually-hidden"> of {person.name}</span>
                  </Button>
                ) : null}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
