import { describe, expect, it } from 'vitest';

import { ApiError } from './client.ts';
import {
  allowedNetworksFailureText,
  createServiceAccountFailureText,
  createServiceAccountRefusalText,
  deleteServiceAccountFailureText,
  deleteServiceAccountRefusalText,
  expiryLabel,
  grantableFor,
  grantSubmittable,
  grantWideningReach,
  lastRefusedLabel,
  lastUsedLabel,
  lockoutWarning,
  parseNetworks,
  postStateReach,
  pullRequestRefusal,
  scopeOf,
  serviceAccountNameRefusal,
  setupJourney,
  type Grant,
  type MachineCredential,
} from './identities.ts';
import { WideningReauthFailure } from './rules.ts';

/**
 * The machine-access surface's derivations (#67).
 *
 * These are the pieces where a wrong answer is a SECURITY statement rather than
 * a layout bug: which environments a service account reaches, whether the mint
 * needs a disclosure ceremony, and whether a pull-request identity is being
 * bound. Each is a pure function precisely so it can be pinned here rather than
 * inferred from a screenshot.
 */

const ENVS = [
  { id: 'env_dev', name: 'development' },
  { id: 'env_prod', name: 'production' },
];

const grant = (
  principal: string,
  capability: string,
  scope: { project_id?: string; environment_id?: string },
): Grant => ({
  id: 'gr_00000000-0000-0000-0000-000000000000',
  principal_id: principal,
  capability,
  scope: { org_id: 'org_x', project_id: 'prj_x', ...scope },
  origins: [],
  created_at: '2026-08-13T00:00:00Z',
});

describe('scopeOf', () => {
  it('reads one environment-scoped grant as reach on that environment only', () => {
    const scope = scopeOf([grant('mp_a', 'read', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    expect(scope).toEqual([
      { id: 'env_dev', name: 'development', read: true, reveal: false, revealHistory: false, report: false, origins: [] },
      { id: 'env_prod', name: 'production', read: false, reveal: false, revealHistory: false, report: false, origins: [] },
    ]);
  });

  it('carries every origin behind the rows that reach an environment, once each', () => {
    const manual = { kind: 'manual', subject: 'usr_admin' };
    const scim = { kind: 'scim', subject: 'group:platform' };
    const scope = scopeOf(
      [
        { ...grant('mp_a', 'read', { environment_id: 'env_dev' }), origins: [manual, scim] },
        { ...grant('mp_a', 'reveal', { environment_id: 'env_dev' }), origins: [manual] },
      ],
      'mp_a',
      ENVS,
    );
    expect(scope[0]?.origins).toEqual([manual, scim]);
    expect(scope[1]?.origins).toEqual([]);
  });

  it('carries the origins of a report-delivery-status row that reaches alone', () => {
    const manual = { kind: 'manual', subject: 'usr_admin' };
    const scope = scopeOf(
      [{ ...grant('mp_a', 'report-delivery-status', { environment_id: 'env_prod' }), origins: [manual] }],
      'mp_a',
      ENVS,
    );
    expect(scope[1]).toMatchObject({ read: false, report: true, origins: [manual] });
  });

  it('lets a project-scoped grant reach every environment beneath it', () => {
    // The ordinary downward inheritance. A listing confined to one project has
    // no wider row, so an absent environment_id can only mean project scope.
    const scope = scopeOf([grant('mp_a', 'read', {})], 'mp_a', ENVS);
    expect(scope.every((s) => s.read)).toBe(true);
  });

  it('never reads another principal\'s grant as this one\'s', () => {
    const scope = scopeOf([grant('mp_other', 'read', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    expect(scope.some((s) => s.read)).toBe(false);
  });
});

describe('postStateReach', () => {
  it('includes historical-only reach and combines both classes once per environment', () => {
    const scope = scopeOf([
      grant('mp_a', 'read', { environment_id: 'env_dev' }),
      grant('mp_a', 'reveal-history', { environment_id: 'env_dev' }),
      grant('mp_a', 'read', { environment_id: 'env_prod' }),
      grant('mp_a', 'reveal', { environment_id: 'env_prod' }),
      grant('mp_a', 'reveal-history', { environment_id: 'env_prod' }),
    ], 'mp_a', ENVS);
    expect(postStateReach(scope)).toEqual([
      { id: 'env_dev', name: 'development', current: false, historical: true },
      { id: 'env_prod', name: 'production', current: true, historical: true },
    ]);
  });

  it('requires read for historical reach as well as current reach', () => {
    const scope = scopeOf([grant('mp_a', 'reveal-history', {})], 'mp_a', ENVS);
    expect(postStateReach(scope)).toEqual([]);
  });
  it('is empty without reveal, however read is granted', () => {
    // The state every workload principal is in today: the permission model's
    // machine allowlist admits `read` and nothing else, so nothing this
    // account holds reaches plaintext and the mint's disclosure conjunct is
    // vacuous.
    const scope = scopeOf([grant('mp_a', 'read', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    expect(postStateReach(scope)).toEqual([]);
  });

  it('is empty with reveal but no read: no delivery means no plaintext', () => {
    const scope = scopeOf([grant('mp_a', 'reveal', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    expect(postStateReach(scope)).toEqual([]);
  });

  it('names the environment when both are held', () => {
    const scope = scopeOf(
      [
        grant('mp_a', 'read', { environment_id: 'env_dev' }),
        grant('mp_a', 'reveal', { environment_id: 'env_dev' }),
      ],
      'mp_a',
      ENVS,
    );
    expect(postStateReach(scope).map((s) => s.name)).toEqual(['development']);
  });
});

describe('grantWideningReach', () => {
  it('counts a read the account already holds through an access rule', () => {
    const scope = scopeOf([], 'mp_a', ENVS);
    expect(grantWideningReach(scope, 'env_dev', 'read', ['env_dev'])).toEqual([]);
    expect(grantWideningReach(scope, 'env_dev', 'reveal', ['env_dev'])).toEqual([
      { id: 'env_dev', name: 'development', current: true, historical: false },
    ]);
  });

  it('restoring read newly reaches historical-only plaintext', () => {
    const scope = scopeOf([grant('mp_a', 'reveal-history', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    expect(grantWideningReach(scope, 'env_dev', 'read')).toEqual([
      { id: 'env_dev', name: 'development', current: false, historical: true },
    ]);
  });

  it('does not let existing historical reach hide a new current disclosure delta', () => {
    const scope = scopeOf([
      grant('mp_a', 'read', { environment_id: 'env_dev' }),
      grant('mp_a', 'reveal-history', { environment_id: 'env_dev' }),
    ], 'mp_a', ENVS);
    expect(grantWideningReach(scope, 'env_dev', 'reveal')).toEqual([
      { id: 'env_dev', name: 'development', current: true, historical: false },
    ]);
  });

  it('combines two new disclosure classes into one ceremony environment', () => {
    const scope = scopeOf([
      grant('mp_a', 'reveal', { environment_id: 'env_dev' }),
      grant('mp_a', 'reveal-history', { environment_id: 'env_dev' }),
    ], 'mp_a', ENVS);
    expect(grantWideningReach(scope, 'env_dev', 'read')).toEqual([
      { id: 'env_dev', name: 'development', current: true, historical: true },
    ]);
  });
  // The mint's conjunct for a GRANT is the DELTA, not the whole post-state:
  // `checkMachineWidening` computes exactly that server-side, so a client
  // asking for a ceremony over everything the account already reaches would
  // prompt for authority the server never consumes.
  it('names a newly readable environment even with nothing to decrypt', () => {
    // `read` delivers config values (#1630).
    expect(grantWideningReach(scopeOf([], 'mp_a', ENVS), 'env_dev', 'read')).toEqual([
      { id: 'env_dev', name: 'development', current: false, historical: false },
    ]);
  });

  it('names the environment when the read grant completes an existing reveal', () => {
    // `reveal` without `read` reaches nothing; adding `read` is what turns it
    // into a working path to plaintext, and that IS a widening.
    const scope = scopeOf([grant('mp_a', 'reveal', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    expect(grantWideningReach(scope, 'env_dev', 'read').map((s) => s.name)).toEqual(['development']);
  });

  it('is empty when the environment was already reachable', () => {
    const scope = scopeOf(
      [
        grant('mp_a', 'read', { environment_id: 'env_dev' }),
        grant('mp_a', 'reveal', { environment_id: 'env_dev' }),
      ],
      'mp_a',
      ENVS,
    );
    expect(grantWideningReach(scope, 'env_dev', 'read')).toEqual([]);
  });

  it('never widens an environment the grant does not name', () => {
    const scope = scopeOf([grant('mp_a', 'reveal', {})], 'mp_a', ENVS);
    expect(grantWideningReach(scope, 'env_dev', 'read').map((s) => s.id)).toEqual(['env_dev']);
  });
});

describe('grantableFor', () => {
  const scope = scopeOf(
    [
      grant('mp_a', 'read', { environment_id: 'env_dev' }),
      grant('mp_a', 'reveal', { environment_id: 'env_dev' }),
      grant('mp_a', 'read', { environment_id: 'env_prod' }),
    ],
    'mp_a',
    ENVS,
  );

  it('offers read only where the account has none', () => {
    expect(grantableFor(scopeOf([], 'mp_a', ENVS), 'read', false).map((s) => s.id)).toEqual([
      'env_dev',
      'env_prod',
    ]);
    expect(grantableFor(scope, 'read', true)).toEqual([]);
  });

  it('offers reveal only where read is held without reveal, and only under the opt-in', () => {
    expect(grantableFor(scope, 'reveal', true).map((s) => s.id)).toEqual(['env_prod']);
    expect(grantableFor(scope, 'reveal', false)).toEqual([]);
  });

  it('offers report-delivery-status wherever it is not held, read or not', () => {
    // Every environment is read here, so read has nothing left; the report
    // atom is still grantable after the fact, and only where it is not held.
    expect(grantableFor(scope, 'report-delivery-status', false).map((s) => s.id)).toEqual([
      'env_dev',
      'env_prod',
    ]);
    const reporting = scopeOf(
      [grant('mp_a', 'report-delivery-status', { environment_id: 'env_dev' })],
      'mp_a',
      ENVS,
    );
    expect(grantableFor(reporting, 'report-delivery-status', false).map((s) => s.id)).toEqual([
      'env_prod',
    ]);
  });
});

describe('setupJourney', () => {
  it('has no journey for an automation principal', () => {
    expect(setupJourney('automation', [], false)).toBeNull();
  });

  it('waits on the read grant before anything else', () => {
    const steps = setupJourney('workload', scopeOf([], 'mp_a', ENVS), false) ?? [];
    expect(steps.map((s) => s.state)).toEqual(['done', 'next', 'next', 'next', 'blocked']);
    // The act rides on the step that names the gap, and only there.
    expect(steps.map((s) => s.action)).toEqual([
      undefined,
      'grant-read',
      undefined,
      'enable-opt-in',
      undefined,
    ]);
  });

  it('states delivery permission without claiming a successful fetch and gates reveal on opt-in', () => {
    const scope = scopeOf([grant('mp_a', 'read', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    const steps = setupJourney('workload', scope, false) ?? [];
    expect(steps[1]?.title).toBe('read granted: development');
    expect(steps[2]?.state).toBe('done');
    // With the opt-in off the grant API refuses reveal, so the step says so
    // rather than offering a control the server refuses every time.
    expect(steps[3]?.state).toBe('next');
    expect(steps[4]?.state).toBe('blocked');
    expect(steps[2]?.title).toBe('Read grant permits configuration delivery');
    expect(steps[2]?.note).toContain('a successful fetch has not been verified here');
  });

  it('offers the reveal grant once the project has opted in, and closes it once held', () => {
    const reading = scopeOf([grant('mp_a', 'read', { environment_id: 'env_dev' })], 'mp_a', ENVS);
    const steps = setupJourney('workload', reading, true) ?? [];
    expect(steps[3]?.state).toBe('done');
    expect(steps[3]?.action).toBeUndefined();
    expect(steps[4]?.state).toBe('next');
    expect(steps[4]?.title).toBe('Grant reveal on the environments the workload needs');
    expect(steps[4]?.action).toBe('grant-reveal');
    const revealing = scopeOf(
      [
        grant('mp_a', 'read', { environment_id: 'env_dev' }),
        grant('mp_a', 'reveal', { environment_id: 'env_dev' }),
      ],
      'mp_a',
      ENVS,
    );
    const held = setupJourney('workload', revealing, true) ?? [];
    expect(held[4]?.state).toBe('done');
    expect(held[4]?.title).toBe('reveal granted: development');
    expect(held[4]?.action).toBeUndefined();
    const withdrawn = setupJourney('workload', revealing, false) ?? [];
    expect(withdrawn[4]?.state).toBe('blocked');
    expect(withdrawn[4]?.note).toContain('until the opt-in above is on');
  });
});

const credential = (over: Partial<MachineCredential>): MachineCredential => ({
  id: 'mcr_00000000-0000-0000-0000-000000000000',
  kind: 'hikyo-token',
  lifetime: 'finite',
  created_at: '2026-08-01T00:00:00Z',
  created_by: 'pr_00000000-0000-0000-0000-000000000000',
  expiring_soon: false,
  ...over,
});

describe('expiryLabel', () => {
  const now = new Date('2026-08-13T00:00:00Z');

  it('counts the days left and tiers the words, never colour alone', () => {
    expect(expiryLabel(credential({ expires_at: '2026-08-27T00:00:00Z' }), now)).toEqual({
      text: 'expires in 14 days',
      tier: 'warn',
    });
    expect(expiryLabel(credential({ expires_at: '2026-08-20T00:00:00Z' }), now)).toEqual({
      text: 'expires in 7 days',
      tier: 'danger',
    });
    expect(expiryLabel(credential({ expires_at: '2026-10-01T00:00:00Z' }), now)).toEqual({
      text: 'expires in 49 days',
      tier: 'none',
    });
  });

  it('says expired rather than a negative count', () => {
    expect(expiryLabel(credential({ expires_at: '2026-08-01T00:00:00Z' }), now)).toEqual({
      text: 'expired',
      tier: 'danger',
    });
  });

  it('says revoked first, whatever the expiry says', () => {
    const dead = credential({ expires_at: '2026-12-01T00:00:00Z', revoked_at: '2026-08-02T00:00:00Z' });
    expect(expiryLabel(dead, now).text).toBe('revoked');
  });

  it('states an indefinite lifetime as a fact, not as a large number', () => {
    expect(expiryLabel(credential({ lifetime: 'indefinite' }), now)).toEqual({
      text: 'no expiry',
      tier: 'none',
    });
  });
});

describe('lastUsedLabel', () => {
  it('keeps never-used and used-at-the-epoch different facts', () => {
    expect(lastUsedLabel(credential({}))).toBe('never used');
    expect(lastUsedLabel(credential({ last_used_at: '1970-01-01T00:00:00Z' }))).toBe(
      'last used 1970-01-01 00:00 UTC',
    );
  });

  it('says where and when a credential was refused, and nothing if it never was', () => {
    expect(lastRefusedLabel(credential({}))).toBeNull();
    expect(
      lastRefusedLabel(credential({ last_refused_at: '2026-09-21T03:12:44Z', last_refused_address: '203.0.113.9' })),
    ).toBe('refused by the allowed networks 2026-09-21 03:12 UTC from 203.0.113.9');
  });
});

describe('pullRequestRefusal', () => {
  it('refuses both pull-request events by name', () => {
    expect(pullRequestRefusal('pull_request')).toContain('pull_request');
    expect(pullRequestRefusal('pull_request_target')).toContain('pull_request_target');
  });

  it('passes the ordinary events', () => {
    expect(pullRequestRefusal('push')).toBeNull();
    expect(pullRequestRefusal('workflow_dispatch')).toBeNull();
  });

  it('is not fooled by an event that merely contains the word', () => {
    // The rule is about the pinned event being one of exactly two values, not
    // about the string looking pull-request-ish.
    expect(pullRequestRefusal('pull_request_review')).toBeNull();
  });
});

describe('serviceAccountNameRefusal', () => {
  it('refuses an empty name, and only an empty one', () => {
    // The server checks `name == "" || len(name) > 64`, byte-for-byte, no trim.
    // A whitespace-only name is server-legal, so the client does not invent a
    // stricter rule that would refuse what the server accepts.
    expect(serviceAccountNameRefusal('')).not.toBeNull();
    expect(serviceAccountNameRefusal('   ')).toBeNull();
  });

  it('refuses a name past the 64-BYTE ceiling, counting bytes not code units', () => {
    expect(serviceAccountNameRefusal('a'.repeat(65))).not.toBeNull();
    expect(serviceAccountNameRefusal('a'.repeat(64))).toBeNull();
    // 22 three-byte characters is 66 bytes but only 22 UTF-16 units: a
    // code-unit check would wave it through and the server would 400.
    expect(serviceAccountNameRefusal('€'.repeat(22))).not.toBeNull();
    expect(serviceAccountNameRefusal('€'.repeat(21))).toBeNull();
  });

  it('accepts an ordinary name', () => {
    expect(serviceAccountNameRefusal('ci-deploy')).toBeNull();
  });
});

describe('createServiceAccountRefusalText', () => {
  it('names the duplicate-name / limit conflict on 409, not the credential ceiling', () => {
    const text = createServiceAccountRefusalText(new ApiError(409, 'conflict'));
    // The account-create 409 is a duplicate live name or a structural limit, 
    // never the "live-credential ceiling or identical binding" the mint's 409
    // is. A wrong sentence here sends an operator to look at credentials.
    expect(text).toContain('name');
    expect(text).not.toContain('binding');
  });

  it('names the name constraint on 400', () => {
    expect(createServiceAccountRefusalText(new ApiError(400, 'bad'))).toContain('64');
  });

  it('never demands disclosure or reauth on 403, create needs neither', () => {
    const text = createServiceAccountRefusalText(new ApiError(403, 'no'));
    expect(text).toContain('manage-identities');
    expect(text).not.toContain('reauth');
    expect(text).not.toContain('disclosure');
  });

  it('names the PROJECT, not a service account, on 404', () => {
    // A create 404 is the project (or the authorization mask), never a
    // service account that "is no longer here".
    const text = createServiceAccountRefusalText(new ApiError(404, 'gone'));
    expect(text).toContain('project');
  });
});

describe('deleteServiceAccountRefusalText', () => {
  it('reads 404 as an already-gone account (the concurrent-deletion case)', () => {
    expect(deleteServiceAccountRefusalText(new ApiError(404, 'gone'))).toContain('no longer here');
  });

  it('never demands disclosure or reauth, delete is plain-capability', () => {
    const text = deleteServiceAccountRefusalText(new ApiError(403, 'no'));
    expect(text).not.toContain('reauth');
    expect(text).not.toContain('disclosure');
  });
});

describe('createServiceAccountFailureText', () => {
  it('stays plain on a pre-commit refusal', () => {
    // 409 is decided before any commit: nothing was created, so no "may still
    // have been created" caveat.
    expect(createServiceAccountFailureText(new ApiError(409, 'dup'))).not.toContain('may still');
  });

  it('warns of a possible commit on an ambiguous failure', () => {
    // A 500 or a lost/unparseable response may have committed a create.
    expect(createServiceAccountFailureText(new ApiError(500, 'boom'))).toContain('may still');
    expect(createServiceAccountFailureText(new Error('network'))).toContain('may still');
  });
});

describe('deleteServiceAccountFailureText', () => {
  it('stays plain when the account was already gone', () => {
    expect(deleteServiceAccountFailureText(new ApiError(404, 'gone'))).not.toContain('may still');
  });

  it('points a retained account to credential revocation', () => {
    const text = deleteServiceAccountFailureText(new ApiError(409, 'retained'));
    expect(text).toContain('Revoke its credentials');
    expect(text).not.toContain('may still have been deleted');
  });

  it('warns of a possible commit on an ambiguous failure', () => {
    expect(deleteServiceAccountFailureText(new ApiError(500, 'boom'))).toContain('may still');
  });
});

describe('grantSubmittable', () => {
  const scope = scopeOf([], 'mp_a', ENVS);
  it('refuses a stale reveal choice once the project opt-in is withdrawn', () => {
    const readHeld = scope.map((s) => ({ ...s, read: true }));
    expect(grantSubmittable(readHeld, readHeld[0]?.id ?? '', 'reveal', true)).toBe(true);
    expect(grantSubmittable(readHeld, readHeld[0]?.id ?? '', 'reveal', false)).toBe(false);
  });
  it('refuses an environment that is no longer grantable for the capability', () => {
    expect(grantSubmittable(scope, scope[0]?.id ?? '', 'read', false)).toBe(true);
    const held = scope.map((s) => ({ ...s, read: true }));
    expect(grantSubmittable(held, held[0]?.id ?? '', 'read', false)).toBe(false);
    expect(grantSubmittable(scope, '', 'read', false)).toBe(false);
  });
});

describe('allowed networks', () => {
  it('reads one network per line, comma or space', () => {
    expect(parseNetworks(' 10.0.0.0/8\n2001:db8::/32, 192.0.2.0/24 \n')).toEqual([
      '10.0.0.0/8',
      '2001:db8::/32',
      '192.0.2.0/24',
    ]);
    expect(parseNetworks('\n  ')).toEqual([]);
  });

  it('tells the lockout warning apart from every other conflict', () => {
    expect(lockoutWarning(new ApiError(409, 'refused', 'confirm this change: it would refuse mcr_1'))).toBe(
      'it would refuse mcr_1',
    );
    expect(lockoutWarning(new ApiError(409, 'refused', 'reauthenticate over the environments'))).toBeNull();
    expect(lockoutWarning(new ApiError(400, 'refused', 'confirm this change: x'))).toBeNull();
    expect(lockoutWarning(new Error('offline'))).toBeNull();
    expect(allowedNetworksFailureText(new ApiError(400, 'refused', 'network "a": not a network in CIDR form'))).toContain(
      'not a network in CIDR form',
    );
    expect(allowedNetworksFailureText(new ApiError(409, 'conflict', 'an incident is open'))).toBe('an incident is open. Nothing changed.');
    expect(allowedNetworksFailureText(new WideningReauthFailure('env_a', new Error('cancelled')))).toContain(
      'The list is unchanged',
    );
  });
});
