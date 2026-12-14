import { useContext, useState } from 'react';

import { ReadOnlyContext } from '../ui/ReadOnlyContext.ts';

/**
 * A rename-on-blur name field. Callers key it on the scope so switching scope
 * remounts it: `draft` (the uncommitted edit) starts undefined and the shown
 * value derives from it or the loaded name, so a background refetch never
 * clobbers typing.
 */
export function NameEditor({
  id,
  currentName,
  onCommit,
}: {
  id: string;
  currentName: string;
  onCommit: (name: string) => void;
}) {
  const readOnly = useContext(ReadOnlyContext);
  const [draft, setDraft] = useState<string | undefined>(undefined);
  const name = draft ?? currentName;
  return (
    <input
      id={id}
      value={name}
      disabled={readOnly}
      onChange={(event) => setDraft(event.target.value)}
      onBlur={() => {
        if (readOnly || name === '' || name === currentName) return;
        onCommit(name);
      }}
    />
  );
}
