import { describe, expect, test } from 'bun:test';

import { normalizeBaseUrl, orderCandidates, parsePairLink, resolveReachable } from '../urls';

describe('normalizeBaseUrl', () => {
  test('adds http when no scheme, keeps https', () => {
    expect(normalizeBaseUrl('192.0.2.10:9091')).toBe('http://192.0.2.10:9091');
    expect(normalizeBaseUrl('https://pc2.tailnet-example.ts.net/')).toBe('https://pc2.tailnet-example.ts.net');
    expect(normalizeBaseUrl('HTTPS://pc2.example.com/api')).toBe('https://pc2.example.com');
  });
  test('rejects nonsense', () => {
    expect(normalizeBaseUrl('')).toBe('');
    expect(normalizeBaseUrl('ftp://pc2')).toBe('');
  });
});

describe('orderCandidates', () => {
  test('last good first, rest in order, no duplicates', () => {
    const got = orderCandidates(
      ['http://192.0.2.10:9091', 'http://100.64.0.7:9091', 'http://192.0.2.10:9091/', null],
      'http://100.64.0.7:9091',
    );
    expect(got).toEqual(['http://100.64.0.7:9091', 'http://192.0.2.10:9091']);
  });
});

describe('resolveReachable', () => {
  test('falls back to the next URL when the first is unreachable', async () => {
    const tried: string[] = [];
    const hit = await resolveReachable(['http://192.0.2.10:9091', 'http://100.64.0.7:9091', 'http://pc2:9091'], async (u) => {
      tried.push(u);
      if (u.includes('192.0.2.10')) throw new Error('timeout');
      return u.includes('100.64') ? { service: 'karmax' } : null;
    });
    expect(hit?.url).toBe('http://100.64.0.7:9091');
    expect(tried).toEqual(['http://192.0.2.10:9091', 'http://100.64.0.7:9091']);
  });

  test('tries strictly in order even when a later URL answers faster', async () => {
    const hit = await resolveReachable(['http://a:1', 'http://b:1'], async (u) => {
      await new Promise((r) => setTimeout(r, u === 'http://a:1' ? 20 : 1));
      return { u };
    });
    expect(hit?.url).toBe('http://a:1');
  });

  test('null when nothing answers', async () => {
    expect(await resolveReachable(['http://a:1'], async () => null)).toBeNull();
    expect(await resolveReachable([], async () => ({}))).toBeNull();
  });
});

describe('parsePairLink', () => {
  test('reads the QR link', () => {
    const link =
      'karmax://pair?code=ABC-DEF-GHJ&urls=' +
      encodeURIComponent('http://192.0.2.10:9091,https://pc2.tailnet-example.ts.net,http://100.64.0.7:9091');
    expect(parsePairLink(link)).toEqual({
      code: 'ABCDEFGHJ',
      urls: ['http://192.0.2.10:9091', 'https://pc2.tailnet-example.ts.net', 'http://100.64.0.7:9091'],
    });
  });
  test('reads a typed code', () => {
    expect(parsePairLink(' abc-def ghj ')).toEqual({ code: 'ABCDEFGHJ', urls: [] });
  });
  test('rejects a link with no code', () => {
    expect(parsePairLink('karmax://pair?urls=x')).toBeNull();
    expect(parsePairLink('')).toBeNull();
  });
});
