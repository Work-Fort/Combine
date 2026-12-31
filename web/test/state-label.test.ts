// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { stateLabel } from '../src/lib/format';

describe('stateLabel', () => {
  it.each([
    ['open', 'Open'],
    ['changes_requested', 'Changes requested'],
    ['timed_out', 'Timed out'],
    ['', ''],
  ])('%s', (state, label) => expect(stateLabel(state)).toBe(label));
});
