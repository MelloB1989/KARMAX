import type { Ask, FleetMessage, QueuedMessage } from '../chat/types';

/** The clocks of the phone and of the server are not the same. */
const APART_MS = 10 * 60_000;
const PAGES = 30;

type Sent = {
  chat: string;
  /** The chat is the slot of an agent that one watches. */
  watch: boolean;
  /** When the message was sent, by the phone's clock. */
  when?: number;
  /** The id the message was sent with: it may wait in fleetd, and its files are not sent yet. */
  id?: string;
  /** `at` begins with the chat they were uploaded for. */
  files: { server?: string; at?: string }[];
};

/**
 * Whether a message with these files reached the server. Undefined: nobody can say it now.
 * A server that knows it says `sent` with the file, and false may mean "not yet"; of another one the messages are read
 * back to the time when it was sent.
 */
export async function arrivedAt(ask: Ask, { chat, watch, when = 0, id, files }: Sent): Promise<boolean | undefined> {
  const file = files.find(({ server }) => server);
  if (!file?.server) return false;
  try {
    const response = await ask(`/v1/files/${encodeURIComponent(file.server)}`);
    // Only what was never sent is given up.
    if (response.status === 404) return false;
    if (!response.ok) return undefined;
    const facts = (await response.json()) as { chat?: string; sent?: boolean };
    if (facts.sent) return true;
    if (facts.sent === false && id && chat && !watch) {
      const page = await ask(`/v1/chat/sessions/${encodeURIComponent(chat)}/messages?last=1`);
      if (!page.ok) return undefined;
      const { queue = [] } = (await page.json()) as { queue?: QueuedMessage[] };
      if (queue.some(({ client, state }) => client === id && ['waiting', 'going', 'sent'].includes(state))) return true;
    }
    // Its chat is there and the message not yet: it is just being laid down. In that chat
    // its id would be a new one, so it is waited for, but not for ever.
    if (facts.sent === false) return !file.at && facts.chat && Date.now() - when < APART_MS ? undefined : false;
    // For a chat that was not there yet: the message that began it made the file its own.
    if (!file.at) return Boolean(facts.chat);
    if (!chat) return false;

    const ids = new Set(files.map(({ server }) => server));
    const path = watch ? `/v1/agents/${encodeURIComponent(chat)}/chat/messages` : `/v1/chat/sessions/${encodeURIComponent(chat)}/messages`;
    let before = '';
    for (let n = 0; n < PAGES; n++) {
      const page = await ask(`${path}?last=100${before && `&before=${encodeURIComponent(before)}`}`);
      if (!page.ok) return undefined;
      const { messages = [], older, anew } = (await page.json()) as { messages?: FleetMessage[]; older?: string; anew?: boolean };
      if (messages.some((message) => message.files?.some(({ id }) => ids.has(id)))) return true;
      // The chat began again meanwhile: read it anew, another time.
      if (anew) return undefined;
      const first = messages[0];
      if (!older || older === before || (first && Date.parse(first.time) < when - APART_MS)) return false;
      before = older;
    }
    return false;
  } catch {
    return undefined;
  }
}
