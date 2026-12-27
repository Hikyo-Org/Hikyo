// @vitest-environment happy-dom
import { renderForm } from '../testkit/renderForm.tsx';
import { act } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../api/client.ts';
import { continueInBrowserReason, dismissContinueInBrowser } from '../app/shell.ts';
import { MAX_FILE_BYTES } from './import-sources.ts';

const cleanups: Array<() => Promise<void>> = [];
const listOccurrences = vi.fn();
const createKey = vi.fn();
const importValues = vi.fn();
const publishPreflight = vi.hoisted(() => vi.fn());
const readValues = vi.hoisted(() => vi.fn());
const catalogueSecrets = new Set<string>();
vi.mock('./Ceremony.tsx', () => ({
  Ceremony: ({ request, onAuthorised, onCancel }: {
    request: import('./Ceremony.tsx').CeremonyRequest; onAuthorised: () => void; onCancel: () => void;
  }) => <section aria-label="Publish ceremony"><p>{`${request.purpose}:${request.environmentName}:${request.keys.map((key) => key.name).join(',')}`}</p>
    <button onClick={onAuthorised}>Authorise import</button><button onClick={onCancel}>Cancel ceremony</button></section>,
}));
vi.mock('../api/values.ts', async (original) => ({
  ...(await original<typeof import('../api/values.ts')>()),
  fetchRevealWindow: publishPreflight,
  useReadValues: () => readValues,
}));

vi.mock('../api/matrix.ts', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../api/matrix.ts')>();
  return {
    ...actual,
    useListValueOccurrences: () => ({ mutateAsync: listOccurrences, isPending: false }),
    useCreateKey: () => ({ mutateAsync: createKey, isPending: false }),
    useImportValues: () => ({ mutateAsync: importValues, isPending: false }),
  };
});

const { retireSensitiveOperations } = await import('../api/sensitiveMutation.ts');
const { ImportWizard } = await import('./ImportWizard.tsx');

const environments = [
  { id: 'env-dev', name: 'development' },
  { id: 'env-prod', name: 'production' },
];

// Phase 1a candidates carry the default `secret` intent; the final review read
// carries the selected intent. The mock uses that to distinguish discovery from
// the tokens the operator actually reviews.
function occurrenceList(input: {
  environment: string;
  candidates: readonly { name: string; classification: string }[];
}) {
  const isBindingRead = input.candidates[0]?.classification === 'config';
  return {
    environment_id: input.environment,
    definitions_revision: 3n,
    items: input.candidates.map((candidate) => ({
      name: candidate.name,
      declared: candidate.name === 'EXISTING' ? true : isBindingRead,
      set: candidate.name === 'EXISTING' && input.environment === 'env-prod',
      token: `tok-${candidate.name}-${input.environment}`,
    })),
  };
}

beforeEach(() => {
  listOccurrences.mockReset().mockImplementation(async (input) => occurrenceList(input));
  createKey.mockReset().mockResolvedValue({ id: 'key-new' });
  importValues.mockReset().mockResolvedValue({ imported: ['EXISTING', 'NEW'], skipped: [] });
  publishPreflight.mockReset().mockResolvedValue({ protected: false, live: false });
  readValues.mockReset().mockResolvedValue({ items: [], count: 0 });
  catalogueSecrets.clear();
  catalogueSecrets.add('TOKEN');
  vi.stubGlobal('fetch', vi.fn(() => {
    const names = [...new Set(listOccurrences.mock.calls.flatMap(([input]) => input.candidates.map((candidate: { name: string }) => candidate.name)))];
    return Promise.resolve(Response.json({ count: names.length, schema_revision: 3, items: names.map((name, index) => ({
      id: `key_123e4567-e89b-12d3-a456-4266141740${String(10 + index)}`,
      org_id: 'org_123e4567-e89b-12d3-a456-426614174001', project_id: 'prj_123e4567-e89b-12d3-a456-426614174002',
      name, folder_path: name === 'HOST' ? 'mail' : '', classification: catalogueSecrets.has(name) ? 'secret' : 'config', description: '', deprecated: false, deprecation_note: '',
      declaration: { rule: { type: 'string', allow_empty: true } },
      presence: { required_in: { mode: 'none' }, forbidden_in: { mode: 'none' } },
      group_id: '', created_at: '2026-01-01T00:00:00Z',
    })) }));
  }));
});

afterEach(async () => {
  for (const unmount of cleanups.splice(0)) await unmount();
  document.body.innerHTML = '';
  vi.unstubAllGlobals();
});

async function render(gitManaged = false, canDeclareKeys = !gitManaged) {
  const onClose = vi.fn();
  const { container, client, unmount } = await renderForm(
    <ImportWizard
      matrixRef={{ org: 'acme', project: 'app' }}
      environments={environments}
      gitManaged={gitManaged}
      canDeclareKeys={canDeclareKeys}
      onClose={onClose}
    />,
  );
  cleanups.push(unmount);
  return { container, client, onClose };
}

async function settle(): Promise<void> {
  for (let round = 0; round < 12; round += 1) {
    await act(async () => {
      await Promise.resolve();
    });
  }
  await act(async () => {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
  });
}

function button(container: HTMLElement, name: string): HTMLButtonElement {
  const found = [...container.querySelectorAll('button')].find(
    (candidate) => candidate.textContent?.trim() === name,
  );
  if (found === undefined) {
    throw new Error(`no button labelled ${name}`);
  }
  return found;
}

async function click(element: HTMLElement): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent('click', { bubbles: true }));
  });
  await settle();
}

// No environment is preselected, so most flows tick every target after the file.
async function tickEnvironments(container: HTMLElement): Promise<void> {
  for (const box of container.querySelectorAll<HTMLInputElement>('fieldset input[type="checkbox"]')) {
    if (!box.checked) await click(box);
  }
}

async function selectFile(container: HTMLElement, content: string, pick = true): Promise<void> {
  const input = container.querySelector<HTMLInputElement>('input[type="file"]');
  if (input === null) {
    throw new Error('no file input');
  }
  const file = new File([content], 'app.env', { type: 'text/plain' });
  Object.defineProperty(input, 'files', { value: [file], configurable: true });
  await act(async () => {
    input.dispatchEvent(new Event('change', { bubbles: true }));
  });
  await settle();
  if (pick) await tickEnvironments(container);
}

const FILE = 'EXISTING=1\nNEW=hello\n';

// The wizard opens on the source picker (#496); the `.env` journey is one row.
async function pickDotenv(container: HTMLElement): Promise<void> {
  const source = [...container.querySelectorAll('button')].find((candidate) =>
    candidate.textContent?.includes('.env file'),
  );
  if (source === undefined) {
    throw new Error('no .env source in the picker');
  }
  await click(source);
}

// Walk pick → source → classify → review, stopping before the final Import.
async function reachReview(container: HTMLElement): Promise<void> {
  await pickDotenv(container);
  await selectFile(container, FILE);
  await click(button(container, 'Review'));
  await click(button(container, 'Review changes'));
}

describe('ImportWizard success', () => {
  it('authorises exactly the written keys before publishing into each protected destination', async () => {
    publishPreflight.mockResolvedValue({ protected: true, live: false });
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    expect(importValues).not.toHaveBeenCalled();
    expect(container.textContent).toContain('publish:development:EXISTING,NEW');
    await click(button(container, 'Authorise import'));
    expect(importValues).toHaveBeenCalledTimes(1);
    expect(container.textContent).toContain('publish:production:NEW');
    await click(button(container, 'Authorise import'));
    expect(importValues).toHaveBeenCalledTimes(2);
  });

  it('stops the entire remaining batch when the protected publish ceremony is canceled', async () => {
    publishPreflight.mockResolvedValue({ protected: true, live: false });
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    expect(button(container, 'Cancel').disabled).toBe(true);
    await click(button(container, 'Cancel ceremony'));
    expect(importValues).not.toHaveBeenCalled();
    expect(publishPreflight).toHaveBeenCalledTimes(1);
    expect(container.textContent).toContain('Declared 1 new key');
    expect(container.textContent).toContain('No further values were sent');
  });

  it('does not create another declaration after the workflow is unmounted', async () => {
    let finish: (result: { id: string }) => void = () => {};
    createKey.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'FIRST=value\nSECOND=value\n');
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
    await click(button(container, 'Import'));
    expect(createKey).toHaveBeenCalledTimes(1);
    expect(button(container, 'Cancel').disabled).toBe(true);
    await cleanups.pop()?.();
    await act(async () => finish({ id: 'key-first' }));
    await settle();
    expect(createKey).toHaveBeenCalledTimes(1);
    expect(importValues).not.toHaveBeenCalled();
  });
  it('declares the new key, imports every environment, and reports what landed', async () => {
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));

    expect(createKey).toHaveBeenCalledTimes(1);
    expect(createKey.mock.calls[0]?.[0]).toMatchObject({
      name: 'NEW',
      classification: 'secret',
      rule: { type: 'string' },
      required: { mode: 'none' },
      forbidden: { mode: 'none' },
    });
    expect(importValues).toHaveBeenCalledTimes(2);
    const first = importValues.mock.calls[0]?.[0];
    expect(first.precondition.environment_ids).toEqual(['env-dev']);
    expect(first.precondition.definitions_revision).toBe(3);
    expect(first.precondition.occurrences).toHaveLength(2);
    expect(container.textContent).toContain('Declared 1 new key: NEW');
    expect(container.textContent).toContain('imported 2');
  });

  it('sends the token from the binding (config-intent) phase-1 read', async () => {
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    const call = importValues.mock.calls[0]?.[0];
    // env-dev tokens come from the final review read and are preserved while
    // declarations land.
    expect(call.precondition.occurrences).toContainEqual({
      key: 'NEW',
      environment_id: 'env-dev',
      token: 'tok-NEW-env-dev',
    });
    expect(listOccurrences).toHaveBeenCalledTimes(4);
  });

  it('does not rebind occurrence tokens after final review', async () => {
    const { container } = await render();
    await reachReview(container);
    const readsAtReview = listOccurrences.mock.calls.length;
    await click(button(container, 'Import'));
    expect(listOccurrences).toHaveBeenCalledTimes(readsAtReview);
  });
});

describe('ImportWizard invalid file', () => {
  it('blocks Review while any line is invalid (all-or-nothing, matching the server)', async () => {
    const { container } = await render();
    await pickDotenv(container);
    // `lower=1` fails the strict upper-snake grammar the Go parser refuses on.
    await selectFile(container, 'GOOD=1\nlower=2\n');
    expect(container.textContent).toContain('1 invalid line');
    expect(container.querySelector('[aria-label="Invalid lines"]')?.textContent).toContain(
      'Line 2',
    );
    expect(button(container, 'Review').disabled).toBe(true);
    expect(listOccurrences).not.toHaveBeenCalled();
  });

  it('clears a prior valid parse when an oversized file is then selected', async () => {
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'GOOD=1\n');
    expect(button(container, 'Review').disabled).toBe(false);

    // Selecting an oversized file must invalidate the earlier importable parse,
    // not merely show an error while Review stays enabled.
    const input = container.querySelector<HTMLInputElement>('input[type="file"]');
    if (input === null) throw new Error('no file input');
    const big = new File(['x'], 'big.env', { type: 'text/plain' });
    Object.defineProperty(big, 'size', { value: MAX_FILE_BYTES + 1, configurable: true });
    Object.defineProperty(input, 'files', { value: [big], configurable: true });
    await act(async () => {
      input.dispatchEvent(new Event('change', { bubbles: true }));
    });
    await settle();

    expect(container.textContent).toContain('exceeds');
    expect(button(container, 'Review').disabled).toBe(true);
  });
});

describe('ImportWizard targets and empty values', () => {
  it('preselects no environment and blocks Review until one is chosen', async () => {
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, FILE, false);
    expect(button(container, 'Review').disabled).toBe(true);
    expect(container.textContent).toContain('Choose at least one environment');
    const box = container.querySelector<HTMLInputElement>('fieldset input[type="checkbox"]');
    if (box === null) throw new Error('no environment checkbox');
    await click(box);
    expect(button(container, 'Review').disabled).toBe(false);
  });

  it('declares a key with an empty source value as allow_empty and shows the plaintext reminder', async () => {
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'BLANK=\nFULL=x\n');
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
    await click(button(container, 'Import'));
    const rules = new Map(createKey.mock.calls.map(([call]) => [call.name, call.rule]));
    expect(rules.get('BLANK')).toEqual({ type: 'string', allowEmpty: true });
    expect(rules.get('FULL')).toEqual({ type: 'string' });
    expect(container.textContent).toContain('still holds these values in plaintext');
  });

  it('names inline-# and multi-line values in the review before anything is written', async () => {
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'NOTE=debug   # aside\nPEM="first\nsecond"\n');
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
    expect(container.textContent).toContain('keep it as part of the value: NOTE.');
    expect(container.textContent).toContain('PEM (2 lines)');
    expect(importValues).not.toHaveBeenCalled();
  });
});

describe('ImportWizard conflicts', () => {
  it('offers differing and secret keys only, and masks every secret value', async () => {
    listOccurrences.mockImplementation(async (input) => ({
      environment_id: input.environment,
      definitions_revision: 3n,
      items: input.candidates.map((candidate: { name: string }) => ({
        name: candidate.name,
        declared: true,
        set: true,
        classification: candidate.name === 'TOKEN' ? 'secret' : 'config',
        token: `tok-${candidate.name}`,
      })),
    }));
    readValues.mockResolvedValue({
      count: 3,
      items: [
        { name: 'HOST', classification: 'config', set: true, value: 'old.example' },
        { name: 'SAME', classification: 'config', set: true, value: 'x' },
        // Even a value the server did send for a secret is neither compared nor shown.
        { name: 'TOKEN', classification: 'secret', set: true, value: 'filesecret' },
      ],
    });
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'HOST=new.example\nSAME=x\nTOKEN=filesecret\n');
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
    const text = container.textContent ?? '';
    expect(text).toContain('old.example → new.example');
    expect(text).toContain('Unchanged (same value): SAME');
    expect(text).toContain('Already set, not compared');
    expect(text).toContain('value masked');
    expect(text).not.toContain('filesecret');
    const boxes = [...container.querySelectorAll('label')].map((label) => label.textContent?.trim());
    expect(boxes).toContain('Overwrite HOST');
    expect(boxes).toContain('Overwrite TOKEN');
    expect(text).toContain('config, in folder mail');
    expect(text).toContain('in no folder');
    expect(boxes).not.toContain('Overwrite SAME');
  });
});

describe('ImportWizard final read', () => {
  it('masks a key that became secret after discovery', async () => {
    catalogueSecrets.clear();
    listOccurrences.mockImplementation(async (input) => ({
      environment_id: input.environment,
      definitions_revision: 3n,
      items: input.candidates.map((candidate: { name: string; classification: string }) => ({
        name: candidate.name,
        declared: true,
        set: false,
        // The discovery read asks with a secret intent, the final one does not.
        classification: candidate.classification === 'secret' ? 'config' : 'secret',
        token: `tok-${candidate.name}`,
      })),
    }));
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'TOKEN=filesecret\n');
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
    expect(container.textContent).toContain('value masked');
    expect(container.textContent).not.toContain('filesecret');
  });
});

describe('ImportWizard secret in any read', () => {
  const reads = (classification: (environment: string) => string) =>
    listOccurrences.mockImplementation(async (input) => ({
      environment_id: input.environment,
      definitions_revision: 3n,
      items: input.candidates.map((candidate: { name: string }) => ({
        name: candidate.name,
        declared: true,
        set: true,
        classification: classification(input.environment),
        token: `tok-${candidate.name}`,
      })),
    }));
  const cell = (classification: string, value: string) => ({
    count: 1,
    items: [{ name: 'TOKEN', classification, set: true, value }],
  });

  async function review() {
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, 'TOKEN=filesecret\n');
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
    expect(container.textContent).toContain('value masked');
    expect(container.textContent).not.toContain('filesecret');
    expect(container.textContent).not.toContain('oldvalue');
  }

  it('masks when only the values read says secret', async () => {
    catalogueSecrets.clear();
    reads(() => 'config');
    readValues.mockResolvedValue(cell('secret', 'oldvalue'));
    await review();
  });

  it('masks when only the catalogue says secret', async () => {
    reads(() => 'config');
    readValues.mockResolvedValue(cell('config', 'oldvalue'));
    await review();
  });

  it('masks every environment when one of them says secret', async () => {
    catalogueSecrets.clear();
    reads((environment) => (environment === 'env-prod' ? 'secret' : 'config'));
    readValues.mockResolvedValue(cell('config', 'oldvalue'));
    await review();
  });
});

describe('ImportWizard server skips', () => {
  it('names a key the server skipped after the review', async () => {
    importValues.mockResolvedValue({ imported: [], skipped: ['NEW'] });
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    expect(container.textContent).toContain('skipped 1 (NEW)');
  });
});

describe('ImportWizard final read in progress', () => {
  it('freezes the classify choices until the review opens', async () => {
    readValues.mockReturnValue(new Promise(() => {}));
    const { container } = await render();
    await pickDotenv(container);
    await selectFile(container, FILE);
    await click(button(container, 'Review'));
    const choices = () => [...container.querySelectorAll('fieldset')]
      .find((fieldset) => fieldset.textContent?.includes('Classify new keys'))?.disabled;
    expect(choices()).toBe(false);
    await click(button(container, 'Review changes'));
    expect(choices()).toBe(true);
  });
});

describe('ImportWizard refusals', () => {
  it('surfaces an authorization refusal per environment', async () => {
    importValues.mockRejectedValue(new ApiError(403, 'forbidden'));
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    expect(container.textContent).toContain('do not have permission to import');
  });

  it('quotes a validation refusal detail verbatim', async () => {
    importValues.mockRejectedValue(new ApiError(400, 'bad request', 'INVALID is not declared'));
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    expect(container.textContent).toContain('INVALID is not declared');
  });

  it('explains a stale-state 409 with a re-review recovery', async () => {
    importValues.mockRejectedValue(new ApiError(409, 'conflict'));
    const { container } = await render();
    await reachReview(container);
    await click(button(container, 'Import'));
    expect(container.textContent).toContain('moved before this import ran');
  });
});

describe('ImportWizard without permission to declare', () => {
  it('skips new-key declaration, says why, and never blames Git', async () => {
    importValues.mockResolvedValue({ imported: ['EXISTING'], skipped: [] });
    const { container } = await render(false, false);
    await pickDotenv(container);
    await selectFile(container, FILE);
    await click(button(container, 'Review'));
    expect(container.textContent).toContain('cannot be declared here');
    expect(container.textContent).toContain(
      'You do not have permission to declare keys in this project.',
    );
    expect(container.textContent).not.toContain('managed in Git');
    await click(button(container, 'Review changes'));
    await click(button(container, 'Import'));
    expect(createKey).not.toHaveBeenCalled();
    const sent = importValues.mock.calls[0]?.[0];
    expect(sent.entries.map((entry: { key: string }) => entry.key)).toEqual(['EXISTING']);
  });
});

describe('ImportWizard git-managed', () => {
  it('skips new-key declaration and imports only declared keys', async () => {
    importValues.mockResolvedValue({ imported: ['EXISTING'], skipped: [] });
    const { container } = await render(true);
    await pickDotenv(container);
    await selectFile(container, FILE);
    await click(button(container, 'Review'));
    // The git-managed notice is its own alert; the dropped-keys line names the
    // skipped keys and the recovery.
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('managed in Git');
    expect(container.textContent).toContain('cannot be declared here');
    expect(container.textContent).toContain(
      'Declare the missing keys with definitions plan / definitions apply, then import again.',
    );
    expect(container.querySelector('.matrix-editor__eyebrow')?.textContent).toMatch(/^Import\s*·\s*Step 3 of 5$/);
    await click(button(container, 'Review changes'));
    await click(button(container, 'Import'));
    expect(createKey).not.toHaveBeenCalled();
    const sent = importValues.mock.calls[0]?.[0];
    expect(sent.entries.map((entry: { key: string }) => entry.key)).toEqual(['EXISTING']);
  });
});

// Searches every hook value and prop of the committed React tree, memoized ones included.
function heldInState(container: HTMLElement, needle: string): boolean {
  const seen = new Set<unknown>();
  const field = (value: unknown, name: string): unknown =>
    typeof value === 'object' && value !== null ? Object.getOwnPropertyDescriptor(value, name)?.value : undefined;
  const contains = (value: unknown): boolean => {
    if (typeof value === 'string') return value.includes(needle);
    if (typeof value !== 'object' || value === null || value instanceof Node || seen.has(value)) return false;
    seen.add(value);
    if (value instanceof Map || value instanceof Set) return [...value].some(contains);
    // A dev-build element's `_owner` leads back to fibers, stale alternates included.
    return Object.entries(value).some(([name, item]) => name !== '_owner' && contains(item));
  };
  const walk = (fiber: unknown): boolean => {
    if (typeof fiber !== 'object' || fiber === null) return false;
    for (let hook = field(fiber, 'memoizedState'); typeof hook === 'object' && hook !== null; hook = field(hook, 'next')) {
      if (contains(field(hook, 'memoizedState'))) return true;
    }
    if (contains(field(fiber, 'memoizedProps'))) return true;
    return walk(field(fiber, 'child')) || walk(field(fiber, 'sibling'));
  };
  const key = Object.keys(container).find((name) => name.startsWith('__reactContainer$'));
  if (key === undefined) throw new Error('no React root on the container');
  return walk(field(field(field(container, key), 'stateNode'), 'current'));
}

describe('ImportWizard value custody', () => {
  const SECRET = 'plaintext-sentinel';
  const MANIFEST = `kind: Secret\nmetadata:\n  name: app\nstringData:\n  EXISTING: ${SECRET}\n`;
  async function reachConnectorReview(container: HTMLElement): Promise<void> {
    await click([...container.querySelectorAll('button')].find((node) => node.textContent?.includes('Kubernetes Secret')) ?? container);
    await selectFile(container, MANIFEST);
    await click(button(container, 'Review'));
    await click(button(container, 'Review changes'));
  }

  it.each([
    ['.env', async (container: HTMLElement) => {
      await pickDotenv(container);
      await selectFile(container, `EXISTING=${SECRET}\n`);
      await click(button(container, 'Review'));
      await click(button(container, 'Review changes'));
    }],
    ['connector', reachConnectorReview],
  ])('keeps no %s value in component state once the result arrives', async (_journey, reach) => {
    const { container } = await render();
    await reach(container);
    expect(heldInState(container, SECRET)).toBe(true);
    await click(button(container, 'Import'));
    expect(importValues).toHaveBeenCalled();
    expect(container.querySelector('[aria-label="Import results"]')).not.toBeNull();
    expect(heldInState(container, SECRET)).toBe(false);
  });

  it('keeps no connector value after a canceled publish ceremony', async () => {
    publishPreflight.mockResolvedValue({ protected: true, live: false });
    const { container } = await render();
    await reachConnectorReview(container);
    expect(heldInState(container, SECRET)).toBe(true);
    await click(button(container, 'Import'));
    await click(button(container, 'Cancel ceremony'));
    expect(container.querySelector('[aria-label="Import results"]')).not.toBeNull();
    expect(heldInState(container, SECRET)).toBe(false);
  });

  it('clears connector values when the session is retired', async () => {
    const { container, client } = await render();
    await reachConnectorReview(container);
    expect(heldInState(container, SECRET)).toBe(true);
    await act(async () => retireSensitiveOperations(client));
    expect(heldInState(container, SECRET)).toBe(false);
  });
});

describe('file inputs in the desktop app', () => {
  afterEach(() => { dismissContinueInBrowser(); });
  async function fallback(source: string) {
    vi.stubGlobal('location', { protocol: 'wails:', origin: 'wails://x' });
    const { container } = await render();
    await click([...container.querySelectorAll('button')].find((node) => node.textContent?.includes(source)) ?? container);
    const offer = button(container, 'File picker not opening? Continue in browser');
    await click(offer);
  }
  it.each(['.env file', 'Kubernetes'])('offers Continue in browser beside the %s picker', async (source) => {
    await fallback(source);
    expect(continueInBrowserReason()).toContain('file picker does not open');
  });
});
