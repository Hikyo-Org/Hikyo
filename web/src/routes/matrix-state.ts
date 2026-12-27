import { zJSONText } from '../lib/jsonText.ts';

/**
 * Pure state for the environment matrix.
 *
 * Kept free of React and API clients because these decisions are the matrix's
 * domain seam: presence is exactly set/absent, requiredness is evaluated per
 * environment, and the problems view is a projection over those facts. A UI
 * test that clicked enough cells to infer this would be slower and less exact.
 */

export type MatrixClassification = 'secret' | 'config';

export type MatrixPresence =
  | { readonly mode: 'all' }
  | { readonly mode: 'none' }
  | { readonly mode: 'explicit'; readonly environmentIds: readonly string[] };

export type MatrixStateKey = {
  readonly id: string;
  readonly name: string;
  readonly groupId: string;
  readonly requiredIn: MatrixPresence;
};

export type MatrixValidationError = {
  readonly keyId: string;
  readonly environmentId: string;
  readonly message: string;
};

export type MatrixProblem = {
  readonly keyId: string;
  readonly keyName: string;
  readonly groupId: string;
  readonly environmentId: string;
  readonly kind: 'required-absent' | 'validation';
  readonly message: string;
};

export type MatrixFilter = 'all' | 'problems';

export function requiredInEnvironment(rule: MatrixPresence, environmentId: string): boolean {
  if (rule.mode === 'all') {
    return true;
  }
  if (rule.mode === 'none') {
    return false;
  }
  return rule.environmentIds.includes(environmentId);
}

type MatrixProblemInput = {
  readonly keys: readonly MatrixStateKey[];
  /** Ids drive the cell lookup; names are what a problem message says. */
  readonly environments: readonly { readonly id: string; readonly name: string }[];
  readonly validationErrors: readonly MatrixValidationError[];
};

/** Consume the matrix's existing indexes without allocating every cell again. */
export function computeIndexedMatrixProblems(input: MatrixProblemInput & {
  readonly values: ReadonlyMap<string, { readonly set: boolean }>;
  readonly signals: ReadonlyMap<string, { readonly pending?: { readonly operation: 'set' | 'unset' } }>;
}): readonly MatrixProblem[] {
  return matrixProblemsFromPresence(input, (cellID) =>
    effectiveMatrixCellSet(input.values.get(cellID)?.set, input.signals.get(cellID)?.pending?.operation),
  );
}

function effectiveMatrixCellSet(set: boolean | undefined, pendingOperation: 'set' | 'unset' | undefined): boolean {
  return pendingOperation === 'set' || (pendingOperation !== 'unset' && set === true);
}

function matrixProblemsFromPresence(input: MatrixProblemInput, isSet: (cellID: string) => boolean): readonly MatrixProblem[] {
  const validationByCell = new Map<string, string>();
  for (const error of input.validationErrors) {
    validationByCell.set(`${error.keyId}/${error.environmentId}`, error.message);
  }
  const problems: MatrixProblem[] = [];

  for (const key of input.keys) {
    for (const { id: environmentId, name: environmentName } of input.environments) {
      const cellID = `${key.id}/${environmentId}`;
      if (requiredInEnvironment(key.requiredIn, environmentId) && !isSet(cellID)) {
        problems.push({
          keyId: key.id,
          keyName: key.name,
          groupId: key.groupId,
          environmentId,
          kind: 'required-absent',
          message: `${key.name} is required in ${environmentName} but is absent.`,
        });
      }
      const validation = validationByCell.get(cellID);
      if (validation !== undefined) {
        problems.push({
          keyId: key.id,
          keyName: key.name,
          groupId: key.groupId,
          environmentId,
          kind: 'validation',
          message: validation,
        });
      }
    }
  }
  return problems;
}

export function groupProblemCounts(
  problems: readonly MatrixProblem[],
): ReadonlyMap<string, number> {
  const counts = new Map<string, number>();
  for (const problem of problems) {
    counts.set(problem.groupId, (counts.get(problem.groupId) ?? 0) + 1);
  }
  return counts;
}

/** One lookup per rendered cell, independent of the project's total problem count. */
export function indexMatrixProblems(
  problems: readonly MatrixProblem[],
): ReadonlyMap<string, readonly MatrixProblem[]> {
  const byCell = new Map<string, MatrixProblem[]>();
  for (const problem of problems) {
    const id = `${problem.keyId}/${problem.environmentId}`;
    const cellProblems = byCell.get(id) ?? [];
    cellProblems.push(problem);
    byCell.set(id, cellProblems);
  }
  return byCell;
}

export function keysForMatrixFilter<T extends MatrixStateKey>(
  keys: readonly T[],
  problems: readonly MatrixProblem[],
  filter: MatrixFilter,
): readonly T[] {
  if (filter === 'all') {
    return keys;
  }
  const problemKeys = new Set(problems.map((problem) => problem.keyId));
  return keys.filter((key) => problemKeys.has(key.id));
}

/**
 * The server takes an environment an approval policy covers only on its own, so
 * the others publish first together and each covered one follows as its own.
 * A batch the client will refuse before sending goes alone, so nothing lands
 * ahead of its refusal.
 */
export function publishBatches(
  selected: readonly string[],
  covered: readonly string[],
  refusedLocally: (batch: readonly string[]) => boolean = () => false,
): readonly (readonly string[])[] {
  const batches = [
    selected.filter((id) => !covered.includes(id)),
    ...selected.filter((id) => covered.includes(id)).map((id) => [id]),
  ].filter((batch) => batch.length > 0);
  const refused = batches.find(refusedLocally);
  return refused === undefined ? batches : [refused];
}

/**
 * Environments whose every pending draft is already under review. A new or
 * replaced draft version releases the hold.
 */
export function underReview(
  pending: ReadonlyMap<string, readonly { readonly versionId: string }[]>,
  submittedVersionIds: readonly string[],
): readonly string[] {
  return [...pending].flatMap(([environmentId, entries]) =>
    entries.length > 0 && entries.every((entry) => submittedVersionIds.includes(entry.versionId))
      ? [environmentId]
      : [],
  );
}

/**
 * Sends the batches in order and stops at the first refusal, keeping what had
 * already landed so it is neither lost from the notice nor sent again. Nothing
 * more goes out once `abandoned`: the view that asked for it is gone.
 */
export async function sendPublishBatches<Result>(
  batches: readonly (readonly string[])[],
  send: (batch: readonly string[]) => Promise<Result>,
  abandoned: () => boolean = () => false,
): Promise<{
  readonly sent: readonly { readonly batch: readonly string[]; readonly result: Result }[];
  readonly failure: { readonly batch: readonly string[]; readonly error: unknown } | null;
}> {
  const sent: { batch: readonly string[]; result: Result }[] = [];
  for (const batch of batches) {
    if (abandoned()) break;
    try {
      sent.push({ batch, result: await send(batch) });
    } catch (error) {
      return { sent, failure: { batch, error } };
    }
  }
  return { sent, failure: null };
}

/** The first member of a linked group that someone else is editing: the group cannot publish. */
export function linkedKeyHeldByOthers<T extends { readonly key_id: string; readonly pending_by_others: boolean }>(
  cells: readonly T[],
  keys: readonly { readonly id: string; readonly group_id: string }[],
  groupId: string,
): T | undefined {
  return cells.find((cell) => cell.pending_by_others && keys.find((key) => key.id === cell.key_id)?.group_id === groupId);
}

/** Unsafe environments are excluded individually; clean selected environments remain publishable. */
export function blockedPublishEnvironmentIds(
  problems: readonly Pick<MatrixProblem, 'environmentId'>[],
  environmentIds: readonly string[],
): ReadonlySet<string> {
  const addressed = new Set(environmentIds);
  return new Set(
    problems.flatMap((problem) =>
      addressed.has(problem.environmentId) ? [problem.environmentId] : [],
    ),
  );
}

/** Protected copy is a human decision, never an API boolean the UI silently supplies. */
export function copyRequiresProtectedConfirmation(
  destinationIds: readonly string[],
  protectedEnvironmentIds: readonly string[],
): boolean {
  const protectedIds = new Set(protectedEnvironmentIds);
  return destinationIds.some((id) => protectedIds.has(id));
}

export function toggleVisibleEnvironment(
  visibleEnvironmentIds: readonly string[],
  environmentId: string,
  allEnvironmentIds: readonly string[],
): readonly string[] {
  const visible = new Set(visibleEnvironmentIds);
  if (visible.has(environmentId)) {
    if (visible.size === 1) {
      return visibleEnvironmentIds;
    }
    visible.delete(environmentId);
  } else {
    visible.add(environmentId);
  }
  return allEnvironmentIds.filter((id) => visible.has(id));
}

export function draftValueForMatrixCell(
  classification: MatrixClassification,
  publishedValue: string | undefined,
  pendingOperation: 'set' | 'unset' | undefined,
  pendingPreview: string | undefined,
): string {
  if (classification === 'secret') {
    return '';
  }
  if (pendingOperation === 'set' && pendingPreview !== undefined) {
    return pendingPreview;
  }
  return publishedValue ?? '';
}

/** Mirrors the service's Unicode-aware schema.Normalize before staging and previewing. */
export function normalizeMatrixDraftValue(value: string): string {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
}

export function canClearMatrixCell(
  publishedSet: boolean,
  pendingOperation: 'set' | 'unset' | undefined,
): boolean {
  return publishedSet || pendingOperation === 'set';
}

export type MatrixDraftChange =
  | { readonly environmentId: string; readonly operation: 'set'; readonly value: string }
  | { readonly environmentId: string; readonly operation: 'unset' };

export type MatrixDraftEdit =
  | { readonly op: 'set'; readonly value: string }
  | { readonly op: 'unset' };

/** Absence is untouched; the tagged edit keeps explicit empty distinct from unset. */
export function matrixDraftChanges(
  environmentIds: readonly string[],
  edits: ReadonlyMap<string, MatrixDraftEdit>,
): readonly MatrixDraftChange[] {
  return environmentIds.flatMap<MatrixDraftChange>((environmentId) => {
    const edit = edits.get(environmentId);
    if (edit?.op === 'unset') {
      return [{ environmentId, operation: 'unset' }];
    }
    if (edit?.op === 'set') {
      return [{ environmentId, operation: 'set', value: edit.value }];
    }
    return [];
  });
}

export type MatrixDraftRule = {
  readonly type: 'string' | 'integer' | 'boolean' | 'enum' | 'url' | 'json';
  readonly allow_empty?: boolean;
  readonly min_length?: number;
  readonly max_length?: number;
  readonly pattern?: string;
  readonly min?: bigint;
  readonly max?: bigint;
  readonly members?: readonly string[];
  readonly schemes?: readonly string[];
  readonly json_schema?: string;
};

export type MatrixDraftValidation = {
  readonly level: 'error' | 'notice';
  readonly message: string;
};

const validation = (
  level: MatrixDraftValidation['level'],
  message: string,
): MatrixDraftValidation => ({ level, message });

/** Advisory live validation; publish remains authoritative for every declaration. */
export function validateMatrixDraft(
  rule: MatrixDraftRule,
  rawValue: string,
): MatrixDraftValidation | null {
  const value = rawValue.trim();
  if (value === '') {
    return rule.type === 'string' && rule.allow_empty === true
      ? null
      : validation(
          'error',
          rule.type === 'string'
            ? 'Empty values require allow_empty in the declaration.'
            : 'Enter a value.',
        );
  }
  switch (rule.type) {
    case 'boolean':
      return value === 'true' || value === 'false'
        ? null
        : validation('error', 'Enter true or false.');
    case 'integer': {
      if (!/^-?[0-9]+$/.test(value)) {
        return validation('error', 'Enter a base-10 integer.');
      }
      const integer = BigInt(value);
      if (integer < -(2n ** 63n) || integer > 2n ** 63n - 1n) {
        return validation('error', 'Integer must fit in signed 64-bit range.');
      }
      if (rule.min !== undefined && integer < rule.min) {
        return validation('error', `Enter an integer at least ${String(rule.min)}.`);
      }
      if (rule.max !== undefined && integer > rule.max) {
        return validation('error', `Enter an integer at most ${String(rule.max)}.`);
      }
      return null;
    }
    case 'enum':
      return rule.members?.includes(value) === true
        ? null
        : validation('error', `Choose one of: ${(rule.members ?? []).join(', ')}.`);
    case 'url': {
      try {
        const url = new URL(value);
        const scheme = url.protocol.replace(/:$/, '').toLowerCase();
        return rule.schemes?.includes(scheme) === true
          ? null
          : validation(
              'error',
              `Use an allowed URL scheme: ${(rule.schemes ?? []).join(', ')}.`,
            );
      } catch {
        return validation('error', 'Enter a valid URL.');
      }
    }
    case 'json': {
      const parsed = zJSONText.safeParse(value);
      if (!parsed.success) {
        return validation('error', parsed.error.issues[0]?.message ?? 'Enter valid JSON.');
      }
      return validation(
        'notice',
        rule.json_schema === undefined
          ? 'JSON syntax looks valid. Strict duplicate-key validation runs when publishing.'
          : 'JSON syntax looks valid. Full JSON Schema and duplicate-key validation run when publishing.',
      );
    }
    case 'string': {
      const length = [...value].length;
      if (rule.min_length !== undefined && length < rule.min_length) {
        return validation('error', `Enter at least ${String(rule.min_length)} characters.`);
      }
      if (rule.max_length !== undefined && length > rule.max_length) {
        return validation('error', `Enter at most ${String(rule.max_length)} characters.`);
      }
      if (rule.pattern !== undefined) {
        return validation(
          'notice',
          'Pattern uses server-side RE2 syntax and is checked when publishing.',
        );
      }
      return null;
    }
  }
}

/** What a rule accepts, as a noun phrase for a "one of these" message. */
export function describeMatrixRule(rule: MatrixDraftRule): string {
  switch (rule.type) {
    case 'boolean':
      return 'a boolean (true or false)';
    case 'integer': {
      const bounds = [
        rule.min === undefined ? null : `at least ${String(rule.min)}`,
        rule.max === undefined ? null : `at most ${String(rule.max)}`,
      ].filter((bound) => bound !== null);
      return bounds.length === 0 ? 'an integer' : `an integer ${bounds.join(' and ')}`;
    }
    case 'enum':
      return `one of ${(rule.members ?? []).join(', ')}`;
    case 'url':
      return rule.schemes === undefined || rule.schemes.length === 0
        ? 'a URL'
        : `a ${rule.schemes.join(' or ')} URL`;
    case 'json':
      return 'JSON';
    case 'string':
      return rule.pattern === undefined ? 'text' : `text matching ${rule.pattern}`;
  }
}

/**
 * Advisory validation over a whole declaration: one rule, or an `any_of` union
 * where the value passes if ANY alternative accepts it. A notice from one
 * alternative is a pass with a caveat. When every alternative refuses, the one
 * message says what each would have accepted instead of echoing the first.
 */
export function validateMatrixDeclaration(
  rules: readonly MatrixDraftRule[],
  value: string,
): MatrixDraftValidation | null {
  const results = rules.map((rule) => validateMatrixDraft(rule, value));
  if (results.some((result) => result === null)) return null;
  const notice = results.find((result) => result?.level === 'notice');
  if (notice !== undefined) return notice;
  if (rules.length > 1) {
    return validation('error', `Enter ${rules.map(describeMatrixRule).join(', or ')}.`);
  }
  return results[0] ?? validation('notice', 'Full declaration validation runs when publishing.');
}

/**
 * Whether a value must be treated as a secret: its key is classified secret, or
 * the cell itself is. Either one wins, so a secret cell under a config key never
 * shows its text. The matrix and the row editor both decide with this.
 */
export function isSecret(
  cell: { readonly classification: MatrixClassification } | undefined,
  key: { readonly classification: MatrixClassification },
): boolean {
  return key.classification === 'secret' || cell?.classification === 'secret';
}

/**
 * What becomes of a `${…}` written into a value. A secret key gets the same
 * line whatever is typed, and a masked value is never inspected.
 */
export function templateReferenceHint(
  classification: 'config' | 'secret',
  masked: boolean,
  values: readonly string[],
): string | null {
  if (classification === 'secret') return 'Secret values are never interpolated: ${…} is delivered literally.';
  if (!masked && !values.some((value) => value.includes('${'))) return null;
  return 'Hikyo delivers ${…} literally, except where an environment with parameters substitutes its declared ${NAME} references.';
}

/**
 * Draft versions filed for approval while this page has been open, kept across
 * remounts (a visit to Change approvals and back). Ids only. Subscribed, so a
 * request acknowledged after a remount still reaches the new matrix.
 */
let filedVersionIds: readonly string[] = [];
const filedListeners = new Set<() => void>();
export const filedDrafts = {
  subscribe(listener: () => void) {
    filedListeners.add(listener);
    return () => filedListeners.delete(listener);
  },
  versionIds: () => filedVersionIds,
  add(ids: readonly string[]) {
    filedVersionIds = [...new Set([...filedVersionIds, ...ids])];
    for (const listener of filedListeners) listener();
  },
};
