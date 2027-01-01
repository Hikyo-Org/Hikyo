// @vitest-environment happy-dom
import { getIncidentOp, listIncidentItemsOp } from '@hikyo/operations';
import { MemoryRouter } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';

import type { Incident, IncidentItem } from '../api/incidents.ts';
import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Incidents } from './Incidents.tsx';

const mocks = vi.hoisted(() => ({ parsed: vi.fn() }));
vi.mock('../api/client.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/client.ts')>()), parsed: mocks.parsed,
}));
vi.mock('../api/account.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/account.ts')>()), useSessionOIDCProvider: () => null,
}));
afterEach(() => vi.clearAllMocks());

const replacement: IncidentItem = {
  id: 'itm_new', owner_function: 'consumer.adopt', object_kind: 'machine_credential', object_id: 'mcr_new', outcome: 'unknown',
  reason: 'owner_unconfirmed', refused: false, attestable: true, updated_at: '2026-11-23T09:00:00Z',
};
const upstream: IncidentItem = { ...replacement, id: 'itm_up', owner_function: 'dynamic.upstream', object_kind: 'dynamic_provider', object_id: 'dyn_1', reason: 'upstream_not_observable' };

// Only the replacement gets the advice. Attesting and revoking for the incident end with it, so a closed one gives no such advice.
it.each([['open', true], ['closed_with_residuals', false]] as const)('on an incident that is %s, advises to attest a replacement: %s', async (status, advised) => {
  const incident: Incident = {
    id: 'inc_1', scope_kind: 'project', scope_id: 'prj_1', status, opened_by: 'usr_op', opened_at: '2026-11-23T09:00:00Z',
    counts: { pending: 0, refused: 0, unknown: 1, blocked: 0, done: 0, attested: 0, out_of_scope: 0 },
  };
  mocks.parsed.mockImplementation(async (operation: object) => {
    if (operation === getIncidentOp) return incident;
    if (operation === listIncidentItemsOp) return { items: [replacement, upstream, { ...replacement, id: 'itm_ses', owner_function: 'session.revoke', object_kind: 'session', object_id: 'ses_1', attestable: false }] };
    throw new Error('unexpected operation');
  });
  const view = await renderForm(<MemoryRouter initialEntries={['/?incident=inc_1']}><Incidents /></MemoryRouter>);
  try {
    await settleTask();
    expect(view.container.textContent).toContain('Made by a responder, to be confirmed');
    const advice = [...view.container.querySelectorAll('tr')].filter((row) => row.textContent?.includes('Attest it if you know it, or revoke it by hand.'));
    expect(advice.map((row) => row.textContent?.includes('mcr_new'))).toEqual(advised ? [true] : []);
    const attest = [...view.container.querySelectorAll('button')].filter((b) => b.textContent?.startsWith('Attest '));
    expect(attest).toHaveLength(advised ? 2 : 0);
  } finally { await view.unmount(); }
});
