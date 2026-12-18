import { useEffect, useRef, useState, type ReactNode } from 'react';

import { Disclosure } from './Disclosure.tsx';
import { BREAKPOINTS } from './tokens.ts';
import { useMediaQuery } from './useMediaQuery.ts';

/** At or below this height (200% zoom, phone landscape) banners start collapsed. */
const SHORT_VIEWPORT = 640;

const notices = (root: HTMLElement, role: string) =>
  [...root.querySelectorAll<HTMLElement>(`[role="${role}"]`)].map((node) => node.textContent ?? '');

/**
 * Standing notices above a scrolling surface. Desktop keeps them in flow. On a
 * phone or a short viewport they sit behind a Disclosure (`aria-expanded`
 * announces the state, the label carries the count), open on a tall phone and
 * collapsed when short, so the surface below keeps room for its rows.
 *
 * Hidden notices are not announced by assistive tech, so while collapsed each
 * notice that appears is mirrored into a visually hidden live region (polite
 * for `status`, assertive for `alert`). Open, the notice itself announces, so
 * the mirror stays empty and nothing is read twice.
 */
export function NoticeStack({ label, count, children }: { label: string; count: number; children: ReactNode }) {
  const phone = useMediaQuery(`(max-width: ${String(BREAKPOINTS.phone)}px)`);
  const short = useMediaQuery(`(max-height: ${String(SHORT_VIEWPORT)}px)`);
  const [open, setOpen] = useState(!short);
  const [mirror, setMirror] = useState({ status: '', alert: '' });
  const content = useRef<HTMLDivElement>(null);
  const collapsible = phone || short;
  const hasNotices = count > 0;
  // True once the stack has been empty: notices that then appear are news even though the stack mounts with them.
  const wasEmpty = useRef(false);

  useEffect(() => {
    const root = content.current;
    if (!hasNotices) wasEmpty.current = true;
    if (!collapsible || open || root === null) {
      setMirror({ status: '', alert: '' });
      return;
    }
    const arrived = wasEmpty.current;
    wasEmpty.current = false;
    // What was already there when the stack collapsed is not news.
    const seen = arrived
      ? { status: new Set<string>(), alert: new Set<string>() }
      : { status: new Set(notices(root, 'status')), alert: new Set(notices(root, 'alert')) };
    if (arrived) {
      const first = { status: notices(root, 'status').join('. '), alert: notices(root, 'alert').join('. ') };
      for (const role of ['status', 'alert'] as const) for (const text of notices(root, role)) seen[role].add(text);
      setMirror(first);
    }
    const observer = new MutationObserver(() => {
      const next = { status: '', alert: '' };
      for (const role of ['status', 'alert'] as const) {
        const now = notices(root, role);
        next[role] = now.filter((text) => !seen[role].has(text)).join('. ');
        for (const text of now) seen[role].add(text);
      }
      if (next.status !== '' || next.alert !== '') setMirror(next);
    });
    observer.observe(root, { childList: true, subtree: true, characterData: true });
    return () => observer.disconnect();
  }, [collapsible, open, hasNotices]);

  if (!collapsible) return hasNotices ? <>{children}</> : null;
  return (
    <>
      {hasNotices ? (
        <Disclosure label={`${label} (${String(count)})`} open={open} onOpenChange={setOpen}>
          <div ref={content}>{children}</div>
        </Disclosure>
      ) : null}
      <div className="visually-hidden" role="status" data-notice-mirror>{mirror.status}</div>
      <div className="visually-hidden" role="alert" data-notice-mirror>{mirror.alert}</div>
    </>
  );
}
