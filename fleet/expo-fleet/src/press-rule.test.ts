import assert from 'node:assert/strict';
import { test } from 'node:test';
import { mayConfirm } from './press-rule';

const none = { voiceOver: false, switchControl: false, keyboard: false };

test('a press alone confirms nothing, with a keyboard or without', () => {
  assert.equal(mayConfirm(none, 'press'), false);
  assert.equal(mayConfirm({ ...none, keyboard: true }, 'press'), false);
});
test('VoiceOver and Switch Control confirm with a press, also with a keyboard', () => {
  assert.equal(mayConfirm({ ...none, voiceOver: true, keyboard: true }, 'press'), true);
  assert.equal(mayConfirm({ ...none, switchControl: true, keyboard: true }, 'press'), true);
});
test('the named action is for Voice Control, and never for a keyboard', () => {
  assert.equal(mayConfirm(none, 'action'), true);
  assert.equal(mayConfirm({ ...none, keyboard: true }, 'action'), false);
});
