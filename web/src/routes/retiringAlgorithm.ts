const RETIRING: readonly string[] = ['ecdsa-p256', 'ed25519'];

/**
 * retiringHint is the notice under a key-algorithm control: NIST's transition
 * schedule (2026-12-30) deprecates P-256 and Ed25519 and disallows them for new
 * signatures after 2027. It is undefined when none of the chosen ones is
 * affected.
 */
export function retiringHint(chosen: readonly string[], replacement: string): string | undefined {
  const affected = RETIRING.filter((algorithm) => chosen.includes(algorithm));
  return affected.length === 0
    ? undefined
    : `NIST deprecates ${affected.join(' and ')} and disallows new signatures with ${affected.length === 1 ? 'it' : 'them'} after 31 December 2027. Prefer ${replacement}.`;
}
