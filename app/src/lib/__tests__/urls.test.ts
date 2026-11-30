import { describe, expect, test } from 'bun:test';

import {
  isPrivateUrl,
  isTailnetUrl,
  isTypedCodeUrl,
  normalizeBaseUrl,
  orderCandidates,
  orderPairedCandidates,
  parsePairLink,
  resolveReachable,
} from '../urls';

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
  const PID = '0123456789abcdef0123456789abcdef';
  const SECRET = 'c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LXNlY3I';
  test('reads the QR link', () => {
    const link =
      `karmax://pair?p=${PID}&s=${SECRET}&urls=` +
      encodeURIComponent('http://100.64.0.7:9091,https://pc2.tailnet-example.ts.net,http://192.0.2.10:9091');
    expect(parsePairLink(link)).toEqual({
      kind: 'link',
      pairId: PID,
      secret: SECRET,
      urls: ['http://100.64.0.7:9091', 'https://pc2.tailnet-example.ts.net', 'http://192.0.2.10:9091'],
      privateOnly: true,
    });
    expect(parsePairLink(`${link}&t=any`)).toMatchObject({ privateOnly: false });
  });
  test('reads a typed code', () => {
    expect(parsePairLink(' abc-def ghj ')).toEqual({ kind: 'code', code: 'ABCDEFGHJ', urls: [] });
  });
  test('rejects a link without a full secret', () => {
    expect(parsePairLink(`karmax://pair?p=${PID}&s=short`)).toBeNull();
    expect(parsePairLink('karmax://pair?code=ABCDEFGHJ')).toBeNull();
    expect(parsePairLink('')).toBeNull();
  });
  test('typed codes go only over https or to this device', () => {
    expect(isTypedCodeUrl('https://pc2.tailnet-example.ts.net')).toBe(true);
    expect(isTypedCodeUrl('http://localhost:9091')).toBe(true);
    expect(isTypedCodeUrl('http://100.64.0.7:9091')).toBe(false);
    expect(isTypedCodeUrl('http://pc2.tailnet-example.ts.net:9091')).toBe(false);
    expect(isTypedCodeUrl('http://192.0.2.10:9091')).toBe(false);
  });
  test('private transport', () => {
    expect(isPrivateUrl('http://100.64.0.7:9091')).toBe(true);
    expect(isPrivateUrl('https://pc2.example.com')).toBe(true);
    expect(isPrivateUrl('http://192.0.2.10:9091')).toBe(false);
  });
});

describe('orderPairedCandidates', () => {
  const paired = [
    'http://192.0.2.10:9091',
    'http://karmax.local:9091',
    'http://100.64.0.7:9091',
    'http://pc2.tailnet-example.ts.net:9091',
    'https://pc2.tailnet-example.ts.net',
    'http://localhost:9091',
  ];
  test('private only by default: no LAN http', () => {
    expect(orderPairedCandidates(paired)).toEqual(['https://pc2.tailnet-example.ts.net', 'http://100.64.0.7:9091']);
    expect(orderPairedCandidates(paired, 'http://192.0.2.10:9091')[0]).toBe('https://pc2.tailnet-example.ts.net');
  });
  test('with LAN allowed: https, then tailnet, then LAN; never mDNS or localhost', () => {
    expect(orderPairedCandidates(paired, null, false)).toEqual([
      'https://pc2.tailnet-example.ts.net',
      'http://100.64.0.7:9091',
      'http://192.0.2.10:9091',
    ]);
  });
  test('never falls back from https to http for the same host', () => {
    const got = orderPairedCandidates(paired);
    expect(got.includes('http://pc2.tailnet-example.ts.net:9091')).toBe(false);
  });
  test('the last good URL goes first, unless a rule drops it', () => {
    expect(orderPairedCandidates(paired, 'http://192.0.2.10:9091', false)[0]).toBe('http://192.0.2.10:9091');
    expect(orderPairedCandidates(paired, 'http://karmax.local:9091', false)[0]).toBe('https://pc2.tailnet-example.ts.net');
    expect(orderPairedCandidates(paired, 'http://pc2.tailnet-example.ts.net:9091', false)[0]).toBe(
      'https://pc2.tailnet-example.ts.net',
    );
  });
  test('recognises tailnet addresses', () => {
    expect(isTailnetUrl('http://100.100.1.2:1')).toBe(true);
    expect(isTailnetUrl('http://100.63.1.2:1')).toBe(false);
    expect(isTailnetUrl('http://192.0.2.1:1')).toBe(false);
  });
});
