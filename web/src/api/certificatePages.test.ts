import { expect, test } from 'vitest';

import { certificatePages } from './certificatePages.ts';

test('reads every page and lists newest first', async () => {
  const asked: (string | undefined)[] = [];
  const result = await certificatePages(async (after) => {
    asked.push(after);
    return after === undefined
      ? { rows: [{ id: 'a', created_at: '2026-01-01T00:00:00Z', status: 'active' }], next_after: '1.a' }
      : {
          rows: [
            { id: 'b', created_at: '2026-02-01T00:00:00Z', status: 'active' },
            { id: 'a', created_at: '2026-01-01T00:00:00Z', status: 'revoked' },
          ],
          history_truncated: true,
        };
  });
  expect(asked).toEqual([undefined, '1.a']);
  expect(result.rows.map((row) => `${row.id} ${row.status}`)).toEqual(['b active', 'a revoked']);
  expect(result.historyTruncated).toBe(true);
});
