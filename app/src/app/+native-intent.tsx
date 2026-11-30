import { parsePairLink } from '@/lib/urls';
import { useConnection } from '@/stores/connection';

// The pairing QR code (`karmax device pair`) holds karmax://pair?code=…&urls=…
// Scanning it with the camera opens the app here. Pairing is not a tab, so the
// link is not routed: it is handed to the connection store, which pairs, and
// the app opens on config, where the result shows.
export function redirectSystemPath({ path }: { path: string; initial: boolean }): string | null {
  try {
    const bare = path.replace(/^karmax:\/\//i, '').replace(/^\/+/, '');
    if (/^pair(\?|$)/i.test(bare)) {
      const link = parsePairLink(`karmax://${bare}`);
      if (link) useConnection.getState().requestPair(link);
      return '/settings';
    }
  } catch {
    // never crash on an odd link; fall through to normal routing
  }
  return path;
}
