import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readAddress } from './address';

test('takes a name that Tailscale encrypts, with the usual port, and https anywhere', () => {
  assert.deepEqual(readAddress(' Fleet.example.ts.net '), {
    ok: true,
    url: 'http://fleet.example.ts.net:7878',
  });
  assert.deepEqual(readAddress('https://fleet.example.com/'), {
    ok: true,
    url: 'https://fleet.example.com',
  });
});

test('says why it takes no other', () => {
  const why = (typed: string, dev?: boolean) => {
    const read = readAddress(typed, dev);
    return read.ok ? 'taken' : read.why;
  };
  assert.equal(why('not an address'), 'no-address');
  assert.equal(why('http://fleet.example.com'), 'open');
  assert.equal(why('fleet.example.ts.net:70000'), 'port');
  assert.equal(why('localhost'), 'open');
  assert.equal(why('localhost', true), 'taken');
});
