import { expect, test } from 'vitest';

import { certificatePages } from './certificatePages.ts';

test('reads every page and lists newest first', async () => {
  const asked: (string | undefined)[] = [];
  const result = await certificatePages(async (after) => {
    asked.push(after);
    return after === undefined
      ? { rows: [{ created_at: '2026-01-01T00:00:00Z' }], next_after: '1.a' }
      : { rows: [{ created_at: '2026-02-01T00:00:00Z' }], history_truncated: true };
  });
  expect(asked).toEqual([undefined, '1.a']);
  expect(result.rows.map((row) => row.created_at)).toEqual(['2026-02-01T00:00:00Z', '2026-01-01T00:00:00Z']);
  expect(result.historyTruncated).toBe(true);
});
