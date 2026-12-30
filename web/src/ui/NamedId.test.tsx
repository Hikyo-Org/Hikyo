import { expect, it } from 'vitest';

import { originTitle } from './NamedId.tsx';

it('drops direction controls a stored name could use to reorder the id', () => {
  expect(originTitle('manual', 'usr_1', 'Dana\u2069\u202e Dev')).toBe('manual: Dana Dev (usr_1)');
});
