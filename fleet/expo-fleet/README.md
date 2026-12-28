# @karmax/expo-fleet

The client of fleetd for an Expo app. Its native code is small: the checksum of a file, a photo made smaller, and no
HTTP cache for `fetch` (below). Everything else it needs is a peer dependency. It has no colour, no font and no sentence: the app gives them.

| What | For |
| --- | --- |
| `askFleet(url, path, options)` | One request. Resolves for every status; throws `NoAnswer` (`no-network`, `tailscale-off`, `unreachable`) when nothing comes back. |
| `readAddress(typed)` | What a person typed, as the address of a fleet, or `why` it is none. |
| `sessionsSchema`, `foldersSchema`, `boardSchema`, `quotaSchema` | zod schemas of `/v1/chat/sessions`, `/v1/chat/folders`, `/v1/board`, `/v1/quota`. A row that cannot be read is left out, never the whole list. A use that the quota does not give is undefined, never 0. |
| `deskOf`, `leadsOf`, `leadCalled`, `modelOf`, `highestUse` | The order and the words of a list. |
| `sessionItems(options)`, `filtersOf(sessions)` | The sessions as one flat list for a virtualized view: under their workspaces, folded, filtered or searched; and the filters worth showing, with their numbers. |
| `wordsOf`, `hasWords`, `markWords`, `around` | Search without accents and capitals, and the text with what was found marked. |
| `plainWords(markdown)` | What a session said last, for one line of a list. |
| `agentGroups(agents)` | The slots by what they do: working, waiting, free, offline. |
| `readApprovals`, `readApproval`, `decideApproval` | What waits for a yes or no, held open until it changes; and the decision, with the version that was on the screen. |
| `readInbox`, `markRead`, `registerDevice`, `forgetDevice`, `forgetToken`, `readNotifySettings`, `saveNotifySettings`, `openedBy` | One's own notifications, this phone among those that get them, the kinds and quiet hours one wants, and what a tap on a push opens. |
| `useChat({ session: slot, watch: true })` | What an agent's slot does now, read along; the list begins anew with its next task. |
| `useChat`, `ChatLine`, `ItemMaker`, `startChat`, `ownChat`, `giveSubject`, `removeChat` | One chat over the stream, for `@karmax/expo-chat`. `state.thinking` is true while the agent thinks: give the chat `presence={{ state: 'thinking', label: 'Thinks' }}` then. `removeChat` takes a chat that has ended out of the list, where `can` has `remove`. |
| `ChatCache` | The last messages of the chats one has opened, on the device: see [below](#a-chat-is-there-when-it-is-opened). |
| `createGitHubSignIn(options)` | Sign-in with the device flow of a GitHub App, renewal, and the pair of tokens behind a face or a passcode. |
| `<SessionRow>`, `<GroupHead>`, `<FilterRow>` | The pieces of that list. The app brings the list view itself. |
| `<SessionList>`, `<AgentList>`, `<AgentRow>` | Lead sessions and agents. They need a `<FleetThemeProvider>` above them. |
| `<SlideToConfirm>` | Slide to say yes; a button for VoiceOver, TalkBack and Switch Control, a named action for Voice Control, and nothing for a key of full keyboard access. The app draws the knob. |

## A chat is there when it is opened

With a cache, a chat one had open before is on the screen in the first frame, and only what was said since is fetched.
The app brings the store (MMKV fits as it is) and says whose messages they are:

```tsx
export const chats = new ChatCache({ get, set, remove, keys });
chats.use({ address, login }); // signed in. Another login or address removes what is there
chats.use(undefined); // signed out: all of it is removed

const chat = useChat({ …, cache: chats });
<AgentChat hasOlder={chat.state.older} onOlder={chat.older} … />;
await removeChat(ask, session, chats); // from the list, and from the device
```

- Call `use(undefined)` only once it is known that nobody is signed in. Until the first `use` the cache is empty and
  leaves the store alone. While it is not known who looks, `rest()` hides all of it and loses nothing; `use` ends that.
- A chat opens with its last 40 messages, asked for alone. What is older is fetched a little at a time while nobody
  scrolls, types or waits for an answer, and goes to the store, not into the list; `older` reads it from there, page by
  page. Leaving the chat stops it, and it goes on the next time. Call `chat.hold()` from `onDraft`.
- `settled` is a promise of the end of the screen's own movement: until then nothing that was fetched is read or shown.
- Kept are 2 MB of a session, 10 MB of all and 40 sessions; the one not used for longest goes first. A session is in
  pieces of 30 messages or 32 KB, and an end of 60 messages or 64 KB. Each sign-in has names of its own in the store. Not kept: what is half written, an open question, a
  message the server has not confirmed.
- When the server answers 403 or 404 for a chat, nothing of it is shown any more; it is asked again, and its
  messages go when that is still refused a minute later. While the cache rests they stay. They also go with `chats.keepOnly(ids)` when they are missing in
  two whole lists of sessions, one after the other. Do not give it a filtered list.
- `chat.state.settings`, the model and the effort, is kept with the messages: a line that shows them
  is there in the first frame. `chat.state.session` comes from the server.
- What a watched agent says stays in memory and is never written to the store.
- A session that was cleared, or has another transcript, begins anew; what was shown stays until the new one is read.
- An older fleetd has no page of the last messages: the first time all of them are read, the end is shown, and the rest
  goes to the store as far as there is room.

## Files

`FleetFiles` has the files of one person at one fleet. It belongs to the app, not to a screen, so uploads go on:

```tsx
const files = new FleetFiles({ whose, ask, device: phoneFiles(whose), store: { get, set, remove, keys }, newId });
const tray = files.tray(nameOfTheField);
const { files: drafts, pictures } = useFiles(tray, files.shelf);
tray.serve(session, await files.offer()); // '' for a chat that is not there yet; no offer, no button
tray.add(picked);                          // what a picker gave
const sent = tray.take(id, text, ids);     // they leave the field, for `send(id, text, seen, sent)`
tray.sent(id, 'arrived');                  // or 'back' to the field, or 'failed' and sent `again(id)`
for (const { id, text, files, at } of await tray.settle(idsInTheChat)) unsent(id, text, files, at); // `unsent` of useChat
files.close();                             // somebody else is there now: their own `whose`, another FleetFiles
files.clearShelf();                        // one may not read any more: what came with messages goes, one's own stays
files.clearDrafts();                       // one's own that have not arrived go
files.clear();                             // signed out: both
```

- A photo is made smaller (2,400 on its longer side, JPEG), and loses what the camera wrote into it, the place among it.
  One chosen as a file (`asIs`) stays as it is, but for the place, which no picture takes along: JPEG, PNG, WebP, GIF,
  TIFF and what is built like it, HEIC and AVIF, with every image in them, and films (MOV, MP4). A track beside a film that follows the camera's way,
  as action cameras write one, and other kinds of files go as they are. No file is ever in memory as a whole.
- The bytes go to the store with the signed address the fleet gives. A lost network, a store that is away and a link
  that ended are tried again by themselves, then the file says what is wrong. Nothing is uploaded twice: after a
  restart the server is asked first whether it has the file, and whether a message that was on its way arrived
  (`tray.settle`, whenever a chat is open and connected and `tray.unsettled` is not empty). Nothing is sent by itself
  after a restart: a message that did not arrive stands in its chat as failed. At the person's press it goes with what
  `again(id)` gives and the id it had, never a new one: the server may be at it still. While nobody can say whether
  it arrived, it stays in `tray.unsettled`.
- A file is tied to its chat, and for a watched agent to its task (`serve(slot, offer, task)`). For another one it is
  uploaded again. A message that failed goes only to the task it was written for (`tray.taskOf(id)`): `again` says
  `'moved'` when that is over, and `sent(id, 'back')` puts its files back at the field.
- `canCarryFiles()` is false in a build from before this, which an update over the air may reach.

`expo-file-system` is needed for it. The app brings its pickers and their permissions.

## Messages that wait

Several people can write to one session. What waits for it is `state.queue`, everybody's, in the order in which it
goes in ([docs/FLEET-CHAT-API.md](../../docs/FLEET-CHAT-API.md), "Messages that wait"). `ItemMaker` puts it after the
chat's messages, with who wrote it; one that is `expired`, `refused` or `unsure` is shown as failed.

- Say `why` one waits, and `place`. With `holds` it waits for that person's message, which stands in the input box. A state or a reason that you do not know is a newer server's: show it plainly.
- `takeBack(id)` takes back one's own (`mine`) while it is `waiting`, and puts away one that did not go.
  `'closed'`: it is on its way in already.
  No further try of it is made then: `send`, if it is still at it, answers `taken-back`, or `lost` when nobody knows.
  `taken-back` also comes when it was taken back on another phone. It leaves the list then, and to go it needs a new id.
- `takeOut(id)` takes one with `out` out of the session's input box, where it stands unsent and holds up the others: the
  writer's own, or for an admin another's. Refused, `text` says why; show that, and the terminal is the way then.
  With `no_out` in place of `out` it cannot be now: show that reason, and no button.
- One that is `unsure` may have arrived. Do not offer to send it again with one press: its writer has to look first.
- `state.answered` is the last question that was answered, `by` whom, and the `answer` in short, when that is known.

## No answer stays in the HTTP cache

Expo's `fetch` keeps answers in a cache of the whole app and does not honour `cache: 'no-store'`. With this package in
the build it has none, for every request of the app, and what older builds left is thrown away.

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
