import { listIncidentItemsOp } from '@hikyo/operations';
import { afterEach, expect, it, vi } from 'vitest';

import { IncidentListTooLong, listIncidentItems, type IncidentItem } from './incidents.ts';

const mocks = vi.hoisted(() => ({ parsed: vi.fn() }));
vi.mock('./client.ts', async (importActual) => ({
  ...(await importActual<typeof import('./client.ts')>()), parsed: mocks.parsed,
}));
afterEach(() => vi.clearAllMocks());

function item(id: string): IncidentItem {
  return { id, owner_function: 'session.revoke', object_kind: 'session', object_id: `obj_${id}`, outcome: 'pending', refused: false, attestable: false, updated_at: '2026-11-23T09:00:00Z' };
}

// Serves n items the way the server pages them: a full page carries next_after, even the last.
function serve(n: number) {
  mocks.parsed.mockImplementation(async (operation: object, args: { query: { limit: number; after?: string } }) => {
    if (operation !== listIncidentItemsOp) throw new Error('unexpected operation');
    const start = args.query.after === undefined ? 0 : Number(args.query.after.slice('itm_'.length)) + 1;
    const items = Array.from({ length: Math.max(0, Math.min(args.query.limit, n - start)) }, (_, i) => item(`itm_${start + i}`));
    return items.length === args.query.limit ? { items, next_after: items[items.length - 1]?.id } : { items };
  });
}

it('lists a ledger of exactly the cap in full', async () => {
  serve(20_000);
  await expect(listIncidentItems('inc_1')).resolves.toHaveLength(20_000);
});

it('refuses a ledger past the cap, naming the incident, rather than showing part of it', async () => {
  serve(20_001);
  const refused = await listIncidentItems('inc_1').catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(IncidentListTooLong);
  expect(refused).toMatchObject({ incident: 'inc_1' });
});
