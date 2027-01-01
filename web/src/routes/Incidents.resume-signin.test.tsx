// @vitest-environment happy-dom
import { getIncidentOp, getTotpStatusOp, listIncidentItemsOp, resumeIncidentOp } from '@hikyo/operations';
import { act } from 'react';
import { MemoryRouter } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';

import { ApiError } from '../api/client.ts';
import { resumeBody, type Incident, type IncidentItem } from '../api/incidents.ts';
import { renderForm, settleTask, typeInto } from '../testkit/renderForm.tsx';
import { Incidents } from './Incidents.tsx';

const signIn = { confirmed: false, pending: false, has_password: false, has_passkey: false, can_reauth_oidc: true };
const idp = { kind: 'oidc', slug: 'idp', display_name: 'Example IdP' };
const mocks = vi.hoisted(() => ({
  parsed: vi.fn(), ceremony: vi.fn(), provider: vi.fn(), appMode: vi.fn(),
}));
vi.mock('../api/client.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/client.ts')>()), parsed: mocks.parsed,
}));
vi.mock('../api/values.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/values.ts')>()), runOIDCCeremony: mocks.ceremony,
}));
vi.mock('../api/account.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/account.ts')>()), useSessionOIDCProvider: mocks.provider,
}));
vi.mock('../app/shell.ts', async (importActual) => ({
  ...(await importActual<typeof import('../app/shell.ts')>()), isAppMode: mocks.appMode,
}));
afterEach(() => { vi.resetAllMocks(); vi.restoreAllMocks(); });

const item: IncidentItem = { id: 'itm_a', owner_function: 'session.revoke', object_kind: 'session', object_id: 'obj_a', outcome: 'pending', refused: false, attestable: false, updated_at: '2026-11-23T09:00:00Z' };
const incident: Incident = {
  id: 'inc_1', scope_kind: 'account', scope_id: 'usr_1', status: 'open', opened_by: 'usr_1', opened_at: '2026-11-23T09:00:00Z',
  counts: { pending: 1, refused: 0, unknown: 0, blocked: 0, done: 0, attested: 0, out_of_scope: 0 },
};

/** Open the resume dialog of an account whose factor read answers `status`. */
async function dialog(status: () => unknown, resume?: () => unknown) {
  const calls: unknown[] = [];
  mocks.provider.mockImplementation(() => idp);
  mocks.parsed.mockImplementation(async (operation: object, args: { body?: unknown }) => {
    if (operation === getIncidentOp) return incident;
    if (operation === listIncidentItemsOp) return { items: [item] };
    if (operation === getTotpStatusOp) return status();
    if (operation === resumeIncidentOp) {
      calls.push(args.body);
      return resume === undefined ? { examined: 1, confirmed: 1, unconfirmed: 0, failed: 0, blocked: 0, stale: 0, skipped: 0 } : resume();
    }
    throw new Error('unexpected operation');
  });
  const view = await renderForm(<MemoryRouter initialEntries={['/?incident=inc_1']}><Incidents /></MemoryRouter>);
  const button = (label: string) => {
    const found = [...document.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim() === label);
    if (found === undefined) throw new Error(`no button ${label}`);
    return found;
  };
  const click = async (label: string) => { await act(async () => button(label).click()); };
  await settleTask();
  await click('Resume open items');
  return { view, calls, button, click, proof: () => document.querySelector('input[name="proof"]'), text: () => document.body.textContent ?? '' };
}

// An account with no password and no authenticator proves with a fresh sign-in
// made for this incident, and sends no proof of its own (#1590).
it('signs in again and resumes without a proof', async () => {
  const d = await dialog(() => signIn);
  try {
    expect(d.proof()).toBeNull();
    await d.click('Run open items');
    await vi.waitFor(async () => {
      await settleTask();
      expect(d.calls).toHaveLength(1);
    });
    expect(mocks.ceremony).toHaveBeenCalledExactlyOnceWith('idp', 'incident:inc_1', expect.objectContaining({ requirePopup: true }));
    expect(d.calls).toEqual([await resumeBody('', [item])]);
  } finally {
    await d.view.unmount();
  }
});

// Resume cannot be undone, so a late sign-in must not run it.
it.each(['still finishes', 'is ended by it'])('ends the sign-in on Cancel and sends nothing when it %s', async (how) => {
  let finish = () => {};
  mocks.ceremony.mockImplementation(() => new Promise<void>((resolve, reject) => {
    finish = how === 'still finishes' ? resolve : () => reject(new DOMException('retired', 'AbortError'));
  }));
  const d = await dialog(() => signIn);
  try {
    // Resume hashes the item set before it sends, so a call that never starts hashing
    // proves more than an empty send list right after the click.
    const digest = vi.spyOn(globalThis.crypto.subtle, 'digest');
    await d.click('Run open items');
    expect(mocks.ceremony).toHaveBeenCalledOnce();
    expect(d.button('Run open items').disabled).toBe(true);
    expect(d.text()).toContain('Signing in…');
    const signal: unknown = mocks.ceremony.mock.calls[0]?.[2]?.signal;
    if (!(signal instanceof AbortSignal)) throw new Error('the sign-in got no signal');
    await d.click('Cancel');
    expect(signal.aborted).toBe(true);
    await act(async () => finish());
    await settleTask();
    await settleTask();
    expect(digest).not.toHaveBeenCalled();
    expect(d.calls).toEqual([]);
    expect(document.querySelector('#incident-ledger [role="alert"]')).toBeNull();
  } finally {
    await d.view.unmount();
  }
});

it('ends the sign-in when the page goes away', async () => {
  mocks.ceremony.mockImplementation(() => new Promise<void>(() => {}));
  const d = await dialog(() => signIn);
  await d.click('Run open items');
  const signal: unknown = mocks.ceremony.mock.calls[0]?.[2]?.signal;
  if (!(signal instanceof AbortSignal)) throw new Error('the sign-in got no signal');
  expect(signal.aborted).toBe(false);
  await d.view.unmount();
  expect(signal.aborted).toBe(true);
});

// A conflict leaves the decision to the operator: no new sign-in and no new call by itself.
it('waits for a new confirmation after a conflict', async () => {
  const d = await dialog(() => signIn, () => { throw new ApiError(409, 'conflict', 'The incident has changed; list the items again.'); });
  try {
    await d.click('Run open items');
    await vi.waitFor(async () => {
      await settleTask();
      expect(d.text()).toContain('The incident has changed');
    });
    await settleTask();
    await settleTask();
    expect(mocks.ceremony).toHaveBeenCalledOnce();
    expect(d.calls).toHaveLength(1);
    await d.click('Run open items');
    await vi.waitFor(async () => {
      await settleTask();
      expect(d.calls).toHaveLength(2);
    });
    expect(mocks.ceremony).toHaveBeenCalledTimes(2);
  } finally {
    await d.view.unmount();
  }
});

it('shows a refused sign-in and sends nothing', async () => {
  mocks.ceremony.mockRejectedValue(Object.assign(new Error('Allow popups for this site and try again.'), { name: 'OIDCCeremonyError' }));
  const d = await dialog(() => signIn);
  try {
    await d.click('Run open items');
    await settleTask();
    // The refusal, and a way that needs no provider.
    expect(document.querySelector('dialog [role="alert"]')?.textContent).toBe(
      'Allow popups for this site and try again. Another responder with a password or an authenticator can also resume this incident.');
    expect(d.calls).toEqual([]);
    expect(d.button('Run open items').disabled).toBe(false);
  } finally {
    await d.view.unmount();
  }
});

it('asks for a new sign-in when the last one no longer counts', async () => {
  const d = await dialog(() => signIn, () => { throw new ApiError(400, 'bad request', 'no_proof_credential', undefined, [], undefined, undefined, 'bad_request'); });
  try {
    await d.click('Run open items');
    await vi.waitFor(async () => {
      await settleTask();
      expect(d.text()).toContain('Your sign-in for this incident no longer counts.');
    });
  } finally {
    await d.view.unmount();
  }
});

// Any local credential, or a session whose provider cannot confirm, keeps the proof field.
it.each([
  { has_password: true }, { confirmed: true }, { has_passkey: true }, { can_reauth_oidc: false },
])('asks for a code or password with %o', async (change) => {
  const d = await dialog(() => ({ ...signIn, ...change }));
  try {
    expect(d.proof()).not.toBeNull();
    await d.click('Run open items');
    expect(mocks.ceremony).not.toHaveBeenCalled();
    expect(d.calls).toEqual([]);
  } finally {
    await d.view.unmount();
  }
});

it('sends such an account from the desktop app to a browser', async () => {
  mocks.appMode.mockReturnValue(true);
  const d = await dialog(() => signIn);
  try {
    expect(d.proof()).toBeNull();
    expect(d.text()).toContain('open this incident in a browser');
    expect(d.button('Run open items').disabled).toBe(true);
  } finally {
    await d.view.unmount();
  }
});

it('keeps the proof field when the factor read failed', async () => {
  const d = await dialog(() => { throw new ApiError(500, 'internal'); }, () => { throw new ApiError(400, 'bad request', 'no_proof_credential', undefined, [], undefined, undefined, 'bad_request'); });
  try {
    const proof = d.proof();
    if (!(proof instanceof HTMLInputElement)) throw new Error('no proof field');
    await act(async () => typeInto(proof, 'any-proof'));
    await d.click('Run open items');
    // The account may qualify for the sign-in: a reload offers it.
    await vi.waitFor(async () => {
      await settleTask();
      expect(d.text()).toContain('Reload the page: it may offer a new sign-in at your identity provider.');
    });
  } finally {
    await d.view.unmount();
  }
});

it.each([
  ['the factor read is pending', () => new Promise(() => {}), idp],
  ['the provider is not known yet', () => signIn, null],
])('asks for nothing while %s', async (_label, status, provider) => {
  const d = await dialog(status);
  try {
    mocks.provider.mockImplementation(() => provider);
    await d.view.rerender(<MemoryRouter initialEntries={['/?incident=inc_1']}><Incidents /></MemoryRouter>);
    expect(d.proof()).toBeNull();
    expect(d.text()).toContain('Checking how your account confirms this.');
    expect(d.button('Run open items').disabled).toBe(true);
  } finally {
    await d.view.unmount();
  }
});
