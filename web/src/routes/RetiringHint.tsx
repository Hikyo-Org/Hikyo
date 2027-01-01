import { retiringHint } from './retiringAlgorithm.ts';

/**
 * The {@link retiringHint} notice for a control whose value can change under
 * the reader's focus. Render it always: the status element has to exist before
 * its text appears for a screen reader to announce it.
 */
export function RetiringHint({ chosen, replacement }: { chosen: readonly string[]; replacement: string }) {
  return <span role="status">{retiringHint(chosen, replacement)}</span>;
}
