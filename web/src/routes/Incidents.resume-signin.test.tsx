// @vitest-environment happy-dom
import { getIncidentOp, getTotpStatusOp, listIncidentItemsOp, resumeIncidentOp } from '@hikyo/operations';
import { act } from 'react';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';

import { resumeBody, type Incident, type IncidentItem } from '../api/incidents.ts';
import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Incidents } from './Incidents.tsx';

const mocks = vi.hoisted(() => ({ parsed: vi.fn(), ceremony: vi.fn() }));
vi.mock('../api/client.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/client.ts')>()), parsed: mocks.parsed,
}));
vi.mock('../api/values.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/values.ts')>()), runOIDCCeremony: mocks.ceremony,
}));
vi.mock('../api/account.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/account.ts')>()),
  useSessionOIDCProvider: () => ({ kind: 'oidc', slug: 'idp', display_name: 'Example IdP' }),
}));

const item: IncidentItem = { id: 'itm_a', owner_function: 'session.revoke', object_kind: 'session', object_id: 'obj_a', outcome: 'pending', refused: false, attestable: false, updated_at: '2026-11-23T09:00:00Z' };
const incident: Incident = {
  id: 'inc_1', scope_kind: 'account', scope_id: 'usr_1', status: 'open', opened_by: 'usr_1', opened_at: '2026-11-23T09:00:00Z',
  counts: { pending: 1, refused: 0, unknown: 0, blocked: 0, done: 0, attested: 0, out_of_scope: 0 },
};

// An account with no password and no authenticator proves with a fresh sign-in
// made for this incident, and sends no proof of its own (#1590).
it('signs in again and resumes without a proof', async () => {
  const calls: unknown[] = [];
  mocks.parsed.mockImplementation(async (operation: object, args: { body?: unknown }) => {
    if (operation === getIncidentOp) return incident;
    if (operation === listIncidentItemsOp) return { items: [item] };
    if (operation === getTotpStatusOp) return { confirmed: false, pending: false, has_password: false, has_passkey: false, can_reauth_oidc: true };
    if (operation === resumeIncidentOp) {
      calls.push(args.body);
      return { examined: 1, confirmed: 1, unconfirmed: 0, failed: 0, blocked: 0, stale: 0, skipped: 0 };
    }
    throw new Error('unexpected operation');
  });
  const view = await renderForm(<MemoryRouter initialEntries={['/?incident=inc_1']}><Incidents /></MemoryRouter>);
  const click = async (label: string) => {
    const found = [...document.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim() === label);
    if (found === undefined) throw new Error(`no button ${label}`);
    await act(async () => found.click());
  };
  try {
    await settleTask();
    await click('Resume open items');
    expect(document.querySelector('input[name="proof"]')).toBeNull();
    await click('Run open items');
    await vi.waitFor(async () => {
      await settleTask();
      expect(calls).toHaveLength(1);
    });
    expect(mocks.ceremony).toHaveBeenCalledWith('idp', 'incident:inc_1', expect.objectContaining({ requirePopup: true }));
    expect(calls).toEqual([await resumeBody('', [item])]);
  } finally {
    await view.unmount();
  }
});

// Resume cannot be undone, so a late sign-in must not run it.
it('sends nothing when cancelled while the sign-in finishes', async () => {
  const calls: unknown[] = [];
  let finish = () => {};
  mocks.ceremony.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve; }));
  mocks.parsed.mockImplementation(async (operation: object, args: { body?: unknown }) => {
    if (operation === getIncidentOp) return incident;
    if (operation === listIncidentItemsOp) return { items: [item] };
    if (operation === getTotpStatusOp) return { confirmed: false, pending: false, has_password: false, has_passkey: false, can_reauth_oidc: true };
    if (operation === resumeIncidentOp) {
      calls.push(args.body);
      return { examined: 1, confirmed: 1, unconfirmed: 0, failed: 0, blocked: 0, stale: 0, skipped: 0 };
    }
    throw new Error('unexpected operation');
  });
  const view = await renderForm(<MemoryRouter initialEntries={['/?incident=inc_1']}><Incidents /></MemoryRouter>);
  const click = async (label: string) => {
    const found = [...document.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim() === label);
    if (found === undefined) throw new Error(`no button ${label}`);
    await act(async () => found.click());
  };
  try {
    await settleTask();
    await click('Resume open items');
    expect(document.querySelector('input[name="proof"]')).toBeNull();
    await click('Run open items');
    await click('Cancel');
    await act(async () => finish());
    await settleTask();
    await settleTask();
    expect(calls).toEqual([]);
  } finally {
    await view.unmount();
  }
});
