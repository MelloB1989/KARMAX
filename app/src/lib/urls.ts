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

// PairLink is what pairing starts from: the QR link (a pairing id and its
// 256-bit secret, with the daemon's addresses), or a typed code.
export type PairLink =
  | { kind: 'link'; pairId: string; secret: string; urls: string[]; privateOnly: boolean }
  | { kind: 'code'; code: string; urls: string[] };

// parsePairLink reads what `karmax device pair` puts in its QR code —
// karmax://pair?p=<id>&s=<secret>&urls=http%3A%2F%2F100.64.0.7%3A9091,… —
// or a typed code. null when it is neither.
export function parsePairLink(raw: string): PairLink | null {
  const text = raw.trim();
  if (!text) return null;
  if (!/^karmax:\/\//i.test(text)) {
    const code = cleanCode(text);
    return code ? { kind: 'code', code, urls: [] } : null;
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
  const pairId = params.get('p') ?? '';
  const secret = params.get('s') ?? '';
  if (!/^[0-9a-f]{32}$/.test(pairId) || !/^[A-Za-z0-9_-]{43,}$/.test(secret)) return null;
  // t=any only when the daemon allows LAN http; anything else is private.
  const privateOnly = params.get('t') !== 'any';
  return { kind: 'link', pairId, secret, urls: splitUrls(params.get('urls') ?? ''), privateOnly };
}

// isTypedCodeUrl: where a typed pairing code may go — https only (the
// certificate says who receives it), or this device itself. Not a tailnet
// http address: the phone cannot tell that Tailscale is carrying it.
export function isTypedCodeUrl(u: string): boolean {
  const n = normalizeBaseUrl(u);
  if (!n) return false;
  const h = hostOf(n);
  return n.startsWith('https://') || h === 'localhost' || h.startsWith('127.');
}

// isPrivateUrl: a transport nobody on the phone's network can read — https,
// or a tailnet address or MagicDNS name (WireGuard).
export function isPrivateUrl(u: string): boolean {
  const n = normalizeBaseUrl(u);
  return !!n && (n.startsWith('https://') || isTailnetUrl(n));
}

// transportOf says in words what carries a connection, for the settings screen.
export function transportOf(u: string | null): { label: string; private: boolean } {
  if (!u) return { label: '—', private: false };
  const n = normalizeBaseUrl(u);
  const h = hostOf(n);
  if (n.startsWith('https://')) return { label: 'https — encrypted', private: true };
  if (isTailnetUrl(n)) return { label: 'tailnet — encrypted (WireGuard)', private: true };
  if (h === 'localhost' || h.startsWith('127.')) return { label: 'this device', private: true };
  return { label: 'LAN http — readable by anyone on this network', private: false };
}

// splitUrls reads the comma-joined list a pairing link carries.
export function splitUrls(joined: string): string[] {
  return orderCandidates(joined.split(','));
}

function cleanCode(s: string): string {
  const c = s.toUpperCase().replace(/[\s-]/g, '');
  return /^[A-Z0-9]{4,16}$/.test(c) ? c : '';
}

function hostOf(u: string): string {
  return u.replace(/^https?:\/\//i, '').split(/[/:]/)[0].toLowerCase();
}

// isTailnetUrl: a tailnet address (100.64.0.0/10) or MagicDNS name, which
// WireGuard protects and which work from any network the phone is on.
export function isTailnetUrl(u: string): boolean {
  const h = hostOf(u);
  if (h.endsWith('.ts.net')) return true;
  const m = /^100\.(\d+)\.\d+\.\d+$/.exec(h);
  return !!m && Number(m[1]) >= 64 && Number(m[1]) <= 127;
}

function isLocalOnly(u: string): boolean {
  const h = hostOf(u);
  return h.endsWith('.local') || h === 'localhost' || h.startsWith('127.');
}

// orderPairedCandidates is where a paired phone looks for its daemon:
//  - the URL that last worked first, unless a rule below drops it;
//  - then https URLs, then tailnet addresses, then LAN addresses — the
//    tailnet before the LAN because a LAN address may belong to anyone on
//    a network the phone has never seen;
//  - never an mDNS name or localhost: a phone does not go looking for
//    karmax.local on whatever network it happens to be on;
//  - never http for a host that has an https URL: no falling back from
//    https to http.
//  - while the daemon requires private transport (privateOnly), only https
//    and tailnet addresses.
export function orderPairedCandidates(urls: readonly string[], lastGood?: string | null, privateOnly = true): string[] {
  const all = orderCandidates(urls).filter((u) => !isLocalOnly(u) && (!privateOnly || isPrivateUrl(u)));
  const httpsHosts = new Set(all.filter((u) => u.startsWith('https://')).map(hostOf));
  const allowed = all.filter((u) => u.startsWith('https://') || !httpsHosts.has(hostOf(u)));
  const rank = (u: string) => (u.startsWith('https://') ? 0 : isTailnetUrl(u) ? 1 : 2);
  const sorted = [...allowed].sort((a, b) => rank(a) - rank(b));
  const last = lastGood ? normalizeBaseUrl(lastGood) : '';
  return last && sorted.includes(last) ? [last, ...sorted.filter((u) => u !== last)] : sorted;
}
