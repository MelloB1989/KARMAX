import { z } from 'zod';
import { rowsOf, text, time } from './rows';

/** What a session answers with, and what this person may switch it to. */
const maySchema = z.object({
  models: rowsOf(
    z.object({ id: z.string(), label: z.string().optional(), efforts: z.array(z.string()).catch([]) }),
  ),
});
const settingsSchema = z.object({
  model: z.object({ id: z.string(), label: z.string().optional() }).optional().catch(undefined),
  effort: text,
  may: maySchema.optional().catch(undefined),
});

const sessionSchema = z.object({
  id: z.string(),
  title: z.string().catch(''),
  status: z.string().catch(''),
  /** Absent from a fleet that does not know kinds yet. */
  kind: z.enum(['lead', 'desk', 'chat', 'agent']).optional().catch(undefined),
  project: text,
  /** The desk's own workspace it is in. Absent for an agent's chat, and from an older fleet. */
  workspace: z
    .object({ id: z.string(), name: z.string(), order: z.number().catch(0) })
    .optional()
    .catch(undefined),
  created: time,
  last: z.object({ role: text, text: z.string(), time }).optional().catch(undefined),
  /** It asks something, and goes on only with an answer. */
  question: z.boolean().catch(false),
  /** The app's own key for what the chat is about. */
  subject: text,
  settings: settingsSchema.optional().catch(undefined),
  /** What the one who asks for this list may do with it. */
  can: z.array(z.string()).catch([]),
});
export type Session = z.output<typeof sessionSchema>;

export const sessionsSchema = z.union([
  z.object({ sessions: rowsOf(sessionSchema) }).transform(({ sessions }) => sessions),
  rowsOf(sessionSchema),
]);

const lastTime = (session: Session) => Date.parse(session.last?.time ?? session.created ?? '') || 0;

export const byAsking = (a: Session, b: Session) => Number(b.question) - Number(a.question);
export const byTime = (a: Session, b: Session) => lastTime(b) - lastTime(a);
export const isLead = (session: Session) => session.kind === 'lead';

/** The lead sessions, the one that asks first, then the one that spoke last. */
export const leadsOf = (sessions: readonly Session[]): Session[] =>
  sessions.filter(isLead).sort((a, b) => byAsking(a, b) || byTime(a, b));

/** The sessions at a desk: who asks stands on top, then the leads, then who spoke last. */
export const deskOf = (sessions: readonly Session[]): Session[] =>
  sessions
    .filter((session) => session.kind !== 'agent')
    .sort((a, b) => byAsking(a, b) || Number(isLead(b)) - Number(isLead(a)) || byTime(a, b));

/** The lead of a project, by the name the fleet's feed gives it. */
export const leadCalled = (sessions: readonly Session[], name: string): Session | undefined =>
  sessions.find(
    (session) =>
      isLead(session) &&
      (session.id === name || session.id === `lead-${name}` || session.project === name),
  );

/** The model by its name, for whoever may choose it; nobody else is told. */
export function modelOf({ settings }: Session): string | undefined {
  if (!settings?.may?.models.length || !settings.model) return undefined;
  const name = settings.model.label ?? settings.model.id;
  return settings.effort ? `${name}, ${settings.effort}` : name;
}

/** Where one may start a session, and with which models. */
export const foldersSchema = z
  .object({
    folders: rowsOf(
      z.object({
        name: z.string(),
        models: z.array(z.string()).optional().catch(undefined),
        may: maySchema.optional().catch(undefined),
      }),
    ),
  })
  .transform(({ folders }) =>
    folders.map(({ name, models = [], may }) => ({
      name,
      // Until the fleet knows their labels and efforts, there are only their names.
      models: may?.models ?? models.map((id) => ({ id, label: undefined, efforts: [] })),
    })),
  );
export type Folder = z.output<typeof foldersSchema>[number];
