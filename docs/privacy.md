# Privacy policy (draft)

The text to serve at `https://agent-mesh.luisotee.com/privacy`, the URL the Play listing names. It is a draft for the maintainer to publish on a luisotee.com subdomain (never the apex, which serves another site); keep Play's Data safety answers in [`play.md`](play.md) in step with it.

---

**agent-mesh: privacy policy**

Last updated: 2026-12-24

agent-mesh is an open-source tool for running AI coding agents on your own computer. The Android app is a client for a host you run. This policy describes the app and the relay that can carry its connection.

**No account, no analytics.** The app has no agent-mesh account and no sign-up. It contains no analytics, advertising, crash reporting or tracking SDK, and it does not read your device's advertising ID or contacts.

**The website.** The front page of agent-mesh.luisotee.com counts visits with PostHog (hosted in the EU), without cookies; [what it records](relay-privacy.md). The browser client at `/app/` and the app are not counted.

**What stays on your device.** The tokens that let the app reach your paired hosts, and any relay token, are sealed with a key in the Android Keystore; they are not stored in the clear and are never sent anywhere except to the host or relay they are for. Your list of hosts and your preferences are stored on the device. Uninstalling the app removes them.

**What the app sends, and to whom.** The app talks only to the hosts you pair it with: directly over TLS with the host's certificate pinned, or through the agent-mesh relay when a host has no open port. Messages you send, attachments, voice messages, recordings, terminal input and the state the app shows all travel between your device and your host. The developer does not operate a service that receives, stores or reads them, and has no copy.

**The relay.** The public relay is a transport for a host you paired: it forwards an end-to-end encrypted stream and keeps pairing requests in memory only, where they expire in minutes. It keeps no database and no accounts. Its logs hold only what operating it needs, briefly.

**Permissions, used only when you use the feature.** Camera: to scan a pairing QR code (pairing by link works without it). Microphone: for voice messages and recordings you start; the recording service keeps capturing with the screen off and shows its notification. Notifications: to tell you when an agent needs you, once you turn them on. Background services: to hold your own hosts' event streams open and to record.

**Bug reports.** The agent-mesh daemon (not this app) can file bug reports about agent-mesh itself on GitHub, and, with the same switch, an agent's request for a feature it had to work around. That is off unless the host's owner turns it on, it posts under the owner's own GitHub login, and the daemon redacts likely secrets, paths, names and addresses before posting. The app does not send bug reports or feature requests.

**Children.** The app is a developer tool, not directed at children, and collects no data from anyone.

**Changes and contact.** A change to this policy is published at this address. Questions: the maintainer's contact in the Play listing, or the repository, https://github.com/Luisotee/agent-mesh.
