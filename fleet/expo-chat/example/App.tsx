import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useBundledFonts } from './fonts';
import { Linking, StatusBar, StyleSheet, useColorScheme, View } from 'react-native';
import {
  AgentChat,
  mergeTheme,
  themes,
  type AgentChatRef,
  type Choice,
  type Item,
  type LinkResolver,
  type Presence,
  type ThemeInput,
  type ComposerFile,
  type ThemeName,
} from '@karmax/expo-chat';
import { atField, pictureOf, withFiles } from './files';
import { ANSWER, asked, BURST, card, long, opening, paste, pasted, question, steps } from './script';

/**
 * Plays a made-up conversation by itself, once. `?scene=` (or agentchat://?scene=)
 * shows one state instead: empty, long, away, keyboard (the field is open, a text is in
 * it, and a message goes up), choices (the field has its lower row), question or card
 * (it comes after two seconds, and waits for a finger), buttons (all the small ones: what
 * a tap told the app is said below), burst (tools, four seconds of silence, and the whole
 * answer at once), pasted (prompts of 200 kB; a long text is in the field, to be sent),
 * files (pictures and files in messages and at the field, with a made-up upload),
 * colours (500 items, and every two seconds another set of colours: scroll, and nothing
 * may move). `&lines=` is `promptLines` (0 shows every prompt whole), `&look=` the set,
 * `&moon=1` a moon with a picture for its surface (made up, too).
 */
export default function App() {
  const ready = useBundledFonts();
  const chat = useRef<AgentChatRef>(null);
  const [scene, setScene] = useState<string>();
  const [lines, setLines] = useState<number>();
  const [items, setItems] = useState<Item[]>([]);
  const [state, setState] = useState<Presence['state']>('idle');
  const [choices, setChoices] = useState(CHOICES);
  const [look, setLook] = useState(0);
  const [own, setOwn] = useState(false);
  const [files, setFiles] = useState<ComposerFile[]>([]);
  const [pictures, setPictures] = useState<Record<string, string>>({});
  const theme = useMemo(
    () => ({ ...LOOKS[look % LOOKS.length]!, ...(own ? { moon: { picture: MOON } } : {}) }),
    [look, own],
  );
  const system = useColorScheme() !== 'light';
  const dark = theme.scheme ? theme.scheme === 'dark' : system;
  // The answer that is being written, and what there is of it.
  const running = useRef({ n: 0, text: '' });

  useEffect(() => {
    void Linking.getInitialURL().then((url) => {
      const given = (name: string) => new RegExp(`[?&]${name}=(\\w+)`).exec(url ?? '')?.[1];
      setLines(given('lines') ? Number(given('lines')) : undefined);
      setLook(Number(given('look')) || 0);
      setOwn(given('moon') === '1');
      setScene(given('scene') ?? 'play');
    });
  }, []);

  const put = useCallback(
    (item: Item) =>
      setItems((now) =>
        now.some(({ id }) => id === item.id)
          ? now.map((old) => (old.id === item.id ? item : old))
          : [...now, item],
      ),
    [],
  );

  const answer = useCallback(
    async (n: number, wanted: () => boolean) => {
      running.current = { n, text: '' };
      const alive = () => wanted() && running.current.n === n;
      setState('thinking');
      const since = Date.now();
      for (let i = 0; i <= steps.length && alive(); i++) {
        await wait(i === 0 ? 700 : 1500);
        if (!alive()) return;
        put({
          kind: 'work',
          id: `w${n}`,
          since,
          ...(i === steps.length ? { seconds: Math.round((Date.now() - since) / 1000) } : {}),
          steps: steps
            .slice(0, i + 1)
            .map((step, at) => ({ ...step, state: at < i ? 'done' : 'running' })),
        });
      }
      if (!alive()) return;
      setState('writing');
      put({ kind: 'answer', id: `a${n}`, text: '', done: false });
      // As a model writes: a few words at a time, with a breath now and then.
      for (const piece of ANSWER.match(/\S+\s*/g) ?? []) {
        await wait(piece.endsWith('\n\n') ? 160 : 26 + ((piece.length * 13) % 40));
        if (!alive()) return;
        running.current.text += piece;
        chat.current?.append(`a${n}`, piece);
      }
      put({ kind: 'answer', id: `a${n}`, text: ANSWER, done: true, at: Date.now() });
      setState('idle');
    },
    [put],
  );

  useEffect(() => {
    if (!scene) return;
    let on = true;
    const alive = () => on;
    if (scene === 'empty') return;
    if (scene === 'long') return setItems(long);
    if (scene === 'files') {
      setItems(withFiles);
      return setFiles(atField);
    }
    if (scene === 'pasted') {
      setItems(pasted);
      const later = setTimeout(() => chat.current?.setDraft(paste), 1000);
      return () => clearTimeout(later);
    }
    if (scene === 'colours') {
      setItems(long);
      const next = setInterval(() => setLook((now) => now + 1), 2000);
      return () => clearInterval(next);
    }
    setItems(opening);
    if (scene === 'away') {
      put({ kind: 'notice', id: 'n1', text: 'The line is cut. What you write is kept.', tone: 'broken', action: { id: 'again', label: 'Try again' } });
      return setState('away');
    }
    if (scene === 'choices') return;
    if (scene === 'buttons') {
      put({ kind: 'answer', id: 'b1', text: BUTTONS, done: true, at: Date.now() });
      put({ kind: 'mine', id: 'b2', text: 'And the other files?', at: Date.now(), state: 'failed' });
      return put({ kind: 'notice', id: 'b3', text: 'The line is cut.', tone: 'broken', action: { id: 'again', label: 'Connect again' } });
    }
    if (scene === 'question' || scene === 'card') {
      void wait(2000).then(() => {
        if (!on) return;
        put(scene === 'card' ? card : question);
        setState(scene === 'card' ? 'idle' : 'asking');
      });
      return () => {
        on = false;
      };
    }
    if (scene === 'keyboard') {
      void (async () => {
        await wait(1500);
        if (!on) return;
        chat.current?.focus();
        await wait(1500);
        if (!on) return;
        put({ kind: 'mine', id: 'm2', text: asked, at: Date.now(), state: 'sent' });
        await wait(1500);
        if (on) chat.current?.setDraft('And what would you do next?');
      })();
      return () => {
        on = false;
      };
    }
    if (scene === 'burst') {
      void (async () => {
        await wait(1500);
        if (!on) return;
        put({ kind: 'mine', id: 'm2', text: asked, at: Date.now(), state: 'sent' });
        setState('thinking');
        const since = Date.now();
        const work = (n: number, state: 'running' | 'done'): Item => ({
          kind: 'work', id: 'w2', since,
          steps: steps.slice(0, n).map((step, at) => ({ ...step, state: at < n - 1 ? 'done' : state })),
        });
        for (let n = 1; n <= steps.length; n++) {
          await wait(600);
          if (on) put(work(n, 'running'));
        }
        await wait(600);
        if (on) put(work(steps.length, 'done'));
        await wait(4000);
        if (!on) return;
        put({ ...work(steps.length, 'done'), seconds: Math.round((Date.now() - since) / 1000) } as Item);
        put({ kind: 'answer', id: 'a2', text: '', done: false });
        chat.current?.append('a2', BURST.slice(0, -110));
        await wait(100);
        if (!on) return;
        put({ kind: 'answer', id: 'a2', text: BURST, done: true, at: Date.now() });
        setState('idle');
      })();
      return () => {
        on = false;
      };
    }
    void (async () => {
      await wait(1500);
      if (!on) return;
      put({ kind: 'mine', id: 'm2', text: asked, at: Date.now(), state: 'sent' });
      await answer(2, alive);
      await wait(900);
      if (!on) return;
      put(question);
      setState('asking');
      await wait(2500);
      if (!on) return;
      put({ ...question, answered: [{ choices: ['Ask each time'] }] } as Item);
      setState('thinking');
      await wait(1600);
      if (!on) return;
      put(card);
      setState('idle');
    })();
    return () => {
      on = false;
    };
  }, [answer, put, scene]);

  const told = (what: string) =>
    put({ kind: 'notice', id: `told ${what}`, text: `Told: ${what}`, tone: 'plain' } as Item);

  // The made-up upload.
  const going = files.some(({ state: at }) => at === 'uploading');
  useEffect(() => {
    if (!going) return;
    const timer = setInterval(
      () =>
        setFiles((now) =>
          now.map((one) => {
            if (one.state !== 'uploading') return one;
            const progress = (one.progress ?? 0) + 0.05;
            return progress >= 1 ? { ...one, state: 'ready', progress: undefined } : { ...one, progress };
          }),
        ),
      250,
    );
    return () => clearInterval(timer);
  }, [going]);

  if (!ready || !scene) return null;
  return (
    <View style={[styles.all, { backgroundColor: mergeTheme(theme)[dark ? 'dark' : 'light'].background }]}>
      <StatusBar barStyle={dark ? 'light-content' : 'dark-content'} />
      <AgentChat
        ref={chat}
        items={items}
        theme={theme}
        promptLines={lines}
        presence={{ state, figure: 'moon', progress: 0.62, ...(state === 'thinking' ? { label: 'Thinks' } : {}) }}
        greeting="What about the import?"
        starters={[
          { text: 'Why does it wait?' },
          { text: 'Which files are wrong?' },
          { text: 'What would you do next?' },
        ]}
        composer={{
          placeholder: 'Ask about this',
          enabled: true,
          canStop: state === 'thinking' || state === 'writing',
          ...(scene === 'choices' ? { choices, canAttach: true } : {}),
          ...(scene === 'files' ? { canAttach: true, attach: ATTACH, files } : {}),
        }}
        onChoice={({ id, value }) =>
          setChoices((now) => now.map((choice) => (choice.id === id ? { ...choice, value } : choice)))
        }
        insets={{ top: 60, bottom: 24 }}
        resolveLink={resolveLink}
        pictures={pictures}
        onPictures={({ files: ids }) =>
          void wait(700).then(() => setPictures((now) => ({ ...now, ...Object.fromEntries(ids.map((id) => [id, pictureOf(id)])) })))
        }
        onFile={({ file }) => {
          const uri = pictures[file] || files.find(({ id }) => id === file)?.uri;
          if (uri) chat.current?.openFile({ uri, name: 'Photo.bmp', file, type: 'image/bmp' });
        }}
        onFileRemove={({ file }) => setFiles((now) => now.filter(({ id }) => id !== file))}
        onFileRetry={({ file }) => setFiles((now) => now.map((one) => (one.id === file ? { ...one, state: 'uploading', progress: 0, note: undefined } : one)))}
        onPaste={({ files: pasted }) =>
          setFiles((now) => [...now, ...pasted.map((one, n): ComposerFile => ({ ...one, id: `v${now.length + n}`, state: 'uploading', progress: 0 }))])
        }
        onSend={({ id, text, files: ids }) => {
          const sent = files.filter((one) => ids?.includes(one.id));
          setFiles((now) => now.filter((one) => !ids?.includes(one.id)));
          put({ kind: 'mine', id, text, at: Date.now(), state: 'sent', ...(sent.length ? { files: sent } : {}) });
          void answer(Date.now(), () => true);
        }}
        onStop={() => {
          const { text } = running.current;
          running.current = { n: 0, text: '' };
          setItems((now) =>
            now.map((item) =>
              item.kind === 'answer' && !item.done
                ? { ...item, text, done: true }
                : item.kind === 'work' && item.seconds === undefined
                  ? { ...item, seconds: 1 }
                  : item,
            ),
          );
          setState('idle');
        }}
        onAttach={({ id }) =>
          scene === 'files'
            ? setFiles((now) => [...now, { ...atField[id === 'file' ? 2 : 1]!, id: `n${Date.now()}`, state: 'uploading', progress: 0, note: undefined }])
            : put({ kind: 'notice', id: 'attach', text: 'Here one would choose a file.', tone: 'plain' } as Item)}
        onAnswer={({ answers }) => {
          put({ ...question, answered: answers } as Item);
          setState('idle');
        }}
        onAction={({ item, action }) => {
          if (item === card.id && action === 'send')
            put({ ...card, state: 'done', note: 'Sent in your name.' } as Item);
          else told(`${action} of ${item}`);
        }}
        onRetry={({ id }) => {
          put({ kind: 'mine', id, text: 'And the other files?', at: Date.now(), state: 'sent' });
          told(`retry of ${id}`);
        }}
        onLink={({ url }) => told(`link ${url}`)}
      />
    </View>
  );
}

const ATTACH = [
  { id: 'photos', label: 'Photo library', icon: 'photos' as const },
  { id: 'camera', label: 'Camera', icon: 'camera' as const },
  { id: 'file', label: 'File', icon: 'file' as const },
];

const BUTTONS = 'It touches [Import](example:import).\n\n```ts\nconst date = parse(row.date);\n```\n';

const CHOICES: Choice[] = [
  {
    id: 'mind',
    label: 'Who answers',
    value: 'quick',
    options: [
      { id: 'quick', label: 'Quick', note: 'For most questions' },
      { id: 'deep', label: 'Deep', note: 'Takes its time' },
    ],
  },
  {
    id: 'effort',
    label: 'How hard it thinks',
    value: 'normal',
    options: [
      { id: 'low', label: 'Low' },
      { id: 'normal', label: 'Normal' },
      { id: 'high', label: 'High' },
    ],
  },
];

const THEME: ThemeInput = {
  font: {
    regular: 'Geist-Regular',
    medium: 'Geist-Medium',
    semibold: 'Geist-SemiBold',
    italic: 'Geist-Italic',
    display: 'Geist-Medium',
    mono: 'GeistMono-Regular',
  },
};

const MOON = require('./assets/moon.png') as number;

/** What `?scene=colours` goes through; the first is the example's own. */
const LOOKS: ThemeInput[] = [
  THEME,
  ...(['dusk', 'ember', 'aurora'] as ThemeName[]).map((name) => ({ ...THEME, ...themes[name].theme })),
  { ...THEME, scheme: 'light' },
  { ...THEME, scheme: 'dark' },
];

const wait = (ms: number) => new Promise((done) => setTimeout(done, ms));

const resolveLink: LinkResolver = (href, text) =>
  href.startsWith('example:') ? { title: text, progress: 0.6, tone: 'waiting' } : undefined;

const styles = StyleSheet.create({ all: { flex: 1 } });
