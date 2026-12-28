import { hasWords } from './find-words';
import { plainWords } from './plain';
import { byAsking, byTime, isLead, type Session } from './sessions';

/** `topics`: the chats an app began about something of its own. */
export type SessionFilter = 'all' | 'asks' | 'leads' | 'sessions' | 'topics';

const FITS: Record<SessionFilter, (session: Session) => boolean> = {
  all: () => true,
  asks: ({ question }) => question,
  leads: isLead,
  sessions: (session) => session.kind !== 'agent' && !isLead(session),
  topics: ({ kind }) => kind === 'agent',
};

export type FilterCount = { filter: SessionFilter; count: number };

/**
 * The filters worth showing, each with its number. A kind of session this person has none
 * of is left out, and with one kind alone there is nothing to filter: then the list is empty.
 */
export function filtersOf(
  sessions: readonly Session[],
  { mayStart = false }: { mayStart?: boolean } = {},
): FilterCount[] {
  const count = (filter: SessionFilter) => sessions.filter(FITS[filter]).length;
  const kinds = (['leads', 'sessions', 'topics'] as const)
    .map((filter) => ({ filter, count: count(filter) }))
    .filter((kind) => kind.count > 0 || (kind.filter === 'sessions' && mayStart));
  if (kinds.length < 2) return [];
  return [{ filter: 'all', count: sessions.length }, { filter: 'asks', count: count('asks') }, ...kinds];
}

export type SessionGroup = {
  key: string;
  /** Absent: the sessions of a fleet that has no workspaces, or the topics. The app names them. */
  name?: string;
  kind: 'workspace' | 'desk' | 'topics';
  count: number;
  /** How many of them ask something. */
  asking: number;
  folded: boolean;
};
export type SessionItem =
  | { type: 'group'; key: string; group: SessionGroup }
  | { type: 'session'; key: string; session: Session };

const inOrder = (a: Session, b: Session) =>
  byAsking(a, b) || Number(isLead(b)) - Number(isLead(a)) || byTime(a, b);

const row = (session: Session): SessionItem => ({ type: 'session', key: session.id, session });

/**
 * The sessions as one flat list for a virtualized view: under their workspaces in the
 * desk's own order, the topics last. While one searches there are no groups, only hits.
 */
export function sessionItems({
  sessions,
  filter = 'all',
  words = [],
  folded = {},
  about,
}: {
  sessions: readonly Session[];
  filter?: SessionFilter;
  /** From `wordsOf`. */
  words?: readonly string[];
  /** The keys of the groups that are folded. */
  folded?: Readonly<Record<string, boolean>>;
  /** What the app calls a session beside its own title. */
  about?: (session: Session) => string | undefined;
}): SessionItem[] {
  const fitting = sessions.filter(FITS[filter]);
  if (words.length > 0) {
    return fitting
      .filter((session) =>
        hasWords(
          [
            session.title,
            about?.(session),
            session.project,
            session.workspace?.name,
            plainWords(session.last?.text ?? ''),
          ],
          words,
        ),
      )
      .sort(inOrder)
      .map(row);
  }

  const groups = new Map<string, { order: number; group: SessionGroup; of: Session[] }>();
  for (const session of fitting) {
    const { workspace } = session;
    const kind = session.kind === 'agent' ? 'topics' : workspace ? 'workspace' : 'desk';
    const key = kind === 'workspace' ? `workspace:${workspace?.id}` : kind;
    const order = kind === 'topics' ? Infinity : (workspace?.order ?? Number.MAX_VALUE);
    let found = groups.get(key);
    if (!found) {
      const group = { key, kind, name: workspace?.name, count: 0, asking: 0 } as const;
      found = { order, group: { ...group, folded: folded[key] ?? false }, of: [] };
      groups.set(key, found);
    }
    found.of.push(session);
    found.group.count += 1;
    if (session.question) found.group.asking += 1;
  }
  return [...groups.values()]
    .sort((a, b) => (a.order === b.order ? 0 : a.order - b.order))
    .flatMap(({ group, of }): SessionItem[] => [
      { type: 'group', key: `group ${group.key}`, group },
      ...(group.folded ? [] : of.sort(inOrder).map(row)),
    ]);
}
