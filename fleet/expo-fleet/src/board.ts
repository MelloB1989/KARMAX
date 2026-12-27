import { z } from 'zod';
import { rowsOf, text, time } from './rows';

const agentSchema = z.object({
  name: z.string(),
  /** `working`, `waiting`, `standby`, `cooling`, `down`; a newer fleet may know more. */
  state: z.string().catch(''),
  since: time,
  title: text,
  project: text,
  repo: text,
});
export type Agent = z.output<typeof agentSchema>;

export const boardSchema = z.object({ agents: rowsOf(agentSchema) });

const used = z.number().min(0).catch(0);
export const quotaSchema = z.record(
  z.string(),
  z.object({
    five_hour: used,
    five_hour_resets: time,
    seven_day: used,
    seven_day_resets: time,
  }),
);
export type Quota = z.output<typeof quotaSchema>;

/** The highest use of any subscription, in percent: the one that stops somebody first. */
export function highestUse(quota: Quota): { fiveHours: number; week: number } | undefined {
  const all = Object.values(quota);
  if (all.length === 0) return undefined;
  return {
    fiveHours: Math.round(Math.max(...all.map((one) => one.five_hour))),
    week: Math.round(Math.max(...all.map((one) => one.seven_day))),
  };
}
