import type { ReactNode } from 'react';

import { BREAKPOINTS } from './tokens.ts';
import { Disclosure } from './Disclosure.tsx';
import { useMediaQuery } from './useMediaQuery.ts';

/** At or below this height (200% zoom, phone landscape) banners start collapsed. */
const SHORT_VIEWPORT = 640;

/**
 * Standing notices above a scrolling surface. Desktop keeps them in flow. On a
 * phone or a short viewport they sit behind a Disclosure (`aria-expanded`
 * announces the state, the label carries the count), open on a tall phone and
 * collapsed when short, so the surface below keeps room for its rows.
 */
export function NoticeStack({ label, count, children }: { label: string; count: number; children: ReactNode }) {
  const phone = useMediaQuery(`(max-width: ${String(BREAKPOINTS.phone)}px)`);
  const short = useMediaQuery(`(max-height: ${String(SHORT_VIEWPORT)}px)`);
  if (count === 0) return null;
  if (!phone && !short) return <>{children}</>;
  return (
    <Disclosure label={`${label} (${String(count)})`} defaultOpen={!short}>
      {children}
    </Disclosure>
  );
}
