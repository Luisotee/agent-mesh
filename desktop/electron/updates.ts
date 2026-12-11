/**
 * What the app needs of an updater (`electron-updater`'s `autoUpdater`): look for a newer release, download it, and
 * install it when told. `autoInstallOnAppQuit` is turned off so it never installs by itself; `installerPath` (its
 * downloaded file) is read to install only the file that was verified.
 */
export interface Updater {
  checkForUpdates(): Promise<{ downloadPromise?: Promise<unknown> | null; updateInfo?: { version?: string } } | null | undefined>
  autoInstallOnAppQuit?: boolean
  readonly installerPath?: string | null
  install?(isSilent?: boolean, isForceRunAfter?: boolean): boolean
}

/** What a manual check reports: the version found, and the one downloaded and verified (installs on quit). */
export interface UpdateCheck {
  checking: boolean
  available?: string
  downloaded?: string
  /** The last check's failure (offline, no release, a failed verification): a manual check shows it instead of saying up to date. */
  error?: string
}

export type UpdateHandle = (() => void) & {
  /** Runs one check now (the timer's check, on demand): what it found, once settled. */
  checkNow: () => Promise<UpdateCheck>
  /** What is known now, without starting a check. */
  status: () => UpdateCheck
}

export const CHECK_EVERY_MS = 6 * 60 * 60 * 1000

/** The NSIS installer's uninstaller (`Uninstall ${productFilename}.exe`, electron-builder's NSIS template) sits beside the exe of an installed app, and of nothing else. */
export const NSIS_UNINSTALLER = 'Uninstall agent-mesh.exe'

/**
 * Whether this install can update itself the way the docs say: the NSIS installer (Windows, `nsis`: the uninstaller is
 * beside the exe) and the AppImage (Linux). A deb would be installed by electron-updater as root (`dpkg -i` through
 * pkexec), macOS can't (Squirrel.Mac needs a Developer ID signature and the zips are only ad-hoc signed: `macupdate.ts` links to the release page instead), and the Windows zip carries the same update config as
 * the installer (electron-builder writes it into the folder both are made from), so it would install a second copy:
 * none of those looks for updates. A deb is updated by the package manager, a macOS or Windows zip by a new download.
 */
export function canSelfUpdate(platform: string, env: { APPIMAGE?: string }, nsis: boolean): boolean {
  if (platform === 'win32') return nsis
  if (platform === 'linux') return !!env.APPIMAGE
  return false
}

/**
 * Looks for a newer release now and then every few hours, in an installed app only: a dev or test run (not packaged, or
 * with a user-data dir of its own) must never fetch an update or touch the user's real install. A failed check or
 * download (offline, no release yet, a release missing this platform's installer) is logged and nothing more: every
 * promise the updater hands back is awaited here, because one left alone would crash the main process.
 *
 * electron-updater checks a download only against the sha512 in `latest.yml`, which sits in the same GitHub release, so
 * it never installs by itself here: `verify` (the release's minisign signature, `releasesig.ts`) must pass for the
 * downloaded file first. Only then is it installed when the app quits (`onQuit`, as electron-updater's own handler
 * does) and `notify` says it is ready. A failed verification is logged, quietly, and the next check tries again.
 * Returns how to stop.
 */
export function startUpdates(o: {
  packaged: boolean
  isolated: boolean
  platform: string
  env: { APPIMAGE?: string }
  /** Windows: this is an NSIS install (`NSIS_UNINSTALLER` beside the exe), not the unzipped zip. */
  nsis: boolean
  load: () => Promise<Updater>
  log: (m: string) => void
  notify?: (version: string) => void
  /** Throws unless files (what was downloaded) are this version's signed installer; returns its SHA-256 (hex). */
  verify: (version: string, files: string[]) => Promise<string>
  /** Whether file still has this SHA-256 (hex), read at quit, synchronously. */
  unchanged: (file: string, sha256: string) => boolean
  /** Runs fn once as the app quits, with its exit code (Electron's `quit` event). */
  onQuit: (fn: (exitCode: number) => void) => void
  everyMs?: number
}): UpdateHandle {
  const idle: UpdateHandle = Object.assign(() => {}, {
    checkNow: async (): Promise<UpdateCheck> => ({ checking: false }),
    status: (): UpdateCheck => ({ checking: false }),
  })
  if (!o.packaged || o.isolated || !canSelfUpdate(o.platform, o.env, o.nsis)) return idle
  let stopped = false
  let checking = false
  // The check running now, if one is: a manual check while it runs awaits it instead of starting over, so the
  // button reads what the check found once settled, and the timer never stacks a second check on the first.
  let inFlight: Promise<UpdateCheck> | undefined
  let told: string | undefined
  // The file that passed verification, and the updater that downloaded it: what the quit handler may install.
  let verified: { updater: Updater; file: string; sha256: string } | undefined
  let armed = false
  let lastError: string | undefined
  const status = (): UpdateCheck => ({
    checking,
    ...(told ? { available: told } : {}),
    ...(verified ? { downloaded: told } : {}),
    ...(lastError ? { error: lastError } : {}),
  })
  const run = async (): Promise<UpdateCheck> => {
    checking = true
    try {
      const updater = await o.load()
      if (!stopped) {
        updater.autoInstallOnAppQuit = false
        const found = await updater.checkForUpdates()
        if (found?.downloadPromise && !stopped) {
          // A verified file stays installable while a later check runs (a failed re-check, offline say, doesn't
          // undo it): the quit handler installs it only if it is still the downloaded file, with the same bytes.
          const got = await found.downloadPromise
          if (!stopped) {
            const files = Array.isArray(got) ? got.filter((f): f is string => typeof f === 'string') : []
            const version = found.updateInfo?.version ?? ''
            const sha256 = await o.verify(version, files)
            if (!stopped) {
              verified = { updater, file: files[0]!, sha256 }
              if (!armed) {
                armed = true
                o.onQuit((code) => {
                  const v = verified
                  // electron-updater's own rule: install on a clean quit only, and only the file that was verified.
                  if (code !== 0 || !v || v.updater.installerPath !== v.file || !o.unchanged(v.file, v.sha256)) return
                  v.updater.install?.(true, false)
                })
              }
              // A later check finds the same cached download again: say it once.
              if (version !== told) o.notify?.(version)
              told = version
            }
          }
        }
      }
      lastError = undefined
    } catch (e) {
      lastError = e instanceof Error ? e.message : String(e)
      o.log(`update check failed: ${lastError}`)
    } finally {
      checking = false
    }
    // Read after the finally: a return above would have said checking still.
    return status()
  }
  // Shares the running check: every early return above stays inside the try, so this resolves settled.
  const check = (): Promise<UpdateCheck> => {
    if (inFlight) return inFlight
    const p = run()
    inFlight = p
    const clear = () => {
      if (inFlight === p) inFlight = undefined
    }
    p.then(clear, clear)
    return p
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
