import { z } from 'zod';

export const text = z.string().optional().catch(undefined);

/** Go writes "no time" as the year 1. */
export const time = z
  .string()
  .optional()
  .catch(undefined)
  .transform((at) => (at && Date.parse(at) > 0 ? at : undefined));

/** A row that cannot be read is left out; it does not take the others with it. */
export const rowsOf = <T extends z.ZodType>(row: T) =>
  z.array(z.unknown()).transform((rows) =>
    rows.flatMap((raw): z.output<T>[] => {
      const read = row.safeParse(raw);
      return read.success ? [read.data] : [];
    }),
  );
