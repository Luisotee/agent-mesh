# Google Play listing

The Android app on Google Play: the same build as the APK on GitHub Releases, as an app bundle (AAB) Play signs and serves. This is the content to paste and the facts the forms ask for; what stays with the account holder is in [What stays with the account holder](#what-stays-with-the-account-holder).

As of: 2026-12-29 (checked against the app and Google's Play Console Help pages that day).

The app is under the maintainer's live developer account (developer name `TourLore`, a personal account), package `dev.agentmesh.android`, free. Google's "automatic protection" is **off**: its installer check would push users of the GitHub APK to Play.

## What goes up

`scripts/release.sh --apps` builds both Android artifacts with the release keystore ([`releases.md`](releases.md), "What a build does"):

- `agent-mesh_<version>_android.apk`: the GitHub Releases APK, signed with the app signing key; users install it over an older one.
- `agent-mesh_<version>_android.aab`: the upload for Play, signed with the same keystore. Its signer is checked with `keytool -printcert -jarfile` (the AAB is not readable by `apksigner`).

The bundle's `versionCode` must go up by one for each upload, exactly as the APK's does: `android/app/build.gradle.kts`.

## Play App Signing

A new app is enrolled with a Google-generated app signing key by default. Choose **an existing key** instead, before the first open or production release (it cannot be changed after): export the release key (alias `agent-mesh`) with `scripts/play-export-key.sh` (the console's PEPK tool; the script's header has the command), so the app on Play has the same certificate as the APK people already install and each can update the other. The same keystore can sign the bundle as the upload key; Google recommends a separate one (`keytool -genkeypair -keystore play-upload.p12 -alias upload -keyalg RSA -keysize 4096 -validity 10000`, kept with the release key; sign only the AAB with it through `--android-keystore`). Back both up off the machine. The same certificate is what Android developer verification (Brazil, since 2026-09-30) must have registered for the GitHub APK.

## Store listing

- **App name:** agent-mesh (default language en-US, with a pt-BR translation of the texts)
- **Short description (80):** Run and steer your own AI coding agents from your phone.
- **Full description:** paste the text below.
- **App icon:** the launcher icon (`android/app/src/main/res/drawable/ic_launcher_*`) as a 512×512 PNG, at most 1 MB.
- **Feature graphic:** 1024×500 PNG or JPEG without alpha.
- **Screenshots:** 2 to 8 phone pictures, 9:16 or 16:9, made-up data only.
- **Category:** Developer tools. **Tags:** developer tools, productivity.
- **Contact email:** the maintainer's. **Privacy policy:** `https://agent-mesh.luisotee.com/privacy` (a subdomain of luisotee.com, never the apex; the text is [`privacy.md`](privacy.md), and the page must exist before the listing is submitted).
- **App access:** the app needs a paired host; see [Reviewer access](#reviewer-access).

### Portuguese (Brazil)

Short description: `Acompanhe e comande seus agentes de código de IA pelo celular.`

```
O agent-mesh coloca no seu bolso os agentes de código de IA que rodam no seu próprio computador.

Você roda Claude Code, Antigravity, OpenCode, Codex, Grok Build ou Copilot na sua máquina, como já faz. O agent-mesh adiciona um pequeno serviço que permite aos agentes dividir trabalhos grandes entre repositórios, passar tarefas uns aos outros e esperar por você quando um plano precisa de uma decisão. Este app é o lado do celular: acompanhe cada agente, responda às perguntas, aprove um plano, leia o relatório e abra o terminal, de onde estiver.

- Vários agentes e repositórios em uma só tela, com o que cada um está fazendo e o que espera por você.
- Converse com um agente, responda aos pedidos de plano e de ferramentas e veja o terminal dele.
- Seus computadores, suas máquinas: pareie por QR code ou link; não existe conta agent-mesh nem uma nuvem nossa guardando seu trabalho.
- Mensagens de voz e gravações, enviadas ao seu próprio computador.
- Notificações quando um agente precisa de você, inclusive por um distribuidor UnifiedPush de sua escolha.

Para usar o app você precisa de um computador rodando o agent-mesh (Linux, macOS, Windows ou WSL; o instalador e o serviço são de código aberto). As conexões diretas usam TLS com o certificado do seu computador fixado; um computador sem porta aberta pode ser alcançado pelo relay do agent-mesh, que guarda pedidos de pareamento só em memória e não armazena nada.

O agent-mesh é de código aberto: https://github.com/Luisotee/agent-mesh
```

### Full description (English)

```
agent-mesh puts the AI coding agents running on your own computer in your pocket.

You run Claude Code, Antigravity, OpenCode, Codex, Grok Build or Copilot on your machine, as you already do. agent-mesh adds a small daemon that lets the agents split large jobs across repos, hand work to each other, and wait for you when a plan needs a decision. This app is the phone side: watch every agent, answer its questions, approve a plan, read the report, and open its terminal, from anywhere.

- Several agents and repos on one screen, with what each one is doing and what waits on you.
- Chat with an agent, answer its plan and tool prompts, and see its terminal.
- Your hosts, your machines: pair by QR code or link; there is no agent-mesh account and no cloud of ours holding your work.
- Voice messages and recordings, sent to your own host.
- Notifications when an agent needs you, including through a UnifiedPush distributor you choose.

You need a host running agent-mesh (Linux, macOS, Windows or WSL; the installer and the daemon are open source) to use the app. Direct connections are pinned TLS to your host; a host with no open port can be reached through the agent-mesh relay, which keeps pairing requests in memory only and stores nothing.

agent-mesh is open source: https://github.com/Luisotee/agent-mesh
```

## Data safety

Answer the Data safety form with these facts; it must match the app's behaviour, and the listing can be rejected or removed when it does not.

- **Does your app collect or share any of the required user data types?** Yes, one: **Messages > Other in-app messages**, only when the user presses Send report on an agent's reply ("Report this reply"): optional, not shared, used for app functionality (moderation), kept 30 days. Everything else goes to a host the user runs, end-to-end encrypted (also through the relay, which cannot read it), which Play does not count as collected. No account, analytics, ads or crash reporter.
- **Is all of the user data encrypted in transit?** Yes: TLS, with the host's certificate pinned; the relay carries the same encrypted stream and keeps no copy.
- **Do you provide a way for users to request that their data be deleted?** There is no account. The only thing the developer holds is a reported reply's text, with no identifier to find it by, deleted after 30 days. Uninstalling removes the app's local state (paired hosts' tokens are sealed in the Android Keystore); data on the host is the user's own and is removed there.
- **Families policy / ads:** not directed at children; no ads.

If Play's form asks for details, "not collected" (the encryption exemption) covers: files and documents (attachments go only to the user's host), voice or sound recordings (microphone messages are sent to the user's host), messages, app activity, device IDs (none read), and location (never asked).

## AI-generated content

Play asks an app where chatting with a generative AI is central for in-app reporting of offensive replies. A long press on a reply offers **Report this reply**: the dialog shows the exact text, editable, and sends only that to `ratings.agent-mesh.luisotee.com/v1/report` (`daemon/packaging/ratings-collector`). Read the reports now and then.

## Permissions and declarations

The app asks for these, each when the user uses the feature, and each needs the console's declaration where Play asks:

- **Camera** (`CAMERA`, optional feature): to scan a pairing QR code. Pairing by link works without it. Declare "QR scanning only".
- **Microphone** (`RECORD_AUDIO`, `FOREGROUND_SERVICE_MICROPHONE`, optional feature): voice messages and recordings the user starts; the recording service keeps capturing with the screen off and shows its notification. Declare a "Foreground service (microphone)" use with that sentence and a link to a video showing the user start a recording.
- **Foreground service, special use** (`FOREGROUND_SERVICE_SPECIAL_USE`): the manifest's `PROPERTY_SPECIAL_USE_FGS_SUBTYPE` is the justification to paste: it holds the user's own hosts' event streams open so notifications arrive; no push server of anyone else's is used. UnifiedPush (ntfy or another distributor the user picks) delivers a host's pushes. It needs its own video too, and special use gets extra review.
- **Notifications** (`POST_NOTIFICATIONS`): asked at the point the user turns notifications on.
- **Internal only:** `INTERNET`, `ACCESS_NETWORK_STATE`.

Health, payments, government IDs, and the rest of Play's sensitive-permission list are not used.

## Reviewer access

Reviewers install the app with no host, and no host means no screen to test. Two ways to get through review; pick one before submitting:

1. **A demo host** (recommended): a machine running agent-mesh with a throwaway project open, and Instructions for reviewers with a pairing link that is valid on the review day (or renewed through review), plus what to tap. The host must accept pairings from outside the tester's network, so give it a relay route. Say plainly in the App access form: "Open the pairing link, tap Pair, then tap an agent to open its chat."
2. **Self-host instructions** with the open-source installer, and accept that a reviewer may decline to run a daemon. The app access form lets you mark the app as "all or some functionality is restricted" and give the login/host instructions; the demo host is the reliable path.

## Closed testing

A personal developer account created after 13 November 2023 needs a closed test with at least **12 testers opted in for 14 days in a row**, then an application for production (questions about the test, the app and its readiness; review usually takes up to 7 days). The count is per app. Use a Google Group of the project's own for the testers ("anyone can join").

What each tester does:

1. Join the group, then open `https://play.google.com/apps/testing/dev.agentmesh.android` with the same Google account and press Become a tester.
2. Install from `https://play.google.com/store/apps/details?id=dev.agentmesh.android`.
3. Stay opted in and keep the app installed for at least 14 days; open it now and then.
4. Pair it with a computer running agent-mesh if they have one, and say what broke or confused them.

## What stays with the account holder

Legal agreements and identity checks, passwords, choosing the app signing key, sending anything for review, and any payment.
