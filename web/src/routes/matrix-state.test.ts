import { describe, expect, it } from 'vitest';

import {
  linkedKeyHeldByOthers,
  copyRequiresProtectedConfirmation,
  computeIndexedMatrixProblems,
  groupProblemCounts,
  indexMatrixProblems,
  keysForMatrixFilter,
  blockedPublishEnvironmentIds,
  canClearMatrixCell,
  draftValueForMatrixCell,
  isSecret,
  normalizeMatrixDraftValue,
  filedDrafts,
  publishBatches,
  sendPublishBatches,
  underReview,
  matrixDraftChanges,
  requiredInEnvironment,
  templateReferenceHint,
  toggleVisibleEnvironment,
  validateMatrixDraft,
  validateMatrixDeclaration,
  describeMatrixRule,
  type MatrixDraftRule,
  type MatrixStateKey,
} from './matrix-state.ts';

const environments: readonly { readonly id: string; readonly name: string }[] = [
  { id: 'env_dev', name: 'development' },
  { id: 'env_prod', name: 'production' },
];
const environmentIds = environments.map((environment) => environment.id);

const keys: readonly MatrixStateKey[] = [
  {
    id: 'key_required',
    name: 'REQUIRED_KEY',
    groupId: 'group_app',
    requiredIn: { mode: 'all' },
  },
  {
    id: 'key_optional',
    name: 'OPTIONAL_KEY',
    groupId: 'group_ops',
    requiredIn: { mode: 'none' },
  },
];

const cells = {
  values: new Map([
    ['key_required/env_dev', { set: true }],
    ['key_required/env_prod', { set: true }],
    ['key_optional/env_dev', { set: true }],
    ['key_optional/env_prod', { set: true }],
  ]),
  signals: new Map<string, { readonly pending: { readonly operation: 'set' | 'unset' } }>([
    ['key_required/env_prod', { pending: { operation: 'unset' } }],
  ]),
};

describe('requiredInEnvironment', () => {
  it('keeps symbolic all and explicit environment membership distinct', () => {
    expect(requiredInEnvironment({ mode: 'all' }, 'future_env')).toBe(true);
    expect(
      requiredInEnvironment(
        { mode: 'explicit', environmentIds: ['env_prod'] },
        'env_prod',
      ),
    ).toBe(true);
    expect(
      requiredInEnvironment(
        { mode: 'explicit', environmentIds: ['env_prod'] },
        'env_dev',
      ),
    ).toBe(false);
    expect(requiredInEnvironment({ mode: 'none' }, 'env_prod')).toBe(false);
  });
});

describe('computeIndexedMatrixProblems', () => {
  it('reports required absent cells and server validation errors without inventing drift', () => {
    const problems = computeIndexedMatrixProblems({
      keys,
      environments,
      ...cells,
      validationErrors: [
        {
          keyId: 'key_optional',
          environmentId: 'env_dev',
          message: 'Server refused the staged value.',
        },
      ],
    });

    expect(problems).toEqual([
      {
        keyId: 'key_required',
        keyName: 'REQUIRED_KEY',
        groupId: 'group_app',
        environmentId: 'env_prod',
        kind: 'required-absent',
        message: 'REQUIRED_KEY is required in production but is absent.',
      },
      {
        keyId: 'key_optional',
        keyName: 'OPTIONAL_KEY',
        groupId: 'group_ops',
        environmentId: 'env_dev',
        kind: 'validation',
        message: 'Server refused the staged value.',
      },
    ]);
  });

  it('counts problem cells per group and filters keys while retaining declaration order', () => {
    const problems = computeIndexedMatrixProblems({
      keys,
      environments,
      ...cells,
      validationErrors: [],
    });

    expect(groupProblemCounts(problems)).toEqual(new Map([['group_app', 1]]));
    expect(keysForMatrixFilter(keys, problems, 'problems').map((key) => key.name)).toEqual([
      'REQUIRED_KEY',
    ]);
    expect(keysForMatrixFilter(keys, problems, 'all')).toEqual(keys);
    expect(indexMatrixProblems(problems).get('key_required/env_prod')).toEqual(problems);
  });
});

describe('toggleVisibleEnvironment', () => {
  it('never hides the final visible environment', () => {
    expect(toggleVisibleEnvironment(['env_dev'], 'env_dev', environmentIds)).toEqual(['env_dev']);
  });

  it('can hide and restore an environment in project order', () => {
    expect(toggleVisibleEnvironment(environmentIds, 'env_prod', environmentIds)).toEqual([
      'env_dev',
    ]);
    expect(toggleVisibleEnvironment(['env_dev'], 'env_prod', environmentIds)).toEqual([
      'env_dev',
      'env_prod',
    ]);
  });
});

describe('publish and copy guards', () => {
  it('blocks only unsafe environments while clean environments remain selectable', () => {
    const problems = computeIndexedMatrixProblems({
      keys,
      environments,
      ...cells,
      validationErrors: [],
    });

    expect(blockedPublishEnvironmentIds(problems, ['env_dev'])).toEqual(new Set());
    expect(blockedPublishEnvironmentIds(problems, ['env_dev', 'env_prod'])).toEqual(
      new Set(['env_prod']),
    );
  });

  it('requires an explicit confirmation only when a protected destination is selected', () => {
    expect(copyRequiresProtectedConfirmation(['env_dev'], ['env_prod'])).toBe(false);
    expect(copyRequiresProtectedConfirmation(['env_dev', 'env_prod'], ['env_prod'])).toBe(true);
  });
});

describe('row editor state', () => {
  it('reopens config from its exact staged preview and keeps secrets write-only', () => {
    expect(draftValueForMatrixCell('config', 'published', 'set', 'staged')).toBe('staged');
    expect(draftValueForMatrixCell('config', 'published', undefined, undefined)).toBe('published');
    expect(draftValueForMatrixCell('secret', 'never expose', 'set', 'also hidden')).toBe('');
  });

  it('allows a pending set over an absent cell to return to absent', () => {
    expect(canClearMatrixCell(false, 'set')).toBe(true);
    expect(canClearMatrixCell(false, undefined)).toBe(false);
    expect(canClearMatrixCell(true, undefined)).toBe(true);
  });

  it('normalizes Unicode edge whitespace before staging and previewing', () => {
    expect(normalizeMatrixDraftValue('\u0085  value\n')).toBe('value');
    expect(normalizeMatrixDraftValue('inside value')).toBe('inside value');
    expect(normalizeMatrixDraftValue('   ')).toBe('');
  });

  it('keeps untouched, explicit empty, and unset editor states distinct', () => {
    expect(
      matrixDraftChanges(
        ['untouched', 'empty', 'cleared'],
        new Map([
          ['empty', { op: 'set', value: '' }],
          ['cleared', { op: 'unset' }],
        ]),
      ),
    ).toEqual([
      { environmentId: 'empty', operation: 'set', value: '' },
      { environmentId: 'cleared', operation: 'unset' },
    ]);
  });

  it('validates common declared types while typing', () => {
    expect(validateMatrixDraft({ type: 'string' }, '')?.message).toMatch(/allow_empty/);
    expect(validateMatrixDraft({ type: 'string', allow_empty: true }, '   ')).toBeNull();
    expect(validateMatrixDraft({ type: 'boolean' }, 'truthy')?.message).toMatch(/true or false/);
    expect(validateMatrixDraft({ type: 'integer', min: 2n }, '1')?.message).toMatch(/at least 2/);
    expect(validateMatrixDraft({ type: 'integer' }, '01')).toBeNull();
    expect(validateMatrixDraft({ type: 'enum', members: ['debug', 'info'] }, 'warn')?.message).toMatch(/debug, info/);
    expect(validateMatrixDraft({ type: 'json' }, '{')?.message).toMatch(/valid JSON/);
    expect(validateMatrixDraft({ type: 'json', json_schema: '{}' }, '{}')).toEqual({
      level: 'notice',
      message: 'JSON syntax looks valid. Full JSON Schema and duplicate-key validation run when publishing.',
    });
    expect(validateMatrixDraft({ type: 'url', schemes: ['https'] }, 'http://example.test')?.message).toMatch(/https/);
    expect(validateMatrixDraft({ type: 'string', pattern: '(?i)ok' }, 'ok')).toEqual({
      level: 'notice',
      message: 'Pattern uses server-side RE2 syntax and is checked when publishing.',
    });
    expect(validateMatrixDraft({ type: 'string', min_length: 2 }, 'ok')).toBeNull();
  });
});

describe('validateMatrixDeclaration', () => {
  it('passes when any alternative accepts and lists every alternative when none does', () => {
    const rules: readonly MatrixDraftRule[] = [{ type: 'boolean' }, { type: 'string', pattern: '^[a-z]+$' }];
    expect(validateMatrixDeclaration(rules, 'true')).toBeNull();
    expect(validateMatrixDeclaration(rules, '')).toEqual({
      level: 'error',
      message: 'Enter a boolean (true or false), or text matching ^[a-z]+$.',
    });
    expect(validateMatrixDeclaration([{ type: 'boolean' }], 'nope')?.message).toBe('Enter true or false.');
    expect(validateMatrixDeclaration([], 'x')?.level).toBe('notice');
  });

  it('describes each rule type', () => {
    expect(describeMatrixRule({ type: 'integer', min: 1n, max: 9n })).toBe('an integer at least 1 and at most 9');
    expect(describeMatrixRule({ type: 'enum', members: ['a', 'b'] })).toBe('one of a, b');
    expect(describeMatrixRule({ type: 'url', schemes: ['https'] })).toBe('a https URL');
    expect(describeMatrixRule({ type: 'json' })).toBe('JSON');
  });
});

it('reports the expected problems across published, pending, presence and validation states', () => {
  const keys: readonly MatrixStateKey[] = [
    { id: 'required', name: 'REQUIRED', groupId: 'group', requiredIn: { mode: 'all' } },
    { id: 'optional', name: 'OPTIONAL', groupId: 'group', requiredIn: { mode: 'none' } },
    { id: 'explicit', name: 'EXPLICIT', groupId: 'group', requiredIn: { mode: 'explicit', environmentIds: ['env_prod'] } },
  ];
  const validationErrors = [{ keyId: 'required', environmentId: 'env_prod', message: 'Invalid draft' }];
  const absent = (keyId: string, keyName: string, environmentId: string, environment: string) => ({
    keyId, keyName, groupId: 'group', environmentId, kind: 'required-absent', message: `${keyName} is required in ${environment} but is absent.`,
  });
  const invalid = {
    keyId: 'required', keyName: 'REQUIRED', groupId: 'group', environmentId: 'env_prod', kind: 'validation', message: 'Invalid draft',
  };
  const states: readonly (boolean | undefined)[] = [undefined, false, true];
  const operations: readonly ('set' | 'unset' | undefined)[] = [undefined, 'set', 'unset'];
  for (const set of states) {
    for (const pendingOperation of operations) {
      const values = new Map<string, { readonly set: boolean }>();
      const signals = new Map<string, { readonly pending: { readonly operation: 'set' | 'unset' } }>();
      for (const key of keys) {
        for (const environment of environments) {
          const id = `${key.id}/${environment.id}`;
          if (set !== undefined) values.set(id, { set });
          if (pendingOperation !== undefined) signals.set(id, { pending: { operation: pendingOperation } });
        }
      }
      const actual = computeIndexedMatrixProblems({ keys, environments, values, signals, validationErrors });
      const effectivelySet = pendingOperation === 'set' || (pendingOperation === undefined && set === true);
      expect(actual).toEqual(effectivelySet ? [invalid] : [
        absent('required', 'REQUIRED', 'env_dev', 'development'),
        absent('required', 'REQUIRED', 'env_prod', 'production'),
        invalid,
        absent('explicit', 'EXPLICIT', 'env_prod', 'production'),
      ]);
    }
  }
});

describe('isSecret', () => {
  it('treats a secret cell under a config key as secret, and either side alone is enough', () => {
    expect(isSecret({ classification: 'secret' }, { classification: 'config' })).toBe(true);
    expect(isSecret({ classification: 'config' }, { classification: 'secret' })).toBe(true);
    expect(isSecret(undefined, { classification: 'secret' })).toBe(true);
    expect(isSecret({ classification: 'config' }, { classification: 'config' })).toBe(false);
    expect(isSecret(undefined, { classification: 'config' })).toBe(false);
  });
});

describe('publishBatches', () => {
  it('sends each covered environment on its own, after the others together', () => {
    expect(publishBatches(['prod', 'dev', 'staging'], ['prod'])).toEqual([['dev', 'staging'], ['prod']]);
    expect(publishBatches(['prod', 'staging'], ['prod', 'staging'])).toEqual([['prod'], ['staging']]);
    expect(publishBatches(['dev', 'staging'], [])).toEqual([['dev', 'staging']]);
    expect(publishBatches(['dev', 'prod'], ['prod'], (batch) => batch[0] === 'prod')).toEqual([['prod']]);
  });
});

describe('sendPublishBatches', () => {
  it('stops at the first refusal and reports what had landed', async () => {
    const tried: string[] = [];
    const outcome = await sendPublishBatches([['dev'], ['prod'], ['qa']], async (batch) => {
      tried.push(batch.join());
      if (batch[0] === 'prod') throw new Error('refused');
      return 'ok';
    });
    expect(tried).toEqual(['dev', 'prod']);
    expect(outcome.sent.map((entry) => entry.batch)).toEqual([['dev']]);
    expect(outcome.failure?.batch).toEqual(['prod']);
  });
});

describe('underReview', () => {
  it('holds an environment only while all its draft versions are the submitted ones', () => {
    const pending = new Map([['prod', [{ versionId: 'v1' }]], ['dev', []]]);
    expect(underReview(pending, ['v1'])).toEqual(['prod']);
    expect(underReview(new Map([['prod', [{ versionId: 'v2' }]]]), ['v1'])).toEqual([]);
  });
});

describe('templateReferenceHint', () => {
  it('says the same for a secret key whatever is typed, and reads no masked value', () => {
    expect(templateReferenceHint('secret', true, ['${A}'])).toBe(templateReferenceHint('secret', true, ['plain']));
    expect(templateReferenceHint('config', true, [])).not.toBeNull();
    expect(templateReferenceHint('config', false, ['a$', '{b}'])).toBeNull();
    expect(templateReferenceHint('config', false, ['${A}'])).toContain('literally');
  });
});

it('names the linked key someone else is editing, and no key of another group', () => {
  const keys = [{ id: 'a', group_id: 'g' }, { id: 'b', group_id: 'g' }, { id: 'c', group_id: '' }];
  const cell = (key_id: string, pending_by_others: boolean) => ({ key_id, pending_by_others });
  expect(linkedKeyHeldByOthers([cell('a', false), cell('c', true), cell('b', true)], keys, 'g')?.key_id).toBe('b');
  expect(linkedKeyHeldByOthers([cell('a', false), cell('c', true)], keys, 'g')).toBeUndefined();
});

it('tells a later subscriber about a filed draft, once per id', () => {
  let calls = 0;
  const stop = filedDrafts.subscribe(() => calls++);
  const before = filedDrafts.versionIds();
  filedDrafts.add(['pcv_late', 'pcv_late']);
  expect(filedDrafts.versionIds()).toEqual([...before, 'pcv_late']);
  expect(filedDrafts.versionIds()).toBe(filedDrafts.versionIds());
  expect(calls).toBe(1);
  stop();
});

it('sends no further batch once the asking view is gone', async () => {
  let gone = false;
  const seen: string[] = [];
  const { sent, failure } = await sendPublishBatches(
    [['env_a'], ['env_b']],
    async (batch) => {
      seen.push(...batch);
      gone = true;
    },
    () => gone,
  );
  expect(seen).toEqual(['env_a']);
  expect(sent).toHaveLength(1);
  expect(failure).toBeNull();
});
