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
 * for `status`, assertive for `alert`, as `aria-live` without a `role`). Open, the notice itself announces, so
 * the mirror stays empty and nothing is read twice.
 */
export function NoticeStack({ label, count, children }: { label: string; count: number; children: ReactNode }) {
  const phone = useMediaQuery(`(max-width: ${String(BREAKPOINTS.phone)}px)`);
  const short = useMediaQuery(`(max-height: ${String(SHORT_VIEWPORT)}px)`);
  // Null until the user opens or closes the stack. Until then the viewport decides (collapsed when short), live;
  // after that their choice decides.
  const [choice, setChoice] = useState<boolean | null>(null);
  const open = choice ?? !short;
  const [mirror, setMirror] = useState({ status: '', alert: '' });
  const content = useRef<HTMLDivElement>(null);
  const collapsible = phone || short;
  const hasNotices = count > 0;
  // True until notices have been presented to the user: initially, and again once the stack empties.
  // Notices that appear while it is true are news even though the stack mounts holding them, so a warning
  // already present on load is announced when the stack starts collapsed, not just counted in the label.
  const wasEmpty = useRef(true);

  useEffect(() => {
    const root = content.current;
    // Consumed on the first run with notices, open or not, so it cannot go stale.
    const arrived = hasNotices && wasEmpty.current;
    wasEmpty.current = !hasNotices;
    if (!hasNotices || !collapsible || open || root === null) {
      setMirror({ status: '', alert: '' });
      return;
    }
    const roles = ['status', 'alert'] as const;
    const present = () => ({ status: notices(root, 'status'), alert: notices(root, 'alert') });
    // Notices there when the stack collapsed are not news, unless they were never presented.
    const first = present();
    let seen = { status: new Set(first.status), alert: new Set(first.alert) };
    if (arrived) setMirror({ status: first.status.join('. '), alert: first.alert.join('. ') });
    const observer = new MutationObserver(() => {
      const now = present();
      const next = { status: '', alert: '' };
      for (const role of roles) next[role] = now[role].filter((text) => !seen[role].has(text)).join('. ');
      // Only what is present stays "seen": a notice that leaves and comes back is news again.
      seen = { status: new Set(now.status), alert: new Set(now.alert) };
      setMirror(next);
    });
    observer.observe(root, { childList: true, subtree: true, characterData: true });
    return () => observer.disconnect();
  }, [collapsible, open, hasNotices]);

  // One tree shape at every size, so crossing a breakpoint keeps each notice mounted (its state, no re-announce).
  return (
    <>
      {hasNotices ? (
        <Disclosure label={`${label} (${String(count)})`} open={open} onOpenChange={setChoice} bare={!collapsible}>
          <div ref={content} className="notice-stack">{children}</div>
        </Disclosure>
      ) : null}
      {collapsible ? (
        <>
          {/* `aria-live`, not `role`: a second status or alert element in the page would duplicate the
              roles the notices themselves carry (and anything counting them). */}
          <div className="visually-hidden" aria-live="polite" aria-atomic="true" data-notice-mirror="polite">{mirror.status}</div>
          <div className="visually-hidden" aria-live="assertive" aria-atomic="true" data-notice-mirror="assertive">{mirror.alert}</div>
        </>
      ) : null}
    </>
  );
}
