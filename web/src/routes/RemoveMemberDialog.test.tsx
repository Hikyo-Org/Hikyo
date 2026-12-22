// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter } from 'react-router';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { renderForm } from '../testkit/renderForm.tsx';
import { RemoveMemberDialog } from './RemoveMemberDialog.tsx';

const mocks = vi.hoisted(() => ({ refreshSession: vi.fn(() => Promise.resolve()) }));
vi.mock('../app/AuthProvider.tsx', () => ({ useAuth: () => ({ refreshSession: mocks.refreshSession }) }));

beforeEach(() => { mocks.refreshSession.mockClear(); });
afterEach(() => { vi.unstubAllGlobals(); });

const refusal = (status: number, code: string) => () =>
  Promise.resolve(Response.json({ error: { code, message: code } }, { status }));

it.each([
  ['a conflict changed nothing', refusal(409, 'conflict'), 0],
  ['a missing authority changed nothing', refusal(403, 'forbidden'), 0],
  ['a 401 may mean the session ended', refusal(401, 'unauthenticated'), 1],
  ['a 404 may follow an earlier removal', refusal(404, 'not_found'), 1],
  ['a gateway error may hide a removal', () => Promise.resolve(new Response('', { status: 502 })), 1],
  ['a lost answer may hide a removal', () => Promise.reject(new TypeError('Failed to fetch')), 1],
])('refreshes the page only when something may have changed: %s', async (_name, answer, refreshes) => {
  vi.stubGlobal('fetch', vi.fn(answer));
  const { container, unmount } = await renderForm(
    <MemoryRouter>
      <RemoveMemberDialog org="0197a5e0-0000-7000-8000-000000000001" orgName="Acme" member={{ id: '0197a5e0-0000-7000-8000-000000000002', name: 'Ravi' }} self={false} onClose={() => undefined} />
    </MemoryRouter>,
  );
  const confirm = [...container.querySelectorAll('button')].find((button) => button.textContent === 'Remove member');
  await act(async () => { confirm?.click(); });
  await vi.waitFor(() => expect(container.querySelector('[role="alert"]')).not.toBeNull());
  expect(fetch).toHaveBeenCalledTimes(1);
  // A second removal must start from the member list, which shows current access.
  expect([...container.querySelectorAll('button')].map((button) => button.textContent)).toEqual(['Close']);
  expect(document.activeElement?.textContent).toBe('Close');
  expect(mocks.refreshSession).toHaveBeenCalledTimes(refreshes);
  await unmount();
});
