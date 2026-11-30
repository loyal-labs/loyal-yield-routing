const AVATAR_BASE = "/wallet-workspace/facelift/referrals/avatars";

export const REFERRAL_AVATAR_COUNT = 24;

// FNV-1a 32-bit hash followed by a Murmur3 avalanche finalizer so similar
// seeds (e.g. short wallet labels bound on the same day) spread uniformly
// across all 24 mascot avatars while staying stable across renders and reloads.
export function referralAvatarIndex(seed: string): number {
  let hash = 0x811c9dc5;
  for (let i = 0; i < seed.length; i += 1) {
    hash ^= seed.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  hash ^= hash >>> 16;
  hash = Math.imul(hash, 0x85ebca6b);
  hash ^= hash >>> 13;
  hash = Math.imul(hash, 0xc2b2ae35);
  hash ^= hash >>> 16;
  return (hash >>> 0) % REFERRAL_AVATAR_COUNT;
}

export function referralAvatarSrc(seed: string): string {
  const number = String(referralAvatarIndex(seed) + 1).padStart(2, "0");
  return `${AVATAR_BASE}/avatar-${number}.svg`;
}
