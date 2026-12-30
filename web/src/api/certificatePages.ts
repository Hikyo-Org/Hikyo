/**
 * A certificate list comes in pages: every valid certificate, and on the first
 * page the most recently ended ones. This reads them all, newest first.
 */
export async function certificatePages<T extends { readonly created_at: string }>(
  read: (after?: string) => Promise<{
    readonly rows: readonly T[];
    readonly next_after?: string | undefined;
    readonly history_truncated?: boolean | undefined;
  }>,
): Promise<{ readonly rows: readonly T[]; readonly historyTruncated: boolean }> {
  const first = await read();
  const rows = [...first.rows];
  for (let after = first.next_after; after !== undefined; ) {
    const page = await read(after);
    rows.push(...page.rows);
    after = page.next_after;
  }
  rows.sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));
  return { rows, historyTruncated: first.history_truncated === true };
}
