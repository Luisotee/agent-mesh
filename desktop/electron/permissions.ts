/**
 * What the page may ask Chromium for. The page is ours and loads nothing from outside, so it has little use for permissions:
 *   - writing to the clipboard (a copy button, `navigator.clipboard.writeText` on a click; refusing it made every copy button fail);
 *   - the microphone, audio only (a voice message, a recording): never the camera;
 *   - screen capture, only while a recording is starting or running (`recording`: main's own record of what the page told it),
 *     which is how Windows' system audio is reached (`display-capture` with `audio: 'loopback'`, see `recorder.ts`).
 * Everything else is refused.
 */
export const allowsPermission = (permission: string, opts: { mediaTypes?: readonly string[]; recording?: boolean } = {}): boolean => {
  if (permission === 'clipboard-sanitized-write') return true
  if (permission === 'media') return !!opts.mediaTypes?.length && opts.mediaTypes.every((t) => t === 'audio')
  if (permission === 'display-capture') return opts.recording === true
  return false
}
