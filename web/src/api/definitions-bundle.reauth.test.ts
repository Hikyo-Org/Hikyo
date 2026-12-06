// @vitest-environment happy-dom
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { applyBundle, bundleRefusalText, type DefinitionsPlan } from './definitions-bundle.ts';
import { ApiError } from './client.ts';
import { WideningReauthFailure } from './rules.ts';

const ceremony = vi.hoisted(() => vi.fn());
vi.mock('./values.ts', () => ({ runPasskeyCeremony: ceremony }));

const diff = { creates: [], updates: [], renames: [], deletes: [] };
const plan: DefinitionsPlan = {
  id: 'pln_123e4567-e89b-12d3-a456-426614174000',
  digest: 'a'.repeat(64),
  current_revision: 2n,
  additive: true,
  expires_at: '2030-01-01T00:00:00Z',
  protected_environments: [],
  deletions_present: false,
  reveal_required: [],
  diff: { environments: diff, key_groups: diff, keys: diff, key_deletions: [], env_deletions: [], reveal_required: [] },
};
const scope = { org: 'org-1', project: 'project-1' };
const detail = 'reauthenticate over the environments this operation makes reachable, then retry (env_a)';

/** GET is the governance recheck, answering sources in turn; the first apply meets the machine reauthentication gate. */
function serve(sources: readonly string[] = ['db']): Request[] {
  const seen: Request[] = [];
  vi.stubGlobal('fetch', async (request: Request) => {
    seen.push(request);
    const posts = seen.filter((r) => r.method === 'POST').length;
    const gets = seen.filter((r) => r.method === 'GET').length;
    const [status, body] =
      request.method === 'GET'
        ? [200, { definitions_source: sources[Math.min(gets, sources.length) - 1] }]
        : posts === 1
          ? [409, { error: { code: 'conflict', message: 'reauthentication required', detail } }]
          : [200, { revision: 3, published: ['prod'], plan_id: plan.id }];
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
  });
  return seen;
}

beforeEach(() => {
  ceremony.mockReset();
});
afterEach(() => vi.unstubAllGlobals());

it('runs the passkey ceremony over the named environment and resends the same plan (#1447)', async () => {
  ceremony.mockResolvedValue(undefined);
  const seen = serve();
  const result = await applyBundle(scope, plan, false, {}, new AbortController().signal, ['ack-1'], ['prn_a']);
  expect(result.revision).toBe(3n);
  expect(ceremony).toHaveBeenCalledExactlyOnceWith({ operation: 'mint', environmentId: 'env_a', keyIds: [] });
  const posts = seen.filter((r) => r.method === 'POST');
  expect(posts).toHaveLength(2);
  const bodies = await Promise.all(posts.map((r) => r.text()));
  expect(bodies[1]).toBe(bodies[0]);
  expect(bodies[0]).toBe(JSON.stringify({ digest: plan.digest, allow_delete: false, acknowledgements: ['ack-1'], confirm_widening: ['prn_a'] }));
});

it('says nothing was applied when the passkey prompt is dismissed, and does not resend (#1447)', async () => {
  const cancelled = new DOMException('cancelled', 'NotAllowedError');
  ceremony.mockRejectedValue(cancelled);
  const seen = serve();
  const error = await applyBundle(scope, plan, false, {}, new AbortController().signal).then(
    () => null,
    (cause: unknown) => cause,
  );
  expect(error).toBeInstanceOf(WideningReauthFailure);
  expect(error instanceof WideningReauthFailure ? [error.environment, error.cause] : []).toStrictEqual(['env_a', cancelled]);
  expect(seen.filter((r) => r.method === 'POST')).toHaveLength(1);
  const text = bundleRefusalText(error, 'apply');
  expect(text).toBe('Applying this plan gives a machine plaintext it could not read before, which needs a passkey reauthentication. The passkey prompt was dismissed or timed out. Nothing was applied.');
  expect(text).not.toContain('uncertain');
});

it('refuses the resend when the project became Git-managed during the passkey ceremony (#1447)', async () => {
  ceremony.mockResolvedValue(undefined);
  const seen = serve(['db', 'git']);
  const error = await applyBundle(scope, plan, false, {}, new AbortController().signal).then(
    () => null,
    (cause: unknown) => cause,
  );
  expect(error).toBeInstanceOf(ApiError);
  expect(error instanceof ApiError ? [error.status, error.message] : []).toStrictEqual([409, 'Git-managed project']);
  expect(ceremony).toHaveBeenCalledOnce();
  expect(seen.map((r) => r.method)).toStrictEqual(['GET', 'POST', 'GET']);
});
