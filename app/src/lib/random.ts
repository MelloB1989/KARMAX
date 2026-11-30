// newNonce is 32 random bytes as hex, from the platform's secure random
// source: Expo's native uuidv4 (SecRandom on iOS, SecureRandom on Android),
// or WebCrypto where there is one. Never Math.random: with no secure source
// it throws, and the caller does not connect.
type RandomSource = { uuidv4?: () => string; getRandomValues?: (a: Uint8Array) => Uint8Array };

export function newNonce(src: RandomSource = platformRandom()): string {
  if (src.getRandomValues) {
    const b = src.getRandomValues(new Uint8Array(32));
    let s = '';
    for (const x of b) s += x.toString(16).padStart(2, '0');
    return s;
  }
  if (src.uuidv4) {
    // Two v4 uuids carry 244 random bits.
    const hex = (src.uuidv4() + src.uuidv4()).replace(/-/g, '').toLowerCase();
    if (/^[0-9a-f]{64}$/.test(hex)) return hex;
  }
  throw new Error('no secure random source on this device');
}

function platformRandom(): RandomSource {
  const g = globalThis as unknown as {
    expo?: { uuidv4?: () => string };
    crypto?: { getRandomValues?: (a: Uint8Array) => Uint8Array };
  };
  const getRandomValues = g.crypto?.getRandomValues?.bind(g.crypto);
  return { uuidv4: g.expo?.uuidv4, getRandomValues };
}
