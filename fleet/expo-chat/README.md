# @karmax/expo-chat

A chat for people who work with agents: answers that stream in like a page being
written, one quiet line for the work behind them, questions one can answer with a
tap, and proposals that wait for a yes. Native on iOS (Swift) and Android (Kotlin),
and the same picture on the web.

It is a view and nothing else. It knows no server, no company and no person: whoever
uses it brings the items, the theme, the words and the figure.

Expo SDK 57, new architecture, iOS 16.4+, Android 7 (API 24)+.

```tsx
import { useRef, useState } from 'react';
import { AgentChat, type AgentChatRef, type Item } from '@karmax/expo-chat';

const chat = useRef<AgentChatRef>(null);
const [items, setItems] = useState<Item[]>([]);

<AgentChat
  ref={chat}
  items={items}
  presence={{ state: 'idle', figure: 'moon', progress: 0.6 }}
  composer={{ placeholder: 'Ask about this', enabled: true, canStop: false }}
  onSend={({ id, text }) =>
    setItems((now) => [...now, { kind: 'mine', id, text, state: 'sending' }])
  }
/>;
```

`src/types.ts` is the contract, with a comment at everything that is not obvious.

## Rules for the one who uses it

- **Keep the object of an item that did not change.** Items are diffed by `id`; the same
  object costs nothing, an equal new one costs a comparison.
- **Streamed text goes through the ref**, never through props: add
  `{ kind: 'answer', text: '', done: false }`, call `append(id, delta)` for every piece,
  and give the item once more with the whole text and `done: true`. `append(id, text, true)`
  begins the text again.
- **Several people.** `theirs` on a `mine` item puts it on the left on `surface`, for the words of
  somebody else than the reader; `author` is the name above it. The app says whose they are, the
  view never guesses it from the name. Android shows such an item as one's own for now.
- **`onSend` gives the id.** The bubble is already there; put a `mine` item with this id
  into `items`, or it goes away again.
- `resolveLink` turns links into live chips: `{ title, progress, tone }`.
- A named font is one weight. Name every weight you bundle; what is missing is the system's.

## Files

The chat shows files and asks for them; it uploads nothing, fetches nothing and knows no server.

- `composer.canAttach` shows the plus. With `composer.attach` it opens a menu of the platform, and `onAttach({ id })`
  says what was chosen. `onPaste` brings pictures from the clipboard as files of their own; on iOS any file that is copied,
or dropped on the chat.
- `composer.files` are small above the text, each with its `state` and `progress`. While one is not `ready`, send waits
  for it and then goes by itself; one that `failed` holds the message until `onFileRetry` or `onFileRemove`. `onSend`
  names the files that went along. Take them out of `composer.files` then; `ref.setDraft` puts back those still there.
  A message that did not go at all is named with it, `setDraft(text, id)`: its bubble goes away.
  Words put back end the waiting, and a field that is not `enabled` sends nothing.
- `item.files` of a message: pictures (`type` begins with `image/`) are thumbnails, the others cards with name and size.
  The bubble has its height before a picture is there. `onPictures` asks for those that come into sight, once each, and
  `pictures` says where they are on the device; an empty string is one that could not be had.
- `onFile` is a tap on one. `ref.openFile` shows a file that is on the device: on iOS with the system's viewer, which
  can pinch and share; on Android with the app the phone has for it, and without one it is offered for sharing.

Files on Android are built and reviewed, but have not run on a device yet.

## Rules for the ones who draw it

All three draw the same picture. The web version is the reference.

**Native interface.** `items` arrives as `rows: [id, json][]`; the same item is the same
string, so compare strings and parse only what changed. An answer that streams comes as
`patch(id, from, blocks, done)`, at most once per frame: the blocks from `from` on are now
these, and what is before is final. Compare the last block with what is shown and bring in
only what is new; a block that changes its kind is replaced in place. A patch can come
before its row: keep it. There is one markdown parser, `src/markdown.ts`, and it never
lets a half-written marker through.

**Text.** Words are let out at 22 a second, faster when many wait (never more than 0.45 s
behind). A burst, 60 words or more at once, as after a long thought, flows at one even pace
until it is out, also when the answer is `done` meanwhile: 1,600 letters in about two seconds,
longer ones faster, none for longer than four. Each word fades in over 240 ms, from
`accent` to `text`: it arrives in moonlight and settles into the ink (with Reduce Motion all
that is here at once, with only the fade). A line of code or a row of a table is one step.
The end is followed smoothly, never jumped to; whoever scrolled up stays where they are and
gets the "new below" button.

**Sending.** The text leaves the composer and becomes the bubble in one movement
(420 ms, the spring below); what is above makes room in the same time.
"Sending" is said only after 1.2 s.

**Long prompts.** A person's own message keeps its first `promptLines` lines (10; 0 cuts
none) when at least four more would be hidden. It fades out over the last 2.5 lines, by
the words becoming clear, so it is always the bubble's own colour; "Show all" stands below,
inside the bubble. Only the beginning of the text is laid out until somebody opens it.
Copy, share and quote take all of it. Opened, its upper edge stays where it is; folded from
further down, that edge comes into view, and from more than a screen away the page is
exchanged and does not travel. It stays open until the chat goes. On Android messages are not cut yet.

**The end of the list.** The figure stands there, 26 pt, at the left. While the last item is
running work, that line (label and elapsed time) stands beside it, and between two tools
`presence.label`, if the state is `thinking`; that goes with the first words. Otherwise
`presence.label` does, unless it is idle. Work that is over folds to a line of its own.
Between the last thing and the field there are always 24 pt. When it has been idle for 7 s
the figure fades away (0.9 s, its place stays), and is back when something happens.
In an empty chat the figure is 112 pt, above the greeting.

**Code** that runs out at the right fades at that edge while there is more.

**Depth** is a tone: `background`, `surface`, `raised`. No borders around cards, no glow
on anything but the figure and, in an empty chat, the aurora behind it. `done` (green) is there for a moment and goes.

**Under the header** (`insets.top`) and above the composer the text fades out.

### Colours

`themes` has four sets, each light and dark: `rose` (the default), `dusk`, `ember`, `aurora`.
`themes.dusk.theme` goes into the `theme` property as it is, with whatever else is one's
own. `name` and three `swatches` are for a list to choose from. They are plain data in
`@karmax/expo-chat/build/themes`. When the set changes while the chat is there, the host
makes the crossing; the view only takes the new colours, without moving anything.

### Movement

Everything springs with damping 0.82 and has settled when its time is over (web:
`SPRING` in `src/web/motion.ts`; native: damping ratio 0.82, the time as settling time).
Only transform, opacity and clip move. All of it can be interrupted. Only what arrives
while somebody looks moves: a page that is loaded stands. With Reduce Motion things
fade, and nothing travels, rolls, strikes or orbits. Nothing runs while nothing happens.

| What | How |
|:--|:--|
| Sent | after 230 ms a light (`aurora[2]`, 55 %, from the upper left) comes and goes over the bubble once, 480 ms, strongest at 35 % |
| New step | the words roll: old ones up by 70 % of the line and out in 200 ms, new ones from 80 % below in 340 ms. A ring of 2 pt, 5 pt off the figure, violet to blue to aqua, turns once by 370° in 500 ms |
| Work is over | its line folds in from 40 pt right, 12 pt below, 420 ms |
| Long prompt | the bubble grows and shrinks in 460 ms; the arrow turns by 180° |
| Text grows | the figure glides after it: what is left of the way shrinks by e^(−14 t), never more than 28 pt behind |
| Whole answers | one that arrives whole while somebody looks is written like a streamed one; history is not. Until the last word is drawn the figure writes and the button is Stop; Stop, a tap on the page or scrolling up shows the rest at once; Stop also calls `onStop`, only while `canStop` |
| Question | the card rises 28 pt from 97 %, 420 ms; its options follow after 120 ms, 40 ms apart, 340 ms each. The chosen one fills with `added` from the touch point, 480 ms. Answered: the card shrinks to its line in 380 ms while the chosen words travel there in 420 ms, and the tick is drawn |
| Change | rises the same way. From 360 ms the old text is struck through from left to right, 400 ms; from 720 ms the new one is uncovered the same way, 440 ms |
| Card done | the button becomes a `done` pill with a tick, holds until 520 ms, shrinks to a 28 pt circle at the left in 420 ms; the note comes at 740 ms; by 1.7 s the circle is `added` |
| Empty chat | the figure rises 144 pt from 72 %, 700 ms; greeting after 300 ms, starters after 400 ms, 50 ms apart. At the first message it flies to its small place, 480 ms |
| Button | the arrow leaves upwards and shrinks, the square turns in by 90°, 300 ms. Copy rolls to a drawn tick |
| Choices | the word rolls like a step |

**The aurora** stands behind the large figure of an empty chat, as wide as the view: three
ellipses with centre and radii in parts of the greeting area, `aurora[0]` (0.24, 0.46, 0.52,
0.38), `aurora[1]` (0.56, 0.34, 0.56, 0.32), `aurora[2]` (0.80, 0.54, 0.46, 0.36), each
14.5 % · (1 − d²)², in at least 9 stops: together at most 22 %. It fades in over 700 ms and then stands still.

### A keyboard and a mouse (iPad, and the iPad app on a Mac)

Return on a hardware keyboard sends, Shift and Return begin a new line; the glass keyboard is as on
a phone. A mouse that is dragged over a message marks words, two clicks mark one, Cmd+C copies them,
and a right click opens the menu of a long press.

### The figure

A photograph of the moon in calm, not an icon of it. `r` is its radius; colours are
`theme.*.moon`.

| Part | Recipe |
|:--|:--|
| Night | the whole disc; radial from `shine` to `night`, centre (0.35, 0.425) of the box, radius 1.35 r |
| Light | half a circle and half an ellipse, `x = r · cos(angle)` at the equator, always ending exactly in both poles; radial from the middle: `light` until 0.35, 35 % `limb` at 0.8, `limb` at 1 |
| Terminator | that shape 8 times (20 times from 56 pt), the phase shifted from +0.05 to −0.05, with opacities whose sum is a smoothstep. Near new and full the shift shrinks to nothing |
| Relief | from 56 pt only: three ellipses of `relief`, 9 % in the middle, 5.5 % at 0.55, nothing at the edge. Centre and radii in r: (−0.34, −0.30, 0.52, 0.44), (0.28, −0.12, 0.42, 0.50), (−0.10, 0.46, 0.50, 0.26) |
| Colour | `shine`, `limb` and the glow (`halo`) come from `moon.stages` by `progress`, not by the phase it turns through; between two stages they mix in sRGB |
| Broken | a sign goes with the colour: at every size a ring of 1.5 pt in `broken` with two gaps of 50°, centred at −45° and 135°, instead of a rim. A failed message or card has a circled `!` before its words |
| Tone | the light stays white. The last 12 % of the limb and the glow take `waiting` or `broken` |
| Picture | with `theme.moon.picture` (iOS and Android; the web leaves it out) an app gives the moon its own surface: a square picture of the full moon that touches all four sides, of which only the opacity counts, `A`. Every point is `mix(ground, sun, A · (1 − 0.86 · shadow))`, the shadow with the terminator above, twice as wide up to 28 pt and falling to that width at 56 pt, or it looks like a cut; `ground` is 20 % `shine` over `night`, `sun` 45 % `limb` over `light` and then `moon.veil` of `relief`. A tone is a line of 1.5 pt inside the edge. The glow has its 26 % at 0.84 r. No relief of its own, no limb, and the same below 28 pt. All that moves is as without. It is read once, away from the main thread; until it is there no moon is drawn. When it cannot be read, or takes longer than 0.5 s, the moon is the computed one, and a picture that comes later fades in within 0.3 s |
| Below 28 pt, at rest, without a picture | two clean shapes, no falloff; a tone is a ring of 1.5 pt |
| Glow | out to 2 r: 26 % at the disc, 10 % at 1.2 r, 2.5 % at 1.6 r, 0 at 2 r, times its brightness |

| State | Movement |
|:--|:--|
| `idle` | the light drifts between −0.05 and +0.13 rad, 5.2 s each way; brightness 0.42 |
| `thinking` | the terminator goes round, once in 3 s; brightness 0.6 |
| `writing` | stands at 0.72; brightness 0.62, and up with every word that appears |
| `asking` | stands at its phase with the waiting tone; 0.5 |
| `away` | a new moon without glow |
| back to `idle` | one ring, from 1 to 1.7 of its size, 50 % to 0, in 0.9 s |

It only ever turns forward. With Reduce Motion it stands still.

## Working on it

```sh
npm install && npm run typecheck && npm test
npm run test:ios                            # what iOS works out without UIKit; needs swiftc, on Linux too
cd example && npm install && npm run web    # or: npx expo run:ios / run:android
```

`example/` plays a made-up conversation by itself; `&moon=1` gives its moon a picture. `?scene=empty`, `?scene=long` (500
items) and `?scene=away` show one state each.
