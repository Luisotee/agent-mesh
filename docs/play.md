# Google Play listing

The Android app on Google Play: the same build as the APK on GitHub Releases, as an app bundle (AAB) Play signs and serves. The console steps only the account holder can do are in [User steps](#user-steps); everything else here is the content to paste and the facts the forms ask for.

## What goes up

`scripts/release.sh --apps` builds both Android artifacts with the release keystore ([`releases.md`](releases.md), "What a build does"):

- `agent-mesh_<version>_android.apk`: the GitHub Releases APK, signed with the app signing key; users install it over an older one.
- `agent-mesh_<version>_android.aab`: the upload for Play, signed with the same keystore. Its signer is checked with `keytool -printcert -jarfile` (the AAB is not readable by `apksigner`).

The bundle's `versionCode` must go up by one for each upload, exactly as the APK's does: `android/app/build.gradle.kts`.

## Play App Signing

Enrol with **an existing key**, not a Google-generated one, so the app on Play has the same identity as the APK people already install: an update from GitHub to Play (or back) is allowed only when the signing certificate matches. Export `~/.config/agent-mesh-release/android-release.p12` (alias `agent-mesh`) as the **app signing key** when the console asks ("Export and upload a key from Java keystore"). The same keystore signs the bundle as the **upload key**: Play accepts that, but if the console insists on a separate upload key, make one (`keytool -genkeypair -keystore play-upload.p12 -alias upload -keyalg RSA -keysize 4096 -validity 10000`) and keep it with the release key; then sign only the AAB with it (pass it as `--android-keystore`, and re-sign the APK with the app signing key before publishing). Back both up off the machine; losing the app signing key means losing the ability to update the app on Play.

## Store listing

- **App name:** agent-mesh
- **Short description (80):** Run and steer your own AI coding agents from your phone.
- **Full description:** paste the text below.
- **App icon:** `android/app/src/main/res/mipmap-anydpi-v26/ic_launcher*` rendered at 512×512 (the desktop's mark).
- **Feature graphic:** 1024×500, no text required.
- **Screenshots:** phone, at least two: Home with a live agent, and an agent's chat with a plan card. The app's own screenshots come from `android/README.md` ("Screenshots").
- **Category:** Developer tools. **Tags:** developer tools, productivity.
- **Contact email:** the maintainer's. **Privacy policy:** `https://agent-mesh.luisotee.com/privacy` (a subdomain of luisotee.com, never the apex; the text is [`privacy.md`](privacy.md), and the page must exist before the listing is submitted).
- **App access:** the app needs a paired host; see [Reviewer access](#reviewer-access).

### Full description

```
agent-mesh puts the AI coding agents running on your own computer in your pocket.

You run Claude Code, OpenCode or Antigravity on your machine, as you already do. agent-mesh adds a small daemon that lets the agents split large jobs across repos, hand work to each other, and wait for you when a plan needs a decision. This app is the phone side: watch every agent, answer its questions, approve a plan, read the report, and open its terminal, from anywhere.

- Several agents and repos on one screen, with what each one is doing and what waits on you.
- Chat with an agent, answer its plan and tool prompts, and see its terminal.
- Your hosts, your machines: pair by QR code or link; there is no agent-mesh account and no cloud of ours holding your work.
- Voice messages and recordings, sent to your own host.
- Notifications when an agent needs you, including through a UnifiedPush distributor you choose.

You need a host running agent-mesh (Linux or macOS; the installer and the daemon are open source) to use the app. Direct connections are pinned TLS to your host; a host with no open port can be reached through the agent-mesh relay, which keeps pairing requests in memory only and stores nothing.

agent-mesh is open source: https://github.com/Luisotee/agent-mesh
```

## Data safety

Answer the Data safety form with these facts; it must match the app's behaviour, and the listing can be rejected or removed when it does not.

- **Does your app collect or share any of the required user data types?** No. The app has no account, no analytics, no ads and no crash reporter. Everything it shows comes from, and everything it sends goes to, a host the user runs; the developer operates no service that receives it.
- **Is all of the user data encrypted in transit?** Yes: TLS, with the host's certificate pinned; the relay carries the same encrypted stream and keeps no copy.
- **Do you provide a way for users to request that their data be deleted?** There is no account and the developer holds no user data. Uninstalling removes the app's local state (paired hosts' tokens are sealed in the Android Keystore); data on the host is the user's own and is removed there.
- **Families policy / ads:** not directed at children; no ads.

If Play's form asks for details, "not collected" covers: files and documents (attachments go only to the user's host), voice or sound recordings (microphone messages are sent to the user's host), messages, app activity, device IDs (none read), and location (never asked).

## Permissions and declarations

The app asks for these, each when the user uses the feature, and each needs the console's declaration where Play asks:

- **Camera** (`CAMERA`, optional feature): to scan a pairing QR code. Pairing by link works without it. Declare "QR scanning only".
- **Microphone** (`RECORD_AUDIO`, `FOREGROUND_SERVICE_MICROPHONE`, optional feature): voice messages and recordings the user starts; the recording service keeps capturing with the screen off and shows its notification. Declare a "Foreground service (microphone)" use with that sentence, or Play asks again at review.
- **Foreground service, special use** (`FOREGROUND_SERVICE_SPECIAL_USE`): the manifest's `PROPERTY_SPECIAL_USE_FGS_SUBTYPE` is the justification to paste: it holds the user's own hosts' event streams open so notifications arrive; no push server of anyone else's is used. UnifiedPush (ntfy or another distributor the user picks) delivers a host's pushes.
- **Notifications** (`POST_NOTIFICATIONS`): asked at the point the user turns notifications on.
- **Internal only:** `INTERNET`, `ACCESS_NETWORK_STATE`.

Health, payments, government IDs, and the rest of Play's sensitive-permission list are not used.

## Reviewer access

Reviewers install the app with no host, and no host means no screen to test. Two ways to get through review; pick one before submitting:

1. **A demo host** (recommended): a machine running agent-mesh with a throwaway project open, and Instructions for reviewers with a pairing link that is valid on the review day (or renewed through review), plus what to tap. The host must accept pairings from outside the tester's network, so give it a relay route. Say plainly in the App access form: "Open the pairing link, tap Pair, then tap an agent to open its chat."
2. **Self-host instructions** with the open-source installer, and accept that a reviewer may decline to run a daemon. The app access form lets you mark the app as "all or some functionality is restricted" and give the login/host instructions; the demo host is the reliable path.

## Closed testing

A personal Play developer account created after 13 November 2023 must run a closed test with a set number of testers for 14 days before it can apply for production access. The console states the current number (it was 12 testers; Play has raised it since). Plan the testers up front: personal accounts are below the organization account's threshold, and the test is a calendar wait, so start it with the first upload and keep the testers installed.

## User steps

These are the owner's; an agent must stop before the submit.

`USER:` In the Play Console:
1. Create the app (default language, app name `agent-mesh`, app/game: app, free) and accept the developer agreement.
2. **Play App Signing:** import `android-release.p12` as the app signing key (see above). If the console demands a separate upload key, create one and tell the agent before the next release, so `release.sh` signs the AAB with it.
3. Paste the listing text, icon, feature graphic, screenshots and contact email.
4. Fill Data safety with the answers above, and answer the foreground-service and microphone declarations.
5. Choose the reviewer access path and write the App access instructions.
6. Upload `agent-mesh_<version>_android.aab` to a Closed testing track, add the testers (email list or Google Group), and start the 14-day test.
7. After the test, apply for production, then promote the same release.
