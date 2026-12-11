/**
 * macOS tells the user a newer release exists and links to its page; it never downloads or installs one. Squirrel.Mac,
 * which electron-updater uses there, only applies an update to an app signed with a Developer ID (electron-builder:
 * "macOS application must be signed in order for auto updating to work"), and the macOS zips carry only an ad-hoc
 * signature (no paid Apple account), so a new version is a new download. The check reads GitHub's public releases list
 * (pre-releases included, as the updater of the other platforms does) and runs every `CHECK_EVERY_MS`.
 */
import { CHECK_EVERY_MS } from './updates.js'

export const RELEASES_API = 'https://api.github.com/repos/Luisotee/agent-mesh/releases?per_page=10'
const TAG_PAGE = 'https://github.com/Luisotee/agent-mesh/releases/tag/'

export interface Release {
  version: string
  /** The release tag verbatim (`v1.2.3`): the assets' names and URL carry it. */
  tag: string
  url: string
}

type Parsed = { core: [number, number, number]; pre: string }

function parse(v: string): Parsed | undefined {
  const m = /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(v.trim())
  return m ? { core: [Number(m[1]), Number(m[2]), Number(m[3])], pre: m[4] ?? '' } : undefined
}

/** Whether version a is newer than b (semver precedence; a pre-release sorts below its release, and two compare by their text). Unparseable: not newer. */
export function isNewer(a: string, b: string): boolean {
  const x = parse(a)
  const y = parse(b)
  if (!x || !y) return false
  for (let i = 0; i < 3; i++) {
    if (x.core[i] !== y.core[i]) return x.core[i]! > y.core[i]!
  }
  if (x.pre === y.pre) return false
  if (x.pre === '') return true
  if (y.pre === '') return false
  return x.pre.localeCompare(y.pre, 'en', { numeric: true }) > 0
}

/** The newest published release in GitHub's list, not a draft: its version (the tag without `v`) and its page. Anything that isn't a release list gives none. */
export function newestRelease(list: unknown): Release | undefined {
  if (!Array.isArray(list)) return undefined
  let best: Release | undefined
  for (const r of list) {
    if (!r || typeof r !== 'object' || (r as { draft?: unknown }).draft === true) continue
    const tag = (r as { tag_name?: unknown }).tag_name
    if (typeof tag !== 'string' || !parse(tag)) continue
    const version = tag.replace(/^v/, '')
    if (!best || isNewer(version, best.version)) best = { version, tag, url: TAG_PAGE + encodeURIComponent(tag) }
  }
  return best
}

/** What a manual release check reports: the newest release seen, if newer than this app. */
export interface ReleaseCheck {
  checking: boolean
  latest?: Release
}

export type ReleaseHandle = (() => void) & {
  /** Runs one check now (the timer's check, on demand): what it found, once settled. */
  checkNow: () => Promise<ReleaseCheck>
  /** What is known now, without starting a check. */
  status: () => ReleaseCheck
}

/** Looks for a newer release at start and every few hours on a packaged, non-isolated macOS app; tells once per version. Returns the stop function. */
export function startReleaseWatch(o: {
  packaged: boolean
  isolated: boolean
  platform: string
  current: string
  fetchJson: (url: string) => Promise<unknown>
  notify: (release: Release) => void
  log: (message: string) => void
  everyMs?: number
}): ReleaseHandle {
  const idle: ReleaseHandle = Object.assign(() => {}, {
    checkNow: async (): Promise<ReleaseCheck> => ({ checking: false }),
    status: (): ReleaseCheck => ({ checking: false }),
  })
  if (o.platform !== 'darwin' || !o.packaged || o.isolated) return idle
  let told: string | undefined
  let stopped = false
  let checking = false
  let latest: Release | undefined
  const status = (): ReleaseCheck => ({ checking, ...(latest ? { latest } : {}) })
  const check = async (): Promise<ReleaseCheck> => {
    if (checking) return status()
    checking = true
    try {
      const found = newestRelease(await o.fetchJson(RELEASES_API))
      if (stopped || !found || !isNewer(found.version, o.current)) return status()
      latest = found
      if (found.version === told) return status()
      told = found.version
      o.notify(found)
      return status()
    } catch (e) {
      o.log(`release check failed: ${e instanceof Error ? e.message : String(e)}`)
      return status()
    } finally {
      checking = false
    }
  }
  void check()
  const timer = setInterval(() => void check(), o.everyMs ?? CHECK_EVERY_MS)
  timer.unref()
  const stop = () => {
    stopped = true
    clearInterval(timer)
  }
  return Object.assign(stop, { checkNow: check, status })
}
