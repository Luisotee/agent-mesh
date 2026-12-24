/**
 * Files in a prompt: the composer stores each on the agent's host (`AddAttachment`), and the prompt names the path on a line of
 * its own, `[image: <path>]` for an image and `[file: <path>]` for any other file, which the CLI reads with its file tool.
 * Thumbnails are cached locally in `thumbs`; images sent from another device or before a restart are fetched lazily via
 * `GetAttachment` (`fetchThumb`). A paste or drop into an agent's terminal is stored the same way and its path typed
 * (`terminalAttachText`).
 */
import { Code, ConnectError } from '@connectrpc/connect'
import { getAttachment, type MeshClient } from './actions'

/** The images the host knows by their bytes, by type, with the extension it wants. */
export const IMAGE_TYPES: Record<string, string> = { 'image/png': '.png', 'image/jpeg': '.jpg', 'image/gif': '.gif', 'image/webp': '.webp' }
export const MAX_ATTACHMENT = 10 << 20

const IMAGE_EXT = /\.(png|jpe?g|gif|webp)$/i

/** Whether a file name or path is an image the host checks the bytes of. */
export const isImagePath = (path: string): boolean => IMAGE_EXT.test(path)

/** Why a file can't go in a prompt, or '' when it can. */
export function attachProblem(f: { size: number }): string {
  if (f.size > MAX_ATTACHMENT) return 'A file is at most 10 MB.'
  if (f.size === 0) return 'That file is empty.'
  return ''
}

/**
 * The name the host is sent: an image's by its type (the host checks the bytes against the extension, so a screenshot named
 * "image" or ".hidden" still gets .png), any other file's as it is.
 */
export function attachName(f: { name: string; type: string }): string {
  const ext = IMAGE_TYPES[f.type]
  if (!ext) return f.name || 'file'
  const base = f.name.replace(/\.[^./\\]*$/, '') || 'image'
  return base + ext
}

/**
 * The files a paste carries as attachments. A clipboard that holds text as well as only images (a spreadsheet or Word selection,
 * a browser's copy of an image with its alt text) is a text paste, so its text is kept; one with a file that is not an image
 * (a file copied in the file manager, which also carries its name as text) is a file paste.
 */
export function pastedFiles(data: DataTransfer | null): File[] {
  const files = [...(data?.files ?? [])]
  if (files.length === 0) return []
  if (data!.getData('text/plain') && files.every((f) => Object.hasOwn(IMAGE_TYPES, f.type.toLowerCase()) || isImagePath(f.name))) return []
  return files
}

export const imageRef = (path: string) => `[image: ${path}]`
export const fileRef = (path: string) => `[file: ${path}]`
/** The prompt line for a stored attachment, by what the path is. */
export const attachRef = (path: string) => (isImagePath(path) ? imageRef(path) : fileRef(path))

const REF = /^\[(?:image|file): (.+)\]$/

/** The name a chip shows for a host path: its last part; a stored one (`i<10>-name`) has its spaces and parentheses back. */
export function shownName(path: string): string {
  const base = path.split(/[\\/]/).pop() ?? path
  return /^i[a-z0-9]{10}-/.test(base) ? base.replaceAll('+', ' ').replaceAll('=', '(').replaceAll(',', ')') : base
}

/** A prompt's attachment paths (images and other files) and the rest of its text. */
export function splitImages(text: string): { paths: string[]; text: string } {
  const paths: string[] = []
  const rest = text.split('\n').filter((l) => {
    const m = REF.exec(l.trim())
    if (m) paths.push(m[1]!)
    return !m
  })
  return { paths, text: rest.join('\n').replace(/^\s+/, '') }
}

/** The longest side of a thumbnail: the chat shows them at most 240 × 160 px. */
const THUMB_SIDE = 320

/**
 * A small preview of an image file as a data URL, or '' when it can't be read. The whole file is never turned into a data
 * URL: an `<img>` of a 4K screenshot is decoded at full size (33 MB of bitmap for a 3 MB file, shown at 40 px), and the
 * memory journal on Windows showed jumps of 220 to 426 MB in a renderer whose JS heap stayed under 70 MB.
 */
export async function thumbnail(file: Blob): Promise<string> {
  try {
    const bitmap = await createImageBitmap(file)
    try {
      const scale = Math.min(1, THUMB_SIDE / Math.max(bitmap.width, bitmap.height))
      const canvas = document.createElement('canvas')
      canvas.width = Math.max(1, Math.round(bitmap.width * scale))
      canvas.height = Math.max(1, Math.round(bitmap.height * scale))
      const ctx = canvas.getContext('2d')
      if (!ctx) return ''
      ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height)
      return canvas.toDataURL('image/webp', 0.8)
    } finally {
      bitmap.close()
    }
  } catch {
    return ''
  }
}

/** The thumbnails of the images this device sent, by their host path (data URLs: the page's CSP allows them). */
export const thumbs = new Map<string, string>()

/** At most this many thumbnails are kept, and this many characters of them (a data URL of a 10 MB image is 13 MB). */
export const MAX_THUMBS = 40
export const MAX_THUMB_CHARS = 16_000_000

/** Keeps a thumbnail, dropping the oldest past `MAX_THUMBS` or `MAX_THUMB_CHARS` (the new one stays). */
export function keepThumb(path: string, url: string): void {
  const suffix = `\0${path}`
  for (const k of missedThumbs) {
    if (k.endsWith(suffix)) missedThumbs.delete(k)
  }
  thumbs.delete(path)
  thumbs.set(path, url)
  let size = 0
  for (const u of thumbs.values()) size += u.length
  for (const k of [...thumbs.keys()]) {
    if (thumbs.size <= 1 || (thumbs.size <= MAX_THUMBS && size <= MAX_THUMB_CHARS)) break
    size -= thumbs.get(k)!.length
    thumbs.delete(k)
  }
}

const pendingThumbs = new Map<string, Promise<string>>()
const missedThumbs = new Set<string>()
const MAX_MISSED_THUMBS = 200

function rememberMiss(key: string): void {
  missedThumbs.delete(key)
  missedThumbs.add(key)
  if (missedThumbs.size > MAX_MISSED_THUMBS) {
    const oldest = missedThumbs.values().next().value
    if (oldest !== undefined) missedThumbs.delete(oldest)
  }
}

/**
 * Fetches a stored image attachment from the agent's host (`GetAttachment`), scales it into a small data URL thumbnail,
 * and caches it in `thumbs`. Concurrent callers share one request, and failed/refused paths are remembered so chips for
 * paths outside the attachments folder do not retry on every render.
 */
export function fetchThumb(client: MeshClient, agentId: string, path: string): Promise<string> {
  const cached = thumbs.get(path)
  if (cached) return Promise.resolve(cached)
  if (!isImagePath(path)) return Promise.resolve('')
  const key = `${agentId}\0${path}`
  if (missedThumbs.has(key)) return Promise.resolve('')
  const existing = pendingThumbs.get(key)
  if (existing) return existing
  const p = getAttachment(client, agentId, path)
    .then(async (res) => {
      if (!res.data || res.data.length === 0) {
        rememberMiss(key)
        return ''
      }
      const url = await thumbnail(new Blob([new Uint8Array(res.data)], { type: res.mimeType || 'image/png' }))
      if (!url) {
        rememberMiss(key)
        return ''
      }
      keepThumb(path, url)
      return url
    })
    .catch((err) => {
      if (
        err instanceof ConnectError &&
        (err.code === Code.NotFound ||
          err.code === Code.InvalidArgument ||
          err.code === Code.PermissionDenied ||
          err.code === Code.FailedPrecondition)
      ) {
        rememberMiss(key)
      }
      return ''
    })
    .finally(() => {
      pendingThumbs.delete(key)
    })
  pendingThumbs.set(key, p)
  return p
}

/**
 * Why an agent's CLI can't take attachments in a prompt, or '' when it can. Claude Code reads an image or any file with its
 * Read tool, agy with read_file (verified live on 1.5.27 for an outside-workspace PNG), and OpenCode reads the `@path`
 * mention a stored file is typed as (checked live on 1.19.6); Copilot's, Codex's and Cursor's are not checked yet.
 */
export function imagesUnsupported(kind: string): string {
  return kind === 'claude' || kind === 'agy' || kind === 'opencode' ? '' : `Attachments aren't available for ${kind} yet: its CLI reading a file isn't checked.`
}

/**
 * What is typed into an agent's terminal for a file stored on the host: Claude Code takes the path itself (it attaches an
 * image path, and reads any other file when asked), the other CLIs their `@path` mention (Gemini CLI, OpenCode and Copilot all
 * read a file by it). A backslash in a POSIX path and a space in either are escaped with a backslash, as their prompts
 * take it (a Windows path keeps its backslashes). A trailing space ends the mention.
 */
export function terminalAttachText(kind: string, path: string): string {
  const win = /^[A-Za-z]:[\\/]|^\\\\/.test(path)
  const p = (win ? path : path.replace(/\\/g, '\\\\')).replace(/ /g, '\\ ')
  return (kind === 'claude' ? p : `@${p}`) + ' '
}

/** Why an agent's conversation can't be rewound from the app, or '' when it can (`RewindAgent`: Claude Code and agy
 * cut a copy of the session DB/file; OpenCode types `/undo` once per prompt). */
export function rewindUnsupported(kind: string): string {
  return kind === 'claude' || kind === 'agy' || kind === 'opencode' ? '' : `Rewind isn't available for ${kind}: use its terminal.`
}
