/**
 * A certificate list comes in pages: every valid certificate, then the most
 * recently ended ones. This reads them all, newest first.
 */
export async function certificatePages<T extends { readonly id: string; readonly created_at: string }>(
  read: (after?: string) => Promise<{
    readonly rows: readonly T[];
    readonly next_after?: string | undefined;
    readonly history_truncated?: boolean | undefined;
  }>,
): Promise<{ readonly rows: readonly T[]; readonly historyTruncated: boolean }> {
  const first = await read();
  const rows = [...first.rows];
  let historyTruncated = first.history_truncated === true;
  for (let after = first.next_after; after !== undefined; ) {
    const page = await read(after);
    rows.push(...page.rows);
    historyTruncated ||= page.history_truncated === true;
    after = page.next_after;
  }
  // A certificate that ended between two reads comes back: keep the later copy.
  const latest = [...new Map(rows.map((row) => [row.id, row])).values()];
  latest.sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));
  return { rows: latest, historyTruncated };
}
