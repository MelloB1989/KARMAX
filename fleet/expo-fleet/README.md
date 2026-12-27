# @karmax/expo-fleet

The client of fleetd for an Expo app. No native code of its own: everything it needs is a peer dependency. It has no
colour, no font and no sentence: the app gives them.

| What | For |
| --- | --- |
| `askFleet(url, path, options)` | One request. Resolves for every status; throws `NoAnswer` (`no-network`, `tailscale-off`, `unreachable`) when nothing comes back. |
| `readAddress(typed)` | What a person typed, as the address of a fleet, or `why` it is none. |
| `sessionsSchema`, `foldersSchema`, `boardSchema`, `quotaSchema` | zod schemas of `/v1/chat/sessions`, `/v1/chat/folders`, `/v1/board`, `/v1/quota`. A row that cannot be read is left out, never the whole list. |
| `deskOf`, `leadsOf`, `leadCalled`, `modelOf`, `highestUse` | The order and the words of a list. |
| `plainWords(markdown)` | What a session said last, for one line of a list. |
| `useChat`, `ChatLine`, `ItemMaker`, `startChat`, `ownChat`, `giveSubject` | One chat over the stream, for `@karmax/expo-chat`. |
| `createGitHubSignIn(options)` | Sign-in with the device flow of a GitHub App, renewal, and the pair of tokens behind a face or a passcode. |
| `<SessionList>`, `<AgentList>` | Lead sessions and agents. They need a `<FleetThemeProvider>` above them. |
| `<SlideToConfirm>` | Slide to say yes; a plain button for a screen reader. The app draws the knob. |

## Signing in to GitHub

```ts
export const github = createGitHubSignIn<{ login: string }>({
  clientId: () => process.env.EXPO_PUBLIC_GITHUB_CLIENT_ID,
  keychain: { name: 'github', prompt: 'Confirm that it is you', notes, readWhose },
  accept: async (pair) => ({ ok: true, whose: { login: await loginOf(pair.access) } }),
  leastLeftMs: 5 * 60_000,
  words: {
    failed: 'GitHub does not answer. Try again.',
    'not-allowed': 'This app may not sign in with a code.',
    denied: 'You said no on GitHub.',
    expired: 'The code has ended. Start again.',
    'no-client': 'This build cannot sign in.',
    'not-kept': 'The phone could not keep the sign-in.',
  },
});
```

`github.useStore()` is what screens read; it never holds a token. For one write, `github.inTurn(github.readToken)` asks for
a face and renews a pair that is near its end. A phone without any lock keeps nothing: the token is in memory until the
first write is done or the app is left; call `signOut` after that write.

## Work on it

```sh
npm install && (cd ../expo-chat && npm install && npm run build)
npm run typecheck && npm test
npm pack
```
