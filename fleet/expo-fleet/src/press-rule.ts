export type Ways = { voiceOver: boolean; switchControl: boolean; keyboard: boolean };

/**
 * Whether something that is slid may be confirmed without a slide. iOS does not say who pressed:
 * full keyboard access presses with one Space, just as VoiceOver does with a double tap. So a press
 * counts only while VoiceOver or Switch Control runs, whose people cannot slide. Voice Control
 * does not tell that it runs. It has the named action ("Show actions"), which full keyboard access
 * could reach too, so that one counts only where no keyboard is connected; with one it can drag.
 */
export function mayConfirm(ways: Ways, how: 'press' | 'action'): boolean {
  return ways.voiceOver || ways.switchControl || (how === 'action' && !ways.keyboard);
}
