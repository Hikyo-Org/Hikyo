import type { ValueOccurrence } from '@hikyo/client';

/**
 * Pure, React-free logic for the browser dotenv import wizard (#495).
 *
 * The file is parsed in the browser and never leaves it until the reviewed
 * phase-2 write. Everything here is deterministic and unit-tested so the risky
 * parts, the dotenv grammar, the type suggestion, the collision/trim buckets, 
 * match the Go importer the CLI drives (`internal/dotenv`, `internal/importer`).
 * The server re-validates every one of these; the browser mirror exists so the
 * operator reviews an accurate preview, never so a mismatch can slip a write.
 */

/** A single KEY=value assignment, with its 1-based source line for the preview. */
type ParsedEntry = {
  readonly key: string;
  readonly value: string;
  readonly line: number;
  /** An unquoted value that keeps a ` #`: perhaps a comment the writer meant. */
  readonly inlineHash?: true;
};

/** A line the strict grammar refused, named for the preview, never its value. */
type ParseError = { readonly line: number; readonly reason: string };

export type ParseResult = {
  readonly entries: readonly ParsedEntry[];
  readonly errors: readonly ParseError[];
};

/** The primitive types the wizard can declare a new key as. `enum` is excluded:
 * it needs member authoring the wizard does not gather and the suggester never
 * proposes it, declare enum keys through the matrix `+ New key` form. */
export type PrimitiveType = 'string' | 'integer' | 'boolean' | 'url' | 'json';

/** KeyName contract (openapi `KeyName`): ASCII upper-snake, ≤128 code points. */
const KEY_NAME = /^[A-Z_][A-Z0-9_]*$/;
const MAX_KEY_NAME = 128;

/** schema.Normalize is `strings.TrimSpace`; a value that changes under it is the
 * importer's trim offender and must be acknowledged before it is written. */
export function normalizeValue(value: string): string {
  let start = 0;
  let end = value.length;
  while (start < end && GO_SPACE.test(value[start] ?? '')) start += 1;
  while (end > start && GO_SPACE.test(value[end - 1] ?? '')) end -= 1;
  return value.slice(start, end);
}

// Go's unicode.IsSpace: unlike String.trim it has U+0085 and not U+FEFF.
const GO_SPACE = /[\t\n\v\f\r \u0085\u2028\u2029\p{Zs}]/u;

export function needsTrim(value: string): boolean {
  return value !== normalizeValue(value);
}

/**
 * parseDotenv mirrors `internal/dotenv.Parse`'s grammar exactly, with one
 * deliberate difference: Parse fails loud on the first bad line, but a review
 * wizard collects EVERY invalid entry so the operator sees them all at once.
 * A quoted value may span lines. One that never closes ends the parse, so no
 * line inside it is read as a key. Valid entries are still returned; the strict
 * server parse remains the gate.
 */
export function parseDotenv(text: string): ParseResult {
  const entries: ParsedEntry[] = [];
  const errors: ParseError[] = [];
  const firstSeen = new Map<string, number>();

  // CRLF tolerance: trailing \r is stripped like the Go reader does.
  const lines = text.replace(/^\uFEFF/, '').split('\n').map((line) => stripTrailing(line, '\r'));
  for (let index = 0; index < lines.length; index += 1) {
    const lineNumber = index + 1;
    const raw = lines[index] ?? '';
    const trimmedLeft = raw.replace(/^[ \t]+/, '');
    // A blank line, or a comment (only when `#` is the first non-space char).
    if (trimmedLeft === '' || trimmedLeft.startsWith('#')) {
      continue;
    }
    const assignment = cutExportPrefix(trimmedLeft);
    const equals = assignment.indexOf('=');
    if (equals === -1) {
      errors.push({ line: lineNumber, reason: 'not a KEY=value assignment' });
      continue;
    }
    const afterEquals = assignment.slice(equals + 1);
    let rest = afterEquals.replace(/^[ \t]+/, '');
    // Read the whole quoted value first, so a refusal below never leaves its
    // continuation lines to be parsed as keys.
    const quote = rest[0] === '"' || rest[0] === "'" ? rest[0] : null;
    if (quote !== null && !closesQuote(rest.slice(1), quote)) {
      const parts = [rest];
      while (index + 1 < lines.length) {
        index += 1;
        const next = lines[index] ?? '';
        parts.push(next);
        if (closesQuote(next, quote)) {
          break;
        }
      }
      rest = parts.join('\n');
    }
    const key = stripTrailing(assignment.slice(0, equals), ' \t');
    if (key.length > MAX_KEY_NAME) {
      errors.push({ line: lineNumber, reason: 'key name is longer than 128 characters' });
      continue;
    }
    if (!KEY_NAME.test(key)) {
      errors.push({
        line: lineNumber,
        reason: 'key name is not upper-snake (`[A-Z_][A-Z0-9_]*`)',
      });
      continue;
    }
    const firstLine = firstSeen.get(key);
    if (firstLine !== undefined) {
      errors.push({
        line: lineNumber,
        reason: `key ${key} is already assigned on line ${String(firstLine)}`,
      });
      continue;
    }
    const parsedValue = parseValue(rest);
    if ('error' in parsedValue) {
      errors.push({ line: lineNumber, reason: parsedValue.error });
      continue;
    }
    firstSeen.set(key, lineNumber);
    const inline = quote === null && /[ \t]#/.test(afterEquals);
    entries.push({
      key,
      value: parsedValue.value,
      line: lineNumber,
      ...(inline ? { inlineHash: true as const } : {}),
    });
  }
  return { entries, errors };
}

/** A scan, not a `+$` regex, which is quadratic on a long run of the trimmed character. */
function stripTrailing(text: string, characters: string): string {
  let end = text.length;
  while (end > 0 && characters.includes(text.charAt(end - 1))) end -= 1;
  return text.slice(0, end);
}

/** `export ` / `export\t` prefix is stripped; `exportKEY=` (no space) is not the
 * keyword and passes through untouched. */
function cutExportPrefix(line: string): string {
  if (line.startsWith('export ') || line.startsWith('export\t')) {
    return line.slice('export'.length).replace(/^[ \t]+/, '');
  }
  return line;
}

type ValueResult = { readonly value: string } | { readonly error: string };

function parseValue(rest: string): ValueResult {
  if (rest === '') {
    return { value: '' };
  }
  if (rest.startsWith('"')) {
    return parseDoubleQuoted(rest);
  }
  if (rest.startsWith("'")) {
    return parseSingleQuoted(rest);
  }
  // Unquoted: the rest of the line with trailing blanks trimmed. A `#` here is
  // part of the value, not an inline comment.
  return { value: stripTrailing(rest, ' \t') };
}

/** Only double quotes know backslash escapes. */
function closesQuote(text: string, quote: string): boolean {
  for (let index = 0; index < text.length; index += 1) {
    if (quote === '"' && text[index] === '\\') {
      index += 1;
      continue;
    }
    if (text[index] === quote) {
      return true;
    }
  }
  return false;
}

function parseDoubleQuoted(rest: string): ValueResult {
  let out = '';
  let index = 1;
  while (index < rest.length) {
    const char = rest[index];
    if (char === '\\') {
      const next = rest[index + 1];
      if (next === undefined) {
        return { error: 'dangling backslash in a double-quoted value' };
      }
      const decoded = DOUBLE_ESCAPES[next];
      if (decoded === undefined) {
        // The offending character comes from the value, so it is never echoed
        // into a diagnostic the preview renders, only the class of error is.
        return { error: 'unknown escape in a double-quoted value' };
      }
      out += decoded;
      index += 2;
      continue;
    }
    if (char === '"') {
      return onlyTrailingBlank(rest.slice(index + 1))
        ? { value: out }
        : { error: 'unexpected content after the closing quote' };
    }
    out += char;
    index += 1;
  }
  return { error: 'unterminated double-quoted value' };
}

const DOUBLE_ESCAPES: Record<string, string> = {
  n: '\n',
  r: '\r',
  t: '\t',
  '\\': '\\',
  '"': '"',
  "'": "'",
};

function parseSingleQuoted(rest: string): ValueResult {
  const close = rest.indexOf("'", 1);
  if (close === -1) {
    return { error: 'unterminated single-quoted value' };
  }
  return onlyTrailingBlank(rest.slice(close + 1))
    ? { value: rest.slice(1, close) }
    : { error: 'unexpected content after the closing quote' };
}

function onlyTrailingBlank(tail: string): boolean {
  return /^[ \t]*$/.test(tail);
}

const INT64_MIN = -9223372036854775808n;
const INT64_MAX = 9223372036854775807n;
const INTEGER = /^-?[0-9]+$/;

/**
 * suggestType mirrors `importer.SuggestType`: a type is suggested only when
 * EVERY value satisfies it, checked in the fixed order boolean → integer → json,
 * falling back to string (also the floor for an empty set). The suggestion is
 * advisory: the import wizard applies it on an explicit accept, and the New
 * key form preselects it until the operator picks a type.
 */
export function suggestType(values: readonly string[]): PrimitiveType {
  if (values.length === 0) {
    return 'string';
  }
  if (values.every(isBoolean)) {
    return 'boolean';
  }
  if (values.every(isInteger)) {
    return 'integer';
  }
  if (values.every(isJSONObjectOrArray)) {
    return 'json';
  }
  return 'string';
}

/** Boolean is the canonical `true`/`false` only, `1`, `yes`, `TRUE` are not
 * coerced (schema TypeBoolean). */
function isBoolean(value: string): boolean {
  return value === 'true' || value === 'false';
}

/** Integer is `-?[0-9]+` within signed 64-bit (schema TypeInteger). */
function isInteger(value: string): boolean {
  if (!INTEGER.test(value)) {
    return false;
  }
  const magnitude = BigInt(value);
  return magnitude >= INT64_MIN && magnitude <= INT64_MAX;
}

/** JSON suggestion fires only for a single well-formed object or array; scalar
 * JSON (`4`, `true`, `"x"`) belongs to integer/boolean/string. */
function isJSONObjectOrArray(value: string): boolean {
  const trimmed = normalizeValue(value);
  if (trimmed === '' || (trimmed[0] !== '{' && trimmed[0] !== '[')) {
    return false;
  }
  let doc: unknown;
  try {
    doc = JSON.parse(value);
  } catch {
    return false;
  }
  return typeof doc === 'object' && doc !== null;
}

/** A key's state for one environment, as phase 1 (`listValueOccurrences`)
 * observed it, keyed by name for the wizard's lookups. */
export type OccurrenceIndex = ReadonlyMap<string, ValueOccurrence>;

export function indexOccurrences(items: readonly ValueOccurrence[]): OccurrenceIndex {
  return new Map(items.map((item) => [item.name, item]));
}

/** The buckets one environment's import falls into, for the review preview and
 * for building the phase-2 request. Mirrors `importer.planEnvironment`. */
export type EnvironmentPlan = {
  /** Undeclared keys, a declaration must land before phase 2 accepts them. */
  readonly newKeys: readonly string[];
  /** Keys phase 2 will write: declared and either absent or an accepted overwrite. */
  readonly imported: readonly string[];
  /** Keys already `set` that no overwrite named, phase 2 skips them by name. */
  readonly skipped: readonly string[];
  /** Set config keys whose current value differs from the file's. */
  readonly conflicts: readonly string[];
  /** Set keys this review does not compare: secrets, never. */
  readonly uncompared: readonly string[];
  /** Set config keys that already hold the file's value. */
  readonly unchanged: readonly string[];
};

export function planEnvironment(
  // `.env` passes `ParsedEntry`, the connectors pass their own richer entry.
  entries: readonly { readonly key: string; readonly value: string }[],
  occurrences: OccurrenceIndex,
  overwrite: ReadonlySet<string>,
  /** Current CONFIG values only. A secret must never be in here: comparing one
   * would tell a caller without reveal whether a guess is right. */
  current: ReadonlyMap<string, string> = new Map(),
): EnvironmentPlan {
  const newKeys: string[] = [];
  const imported: string[] = [];
  const skipped: string[] = [];
  const conflicts: string[] = [];
  const uncompared: string[] = [];
  const unchanged: string[] = [];
  for (const entry of entries) {
    const occurrence = occurrences.get(entry.key);
    if (occurrence === undefined || !occurrence.declared) {
      newKeys.push(entry.key);
      imported.push(entry.key);
      continue;
    }
    if (occurrence.set) {
      const value = current.get(entry.key);
      if (value === normalizeValue(entry.value)) {
        unchanged.push(entry.key);
        skipped.push(entry.key);
        continue;
      }
      (value === undefined ? uncompared : conflicts).push(entry.key);
      if (overwrite.has(entry.key)) {
        imported.push(entry.key);
      } else {
        skipped.push(entry.key);
      }
      continue;
    }
    imported.push(entry.key);
  }
  return { newKeys, imported, skipped, conflicts, uncompared, unchanged };
}
