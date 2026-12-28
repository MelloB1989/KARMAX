/*
 * A made-up fleet server: the chat routes of docs/FLEET-CHAT-API.md with sessions that
 * answer from a script, in a real rhythm. No dependencies, nothing leaves this machine.
 *
 *   node demo/main.mjs [port]
 *
 * An app with data of its own: `createFleet({ sessions, turns, routes })`.
 */
import { randomBytes } from 'node:crypto';
import { createServer } from 'node:http';
import { createFiles } from './files.mjs';
import { sessions as madeUp, turns as script } from './script.mjs';

const LIMIT_TEXT = 64 << 10;
const ME = { name: 'Ada', email: 'ada@example.com' };

export function createFleet({
  sessions = madeUp,
  turns = script,
  /** (request, url) => { status?, body } | undefined, for routes this server does not know. */
  routes,
  profiles = [{ name: 'helper', open: 0, limit: 5 }],
  /** What it takes as files, `{ max_bytes, max_per_message, types }`; null for a server without them. */
  files: offered = /** @type {object | null} */ ({}),
  /** What may be switched, made up; null where nobody may. */
  models = [
    { id: 'large', label: 'Large', efforts: ['low', 'medium', 'high'] },
    { id: 'small', label: 'Small', efforts: ['low', 'medium'] },
  ],
  /** Where a session of the desk may be started, by name; null where nobody may. */
  folders = ['notes', 'shop'],
  /** 1 is the real rhythm; a test takes less. */
  pace = 1,
  /**
   * What the agents do, one a slot: `{ agent, title, can, why, messages, play, next }`. `play`
   * is a turn it is in the middle of; `next: { after, ...}` what it begins some time after
   * somebody looks.
   */
  watched = /** @type {any[]} */ ([]),
} = {}) {
  const wait = (ms) => new Promise((done) => setTimeout(done, ms * pace));
  const all = new Map();
  const files = offered && createFiles(offered);
  for (const session of sessions) all.set(session.id, open(session));
  const slots = new Map();
  for (const slot of watched) slots.set(slot.agent, open({ can: ['read'], ...slot, id: `${slot.agent}-1`, kind: 'agent' }));

  /** A chat with an agent calls a message by its place, a session by a name of its own. */
  function nameOf({ kind, id, transcript }, at) {
    return kind === 'agent' ? String(at) : `${transcript ?? `${id}-a`}-${at}`;
  }

  function open(session) {
    let clock = Date.now() - (session.messages?.length ?? 0) * 60_000;
    return {
      status: 'idle',
      kind: 'chat',
      created: new Date(clock).toISOString(),
      transcript: `${session.id}-a`,
      owner: 'ada@example.com',
      can: ['send', 'answer'],
      settings: models && { model: models[0], effort: 'high' },
      ...session,
      messages: (session.messages ?? []).map((message, n) => ({
        id: nameOf(session, n + 1),
        time: new Date((clock += 60_000)).toISOString(),
        ...message,
      })),
      hears: new Set(),
      made: new Map(),
      queue: [],
      turn: 0,
      /** What this turn has said so far: a client that was cut off gets the rest of it. */
      live: [],
    };
  }

  /** Where one goes on: a chat with an agent counts its messages, a session is in a transcript. */
  const placeOf = (session, at) => (session.kind === 'agent' ? String(at) : `${session.transcript}.${at}`);
  const readPlace = (session, place) => {
    const [, of, at, had = 0] = /^(?:(.+)\.)?(\d+)(?:~(\d+))?$/.exec(place) ?? [];
    if (at === undefined) return { at: 0, had: 0, anew: false };
    const good = of === (session.kind === 'agent' ? undefined : session.transcript) && Number(at) <= session.messages.length;
    return good ? { at: Number(at), had: Number(had), anew: false } : { at: 0, had: 0, anew: true };
  };

  const tell = (session, event, data, id) => {
    const text = `event: ${event}\n${id ? `id: ${id}\n` : ''}data: ${JSON.stringify(data)}\n\n`;
    for (const response of session.hears) response.write(text);
  };
  const setStatus = (session, status, more = {}) => {
    Object.assign(session, { status, place: undefined, why: undefined }, more);
    tell(session, 'status', { status, since: new Date().toISOString(), ...more });
  };
  const answerOf = (session, upTo = session.messages.length) =>
    `answer-${session.messages.slice(0, upTo).filter(({ role }) => role === 'assistant').length}`;
  /** A part of the turn: its id is the last whole message and its number after that. */
  const tellLive = (session, event, data) => {
    session.live.push([event, data]);
    tell(session, event, data, `${placeOf(session, session.messages.length)}~${session.live.length}`);
  };
  /** A message as the stream gives it: an agent's answer has another id there. */
  const streamed = (session, at) => {
    const message = session.messages[at - 1];
    if (message.role === 'tool') return ['tool', { ...message, state: 'done' }];
    const id = session.kind === 'agent' && message.role === 'assistant' ? answerOf(session, at) : message.id;
    return ['message', { ...message, id, cursor: placeOf(session, at) }];
  };
  const say = (session, message) => {
    const whole = { id: nameOf(session, session.messages.length + 1), time: new Date().toISOString(), ...message };
    session.messages.push(whole);
    if (message.role !== 'user') session.live = [];
    const at = session.messages.length;
    // A tool was told as it ran.
    if (message.role !== 'tool') tell(session, ...streamed(session, at), placeOf(session, at));
    for (const wake of session.waits ?? []) wake();
    return whole;
  };

  async function work(session) {
    if (session.busy) return;
    session.busy = true;
    for (let asked = session.queue.shift(); asked; asked = session.queue.shift()) {
      // Nobody is told: /messages says it to whoever reads again.
      delete asked.state;
      const own = session.turns ?? turns;
      const turn = own.find(({ match }) => match?.test(asked.text)) ?? own.filter(({ match }) => !match)[session.turn++ % own.filter(({ match }) => !match).length];
      await play(session, turn);
    }
    session.busy = false;
    if (session.status !== 'ended') setStatus(session, 'idle');
  }

  async function play(session, turn) {
    if (session.kind === 'agent' && turn.queued) {
      setStatus(session, 'queued', { place: 1 });
      await wait(1800);
    }
    setStatus(session, 'working');
    await wait(turn.think ?? 900);
    for (const { tool, input, ms = 1500 } of turn.tools ?? []) {
      const id = `tool-${randomBytes(4).toString('hex')}`;
      const text = JSON.stringify(input);
      tellLive(session, 'tool', { id, tool, text, state: 'running' });
      await wait(ms);
      tellLive(session, 'tool', { id, tool, text, state: 'done' });
      // Only a session on the host keeps what its tools did.
      if (session.kind !== 'agent') say(session, { id, role: 'tool', tool, text });
    }
    if (turn.text) {
      const id = `answer-${session.messages.filter(({ role }) => role === 'assistant').length + 1}`;
      let first = true;
      let n = 0;
      if (turn.silence) {
        tellLive(session, 'thinking', { on: true });
        await wait(turn.silence);
        tellLive(session, 'thinking', { on: false });
      }
      // All that was thought of at once, and the whole message a moment later.
      const pieces = turn.burst ? [turn.text.slice(0, turn.burst)] : (turn.text.match(/\S+\s*/g) ?? []);
      for (const piece of pieces) {
        n += 1;
        // It arrives in gusts, a few words together, with a breath after a paragraph.
        await wait(piece.endsWith('\n\n') ? 190 : n % 4 === 0 ? 120 : 14);
        if (session.kind === 'agent') {
          tellLive(session, 'delta', { id, text: piece, ...(first ? { new: true } : {}) });
          first = false;
        }
        if (turn.cut && n === Math.floor(pieces.length / 2)) {
          for (const response of session.hears) response.destroy();
          await wait(2500);
        }
      }
      if (turn.burst) await wait(100);
      say(session, { role: 'assistant', text: turn.text });
    }
    if (turn.question) {
      const question = { id: `ask-${randomBytes(4).toString('hex')}`, questions: turn.question };
      session.question = question;
      setStatus(session, 'asking');
      tell(session, 'question', question);
      const answers = await new Promise((done) => (session.answered = done));
      session.question = undefined;
      tell(session, 'question', { id: question.id, answered: true });
      setStatus(session, 'working');
      await wait(700);
      if (turn.then) await play(session, typeof turn.then === 'function' ? turn.then(answers) : turn.then);
    }
  }

  const settingsOf = ({ settings }) =>
    settings && { ...settings, model: { id: settings.model.id, label: settings.model.label }, may: { models } };
  // As the fleet does it: one line, and cut at 160 characters.
  const lastWords = (text) => {
    const words = [...text.trim().replace(/\s+/g, ' ')];
    return words.length > 160 ? `${words.slice(0, 159).join('')}…` : words.join('');
  };
  const listed = ({ id, title, kind, project, workspace, profile, dir, status, created, owner, question, messages, can, subject, settings }) => {
    const last = messages.findLast(({ role }) => role !== 'tool');
    return {
      id, title, kind, project, workspace, profile, dir, status, created, owner, subject,
      ...(settings ? { settings: settingsOf({ settings }) } : {}),
      ...(question ? { question: true } : {}),
      ...(last ? { last: { role: last.role, text: lastWords(last.text), time: last.time } } : {}),
      can: status !== 'ended' ? can : kind === 'agent' ? ['remove'] : can.filter((may) => may === 'end'),
    };
  };

  const aboutSlot = ({ id, agent, state = 'working', since, title, project, repo, settings, can, why = '', question }) => ({
    agent, state, since, title, project, repo, can, why, question,
    ...(settings && !why ? { settings: { model: settings.model, effort: settings.effort } } : {}),
    ...(why ? {} : { session: id }),
  });
  /** Somebody looks at it: it works, and later begins something else. */
  function looked(slot) {
    if (slot.looked) return;
    slot.looked = true;
    if (slot.play) void play(slot, slot.play).then(() => slot.question || setStatus(slot, 'idle'));
    const { next } = slot;
    if (!next) return;
    setTimeout(() => {
      const { after: _, messages = [], play: turn, ...about } = next;
      // What still plays of the last task plays for nobody.
      const fresh = open({ ...slot, play: undefined, next: undefined, question: undefined, ...about, id: `${slot.agent}-2`, since: new Date().toISOString(), messages });
      fresh.hears = slot.hears;
      slot.hears = new Set();
      fresh.looked = true;
      slots.set(slot.agent, fresh);
      const { session, title, project, repo, since } = aboutSlot(fresh);
      tell(fresh, 'session', { session, title, project, repo, since });
      fresh.messages.forEach((_message, n) => tell(fresh, ...streamed(fresh, n + 1), String(n + 1)));
      if (turn) void play(fresh, turn).then(() => setStatus(fresh, 'idle'));
    }, next.after * pace).unref();
  }

  async function route(request, response) {
    const url = new URL(request.url, 'http://demo.example.com');
    const send = (status, body) => {
      response.writeHead(status, { 'content-type': 'application/json' });
      response.end(JSON.stringify(body));
    };
    const no = (status, error) => send(status, { error });
    response.setHeader('access-control-allow-origin', '*');
    response.setHeader('access-control-allow-headers', '*');
    response.setHeader('access-control-allow-methods', '*');
    response.setHeader('access-control-expose-headers', '*');
    if (request.method === 'OPTIONS') return response.writeHead(204).end();

    if (files && url.pathname.startsWith('/store/')) return files.store(request, response, url);

    let body = {};
    if (request.method === 'POST' || request.method === 'PATCH') {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      try {
        body = JSON.parse(Buffer.concat(chunks).toString() || '{}');
      } catch {
        return no(400, 'not JSON');
      }
    }

    const path = url.pathname;
    if (path === '/v1/whoami') return send(200, { name: 'ada@example.com' });
    if (files && path === '/v1/about') return send(200, { version: 'demo', files: files.offer });
    if (files && /^\/v1\/files(\/|$)/.test(path)) {
      const { status, body: answer } = files.route(request.method, path, url, body, request.headers.host);
      return send(status, answer);
    }
    if (path === '/v1/chat/profiles') return send(200, { profiles, ids: true });
    if (path === '/v1/chat/folders' && folders) {
      const named = models && { models: models.map((one) => one.id), may: { models } };
      return send(200, { folders: folders.map((name) => ({ name, ...named })) });
    }
    if (path === '/v1/chat/sessions') {
      if (request.method === 'GET') {
        const about = url.searchParams.get('subject');
        const fits = ({ subject }) => !about || (about === 'none' ? !subject : subject === about);
        return send(200, { sessions: [...all.values()].filter(fits).map(listed) });
      }
      const old = body.id && [...all.values()].find(({ asked }) => asked === body.id);
      if (old) return send(200, listed(old));
      // One chat on a subject: a start on it says its text there.
      const same = body.subject && [...all.values()].find(({ subject }) => subject === body.subject);
      if (same) {
        if (body.text) take(same, body.text);
        return send(200, { ...listed(same), existing: true });
      }
      if (body.folder && !folders?.includes(body.folder)) return no(403, 'you may not start one there');
      const model = models?.find((one) => one.id === body.model);
      const session = open({
        ...(model && { settings: { model, effort: body.effort ?? model.efforts.at(-1) } }),
        id: `agent-${randomBytes(8).toString('hex')}`,
        kind: body.profile ? 'agent' : 'desk',
        subject: body.subject,
        dir: body.dir ?? body.folder,
        profile: body.profile,
        title: body.title || body.name || 'New chat',
        asked: body.id,
        can: ['send', 'end'],
      });
      const bound = files ? files.bind(body.files, session.id) : {};
      if (bound.status) return send(bound.status, bound.body);
      all.set(session.id, session);
      if (body.text || body.files?.length) take(session, body.text ?? '', bound.files);
      return send(200, listed(session));
    }

    const [, name, part = ''] = /^\/v1\/agents\/([^/]+)\/chat(\/\w+)?$/.exec(path) ?? [];
    const slot = name && slots.get(decodeURIComponent(name));
    if (slot) {
      if (!slot.can.includes('read')) return no(403, 'you may not see it');
      if (part === '' && request.method === 'GET') return send(200, aboutSlot(slot));
      if (request.method === 'POST') {
        if (!slot.can.includes('write')) return no(403, 'you may only watch');
        if (slot.why || body.seen !== slot.id) return no(409, 'it has begun something else');
        body.id = body.request;
      }
    }

    const [, id, rest = part] = /^\/v1\/chat\/sessions\/([^/]+)(\/\w+)?$/.exec(path) ?? [];
    if (!id && !slot) {
      const own = await routes?.(request, url, body);
      if (own) {
        for (const [name, value] of Object.entries(own.headers ?? {})) response.setHeader(name, value);
        return own.status === 304 ? response.writeHead(304).end() : send(own.status ?? 200, own.body);
      }
      return no(404, 'no such path');
    }
    const session = slot || all.get(decodeURIComponent(id));
    if (!session) return no(404, 'no such session');

    if (rest === '' && request.method === 'GET') return send(200, listed(session));
    if (rest === '' && request.method === 'DELETE') {
      const remove = url.searchParams.get('remove') === '1';
      if (remove && session.status !== 'ended') return no(409, 'the chat has not ended');
      // An agent's chat stays in the list until it is removed.
      if (session.kind === 'agent' && !remove) setStatus(session, 'ended');
      else all.delete(session.id);
      return send(200, { ok: true });
    }
    if (rest === '' && request.method === 'PATCH') {
      const taken = [...all.values()].some(({ subject }) => subject === body.subject);
      if (session.subject || taken) return no(409, 'there is a chat on this already');
      session.subject = body.subject;
      return send(200, listed(session));
    }
    if (rest === '/settings') {
      const model = models?.find(({ id }) => id === (body.model ?? session.settings?.model.id));
      if (!model || (body.effort && !model.efforts.includes(body.effort))) return no(403, 'not one you may choose');
      const effort = body.effort ?? session.settings.effort;
      session.settings = { model, effort: model.efforts.includes(effort) ? effort : model.efforts.at(-1) };
      tell(session, 'settings', settingsOf(session));
      return send(200, settingsOf(session));
    }
    if (rest === '/answer') {
      if (session.question?.id !== body.question) return no(409, 'that question is no longer open');
      session.answered(body.answers);
      return send(200, { ok: true });
    }
    if (rest === '/messages' && request.method === 'POST') {
      if (session.status === 'ended') return no(409, 'the session has ended');
      if (session.refuse) return no(session.refuse.status, session.refuse.error);
      if ((!body.text && !body.files?.length) || body.text?.length > LIMIT_TEXT) return no(400, 'no text, or too long');
      const bound = files ? files.bind(body.files, slot ? slot.agent : session.id) : {};
      if (bound.status) return send(bound.status, bound.body);
      // As fleetd has it: a session on the host does not say which message it was, and an older
      // fleet takes no id for one.
      const host = session.kind !== 'agent';
      if (host && session.old && body.id) return no(400, 'id is for chats with a fleet agent (profile): a session here takes none');
      const taken = (message) => send(200, host ? { ok: true } : { ok: true, message });
      const known = body.id && session.made.get(body.id);
      if (known) return known.text === body.text ? taken(known.message) : no(409, 'this id was another text');
      const message = take(session, body.text, bound.files);
      if (body.id) session.made.set(body.id, { text: body.text, message });
      // Once in a while the answer is lost, and only the id saves it from being sent twice.
      if (session.loses) {
        session.loses = false;
        return response.destroy();
      }
      return taken(message);
    }
    const asked = readPlace(session, request.headers['last-event-id'] || url.searchParams.get('after') || '');
    const { at: after, had } = asked;
    const last = Number(url.searchParams.get('last') || 0);
    // `forward`: a server that knows neither `last` nor `before`, and begins anew without a word.
    const forward = session.forward || session.old;
    if (rest === '/messages') {
      const hold = Math.min(50, Number(url.searchParams.get('wait') || 0));
      if (session.messages.length <= after && hold)
        await new Promise((done) => {
          const waits = (session.waits ??= new Set());
          const go = () => {
            waits.delete(go);
            clearTimeout(timer);
            done();
          };
          const timer = setTimeout(go, hold * 1000);
          waits.add(go);
          response.on('close', go);
        });
      const { length } = session.messages;
      if (forward) return send(200, { messages: session.messages.slice(after), cursor: placeOf(session, length), status: session.status });
      const before = url.searchParams.get('before');
      const till = before ? readPlace(session, before) : { at: length };
      if (till.anew) return send(200, { messages: [], anew: true, older: '', status: session.status });
      const from = last && !url.searchParams.get('after') ? Math.max(0, till.at - last) : after;
      return send(200, {
        messages: session.messages.slice(from, till.at).map((message, n) => ({ ...message, cursor: placeOf(session, from + n + 1) })),
        cursor: placeOf(session, till.at),
        status: session.status,
        ...(last ? { older: from > 0 ? placeOf(session, from) : '' } : {}),
        ...(asked.anew ? { anew: true } : {}),
      });
    }
    if (rest === '/stream' && !session.old) {
      response.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
      session.hears.add(response);
      const ping = setInterval(() => response.write('event: ping\ndata: {}\n\n'), 15_000);
      response.on('close', () => {
        clearInterval(ping);
        (slot ? slots.get(slot.agent) : session).hears.delete(response);
      });
      const write = ([event, data], place) =>
        response.write(`event: ${event}\nid: ${place}\ndata: ${JSON.stringify(data)}\n\n`);
      const { length } = session.messages;
      if (!forward && (asked.anew || (last && length - after > last))) response.write('event: anew\ndata: {}\n\n');
      for (let at = after + 1; at <= length; at++) write(streamed(session, at), placeOf(session, at));
      session.live.forEach((part, n) => {
        if (after < length || n >= had) write(part, `${placeOf(session, length)}~${n + 1}`);
      });
      response.write(`event: status\ndata: ${JSON.stringify({ status: session.status })}\n\n`);
      if (session.question) response.write(`event: question\ndata: ${JSON.stringify(session.question)}\n\n`);
      if (slot) looked(slot);
      return;
    }
    return no(404, 'no such path');
  }

  /** A `/clear`, or a new start: the session goes on in another transcript. */
  function clear(id, messages = []) {
    const session = all.get(id);
    session.transcript += 'a';
    const { hears } = session;
    session.messages = [];
    session.live = [];
    session.hears = new Set();
    for (const message of messages) say(session, message);
    session.hears = hears;
    if (!session.forward) tell(session, 'anew', {});
    session.messages.forEach((_, n) => tell(session, ...streamed(session, n + 1), placeOf(session, n + 1)));
  }

  function take(session, text, sent) {
    const asked = say(session, { role: 'user', text, ...(sent?.length ? { files: sent } : {}), ...(session.agent ? { by: ME } : {}), ...(session.busy ? { state: 'waiting' } : {}) });
    session.queue.push(asked);
    void work(session);
    return asked.id;
  }

  const server = createServer((request, response) => {
    route(request, response).catch((error) => {
      console.error(error);
      response.destroy();
    });
  });
  return {
    server,
    sessions: all,
    files,
    slots,
    /** What a test lets happen: a session says something, or begins anew. */
    say: (id, message) => say(all.get(id), message),
    clear,
    listen: (port = 0, host = '127.0.0.1') =>
      new Promise((done) => server.listen(port, host, () => done(`http://${host}:${server.address().port}`))),
    close: () => {
      server.closeAllConnections();
      server.close();
    },
  };
}
