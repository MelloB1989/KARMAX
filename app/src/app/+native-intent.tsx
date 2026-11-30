import { parsePairLink } from '@/lib/urls';
import { useConnection } from '@/stores/connection';

// The pairing QR code (`karmax device pair`) holds karmax://pair?code=…&urls=…
// Scanning it with the camera opens the app here. Anyone can make such a link
// (a web page, a message), so it pairs nothing by itself: it only fills in
// the pairing card on config, which shows the hosts it names and waits for
// the person to confirm — and refuses while this phone is already paired.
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
