import { replaceRulesOp, whoamiOp } from '@hikyo/operations';
import { beforeEach, expect, it, vi } from 'vitest';

import { ALL, type Rule } from '../routes/accessRules/model.ts';
import { ApiError } from './client.ts';
import { removeRule, RuleSaveFailure, ruleFailureText, rulesListingText, saveRule, wideningEnvironment, WideningReauthFailure } from './rules.ts';

const writes = vi.hoisted(() => ({ parsed: vi.fn(), ok: vi.fn(), ceremony: vi.fn() }));
vi.mock('./client.ts', async (original) => ({
  ...(await original<typeof import('./client.ts')>()), parsed: writes.parsed, ok: writes.ok,
}));
vi.mock('./values.ts', () => ({ runPasskeyCeremony: writes.ceremony }));

const before: Rule = { id: 'grouped-rule', member: 'usr_other', perms: ['reveal'], projects: ['prj_a'], envs: ALL, keys: ALL,
  source: { kind: 'rule', parts: [{ perm: 'reveal', id: 'rul_old' }], otherProjects: false } };
beforeEach(() => {
  writes.parsed.mockReset().mockResolvedValue({ id: 'rul_new' });
  writes.ok.mockReset().mockResolvedValue(undefined);
  writes.ceremony.mockReset().mockResolvedValue(undefined);
});

it('dispatches a mixed permission replacement as one atomic request', async () => {
  await saveRule('org_a', before, { ...before, perms: ['read'] });
  expect(writes.parsed).toHaveBeenCalledExactlyOnceWith(expect.anything(), { path: { org: 'org_a' }, body: {
    principal: 'usr_other', revoke: ['rul_old'], create: [expect.objectContaining({ capability: 'read' })],
  } });
  expect(writes.ok).not.toHaveBeenCalled();
});

it('dispatches selector changes together with all old removals', async () => {
  await saveRule('org_a', before, { ...before, keys: { mode: 'only', items: [{ project: 'prj_a', folder: 'db' }] } });
  expect(writes.parsed).toHaveBeenCalledExactlyOnceWith(expect.anything(), expect.objectContaining({ body: {
    principal: 'usr_other', revoke: ['rul_old'], create: [expect.objectContaining({ capability: 'reveal', where: expect.objectContaining({ keys: { mode: 'only', items: [{ project: 'prj_a', folder: 'db' }] } }) })],
  } }));
});

it('removes all grouped parts in one request', async () => {
  const grouped: Rule = { ...before, source: { kind: 'rule', otherProjects: false, parts: [{ id: 'rul_first', perm: 'read' }, { id: 'rul_second', perm: 'reveal' }] } };
  await removeRule('org_a', grouped);
  expect(writes.parsed).toHaveBeenCalledExactlyOnceWith(expect.anything(), { path: { org: 'org_a' }, body: { principal: 'usr_other', revoke: ['rul_first', 'rul_second'], create: [] } });
  expect(writes.ok).not.toHaveBeenCalled();
});

it('keeps committed-response uncertainty without sending rollback requests', async () => {
  writes.parsed.mockRejectedValueOnce(new ApiError(401, 'request failed with 401', undefined, undefined, [], undefined, whoamiOp));
  const error = await saveRule('org_a', null, before).catch((cause: unknown) => cause);
  expect(error).toBeInstanceOf(RuleSaveFailure);
  expect(ruleFailureText(error)).toContain('could not be confirmed');
  expect(ruleFailureText(error)).toContain('lost response');
  expect(writes.ok).not.toHaveBeenCalled();
});

for (const status of [400, 401, 403, 404, 409, 429]) {
  it(`preserves definite atomic ${status} refusals for save and removal`, async () => {
    const refusal = new ApiError(status, `request failed with ${status}`, undefined, undefined, [], undefined, replaceRulesOp);
    writes.parsed.mockRejectedValue(refusal);
    await expect(saveRule('org_a', before, { ...before, perms: ['read'] })).rejects.toBe(refusal);
    await expect(removeRule('org_a', before)).rejects.toBe(refusal);
    expect(ruleFailureText(refusal)).not.toContain('could not be confirmed');
  });
}

it('keeps 5xx responses uncertain even when their operation is known', async () => {
  writes.parsed.mockRejectedValue(new ApiError(503, 'request failed with 503', undefined, undefined, [], undefined, replaceRulesOp));
  await expect(saveRule('org_a', null, before)).rejects.toBeInstanceOf(RuleSaveFailure);
});

const widening = (env: string) => new ApiError(409, 'request failed with 409',
  `reauthenticate over the environments this operation makes reachable, then retry (${env})`, undefined, [], undefined, replaceRulesOp);

it('reauthenticates over each environment a machine widening names, then sends the same change again', async () => {
  writes.parsed.mockRejectedValueOnce(widening('env_a')).mockRejectedValueOnce(widening('env_b')).mockResolvedValueOnce({});
  await saveRule('org_a', before, { ...before, perms: ['read'] });
  expect(writes.ceremony.mock.calls).toEqual([
    [{ operation: 'mint', environmentId: 'env_a', keyIds: [] }],
    [{ operation: 'mint', environmentId: 'env_b', keyIds: [] }],
  ]);
  expect(writes.parsed).toHaveBeenCalledTimes(3);
  expect(new Set(writes.parsed.mock.calls.map((call) => JSON.stringify(call[1])))).toHaveProperty('size', 1);
});

it('keeps the ceremony error when the reauthentication does not complete', async () => {
  const refusal = widening('env_a');
  const cancelled = new DOMException('cancelled', 'NotAllowedError');
  writes.parsed.mockRejectedValue(refusal);
  writes.ceremony.mockRejectedValue(cancelled);
  const error = await saveRule('org_a', null, before).catch((cause: unknown) => cause);
  expect(error).toBeInstanceOf(WideningReauthFailure);
  expect(error).toMatchObject({ environment: 'env_a', cause: cancelled });
  expect(wideningEnvironment(refusal)).toBe('env_a');
  expect(writes.parsed).toHaveBeenCalledOnce();
});

it('does not reauthenticate twice over the same environment', async () => {
  const refusal = widening('env_a');
  writes.parsed.mockRejectedValue(refusal);
  await expect(saveRule('org_a', null, before)).rejects.toBe(refusal);
  expect(writes.ceremony).toHaveBeenCalledOnce();
  expect(writes.parsed).toHaveBeenCalledTimes(2);
});

it('reads no environment from any other refusal', () => {
  expect(wideningEnvironment(new ApiError(409, 'request failed with 409', 'conflict', undefined, [], undefined, replaceRulesOp))).toBeUndefined();
  expect(wideningEnvironment(new ApiError(409, 'request failed with 409', widening('env_a').detail, undefined, [], undefined, whoamiOp))).toBeUndefined();
});

it('does not blame manage-members for a rule 404 in the system organisation', () => {
  const missing = new ApiError(404, 'not found');
  expect(rulesListingText(missing)).toBe('You hold no manage-members here, so access rules are not shown.');
  expect(rulesListingText(missing, true)).toMatch(/^Access rules do not apply to the Hikyo system configuration organisation/);
  expect(rulesListingText(new ApiError(403, 'step up'), true)).toMatch(/second factor/);
});
