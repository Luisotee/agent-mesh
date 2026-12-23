# Releases

agent-mesh publishes GitHub Releases built locally: CI runs the checks, not the release (see `CONTRIBUTING.md`). This file is the runbook. **Publishing is the maintainer's**: `scripts/release.sh` builds, checksums and signs; it never tags, uploads or creates a release. `v0.1.0` and `v0.1.1` are pre-releases; `v0.1.2` and `v0.2.0` are full releases (see "Publish").

## Versioning

Tags are `vMAJOR.MINOR.PATCH` (a pre-release may be `v1.2.3-rc1`), on a merge to `main`. `mesh version` and `meshd`'s hello answer print the tag in a released binary (`scripts/release.sh` stamps `daemon/internal/version.Version` with `-ldflags -X`); a checkout installed by `install.sh` prints `<release>-dev` (the version `desktop/package.json` carries, such as `0.6.2-dev`: a `-dev` build never updates itself, and the defaults feed's `min_version` reads it as that release), and a plain `go build` prints `0.1.0-dev`.

The API's major (`ProtocolVersion`) changes only with a deliberate break, and `buf breaking` fails a PR that changes the schemas against `main`.

## Build

```bash
git checkout main && git pull
k=~/.config/agent-mesh-release
scripts/release.sh --version v0.2.0 --out ~/agent-mesh-dist/v0.2.0 --sign-key $k/minisign.key \
  --apps --android-keystore $k/android-release.p12 --android-password-file $k/android-keystore.password
```

Put `--out` outside the checkout. Under `~/agent-mesh-dist/` the script keeps only the newest two build folders (each about 0.5 GB with the apps) and removes older ones that hold a `SHA256SUMS`. It refuses a dirty tree unless `--allow-dirty`, and warns when `HEAD` is not the version's tag. It builds `linux/amd64` and `linux/arm64` with `CGO_ENABLED=0 -trimpath` and the Tailscale tags the installer also uses; with `--apps` it also builds the apps (below), after checking that `desktop/package.json`'s `version` and Android's `versionName` are the release's. Bump Android's `versionCode` by one in the same commit: Android installs an APK over an installed one only when its `versionCode` is higher. It writes:

```
agent-mesh_v0.2.0_linux_amd64.tar.gz
agent-mesh_v0.2.0_linux_arm64.tar.gz
agent-mesh_v0.2.0_darwin_amd64.tar.gz, agent-mesh_v0.2.0_darwin_arm64.tar.gz  (macOS)
agent-mesh_v0.2.0_windows_amd64.zip, agent-mesh_v0.2.0_windows_arm64.zip      (Windows: bin\mesh.exe service install)
agent-mesh-0.2.0-mac-arm64.zip, agent-mesh-0.2.0-mac-x64.zip                   (--apps: the macOS desktop, ad-hoc signed)
agent-mesh-desktop_0.2.0_amd64.deb, _arm64.deb, agent-mesh-0.2.0.AppImage, -arm64.AppImage,
  latest-linux.yml, latest-linux-arm64.yml                                     (--apps: the Linux desktop)
agent-mesh-Setup-0.2.0.exe (x64 and arm64), its .blockmap, agent-mesh-0.2.0-win.zip, -arm64-win.zip,
  latest.yml                                                                   (--apps, from WSL: Windows, with the daemon)
agent-mesh_v0.2.0_android.apk                                                  (--apps: signed with the release keystore)
agent-mesh_v0.2.0_android.aab                                                  (--apps: the bundle Google Play takes, same key)
SHA256SUMS
SHA256SUMS.minisig
```

Each archive is one folder with `bin/{meshd,mesh,mesh-term,mesh-relay}`, `share/` (the protocol, the skills and the built-in/bundled plugins), `packaging/systemd/`, `rules/`, `install.sh`, `README.md` and `LICENSE`. `SHA256SUMS` lists every file, the apps included, and is computed after they are final, so the one signature vouches for all of them. `latest-linux.yml` and `latest.yml` are what an installed AppImage or Windows installer reads to update itself; upload them with the rest.

`--no-sign` builds an unverified test archive. A real release is signed with `minisign` (`apt install minisign`, `brew install minisign`, or from [jedisct1/minisign](https://jedisct1.github.io/minisign/); without sudo, `apt-get download minisign && dpkg -x minisign_*.deb x` and copy `x/usr/bin/minisign` into `~/.local/bin`); the secret key stays off the repo. The installer and verifier accept minisign only (a `.sig` from cosign is refused: it cannot be verified against the pinned key here).

## Build on a build host

A release with the apps needs about 3 GB at its peak (Gradle) and the checks of two workers beside it can fill a small machine: `--remote HOST` builds on a Linux host of the knowledge store instead (`mesh ssh --host`), and only the light steps stay here.

```bash
scripts/release.sh --version v0.2.0 --out ~/agent-mesh-dist/v0.2.0 --apps --remote <host> --remote-user mesh-build \
  --sign-secret release-minisign-key --android-secret release-android-signing
```

- **What runs where.** The host clones the pushed commit of `origin` (a public https URL; an unpushed `HEAD` is refused, never a copy of this tree) into a bare mirror and a fresh worktree under `~/agent-mesh-release/<version>-<commit>/`, runs this script there with `--stage` (everything but the Windows desktop; no key; the Android files left unsigned as `agent-mesh_<version>_android-unsigned.apk` and `.aab`) detached from the connection, and the files come back with `tar`. Run the same command again to re-attach to a build still going or to fetch a finished one; remove that folder on the host to build again. The Windows installer and zips are built here (through the Windows side), the Android files are signed here, then `SHA256SUMS` is made and signed here. Nothing on the host holds a key.
- **The build host.** A Linux machine (x86-64 or arm64) with an unprivileged build user (no sudo, not in the docker group), `git`, `curl`, `unzip`, `zip`, `rsync`, python3 and a JDK or two, and for the new desktop app `gcc`, `cmake` and `pkg-config`; as root `useradd -m mesh-build`, and on arm64 `apt install box64` (the Android resource compiler `aapt2` is an x86-64 program; leave its binfmt entry off, `ln -s /dev/null /etc/binfmt.d/box64.conf`, so nothing else on the host is run through it). Then, as the build user, from a checkout of this repo: `scripts/setup-build-host.sh` installs Go, Node 22 and pnpm, buf, rcodesign (arm64), Rust (rustup's minimal toolchain, for `app/`), the Android toolchain and the aapt2 wrapper under `~/.local`, and puts them on the login PATH. The offloaded checks of `mesh offload` use the same user and toolchain.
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

It checks every SHA-256, verifies the signature over `SHA256SUMS` against the **pinned** public key (the key must be in the repo or given by the user: a public key shipped beside the archive proves nothing), checks the artifact set and that the host-arch archive's `bin/mesh version` prints the archive's version. Do this before uploading, and tell users the same command.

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

- Linux desktop: `pnpm run pack --publish never` in `desktop/` (deb and AppImage for x64 and arm64, `latest-linux.yml` and `latest-linux-arm64.yml`: the updater reads the one of its arch; the arm64 builds are not run, there is no ARM hardware here).
- macOS desktop: `desktop/scripts/build-mac.sh` with `OUT_DIR` set, on Linux or WSL: electron-builder packs the Apple Silicon and Intel `.app` folders (`pnpm run pack:mac:dir`; it can't sign or make a dmg off macOS), [`rcodesign`](https://github.com/indygreg/apple-platform-rs/releases) (a static binary, found on `PATH`, in `~/.local/bin` or `~/.local/opt/rcodesign`, or by `$RCODESIGN`) gives each an ad-hoc signature, and `zip` stores them as `agent-mesh-<version>-mac-arm64.zip` and `-x64.zip`. Without rcodesign the zips are built unsigned, with a warning, and an Apple Silicon Mac won't start an unsigned bundle at all.
- Windows desktop: `desktop/scripts/build-windows.sh` with `OUT_DIR` set, natively on the Windows side of WSL (one installer for x64 and arm64, its blockmap, a zip per arch, `latest.yml`), after building the daemon it ships with Go in WSL (`desktop/scripts/daemon-resources.sh`, stamped with the release's version). Skipped, with a warning, outside WSL. Names with spaces get dashes, the names `latest.yml` gives.
- Android: `./gradlew assembleRelease` with `AGENT_MESH_ANDROID_KEYSTORE` and `AGENT_MESH_ANDROID_KEYSTORE_PASSWORD` set (`android/app/build.gradle.kts`; `AGENT_MESH_ANDROID_KEY_ALIAS` and `AGENT_MESH_ANDROID_KEY_PASSWORD` default to `agent-mesh` and the store's password). The script checks that the APK's one signer is the keystore's certificate. `./gradlew bundleRelease` builds the AAB Google Play wants with the same signing config, and the script checks its signer with `keytool -printcert -jarfile` (`apksigner` doesn't read a bundle). Without the variables the release build is left unsigned (`app-release-unsigned.apk`), never debug-signed.

**What is signed and what is not.** Every file is under the minisign-signed `SHA256SUMS`, and the APK is signed with the app's release key. The Windows installer and zip are not Authenticode-signed (SmartScreen warns), and the macOS zips carry only an ad-hoc signature, free and made on Linux, that lets Apple Silicon start the bundle: Gatekeeper still asks the user to approve it once ([`docs/install.md`](install.md#macos)). Windows code signing and macOS notarization need paid accounts, so neither is planned. There is no dmg (electron-builder makes one only on macOS) and no macOS self-update (Squirrel.Mac needs a Developer ID signature): the app links to the release page instead.

**How the desktop app checks an update.** The `latest.yml` sha512 that electron-updater checks is uploaded beside the installer, so whoever can change a release's files could change both. The app therefore installs an update only after `electron/releasesig.ts` has verified it: it fetches the release's `SHA256SUMS` and `SHA256SUMS.minisig` (from the tag `v<version>`), verifies the signature against the public key it ships (`release/minisign.pub`, which electron-builder copies into the app), and requires the downloaded file's SHA-256 to be the one listed for this version's installer name (`agent-mesh-Setup-<version>.exe`, `agent-mesh-<version>.AppImage`), so an older release's signed list can't vouch for it. A release that fails, or has no signature, is logged and not installed, with nothing shown to the user; the next check tries again. So a published release must carry `SHA256SUMS` and `SHA256SUMS.minisig` (step 3 below uploads every file of the folder), and **rotating the key** takes one release signed with the old key that ships the new `release/minisign.pub`: installed apps verify that one with the key they have, and the next with the new one.

**Android distribution.** The APK is distributed from GitHub Releases; [`play.md`](play.md) is the Google Play listing: the AAB of the same release, Play App Signing with the existing release key as the upload key, the listing text, the data-safety answers and the console steps that only the account holder can do. A new personal Play developer account must run a closed test with a minimum number of testers for a set time before it can publish to production.

**How the daemon updates itself.** A host installed from a release checks GitHub for the latest release and installs it with its own `install.sh` (`daemon/README.md`, "Updates"). Before running it, meshd downloads this OS and arch's archive and `SHA256SUMS`/`SHA256SUMS.minisig` into `<state>/update/`, verifies the signature in memory against the copy of `release/minisign.pub` it ships (`internal/update/minisign.pub`; `daemon/scripts/check.sh` fails when the two files differ) and checks every listed file's SHA-256, so the release must carry both files as the desktop app's update needs too. It installs in the two hours after `update.at` (`03:00` local by default) once a day and only while no agent is working; `mesh update` or the apps' button installs now. It waits 90 s for the new daemon, on failure points `current` back at the previous release (or restores the previous files from a snapshot, for an install made before releases), restores the database too when the failed build had migrated it (or keeps the new release when there is no pre-upgrade copy), and restarts it if it doesn't answer, and records the result in `<state>/update/result.json`. A dev checkout, a daemon not under a service manager and a host without the shipped marker never update themselves. Rotating the key ships the new `release/minisign.pub` in the release that installs last under the old one, as with the apps.

## The new desktop app (agent-mesh Next)

The Rust app of `app/` is packed by its own script. It is **not part of a release yet**: `scripts/release.sh` neither builds nor expects it.

```bash
app/scripts/package.sh                                    # Linux x64 and arm64, Windows x64; the version is desktop/package.json's
app/scripts/package.sh --version 0.6.14 --out DIR linux-x86_64 windows-aarch64     # some of them
```

```
agent-mesh-app_0.6.14_amd64.deb, _arm64.deb
agent-mesh-app-0.6.14-x86_64.AppImage, -aarch64.AppImage
agent-mesh-app-Setup-0.6.14-x86_64.exe                    (this user only, no admin prompt; /S installs silently)
agent-mesh-app-0.6.14-windows-x86_64.zip                  (the program and its daemon)
```

- **Where it runs:** x86-64 or arm64 Linux (WSL too), without sudo; each file can be made on either, so `mesh offload -- app/scripts/package.sh …` works (the files stay on that host, in `~/.cache/agent-mesh-app-release/packages`). `app/packaging/tools.sh` fetches the pinned tools once. Windows is cross-compiled (Rust's `windows-gnu` with llvm-mingw's clang), so no Windows, Visual Studio or wine is needed. Without a C compiler the build runs in the `agent-mesh-gpui` docker image.
- **GPUI's Windows shaders** are the one thing only Windows compiles. They are committed in `app/packaging/windows/shaders`; when a GPUI update changes them, `package.sh` stops and says to run `app/packaging/windows/shaders.sh` in WSL.
- **Beside today's app:** its package is `agent-mesh-app`, its id `dev.agentmesh.app`, its menu name "agent-mesh Next", with its own settings folder (`agent-mesh-app`; the first start copies the host list of today's app) and uninstall entry. It takes `agentmesh://` links only while no other app opens them. On Windows it sets the daemon up only where there is none, or where it did so before and today's app isn't installed, and removes only that one.
- **Linux graphics:** it draws with Vulkan, else OpenGL. Known: on Debian 12 with only software Vulkan (Mesa 22.3, a machine or VM without a GPU driver) the window stays black; `VK_DRIVER_FILES=/none agent-mesh-app` makes it use OpenGL, which draws. Debian 13 and Ubuntu 24.04 draw with Vulkan.
- **The menu and links on Linux:** the deb brings both; an AppImage writes its own entry into `~/.local/share/applications` when it starts (`app/crates/client/src/menu.rs`).
- **Updates:** once a release carries these files, listed in its signed `SHA256SUMS`, the AppImage and the Windows installer's app update themselves as they quit; the deb and the zip offer the release's page. A release without them is no update.

## Publish (the maintainer)

0. Run `scripts/stale-research.sh` and re-check any research doc it flags (it never runs from `scripts/check.sh`, so a calendar date cannot fail a check).
1. Verify `dist` as above, on the machine that built it.
2. Write the release notes from the PR titles since the last tag.
3. Create the release with every file of the folder: `gh release create v0.2.0 --target <the commit on main> --draft --title v0.2.0 --notes-file notes.md <dir>/*` (add `--prerelease` for one), check the draft's assets, then publish it (`gh release edit v0.2.0 --draft=false`), which creates the tag. Publishing is public. An app of v0.1.2 or later looks at pre-releases too (`allowPrerelease`), so a pre-release updates it. An app of v0.1.1 or older asks GitHub for the latest release, which skips pre-releases, so only a full release (not `--prerelease`) updates it: `v0.1.2` is published as a full release (no `--prerelease`) so that installed v0.1.1 apps update to it, and once an installed app is v0.1.2 or later a release may be a pre-release again. The Android app has no updater: users install the new APK over the old one (same release key, higher `versionCode`).
4. Run `./install.sh` (or the release install) once on the maintainer machine so the installed daemon and skills match the tag.
5. Install the release on the knowledge home, when it is another host: run `scripts/install-release.sh <archive> --pubkey release/minisign.pub` with the release's linux amd64 archive and confirm `mesh version` and `systemctl --user is-active agent-mesh` there. Use a plain ssh key, never `mesh ssh`: restarting the home through the mesh cuts you off.
6. Publish the hosted page (below), so [agent-mesh.luisotee.com](https://agent-mesh.luisotee.com) runs the released client. Run it from the main checkout after `git pull`, never from a worker's worktree: a grant names the program's path and directory, and a worktree's path is new each run.
7. Update the relay with `daemon/packaging/relay/update.sh` ([relay.md](relay.md#deploying-the-mesh2-relay-root-after-merge)): it swaps the binary, restarts the unit and rolls back by itself when the relay does not answer.
8. Open the issues that the release closes, if the repo tracks work in issues rather than `TODO.md` (see `CONTRIBUTING.md`).

## Publish the page

The hosted web client (agent-mesh.luisotee.com) is a static build served by Cloudflare Pages, from Cloudflare's edge, on the free plan: no server of ours carries it, and the relay (`relay.agent-mesh.luisotee.com`) is separate. Each release publishes it from the released commit:

```bash
mesh secret run --name cloudflare-pages-deploy -- <checkout>/scripts/deploy-pages.sh --account-id <id>
```

That is the way per release: the token is stored once as an `env` secret named `cloudflare-pages-deploy`, injected as `CLOUDFLARE_API_TOKEN`, and the script is approved once as released code: `mesh secret request --released --name cloudflare-pages-deploy --program <checkout>/scripts/deploy-pages.sh --inject-as CLOUDFLARE_API_TOKEN --why "publish the hosted page"` from a clean checkout of a commit on `main`. That one approval covers every later deploy from any clean checkout on that host at a commit on `main` (pushed and fetched), a worker's worktree included; a lead may give it itself once the user marks the secret "Leads may approve released code" (or turns on `secrets.leads_approve`), and the user is told. Run it from the checkout: on this host the program runs in the caller's directory. An older grant of one exact path and directory (a plain `mesh secret request`, or the program allowed in the policy with this host in `run_on`) still works for that path. The account id is the `--account-id` argument because `mesh secret run` gives the program only the secret's variable: the caller's environment is dropped and `HOME` is a per-run directory, while arguments pass through. Never put the account id in the repo.

`scripts/deploy-pages.sh` runs `desktop/scripts/build-hosted.sh` (needs Go and pnpm) and uploads `desktop/dist-hosted` with `wrangler pages deploy` through `npx` (Direct Upload: no Git integration, no remote build; `PAGES_PROJECT` defaults to `agent-mesh`). As a fallback it still runs directly where Node is: `scripts/deploy-pages.sh [--account-id <id>]`, with the token a Cloudflare API token with **Cloudflare Pages: Edit** on the account and nothing else, in `~/.config/agent-mesh-release/cloudflare-pages.env` beside the release keys (mode 0600; `CLOUDFLARE_API_TOKEN=` and `CLOUDFLARE_ACCOUNT_ID=`, or the same two variables in the environment, the argument beating both); the script refuses a file others can read, and never takes the token as an argument. If neither the environment nor that file has the token, check `mesh secret list` before deciding it is missing: a stored token is used through the secret-run way above, never read out. It needs Node 22.12 or newer and no tracked or staged changes (the deployment is labelled with `HEAD`; untracked files are not checked, so a local file covered only by the global git ignore, such as `.claude/settings.local.json`, cannot block it when `HOME` is not the real home). Through `mesh secret run` on this host the program gets the host's own login `PATH` (so `pnpm` and `npx` are found as in a login shell), but its `HOME` is a fresh per-run directory, so the Go module/build caches, the pnpm store and the npx cache start cold every run: a first deploy can take minutes and may approach the 10-minute `secrets.run_timeout` on a slow machine — raise that setting on the home if a deploy is cut off, not by default. A `desktop/node_modules` left by the desktop check with the real HOME does not need deleting first: `build-hosted.sh` passes `--config.confirmModulesPurge=false` to pnpm, so the different store under the scratch HOME makes pnpm recreate the modules directory without needing a TTY to confirm it. Finding Go does not depend on that scratch `HOME`: `build-hosted.sh` finds it on `PATH`, in the real home's `~/.local/go/bin/go`, or at `$GO` on a direct run. A deploy is atomic and the Pages project keeps the earlier ones: a bad page is rolled back by promoting a previous deployment in the dashboard (Workers & Pages › the project › Deployments), or by running the script again from the last good commit.

The response headers (the Content-Security-Policy, `nosniff`, `no-referrer`, `Cross-Origin-Opener-Policy`, `application/wasm` and the cache rules) live in `desktop/public-web/_headers`, which Vite copies into the build; change them there, in the same commit as `hosted.html`'s `<meta>` policy and the copy in [relay.md](relay.md#browser-clients). The page carries no script or analytics beacon of Cloudflare's or anyone's: the policy allows scripts from the page's own origin only. One-time setup: create the project with the Pages API (`POST /accounts/<id>/pages/projects`, `{"name":"agent-mesh","production_branch":"main"}`, the same token) or in the dashboard, not with `wrangler pages project create`, which in wrangler 4.172 tries a Workers setup instead and leaves files in the checkout; then add the custom domain in the project's settings or by `POST …/projects/agent-mesh/domains`, and point the name's DNS CNAME at the project's `<project>.pages.dev` host (the domain's DNS is in the same Cloudflare account).

A Docker image for the daemon is a later option.

## The rating evidence collector

Hosts send their weekly model rating evidence to a Cloudflare Worker with a D1 database at `ratings.agent-mesh.luisotee.com` (`daemon/packaging/ratings-collector`, free plan). Deploy it after a change to it merges, from a clean checkout of `main`:

```bash
mesh secret run --name <cloudflare-workers-secret> -- <checkout>/scripts/deploy-ratings-collector.sh --account-id <id>
```

The token needs "Workers Scripts: Edit", "D1: Edit" and "Workers Routes: Edit" (the Pages-only token of `deploy-pages.sh` can't do it); store and approve it as for the page above. The script is safe to re-run: it creates the D1 database and the Worker's `SALT` secret only when missing, applies `schema.sql` and deploys, then checks `/health`. Until it is first deployed, hosts' sends fail quietly (a log line, a retry a day later).

Release notes of the first release with it carry this line, since an upgraded host gets sharing on with no install prompt: "agent-mesh now shares anonymous model rating evidence with its maintainers once a week, on by default: counts per catalog model, CLI, job and level, nothing else (docs/configuration.md, "Model rating evidence"); `mesh set --key ratings.share --value false` turns it off." The daemon also tells each host once (a notice, `shareIntro`) a day before its first share.
