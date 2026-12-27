import { useMemo, useRef, useState } from 'react';

import { zJSONText } from '../lib/jsonText.ts';
import { fieldNames, inferSchema, MAX_SCHEMA_LENGTH, mentionsFieldName, serializeBuilderSchema } from '../lib/jsonSchemaBuilder.ts';
import { GIT_DEFINITIONS_NOTICE } from '../api/definitions.ts';
import type { CreateKeyPresence, CreateKeyRule, CreateKeyType } from '../api/matrix.ts';
import type { EnvironmentList } from '../api/values.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { Combobox } from '../ui/Combobox.tsx';
import { Dialog } from '../ui/Dialog.tsx';
import { Field } from '../ui/Field.tsx';
import { Input } from '../ui/Input.tsx';
import { Radio } from '../ui/Radio.tsx';
import { Select } from '../ui/Select.tsx';
import { Textarea } from '../ui/Textarea.tsx';
import { monoCommands } from '../app/monoCommands.tsx';
import { JsonSchemaBuilder } from './JsonSchemaBuilder.tsx';
import { suggestType } from './import-state.ts';
import { normalizeMatrixDraftValue, templateReferenceHint } from './matrix-state.ts';
import { selectOption } from './selectOption.ts';

type Environment = EnvironmentList['items'][number];
type PresenceMode = CreateKeyPresence['mode'];

/** The first value a declared key opens with, staged after the key exists. */
type MatrixKeyCreateFirstValue = {
  readonly value: string;
  readonly environmentIds: readonly string[];
};

export type MatrixKeyCreatePayload = {
  readonly name: string;
  readonly classification: 'config' | 'secret';
  readonly rule: CreateKeyRule;
  readonly folderPath: string;
  readonly description: string;
  readonly required: CreateKeyPresence;
  readonly forbidden: CreateKeyPresence;
  readonly firstValue: MatrixKeyCreateFirstValue | null;
};

// The type picker keeps the prototype's short labels; the API type is the value.
const TYPE_OPTIONS: readonly { readonly type: CreateKeyType; readonly label: string }[] = [
  { type: 'string', label: 'string' },
  { type: 'integer', label: 'int' },
  { type: 'boolean', label: 'bool' },
  { type: 'enum', label: 'enum' },
  { type: 'url', label: 'url' },
  { type: 'json', label: 'json' },
];

// Contract caps (zKeyRule): reject anything the server would refuse up front so
// the operator fixes it in the form, not after a round-trip.
const MAX_ENUM_MEMBERS = 64;
const MAX_MEMBER_LENGTH = 512;
const MAX_PATTERN_LENGTH = 512;
const MAX_SCHEMES = 32;
const INT64_MIN = -9223372036854775808n;
const INT64_MAX = 9223372036854775807n;
const SAFE_MIN = BigInt(Number.MIN_SAFE_INTEGER);
const SAFE_MAX = BigInt(Number.MAX_SAFE_INTEGER);

const normalizeName = (raw: string) => raw.trim().toUpperCase().replace(/[^A-Z0-9_]/g, '_');

/**
 * Damerau-Levenshtein (optimal string alignment) distance, for the near-miss
 * warning: DATABASE_URL against DATABSE_URL is one transposition, not two edits.
 */
export function editDistance(a: string, b: string): number {
  const rows = Array.from({ length: a.length + 1 }, (_, i) =>
    Array.from({ length: b.length + 1 }, (_, j) => (i === 0 ? j : j === 0 ? i : 0)),
  );
  for (let i = 1; i <= a.length; i += 1) {
    for (let j = 1; j <= b.length; j += 1) {
      const cost = a[i - 1] === b[j - 1] ? 0 : 1;
      let best = Math.min(rows[i - 1]![j]! + 1, rows[i]![j - 1]! + 1, rows[i - 1]![j - 1]! + cost);
      if (i > 1 && j > 1 && a[i - 1] === b[j - 2] && a[i - 2] === b[j - 1]) {
        best = Math.min(best, rows[i - 2]![j - 2]! + 1);
      }
      rows[i]![j] = best;
    }
  }
  return rows[a.length]![b.length]!;
}

// Trimming runs before validation (schema-model.md), so a whitespace-only value is empty, not skipped.
const WHITESPACE_ONLY_FIRST_VALUE =
  'This value is only whitespace, so trimming leaves it empty.';

/** An existing key one or two edits away from `name` (never an exact match), or null. */
export function nearMissKeyName(name: string, existing: readonly string[]): string | null {
  if (name === '') return null;
  let closest: { readonly name: string; readonly distance: number } | null = null;
  for (const candidate of existing) {
    if (candidate === name || Math.abs(candidate.length - name.length) > 2) continue;
    const distance = editDistance(name, candidate);
    if (distance <= 2 && (closest === null || distance < closest.distance)) {
      closest = { name: candidate, distance };
    }
  }
  return closest?.name ?? null;
}

/**
 * Declare-key modal (env-matrix 31 / #492). A group is a folder: a name that is
 * not yet a folder simply creates it, so there is no separate "create group"
 * step. The declaration carries one value rule with its type-specific
 * constraints and per-environment presence (required / forbidden, each
 * none / all / an explicit set). `all` is offered as an explicit choice, it is
 * SYMBOLIC and covers environments created later, so it is never inferred from
 * "these happen to be every environment today". Richer editing (any_of unions,
 * deprecation, key groups) lives in the key's own editor.
 */
export function MatrixKeyCreate({
  folders,
  environments,
  protectedEnvironmentIds,
  initialFolder,
  existingKeyNames,
  gitManaged = false,
  busy,
  mutationError,
  onClose,
  onCreate,
}: {
  folders: readonly string[];
  environments: readonly Environment[];
  protectedEnvironmentIds: readonly string[];
  initialFolder: string | null;
  existingKeyNames: readonly string[];
  /** Definitions live in Git: the form is read-only and says why. */
  gitManaged?: boolean;
  busy: boolean;
  mutationError: string | null;
  onClose: () => void;
  onCreate: (payload: MatrixKeyCreatePayload) => Promise<void>;
}) {
  const nameField = useRef<HTMLInputElement>(null);
  const [folder, setFolder] = useState(initialFolder ?? '');
  const [name, setName] = useState('');
  // Null until the operator picks one; the first value chooses it until then.
  const [pickedType, setType] = useState<CreateKeyType | null>(null);
  const [secret, setSecret] = useState(false);
  const [description, setDescription] = useState('');
  // Constraint fields, kept as raw strings so an in-progress edit never coerces
  // to NaN; parsed and range-checked only at submit.
  const [minLength, setMinLength] = useState('');
  const [maxLength, setMaxLength] = useState('');
  const [pattern, setPattern] = useState('');
  const [allowEmpty, setAllowEmpty] = useState(false);
  const [min, setMin] = useState('');
  const [max, setMax] = useState('');
  const [members, setMembers] = useState('');
  const [schemes, setSchemes] = useState('https');
  const [jsonSchema, setJsonSchema] = useState('');
  // A refusal the schema builder holds (a blank or duplicate field name).
  const [jsonSchemaError, setJsonSchemaError] = useState<string | null>(null);
  const [inferNote, setInferNote] = useState<string | null>(null);
  // Every name read from a first value so far; see the secret tick.
  const [sampledNames, setSampledNames] = useState<readonly string[]>([]);
  const [builderEpoch, setBuilderEpoch] = useState(0);
  const [value, setValue] = useState('');
  const [valueEnvironmentIds, setValueEnvironmentIds] = useState<readonly string[]>(() =>
    environments
      .filter((environment) => !protectedEnvironmentIds.includes(environment.id))
      .map((environment) => environment.id),
  );
  const [requiredMode, setRequiredMode] = useState<PresenceMode>('none');
  const [requiredEnvironmentIds, setRequiredEnvironmentIds] = useState<readonly string[]>([]);
  const [forbiddenMode, setForbiddenMode] = useState<PresenceMode>('none');
  const [forbiddenEnvironmentIds, setForbiddenEnvironmentIds] = useState<readonly string[]>([]);
  const [applying, setApplying] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showTyping, setShowTyping] = useState(false);

  const existing = useMemo(() => new Set(existingKeyNames), [existingKeyNames]);
  // The field keeps what was typed; the normalised form is previewed, not
  // forced in under the cursor.
  const normalizedName = normalizeName(name);
  // Folder paths accept printable UTF-8 and preserve case on the server.
  // Never silently turn a selected or newly typed path into a different folder.
  const normalizedFolder = folder.trim();
  const nearMiss = useMemo(
    () => nearMissKeyName(normalizedName, existingKeyNames),
    [existingKeyNames, normalizedName],
  );
  const normalizedValue = normalizeMatrixDraftValue(value);
  const whitespaceRemoved = normalizedValue !== value;
  const referenceHint = templateReferenceHint(secret ? 'secret' : 'config', false, [value]);
  const valueIsJson = useMemo(() => {
    const trimmed = normalizeMatrixDraftValue(value);
    return trimmed !== '' && zJSONText.safeParse(trimmed).success;
  }, [value]);

  // Preselected until a type is picked or a constraint is edited; a masked
  // secret value is never inspected.
  const suggestedType =
    pickedType === null && !secret && normalizedValue !== '' ? suggestType([normalizedValue]) : 'string';
  const type: CreateKeyType = pickedType ?? suggestedType;

  const inferFromValue = () => {
    if (secret) return;
    const sample = zJSONText.safeParse(normalizeMatrixDraftValue(value));
    if (!sample.success) return;
    const inferred = inferSchema(sample.data);
    if ('error' in inferred) {
      setInferNote(inferred.error);
      return;
    }
    setType('json');
    setJsonSchema(serializeBuilderSchema(inferred.root));
    setJsonSchemaError(null);
    setSampledNames((names) => [...names, ...fieldNames(inferred.root)]);
    setInferNote('Schema filled in from this value. Field names are exported to Git; review it below.');
  };

  const submit = () => {
    if (gitManaged) return;
    if (normalizedName === '') {
      setError('Enter a key name.');
      return;
    }
    // Match the server's KeyName rule up front so a bad shape (e.g. a leading
    // digit) fails with a specific message, not a generic server refusal.
    if (!/^[A-Z_][A-Z0-9_]*$/.test(normalizedName)) {
      setError('Key names start with a letter or underscore, then letters, digits or underscores.');
      return;
    }
    if (existing.has(normalizedName)) {
      setError(`${normalizedName} already exists.`);
      return;
    }

    const built = buildRule(type, {
      minLength,
      maxLength,
      pattern,
      allowEmpty,
      min,
      max,
      members,
      schemes,
      jsonSchema,
      jsonSchemaError,
    });
    if ('error' in built) {
      setError(built.error);
      return;
    }
    const rule = built.rule;

    const required: CreateKeyPresence = {
      mode: requiredMode,
      environmentIds: requiredMode === 'explicit' ? requiredEnvironmentIds : [],
    };
    const forbidden: CreateKeyPresence = {
      mode: forbiddenMode,
      environmentIds: forbiddenMode === 'explicit' ? forbiddenEnvironmentIds : [],
    };
    const presenceError = validatePresence(required, forbidden);
    if (presenceError !== null) {
      setError(presenceError);
      return;
    }

    const trimmedValue = normalizeMatrixDraftValue(value);
    if (value !== '' && trimmedValue === '') {
      setError('Clear the first value to declare the key without one, or enter a value.');
      return;
    }
    let firstValue: MatrixKeyCreateFirstValue | null = null;
    if (trimmedValue !== '') {
      const valueError = validateFirstValue(rule, trimmedValue);
      if (valueError !== null) {
        setError(valueError);
        return;
      }
      if (valueEnvironmentIds.length === 0) {
        setError('Pick at least one environment for the first value.');
        return;
      }
      firstValue = { value: trimmedValue, environmentIds: valueEnvironmentIds };
    }
    setError(null);
    setApplying(true);
    void onCreate({
      name: normalizedName,
      classification: secret ? 'secret' : 'config',
      rule,
      folderPath: normalizedFolder,
      description: description.trim(),
      required,
      forbidden,
      firstValue,
    })
      // A declaration failure is surfaced by the parent through `mutationError`;
      // swallow the rejection here so the modal shows one message, not two.
      .catch(() => undefined)
      .finally(() => setApplying(false));
  };

  const toggle = (
    setter: (updater: (current: readonly string[]) => readonly string[]) => void,
    id: string,
  ) =>
    setter((current) =>
      current.includes(id) ? current.filter((value) => value !== id) : [...current, id],
    );

  return (
    <Dialog
      title="New key"
      lede="Each environment gets its own explicit value: nothing inherits. A new group name creates that group."
      size="wide"
      className="matrix-key-create"
      initialFocus={nameField}
      onCancel={(event) => {
        event.preventDefault();
		if (!busy && !applying) onClose();
      }}
      onBackdropClick={() => {
		if (!busy && !applying) onClose();
	  }}
    >
      <form
        onSubmit={(event) => {
          event.preventDefault();
          submit();
        }}
      >
        {/* The eyebrow follows the title now: the atom's h2 is always first. */}
        <p className="matrix-editor__eyebrow">Declare key</p>

        {gitManaged ? (
          <Alert tone="info">{monoCommands(GIT_DEFINITIONS_NOTICE)}</Alert>
        ) : null}

        <Field id="matrix-create-folder" label="Group (optional)" hint="Choose a folder or type a new name. Leave empty for a root-level key.">
          {(control) => (
            <Combobox
              {...control}
              className="mono"
              options={folders}
              optionsLabel="folders"
              emptyMessage="No matching folders. Enter a new folder name to create it when you declare the key."
              autoCapitalize="none"
              spellCheck={false}
              placeholder="group (e.g. app)"
              value={folder}
              onValueChange={setFolder}
            />
          )}
        </Field>

        <div className="matrix-key-create__name">
          {/* The preview is the hint, not a live region: it changes on every
              keystroke, and a status that re-announces each character is noise. */}
          <Input
            id="matrix-create-name"
            ref={nameField}
            label="Key name"
            mono
            autoComplete="off"
            placeholder="KEY_NAME"
            value={name}
            hint={normalizedName === '' ? undefined : `Will be declared as ${normalizedName}${normalizedFolder === '' ? '' : ` in folder ${normalizedFolder}/`}`}
            onChange={(event) => setName(event.target.value)}
          />
          {nearMiss === null ? null : (
            <Alert tone="warn">{`Similar to existing key ${nearMiss}. Continue if this is intentional.`}</Alert>
          )}
        </div>

        <div className="matrix-key-create__type">
          <Select
            id="matrix-create-type"
            label="Type"
            value={type}
            onChange={(event) => {
              setType(selectOption(TYPE_OPTIONS.map((option) => option.type), event.target.value));
              setJsonSchemaError(null);
              setInferNote(null);
            }}
          >
            {TYPE_OPTIONS.map((option) => (
              <option key={option.type} value={option.type}>
                {option.label}
              </option>
            ))}
          </Select>
          <Checkbox
            label="secret"
            checked={secret}
            onChange={(event) => {
              setSecret(event.target.checked);
              // A secret value's field names must not reach the exported schema
              // (docs/adr/schema-model.md "Error disclosure"), whichever order
              // the form was filled in.
              if (!event.target.checked) return;
              setInferNote(null);
              // A remount leaves only the text: the tree retains fields for
              // flipping types back, and those may hold sampled names.
              setBuilderEpoch((epoch) => epoch + 1);
              setJsonSchemaError(null);
              setSampledNames([]);
              if (mentionsFieldName(jsonSchema, sampledNames)) {
                setJsonSchema('');
                setInferNote('The schema was removed: its field names came from this value.');
              }
            }}
          />
        </div>
        {suggestedType === 'string' ? null : (
          <p className="matrix-editor__hint" role="status">
            {`Type set to ${TYPE_OPTIONS.find((option) => option.type === suggestedType)?.label ?? suggestedType} from the first value. Pick another if that is wrong.`}
          </p>
        )}

        {type === 'string' ? (
          <fieldset className="matrix-key-create__constraints" onChange={() => setType(type)}>
            <legend>String constraints (optional)</legend>
            <div className="matrix-key-create__constraint-row">
              <Input
                label="Min length"
                type="number"
                min={0}
                inputMode="numeric"
                value={minLength}
                onChange={(event) => setMinLength(event.target.value)}
              />
              <Input
                label="Max length"
                type="number"
                min={0}
                inputMode="numeric"
                value={maxLength}
                onChange={(event) => setMaxLength(event.target.value)}
              />
            </div>
            <Input
              label="Pattern (RE2, whole value)"
              mono
              autoComplete="off"
              placeholder="^[a-z][a-z0-9-]*$"
              value={pattern}
              onChange={(event) => setPattern(event.target.value)}
            />
            <Checkbox
              label="allow empty value"
              checked={allowEmpty}
              onChange={(event) => setAllowEmpty(event.target.checked)}
            />
          </fieldset>
        ) : null}

        {type === 'integer' ? (
          <fieldset className="matrix-key-create__constraints" onChange={() => setType(type)}>
            <legend>Integer constraints (optional)</legend>
            <div className="matrix-key-create__constraint-row">
              <Input
                label="Minimum"
                type="number"
                inputMode="numeric"
                value={min}
                onChange={(event) => setMin(event.target.value)}
              />
              <Input
                label="Maximum"
                type="number"
                inputMode="numeric"
                value={max}
                onChange={(event) => setMax(event.target.value)}
              />
            </div>
          </fieldset>
        ) : null}

        {type === 'enum' ? (
          <fieldset className="matrix-key-create__constraints" onChange={() => setType(type)}>
            <legend>Enum members</legend>
            <Textarea
              label="One member per line"
              mono
              rows={2}
              autoComplete="off"
              placeholder={'debug\ninfo\nwarn\nerror'}
              value={members}
              onChange={(event) => setMembers(event.target.value)}
            />
          </fieldset>
        ) : null}

        {type === 'url' ? (
          <fieldset className="matrix-key-create__constraints" onChange={() => setType(type)}>
            <legend>Allowed URL schemes</legend>
            <Input
              label="Comma-separated (blank allows any)"
              mono
              autoComplete="off"
              placeholder="https, http"
              value={schemes}
              onChange={(event) => setSchemes(event.target.value)}
            />
          </fieldset>
        ) : null}


        <p className="matrix-editor__hint">
          Descriptions and other free-text fields are exported to Git and treated as public. Never
          paste secret values.
        </p>
        <Textarea
          id="matrix-create-description"
          label="Description (optional)"
          rows={2}
          autoComplete="off"
          placeholder="What this key configures"
          value={description}
          onChange={(event) => setDescription(event.target.value)}
        />

        <div className="matrix-key-create__value">
          <Textarea
            id="matrix-create-value"
            label="First value (optional)"
            mono
            controlClassName={`matrix-editor__value${secret && !showTyping ? ' matrix-editor__value--masked' : ''}`}
            rows={2}
            autoComplete="off"
            placeholder={secret ? 'first value (hidden)' : type === 'json' ? 'first value (json)' : 'first value'}
            value={value}
            onChange={(event) => {
              setValue(event.target.value);
              setInferNote(null);
            }}
          />
          {type === 'json' ? (
            <>
              <Button
                type="button"
                className="matrix-key-create__infer"
                disabled={secret || !valueIsJson}
                onClick={inferFromValue}
              >
                {jsonSchema === '' ? 'Infer schema from this value' : 'Replace schema from this value'}
              </Button>
              <p className="matrix-editor__hint matrix-key-create__infer-note" role="status">
                {inferNote ??
                  (secret
                    ? 'Schema inference is off for secret keys: field names would be exported to Git.'
                    : valueIsJson
                      ? ''
                      : 'Enter a valid JSON value to infer a schema from it.')}
              </p>
            </>
          ) : null}
          {secret ? (
            <Checkbox
              className="matrix-editor__show-typing"
              label="Show while typing"
              checked={showTyping}
              onChange={(event) => setShowTyping(event.target.checked)}
            />
          ) : null}
          {referenceHint === null ? null : (
            <p className="matrix-editor__hint" role="status">{referenceHint}</p>
          )}
          {whitespaceRemoved ? (
            <p className="matrix-editor__hint" role="status">
              {normalizedValue === ''
                ? WHITESPACE_ONLY_FIRST_VALUE
                : 'Leading and trailing whitespace was removed.'}
            </p>
          ) : null}
        </div>

        <fieldset className="matrix-editor__copy">
          <legend>Set that value in</legend>
          {environments.map((environment) => (
            <Checkbox
              key={environment.id}
              label={`${environment.name}${protectedEnvironmentIds.includes(environment.id) ? ' · protected' : ''}`}
              checked={valueEnvironmentIds.includes(environment.id)}
              onChange={() => toggle(setValueEnvironmentIds, environment.id)}
            />
          ))}
        </fieldset>

        {type === 'json' ? (
          <fieldset className="matrix-key-create__constraints" onChange={() => setType(type)}>
            <legend>JSON Schema (optional)</legend>
            <JsonSchemaBuilder
              key={builderEpoch}
              value={jsonSchema}
              error={jsonSchemaError}
              onChange={(text, error) => {
                setType(type);
                setJsonSchema(text);
                setJsonSchemaError(error);
                setInferNote(null);
              }}
            />
          </fieldset>
        ) : null}

        <PresenceField
          legend="Required in"
          hint="Values must resolve to set in these environments."
          idPrefix="matrix-create-required"
          mode={requiredMode}
          setMode={setRequiredMode}
          environmentIds={requiredEnvironmentIds}
          onToggle={(id) => toggle(setRequiredEnvironmentIds, id)}
          environments={environments}
          protectedEnvironmentIds={protectedEnvironmentIds}
        />

        <PresenceField
          legend="Forbidden in"
          hint="Values must stay absent in these environments."
          idPrefix="matrix-create-forbidden"
          mode={forbiddenMode}
          setMode={setForbiddenMode}
          environmentIds={forbiddenEnvironmentIds}
          onToggle={(id) => toggle(setForbiddenEnvironmentIds, id)}
          environments={environments}
          protectedEnvironmentIds={protectedEnvironmentIds}
        />

        {error === null ? null : (
          <Alert>{error}</Alert>
        )}
        {mutationError === null ? null : (
          <Alert>{mutationError}</Alert>
        )}

        {/* The row stays in the form because the classification hint below it
            explains the choice the form makes permanent. */}
        <div className="dialog__actions">
          <Button type="button" onClick={onClose} disabled={busy || applying}>
            {busy || applying ? 'Declaring…' : 'Cancel'}
          </Button>
          <Button type="submit" variant="primary" disabled={busy || applying || gitManaged}>
            {busy || applying ? 'Declaring…' : 'Declare'}
          </Button>
        </div>
        <p className="matrix-editor__hint">
          <b>Secret</b> keys hide their values and gate reveal everywhere. Changing one to config later is a separate, deliberate step.
        </p>
      </form>
    </Dialog>
  );
}

/**
 * One presence axis (required / forbidden). `all` is a first-class radio, not a
 * "select every environment", the symbolic mode covers future environments
 * that an explicit set cannot, so the operator states it directly.
 */
function PresenceField({
  legend,
  hint,
  idPrefix,
  mode,
  setMode,
  environmentIds,
  onToggle,
  environments,
  protectedEnvironmentIds,
}: {
  legend: string;
  hint: string;
  idPrefix: string;
  mode: PresenceMode;
  setMode: (mode: PresenceMode) => void;
  environmentIds: readonly string[];
  onToggle: (id: string) => void;
  environments: readonly Environment[];
  protectedEnvironmentIds: readonly string[];
}) {
  const modes: readonly { readonly value: PresenceMode; readonly label: string }[] = [
    { value: 'none', label: 'none' },
    { value: 'all', label: 'all (current & future)' },
    { value: 'explicit', label: 'these environments' },
  ];
  return (
    <fieldset className="matrix-key-create__presence">
      <legend>{legend}</legend>
      <div className="matrix-key-create__presence-modes" role="radiogroup" aria-label={legend}>
        {modes.map((option) => (
          <Radio
            key={option.value}
            name={idPrefix}
            label={option.label}
            value={option.value}
            checked={mode === option.value}
            onChange={() => setMode(option.value)}
          />
        ))}
      </div>
      {mode === 'explicit' ? (
        <div className="matrix-editor__copy">
          {environments.map((environment) => (
            <Checkbox
              key={environment.id}
              label={`${environment.name}${protectedEnvironmentIds.includes(environment.id) ? ' · protected' : ''}`}
              checked={environmentIds.includes(environment.id)}
              onChange={() => onToggle(environment.id)}
            />
          ))}
        </div>
      ) : (
        <p className="matrix-key-create__presence-hint">{hint}</p>
      )}
    </fieldset>
  );
}

type ConstraintInputs = {
  readonly minLength: string;
  readonly maxLength: string;
  readonly pattern: string;
  readonly allowEmpty: boolean;
  readonly min: string;
  readonly max: string;
  readonly members: string;
  readonly schemes: string;
  readonly jsonSchema: string;
  readonly jsonSchemaError: string | null;
};

/**
 * buildRule assembles the type's value rule from the raw inputs, applying only
 * the constraints that type owns and rejecting shapes the server would refuse
 * (a min above a max, an empty or oversized enum). It returns either the rule
 * or a single caller-facing message.
 */
function buildRule(
  type: CreateKeyType,
  inputs: ConstraintInputs,
): { readonly rule: CreateKeyRule } | { readonly error: string } {
  switch (type) {
    case 'string': {
      const minLength = parseOptionalInt(inputs.minLength);
      const maxLength = parseOptionalInt(inputs.maxLength);
      if (minLength === 'invalid' || maxLength === 'invalid') {
        return { error: 'Length limits must be whole numbers of 0 or more.' };
      }
      if (
        (minLength !== undefined && minLength < 0) ||
        (maxLength !== undefined && maxLength < 0)
      ) {
        return { error: 'Length limits must be whole numbers of 0 or more.' };
      }
      if (minLength !== undefined && maxLength !== undefined && minLength > maxLength) {
        return { error: 'Min length cannot exceed max length.' };
      }
      const pattern = inputs.pattern.trim();
      if (pattern.length > MAX_PATTERN_LENGTH) {
        return { error: `A pattern is at most ${String(MAX_PATTERN_LENGTH)} characters.` };
      }
      return {
        rule: {
          type: 'string',
          ...(minLength === undefined ? {} : { minLength }),
          ...(maxLength === undefined ? {} : { maxLength }),
          ...(pattern === '' ? {} : { pattern }),
          ...(inputs.allowEmpty ? { allowEmpty: true } : {}),
        },
      };
    }
    case 'integer': {
      const min = parseInt64(inputs.min);
      const max = parseInt64(inputs.max);
      if (min === 'invalid' || max === 'invalid') {
        return { error: 'Minimum and maximum must be whole numbers within the int64 range.' };
      }
      if (min === 'unsafe' || max === 'unsafe') {
        return {
          error: 'Minimum and maximum must stay within ±9,007,199,254,740,991 to keep exact precision.',
        };
      }
      if (min !== undefined && max !== undefined && min > max) {
        return { error: 'Minimum cannot exceed maximum.' };
      }
      return {
        rule: {
          type: 'integer',
          ...(min === undefined ? {} : { min }),
          ...(max === undefined ? {} : { max }),
        },
      };
    }
    case 'enum': {
      const list = inputs.members
        .split('\n')
        .map((member) => member.trim())
        .filter((member) => member !== '');
      if (list.length === 0) {
        return { error: 'Enter at least one enum member, one per line.' };
      }
      if (new Set(list).size !== list.length) {
        return { error: 'Enum members must be distinct.' };
      }
      if (list.length > MAX_ENUM_MEMBERS) {
        return { error: `An enum carries at most ${String(MAX_ENUM_MEMBERS)} members.` };
      }
      if (list.some((member) => member.length > MAX_MEMBER_LENGTH)) {
        return { error: `Each enum member is at most ${String(MAX_MEMBER_LENGTH)} characters.` };
      }
      return { rule: { type: 'enum', members: list } };
    }
    case 'url': {
      const list = inputs.schemes
        .split(',')
        .map((scheme) => scheme.trim().toLowerCase())
        .filter((scheme) => scheme !== '');
      if (new Set(list).size !== list.length) {
        return { error: 'URL schemes must be distinct.' };
      }
      if (list.length > MAX_SCHEMES) {
        return { error: `At most ${String(MAX_SCHEMES)} URL schemes.` };
      }
      if (list.some((scheme) => !/^[a-z][a-z0-9+.-]*$/.test(scheme))) {
        return { error: 'A URL scheme starts with a letter, then letters, digits, +, . or -.' };
      }
      return {
        rule: { type: 'url', ...(list.length === 0 ? {} : { schemes: list }) },
      };
    }
    case 'json': {
      if (inputs.jsonSchemaError !== null) return { error: inputs.jsonSchemaError };
      const trimmed = inputs.jsonSchema.trim();
      if (trimmed.length > MAX_SCHEMA_LENGTH) {
        return { error: `A JSON Schema is at most ${String(MAX_SCHEMA_LENGTH)} characters.` };
      }
      if (trimmed !== '' && !zJSONText.safeParse(trimmed).success) {
        return { error: 'The JSON Schema must be valid JSON.' };
      }
      return { rule: { type: 'json', ...(trimmed === '' ? {} : { jsonSchema: trimmed }) } };
    }
    default:
      return { rule: { type: 'boolean' } };
  }
}

function parseOptionalInt(raw: string): number | undefined | 'invalid' {
  const trimmed = raw.trim();
  if (trimmed === '') return undefined;
  if (!/^[0-9]+$/.test(trimmed)) return 'invalid';
  return Number.parseInt(trimmed, 10);
}

/**
 * Parses a signed integer bound, rejecting values outside int64 (the contract's
 * range) and, separately, values a JS number cannot hold exactly, because the
 * request carries a `number` and `Number.parseInt` would silently round a value
 * past 2^53. Better to refuse than to transmit a different number than typed.
 */
function parseInt64(raw: string): number | undefined | 'invalid' | 'unsafe' {
  const trimmed = raw.trim();
  if (trimmed === '') return undefined;
  if (!/^-?[0-9]+$/.test(trimmed)) return 'invalid';
  const big = BigInt(trimmed);
  if (big < INT64_MIN || big > INT64_MAX) return 'invalid';
  if (big < SAFE_MIN || big > SAFE_MAX) return 'unsafe';
  return Number(trimmed);
}

/**
 * A key cannot be both required and forbidden in the same environment, and a
 * symbolic `all` on one axis collides with any presence on the other. Catch the
 * guaranteed refusal here so it reads as one fixable message, not a 4xx.
 */
function validatePresence(required: CreateKeyPresence, forbidden: CreateKeyPresence): string | null {
  if (required.mode === 'explicit' && required.environmentIds.length === 0) {
    return 'Pick at least one environment where the value is required, or choose none.';
  }
  if (forbidden.mode === 'explicit' && forbidden.environmentIds.length === 0) {
    return 'Pick at least one environment where the value is forbidden, or choose none.';
  }
  if (required.mode === 'all' && forbidden.mode !== 'none') {
    return 'Required in all environments leaves none to forbid.';
  }
  if (forbidden.mode === 'all' && required.mode !== 'none') {
    return 'Forbidden in all environments leaves none to require.';
  }
  if (required.mode === 'explicit' && forbidden.mode === 'explicit') {
    const forbiddenSet = new Set(forbidden.environmentIds);
    if (required.environmentIds.some((id) => forbiddenSet.has(id))) {
      return 'An environment cannot be both required and forbidden.';
    }
  }
  return null;
}

/**
 * Light first-value check mirroring the prototype's declare-time validation.
 * The server is the authority on the staged write; this only rejects values
 * that cannot satisfy the declared rule at all, the type, and an enum's
 * membership, which is knowable without the service.
 */
function validateFirstValue(rule: CreateKeyRule, value: string): string | null {
  switch (rule.type) {
    case 'boolean':
      return value === 'true' || value === 'false' ? null : 'Enter true or false.';
    case 'integer':
      return /^-?[0-9]+$/.test(value) ? null : 'Enter a base-10 integer.';
    case 'url':
      return /^[a-z][a-z0-9+.-]*:\/\//i.test(value)
        ? null
        : 'Enter a full URL, e.g. https://example.dev.';
    case 'enum':
      // Never echo the members back: a declared member could itself be
      // credential-shaped, and the members are already listed in the field
      // above. Name the rule, not the values.
      return rule.members === undefined || rule.members.includes(value)
        ? null
        : 'Enter one of the declared enum members.';
    case 'json':
      return zJSONText.safeParse(value).success ? null : 'Enter valid JSON.';
    default:
      return null;
  }
}
