export type ServerEvent = { event: string; data: string; id?: string };

const LF = 10;
const CR = 13;

/**
 * Reads `text/event-stream` from bytes that are cut anywhere, in the middle of a letter
 * too: a line is decoded only when all of it is there.
 */
export class EventReader {
  private rest = new Uint8Array(0);
  private event = '';
  private data: string[] = [];
  private id: string | undefined;
  private decoder = new TextDecoder();

  read(chunk: Uint8Array): ServerEvent[] {
    const bytes = new Uint8Array(this.rest.length + chunk.length);
    bytes.set(this.rest);
    bytes.set(chunk, this.rest.length);
    const out: ServerEvent[] = [];
    let from = 0;
    for (let at = this.rest.length; at < bytes.length; at++) {
      if (bytes[at] !== LF) continue;
      const end = at > from && bytes[at - 1] === CR ? at - 1 : at;
      this.line(this.decoder.decode(bytes.subarray(from, end)), out);
      from = at + 1;
    }
    this.rest = bytes.slice(from);
    return out;
  }

  private line(line: string, out: ServerEvent[]) {
    if (line === '') {
      if (this.data.length > 0)
        out.push({
          event: this.event || 'message',
          data: this.data.join('\n'),
          ...(this.id === undefined ? {} : { id: this.id }),
        });
      this.event = '';
      this.data = [];
      this.id = undefined;
      return;
    }
    const colon = line.indexOf(':');
    if (colon === 0) return;
    const name = colon < 0 ? line : line.slice(0, colon);
    const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '');
    if (name === 'event') this.event = value;
    else if (name === 'data') this.data.push(value);
    else if (name === 'id') this.id = value;
  }
}
