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
- **`onSend` gives the id.** The bubble is already there; put a `mine` item with this id
  into `items`, or it goes away again.
- `resolveLink` turns links into live chips: `{ title, progress, tone }`.
- A named font is one weight. Name every weight you bundle; what is missing is the system's.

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
behind), each fading in over 240 ms, from `accent` to `text`: it arrives in moonlight and
settles into the ink (with Reduce Motion only the fade). A line of code or a row of a table is one step. The
end is followed smoothly, never jumped to; whoever scrolled up stays where they are and
gets the "new below" button.

**Sending.** The text leaves the composer and becomes the bubble in one movement
(420 ms, `cubic-bezier(0.2, 0.9, 0.25, 1)`); what is above makes room in the same time.
"Sending" is said only after 1.2 s.

**The end of the list.** The figure stands there, 26 pt, at the left. While the last item is
running work, that line (label and elapsed time) stands beside it; otherwise
`presence.label` does, unless it is idle. Work that is over folds to a line of its own.
Between the last thing and the field there are always 24 pt. When it has been idle for 7 s
the figure fades away (0.9 s, its place stays), and is back when something happens.
In an empty chat the figure is 112 pt, above the greeting.

**Code** that runs out at the right fades at that edge while there is more.

**Depth** is a tone: `background`, `surface`, `raised`. No borders around cards, no glow
on anything but the figure and, in an empty chat, the aurora behind it. `done` (green) is there for a moment and goes.

**Under the header** (`insets.top`) and above the composer the text fades out.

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
| Tone | the light stays white. The last 12 % of the limb and the glow take `waiting` or `broken` |
| Below 28 pt, at rest | two clean shapes, no falloff; a tone is a ring of 1.5 pt |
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
cd example && npm install && npm run web    # or: npx expo run:ios / run:android
```

`example/` plays a made-up conversation by itself. `?scene=empty`, `?scene=long` (500
items) and `?scene=away` show one state each.
