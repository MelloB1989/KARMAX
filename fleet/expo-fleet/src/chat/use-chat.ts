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
  const latest = useRef(options);
  useEffect(() => {
    latest.current = options;
  });

  useEffect(() => {
    if (!session) return;
    const now = new ChatLine({
      session,
      watch,
      ids,
      said: said.current,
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
    return () => {
      line.current = undefined;
      now.stop();
    };
  }, [session, ids, watch, cache]);

  /** `seen` is what a watched agent was at when one pressed; without it, what it is at now. */
  const send = useCallback(async (id: string, text: string, seen?: string, files?: FleetFile[]): Promise<Outcome> => {
    if (line.current) return line.current.send(id, text, seen, files);
    // Its line comes in a moment; without it a second chat would begin.
    if (latest.current.session) return { ok: false, why: 'server' };
    const show = (sent: Entry['sent']) => {
      const entry: Entry = { id, role: 'user', text, at: Date.now(), done: true, sent, ...(files?.length ? { files } : {}) };
      said.current = [...said.current.filter((old) => old.id !== id), entry];
      setState((now) => ({ ...now, entries: said.current }));
    };
    show('sending');
    const outcome = await latest.current.start(id, text, files);
    if (!outcome.ok) {
      show('failed');
      return outcome;
    }
    if (outcome.session.warning) {
      // The session is there and the message is not: it stands in it as one that failed.
      show('failed');
      said.current = said.current.filter((old) => old.id === id);
      setStarted(outcome.session.id);
      return { ok: false, why: 'server', text: outcome.session.warning };
    }
    // It is in; the line finds it again in what the server has.
    said.current = said.current.filter((old) => old.id === id);
    setStarted(outcome.session.id);
    return { ok: true };
  }, []);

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
  const drop = useCallback((id: string) => {
    if (line.current) return line.current.drop(id);
    said.current = said.current.filter((old) => old.id !== id);
    setState((now) => ({ ...now, entries: said.current }));
  }, []);
  /** A message of an earlier run that did not go: it stands there as one that failed. */
  const unsent = useCallback((id: string, text: string, files: FleetFile[]) => {
    if (line.current) return line.current.unsent(id, text, files);
    if (latest.current.session || said.current.some((old) => old.id === id)) return;
    said.current = [...said.current, unsentEntry(id, text, files)];
    setState((now) => ({ ...now, entries: said.current }));
  }, []);
  const wake = useCallback(() => line.current?.wake(), []);
  /** For the chat's `onOlder`, with `hasOlder={state.older}`. */
  const older = useCallback(() => void line.current?.older(), []);
  /** Call it when somebody scrolls or types: what is only fetched to be kept waits then. */
  const hold = useCallback(() => line.current?.hold(), []);
  // The session is known one render before its line is: nothing may be sent in between.
  const settled = session === shown ? state : (kept ?? { ...state, loaded: false });
  return { session, state: settled, send, answer, choose, drop, unsent, wake, older, hold };
}
