import { readFileSync } from 'node:fs';

import { zAccessResolution, zRuleCapability } from '@hikyo/zod';
import { describe, expect, it } from 'vitest';
import { z } from 'zod';

import { grantRows, IDS, makeWorld, PAYMENTS_KEYS, WEB_KEYS } from './fixture.ts';
import {
  acrossEnvironments,
  ALL,
  allowed,
  mergeByName,
  availability,
  createBody,
  effective,
  keyScopeText,
  machineRefusal,
  machineWhereRefusal,
  newRule,
  overProjects,
  perm,
  PERMS,
  PRESETS,
  presetOf,
  reach,
  reachOf,
  reachText,
  rulesFromGrants,
  rulesFromServer,
  savePlan,
  toggleAllProjects,
  toggleProject,
  bindEnvNames,
  envNamesOf,
  pickEnvs,
  unmatchedEnvNames,
  type Key,
  type PermId,
  type Rule,
  type World,
} from './model.ts';

const key = (id: string): Key => {
  const found = PAYMENTS_KEYS.find((k) => k.id === id);
  if (found === undefined) throw new Error(`no key ${id}`);
  return found;
};
const DB_PASSWORD = key(IDS.dbPassword);
const STRIPE_SECRET = key(IDS.stripeSecret);
const LOG_LEVEL = key(IDS.logLevel);
const { payments: PAY, payProd: PROD, payStaging: STAGING, payDev: DEV } = IDS;

const rulesOf = (world: World, member: string) => world.rules.filter((r) => r.member === member && r.source.kind === 'rule');

/** A world with exactly these rules for Chen, and nothing else. */
function only(rules: Omit<Rule, 'id' | 'member' | 'source'>[]): World {
  return {
    ...makeWorld(),
    rules: rules.map((r, i) => ({ ...r, id: `r${i}`, member: IDS.chen, source: { kind: 'rule', parts: [], otherProjects: false } })),
  };
}

/** How a member's rules reach a place; who actually holds it is the server's answer. */
function reaching(world: World, member: string, id: PermId, project: string, env: string, k: Key | undefined) {
  const hits = world.rules.filter((r) => r.member === member).map((r) => reach(world, r, id, project, env, k));
  const ok = hits.some((r) => r.hit && r.ok);
  const why = hits.flatMap((r) => (r.hit && !r.ok ? [r.why] : []))[0];
  return { state: ok ? 'yes' : why === undefined ? 'no' : 'excepted', ...(why === undefined ? {} : { why }) };
}

const state = (world: World, member: string, id: PermId, env: string, k?: Key) => reaching(world, member, id, PAY, env, k).state;

describe('the vocabulary', () => {
  it('names exactly the capabilities the server accepts on a rule', () => {
    expect(PERMS.map((p) => p.id).sort()).toEqual([...zRuleCapability.options].sort());
  });

  it('the Admin preset carries no Secrets permission', () => {
    const admin = PRESETS.find((p) => p.name === 'Admin');
    expect(admin?.perms.length).toBeGreaterThan(0);
    expect(admin?.perms.some((id) => perm(id).group === 'Secrets')).toBe(false);
  });

  it('Publish supports a folder or single key', () => {
    expect(perm('publish').shape).toBe('key');
  });

  it('permits See alongside key limits, while Pin needs all keys and project permissions need the whole project', () => {
    const keyNarrowed = { envs: ALL, keys: { mode: 'only' as const, items: [{ project: PAY, folder: 'db' }] } };
    const envNarrowed = { envs: { mode: 'only' as const, items: [{ project: PAY, environment: PROD }] }, keys: ALL };
    for (const p of PERMS) {
      expect(allowed(p.id, keyNarrowed)).toBe(p.shape === 'key');
      expect(allowed(p.id, envNarrowed)).toBe(p.shape !== 'project');
      expect(allowed(p.id, { envs: ALL, keys: ALL })).toBe(true);
    }
    // An except narrows too: "all keys except db/" is key-narrowed.
    expect(availability('read', { envs: ALL, keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }] } })).toEqual({ ok: true });
  });
});

describe('rule replacement planning', () => {
  it('does not confuse delimiter-bearing folder names with multiple folders', () => {
    const current = rulesOf(makeWorld(), IDS.alice)[0];
    expect(current).toBeDefined();
    if (current === undefined || current.source.kind !== 'rule') return;

    const oneFolder = { ...current, keys: { mode: 'all' as const, items: [{ project: PAY, folder: `a,${PAY}|f|b` }] } };
    const twoFolders = { ...current, keys: { mode: 'all' as const, items: [{ project: PAY, folder: 'a' }, { project: PAY, folder: 'b' }] } };
    expect(savePlan(oneFolder, twoFolders)).toEqual({ create: effective(twoFolders), revoke: current.source.parts.map((part) => part.id) });
  });
});

describe('from the listings', () => {
  it('groups server rules by person and Where, one permission each', () => {
    const world = makeWorld();
    const alice = rulesOf(world, IDS.alice);
    expect(alice.map((r) => r.perms)).toEqual([
      ['read', 'edit', 'publish', 'pin'],
      ['edit', 'reveal', 'definitions-edit', 'manage-members'],
    ]);
    const [first] = alice;
    expect(first?.source.kind === 'rule' ? first.source.parts.length : 0).toBe(4);
    expect(presetOf(first ?? newRule(''))).toBe('Publisher');
  });

  it('maps grants to rules with no key limits: org to all projects, project to all environments, environment to itself', () => {
    const rules = rulesFromGrants([
      ...grantRows(),
      { id: 'g1', principal_id: 'prn_x', capability: 'edit', scope: { org_id: IDS.org, project_id: PAY }, origins: [], created_at: '2026-09-29T08:00:00Z' },
      { id: 'g2', principal_id: 'prn_x', capability: 'instance-config', scope: {}, origins: [], created_at: '2026-09-29T08:00:00Z' },
      { id: 'g3', principal_id: 'prn_x', capability: 'audit-read', scope: { org_id: IDS.org }, origins: [], created_at: '2026-09-29T08:00:00Z' },
    ]);
    const sam = rules.find((r) => r.member === IDS.sam);
    expect(sam).toMatchObject({ projects: '*', envs: ALL, keys: ALL });
    // manage-projects is not a rule permission, so it takes no part.
    expect(sam?.perms).not.toContain('manage-projects');
    expect(rules.find((r) => r.member === IDS.ci)).toMatchObject({ projects: [PAY], envs: { mode: 'only', items: [{ project: PAY, environment: STAGING }] }, keys: ALL });
    expect(rules.filter((r) => r.member === 'prn_x')).toEqual([expect.objectContaining({ projects: [PAY], envs: ALL, perms: ['edit'] })]);

    const world = { ...makeWorld(), rules };
    expect(state(world, IDS.sam, 'reveal', PROD, DB_PASSWORD)).toBe('yes');
    expect(reaching(world, IDS.sam, 'read', IDS.web, IDS.webProd, undefined).state).toBe('yes');
    expect(state(world, IDS.ci, 'publish', STAGING, DB_PASSWORD)).toBe('yes');
    expect(state(world, IDS.ci, 'publish', PROD, DB_PASSWORD)).toBe('no');
    expect(state(world, 'prn_x', 'edit', DEV, LOG_LEVEL)).toBe('yes');
  });
});

describe('all-projects rules from the listings (#1446)', () => {
  it('reads project_mode all as all projects, with the expanded folder items evaluated per project', () => {
    const where = (project: string) => ({ project, folder: 'db' });
    const [rule] = rulesFromServer([
      {
        id: 'rul_all',
        principal_id: IDS.chen,
        capability: 'edit',
        other_projects: false,
        where: {
          project_mode: 'all',
          projects: [PAY, IDS.web],
          environments: { mode: 'all', items: [] },
          keys: { mode: 'all', items: [where(PAY), where(IDS.web)] },
        },
      },
    ]);
    expect(rule?.projects).toBe('*');
    const world = { ...makeWorld(), rules: rule === undefined ? [] : [rule] };
    expect(state(world, IDS.chen, 'edit', PROD, STRIPE_SECRET)).toBe('yes');
    expect(state(world, IDS.chen, 'edit', PROD, DB_PASSWORD)).toBe('excepted');
    expect(reaching(world, IDS.chen, 'edit', IDS.web, IDS.webProd, undefined).state).not.toBe('no');
  });

  it('keeps a rule without project_mode, from a server before revision 21, on its listed projects', () => {
    const [rule] = rulesFromServer([
      {
        id: 'rul_old',
        principal_id: IDS.chen,
        capability: 'read',
        other_projects: false,
        where: { projects: [PAY], environments: { mode: 'all', items: [] }, keys: { mode: 'all', items: [] } },
      },
    ]);
    expect(rule?.projects).toEqual([PAY]);
  });

  it('creates over the listed projects with project_mode all, the folders repeated under each (R2)', () => {
    const picked = toggleAllProjects(
      {
        ...newRule(IDS.chen),
        perms: ['edit'],
        projects: [PAY],
        envs: { mode: 'only', items: [{ project: PAY, environment: STAGING }] },
        keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }, { project: PAY, key: IDS.stripeSecret }] },
      },
      [PAY, IDS.web],
    );
    expect(picked.projects).toBe('*');
    // Its environments stay, by name (#1447): bound, they cover staging wherever it exists.
    expect(() => createBody(picked, 'edit', [PAY, IDS.web])).toThrow('by name');
    const bound = bindEnvNames(makeWorld(), picked);
    expect(bound.envs).toEqual({ mode: 'only', names: ['staging'], items: [{ project: PAY, environment: STAGING }] });
    expect(createBody(bound, 'edit', [PAY, IDS.web])).toEqual({
      principal: IDS.chen,
      capability: 'edit',
      where: {
        project_mode: 'all',
        projects: [PAY, IDS.web],
        environments: { mode: 'only', names: ['staging'], items: [] },
        keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }, { project: IDS.web, folder: 'db' }] },
      },
    });
    // Without the listed projects there is nothing to send.
    expect(() => createBody(bound, 'edit')).toThrow();
  });

  it('round-trips: a listed all-projects rule saves back as the same create', () => {
    const [rule] = rulesFromServer([
      {
        id: 'rul_all',
        principal_id: IDS.chen,
        capability: 'edit',
        other_projects: false,
        where: {
          project_mode: 'all',
          projects: [PAY, IDS.web],
          environments: { mode: 'all', items: [] },
          keys: { mode: 'only', items: [{ project: PAY, folder: 'db' }, { project: IDS.web, folder: 'db' }] },
        },
      },
    ]);
    if (rule === undefined) throw new Error('no rule');
    expect(createBody(rule, 'edit', [PAY, IDS.web]).where).toEqual({
      project_mode: 'all',
      projects: [PAY, IDS.web],
      environments: { mode: 'all', names: [], items: [] },
      keys: { mode: 'only', items: [{ project: PAY, folder: 'db' }, { project: IDS.web, folder: 'db' }] },
    });
  });

  it('leaving all projects keeps the environment names', () => {
    // An except name dropped here would widen the rule (#1447).
    const all = toggleAllProjects(
      { ...newRule(IDS.chen), envs: { mode: 'all', items: [], names: ['prod'] }, keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }] } },
      [PAY, IDS.web],
    );
    expect(toggleAllProjects(all, [PAY, IDS.web])).toMatchObject({ projects: [], envs: { mode: 'all', names: ['prod'], items: [] }, keys: ALL });
    // Without names (a legacy grant), the items are the names and stay.
    const legacy: Rule = { ...all, envs: { mode: 'all', items: [{ project: PAY, environment: STAGING }] } };
    expect(toggleAllProjects(legacy, [PAY, IDS.web]).envs).toEqual(legacy.envs);
    expect(toggleProject(legacy, IDS.web).envs).toEqual(legacy.envs);
    // Picking one project keeps the names and that project's folders.
    expect(toggleProject(all, IDS.web)).toMatchObject({
      projects: [IDS.web],
      envs: { mode: 'all', names: ['prod'], items: [] },
      keys: { mode: 'all', items: [{ project: IDS.web, folder: 'db' }] },
    });
  });
});

describe('evaluation, as the server decides it', () => {
  it('an except narrows only its own rule', () => {
    const world = makeWorld();
    // Bob: Publisher and Reveal except prod, plus See on prod.
    expect(state(world, IDS.bob, 'read', PROD, DB_PASSWORD)).toBe('yes');
    expect(reaching(world, IDS.bob, 'edit', PAY, PROD, DB_PASSWORD)).toMatchObject({ state: 'excepted', why: 'except prod' });
    expect(state(world, IDS.bob, 'edit', STAGING, DB_PASSWORD)).toBe('yes');
  });

  it('an only-environments rule reaches nothing in a project it names no environment of', () => {
    const world = only([{ perms: ['edit'], projects: [PAY, IDS.web], envs: { mode: 'only', items: [{ project: PAY, environment: PROD }] }, keys: ALL }]);
    expect(state(world, IDS.chen, 'edit', PROD, DB_PASSWORD)).toBe('yes');
    expect(reaching(world, IDS.chen, 'edit', IDS.web, IDS.webProd, undefined).state).toBe('no');
  });

  it('a folder except covers its subfolders; an only-pick matches the folder exactly', () => {
    const nested: Key = { id: 'key_nested', name: 'REPLICA_PASSWORD', folder: 'db/replica', secret: true };
    const except = only([{ perms: ['read', 'reveal'], projects: [PAY], envs: ALL, keys: ALL }, { perms: ['edit'], projects: [PAY], envs: ALL, keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }] } }]);
    expect(reaching(except, IDS.chen, 'edit', PAY, PROD, nested)).toMatchObject({ state: 'excepted', why: 'except db/' });
    expect(state(except, IDS.chen, 'edit', PROD, DB_PASSWORD)).toBe('excepted');
    expect(state(except, IDS.chen, 'edit', PROD, LOG_LEVEL)).toBe('yes');

    const onlyPick = only([{ perms: ['edit'], projects: [PAY], envs: ALL, keys: { mode: 'only', items: [{ project: PAY, folder: 'db' }] } }]);
    expect(state(onlyPick, IDS.chen, 'edit', PROD, DB_PASSWORD)).toBe('yes');
    expect(state(onlyPick, IDS.chen, 'edit', PROD, nested)).toBe('no');

    // The root folder has no subfolders: excepting it leaves out only root keys.
    const root: Key = { id: 'key_root', name: 'ROOT', folder: '', secret: false };
    const rootExcept = only([{ perms: ['edit'], projects: [PAY], envs: ALL, keys: { mode: 'all', items: [{ project: PAY, folder: '' }] } }]);
    expect(state(rootExcept, IDS.chen, 'edit', PROD, root)).toBe('excepted');
    expect(state(rootExcept, IDS.chen, 'edit', PROD, DB_PASSWORD)).toBe('yes');
  });

  it('a single-key pick follows the key id through a rename and a move', () => {
    const world = makeWorld();
    expect(state(world, IDS.chen, 'reveal', STAGING, STRIPE_SECRET)).toBe('yes');
    const moved: Key = { ...STRIPE_SECRET, name: 'STRIPE_API_KEY', folder: 'app' };
    expect(state(world, IDS.chen, 'reveal', STAGING, moved)).toBe('yes');
    // Edit was a folder pick on stripe/, so it stays with the folder.
    expect(state(world, IDS.chen, 'edit', STAGING, STRIPE_SECRET)).toBe('yes');
    expect(state(world, IDS.chen, 'edit', STAGING, moved)).toBe('no');
  });

  it('a key leaving an excepted folder widens access', () => {
    const world = makeWorld();
    expect(reaching(world, IDS.dana, 'reveal', PAY, PROD, DB_PASSWORD)).toMatchObject({ state: 'excepted', why: 'except db/' });
    expect(state(world, IDS.dana, 'reveal', PROD, { ...DB_PASSWORD, folder: 'app' })).toBe('yes');
  });

  it('a key-narrowed rule counts only for a permission checked against one key', () => {
    const world = makeWorld();
    // Dana's Reveal history excludes db/, but reaches the config key outside that folder.
    expect(reaching(world, IDS.dana, 'reveal-history', PAY, PROD, LOG_LEVEL)).toMatchObject({ state: 'yes' });
    expect(state(world, IDS.dana, 'reveal-history', PROD, DB_PASSWORD)).toBe('excepted');
    // Asked for the whole environment, Chen's single-key Reveal does not count.
    expect(state(world, IDS.chen, 'reveal', STAGING, undefined)).toBe('excepted');
    expect(state(world, IDS.chen, 'reveal', STAGING, STRIPE_SECRET)).toBe('yes');
  });

  it('Manage access follows its rule selector; a broader grant adds to it', () => {
    const world = makeWorld();
    const aliceFolder = rulesOf(world, IDS.alice)[1];
    expect(aliceFolder?.perms).toContain('manage-members');
    expect(state(world, IDS.alice, 'manage-members', PROD, DB_PASSWORD)).toBe('yes');
    expect(state(world, IDS.alice, 'manage-members', PROD, LOG_LEVEL)).toBe('no');
    expect(state(world, IDS.alice, 'manage-members', DEV, DB_PASSWORD)).toBe('no');
    expect(state(world, IDS.sam, 'manage-members', PROD, DB_PASSWORD)).toBe('yes');
  });

  it('See ignores key limits while Publish keeps them and environment limits apply to both', () => {
    const world = only([{ perms: ['read', 'publish'], projects: [PAY], envs: { mode: 'only', items: [{ project: PAY, environment: STAGING }] }, keys: { mode: 'only', items: [{ project: PAY, key: IDS.dbPassword }] } }]);
    expect(state(world, IDS.chen, 'read', STAGING, LOG_LEVEL)).toBe('yes');
    expect(state(world, IDS.chen, 'read', STAGING)).toBe('yes');
    expect(state(world, IDS.chen, 'publish', STAGING, DB_PASSWORD)).toBe('yes');
    expect(state(world, IDS.chen, 'publish', STAGING, LOG_LEVEL)).toBe('no');
    expect(state(world, IDS.chen, 'publish', STAGING)).toBe('excepted');
    expect(state(world, IDS.chen, 'read', PROD, DB_PASSWORD)).toBe('no');
    expect(state(world, IDS.chen, 'publish', PROD, DB_PASSWORD)).toBe('no');
  });

  it('a key except never removes See, but removes Publish and Manage access on that key', () => {
    const world = only([{ perms: ['read', 'publish', 'manage-members'], projects: [PAY], envs: ALL, keys: { mode: 'all', items: [{ project: PAY, key: IDS.dbPassword }] } }]);
    expect(state(world, IDS.chen, 'read', PROD, DB_PASSWORD)).toBe('yes');
    for (const id of ['publish', 'manage-members'] satisfies PermId[]) {
      expect(state(world, IDS.chen, id, PROD, DB_PASSWORD)).toBe('excepted');
      expect(state(world, IDS.chen, id, PROD, LOG_LEVEL)).toBe('yes');
    }
  });

  it('Define keys follows its key and environment selectors', () => {
    const world = makeWorld();
    // Alice's folder rule admits db keys in staging and prod, while dev stays outside.
    expect(state(world, IDS.alice, 'definitions-edit', PROD, DB_PASSWORD)).toBe('yes');
    expect(state(world, IDS.alice, 'definitions-edit', DEV, DB_PASSWORD)).toBe('no');
    expect(state(world, IDS.alice, 'definitions-edit', PROD, LOG_LEVEL)).toBe('no');
    const folder = only([{ perms: ['definitions-edit'], projects: [PAY], envs: ALL, keys: { mode: 'only', items: [{ project: PAY, folder: 'db' }] } }]);
    expect(state(folder, IDS.chen, 'definitions-edit', DEV, DB_PASSWORD)).toBe('yes');
    expect(state(folder, IDS.chen, 'definitions-edit', DEV, LOG_LEVEL)).toBe('no');
    const excepted = only([{ perms: ['definitions-edit'], projects: [PAY], envs: { mode: 'all', items: [{ project: PAY, environment: PROD }] }, keys: ALL }]);
    expect(reaching(excepted, IDS.chen, 'definitions-edit', PAY, DEV, LOG_LEVEL)).toMatchObject({ state: 'yes' });
    expect(reaching(excepted, IDS.chen, 'definitions-edit', PAY, PROD, LOG_LEVEL)).toMatchObject({ state: 'excepted', why: 'except prod' });
  });

  it('a rule drops what its shape cannot carry', () => {
    const narrowed = { perms: ['read', 'pin', 'edit'] satisfies PermId[], envs: ALL, keys: { mode: 'only' as const, items: [{ project: PAY, folder: 'db' }] } };
    expect(effective(narrowed)).toEqual(['read', 'edit']);
  });
});

describe('reach and saving', () => {
  it('counts what a rule reaches, and says when keys cannot be counted', () => {
    const world = makeWorld();
    const aliceFolder = rulesOf(world, IDS.alice)[1];
    if (aliceFolder === undefined) throw new Error('no rule');
    // Its only list is the names staging and prod, which a later environment can carry.
    expect(reachOf(world, aliceFolder)).toEqual({ environments: 2, keys: 3, secrets: 2, protectedEnvs: 1, grows: { projects: false, environments: { every: false, named: ['prod', 'staging'] } } });
    expect(reachOf(makeWorld({ readable: false }), aliceFolder)).toMatchObject({ environments: 2, keys: null, secrets: null });
  });

  it('binds a listed rule by its names in every project, not by the items one listing returned', () => {
    const world = makeWorld();
    // An all-projects rule read from the payments listing carries only payments' prod.
    const listed = (mode: 'all' | 'only'): Rule => ({
      ...newRule(IDS.chen),
      perms: ['read'],
      projects: '*',
      envs: { mode, names: ['prod'], items: [{ project: PAY, environment: PROD }] },
    });
    expect(reach(world, listed('all'), 'read', IDS.web, IDS.webProd, undefined)).toMatchObject({ hit: true, ok: false });
    expect(reach(world, listed('all'), 'read', IDS.web, IDS.webDev, undefined)).toEqual({ hit: true, ok: true });
    expect(reach(world, listed('only'), 'read', IDS.web, IDS.webProd, undefined)).toEqual({ hit: true, ok: true });
    expect(reachOf(world, listed('only')).environments).toBe(2);
    // The note under a Who can...? answer matches by name too.
    const asked = { ...world, rules: [listed('all')] };
    expect(reaching(asked, IDS.chen, 'read', IDS.web, IDS.webProd, undefined)).toMatchObject({ state: 'excepted', why: 'except prod' });
    expect(reaching(asked, IDS.chen, 'read', IDS.web, IDS.webDev, undefined).state).toBe('yes');
    // A legacy grant has no names: its items alone, so web's prod stays out.
    const legacy: Rule = { ...listed('only'), envs: { mode: 'only', items: [{ project: PAY, environment: PROD }] } };
    expect(reach(world, legacy, 'read', IDS.web, IDS.webProd, undefined)).toEqual({ hit: false });
  });

  it('says an only list of names includes environments named so later', () => {
    const world = makeWorld();
    const rule = (envs: Rule['envs']): Rule => ({ ...newRule(IDS.chen), perms: ['read'], projects: [PAY, IDS.web], envs });
    const text = (r: Rule) => reachText(reachOf(world, r));
    const named = rule({ mode: 'only', names: ['staging'], items: [{ project: PAY, environment: STAGING }] });
    expect(reachOf(world, named).grows).toEqual({ projects: false, environments: { every: false, named: ['staging'] } });
    expect(text(named)).toContain('new environments named staging included');
    expect(reachOf(world, rule({ mode: 'only', names: [], items: [] })).grows).toBeNull();
    expect(reachOf(world, rule({ mode: 'only', items: [{ project: PAY, environment: STAGING }] })).grows).toBeNull();
    expect(text(rule({ mode: 'all', names: ['prod'], items: [] }))).toContain('new environments included, except those named prod');
    // Over all projects it grows both ways: by later projects and by later environments it names.
    const everywhere = { ...named, projects: '*' as const };
    expect(reachOf(world, everywhere).grows).toEqual({ projects: true, environments: { every: false, named: ['staging'] } });
    expect(text(everywhere)).toContain('new projects and environments named staging included');
    expect(text({ ...everywhere, envs: ALL })).toContain('new projects and environments included');
    expect(reachOf(world, { ...everywhere, envs: { mode: 'only', names: [], items: [] } }).grows).toBeNull();
  });

  it('a disabled rule reaches nothing, whatever its selectors say (#1447)', () => {
    const world = only([{ perms: ['read', 'reveal'], projects: [PAY], envs: { mode: 'all', names: [], items: [] }, keys: { mode: 'all', items: [] }, fault: 'Disabled by the upgrade' }]);
    const [disabled] = rulesOf(world, IDS.chen);
    if (disabled === undefined) throw new Error('no rule');
    expect(reach(world, disabled, 'read', PAY, PROD, undefined)).toEqual({ hit: false });
    expect(state(world, IDS.chen, 'read', PROD)).toBe('no');
    expect(reachOf(world, disabled)).toMatchObject({ environments: 0, keys: 0, secrets: 0, protectedEnvs: 0, grows: null });
    // The same rule working reaches every environment.
    const { fault: _, ...working } = disabled;
    expect(reach(world, working, 'read', PAY, PROD, undefined)).toEqual({ hit: true, ok: true });
  });

  it('with the Where unchanged, a save moves only the permissions that changed', () => {
    const world = makeWorld();
    const [publisher] = rulesOf(world, IDS.alice);
    if (publisher === undefined || publisher.source.kind !== 'rule') throw new Error('no rule');
    const pinId = publisher.source.parts.find((p) => p.perm === 'pin')?.id;
    expect(savePlan(publisher, { ...publisher, perms: ['read', 'edit', 'publish', 'reveal'] })).toEqual({ create: ['reveal'], revoke: [pinId] });
  });

  it('with a new Where, a save creates the whole rule and revokes the old one', () => {
    const world = makeWorld();
    const [publisher] = rulesOf(world, IDS.alice);
    if (publisher === undefined || publisher.source.kind !== 'rule') throw new Error('no rule');
    const draft: Rule = { ...publisher, envs: { mode: 'all', items: [{ project: PAY, environment: PROD }] } };
    expect(savePlan(publisher, draft)).toEqual({ create: ['read', 'edit', 'publish', 'pin'], revoke: publisher.source.parts.map((p) => p.id) });
    expect(savePlan(null, { ...newRule(IDS.chen), projects: [PAY] })).toEqual({ create: ['read'], revoke: [] });
  });

  it('spells the create body the way the API reads it', () => {
    const draft: Rule = {
      ...newRule(IDS.chen),
      perms: ['edit'],
      projects: [PAY],
      envs: { mode: 'only', items: [{ project: PAY, environment: STAGING }] },
      keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }, { project: PAY, key: IDS.stripeSecret }] },
    };
    expect(createBody(draft, 'edit')).toEqual({
      principal: IDS.chen,
      capability: 'edit',
      where: {
        projects: [PAY],
        environments: { mode: 'only', items: [{ project: PAY, environment: STAGING }] },
        keys: { mode: 'all', items: [{ project: PAY, folder: 'db' }, { project: PAY, key: IDS.stripeSecret }] },
      },
    });
    // Every environment goes as no names, not as an old client's empty items (#1447).
    expect(createBody({ ...draft, envs: { mode: 'all', items: [] } }, 'edit').where.environments).toEqual({ mode: 'all', names: [], items: [] });
  });
});

describe('where labels', () => {
  const label = (id: string) => ({ p1: 'payments', p2: 'web' })[id] ?? id;
  it('a name picked in every project of the rule reads once, keeping any flag', () => {
    expect(
      mergeByName(
        [
          { project: 'p1', name: 'prod', flag: true },
          { project: 'p2', name: 'prod', flag: false },
        ],
        ['p1', 'p2'],
        label,
      ),
    ).toEqual([{ label: 'prod', flag: true }]);
  });
  it('a name picked in only some projects is qualified by project', () => {
    expect(mergeByName([{ project: 'p1', name: 'prod', flag: true }], ['p1', 'p2'], label)).toEqual([{ label: 'payments/prod', flag: true }]);
  });
  it('a one-project rule never qualifies', () => {
    expect(mergeByName([{ project: 'p1', name: 'db/', flag: false }], ['p1'], label)).toEqual([{ label: 'db/', flag: false }]);
  });
});

describe('machine rules (D11)', () => {
  const where = { projects: [PAY], envs: { mode: 'only' as const, items: [{ project: PAY, environment: STAGING }] }, keys: ALL };
  it('pins what each class may hold to internal/domain CheckMachineRule', () => {
    const fixture = z
      .object({ machine_rule_capabilities: z.record(z.string(), z.array(z.string())) })
      .parse(JSON.parse(readFileSync(new URL('../../../../internal/domain/testdata/capabilities.json', import.meta.url), 'utf8')));
    expect(Object.keys(fixture.machine_rule_capabilities).sort()).toEqual(['automation', 'workload']);
    for (const machine of ['workload', 'automation'] as const) {
      const held = PERMS.map((p) => p.id).filter((id) => allowed(id, where, machine));
      expect(held.sort()).toEqual(fixture.machine_rule_capabilities[machine]);
    }
  });
  it('a permission the class may not hold is refused with its reason, before any Where reason', () => {
    expect(availability('edit', where, 'workload')).toEqual({ ok: false, why: 'Not for a workload account: it holds See only.' });
    expect(availability('manage-identities', where, 'automation')).toEqual({ ok: false, why: machineRefusal('manage-identities', 'automation') });
    expect(machineRefusal('reveal', 'automation')).toContain('environment grant');
    expect(machineRefusal('reveal', undefined)).toBeUndefined();
  });
  it('effective drops what the class may not hold', () => {
    expect(effective({ ...where, perms: ['read', 'edit', 'reveal'] }, 'workload')).toEqual(['read']);
    expect(effective({ ...where, perms: ['read', 'edit', 'reveal'] })).toEqual(['read', 'edit', 'reveal']);
  });
  it('a machine rule names one project, no keys, and a workload lists its environments', () => {
    expect(machineWhereRefusal(where, 'workload')).toBeUndefined();
    expect(machineWhereRefusal({ ...where, envs: ALL }, 'workload')).toContain('lists its environments');
    expect(machineWhereRefusal({ ...where, envs: ALL }, 'automation')).toBeUndefined();
    expect(machineWhereRefusal({ ...where, projects: [PAY, IDS.web] }, 'automation')).toContain('own project');
    expect(machineWhereRefusal({ ...where, keys: { mode: 'only', items: [{ project: PAY, folder: 'db' }] } }, 'automation')).toContain('every key');
    expect(machineWhereRefusal({ ...where, projects: [PAY, IDS.web] }, undefined)).toBeUndefined();
  });
});

it('re-derives an all-projects rule over the current project list (#1446)', () => {
  const rule = { ...newRule(IDS.chen), projects: '*' as const, keys: { mode: 'all' as const, items: [{ project: IDS.payments, folder: 'db' }] } };
  expect(overProjects(rule, [IDS.payments, IDS.web]).keys.items).toEqual([
    { project: IDS.payments, folder: 'db' },
    { project: IDS.web, folder: 'db' },
  ]);
  const named = { ...newRule(IDS.chen), projects: [IDS.payments] };
  expect(overProjects(named, [IDS.payments, IDS.web])).toBe(named);
  // The create body uses the list as it is at save time, not the draft's copy.
  expect(createBody(rule, 'edit', [IDS.payments, IDS.web]).where.keys.items).toHaveLength(2);
});

it('keeps an all-projects rule unchanged when there is no project to spread it over (#1446)', () => {
  const rule = { ...newRule(IDS.chen), projects: '*' as const, keys: { mode: 'all' as const, items: [{ project: IDS.payments, folder: 'db' }] } };
  expect(overProjects(rule, [])).toBe(rule);
});

describe("an all-projects rule from a project's listing (#1446)", () => {
  // A project's listing spreads the rule's folders over that project only
  // (other_projects true); the server applies them in every project.
  const [rule] = rulesFromServer([
    {
      id: 'rul_all',
      principal_id: IDS.chen,
      capability: 'edit',
      other_projects: true,
      where: {
        project_mode: 'all',
        projects: [IDS.payments],
        environments: { mode: 'all', items: [] },
        keys: { mode: 'all', items: [{ project: IDS.payments, folder: 'app' }] },
      },
    },
  ]);
  if (rule === undefined) throw new Error('no rule');
  const world = { ...makeWorld(), rules: [rule] };
  const webSecret = WEB_KEYS.find((k) => k.name === 'COOKIE_SECRET');
  if (webSecret === undefined) throw new Error('no web key');

  it('excepts the folder in every covered project, not only the listed one', () => {
    expect(reaching(world, IDS.chen, 'edit', IDS.web, IDS.webProd, webSecret).state).toBe('excepted');
    expect(reaching(world, IDS.chen, 'edit', IDS.payments, IDS.payProd, STRIPE_SECRET).state).toBe('yes');
    // Every web key is in app/, so the rule reaches none of them; payments
    // keeps its six keys outside app/.
    expect(reachOf(world, rule).keys).toBe(PAYMENTS_KEYS.filter((k) => k.folder !== 'app').length);
  });

});

describe('environments by name (#1447)', () => {
  const world = makeWorld();
  const server = (envs: { mode: 'all' | 'only'; names?: string[]; items: { project: string; environment: string }[] }, fault?: string) => ({
    id: `rul_${fault === undefined ? 'ok' : 'off'}`,
    principal_id: IDS.chen,
    capability: 'edit' as const,
    other_projects: false,
    ...(fault === undefined ? {} : { fault }),
    where: { projects: [PAY, IDS.web], environments: envs, keys: { mode: 'all' as const, items: [] } },
  });

  it('reads the names and saves them back, a name no environment carries included', () => {
    const [rule] = rulesFromServer([server({ mode: 'only', names: ['prod', 'qa'], items: [{ project: PAY, environment: PROD }, { project: IDS.web, environment: IDS.webProd }] })]);
    if (rule === undefined) throw new Error('no rule');
    expect(unmatchedEnvNames(world, rule)).toEqual(['qa']);
    expect(createBody(bindEnvNames(world, rule), 'edit').where.environments).toEqual({ mode: 'only', names: ['prod', 'qa'], items: [] });
    // Unpicking prod drops it; qa, picked by no chip, stays.
    expect(pickEnvs(world, rule, { mode: 'only', items: [] }).envs.names).toEqual(['qa']);
  });

  it('never drops an except name through a project change or turns it into an only name', () => {
    // except staging over web, which has no staging: the name matches nothing yet.
    const rule: Rule = { ...newRule(IDS.chen), projects: [IDS.web], envs: { mode: 'all', items: [], names: ['staging'] } };
    // Adding payments, which has staging, keeps it out there.
    const added = bindEnvNames(world, toggleProject(rule, PAY));
    expect(added.envs).toEqual({ mode: 'all', names: ['staging'], items: [{ project: PAY, environment: STAGING }] });
    // Removing payments again keeps the name.
    expect(bindEnvNames(world, toggleProject(added, PAY)).envs).toEqual({ mode: 'all', names: ['staging'], items: [] });
    // Over all projects it stays as well.
    expect(envNamesOf(world, toggleAllProjects(rule, [PAY, IDS.web]))).toEqual(['staging']);
    // Switching to Only… starts afresh: the except name does not become an only one.
    expect(pickEnvs(world, rule, { mode: 'only', items: [] }).envs).toEqual({ mode: 'only', names: [], items: [] });
  });

  it('a project added to the rule brings its same-named environments', () => {
    const rule: Rule = { ...newRule(IDS.chen), projects: [PAY], envs: { mode: 'all', items: [{ project: PAY, environment: PROD }] } };
    const bound = bindEnvNames(world, toggleProject(rule, IDS.web));
    expect(bound.envs).toEqual({ mode: 'all', names: ['prod'], items: [{ project: PAY, environment: PROD }, { project: IDS.web, environment: IDS.webProd }] });
  });

  it('a rule without names (a legacy grant) still sends its items', () => {
    const rule: Rule = { ...newRule(IDS.chen), projects: [PAY], envs: { mode: 'only', items: [{ project: PAY, environment: PROD }] } };
    expect(createBody(rule, 'edit').where.environments).toEqual({ mode: 'only', items: [{ project: PAY, environment: PROD }] });
  });

  it('a rule the upgrade disabled keeps its reason and never merges with a working one', () => {
    const envs = { mode: 'only' as const, names: [], items: [] };
    const rules = rulesFromServer([server(envs), server(envs, 'Disabled by the upgrade to environment names: prod is named differently across projects.')]);
    expect(rules).toHaveLength(2);
    expect(rules.map((r) => r.fault)).toEqual([undefined, 'Disabled by the upgrade to environment names: prod is named differently across projects.']);
  });

  it('disabled rules with different reasons stay apart', () => {
    const envs = { mode: 'only' as const, names: [], items: [] };
    const rules = rulesFromServer([server(envs, 'Reason one.'), { ...server(envs, 'Reason two.'), id: 'rul_off2', capability: 'read' as const }]);
    expect(rules.map((r) => r.fault)).toEqual(['Reason one.', 'Reason two.']);
  });
});

describe('keyScopeText', () => {
  it('reads a widening gain narrowed by its key selector', () => {
    expect(keyScopeText({ mode: 'only', items: [{ project: IDS.payments, folder: 'db' }] })).toBe('only db/');
    expect(keyScopeText({ mode: 'all', items: [{ project: IDS.payments, folder: '' }, { project: IDS.payments, key: 'key_1' }] })).toBe('all except (no folder), key_1');
  });
});

describe("the server's answers across environments (#1474)", () => {
  // Two environments of one project, as `rule.resolve` answered them.
  const answer = (name: string) =>
    zAccessResolution.parse(JSON.parse(readFileSync(new URL(`../../../../internal/cli/testdata/who-can-${name}.json`, import.meta.url), 'utf8')));
  const prod = answer('reveal');
  const other = answer('reveal-unprotected');
  const ids = (holders: readonly { principal_id: string }[]) => holders.map((h) => h.principal_id.slice(-2)).sort();

  it('holds in all of them, in a part, or Reveal without See', () => {
    expect(ids(prod.needs_see)).toEqual(['23']);
    expect(ids(other.needs_see)).toEqual([]);
    const { whole, part, blind } = acrossEnvironments([prod, other]);
    expect(ids(whole)).toEqual(['24', '63']);
    expect(ids(part)).toEqual(['22', '23']);
    expect(ids(blind.map((b) => b.holder))).toEqual(['23']);
    // Only where See is missing: the other environment's See is not denied.
    expect(blind.map((b) => b.environments)).toEqual([[prod.environment]]);
  });

  it('is all or nothing over one environment', () => {
    const { whole, part } = acrossEnvironments([prod]);
    expect(ids(whole)).toEqual(ids(prod.can));
    expect(part).toEqual([]);
  });
});
