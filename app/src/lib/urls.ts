// Where the daemon is. A paired phone holds a list of base URLs — the LAN
// address, the tailnet address, the MagicDNS name, whatever the pairing
// handed it — and tries them in order, the last one that worked first. Pure
// (no React Native imports) so it can be unit-tested with `bun test`.

// normalizeBaseUrl turns what a person typed or a pairing link carried into a
// base URL: scheme kept when given (https stays https), http:// added when
// not, trailing slashes and an /api suffix dropped. '' for nonsense.
export function normalizeBaseUrl(raw: string): string {
  let u = raw.trim();
  if (!u) return '';
  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(u)) u = `http://${u}`;
  if (!/^https?:\/\//i.test(u)) return '';
  u = u.replace(/\/+$/, '').replace(/\/api$/, '');
  const host = u.replace(/^https?:\/\//i, '').split(/[/:]/)[0];
  if (!host) return '';
  return u.replace(/^https?:\/\//i, (m) => m.toLowerCase());
}

// orderCandidates puts the URL that last worked first and keeps everything
// else in the order given, without duplicates or blanks.
export function orderCandidates(urls: readonly (string | null | undefined)[], lastGood?: string | null): string[] {
  const out: string[] = [];
  const add = (u: string | null | undefined) => {
    const n = u ? normalizeBaseUrl(u) : '';
    if (n && !out.includes(n)) out.push(n);
  };
  add(lastGood);
  urls.forEach(add);
  return out;
}

// resolveReachable tries each candidate in turn and returns the first one the
// probe accepts, with what the probe returned. Strictly in order: an earlier
// URL is the preferred route (home WiFi before the tailnet), so a later one
// answering faster must not win.
export async function resolveReachable<T>(
  candidates: readonly string[],
  probe: (url: string) => Promise<T | null>,
): Promise<{ url: string; result: T } | null> {
  for (const url of candidates) {
    let result: T | null = null;
    try {
      result = await probe(url);
    } catch {
      result = null;
    }
    if (result) return { url, result };
  }
  return null;
}

export type PairLink = { code: string; urls: string[] };

// parsePairLink reads what `karmax device pair` puts in its QR code:
// karmax://pair?code=ABC-DEF-GHI&urls=http%3A%2F%2F192.0.2.10%3A9091,... —
// or just a typed code. null when there is no code in it.
export function parsePairLink(raw: string): PairLink | null {
  const text = raw.trim();
  if (!text) return null;
  if (!/^karmax:\/\//i.test(text)) {
    const code = cleanCode(text);
    return code ? { code, urls: [] } : null;
  }
  const q = text.indexOf('?');
  if (q < 0) return null;
  const params = new Map<string, string>();
  for (const part of text.slice(q + 1).split('&')) {
    const eq = part.indexOf('=');
    if (eq < 0) continue;
    try {
      params.set(part.slice(0, eq), decodeURIComponent(part.slice(eq + 1).replace(/\+/g, ' ')));
    } catch {
      // a malformed escape: skip that parameter
    }
  }
  const code = cleanCode(params.get('code') ?? '');
  if (!code) return null;
  return { code, urls: splitUrls(params.get('urls') ?? '') };
}

// splitUrls reads the comma-joined list a pairing link carries.
export function splitUrls(joined: string): string[] {
  return orderCandidates(joined.split(','));
}

function cleanCode(s: string): string {
  const c = s.toUpperCase().replace(/[\s-]/g, '');
  return /^[A-Z0-9]{4,16}$/.test(c) ? c : '';
}
