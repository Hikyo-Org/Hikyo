// @vitest-environment happy-dom
import { act } from 'react';
import { expect, it, vi } from 'vitest';

import { renderForm } from '../testkit/renderForm.tsx';
import { MatrixPublishSheet } from './MatrixPublishSheet.tsx';

vi.mock('./useProtectedPublishCeremony.ts', () => ({
  useProtectedPublishCeremony: () => ({
    error: null,
    request: null,
    run: (_targets: unknown, send: () => void) => Promise.resolve(send()),
  }),
}));

it('shows deferred template validation before publishing', async () => {
  const view = await renderForm(
    <MatrixPublishSheet
      refData={{ org: 'org_a', project: 'prj_a' }}
      environments={[{
        id: 'env_a', org_id: 'org_a', project_id: 'prj_a', name: 'preview',
        display_order: 0, created_at: '2026-09-12T00:00:00Z',
      }]}
      revisions={new Map([['env_a', 1n]])}
      pendingByEnvironment={new Map([['env_a', [{
        versionId: 'pcv_a', keyId: 'key_a', name: 'PORT', classification: 'config',
        operation: 'set', configPreview: '${PORT}', validationDeferred: true,
      }]]])}
      problems={[]} protectedEnvironmentIds={[]} busy={false} mutationError={null}
      onPublish={vi.fn()} onDiscard={vi.fn()} onClose={vi.fn()}
    />,
  );
  try {
    expect(view.container.textContent).toContain('Validated at fetch: invalid resolved config refuses delivery.');
    expect(view.container.textContent).toContain('Template schemas are checked with each fetch.');
    // Readiness is the badge's word, not a colour and not a glyph on its own.
    const badge = view.container.querySelector('.badge');
    expect(badge?.textContent).toBe('ready');
    expect(badge?.classList.contains('badge--ok')).toBe(true);
    // The tag's icon echoes the word for sighted readers only.
    expect(badge?.querySelector('svg.glyph')?.getAttribute('aria-hidden')).toBe('true');
  } finally {
    await view.unmount();
  }
});

// A secret row shows a lock and a row of dots, so the lock is the only thing
// that says "secret". It has to reach a screen reader as that word.
it('names a secret row as secret, not by the lock alone', async () => {
  const view = await renderForm(
    <MatrixPublishSheet
      refData={{ org: 'org_a', project: 'prj_a' }}
      environments={[{
        id: 'env_a', org_id: 'org_a', project_id: 'prj_a', name: 'preview',
        display_order: 0, created_at: '2026-09-12T00:00:00Z',
      }]}
      revisions={new Map([['env_a', 1n]])}
      pendingByEnvironment={new Map([['env_a', [{
        versionId: 'pcv_a', keyId: 'key_a', name: 'API_KEY', classification: 'secret',
        operation: 'set', configPreview: '', validationDeferred: false,
      }]]])}
      problems={[]} protectedEnvironmentIds={[]} busy={false} mutationError={null}
      onPublish={vi.fn()} onDiscard={vi.fn()} onClose={vi.fn()}
    />,
  );
  try {
    const row = [...view.container.querySelectorAll('li')]
      .find((candidate) => candidate.textContent?.includes('API_KEY'));
    if (row === undefined) throw new Error('no row for API_KEY');
    const mark = row.querySelector('svg.glyph[role="img"]');
    expect(mark?.getAttribute('aria-label')).toBe('secret');
    expect(mark?.getAttribute('aria-hidden')).toBeNull();
  } finally {
    await view.unmount();
  }
});

it('lists every blocker, invalid drafts included, and offers to discard each draft', async () => {
  const onDiscard = vi.fn();
  const view = await renderForm(
    <MatrixPublishSheet
      refData={{ org: 'org_a', project: 'prj_a' }}
      environments={[{
        id: 'env_a', org_id: 'org_a', project_id: 'prj_a', name: 'preview',
        display_order: 0, created_at: '2026-09-12T00:00:00Z',
      }]}
      revisions={new Map([['env_a', 1n]])}
      pendingByEnvironment={new Map([['env_a', [
        { versionId: 'pcv_a', keyId: 'key_a', name: 'PORT', classification: 'config', operation: 'set', configPreview: 'abc', invalid: true },
        { versionId: 'pcv_c', keyId: 'key_d', name: 'LOCKED', classification: 'config', operation: 'set', configPreview: 'y', readOnly: true },
        { versionId: 'pcv_b', keyId: 'key_b', name: 'WORKERS', classification: 'config', operation: 'set', configPreview: 'x', invalid: true, blockedByLinkedKey: 'THREADS' },
      ]]])}
      problems={[{ keyId: 'key_c', keyName: 'DB_URL', groupId: '', environmentId: 'env_a', kind: 'required-absent', message: 'missing' }]}
      protectedEnvironmentIds={[]} busy={false} mutationError={null}
      onPublish={vi.fn()} onDiscard={onDiscard} onClose={vi.fn()}
    />,
  );
  try {
    expect(view.container.querySelector('[role="alert"]')?.textContent)
      .toContain('Publish blocked: DB_URL in preview; PORT in preview; WORKERS in preview; THREADS in preview.');
    expect(view.container.textContent).toContain('THREADS is linked and someone else is editing it.');
    view.container.querySelector<HTMLButtonElement>('[aria-label="Discard your draft of WORKERS in preview"]')?.click();
    expect(view.container.querySelector('[aria-label="Discard your draft of LOCKED in preview"]')).toBeNull();
    expect(onDiscard).toHaveBeenCalledWith('env_a', expect.objectContaining({ versionId: 'pcv_b' }));
  } finally {
    await view.unmount();
  }
});

it('keeps a re-ticked environment until the server acknowledges it', async () => {
  const onPublish = vi.fn<(ids: readonly string[], sent: (landed: readonly string[]) => void) => void>();
  const view = await renderForm(
    <MatrixPublishSheet
      refData={{ org: 'org_a', project: 'prj_a' }}
      environments={[{
        id: 'env_a', org_id: 'org_a', project_id: 'prj_a', name: 'preview',
        display_order: 0, created_at: '2026-09-12T00:00:00Z',
      }]}
      revisions={new Map([['env_a', 1n]])}
      pendingByEnvironment={new Map([['env_a', [{
        versionId: 'pcv_a', keyId: 'key_a', name: 'PORT', classification: 'config',
        operation: 'set', configPreview: '1', validationDeferred: false,
      }]]])}
      problems={[]} protectedEnvironmentIds={[]} submittedEnvironmentIds={['env_a']}
      busy={false} mutationError={null} onPublish={onPublish} onDiscard={vi.fn()} onClose={vi.fn()}
    />,
  );
  try {
    const box = view.container.querySelector<HTMLInputElement>('input[type="checkbox"]');
    const publish = [...view.container.querySelectorAll('button')]
      .find((button) => button.textContent?.startsWith('Publish selected'));
    if (box === null || publish === undefined) throw new Error('sheet controls are missing');
    await act(async () => box.click());
    await act(async () => publish.click());
    expect(box.checked).toBe(true);
    await act(async () => onPublish.mock.calls[0]?.[1](['env_a']));
    expect(box.checked).toBe(false);
  } finally {
    await view.unmount();
  }
});
