import assert from 'node:assert/strict';
import { test } from 'node:test';
import { highestUse, quotaSchema } from './board';

const RESETS = '2026-12-28T12:00:00Z';

test('the quota is read as fleetd writes it, with the names of Go', () => {
  const quota = quotaSchema.parse({
    'agent-01': { Account: 'agent-01', At: RESETS, FiveHour: 38.4, SevenDay: 41, FiveResets: RESETS, SevenResets: '0001-01-01T00:00:00Z', Source: 'probe' },
  });
  assert.deepEqual(quota['agent-01'], { five_hour: 38.4, five_hour_resets: RESETS, seven_day: 41, seven_day_resets: undefined, at: RESETS });
  assert.deepEqual(highestUse(quota), { fiveHours: 38, week: 41 });
});

test('and with the names that the fleet uses elsewhere', () => {
  const quota = quotaSchema.parse({ 'agent-01': { five_hour: 38, five_hour_resets: RESETS, seven_day: 0, at: RESETS } });
  assert.deepEqual(quota['agent-01'], { five_hour: 38, five_hour_resets: RESETS, seven_day: 0, seven_day_resets: undefined, at: RESETS });
});

test('a use that the fleet does not give is unknown, and not none', () => {
  const quota = quotaSchema.parse({ 'agent-01': {}, 'agent-02': { FiveHour: 'much', SevenDay: -1 }, 'agent-03': null });
  for (const one of Object.values(quota)) assert.deepEqual([one.five_hour, one.seven_day], [undefined, undefined]);
  assert.equal(highestUse(quota), undefined);
  assert.deepEqual(highestUse({ ...quota, ...quotaSchema.parse({ 'agent-04': { FiveHour: 5 } }) }), { fiveHours: 5, week: undefined });
});
