import { afterEach, describe, expect, it } from 'vitest';
import { randomId } from './randomId';

const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

describe('randomId', () => {
  afterEach(() => {
    Reflect.deleteProperty(globalThis.crypto, 'randomUUID');
    Reflect.deleteProperty(globalThis.crypto, 'getRandomValues');
  });

  it('returns a UUID v4 when crypto.randomUUID is available', () => {
    expect(randomId()).toMatch(UUID_V4);
  });

  it('falls back when crypto.randomUUID is missing (plain HTTP origin)', () => {
    Object.defineProperty(globalThis.crypto, 'randomUUID', {
      configurable: true,
      value: undefined,
    });
    const ids = Array.from({ length: 20 }, () => randomId());
    for (const id of ids) expect(id).toMatch(UUID_V4);
    expect(new Set(ids).size).toBe(ids.length);
  });

  it('still returns a UUID v4 without any Web Crypto randomness', () => {
    Object.defineProperty(globalThis.crypto, 'randomUUID', {
      configurable: true,
      value: undefined,
    });
    Object.defineProperty(globalThis.crypto, 'getRandomValues', {
      configurable: true,
      value: undefined,
    });
    expect(randomId()).toMatch(UUID_V4);
  });
});
