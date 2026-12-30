import { describe, expect, it } from 'vitest';
import { formatNextCheckin } from '@/lib/format';

describe('formatNextCheckin extreme values', () => {
  it('returns empty string for non-finite/overflow timestamps', () => {
    expect(formatNextCheckin(1e20)).toBe('');
    expect(formatNextCheckin(Number.POSITIVE_INFINITY)).toBe('');
    expect(formatNextCheckin(Number.NaN)).toBe('');
  });
  it('still formats valid future check-in timestamps', () => {
    const out = formatNextCheckin(4102444800000, 4102444800000);
    expect(out).toMatch(/^\d{2}:\d{2}$/);
  });
});
