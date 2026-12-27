import { Fragment } from 'react';

/**
 * A human name with its ID reachable on hover, or the ID in mono when no name is
 * known. `bdi` keeps a name's text direction from reordering what stands around
 * it. `tail` also prints the ID's end, for a screen where someone approves against
 * the name: anyone who may rename the thing chooses what the name says.
 * `breakable` lets a long snake_case name wrap, but only after an underscore.
 */
export function NamedId({ id, name, tail = false, breakable = false }: { id: string; name: string | undefined; tail?: boolean; breakable?: boolean }) {
  if (name === undefined || name === id) return <span className="mono">{id}</span>;
  return (
    <>
      <bdi title={id}>{breakable ? <Breakable text={name} /> : name}</bdi>
      {tail ? <> <IdTail id={id} /></> : null}
    </>
  );
}

/** The last characters of an ID, printed beside a name someone approves against. */
export function IdTail({ id }: { id: string }) {
  return (
    <>
      <span className="visually-hidden">ID ending </span>
      <span className="mono id-tail">…{id.slice(-6)}</span>
    </>
  );
}

/**
 * Breakable is a word that may break only after an underscore: a long key name or
 * error code wraps at its own word boundaries and is never split mid-word.
 */
export function Breakable({ text }: { text: string }) {
  const parts = text.split(/(?<=_)/);
  return (
    <>
      {parts.map((part, index) => (
        <Fragment key={`${String(index)}-${part}`}>
          {part}
          {index < parts.length - 1 ? <wbr /> : null}
        </Fragment>
      ))}
    </>
  );
}

/**
 * A name stored before direction controls were refused may still hold them, and
 * they could close an isolate early and reorder the id printed after it.
 */
export function withoutDirectionControls(name: string): string {
  return name.replace(/[\u202a-\u202e\u2066-\u2069]/g, '');
}

/**
 * A grant origin: `manual` names its granter beside the id when the page's own
 * listing does. One span, so a flex badge keeps the text in one run.
 */
export function OriginText({ kind, subject, name }: { kind: string; subject: string; name: string | undefined }) {
  if (kind !== 'manual' || name === undefined || name === subject) return <span>{kind}: {subject}</span>;
  return <span>{kind}: <bdi>{withoutDirectionControls(name)}</bdi> ({subject})</span>;
}

/** The same text as a string, for a `title`. */
export function originTitle(kind: string, subject: string, name: string | undefined): string {
  if (kind !== 'manual' || name === undefined || name === subject) return `${kind}: ${subject}`;
  return `${kind}: ${withoutDirectionControls(name)} (${subject})`;
}
