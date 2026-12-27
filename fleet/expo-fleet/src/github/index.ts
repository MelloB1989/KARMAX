import { AppState } from 'react-native';
import { createKeychain, type KeychainOptions } from './keychain';
import { createSignIn, type SignInOptions } from './sign-in';

export type GitHubSignInOptions<Whose extends object> = Omit<SignInOptions<Whose>, 'keychain'> & {
  keychain: KeychainOptions<Whose>;
};

/** One for the whole app, made where the app starts. */
export function createGitHubSignIn<Whose extends object>(options: GitHubSignInOptions<Whose>) {
  const signIn = createSignIn({ ...options, keychain: createKeychain(options.keychain) });
  AppState.addEventListener('change', (status) => {
    if (status === 'background') signIn.leave();
    if (status === 'active') signIn.comeBack();
  });
  return signIn;
}

export type { Attempt, Pair, SignInProblem } from './device-flow';
export type { Account, Lock, Notes } from './keychain';
export type { LockTrouble } from './lock-trouble';
export type { Keeping, SignInPhase, SignInState, TokenRead } from './sign-in';
