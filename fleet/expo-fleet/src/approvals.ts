import { z } from 'zod';
import type { AskOptions } from './client';
import { rowsOf, text, time } from './rows';

/** One request to a fleet whose address is already known: `(path, options) => askFleet(url, path, options)`. */
export type Ask = (path: string, options?: AskOptions) => Promise<Response>;

const approvalSchema = z.object({
  id: z.number(),
  /** `karmax`, `merge`, `plan`, `spec`, `view`; a newer fleet may know more. */
  kind: z.string().catch(''),
  title: z.string(),
  /** Why, in the words of whoever asks. */
  reason: text,
  /** Who has it: `fleet`, or `assistant` for the KARMAX daemon. A fleet from before those has only its own. */
  source: z.string().catch('fleet'),
  /** The assistant's: what will be done, in the exact words that a yes is to. */
  action: text,
  /** The assistant's: whether a rule always needs a person for it, `on`, `off` or `unknown`. */
  floor: z.object({ state: z.string(), rule: text }).optional().catch(undefined),
  /** A yes cannot be given here: where it can. A no can. */
  yes_elsewhere: text,
  /** What a yes does. */
  effect: z.string(),
  agent: z.string(),
  task: text,
  project: text,
  tool: text,
  args: z.record(z.string(), z.unknown()).catch({}),
  /** A secret in the arguments is not shown. */
  masked: z.boolean().catch(false),
  at: time,
  expires: time,
  /** `pending`, `approved`, `denied`, `expired`, `ran`. */
  state: z.string(),
  decided: time,
  decided_by: z.object({ login: z.string(), name: text }).optional().catch(undefined),
  note: text,
  /** The version one looks at. A decision takes it along. */
  seen: z.string(),
  may_decide: z.boolean().catch(false),
  why_not: text,
  /** A yes also takes the code that the fleet sends to the operator's chat. */
  needs_code: z.boolean().catch(false),
});
export type Approval = z.output<typeof approvalSchema>;

export const approvalBoardSchema = z.object({
  open: rowsOf(approvalSchema),
  decided: rowsOf(approvalSchema),
  /** The sources that cannot be read now: without them nobody knows that nothing waits. */
  unread: rowsOf(z.object({ source: z.string(), why: text })).catch([]),
});
export type ApprovalBoard = z.output<typeof approvalBoardSchema>;

/** The fleet said no: `why` is its own words. `refused` is a matter of rights, `failed` is anything else. */
export type FleetNo = { kind: 'refused' | 'failed'; status: number; why?: string };

export async function noOf(answer: Response): Promise<FleetNo> {
  const said = z.object({ error: z.string() }).safeParse(await answer.json().catch(() => undefined));
  const kind = answer.status === 401 || answer.status === 403 ? 'refused' : 'failed';
  return { kind, status: answer.status, ...(said.success ? { why: said.data.error } : {}) };
}

/** An answer that should be right and cannot be read is a failure too, never an exception. */
export async function readAs<T>(answer: Response, schema: z.ZodType<T>): Promise<T | undefined> {
  const read = schema.safeParse(await answer.json().catch(() => undefined));
  return read.success ? read.data : undefined;
}

export type BoardAnswer =
  | { kind: 'board'; board: ApprovalBoard; etag?: string }
  | { kind: 'same' }
  | FleetNo;

/**
 * The approvals that wait, oldest first, and those decided in the last 7 days. With the `etag` of the last answer
 * the fleet holds the request until something changes, for `waitS` seconds at most: ask again at once after it.
 */
export async function readApprovals(
  ask: Ask,
  { etag, waitS = 50, signal }: { etag?: string; waitS?: number; signal?: AbortSignal } = {},
): Promise<BoardAnswer> {
  const held = etag !== undefined && waitS > 0;
  const answer = await ask(`/v1/approvals/board${held ? `?wait=${waitS}s` : ''}`, {
    etag,
    signal,
    ...(held ? { timeoutMs: (waitS + 15) * 1000 } : {}),
  });
  if (answer.status === 304) return { kind: 'same' };
  if (!answer.ok) return noOf(answer);
  const board = await readAs(answer, approvalBoardSchema);
  if (!board) return { kind: 'failed', status: answer.status };
  return { kind: 'board', board, etag: answer.headers.get('ETag') ?? undefined };
}

export type ApprovalAnswer = { kind: 'approval'; approval: Approval } | FleetNo;

const oneOf = async (answer: Response): Promise<ApprovalAnswer> => {
  if (!answer.ok) return noOf(answer);
  const approval = await readAs(answer, approvalSchema);
  return approval ? { kind: 'approval', approval } : { kind: 'failed', status: answer.status };
};

/** One approval, for the link of a notification. */
export const readApproval = async (ask: Ask, id: number, signal?: AbortSignal): Promise<ApprovalAnswer> =>
  oneOf(await ask(`/v1/approvals/${id}/detail`, { signal }));

export type Decision = { approve: true; code?: string } | { approve: false; reason: string };

/** `changed`: somebody was faster, or it is no longer what was on the screen. Read it again and show it. */
export type DecideAnswer = ApprovalAnswer | { kind: 'changed'; why?: string };

/**
 * Says yes or no to the approval as it is on the screen. When no answer comes back the same call may be made again:
 * the fleet counts the same decision of the same person once.
 */
export async function decideApproval(
  ask: Ask,
  { id, seen }: Pick<Approval, 'id' | 'seen'>,
  decision: Decision,
): Promise<DecideAnswer> {
  const answer = await ask(`/v1/approvals/${id}/decide`, { method: 'POST', body: { ...decision, seen } });
  if (answer.status !== 409) return oneOf(answer);
  const { why } = await noOf(answer);
  return { kind: 'changed', ...(why ? { why } : {}) };
}
