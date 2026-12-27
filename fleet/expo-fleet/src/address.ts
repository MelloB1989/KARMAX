/** fleetd's port, for an address that names none. */
const DEFAULT_PORT = 7878;

const ADDRESS = /^(?:(https?):\/\/)?([a-z0-9.-]+)(?::(\d{1,5}))?\/?$/i;

/** This machine, seen from a simulator or an emulator. Development only. */
const LOCAL = ['localhost', '127.0.0.1', '10.0.2.2'];

export function isTailnetHost(host: string): boolean {
  return host.toLowerCase().endsWith('.ts.net');
}

export type AddressResult =
  | { ok: true; url: string }
  /** `open`: plain http to a name that Tailscale does not encrypt. */
  | { ok: false; why: 'no-address' | 'open' | 'port' };

/**
 * Turns what a person typed into the base URL of a fleet.
 *
 * Plain http is taken for names under ts.net only, where Tailscale encrypts it.
 * A phone refuses it for everything else as well; saying so here gives a sentence
 * instead of a connection that never opens.
 */
export function readAddress(typed: string, dev = false): AddressResult {
  const match = ADDRESS.exec(typed.trim());
  if (!match) {
    return { ok: false, why: 'no-address' };
  }
  const [, scheme, rawHost, port] = match;
  const host = (rawHost ?? '').toLowerCase();
  const secure = scheme?.toLowerCase() === 'https';

  if (!secure && !isTailnetHost(host) && !(dev && LOCAL.includes(host))) {
    return {
      ok: false,
      why: 'open',
    };
  }
  if (port !== undefined && (Number(port) < 1 || Number(port) > 65535)) {
    return { ok: false, why: 'port' };
  }
  if (secure) return { ok: true, url: `https://${host}${port ? `:${port}` : ''}` };
  return { ok: true, url: `http://${host}:${port ?? DEFAULT_PORT}` };
}

export function hostOf(url: string): string {
  return ADDRESS.exec(url)?.[2] ?? '';
}
