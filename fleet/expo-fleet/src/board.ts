import { z } from 'zod';
import { rowsOf, text, time } from './rows';

const waitsSchema = z.object({
  /** `asks`, `reported`, `silent`; a newer fleet may know more. */
  why: z.string(),
  since: time,
  /** The fleet's own words for it, in English. */
  text,
});
export type Waits = z.output<typeof waitsSchema>;

const agentSchema = z.object({
  name: z.string(),
  /** `working`, `waiting`, `standby`, `cooling`, `down`; a newer fleet may know more. */
  state: z.string().catch(''),
  since: time,
  title: text,
  project: text,
  repo: text,
  /** Why it is idle with a task open, when its state is `waiting`. Absent from an older fleet. */
  waits: waitsSchema.optional().catch(undefined),
});
export type Agent = z.output<typeof agentSchema>;

export const boardSchema = z.object({ agents: rowsOf(agentSchema) });

/** In percent. What cannot be read is unknown: 0 would say that nothing is used. */
const used = z.number().min(0).optional().catch(undefined);
const windowsSchema = z.object({
  five_hour: used,
  five_hour_resets: time,
  seven_day: used,
  seven_day_resets: time,
  /** When this was read. */
  at: time,
});
/** `/v1/quota` has the names of Go's own fields, unlike every other answer. */
const GO = { five_hour: 'FiveHour', five_hour_resets: 'FiveResets', seven_day: 'SevenDay', seven_day_resets: 'SevenResets', at: 'At' };

/** What each subscription has used, by the fleet's name for it. */
export const quotaSchema = z.record(
  z.string(),
  z.unknown().transform((raw) => {
    const said = typeof raw === 'object' && raw !== null ? (raw as Record<string, unknown>) : {};
    return windowsSchema.parse(Object.fromEntries(Object.entries(GO).map(([name, go]) => [name, said[name] ?? said[go]])));
  }),
);
export type Quota = z.output<typeof quotaSchema>;

/** The highest use of any subscription, in percent: the one that stops somebody first. */
export function highestUse(quota: Quota): { fiveHours?: number; week?: number } | undefined {
  const most = (all: (number | undefined)[]) => {
    const known = all.filter((one) => one !== undefined);
    return known.length > 0 ? Math.round(Math.max(...known)) : undefined;
  };
  const all = Object.values(quota);
  const use = { fiveHours: most(all.map((one) => one.five_hour)), week: most(all.map((one) => one.seven_day)) };
  return use.fiveHours === undefined && use.week === undefined ? undefined : use;
}
