/**
 * The member access rules model (member-access-rules ADR), over the real
 * listings: the org's (or a project's) rules, its legacy grants, its topology
 * and whatever key catalogues the caller may read. Pure and framework-free:
 * every function takes the {@link World} it reads.
 *
 * The server stores one capability per rule; a person reads and edits a set of
 * them that share one Where (D1), so the web groups server rules by principal
 * and Where. Legacy grants join the same evaluation as rules with no key or
 * environment narrowing: an organisation grant reaches every project, a
 * project grant every environment of it, an environment grant that
 * environment, all keys.
 *
 * {@link reach} is a port of `domain.Rule.Reaches` (internal/domain/rule.go),
 * with the reason a rule falls short added for Who can...?. Keep them in step.
 */

import type { zRuleCapability, zServiceAccountKind } from '@hikyo/zod';
import type { z } from 'zod';
import type { ScopeOption } from '../../api/access.ts';

export type PermId = z.infer<typeof zRuleCapability>;
/** The machine classes that may hold rules: a service account's kind. */
export type MachineClass = z.infer<typeof zServiceAccountKind>;

type PermGroup = 'Values' | 'Secrets' | 'Administration';

/**
 * The narrowest Where a permission can sit on, as the server's `ruleShapes`
 * holds it: `key` may be narrowed by environment and key, `env` by
 * environment only, `project` needs every environment and key of its projects.
 * See can share a key-limited rule, but its reach stays environment-wide (D5).
 */
type PermShape = 'key' | 'env' | 'project';

export type Perm = {
  readonly id: PermId;
  readonly label: string;
  readonly desc: string;
  readonly group: PermGroup;
  readonly shape: PermShape;
};

/** The vocabulary: the single source for every permission word the screens use (D2). */
export const PERMS: readonly Perm[] = [
  { id: 'read', label: 'See', desc: 'Key names, descriptions, schemas, validation, and config (non-secret) values. Secret values stay masked.', group: 'Values', shape: 'key' },
  { id: 'edit', label: 'Edit', desc: 'Change values as a draft. A draft does nothing until someone publishes it.', group: 'Values', shape: 'key' },
  { id: 'publish', label: 'Publish', desc: 'Make drafts live, and roll back to an earlier revision.', group: 'Values', shape: 'key' },
  { id: 'pin', label: 'Pin', desc: 'Hold workloads on a specific revision of an environment.', group: 'Values', shape: 'env' },
  { id: 'reveal', label: 'Reveal', desc: 'Show current secret values. Asks you to confirm it is you first. Needs See as well.', group: 'Secrets', shape: 'key' },
  { id: 'reveal-history', label: 'Reveal history', desc: 'Show old (replaced) secret values. Needs See as well.', group: 'Secrets', shape: 'key' },
  { id: 'definitions-edit', label: 'Define keys', desc: "Add, rename, move and remove keys inside this rule's folders, and change their rules.", group: 'Administration', shape: 'key' },
  { id: 'manage-members', label: 'Manage access', desc: 'Give other members access, never wider than your own rule.', group: 'Administration', shape: 'key' },
  { id: 'manage-identities', label: 'Manage machines', desc: 'Service accounts and their credentials.', group: 'Administration', shape: 'project' },
  { id: 'manage-adapters', label: 'Manage deploys', desc: 'Deployment adapters and syncing to other systems.', group: 'Administration', shape: 'project' },
  { id: 'project-settings', label: 'Change settings', desc: 'Protected flag, confirm-it-is-you window, retention.', group: 'Administration', shape: 'project' },
];

export const PERM_GROUPS: readonly PermGroup[] = ['Values', 'Secrets', 'Administration'];

/**
 * What the vocabulary has but a rule can never carry, named on one line where
 * the permissions are chosen (DESIGN.md review rule 11). Manage projects is an
 * organisation permission, outside the rule vocabulary even over all projects.
 */
export const NOT_ON_RULES = 'Manage projects is an organisation permission: it stays an organisation grant.';

/** Where a machine's rule is changed, said wherever Members shows one (D11). */
export const MACHINE_RULE_HINT = "A machine's rules are edited on Machine access, under its class's limits.";

const PERM_BY_ID = new Map(PERMS.map((p) => [p.id, p]));

export function perm(id: PermId): Perm {
  const found = PERM_BY_ID.get(id);
  if (found === undefined) throw new Error(`unknown permission ${id}`);
  return found;
}

export const label = (id: PermId) => perm(id).label;

/** The permission a string names, or undefined for an atom outside the rule vocabulary. */
export const permOf = (id: string): PermId | undefined => PERMS.find((p) => p.id === id)?.id;

/** Why a permission of this shape cannot sit on a narrower rule. */
const SHAPE_WHY: Record<Exclude<PermShape, 'key'>, string> = {
  env: 'needs all keys of an environment',
  project: 'needs a whole project (all environments, all keys)',
};

/**
 * The rule permissions each machine class may hold: `domain.MachineMayHold`
 * over the rule vocabulary. Reveal and Reveal history stay environment grants
 * (`domain.CheckMachineRule`). Keep them in step.
 */
const MACHINE_HOLDS: Record<MachineClass, readonly PermId[]> = {
  workload: ['read'],
  automation: ['read', 'edit', 'publish', 'definitions-edit'],
};

const MACHINE_ONLY: Record<MachineClass, string> = {
  workload: 'Not for a workload account: it holds See only.',
  automation: 'Not for an automation account: it holds See, Edit, Publish and Define keys only.',
};

/** Why a machine of this class can never hold this permission on a rule, or undefined when it can. */
export function machineRefusal(id: PermId, machine: MachineClass | undefined): string | undefined {
  if (machine === undefined || MACHINE_HOLDS[machine].includes(id)) return undefined;
  if (id === 'reveal' || id === 'reveal-history') return `Not on a machine rule: a machine gets ${label(id)} only from an environment grant, under the project's machine-reveal opt-in.`;
  return MACHINE_ONLY[machine];
}

/** What each non-key shape needs, as the glossary and the permission list word it. */
export const SHAPE_NEEDS: Record<Exclude<PermShape, 'key'>, string> = {
  env: 'all keys of an environment',
  project: 'a whole project',
};

/** Presets tick boxes. They are shortcuts, never stored. Admin never ticks a Secrets permission (D2). */
export const PRESETS: readonly { readonly name: string; readonly perms: readonly PermId[] }[] = [
  { name: 'Viewer', perms: ['read'] },
  { name: 'Editor', perms: ['read', 'edit'] },
  { name: 'Publisher', perms: ['read', 'edit', 'publish', 'pin'] },
  { name: 'Admin', perms: PERMS.filter((p) => p.group !== 'Secrets').map((p) => p.id) },
];

/* ---------- Where ---------- */

export type EnvItem = { readonly project: string; readonly environment: string };
/** A folder path (`''` is the catalogue root) or one key by its stable id. */
type FolderItem = { readonly project: string; readonly folder: string };
type SingleKeyItem = { readonly project: string; readonly key: string };
export type KeyItem = FolderItem | SingleKeyItem;
/** `all` reads the items as exceptions, `only` as the complete list. */
export type Axis<T> = { readonly mode: 'all' | 'only'; readonly items: readonly T[] };

export const ALL: Axis<never> = { mode: 'all', items: [] };

/**
 * Environments are selected by name in every project a rule covers (D3,
 * #1447). `names` are the rule's own; `items` are the environments they
 * match now, for display and picking. Absent `names` (a legacy grant, a
 * fresh draft) mean the names of `items`.
 */
export type EnvAxis = Axis<EnvItem> & { readonly names?: readonly string[] };

type RuleSource =
  /** Server rules, one per permission; `otherProjects` when a project listing hides part of the Where. */
  | { readonly kind: 'rule'; readonly parts: readonly { readonly perm: PermId; readonly id: string }[]; readonly otherProjects: boolean }
  | { readonly kind: 'grant' }
  | { readonly kind: 'draft' };

export type Rule = {
  readonly id: string;
  readonly member: string;
  readonly perms: readonly PermId[];
  /** `'*'` is all projects, including later ones: an organisation grant, or a rule with `project_mode: all` (#1446). */
  readonly projects: '*' | readonly string[];
  readonly envs: EnvAxis;
  readonly keys: Axis<KeyItem>;
  readonly source: RuleSource;
  /** Why the upgrade to environment names disabled this rule (#1447): it reaches nothing. */
  readonly fault?: string;
};

export type Key = { readonly id: string; readonly name: string; readonly folder: string; readonly secret: boolean };
/** `protected` is null when the caller could not read the environment's settings. */
type Env = { readonly id: string; readonly name: string; readonly protected: boolean | null };
/** `keys` is null when the caller may not read the project's key catalogue (it needs See). */
export type Project = { readonly id: string; readonly name: string; readonly envs: readonly Env[]; readonly keys: readonly Key[] | null };
type MemberKind = 'person' | 'machine';
/** `machine` is the service account's class, where the surface knows it (Machine access does, Members does not). */
export type Person = { readonly id: string; readonly kind: MemberKind; readonly name: string; readonly machine?: MachineClass };

export type World = {
  readonly people: readonly Person[];
  readonly projects: readonly Project[];
  readonly rules: readonly Rule[];
};

/** Machine principal ids carry the `mch_` prefix. A machine's rules are edited on Machine access (D11). */
export const kindOfId = (id: string): MemberKind => (id.startsWith('mch_') ? 'machine' : 'person');

export const personName = (world: World, id: string) => world.people.find((p) => p.id === id)?.name ?? id;
/**
 * Where-item labels for a summary. A name picked in every one of the rule's
 * projects reads once, bare; a name picked in only some of them is qualified
 * by project, so "except prod" never stands for one project's prod alone. The
 * flag (protected, secret) is kept if any contributing item carries it.
 */
export function mergeByName(
  entries: readonly { project: string; name: string; flag: boolean }[],
  ruleProjects: readonly string[],
  projectLabel: (id: string) => string,
): { label: string; flag: boolean }[] {
  const byName = new Map<string, { projects: Set<string>; flag: boolean }>();
  for (const e of entries) {
    const at = byName.get(e.name) ?? { projects: new Set<string>(), flag: false };
    at.projects.add(e.project);
    at.flag ||= e.flag;
    byName.set(e.name, at);
  }
  const out: { label: string; flag: boolean }[] = [];
  for (const [name, at] of byName) {
    if (ruleProjects.length <= 1 || ruleProjects.every((p) => at.projects.has(p))) {
      out.push({ label: name, flag: at.flag });
      continue;
    }
    for (const e of entries) {
      if (e.name !== name) continue;
      const label = `${projectLabel(e.project)}/${name}`;
      const seen = out.find((o) => o.label === label);
      if (seen === undefined) out.push({ label, flag: e.flag });
      else seen.flag ||= e.flag;
    }
  }
  return out;
}

export const projectById = (world: World, id: string) => world.projects.find((p) => p.id === id);
export const projectName = (world: World, id: string) => projectById(world, id)?.name ?? id;
const projectsOf = (world: World, rule: Pick<Rule, 'projects'>): readonly string[] =>
  rule.projects === '*' ? world.projects.map((p) => p.id) : rule.projects;
export const envById = (world: World, id: string) => world.projects.flatMap((p) => p.envs).find((e) => e.id === id);
export const envName = (world: World, id: string) => envById(world, id)?.name ?? id;
const keyById = (world: World, id: string) => world.projects.flatMap((p) => p.keys ?? []).find((k) => k.id === id);

const isFolder = (item: KeyItem): item is FolderItem => 'folder' in item;

const folderLabel = (folder: string) => (folder === '' ? '(no folder)' : `${folder}/`);

/** How a key axis item reads: `db/` for a folder, `stripe/STRIPE_SECRET_KEY` for a key, its id when the name is not readable. */
export function itemLabel(world: World, item: KeyItem): { text: string; secret: boolean } {
  if (isFolder(item)) return { text: folderLabel(item.folder), secret: false };
  const key = keyById(world, item.key);
  if (key === undefined) return { text: item.key, secret: false };
  return { text: key.folder === '' ? key.name : `${key.folder}/${key.name}`, secret: key.secret };
}

const narrowEnvs = (rule: Pick<Rule, 'envs'>) => rule.envs.mode === 'only' || rule.envs.items.length > 0 || (rule.envs.names?.length ?? 0) > 0;
export const narrowKeys = (rule: Pick<Rule, 'keys'>) => rule.keys.mode === 'only' || rule.keys.items.length > 0;

type Shaped = Pick<Rule, 'envs' | 'keys'>;

/**
 * Can a rule of this Where carry this permission, and if not, why: exactly
 * what the server refuses. `machine` is the holder's class when the holder is
 * a service account.
 */
export function availability(id: PermId, rule: Shaped, machine?: MachineClass): { ok: true } | { ok: false; why: string } {
  const refused = machineRefusal(id, machine);
  if (refused !== undefined) return { ok: false, why: refused };
  const { shape } = perm(id);
  if (shape === 'env' && narrowKeys(rule)) return { ok: false, why: `Not available here: ${SHAPE_WHY.env}` };
  if (shape === 'project' && (narrowKeys(rule) || narrowEnvs(rule))) return { ok: false, why: `Not available here: ${SHAPE_WHY.project}` };
  return { ok: true };
}

export const allowed = (id: PermId, rule: Shaped, machine?: MachineClass) => availability(id, rule, machine).ok;

/**
 * Why this Where cannot be a machine rule, or undefined when it can: the Where
 * half of `domain.CheckMachineRule`. A machine rule names its own project only
 * and no keys or folders; a workload rule lists its environments.
 */
export function machineWhereRefusal(rule: Pick<Rule, 'projects' | 'envs' | 'keys'>, machine: MachineClass | undefined): string | undefined {
  if (machine === undefined) return undefined;
  if (narrowKeys(rule)) return 'A machine rule covers every key of its environments: key limits are for people.';
  if (rule.projects === '*' || rule.projects.length !== 1) return 'A machine rule names its own project only.';
  if (machine === 'workload' && rule.envs.mode !== 'only') return 'A workload rule lists its environments: pick Only… and tap each one.';
  return undefined;
}

/**
 * The standing condition on a permission row, or undefined. It depends on the
 * permission only, never on the rule's Where, so the row keeps its height and
 * only flips whether the condition currently blocks.
 */
export function requirement(id: PermId): string | undefined {
  if (id === 'read') return 'Always covers the whole environment: key limits narrow the other permissions only.';
  if (id === 'manage-members') return "Delegate only inside this rule's Where, and only permissions you hold there.";
  if (id === 'definitions-edit') return 'Key definitions are shared. Changing an existing key or creating a key in a linked group needs Define keys and Publish in every project environment. Creating an empty key outside a linked group needs Define keys in a selected environment; first values also need Publish in their selected environments.';
  const { shape } = perm(id);
  return shape === 'key' ? undefined : `Only on rules that cover ${SHAPE_NEEDS[shape]}.`;
}

/** The ticked permissions this rule can actually carry, in vocabulary order. */
export const effective = (rule: Pick<Rule, 'perms' | 'envs' | 'keys'>, machine?: MachineClass): PermId[] =>
  PERMS.map((p) => p.id).filter((id) => rule.perms.includes(id) && allowed(id, rule, machine));

/** The preset this rule matches exactly, after its shape drops what it cannot carry. */
export function presetOf(rule: Pick<Rule, 'perms' | 'envs' | 'keys'>): string | null {
  const eff = effective(rule).join();
  return PRESETS.find((preset) => PERMS.map((p) => p.id).filter((id) => preset.perms.includes(id) && allowed(id, rule)).join() === eff)?.name ?? null;
}

/* ---------- evaluation ---------- */

/** Permissions whose key selector applies to single-key operations. See is environment-wide (D5). */
const KEY_AWARE: ReadonlySet<PermId> = new Set(['edit', 'publish', 'reveal', 'reveal-history', 'definitions-edit', 'manage-members']);

/** The resolver asks about one environment; only project permissions need every environment. */
const atProject = (id: PermId) => perm(id).shape === 'project';

/** The ids of a project's environments carrying these names now, as the server binds them (#1447); undefined for a project unknown here. */
const envIdsNamed = (world: World, project: string, names: readonly string[]): string[] | undefined =>
  projectById(world, project)
    ?.envs.filter((e) => names.includes(e.name))
    .map((e) => e.id);

/**
 * The environment ids a rule's environment axis lists in one project: those
 * its names match, whatever part of the rule a listing returned. A legacy
 * grant, with no names, keeps its items, as does a project unknown here.
 */
function envsIn(world: World, rule: Pick<Rule, 'envs'>, project: string): string[] {
  const items = () => rule.envs.items.filter((e) => e.project === project).map((e) => e.environment);
  const { names } = rule.envs;
  return names === undefined ? items() : (envIdsNamed(world, project, names) ?? items());
}

/** The environment ids a rule's environment axis lists over every project it covers (see envsIn). */
export const ruleEnvIds = (world: World, rule: Pick<Rule, 'projects' | 'envs'>): string[] =>
  projectsOf(world, rule).flatMap((project) => envsIn(world, rule, project));

export type Reach = { hit: false } | { hit: true; ok: true } | { hit: true; ok: false; why: string };

const MISS: Reach = { hit: false };
const OK: Reach = { hit: true, ok: true };

/** A disabled rule is kept out of evaluation on the server (env_fault). */
const isDisabled = (rule: Pick<Rule, 'fault'>): boolean => rule.fault !== undefined;

/**
 * Does this rule give this permission here? `hit` with `ok: false` means it
 * would, but one of its own excepts (or its key limit) leaves this out. A
 * port of `domain.Rule.Reaches`: folder excepts cover subfolders, only-picks
 * match the folder exactly, See ignores the key axis, and a
 * key-narrowed rule counts only for a permission checked against one key.
 */
export function reach(world: World, rule: Rule, id: PermId, project: string, env: string, key: Key | undefined): Reach {
  if (isDisabled(rule)) return MISS;
  if (!effective(rule).includes(id)) return MISS;
  if (!projectsOf(world, rule).includes(project)) return MISS;
  const envs = envsIn(world, rule, project);
  if (atProject(id)) {
    if (rule.envs.mode === 'only') return MISS;
    if (envs.length > 0) return { hit: true, ok: false, why: `except ${envs.map((e) => envName(world, e)).join(', ')}` };
  } else {
    const listed = envs.includes(env);
    if (rule.envs.mode === 'only' && !listed) return MISS;
    if (rule.envs.mode === 'all' && listed) return { hit: true, ok: false, why: `except ${envName(world, env)}` };
  }
  if (id === 'read') return OK;
  // An all-projects rule's folders mean the same path in every project (the
  // server stores them without one), whichever project a listing spread them over.
  const items = rule.keys.items.filter((k) => rule.projects === '*' || k.project === project);
  if (rule.keys.mode === 'all' && items.length === 0) return OK;
  const matches = (item: KeyItem, k: Key) =>
    isFolder(item) ? item.folder === k.folder || (rule.keys.mode === 'all' && item.folder !== '' && k.folder.startsWith(`${item.folder}/`)) : item.key === k.id;
  const matched = key === undefined ? undefined : items.find((item) => matches(item, key));
  if (rule.keys.mode === 'only' && key !== undefined && matched === undefined) return MISS;
  if (key === undefined || !KEY_AWARE.has(id)) return { hit: true, ok: false, why: 'limited to some keys; pick a key to check its reach' };
  if (rule.keys.mode === 'only') return OK;
  return matched === undefined ? OK : { hit: true, ok: false, why: `except ${itemLabel(world, matched).text}` };
}

/**
 * The scope inspector's rule half: who an access rule gives this capability on
 * the WHOLE scope picked (every environment of a project, or the one
 * environment), so the grant answer beside it does not under-report. An
 * organisation scope has none, as on the server: a rule reaches projects and
 * environments only (domain.Rule.Reaches, and Where.Names refuses the empty
 * project even for an all-projects rule), so org-level checks are answered
 * from organisation grants alone.
 */
export function ruleHolders(world: World, capability: string, option: ScopeOption): string[] {
  const id = permOf(capability);
  const scope = option.scope;
  if (id === undefined || (scope.kind !== 'project' && scope.kind !== 'environment')) return [];
  const envs =
    scope.kind === 'environment'
      ? [scope.environment]
      : (world.projects.find((p) => p.id === scope.project)?.envs.map((e) => e.id) ?? []);
  const holders = world.rules.filter(
    (rule) =>
      rule.source.kind === 'rule' &&
      envs.length > 0 &&
      envs.every((env) => {
        const r = reach(world, rule, id, scope.project, env, undefined);
        return r.hit && r.ok;
      }),
  );
  return [...new Set(holders.map((rule) => world.people.find((p) => p.id === rule.member)?.name ?? rule.member))];
}

type Resolution =
  | { state: 'yes'; rule: Rule; also?: { rule: Rule; why: string } }
  | { state: 'excepted'; rule: Rule; why: string }
  | { state: 'needsSee'; rule: Rule }
  | { state: 'no' };

/** Who can? Grants and rules add up; showing a secret also needs See in the same environment (D6). */
export function resolve(world: World, member: string, id: PermId, project: string, env: string, key: Key | undefined): Resolution {
  let ok: Rule | undefined;
  let no: { rule: Rule; why: string } | undefined;
  for (const rule of world.rules.filter((r) => r.member === member)) {
    const r = reach(world, rule, id, project, env, key);
    if (!r.hit) continue;
    if (r.ok) ok ??= rule;
    else no ??= { rule, why: r.why };
  }
  if (ok !== undefined && (id === 'reveal' || id === 'reveal-history') && resolve(world, member, 'read', project, env, undefined).state !== 'yes') {
    return { state: 'needsSee', rule: ok };
  }
  if (ok !== undefined) return no === undefined ? { state: 'yes', rule: ok } : { state: 'yes', rule: ok, also: no };
  if (no !== undefined) return { state: 'excepted', ...no };
  return { state: 'no' };
}

/** What a rule picks up when created later: projects, and every environment but its excepted names, or those with its names. */
type Growth = {
  readonly projects: boolean;
  readonly environments: { readonly every: true; readonly except: readonly string[] } | { readonly every: false; readonly named: readonly string[] };
};

function envGrowth(rule: Rule): Growth['environments'] | null {
  const names = [...(rule.envs.names ?? [])].sort();
  if (rule.envs.mode === 'all') return { every: true, except: names };
  // An only list's names also match environments created or renamed to them later.
  if (names.length > 0) return { every: false, named: names };
  return null;
}

function growthOf(rule: Rule): Growth | null {
  const environments = envGrowth(rule);
  // An only list without names reaches nothing later: it is empty, or legacy ids that never match a new environment.
  if (environments === null) return null;
  return { projects: rule.projects === '*', environments };
}

function growthText(g: Growth): string {
  const projects = g.projects ? 'projects and ' : '';
  const envs = g.environments;
  if (!envs.every) return `new ${projects}environments named ${envs.named.join(', ')} included`;
  const except = envs.except.length > 0 ? `, except those named ${envs.except.join(', ')}` : '';
  return `new ${projects}environments included${except}`;
}

type ReachSummary = {
  environments: number;
  /** Keys the rule reaches, or null when a key catalogue it names cannot be read. */
  keys: number | null;
  /** Secret values the rule can reveal, or null when it carries no Reveal or they cannot be counted. */
  secrets: number | null;
  protectedEnvs: number;
  /** Things created later that the rule picks up. */
  grows: Growth | null;
};

/** What a rule covers, counted. */
export function reachOf(world: World, rule: Rule): ReachSummary {
  const disabled = isDisabled(rule);
  const pairs = (disabled ? [] : projectsOf(world, rule)).flatMap((project) => {
    const envs = envsIn(world, rule, project);
    return (projectById(world, project)?.envs ?? [])
      .filter((e) => (rule.envs.mode === 'all' ? !envs.includes(e.id) : envs.includes(e.id)))
      .map((env) => ({ project, env }));
  });
  const readable = pairs.every(({ project }) => projectById(world, project)?.keys != null);
  const keys = new Set<string>();
  let secrets = 0;
  const probe: Rule = { ...rule, perms: ['edit'], source: { kind: 'draft' } };
  for (const { project, env } of pairs) {
    for (const key of projectById(world, project)?.keys ?? []) {
      const at = reach(world, probe, 'edit', project, env.id, key);
      if (at.hit && at.ok) keys.add(key.id);
      const shown = reach(world, rule, 'reveal', project, env.id, key);
      if (key.secret && shown.hit && shown.ok) secrets += 1;
    }
  }
  return {
    environments: pairs.length,
    keys: readable ? keys.size : null,
    secrets: readable && effective(rule).includes('reveal') ? secrets : null,
    protectedEnvs: pairs.filter((pair) => pair.env.protected === true).length,
    grows: disabled ? null : growthOf(rule),
  };
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;

export function reachText(r: ReachSummary): string {
  return [
    plural(r.environments, 'environment'),
    r.keys === null ? 'keys not readable' : plural(r.keys, 'key'),
    ...(r.secrets === null ? [] : [`can reveal ${r.secrets} secret values`]),
    r.protectedEnvs > 0 ? `${r.protectedEnvs} protected` : 'no protected environment',
    ...(r.grows === null ? [] : [growthText(r.grows)]),
  ].join(' · ');
}

/* ---------- from the listings ---------- */

type ServerRule = {
  readonly id: string;
  readonly principal_id: string;
  readonly capability: PermId;
  readonly other_projects: boolean;
  readonly fault?: string;
  readonly where: {
    /** Absent from servers before API revision 21, which means `only`. */
    readonly project_mode?: 'all' | 'only';
    /** For `all`, the org's projects at read time, folder items repeated under each. */
    readonly projects: readonly string[];
    /** `names` is absent from servers before API revision 22. */
    readonly environments: EnvAxis;
    readonly keys: { readonly mode: 'all' | 'only'; readonly items: readonly { readonly project: string; readonly folder?: string; readonly key?: string }[] };
  };
};

type ServerGrant = {
  readonly principal_id: string;
  readonly capability: string;
  readonly scope: { readonly org_id?: string; readonly project_id?: string; readonly environment_id?: string };
};

const keyItemOf = (item: ServerRule['where']['keys']['items'][number]): KeyItem =>
  item.key !== undefined ? { project: item.project, key: item.key } : { project: item.project, folder: item.folder ?? '' };

/** A widening gain's key selector in words, "only db/" or "all except app/, key_…"; a key reads as its id, as the dialog has no key names. */
export function keyScopeText(keys: ServerRule['where']['keys']): string {
  const items = keys.items.map((item) => {
    const k = keyItemOf(item);
    return isFolder(k) ? folderLabel(k.folder) : k.key;
  });
  return `${keys.mode === 'only' ? 'only' : 'all except'} ${items.join(', ')}`;
}

const itemKey = (item: EnvItem | KeyItem) => JSON.stringify(
  'environment' in item
    ? [item.project, 'environment', item.environment]
    : isFolder(item)
      ? [item.project, 'folder', item.folder]
      : [item.project, 'key', item.key],
);

/** A Where in one canonical spelling, so two rules with the same Where group together. */
function whereKey(rule: Pick<Rule, 'projects' | 'envs' | 'keys'>): string {
  const sorted = (items: readonly (EnvItem | KeyItem)[]) => items.map(itemKey).sort();
  const projects = rule.projects === '*' ? '*' : [...rule.projects].sort();
  // Names select the environments (D3, #1447); items only mirror them as far
  // as the page's topology reads, so they do not tell two named Wheres apart.
  const envs = rule.envs.names === undefined ? sorted(rule.envs.items) : [...rule.envs.names].sort();
  return JSON.stringify([projects, [rule.envs.mode, rule.envs.names === undefined, envs], [rule.keys.mode, sorted(rule.keys.items)]]);
}

/** Server rules, one capability each, grouped into the rules a person reads: one per principal and Where (D1). */
export function rulesFromServer(items: readonly ServerRule[]): Rule[] {
  const groups = new Map<string, { rule: Rule; parts: { perm: PermId; id: string }[]; other: boolean }>();
  for (const item of items) {
    const projects: Rule['projects'] = item.where.project_mode === 'all' ? '*' : item.where.projects;
    const { mode, items: envItems, names } = item.where.environments;
    const base = {
      projects,
      envs: names === undefined ? { mode, items: envItems } : { mode, items: envItems, names },
      keys: { mode: item.where.keys.mode, items: item.where.keys.items.map(keyItemOf) },
    };
    // A disabled rule never merges with a working one of the same Where, nor
    // with a disabled one for another reason: each reason stays shown.
    const id = `${item.principal_id}#${whereKey(base)}${item.fault === undefined ? '' : `#fault#${item.fault}`}`;
    const group = groups.get(id);
    if (group === undefined) {
      const fault = item.fault === undefined ? {} : { fault: item.fault };
      groups.set(id, { rule: { id, member: item.principal_id, perms: [], ...base, ...fault, source: { kind: 'draft' } }, parts: [{ perm: item.capability, id: item.id }], other: item.other_projects });
    } else {
      group.parts.push({ perm: item.capability, id: item.id });
      group.other ||= item.other_projects;
    }
  }
  return [...groups.values()].map(({ rule, parts, other }) => ({
    ...rule,
    perms: PERMS.map((p) => p.id).filter((id) => parts.some((part) => part.perm === id)),
    source: { kind: 'rule', parts, otherProjects: other },
  }));
}

/**
 * Legacy grants as rules with no key narrowing, one per principal and scope.
 * Atoms outside the rule vocabulary (manage-projects, audit-read, ...) and
 * instance-scope lines do not take part.
 */
export function rulesFromGrants(grants: readonly ServerGrant[]): Rule[] {
  const groups = new Map<string, Rule>();
  for (const grant of grants) {
    const id = permOf(grant.capability);
    const { org_id: org, project_id: project, environment_id: env } = grant.scope;
    if (id === undefined || org === undefined) continue;
    const where: Pick<Rule, 'projects' | 'envs' | 'keys'> =
      project === undefined
        ? { projects: '*', envs: ALL, keys: ALL }
        : env === undefined
          ? { projects: [project], envs: ALL, keys: ALL }
          : { projects: [project], envs: { mode: 'only', items: [{ project, environment: env }] }, keys: ALL };
    const key = `grant:${grant.principal_id}#${whereKey(where)}`;
    const found = groups.get(key);
    groups.set(key, {
      id: key,
      member: grant.principal_id,
      perms: [...(found?.perms ?? []), id],
      ...where,
      source: { kind: 'grant' },
    });
  }
  return [...groups.values()];
}

/* ---------- editing ---------- */

/** A fresh rule for a person: See ticked, no Where yet. */
export const newRule = (member: string): Rule => ({ id: '', member, perms: ['read'], projects: [], envs: ALL, keys: ALL, source: { kind: 'draft' } });

export const hasWhere = (rule: Pick<Rule, 'projects' | 'envs' | 'keys'>) =>
  (rule.projects === '*' || rule.projects.length > 0) && (rule.envs.mode === 'all' || rule.envs.items.length > 0 || (rule.envs.names?.length ?? 0) > 0) && (rule.keys.mode === 'all' || rule.keys.items.length > 0);

export const setMode = <T>(axis: Axis<T>, mode: Axis<T>['mode']): Axis<T> => (axis.mode === mode ? axis : { mode, items: [] });

/** Are all of these items on the axis (left out under "All, except...", included under "Only...")? */
export const tapped = <T extends EnvItem | KeyItem>(axis: Axis<T>, items: readonly T[]) =>
  items.length > 0 && items.every((item) => axis.items.some((x) => itemKey(x) === itemKey(item)));

/** Tap a chip: its items all join the axis, or all leave it. */
export function toggleItems<T extends EnvItem | KeyItem>(axis: Axis<T>, items: readonly T[]): Axis<T> {
  const keys = new Set(items.map(itemKey));
  return tapped(axis, items)
    ? { mode: axis.mode, items: axis.items.filter((x) => !keys.has(itemKey(x))) }
    : { mode: axis.mode, items: [...axis.items.filter((x) => !keys.has(itemKey(x))), ...items] };
}

/** Toggle a project; its environment and key items leave with it (the server refuses items outside the projects). */
export function toggleProject(rule: Rule, project: string): Rule {
  if (rule.projects === '*')
    return {
      ...rule,
      projects: [project],
      // Its environment names and folders stay: dropping an except one would widen the rule.
      // Without names (a legacy grant) its items are its names, so they all stay.
      envs: rule.envs.names === undefined ? rule.envs : { ...rule.envs, items: rule.envs.items.filter((e) => e.project === project) },
      keys: { mode: rule.keys.mode, items: rule.keys.items.filter((k) => k.project === project) },
    };
  const list = rule.projects;
  if (!list.includes(project)) return { ...rule, projects: [...list, project] };
  return {
    ...rule,
    projects: list.filter((p) => p !== project),
    // The rule's environment names stay: they are not the project's.
    envs: { ...rule.envs, items: rule.envs.items.filter((e) => e.project !== project) },
    keys: { mode: rule.keys.mode, items: rule.keys.items.filter((k) => k.project !== project) },
  };
}

/**
 * Toggle "All projects" (#1446): a rule over every project of the
 * organisation, including later ones. It keeps its environment names (#1447),
 * which then match in every project, and only folder items, the same folders
 * in every project.
 */
export function toggleAllProjects(rule: Rule, projects: readonly string[]): Rule {
  // Its environment names stay (#1447): dropping an except name would widen the rule.
  if (rule.projects === '*') return { ...rule, projects: [], envs: rule.envs.names === undefined ? rule.envs : { ...rule.envs, items: [] }, keys: ALL };
  const folders = folderNames(rule);
  const keys = folders.length === 0 && rule.keys.mode === 'only' ? ALL : { mode: rule.keys.mode, items: everyProject(projects, folders) };
  return { ...rule, projects: '*', keys };
}

/** The distinct names of these environment items, as far as `world` can read them. */
const namesOfItems = (world: World, items: readonly EnvItem[]): string[] => {
  const all = world.projects.flatMap((p) => p.envs);
  return [...new Set(items.flatMap((item) => all.filter((e) => e.id === item.environment).map((e) => e.name)))].sort();
};

/**
 * The environment names a rule sends (D3, #1447). Its own names are
 * authoritative: neither the topology nor a project change drops one, since a
 * dropped `except` name would widen the rule. Without names (a legacy grant),
 * the names of its items.
 */
export const envNamesOf = (world: World, rule: Pick<Rule, 'envs'>): string[] =>
  rule.envs.names === undefined ? namesOfItems(world, rule.envs.items) : [...rule.envs.names].sort();

/**
 * The rule after an environment chip tap or mode switch. A tap adds or
 * removes exactly the names of the items it moved; a mode switch starts the
 * list afresh, as for items, so an `except` name never becomes an `only` one.
 */
export function pickEnvs(world: World, rule: Rule, next: Axis<EnvItem>): Rule {
  if (next.mode !== rule.envs.mode) return { ...rule, envs: { mode: next.mode, items: next.items, names: namesOfItems(world, next.items) } };
  const before = namesOfItems(world, rule.envs.items);
  const after = namesOfItems(world, next.items);
  const names = new Set([...envNamesOf(world, rule).filter((n) => !before.includes(n) || after.includes(n)), ...after]);
  return { ...rule, envs: { mode: next.mode, items: next.items, names: [...names].sort() } };
}

/** A rule's own names no environment of its projects carries now: shown, since no chip picks them. */
export function unmatchedEnvNames(world: World, rule: Pick<Rule, 'projects' | 'envs'>): string[] {
  const covered = projectsOf(world, rule).flatMap((p) => projectById(world, p)?.envs ?? []);
  return (rule.envs.names ?? []).filter((name) => !covered.some((e) => e.name === name));
}

/**
 * A rule's environment items re-bound to its names over the projects it
 * covers, so adding a project picks up its same-named environments (D3).
 */
export function bindEnvNames(world: World, rule: Rule): Rule {
  const names = envNamesOf(world, rule);
  const items = projectsOf(world, rule).flatMap((project) => (envIdsNamed(world, project, names) ?? []).map((environment) => ({ project, environment })));
  return { ...rule, envs: { mode: rule.envs.mode, items, names } };
}

/**
 * An all-projects rule with its folder items spread over these projects. The
 * organisation's project list can change while the editor is open, so the
 * editor and the create body both derive the items from the current list.
 */
export function overProjects(rule: Rule, projects: readonly string[]): Rule {
  // With no project to spread over, keep the folders: "All projects" is unavailable then anyway.
  if (rule.projects !== '*' || projects.length === 0) return rule;
  return { ...rule, keys: { mode: rule.keys.mode, items: everyProject(projects, folderNames(rule)) } };
}

/** The distinct folder paths of a rule's key items. */
const folderNames = (rule: Rule): string[] => [...new Set(rule.keys.items.filter(isFolder).map((k) => k.folder))];

/** These folders, each repeated under every one of these projects. */
export const everyProject = (projects: readonly string[], folders: readonly string[]): FolderItem[] =>
  projects.flatMap((project) => folders.map((folder) => ({ project, folder })));

/** Environments of these projects by name: same-named environments are picked together and stored by name (D3). */
export function envChoices(world: World, projects: readonly string[]): { name: string; items: EnvItem[]; protected: boolean }[] {
  const out = new Map<string, { name: string; items: EnvItem[]; protected: boolean }>();
  for (const project of projects) {
    for (const env of projectById(world, project)?.envs ?? []) {
      const choice = out.get(env.name) ?? { name: env.name, items: [], protected: false };
      choice.items.push({ project, environment: env.id });
      choice.protected ||= env.protected === true;
      out.set(env.name, choice);
    }
  }
  return [...out.values()];
}

/** Folders of these projects by path, from the readable catalogues and the rule's own items. */
export function folderChoices(world: World, projects: readonly string[], rule: Pick<Rule, 'keys'>): { folder: string; items: KeyItem[] }[] {
  const out = new Map<string, KeyItem[]>();
  const add = (project: string, folder: string) => {
    const items = out.get(folder) ?? [];
    if (!items.some((i) => i.project === project)) items.push({ project, folder });
    out.set(folder, items);
  };
  for (const project of projects) {
    for (const key of projectById(world, project)?.keys ?? []) add(project, key.folder);
  }
  for (const item of rule.keys.items) if (isFolder(item) && projects.includes(item.project)) add(item.project, item.folder);
  return [...out.entries()].sort(([a], [b]) => a.localeCompare(b)).map(([folder, items]) => ({ folder, items }));
}

/** Single keys of these projects, from the readable catalogues and the rule's own items. */
export function keyChoices(world: World, projects: readonly string[], rule: Pick<Rule, 'keys'>): KeyItem[] {
  const fromCatalogue = projects.flatMap((project) => (projectById(world, project)?.keys ?? []).map((k): KeyItem => ({ project, key: k.id })));
  const fromRule = rule.keys.items.filter((i) => !isFolder(i) && projects.includes(i.project));
  return [...fromCatalogue, ...fromRule.filter((i) => !fromCatalogue.some((c) => itemKey(c) === itemKey(i)))];
}

/**
 * The create body for one permission of a rule. A rule over all projects
 * lists `orgProjects`, the organisation's projects as the page listed them,
 * with its folders repeated under each: the server refuses a stale list
 * (owner decision R2, #1446).
 */
export function createBody(rule: Rule, id: PermId, orgProjects: readonly string[] = []) {
  // Names alone select the environments (#1447); a rule without them sends its
  // items, whose names the server takes. Every environment is sent as no
  // names, so the server does not take this page for an old client.
  const names = rule.envs.names ?? (rule.envs.mode === 'all' && rule.envs.items.length === 0 ? [] : undefined);
  const environments =
    names === undefined
      ? { mode: rule.envs.mode, items: rule.envs.items.map((e) => ({ project: e.project, environment: e.environment })) }
      : { mode: rule.envs.mode, names: [...names], items: [] };
  if (rule.projects === '*') {
    if (orgProjects.length === 0) throw new Error("a rule over all projects lists the organisation's projects");
    if (rule.keys.items.some((k) => !isFolder(k))) throw new Error('a rule over all projects narrows keys by folder only');
    if (rule.envs.names === undefined && rule.envs.items.length > 0) throw new Error('a rule over all projects selects environments by name');
    return {
      principal: rule.member,
      capability: id,
      where: {
        project_mode: 'all' as const,
        projects: [...orgProjects],
        environments,
        keys: { mode: rule.keys.mode, items: everyProject(orgProjects, folderNames(rule)) },
      },
    };
  }
  return {
    principal: rule.member,
    capability: id,
    where: {
      projects: [...rule.projects],
      environments,
      keys: { mode: rule.keys.mode, items: rule.keys.items.map((k) => (isFolder(k) ? { project: k.project, folder: k.folder } : { project: k.project, key: k.key })) },
    },
  };
}

/**
 * What saving a draft over the rule it edits must do. With the Where
 * unchanged only the permissions that changed move (a duplicate create would
 * store a second row); with a new Where every permission is created fresh and
 * every old row revoked. The API applies the complete plan atomically.
 */
export function savePlan(before: Rule | null, draft: Rule): { create: PermId[]; revoke: string[] } {
  const next = effective(draft);
  const parts = before?.source.kind === 'rule' ? before.source.parts : [];
  if (before === null || whereKey(before) !== whereKey(draft)) return { create: next, revoke: parts.map((p) => p.id) };
  return {
    create: next.filter((id) => !parts.some((p) => p.perm === id)),
    revoke: parts.filter((p) => !next.includes(p.perm)).map((p) => p.id),
  };
}
