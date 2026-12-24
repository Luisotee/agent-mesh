// Kept apart from hosted.ts so the sign-in screen can read a link without importing the WebAssembly client's assets
// (they exist only in the hosted build).

/** The sign-in a link holds: a pairing link, or the hosted page's own `#pair=<code>&r=<relay>` (whole or the fragment). */
export function codeOf(link: string): { code: string; relay: string } | undefined {
  const hash = link.includes('#') ? link.slice(link.indexOf('#') + 1) : link
  const q = new URLSearchParams(hash)
  const code = q.get('pair')
  const relay = q.get('r')
  return code && relay && !code.startsWith('amp_') ? { code, relay } : undefined
}
