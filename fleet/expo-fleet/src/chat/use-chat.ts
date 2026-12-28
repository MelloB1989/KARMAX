import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChatCache } from './cache';
import { ChatLine, keptState, unsentEntry } from './line';
import type { Started } from './start';
import type { Ask, ChatState, Effort, Entry, FleetAnswer, FleetFile, OpenStream, Outcome } from './types';

const NOTHING: ChatState = { connection: 'live', loaded: true, status: 'idle', entries: [] };
const LOADING: ChatState = { ...NOTHING, connection: 'connecting', loaded: false };

export type ChatOptions = {
  /** Without one the chat is empty, and the first message starts it. */
  session?: string;
  /** `session` is the name of an agent's slot: what it does now is shown. */
  watch?: boolean;
  /** Makes the session of the first message. */
  start: (id: string, text: string, files?: FleetFile[]) => Promise<Started>;
  ask: Ask;
  open: OpenStream;
  ids: boolean;
  onText: (entry: string, text: string, anew: boolean) => void;
  /** With it a chat one had open is there in the first frame, and only what is new is fetched. */
  cache?: ChatCache;
  /**
   * Until then nothing that is fetched is read or shown: give the end of the screen's own
   * movement. What the cache has is there at once.
   */
  settled?: Promise<unknown>;
};

/** One chat on a screen: opens with it, closes with it, and starts it when need be. */
export function useChat(options: ChatOptions) {
  const [started, setStarted] = useState<string>();
  const session = options.session ?? started;
  const { ids, watch, cache } = options;
  const kept = useMemo(() => {
    const found = session === undefined ? undefined : cache?.place(session, watch).read();
    return found && session !== undefined ? keptState(found, session) : undefined;
  }, [cache, session, watch]);
  const [state, setState] = useState<ChatState>(kept ?? (session ? LOADING : NOTHING));
  const [shown, setShown] = useState(session);
  const line = useRef<ChatLine>(undefined);
  const said = useRef<Entry[]>([]);
  // While the first message begins the chat, the next ones wait: each would begin another one.
  const begun = useRef<{ done: Promise<void>; end: () => void }>(undefined);
  const waiting = useRef(new Set<string>());
  /** The chat that began here, before its line is there; and whether the screen is gone. */
  const reached = useRef<string>(undefined);
  const left = useRef(false);
  const latest = useRef(options);
  useEffect(() => {
    latest.current = options;
  });

  const goOn = useCallback(() => {
    const { end } = begun.current ?? {};
    begun.current = undefined;
    end?.();
  }, []);
  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
      // No line will come any more. While the chat still begins, they wait for that.
      if (reached.current !== undefined) goOn();
    };
  }, [goOn]);

  useEffect(() => {
    if (!session) return;
    const now = new ChatLine({
      session,
      watch,
      ids,
      // Those that wait are said to it in a moment.
      said: said.current.filter(({ id }) => !waiting.current.has(id)),
      cache,
      settled: latest.current.settled,
      ask: (path, more) => latest.current.ask(path, more),
      open: (path, more) => latest.current.open(path, more),
      onChange: setState,
      onText: (...text) => latest.current.onText(...text),
    });
    said.current = [];
    line.current = now;
    setState(now.state);
    setShown(session);
    now.start();
    goOn();
    return () => {
      line.current = undefined;
      now.stop();
    };
  }, [session, ids, watch, cache, goOn]);

  /** `seen` is what a watched agent was at when one pressed; without it, what it is at now. */
  const send = useCallback(async (id: string, text: string, seen?: string, files?: FleetFile[]): Promise<Outcome> => {
    const at = Date.now();
    const show = (sent: Entry['sent']) => {
      const entry: Entry = { id, role: 'user', text, at, done: true, sent, ...(files?.length ? { files } : {}) };
      const there = said.current.some((old) => old.id === id);
      said.current = there ? said.current.map((old) => (old.id === id ? entry : old)) : [...said.current, entry];
      setState((now) => ({ ...now, entries: said.current }));
    };
    // The one before it may have failed, and another one begins the chat: then it waits for that.
    while (!line.current && begun.current) {
      waiting.current.add(id);
      show('sending');
      await begun.current.done;
      waiting.current.delete(id);
    }
    if (line.current) return line.current.send(id, text, seen, files);
    const { session: there = reached.current, watch, ids, ask, open } = latest.current;
    if (there !== undefined) {
      // The chat is there and nobody looks at it now: what was sent still goes, and to no second chat.
      const away = new ChatLine({ session: there, watch, ids, ask, open, onChange: () => {}, onText: () => {} });
      return away.send(id, text, seen, files);
    }
    let end!: () => void;
    const done = new Promise<void>((go) => (end = go));
    begun.current = { done, end };
    show('sending');
    const outcome = await latest.current.start(id, text, files);
    if (!outcome.ok) {
      show('failed');
      goOn();
      return outcome;
    }
    const { id: chat, warning } = outcome.session;
    // The session is there and the message is not: it stands in it as one that failed. Else it
    // is in, and the line finds it again in what the server has.
    if (warning) show('failed');
    reached.current = chat;
    setStarted(chat);
    // Those that wait go on with the line of the chat, if there will be one.
    if (left.current) goOn();
    return warning ? { ok: false, why: 'server', text: warning } : { ok: true };
  }, [goOn]);

  const answer = useCallback(
    async (question: string, answers: FleetAnswer[]): Promise<Outcome> =>
      line.current?.answer(question, answers) ?? { ok: false, why: 'closed' },
    [],
  );
  const choose = useCallback(
    async (change: { model?: string; effort?: Effort }): Promise<Outcome> =>
      line.current?.choose(change) ?? { ok: false, why: 'closed' },
    [],
  );
  const takeBack = useCallback(
    async (id: string): Promise<Outcome> => line.current?.takeBack(id) ?? { ok: false, why: 'closed' },
    [],
  );
  const takeOut = useCallback(
    async (id: string): Promise<Outcome> => line.current?.takeOut(id) ?? { ok: false, why: 'closed' },
    [],
  );
  const drop = useCallback((id: string) => {
    if (line.current) return line.current.drop(id);
    said.current = said.current.filter((old) => old.id !== id);
    setState((now) => ({ ...now, entries: said.current }));
  }, []);
  /** A message of an earlier run that did not go: it stands there as one that failed. `at` is when it was first sent, `ahead` what `state.ahead` was then. */
  const unsent = useCallback((id: string, text: string, files: FleetFile[], at?: number, ahead?: number) => {
    if (line.current) return line.current.unsent(id, text, files, at, ahead);
    if (latest.current.session || said.current.some((old) => old.id === id)) return;
    said.current = [...said.current, unsentEntry(id, text, files, at, ahead)];
    setState((now) => ({ ...now, entries: said.current }));
  }, []);
  const wake = useCallback(() => line.current?.wake(), []);
  /** For the chat's `onOlder`, with `hasOlder={state.older}`. */
  const older = useCallback(() => void line.current?.older(), []);
  /** Call it when somebody scrolls or types: what is only fetched to be kept waits then. */
  const hold = useCallback(() => line.current?.hold(), []);
  // The session is known one render before its line is: nothing may be sent in between.
  const settled = session === shown ? state : (kept ?? { ...state, loaded: false });
  return { session, state: settled, send, answer, choose, drop, takeBack, takeOut, unsent, wake, older, hold };
}
