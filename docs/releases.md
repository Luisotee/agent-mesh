# Releases

agent-mesh publishes GitHub Releases built on GitHub's hosted runners (this repo is public, so they are free): CI runs the checks, not the release (see `CONTRIBUTING.md`), and one manual workflow builds every file of a release from the release commit. This file is the runbook. **Publishing is the maintainer's**: `scripts/release.sh` fetches the builds, checks them, checksums and signs; it never tags, uploads or creates a release. No signing key, password or private note goes to GitHub, neither as an Actions secret nor in a log: signing stays on the maintainer's machine through the stored secrets, as before. `v0.1.0` and `v0.1.1` are pre-releases; `v0.1.2` and `v0.2.0` are full releases (see "Publish").

## Versioning

Tags are `vMAJOR.MINOR.PATCH` (a pre-release may be `v1.2.3-rc1`), on a merge to `main`. `mesh version` and `meshd`'s hello answer print the tag in a released binary (`scripts/release.sh` stamps `daemon/internal/version.Version` with `-ldflags -X`); a checkout installed by `install.sh` prints `<release>-dev` (the version in `release/VERSION`, such as `0.6.2-dev`: a `-dev` build never updates itself, and the defaults feed's `min_version` reads it as that release), and a plain `go build` prints `0.1.0-dev`.

The API's major (`ProtocolVersion`) changes only with a deliberate break, and `buf breaking` fails a PR that changes the schemas against `main`.

## Build

```bash
git checkout main && git pull
scripts/release.sh --version v0.2.0 --out ~/agent-mesh-dist/v0.2.0 --github --apps \
  --sign-secret release-minisign-key --android-secret release-android-signing
```

`--github` is the normal way a release is built ("Build on GitHub's runners", below). A bare local build (`--sign-key ~/.config/agent-mesh-release/minisign.key --android-keystore … --android-password-file …`, no `--github`, no `--remote`) still means what it always meant, and with `--apps` a local or `--remote` build takes its Mac `.dmg`s from the same workflow with `parts=macos` (`--run <id>` names the run there too).

Put `--out` outside the checkout. Under `~/agent-mesh-dist/` the script keeps only the newest two build folders (each about 0.5 GB with the apps) and removes older ones that hold a `SHA256SUMS`. It refuses a dirty tree unless `--allow-dirty`, warns when `HEAD` is not the version's tag, and refuses a signed build without the release's notes (`daemon/share/notes/<version>.md`, with `shared/notes/notes.json` current by `scripts/notes.py`) and while a language lacks a text (`scripts/lang.py translate all`, `docs/languages.md`). It builds `linux/amd64` and `linux/arm64` with `CGO_ENABLED=0 -trimpath` and the Tailscale tags the installer also uses; with `--apps` it also builds the apps (below), after checking that `release/VERSION` and Android's `versionName` are the release's. Bump Android's `versionCode` by one in the same commit: Android installs an APK over an installed one only when its `versionCode` is higher. It writes:

```
agent-mesh_v0.2.0_linux_amd64.tar.gz
agent-mesh_v0.2.0_linux_arm64.tar.gz
agent-mesh_v0.2.0_darwin_amd64.tar.gz, agent-mesh_v0.2.0_darwin_arm64.tar.gz  (macOS)
agent-mesh_v0.2.0_windows_amd64.zip, agent-mesh_v0.2.0_windows_arm64.zip      (Windows: bin\mesh.exe service install)
agent-mesh-desktop_0.2.0_amd64.deb, _arm64.deb, agent-mesh-0.2.0.AppImage, -arm64.AppImage,
  latest-linux.yml, latest-linux-arm64.yml                                     (--apps: the Linux desktop)
agent-mesh-Setup-0.2.0.exe (x64 and arm64), agent-mesh-0.2.0-win.zip, -arm64-win.zip,
  latest.yml                                                                   (--apps: Windows, with the daemon)
agent-mesh_v0.2.0_android.apk                                                  (--apps: signed with the release keystore)
agent-mesh_v0.2.0_android.aab                                                  (--apps: the bundle Google Play takes, same key)
agent-mesh-0.2.0-mac-arm64.dmg, agent-mesh-0.2.0-mac-x64.dmg                    (--apps: the macOS desktop, ad-hoc signed)
agent-mesh-android.apk, agent-mesh-windows-setup.exe,
  agent-mesh-linux-amd64.deb, agent-mesh-linux-amd64.AppImage,
  agent-mesh-macos-arm64.dmg, agent-mesh-macos-x64.dmg                         (--apps: copies under names that never change, for the website)
SHA256SUMS
SHA256SUMS.minisig
```

Each archive is one folder with `bin/{meshd,mesh,mesh-term,mesh-relay}`, `share/` (the protocol, the skills and the built-in/bundled plugins), `packaging/systemd/`, `rules/`, `install.sh`, `README.md` and `LICENSE`. `SHA256SUMS` lists every file, the apps included, and is computed after they are final, so the one signature vouches for all of them. The `latest*.yml` files are what the Electron app, up to v0.6.15, reads to update itself to this one ([below](#from-the-electron-app)); upload them with the rest, in every release.

`--no-sign` builds an unverified test archive. A real release is signed with `minisign` (`apt install minisign`, `brew install minisign`, or from [jedisct1/minisign](https://jedisct1.github.io/minisign/); without sudo, `apt-get download minisign && dpkg -x minisign_*.deb x` and copy `x/usr/bin/minisign` into `~/.local/bin`); the secret key stays off the repo. The installer and verifier accept minisign only (a `.sig` from cosign is refused: it cannot be verified against the pinned key here).

## Build on GitHub's runners

`scripts/release.sh --github` dispatches `.github/workflows/release-build.yml` (manual runs only: never a pull request, a push or a tag from outside; `contents: read`; no secrets) for the release commit, waits for it, fetches the files and only then signs them here. One command still does the whole release, and the slowest job sets the wait. Without `--apps` it fetches the daemon archives alone (`parts=daemon`).

- **The jobs.** Seven, in parallel, each calling this repo's scripts and uploading one `release-<part>` artifact (kept 7 days): `daemon` (the six archives, cross-compiled on `ubuntu-24.04`), `linux-x86_64` and `linux-aarch64` (the deb, AppImage and `latest-linux*.yml`; both built on x86-64 runners against `app/packaging/tools.sh`'s pinned Debian 12 sysroot, so the files still run on distros as old as Debian 12, not on the runner's newer libraries), `windows` (x64 and arm64 in one job, because one installer holds both), `android` (the unsigned APK and AAB; x86-64, so no box64), and the two Macs (`macos-15` arm64, `macos-15-intel` x64, via `app/packaging/macos/build.sh`: pinned Rust and Zig, pack, mount/codesign rehearsal, a photographed launch as a separate picture artifact, so a release artifact holds only release files). The Linux jobs run `scripts/setup-build-host.sh <part>`, so they get the build server's versions (Go from `daemon/go.mod`, Node 22.24.0, pnpm 11.24.0 pinned, Rust from `release/rust-version`, JDK 21, SDK 37); the Macs use that same Rust pin. No job restores a cache: nothing compiled is reused from another run, so what is signed was compiled from this commit's sources. A `--remote` or local release that still needs its `.dmg`s dispatches the same workflow with `parts=macos` (the two Mac jobs alone).
- **Exactly this commit, whole and untampered.** Before anything is signed, `scripts/release-github.sh` checks: (1) the run is this repo's `release-build.yml`, a `workflow_dispatch` run whose `head_sha` is the full release commit, and every part taken from came from a job that succeeded; (2) each artifact's run and `head_sha` match, and the downloaded zip's SHA-256 equals the digest the API reports for it; (3) each artifact holds exactly the expected file names for its part, plain non-empty files only, unpacked in a fresh folder (with `python3 -I`); (4) against the sources: in all six daemon archives `share/`, `rules/`, `packaging/` (where the format has it), `install.sh`, `install-release.sh`, `README.md`, `LICENSE` and `minisign.pub` must equal this commit's, the archives must hold no entry release.sh does not pack, and every target's `meshd`, `mesh`, `mesh-term` and `mesh-relay` rebuilt here must be byte-identical to the fetched ones (the builds use `-trimpath -buildvcs=false`, so they can be). The `web/` folder inside the archives is the one part check 4 does not compare: it is built by pnpm on the runner, and a local rebuild is not the same build. A check-4 mismatch stops the release before signing and prints both Go versions (this machine's, and the runner's from `daemon/go.mod`) and the differing files.
- **Trust.** We now trust GitHub's runners, the pinned actions (`checkout`, `upload-artifact`, and `setup-go` on the Macs) and the pinned tools they fetch, in place of our build server. Check 4 covers the daemon; the desktop and Android programs are not rebuilt here, so for them the checks (1)–(3) are what stand between a runner and the signature. There are deliberately no GitHub attestations: they would need write permissions and would come from the same GitHub the checks already ask. The fallback's trust is unchanged ("Build on a build host", below).
- **A job that fails, or never gets a machine.** Success is judged per job. A Mac job can end `cancelled` with zero steps after about 15 minutes ("The job was not acquired by Runner of type hosted…") when no runner ever picks it up: that is treated as never started, not as a failed build, and the script pauses and re-runs the failed jobs several times (a real failure at most once); `gh run rerun --failed` needs the whole run to have ended, so the other jobs finish first, and the output says so. A job queued over 10 minutes without a runner is named, with the fallback. Running the same command again re-runs only what failed in the run it finds at this commit. There is no per-part fallback: the fallback is the whole build, `--remote HOST` or a local build, with the Mac `.dmg`s still from this workflow (`parts=macos`); a Mac part has no other source, as today. `--run <id>` names a run to fetch from instead of finding or starting one.
- **Starting the run.** The script dispatches on the current branch when its pushed tip is the release commit; otherwise on a temporary branch `release-build/<version>-<commit>` at exactly this commit, deleted after the fetch. The run's `head_sha` is checked either way, so a branch that moved on cannot sneak another commit's files in. A workflow can only be dispatched once GitHub has seen it, so the first run of a brand-new workflow file needs it merged (or on a pushed branch) first.

## Build on a build host

The fallback when GitHub's runners cannot be used: `--remote HOST` builds the whole release on a Linux host of the knowledge store instead (`mesh ssh --host`), and only the light steps stay here. (It stays also for `mesh offload`.) A release with the apps needs about 3 GB at its peak (Gradle) and the checks of two workers beside it can fill a small machine, which is why the builds moved off ours: builds on the server that also runs the relay have filled its memory and made the relay flap.

```bash
scripts/release.sh --version v0.2.0 --out ~/agent-mesh-dist/v0.2.0 --apps --remote <host> --remote-user mesh-build \
  --sign-secret release-minisign-key --android-secret release-android-signing
```

- **What runs where.** The host clones the pushed commit of `origin` (a public https URL; an unpushed `HEAD` is refused, never a copy of this tree) into a bare mirror and a fresh worktree under `~/agent-mesh-release/<version>-<commit>/` (with its `TMPDIR`/`GOTMPDIR` isolated under `~/$run/tmp`), runs this script there with `--stage` (everything; no key; the Android files left unsigned as `agent-mesh_<version>_android-unsigned.apk` and `.aab`) detached from the connection, and the files come back with `tar`. Run the same command again to re-attach to a build still going or to fetch a finished one; remove that folder on the host to build again. When the build finishes (or fails), the script cleans up `src`, `out`, `tmp` and runs `daemon/internal/hkclean/offload_clean.sh` on the build host (sparing any other live release build). The Android files are signed here, then `SHA256SUMS` is made and signed here. Nothing on the host holds a key.
- **The build host.** A Linux machine (x86-64 or arm64) with an unprivileged build user (no sudo, not in the docker group), `git`, `curl`, `unzip`, `zip`, `rsync`, python3 and a JDK or two, and for the desktop app `gcc`, `cmake` and `pkg-config`; as root `useradd -m mesh-build`, and on arm64 `apt install box64` (the Android resource compiler `aapt2` is an x86-64 program; leave its binfmt entry off, `ln -s /dev/null /etc/binfmt.d/box64.conf`, so nothing else on the host is run through it). Then, as the build user, from a checkout of this repo: `scripts/setup-build-host.sh` installs Go, Node 22 and pnpm, buf, Rust (rustup's minimal toolchain, for `app/`), the Android toolchain and the aapt2 wrapper under `~/.local`, and puts them on the login PATH. The offloaded checks of `mesh offload` use the same user and toolchain.
- **Trust.** The build host's output is what gets signed: a compromised host could ship a binary the signature then vouches for. The script takes only plain files with plain names from the host's tar (no links, no paths) and removes `SHA256SUMS` before writing it, so a bad host can't write outside the release folder, but it can still choose the content. Keep it patched and the build user unprivileged; to check a release, rebuild one linux archive here (`-trimpath` builds are reproducible: `scripts/release.sh` without `--remote` and compare the sha256).

### Signing with the stored secrets

`--sign-secret NAME` and `--android-secret NAME` run `scripts/release-sign.sh` through `mesh secret run`, so the key files can leave this machine. The secrets are `file` secrets (their value reaches the program as a file whose path is in an environment variable; one secret per run):

- `release-minisign-key`: signs `SHA256SUMS` (`release-sign.sh minisign OUT`, variable `MINISIGN_KEY`). The key also signs the defaults feed (`scripts/sign-defaults.sh` still reads the key file).
- `release-android-signing`: one secret holding the keystore and its password together (a run takes one secret and signing needs both), variable `AGENT_MESH_ANDROID_SIGNING_FILE`; `release-sign.sh android OUT VERSION`. The user makes it once from the key files:

```bash
cd ~/.config/agent-mesh-release
tar -cf /tmp/android-signing.tar android-release.p12 android-keystore.password
mesh secret set --name release-android-signing --kind file --from-file /tmp/android-signing.tar \
  --about "agent-mesh Android release keystore and its password in one tar: signs the APK and AAB"
rm /tmp/android-signing.tar
```

Each is approved once as released code (a lead may, once the user turns on `secrets.leads_approve`, which is kept on the knowledge home whichever host's app sets it), from a clean checkout at a commit on `main`:

```bash
mesh secret request --released --name release-minisign-key --program <checkout>/scripts/release-sign.sh --inject-as MINISIGN_KEY --why "sign a release"
mesh secret request --released --name release-android-signing --program <checkout>/scripts/release-sign.sh --inject-as AGENT_MESH_ANDROID_SIGNING_FILE --why "sign the Android apk and aab"
```

`release-sign.sh` never calls `mesh` (a `mesh` inside a secret run would fall back to the device token) and finds its tools in the real home (`~/.local/bin/minisign`, `~/.local/opt/android-sdk`, `~/.local/opt/jdk-21`). It signs `SHA256SUMS` only after every file it lists is present and matches. Until `release-android-signing` exists, pass `--android-keystore` and `--android-password-file` with `--remote`: the same script signs with the key files.

## The keys

They live on the maintainer's machine in `~/.config/agent-mesh-release/` (mode 0700, each file 0600), never in a repo, a message or a log:

- `minisign.key`: the minisign secret key, **without a password** (`minisign -G -W`), so an agent can sign a release unattended. The trade-off: anyone who can read that file can sign a release users' installers will accept. Its public half is `release/minisign.pub`, pinned in the repo (`scripts/install-release.sh --pubkey release/minisign.pub`) and copied into each archive as `minisign.pub` for reference only.
- `cloudflare-pages.env`: the Cloudflare token and account id that `scripts/deploy-pages.sh` publishes the hosted page with ("Publish the page"); the token can edit Pages on that one account and nothing else. The same token may instead be stored as an `env` secret (see "Publish the page") and injected by `mesh secret run`, with the account id passed as `--account-id`.
- `android-release.p12` and `android-keystore.password`: the Android release keystore (PKCS12, alias `agent-mesh`, one password for the store and the key). **Losing it means a new app identity**: Android installs an update only when it is signed with the same key, so every user would have to uninstall and reinstall. Keep a backup off the machine (the knowledge store's secrets: `mesh secret set --kind file --from-file …`, which only the user or the setup agent may run, because meshd reads the file itself; a lead pipes the file in instead: `mesh secret set --kind file … < file`).

## Verify

```bash
scripts/release.sh --verify dist --pubkey release/minisign.pub
```

It checks every SHA-256, verifies the signature over `SHA256SUMS` against the **pinned** public key (the key must be in the repo or given by the user: a public key shipped beside the archive proves nothing), checks that no file is missing or left out of `SHA256SUMS` (with the apps: every desktop file, the `latest*.yml` files, the APK and the AAB) and that the host-arch archive's `bin/mesh version` prints the archive's version. Do this before uploading, and tell users the same command.

The pinned key was generated once with `minisign -G -W -p release/minisign.pub -s ~/.config/agent-mesh-release/minisign.key`. Rotating it means a new commit of `release/minisign.pub` and a note in the release.

## Install from a release

```bash
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/v0.2.0/release/minisign.pub
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/v0.2.0/scripts/install-release.sh
curl -fsSLO https://github.com/Luisotee/agent-mesh/releases/download/v0.2.0/agent-mesh_v0.2.0_linux_amd64.tar.gz
curl -fsSLO https://github.com/Luisotee/agent-mesh/releases/download/v0.2.0/SHA256SUMS
curl -fsSLO https://github.com/Luisotee/agent-mesh/releases/download/v0.2.0/SHA256SUMS.minisig
bash install-release.sh agent-mesh_v0.2.0_linux_amd64.tar.gz \
  --sha256sums SHA256SUMS --minisig SHA256SUMS.minisig --pubkey minisign.pub
```

`scripts/install-release.sh` verifies the signature first (against the pinned key, never a key beside the archive), then the SHA-256 of **this** archive (a `SHA256SUMS` that does not name it is refused), refuses an absolute or `..` path in the archive, extracts it and runs the installer inside, which needs **no Go and no checkout**: it stages `bin/` and `share/` from the tree, installs the systemd units and the links exactly as a checkout install does (files under the installed `share/` that it didn't ship are carried over, and `--uninstall` removes only what it shipped), and takes the same flags after `--` (`--plugin`, `--uninstall`). Unsigned or sum-less archives are refused unless `--yes` (for one you built yourself). The script also ships inside the archive, so a downloaded release can run its own copy.

`install.sh` in an extracted archive does the same directly: a tree with `bin/`, `share/`, `packaging/` and `rules/` but no `daemon/cmd` is installed prebuilt.

## The apps

`--apps` builds them into the release folder, so the maintainer attaches nothing by hand:

- Desktop, Linux and Windows: `app/scripts/package.sh` ([below](#the-desktop-app)), both on Linux: no Windows machine is needed. With `--github` every desktop file (and the daemon, and Android) is built by `.github/workflows/release-build.yml` ("Build on GitHub's runners", above); the Mac `.dmg`s (arm64 and x64) are the one part that needs a Mac to build (GPUI's Metal shaders and libghostty-vt), so two of that workflow's jobs run on GitHub's hosted Macs (manual runs only, no secrets, ad-hoc signed), and a release without `--github` (`--remote` or local) takes its `.dmg`s from that workflow with `parts=macos`: `release.sh --apps` finds its successful run at the release commit, or starts it and waits, and refuses any `.dmg` that did not come from such a run (`--run <id>` names the run; `--macos-dir` exists for `--no-sign` test builds and is refused for a signed release). Our minisign signature over `SHA256SUMS` is what vouches for them afterwards, as for every file, including to the app's own updater.
- Android: `./gradlew assembleRelease` with `AGENT_MESH_ANDROID_KEYSTORE` and `AGENT_MESH_ANDROID_KEYSTORE_PASSWORD` set (`android/app/build.gradle.kts`; `AGENT_MESH_ANDROID_KEY_ALIAS` and `AGENT_MESH_ANDROID_KEY_PASSWORD` default to `agent-mesh` and the store's password). The script checks that the APK's one signer is the keystore's certificate. `./gradlew bundleRelease` builds the AAB Google Play wants with the same signing config, and the script checks its signer with `keytool -printcert -jarfile` (`apksigner` doesn't read a bundle). Without the variables the release build is left unsigned (`app-release-unsigned.apk`), never debug-signed.

**What is signed and what is not.** Every file is under the minisign-signed `SHA256SUMS`, and the APK is signed with the app's release key. The Windows installer and zips are not Authenticode-signed (SmartScreen warns): that needs a paid account, so it is not planned.

**How the desktop app checks an update.** Whoever can change a release's files could change their checksums too. So the app (`app/crates/client/src/release.rs`) fetches the release's `SHA256SUMS` and `SHA256SUMS.minisig`, verifies the signature with the public key built into it (`release/minisign.pub`), and requires the downloaded file's SHA-256 to be the one listed under this version's file name, so an older release's signed list can't vouch for it. A release that fails, or has no signature, is not installed. So a published release must carry both files (step 3 below uploads every file of the folder), and **rotating the key** takes one release signed with the old key that ships the new `release/minisign.pub`: installed apps verify that one with the key they have, and the next with the new one.

**Android distribution.** The APK is distributed from GitHub Releases; [`play.md`](play.md) is the Google Play listing: the AAB of the same release, Play App Signing with the existing release key as the upload key, the listing text, the data-safety answers and the console steps that only the account holder can do. A new personal Play developer account must run a closed test with a minimum number of testers for a set time before it can publish to production.

**How the daemon updates itself.** A host installed from a release checks GitHub for the latest release and installs it with its own `install.sh` (`daemon/README.md`, "Updates"). Before running it, meshd downloads this OS and arch's archive and `SHA256SUMS`/`SHA256SUMS.minisig` into `<state>/update/`, verifies the signature in memory against the copy of `release/minisign.pub` it ships (`internal/update/minisign.pub`; `daemon/scripts/check.sh` fails when the two files differ) and checks every listed file's SHA-256, so the release must carry both files as the desktop app's update needs too. It installs in the two hours after `update.at` (`03:00` local by default) once a day and only while no agent is working; `mesh update` or the apps' button installs now. It waits 90 s for the new daemon, on failure points `current` back at the previous release (or restores the previous files from a snapshot, for an install made before releases), restores the database too when the failed build had migrated it (or keeps the new release when there is no pre-upgrade copy), and restarts it if it doesn't answer, and records the result in `<state>/update/result.json`. A dev checkout, a daemon not under a service manager and a host without the shipped marker never update themselves. Rotating the key ships the new `release/minisign.pub` in the release that installs last under the old one, as with the apps.

## The desktop app

```bash
app/scripts/package.sh                                    # everything; the version is release/VERSION's
app/scripts/package.sh --version 0.15.0 --out DIR linux-x86_64     # one system: linux-x86_64, linux-aarch64 or windows
```

- **Where it is built:** x86-64 or arm64 Linux (WSL too), without sudo; each file can be made on either, so `mesh offload -- app/scripts/package.sh …` works (the files stay on that host, in `~/.cache/agent-mesh-app-release/packages`). Copy them within days: build folders and packages unused for `housekeeping.build_cache_days` (3) are removed, here by the daemon and on the build host by `mesh offload`, so a release build after a longer pause starts from nothing there. A higher number keeps them longer. `app/packaging/tools.sh` fetches the pinned tools once. Windows is cross-compiled (Rust's `windows-gnu` with llvm-mingw's clang), so no Windows, Visual Studio or wine is needed. Without a C compiler the build runs in the `agent-mesh-gpui` docker image.
- **GPUI's Windows shaders** are the one thing only Windows compiles. They are committed in `app/packaging/windows/shaders`; when a GPUI update changes them, `package.sh` stops and says to run `app/packaging/windows/shaders.sh` in WSL.
- **Windows:** one installer for x64 and arm64, for this user, with no admin prompt; `/S` installs silently. It sets the daemon up where there is none, updates one that it or the Electron app set up, and leaves one the user installed alone. Its uninstaller removes only a daemon that it may update, and no data.
- **Linux graphics:** it draws with Vulkan, else OpenGL. On a machine without a GPU it uses OpenGL, since the software Vulkan of older distros (Mesa 22.3, Debian 12) leaves the window black. A `VK_DRIVER_FILES` that is set is left as it is.
- **The menu and links on Linux:** the deb brings both; an AppImage writes its own entry into `~/.local/share/applications` when it starts (`app/crates/client/src/menu.rs`).
- **macOS:** `app/packaging/macos/package.sh` packs the built program into `agent-mesh.app` (Info.plist with the `agentmesh://` scheme, microphone and audio-capture usage strings, icon from `agent-mesh-desktop.svg`) and a `.dmg` with an Applications link. The build is `app/packaging/macos/build.sh` (the release workflow's Mac jobs run it): pinned Rust (`release/rust-version`) and Zig, the dependency compile (about 13 minutes on Apple Silicon and 35 on Intel; no cargo cache is restored any more, so the signed binary is always compiled from this commit's sources, downloads and all), then packing, the mount/`ditto` rehearsal and the photographed launch. It is ad-hoc signed on purpose (no Apple Developer account, and none will be bought: Mac support is planned without one and without a real Mac to test on): first open needs System Settings → Privacy & Security → Open Anyway, and the app's own update (mount the verified `.dmg`, `ditto` the new bundle beside the old, swap by rename on quit, reopen with `open -n`) needs no approval. The launch photograph travels as its own artifact (`macos-picture-<arch>`), separate from the release artifact, which holds only the `.dmg`: the run checks the process stays up, and the picture is for a person to look at. Support was tested on GitHub's hosted Macs (macOS 15, arm64 and Intel), not on a personal Mac: [macos-real-mac-checklist.md](macos-real-mac-checklist.md) is what a volunteer with a Mac runs.
- **Updates:** the AppImage and the Windows installer's app update themselves as they quit; the deb and the zips offer the release's page.

### From the Electron app

Up to v0.6.15 the desktop app was an Electron one. The Rust app has its file names, its package name and its ids, so it takes its place:

- **Windows installer, x64 AppImage:** its updater finds this app through `latest.yml` or `latest-linux.yml`, checks the signed `SHA256SUMS` and installs it as the app quits. So every release goes on carrying those files: somebody opens an old app years later. A pre-release moves people too (`allowPrerelease`), so none can be published to try it.
- **By hand, once:** the deb (`apt install ./agent-mesh-desktop_<version>_amd64.deb` upgrades it), the zips, the arm64 AppImage (its updater looks for the x64 file's checksum and refuses its own), and a Windows install for all users, which the setup asks the user to uninstall first.
- **On Windows** the setup unpacks the new files beside the old folder, then runs the old uninstaller as an update does (`--updated`: the daemon and the data stay), and moves the new files into the same folder. A setup that is stopped leaves the old app or, for a moment, none: running it again finishes. A preview named agent-mesh Next is removed as well.
- **On Linux** the old updater starts the AppImage it installed with `APPIMAGE_EXIT_AFTER_INSTALL` and waits for it, so the app ends at once when that is set.
- **What comes along:** the saved hosts with their pairings, copied once into the new app's folder (`agent-mesh-app`); settings are the host's. Open tabs, pins and unsent text don't. The old folder, `agent-mesh-desktop` (in `%APPDATA%`, or `~/.config`), is left where it is, with its host tokens; it can be deleted once the new app shows the hosts.
- **A bad release:** delete its `latest*.yml` files, and no further old app moves.

## Publish (the maintainer)

0. Run `scripts/stale-research.sh` and re-check any research doc it flags (it never runs from `scripts/check.sh`, so a calendar date cannot fail a check).
1. Verify `dist` as above, on the machine that built it. Then check that CodeQL's last `Analyze (rust)` of `main` has finished (no merge waits for it) and that no code scanning alert is open: `gh run list --workflow CodeQL --branch main --limit 1`, `gh api 'repos/{owner}/{repo}/code-scanning/alerts?state=open'`.
2. Write this release's notes before the build, in `daemon/share/notes/<version>.md`, from the PR titles since the last tag (the apps carry them, translated; `docs/languages.md`): a `## agent-mesh v<version>` heading, the bold headline in one or two sentences, then `### New`, `### Better`, `### Fixed` with `- ` bullets (PR numbers in parentheses are dropped from the apps' copy). A line `<!-- GitHub only -->` ends what the apps show (desktop, web, Android, their "What's new" page and "Ask the Operator"); after it goes the rest of the GitHub release body. Above the list of changes, where the downloads are, keep this line while the Windows files are unsigned: "**Windows** warns about the installer (\"Windows protected your PC\"): click **More info**, then **Run anyway**." As soon as the notes are written, run `scripts/notes.py`, then `scripts/lang.py translate all` (it tries the next model in the router's chain when one is busy), and commit both with the version bump. If `translate` exits 3 or 4 it prints the incomplete languages in one line and every completed batch is already saved in the catalogs: run it again and only what is left is translated (`docs/languages.md`).
3. Create the release with every file of the folder, the notes file as the release body: `gh release create v0.2.0 --target <the commit on main> --draft --title v0.2.0 --notes-file daemon/share/notes/0.2.0.md <dir>/*` (add `--prerelease` for one), check the draft's assets, then publish it (`gh release edit v0.2.0 --draft=false`), which creates the tag. Publishing is public. The desktop app looks at pre-releases too, so a pre-release updates it like a full one; an Electron app of v0.1.1 or older finds full releases only. The Android app has no updater: users install the new APK over the old one (same release key, higher `versionCode`).
4. Run `./install.sh` (or the release install) once on the maintainer machine so the installed daemon and skills match the tag.
5. Install the release on the knowledge home, when it is another host: run `scripts/install-release.sh <archive> --pubkey release/minisign.pub` with the release's linux amd64 archive and confirm `mesh version` and `systemctl --user is-active agent-mesh` there. Use a plain ssh key, never `mesh ssh`: restarting the home through the mesh cuts you off.
6. Publish the page (below), so the website and [the browser client](https://agent-mesh.luisotee.com/app/) are the released ones; pass `--posthog-key`. Run it from the main checkout after `git pull`, never from a worker's worktree: a grant names the program's path and directory, and a worktree's path is new each run.
7. Update the relay with `daemon/packaging/relay/update.sh` ([relay.md](relay.md#deploying-the-mesh2-relay-root-after-merge)): it swaps the binary, restarts the unit and rolls back by itself when the relay does not answer.
8. Send the release's AAB to the Google Play closed test, every release ([play.md](play.md#each-release)).
9. Open the issues that the release closes, if the repo tracks work in issues rather than `TODO.md` (see `CONTRIBUTING.md`).

## Publish the page

The website (`site/`, at [agent-mesh.luisotee.com](https://agent-mesh.luisotee.com/)) and the hosted web client (`web/`, at [/app/](https://agent-mesh.luisotee.com/app/)) are one static build served by Cloudflare Pages, from Cloudflare's edge, on the free plan: no server of ours carries it, and the relay (`relay.agent-mesh.luisotee.com`) is separate. Each release publishes it from the released commit:

```bash
mesh secret run --name cloudflare-pages-deploy -- <checkout>/scripts/deploy-pages.sh --account-id <id> --posthog-key <phc_…>
```

`--posthog-key` is the public key of the PostHog project that counts the landing page's visits; without it the page counts nothing, so a fork's deploy reports to nobody. Never put it in the repo. The PostHog project needs Settings › Web analytics › "Enable cookieless tracking" on: without it PostHog answers 200 and drops every event.

That is the way per release: the token is stored once as an `env` secret named `cloudflare-pages-deploy`, injected as `CLOUDFLARE_API_TOKEN`, and the script is approved once as released code: `mesh secret request --released --name cloudflare-pages-deploy --program <checkout>/scripts/deploy-pages.sh --inject-as CLOUDFLARE_API_TOKEN --why "publish the hosted page"` from a clean checkout of a commit on `main`. That one approval covers every later deploy from any clean checkout on that host at a commit on `main` (pushed and fetched), a worker's worktree included; a lead may give it itself once the user marks the secret "Leads may approve released code" (or turns on `secrets.leads_approve`), and the user is told. Run it from the checkout: on this host the program runs in the caller's directory. An older grant of one exact path and directory (a plain `mesh secret request`, or the program allowed in the policy with this host in `run_on`) still works for that path. The account id is the `--account-id` argument because `mesh secret run` gives the program only the secret's variable: the caller's environment is dropped and `HOME` is a per-run directory, while arguments pass through. Never put the account id in the repo.

`scripts/deploy-pages.sh` refuses to deploy while a hosted text lacks a translation (`scripts/lang.py missing --parts web,site,daemon`, release notes included; an unreleased app or Android string does not block it): run `scripts/lang.py translate all --parts web,site,daemon` and commit first (`docs/languages.md`). It then runs `web/scripts/build-hosted.sh` (needs Go and pnpm) and uploads `web/dist-hosted` with `wrangler pages deploy` through `npx` (Direct Upload: no Git integration, no remote build; `PAGES_PROJECT` defaults to `agent-mesh`). As a fallback it still runs directly where Node is: `scripts/deploy-pages.sh [--account-id <id>]`, with the token a Cloudflare API token with **Cloudflare Pages: Edit** on the account and nothing else, in `~/.config/agent-mesh-release/cloudflare-pages.env` beside the release keys (mode 0600; `CLOUDFLARE_API_TOKEN=` and `CLOUDFLARE_ACCOUNT_ID=`, or the same two variables in the environment, the argument beating both); the script refuses a file others can read, and never takes the token as an argument. If neither the environment nor that file has the token, check `mesh secret list` before deciding it is missing: a stored token is used through the secret-run way above, never read out. It needs python3 (for the translation gate), Node 22.12 or newer and no tracked or staged changes (the deployment is labelled with `HEAD`; untracked files are not checked, so a local file covered only by the global git ignore, such as `.claude/settings.local.json`, cannot block it when `HOME` is not the real home). Through `mesh secret run` on this host the program gets the host's own login `PATH` (so `pnpm` and `npx` are found as in a login shell), but its `HOME` is a fresh per-run directory, so the Go module/build caches, the pnpm store and the npx cache start cold every run: a first deploy can take minutes and may approach the 10-minute `secrets.run_timeout` on a slow machine — raise that setting on the home if a deploy is cut off, not by default. A `web/node_modules` left by the browser client's check with the real HOME does not need deleting first: `build-hosted.sh` passes `--config.confirmModulesPurge=false` to pnpm, so the different store under the scratch HOME makes pnpm recreate the modules directory without needing a TTY to confirm it. Finding Go does not depend on that scratch `HOME`: `build-hosted.sh` finds it on `PATH`, in the real home's `~/.local/go/bin/go`, or at `$GO` on a direct run. A deploy is atomic and the Pages project keeps the earlier ones: a bad page is rolled back by promoting a previous deployment in the dashboard (Workers & Pages › the project › Deployments), or by running the script again from the last good commit.

The response headers (the Content-Security-Policy, `nosniff`, `no-referrer`, `Cross-Origin-Opener-Policy`, `application/wasm` and the cache rules) live in `web/public-web/_headers`, which Vite copies into the build; change them there, in the same commit as `hosted.html`'s `<meta>` policy and the copy in [relay.md](relay.md#browser-clients). The page carries no script or analytics beacon of Cloudflare's or anyone's: the policy allows scripts from the page's own origin only. One-time setup: create the project with the Pages API (`POST /accounts/<id>/pages/projects`, `{"name":"agent-mesh","production_branch":"main"}`, the same token) or in the dashboard, not with `wrangler pages project create`, which in wrangler 4.172 tries a Workers setup instead and leaves files in the checkout; then add the custom domain in the project's settings or by `POST …/projects/agent-mesh/domains`, and point the name's DNS CNAME at the project's `<project>.pages.dev` host (the domain's DNS is in the same Cloudflare account).

A Docker image for the daemon is a later option.

## The rating evidence collector

Hosts send their weekly model rating evidence to a Cloudflare Worker with a D1 database at `ratings.agent-mesh.luisotee.com` (`daemon/packaging/ratings-collector`, free plan). Deploy it after a change to it merges, from a clean checkout of `main`:

```bash
mesh secret run --name <cloudflare-workers-secret> -- <checkout>/scripts/deploy-ratings-collector.sh --account-id <id>
```

The token needs "Workers Scripts: Edit", "D1: Edit" and "Workers Routes: Edit" (the Pages-only token of `deploy-pages.sh` can't do it); store and approve it as for the page above. The script is safe to re-run: it creates the D1 database and the Worker's `SALT` secret only when missing, applies `schema.sql` and deploys, then checks `/health`. Until it is first deployed, hosts' sends fail quietly (a log line, a retry a day later).

Release notes of the first release with it carry this line, since an upgraded host gets sharing on with no install prompt: "agent-mesh now shares anonymous model rating evidence with its maintainers once a week, on by default: counts per catalog model, CLI, job and level, nothing else (docs/configuration.md, "Model rating evidence"); `mesh set --key ratings.share --value false` turns it off." The daemon also tells each host once (a notice, `shareIntro`) a day before its first share.
