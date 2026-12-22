// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, it, vi } from 'vitest';

import { ApiError } from '../api/client.ts';
import { renderForm } from '../testkit/renderForm.tsx';
import { RemoveMemberDialog } from './RemoveMemberDialog.tsx';

type Options = { onSettled: (data: undefined, error: unknown) => void };
const mocks = vi.hoisted((): { error: unknown } => ({ error: null }));

vi.mock('../api/access.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/access.ts')>()),
  useRemoveMember: () => ({
    data: undefined,
    isError: false,
    isPending: false,
    mutate: (_principal: string, options: Options) => options.onSettled(undefined, mocks.error),
  }),
}));

beforeEach(() => { mocks.error = null; });

it.each([
  ['a conflict changed nothing', new ApiError(409, 'conflict'), 0],
  ['a missing authority changed nothing', new ApiError(403, 'forbidden'), 0],
  ['a 404 may follow an earlier removal', new ApiError(404, 'not found'), 1],
  ['a gateway error may hide a removal', new ApiError(502, 'bad gateway'), 1],
  ['a lost answer may hide a removal', new TypeError('Failed to fetch'), 1],
])('reloads the page only when the member may be gone: %s', async (_name, error, reloads) => {
  mocks.error = error;
  const onChanged = vi.fn();
  const { container } = await renderForm(
    <MemoryRouter>
      <RemoveMemberDialog org="org-1" orgName="Acme" member={{ id: 'p-1', name: 'Ravi' }} self={false} onChanged={onChanged} onClose={() => undefined} />
    </MemoryRouter>,
  );
  const confirm = [...container.querySelectorAll('button')].find((button) => button.textContent === 'Remove member');
  act(() => { confirm?.click(); });
  expect(onChanged).toHaveBeenCalledTimes(reloads);
});
