/** Why the phone did not open or fill the keychain. */
export type LockTrouble =
  /** The question was closed, or nobody answered it in time. */
  | 'dismissed'
  /** Too many wrong tries: the phone takes none for a while. */
  | 'locked-out'
  /** No finger and no face is set up on the phone. */
  | 'not-enrolled'
  /** The phone has no screen lock at all. */
  | 'no-lock'
  /** The keychain itself failed. */
  | 'broken';

/** The errors of `expo-local-authentication`. */
export function troubleOf(error: string | undefined): LockTrouble {
  switch (error) {
    case 'user_cancel':
    case 'app_cancel':
    case 'system_cancel':
    case 'user_fallback':
    case 'timeout':
      return 'dismissed';
    case 'lockout':
    case 'authentication_failed':
      return 'locked-out';
    case 'not_enrolled':
      return 'not-enrolled';
    case 'passcode_not_set':
      return 'no-lock';
    default:
      return 'broken';
  }
}

/**
 * `expo-secure-store` has no code for what happened, only its English words
 * (`AuthenticationPrompt.kt`, `SecureStoreExceptions.swift`). Words nobody knows
 * are `broken`: that claims nothing about what the person did.
 *
 * Code 5 is Android's own cancel: another window came, or the screen went dark.
 */
export function troubleOfError(error: unknown): LockTrouble {
  const said = error instanceof Error ? error.message : '';
  if (/cancell?ed|timeout|\(code: 5\)|not in the foreground/i.test(said)) return 'dismissed';
  if (/lockout|authentication failed/i.test(said)) return 'locked-out';
  if (/no biometrics/i.test(said)) return 'not-enrolled';
  if (/no device credential/i.test(said)) return 'no-lock';
  return 'broken';
}
