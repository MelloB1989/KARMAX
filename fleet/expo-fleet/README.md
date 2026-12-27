# @karmax/expo-fleet

The client of fleetd for an Expo app. No native code of its own: everything it needs is a peer dependency. It has no
colour, no font and no sentence: the app gives them.

| What | For |
| --- | --- |
| `askFleet(url, path, options)` | One request. Resolves for every status; throws `NoAnswer` (`no-network`, `tailscale-off`, `unreachable`) when nothing comes back. |
| `readAddress(typed)` | What a person typed, as the address of a fleet, or `why` it is none. |
| `sessionsSchema`, `foldersSchema`, `boardSchema`, `quotaSchema` | zod schemas of `/v1/chat/sessions`, `/v1/chat/folders`, `/v1/board`, `/v1/quota`. A row that cannot be read is left out, never the whole list. |
| `deskOf`, `leadsOf`, `leadCalled`, `modelOf`, `highestUse` | The order and the words of a list. |
| `sessionItems(options)`, `filtersOf(sessions)` | The sessions as one flat list for a virtualized view: under their workspaces, folded, filtered or searched; and the filters worth showing, with their numbers. |
| `wordsOf`, `hasWords`, `markWords`, `around` | Search without accents and capitals, and the text with what was found marked. |
| `plainWords(markdown)` | What a session said last, for one line of a list. |
| `agentGroups(agents)` | The slots by what they do: working, waiting, free, offline. |
| `readApprovals`, `readApproval`, `decideApproval` | What waits for a yes or no, held open until it changes; and the decision, with the version that was on the screen. |
| `readInbox`, `markRead`, `registerDevice`, `forgetDevice`, `readNotifySettings`, `saveNotifySettings`, `openedBy` | One's own notifications, this phone among those that get them, the kinds and quiet hours one wants, and what a tap on a push opens. |
| `useChat({ session: slot, watch: true })` | What an agent's slot does now, read along; the list begins anew with its next task. |
| `useChat`, `ChatLine`, `ItemMaker`, `startChat`, `ownChat`, `giveSubject`, `removeChat` | One chat over the stream, for `@karmax/expo-chat`. `state.thinking` is true while the agent thinks: give the chat `presence={{ state: 'thinking', label: 'Thinks' }}` then. `removeChat` takes a chat that has ended out of the list, where `can` has `remove`. |
| `createGitHubSignIn(options)` | Sign-in with the device flow of a GitHub App, renewal, and the pair of tokens behind a face or a passcode. |
| `<SessionRow>`, `<GroupHead>`, `<FilterRow>` | The pieces of that list. The app brings the list view itself. |
| `<SessionList>`, `<AgentList>`, `<AgentRow>` | Lead sessions and agents. They need a `<FleetThemeProvider>` above them. |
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
    'not-kept': 'The sign-in waited too long. Sign in again.',
  },
});
```

`github.useStore()` is what screens read; it never holds a token. For one write, `github.inTurn(github.readToken)` asks for
a face and renews a pair that is near its end. A phone without any lock keeps nothing: the token is in memory until the
first write is done or the app is left; call `signOut` after that write.

After the yes on GitHub the phone has to take the pair. Where Android will show its own question for that, or where no
finger or face is set up, `signIn.phase` is `keep` and `signIn.keeping` says what comes (`lock`, `asks`) and why the last
try failed (`trouble`: `dismissed`, `locked-out`, `not-enrolled`, `no-lock`, `broken`). The screen says so and calls
`github.save()`, as often as it takes: GitHub is not asked again. The pair waits in memory only, for five minutes, two of
them in the background; call `github.letGo()` when the screen is left. `accept` may name its refusal (`refusal`), so that
the screen can offer the right help.

## Work on it

```sh
npm install && (cd ../expo-chat && npm install && npm run build)
npm run typecheck && npm test
npm pack
```
