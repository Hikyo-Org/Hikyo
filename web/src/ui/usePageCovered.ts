import { useSyncExternalStore } from 'react';

function subscribe(changed: () => void): () => void {
  const observer = new MutationObserver(changed);
  observer.observe(document.body, {
    subtree: true,
    childList: true,
    attributes: true,
    attributeFilter: ['open', 'inert'],
  });
  return () => observer.disconnect();
}

/**
 * Whether a dialog or panel covers the page. A live region inserted behind one
 * is never announced, so whatever announces itself once waits for this.
 */
export function usePageCovered(): boolean {
  return useSyncExternalStore(subscribe, () => document.querySelector('dialog[open], [inert]') !== null);
}
