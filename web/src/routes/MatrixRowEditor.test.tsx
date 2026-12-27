// @vitest-environment happy-dom
import { act } from 'react';
import { renderForm } from '../testkit/renderForm.tsx';
import { MemoryRouter } from 'react-router';
import { QueryClient } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { retireSensitiveOperations } from '../api/sensitiveMutation.ts';
import { MatrixRowEditor, type MatrixEditorChange } from './MatrixRowEditor.tsx';

type MatrixRowEditorProps = Parameters<typeof MatrixRowEditor>[0];

const environmentId = 'env_01989abc-def0-7123-8123-123456789abc';
const environment: MatrixRowEditorProps['rows'][number]['environment'] = {
  id: environmentId,
  org_id: 'org_01989abc-def0-7123-8123-123456789abc',
  project_id: 'prj_01989abc-def0-7123-8123-123456789abc',
  name: 'development',
  display_order: 0,
  created_at: '2026-08-23T08:00:00Z',
};
const keyRecord: MatrixRowEditorProps['keyRecord'] = {
  id: 'key_01989abc-def0-7123-8123-123456789abc',
  org_id: environment.org_id,
  project_id: environment.project_id,
  name: 'LOG_LEVEL',
  folder_path: '',
  classification: 'config',
  description: '',
  deprecated: false,
  deprecation_note: '',
  declaration: { rule: { type: 'string', allow_empty: true } },
  presence: {
    required_in: { mode: 'none' },
    forbidden_in: { mode: 'none' },
  },
  group_id: '',
  created_at: '2026-08-23T08:00:00Z',
};
const rows: MatrixRowEditorProps['rows'] = [{
  environmentId,
  environment,
  protected: false,
  degraded: false,
  cell: {
    key_id: keyRecord.id,
    name: keyRecord.name,
    classification: 'config',
    set: true,
    revealed: true,
    value: 'published',
  },
  signal: undefined,
  draftPreview: undefined,
  problems: [],
}];

afterEach(() => document.body.replaceChildren());

describe('MatrixRowEditor draft ownership', () => {
  it('restores the initial value after type, clear, then keep', async () => {
    const view = await renderEditor();

    const textarea = view.container.querySelector<HTMLTextAreaElement>('textarea');
    const clearButton = [...view.container.querySelectorAll('button')].find((candidate) =>
      candidate.textContent?.startsWith('Clear '),
    );
    if (textarea === null || clearButton === undefined) {
      throw new Error('row controls are missing');
    }

    await act(async () => typeInto(textarea, 'edited'));
    await act(async () => clearButton.click());
    await act(async () => clearButton.click());

    const saveButton = view.container.querySelector<HTMLButtonElement>('button[type="submit"]');
    expect(textarea.value).toBe('published');
    expect(saveButton?.disabled).toBe(true);

    await view.unmount();
  });

  it('submits a touched empty field as an explicit set', async () => {
    const view = await renderEditor();

    const textarea = view.container.querySelector<HTMLTextAreaElement>('textarea');
    const saveButton = view.container.querySelector<HTMLButtonElement>('button[type="submit"]');
    if (textarea === null || saveButton === null) {
      throw new Error('row form controls are missing');
    }

    await act(async () => typeInto(textarea, ''));
    await act(async () => saveButton.click());

    expect(view.onApply).toHaveBeenCalledWith([
      { environmentId, operation: 'set', value: '' },
    ]);

    await view.unmount();
  });
});

describe('MatrixRowEditor without edit authority (#1803)', () => {
  it('offers no write, clear or declaration edit on a cell the caller cannot edit', async () => {
    const view = await renderEditor(keyRecord, rows.map((row) => ({
      ...row,
      cell: row.cell === undefined ? undefined : { ...row.cell, can_edit: false, can_edit_declaration: false },
    })));
    expect(view.container.querySelector<HTMLTextAreaElement>('textarea')?.readOnly).toBe(true);
    expect(view.container.querySelector('button[type="submit"]')).toBeNull();
    const words = [...view.container.querySelectorAll('button, a')].map((control) => control.textContent);
    expect(words.filter((word) => word?.startsWith('Clear '))).toEqual([]);
    expect(words).toContain('View declaration');
    expect(words).not.toContain('Edit declaration');
    expect(view.container.textContent).toContain('You cannot edit this value here.');
    await view.unmount();
  });
});

describe('MatrixRowEditor with edit in another environment only (#1803)', () => {
  it('offers no Save on the cell that cannot be edited', async () => {
    const other = `${environmentId.slice(0, -1)}d`;
    const view = await renderEditor(keyRecord, rows.flatMap((row) => [
      { ...row, cell: row.cell === undefined ? undefined : { ...row.cell, can_edit: false } },
      { ...row, environmentId: other, environment: { ...row.environment, id: other, name: 'staging' } },
    ]));
    expect(view.container.querySelector('button[type="submit"]')).toBeNull();
    await view.unmount();
  });
});

describe('MatrixRowEditor copy destinations (#1803)', () => {
  it('still offers one the caller cannot edit: copying needs publish there', async () => {
    const other = `${environmentId.slice(0, -1)}d`;
    const view = await renderEditor(keyRecord, rows.flatMap((row) => [
      row,
      {
        ...row,
        environmentId: other,
        environment: { ...row.environment, id: other, name: 'staging' },
        cell: row.cell === undefined ? undefined : { ...row.cell, can_edit: false },
      },
    ]));
    const toggle = [...view.container.querySelectorAll('button')].find((button) => button.textContent?.startsWith('Copy published'));
    await act(async () => toggle?.click());
    expect(view.container.querySelector('#matrix-editor-copy')?.textContent).toContain('staging');
    await view.unmount();
  });
});

describe('MatrixRowEditor provenance', () => {
  it('names the writer with the ID on hover, and shows the ID alone when unnamed', async () => {
    const written = (extra: { updated_by_name?: string }): MatrixRowEditorProps['rows'] =>
      rows.map((row) => ({
        ...row,
        cell: { key_id: keyRecord.id, name: keyRecord.name, classification: 'config', set: true, revealed: true, value: 'published', updated_by: 'usr_writer', ...extra },
      }));
    const view = await renderEditor(keyRecord, written({ updated_by_name: 'Dana Jacobs' }));
    expect(view.container.querySelector('[title="usr_writer"]')?.textContent).toBe('Dana Jacobs');
    await view.unmount();

    const bare = await renderEditor(keyRecord, written({}));
    expect(bare.container.querySelector('.matrix-editor__provenance .mono')?.textContent).toBe('usr_writer');
    await bare.unmount();
  });
});

async function renderEditor(record: MatrixRowEditorProps['keyRecord'] = keyRecord, entries: MatrixRowEditorProps['rows'] = rows) {
  const onApply = vi
    .fn<(changes: readonly MatrixEditorChange[]) => Promise<void>>()
    .mockResolvedValue(undefined);
  const queries = new QueryClient({ defaultOptions: { queries: { enabled: false } } });
  const { container, unmount } = await renderForm(
    <MemoryRouter>
      <MatrixRowEditor
        refData={{ org: 'org-a', project: 'project-a' }}
        keyRecord={record}
        environmentId={environmentId}
        rows={entries}
        busy={false}
        mutationError={null}
        onClose={vi.fn()}
        onApply={onApply}
        onCopy={vi.fn()}
        onDiscard={vi.fn(async () => {})}
      />
    </MemoryRouter>,
    { client: queries },
  );

  return {
    container,
    queries,
    onApply,
    unmount,
  };
}

describe('MatrixRowEditor degraded columns (#451)', () => {
  const degradedRows: MatrixRowEditorProps['rows'] = [
    rows[0]!,
    {
      environmentId: 'env_01989abc-def0-7123-8123-1234567890ff',
      environment: { ...environment, id: 'env_01989abc-def0-7123-8123-1234567890ff', name: 'production' },
      protected: false,
      degraded: true,
      cell: undefined,
      signal: undefined,
      draftPreview: undefined,
      problems: [],
    },
  ];

  async function renderWith(rowsInput: MatrixRowEditorProps['rows']) {
    const onApply = vi
      .fn<(changes: readonly MatrixEditorChange[]) => Promise<void>>()
      .mockResolvedValue(undefined);
    const onCopy = vi.fn();
    const queries = new QueryClient({ defaultOptions: { queries: { enabled: false } } });
    const { container, unmount } = await renderForm(
      <MemoryRouter>
        <MatrixRowEditor
          refData={{ org: 'org-a', project: 'project-a' }}
          keyRecord={keyRecord}
          environmentId={environmentId}
          rows={rowsInput}
          busy={false}
          mutationError={null}
          onClose={vi.fn()}
          onApply={onApply}
          onCopy={onCopy}
          onDiscard={vi.fn(async () => {})}
        />
      </MemoryRouter>,
      { client: queries },
    );
    return { container, onApply, onCopy, unmount };
  }

  it('keeps what was typed over a draft when the server refuses to discard it', async () => {
    const onDiscard = vi.fn(async () => {
      throw new Error('refused');
    });
    const [source] = degradedRows;
    if (source === undefined) throw new Error('no source row');
    const view = await renderForm(
      <MemoryRouter>
        <MatrixRowEditor
          refData={{ org: 'org-a', project: 'project-a' }}
          keyRecord={keyRecord}
          environmentId={environmentId}
          rows={[{ ...source, signal: { key_id: keyRecord.id, name: keyRecord.name, classification: 'config', pending_by_others: false, pending: { versionId: 'pcv_a', operation: 'unset' } } }]}
          busy={false}
          mutationError={null}
          onClose={vi.fn()}
          onApply={vi.fn()}
          onCopy={vi.fn()}
          onDiscard={onDiscard}
        />
      </MemoryRouter>,
      { client: new QueryClient({ defaultOptions: { queries: { enabled: false } } }) },
    );
    const textarea = view.container.querySelector('textarea');
    if (textarea === null) throw new Error('no value field');
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')?.set?.call(textarea, 'typed');
      textarea.dispatchEvent(new Event('input', { bubbles: true }));
    });
    const button = [...view.container.querySelectorAll('button')].find((candidate) => candidate.textContent?.startsWith('Discard'));
    await act(async () => button?.click());
    expect(onDiscard).toHaveBeenCalledWith(environmentId, 'pcv_a');
    expect(textarea.value).toBe('typed');
    expect(document.activeElement).toBe(textarea);
    await view.unmount();
  });

  it('keeps keyboard focus on the field once a discard removes its button', async () => {
    const [source] = degradedRows;
    if (source === undefined) throw new Error('no source row');
    // Never settles during the test: the refetch removes the button while the request is in flight.
    let finish = () => {};
    const pending = new Promise<void>((resolve) => {
      finish = resolve;
    });
    const editor = (rows: MatrixRowEditorProps['rows']) => (
      <MemoryRouter>
        <MatrixRowEditor
          refData={{ org: 'org-a', project: 'project-a' }}
          keyRecord={keyRecord}
          environmentId={environmentId}
          rows={rows}
          busy={false}
          mutationError={null}
          onClose={vi.fn()}
          onApply={vi.fn()}
          onCopy={vi.fn()}
          onDiscard={() => pending}
        />
      </MemoryRouter>
    );
    const view = await renderForm(
      editor([{ ...source, signal: { key_id: keyRecord.id, name: keyRecord.name, classification: 'config', pending_by_others: false, pending: { versionId: 'pcv_a', operation: 'unset' } } }]),
      { client: new QueryClient({ defaultOptions: { queries: { enabled: false } } }) },
    );
    const button = [...view.container.querySelectorAll('button')].find((candidate) => candidate.textContent?.startsWith('Discard'));
    button?.focus();
    expect(document.activeElement).toBe(button);
    // Enter and Space on a focused button arrive as this click; happy-dom does not synthesize it from a key event.
    await act(async () => button?.click());
    // The refetch drops the draft, and the button with it.
    await view.rerender(editor([{ ...source, signal: undefined }]));
    expect(button?.isConnected).toBe(false);
    expect(document.activeElement).toBe(view.container.querySelector('textarea'));
    await act(async () => finish());
    await view.unmount();
  });

  it('excludes a degraded column from bulk edit and copy destinations', async () => {
    const view = await renderWith(degradedRows);

    const editAll = [...view.container.querySelectorAll('button')].find(
      (button) => button.textContent === 'Edit all environments',
    );
    if (editAll === undefined) throw new Error('edit-all toggle missing');
    await act(async () => editAll.click());

    // Only the readable source column is editable, the degraded column is not.
    expect(view.container.querySelectorAll('textarea[id^="matrix-edit-"]')).toHaveLength(1);
    expect(view.container.textContent).not.toContain('production');

    const copyToggle = [...view.container.querySelectorAll('button')].find((button) =>
      button.textContent?.startsWith('Copy'),
    );
    if (copyToggle !== undefined) {
      await act(async () => copyToggle.click());
      // The degraded column is not offered as a copy destination.
      expect(view.container.textContent).not.toContain('production');
    }

    await view.unmount();
  });
});

function typeInto(textarea: HTMLTextAreaElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')?.set;
  if (setter === undefined) throw new Error('HTMLTextAreaElement exposes no value setter');
  setter.call(textarea, value);
  textarea.dispatchEvent(new Event('input', { bubbles: true }));
}

it('clears secret fill-all input on transfer, refusal and session retirement', async () => {
  const first = rows[0];
  if (first === undefined) throw new Error('fixture row is missing');
  const secretRows: MatrixRowEditorProps['rows'] = [first, {
    ...first, environmentId: 'env-second', environment: { ...environment, id: 'env-second', name: 'production' },
  }].map((row) => ({ ...row, cell: undefined }));
  const view = await renderEditor({ ...keyRecord, classification: 'secret' }, secretRows);
  const button = (label: string) => {
    const result = [...view.container.querySelectorAll('button')].find((node) => node.textContent === label);
    if (result === undefined) throw new Error(`Missing button: ${label}`);
    return result;
  };
  try {
    await act(async () => button('Edit all environments').click());
    const fill = view.container.querySelector<HTMLTextAreaElement>('textarea#matrix-fill-all');
    if (fill === null) throw new Error('fill-all input missing');
    // A masked textarea, not a password input: newlines survive.
    expect(fill.classList.contains('matrix-editor__value--masked')).toBe(true);
    const rowValues = () =>
      [...view.container.querySelectorAll<HTMLTextAreaElement>('textarea[id^="matrix-edit-"]')].map((node) => node.value);
    await act(async () => typeInto(fill, 'SENTINEL-fill-all'));
    await act(async () => button('Fill all').click());
    expect(fill.value).toBe('');
    expect(rowValues()).toEqual(['SENTINEL-fill-all', 'SENTINEL-fill-all']);
    view.onApply.mockRejectedValueOnce(new Error('Refused'));
    await act(async () => button('Save 2 drafts').click());
    expect(view.onApply).toHaveBeenCalledOnce();
    expect(rowValues()).toEqual(['', '']);
    expect(view.container.textContent).toContain('Re-enter the value');
    await act(async () => typeInto(fill, 'SENTINEL-session-fill'));
    await act(async () => retireSensitiveOperations(view.queries));
    expect(fill.value).toBe('');
    expect(view.queries.getMutationCache().getAll()).toEqual([]);
  } finally { await view.unmount(); }
});

describe('MatrixRowEditor surface (a11y audit)', () => {
  const twoRows: MatrixRowEditorProps['rows'] = [rows[0]!, {
    ...rows[0]!,
    environmentId: 'env-second',
    environment: { ...environment, id: 'env-second', name: 'production' },
    cell: undefined,
  }];
  const button = (container: HTMLElement, label: string) => {
    const result = [...container.querySelectorAll('button')].find((node) => node.textContent === label);
    if (result === undefined) throw new Error(`Missing button: ${label}`);
    return result;
  };

  it('labels the dialog by its heading, and closes on Close and on a real backdrop click', async () => {
    const onClose = vi.fn();
    const queries = new QueryClient({ defaultOptions: { queries: { enabled: false } } });
    const { container, unmount } = await renderForm(
      <MemoryRouter>
        <MatrixRowEditor
          refData={{ org: 'org-a', project: 'project-a' }}
          keyRecord={keyRecord}
          environmentId={environmentId}
          rows={rows}
          busy={false}
          mutationError={null}
          onClose={onClose}
          onApply={vi.fn()}
          onCopy={vi.fn()}
          onDiscard={vi.fn(async () => {})}
        />
      </MemoryRouter>,
      { client: queries },
    );
    const dialog = container.querySelector('dialog');
    if (dialog === null) throw new Error('dialog missing');
    const heading = dialog.querySelector('h2');
    expect(heading?.id).toBeTruthy();
    expect(dialog.getAttribute('aria-labelledby')).toBe(heading?.id);
    expect(heading?.textContent).toBe(keyRecord.name);

    // The footer remains available alongside the corner close.
    expect(onClose).not.toHaveBeenCalled();
    await act(async () => button(container, 'Close').click());
    expect(onClose).toHaveBeenCalledOnce();

    // And the backdrop, through the atom's opt-in `onBackdropClick`: a click on
    // the dialog's own padding is NOT a walk away, one outside its box is.
    dialog.getBoundingClientRect = () =>
      ({ left: 100, top: 100, right: 300, bottom: 300, width: 200, height: 200, x: 100, y: 100, toJSON: () => ({}) });
    const at = (kind: 'mousedown' | 'click', clientX: number, clientY: number) =>
      act(async () => {
        dialog.dispatchEvent(new MouseEvent(kind, { bubbles: true, clientX, clientY }));
      });
    await at('mousedown', 150, 150);
    await at('click', 150, 150);
    expect(onClose).toHaveBeenCalledOnce();
    // A drag that starts in the editor and releases past its edge is a text
    // selection: both ends have to land on the scrim before the edit is dropped.
    await at('mousedown', 150, 150);
    await at('click', 10, 10);
    expect(onClose).toHaveBeenCalledOnce();
    await at('mousedown', 10, 10);
    await at('click', 10, 10);
    expect(onClose).toHaveBeenCalledTimes(2);
    const corner = dialog.querySelector<HTMLButtonElement>('.dialog__header button');
    expect(corner?.getAttribute('aria-label')).toBe('Close dialog');
    expect(corner?.type).toBe('button');
    await act(async () => corner?.click());
    expect(onClose).toHaveBeenCalledTimes(3);
    const cancel = new Event('cancel', { cancelable: true });
    await act(async () => dialog.dispatchEvent(cancel));
    expect(cancel.defaultPrevented).toBe(true);
    expect(onClose).toHaveBeenCalledTimes(4);
    await unmount();
  });

  it('toggles edit-all through its label and offers the per-row clear only in the single view', async () => {
    const view = await renderEditor(keyRecord, twoRows);
    const clearButtons = () =>
      [...view.container.querySelectorAll('button')].filter((node) => node.textContent?.startsWith('Clear '));
    expect(clearButtons()).toHaveLength(1);
    const toggle = button(view.container, 'Edit all environments');
    // The label carries the mode, so no ARIA state repeats it: the panel is
    // always on screen (not a disclosure) and the name flips (not a toggle).
    expect(toggle.getAttribute('aria-pressed')).toBeNull();
    expect(toggle.getAttribute('aria-expanded')).toBeNull();

    // A mode switch, not a dialog action: the panel it changes exists, and it
    // FOLLOWS the button in the document, so Tab after clicking walks into
    // what changed.
    const panel = view.container.querySelector('.matrix-row-editor__panel');
    expect(panel).not.toBeNull();
    expect(view.container.querySelector('.dialog__actions')?.contains(toggle)).toBe(false);
    expect(panel === null ? 0 : toggle.compareDocumentPosition(panel)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );

    await act(async () => toggle.click());
    expect(clearButtons()).toHaveLength(0);
    expect(panel?.querySelector('textarea#matrix-fill-all')).not.toBeNull();
    // Same button, renamed: the label is the whole state, so the
    // all-environments mode is announced by looking it up under the new name.
    const back = button(view.container, 'Back to development only');
    expect(back).toBe(toggle);
    expect(back.getAttribute('aria-pressed')).toBeNull();
    await act(async () => back.click());
    expect(clearButtons()).toHaveLength(1);
    await view.unmount();
  });

  it('summarises the declaration in words with the raw JSON nested, and links to the declaration', async () => {
    const view = await renderEditor({
      ...keyRecord,
      declaration: { rule: { type: 'string', pattern: '^[a-z]+$', max_length: 8 } },
      presence: {
        required_in: { mode: 'explicit', environment_ids: ['env-second'] },
        forbidden_in: { mode: 'none' },
      },
    }, twoRows);
    const schema = view.container.querySelector('.matrix-editor__schema');
    expect(schema?.querySelector('p')?.textContent).toMatch(/^string\s*·\s*pattern\s*·\s*range\s*·\s*required in production$/);
    expect(schema?.querySelector(':scope > details > summary')?.textContent).toBe('Raw declaration');
    expect([...view.container.querySelectorAll('a')].some((a) => a.textContent === 'Edit declaration')).toBe(true);
    await view.unmount();
  });

  it('reads state as set/absent and pending set/clear, and marks errors with a glyph', async () => {
    const view = await renderEditor(
      { ...keyRecord, declaration: { any_of: [{ type: 'boolean' }, { type: 'integer', min: 5n }] } },
      [{ ...rows[0]!, cell: undefined, signal: { key_id: keyRecord.id, name: keyRecord.name, classification: 'config', pending_by_others: false, pending: { versionId: 'v1', operation: 'unset' } }, problems: [{ message: 'LOG_LEVEL is required in development but is absent.' }] }],
    );
    const head = view.container.querySelector('.matrix-row-editor__row-head')?.textContent ?? '';
    expect(head).toContain('· absent');
    expect(head).toContain('pending clear');
    expect(view.container.querySelector('.matrix-row-editor__row-head svg.glyph')).not.toBeNull();
    const textarea = view.container.querySelector<HTMLTextAreaElement>('textarea[id^="matrix-edit-"]');
    if (textarea === null) throw new Error('textarea missing');

    // A lone standing problem is the control's own error: announced, glyphed,
    // and it marks the control invalid rather than floating above it.
    const fieldError = () => view.container.querySelector('.matrix-row-editor__row .field__error');
    expect(fieldError()?.getAttribute('role')).toBe('alert');
    expect(fieldError()?.textContent).toContain('LOG_LEVEL is required in development but is absent.');
    expect(textarea.getAttribute('aria-invalid')).toBe('true');
    // The any_of alternatives stay described alongside the error.
    expect(textarea.getAttribute('aria-describedby')).toBe(`${textarea.id}-hint ${fieldError()?.id ?? ''}`);

    // Typing an invalid value hands the error slot to the live validation; the
    // standing problem steps aside into the alert above the control, where it
    // keeps the danger treatment a violation earns.
    await act(async () => typeInto(textarea, 'abc'));
    expect(fieldError()?.textContent).toContain('Enter a boolean (true or false), or an integer at least 5.');
    expect(fieldError()?.querySelector('.alert__glyph[aria-hidden="true"]')).not.toBeNull();
    const standing = view.container.querySelector('.matrix-row-editor__row .alert');
    expect(standing?.getAttribute('role')).toBe('alert');
    expect(standing?.textContent).toContain('LOG_LEVEL is required in development but is absent.');
    await view.unmount();
  });

  it('names the any_of alternatives before anything is typed', async () => {
    const view = await renderEditor({ ...keyRecord, declaration: { any_of: [{ type: 'boolean' }, { type: 'integer', min: 5n }] } });
    const hint = view.container.querySelector('.matrix-row-editor__row .field__hint');
    expect(hint?.textContent).toBe('Valid as a boolean (true or false), or an integer at least 5.');
    await view.unmount();
  });

  it('warns when editing a deprecated key, naming where it still has a value', async () => {
    const view = await renderEditor({ ...keyRecord, deprecated: true, deprecation_note: 'Use LOG_LEVEL_V2.' });
    const warning = [...view.container.querySelectorAll('.notice')].find((node) => node.textContent?.includes('deprecated'));
    expect(warning?.textContent).toBe(
      'This key is deprecated. Use LOG_LEVEL_V2. It still has 1 live value across development. Remove the values before deleting the key.',
    );
    expect(warning?.querySelector('.glyph')).not.toBeNull();
    await view.unmount();
  });

  it('drops the standing problem from the control once a valid replacement is typed', async () => {
    const view = await renderEditor(
      { ...keyRecord, declaration: { any_of: [{ type: 'boolean' }, { type: 'integer', min: 5n }] } },
      [{ ...rows[0]!, cell: undefined, problems: [{ message: 'LOG_LEVEL is required in development but is absent.' }] }],
    );
    const textarea = view.container.querySelector<HTMLTextAreaElement>('textarea[id^="matrix-edit-"]');
    if (textarea === null) throw new Error('textarea missing');
    expect(textarea.getAttribute('aria-invalid')).toBe('true');

    // The operator answers the problem: the control is about what was typed,
    // and that is valid, so nothing here is invalid any more. The standing
    // problem is still true of what is published, so it stays, above the
    // control and out of its error slot.
    await act(async () => typeInto(textarea, 'true'));
    expect(textarea.getAttribute('aria-invalid')).toBeNull();
    expect(textarea.getAttribute('aria-describedby')).toBe(`${textarea.id}-hint`);
    expect(view.container.querySelector('.matrix-row-editor__row .field__error')).toBeNull();
    const standing = view.container.querySelector('.matrix-row-editor__row .alert');
    expect(standing?.getAttribute('role')).toBe('alert');
    expect(standing?.textContent).toContain('LOG_LEVEL is required in development but is absent.');
    await view.unmount();
  });

  it('opens the copy panel from a toggle beside it, not from the action row', async () => {
    const view = await renderEditor(keyRecord, twoRows);
    const toggle = button(view.container, 'Copy published development value to\u2026');
    expect(view.container.querySelector('.dialog__actions')?.contains(toggle)).toBe(false);
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    // Nothing to point at while it is closed: a dangling reference is worse
    // than no attribute.
    expect(toggle.getAttribute('aria-controls')).toBeNull();

    await act(async () => toggle.click());
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    const panelId = toggle.getAttribute('aria-controls') ?? '';
    const panel = view.container.querySelector(`#${panelId}`);
    expect(panel?.querySelector('input[type="checkbox"]')).not.toBeNull();
    expect(panel === null ? 0 : toggle.compareDocumentPosition(panel)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
    await view.unmount();
  });

  it('fails closed on reveal and copy for a secret until the guard grants it', async () => {
    const view = await renderEditor({ ...keyRecord, classification: 'secret' }, rows);
    const labels = [...view.container.querySelectorAll('button')].map((node) => node.textContent);
    expect(labels).not.toContain('Reveal LOG_LEVEL');
    expect(labels.some((label) => label?.startsWith('Copy LOG_LEVEL'))).toBe(false);
    // No guard answer yet, so no "no reveal for your role" claim either.
    expect(view.container.textContent).not.toContain('No reveal for your role here');
    await view.unmount();
  });
});
