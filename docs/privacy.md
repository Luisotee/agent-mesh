# Privacy policy (draft)

Served at `https://agent-mesh.luisotee.com/privacy`, the URL the Play listing names: `site/` builds that page from the text under the line, so change it here (paragraphs, `**bold**`, links and code only). Keep Play's Data safety answers in [`play.md`](play.md) in step with it.

---

**agent-mesh: privacy policy**

Last updated: 2026-12-29

agent-mesh is an open-source tool for running AI coding agents on your own computer. The Android app and the browser client are clients for a host you run. This policy describes the website agent-mesh.luisotee.com, the browser client, the app and the relay that can carry their connection.

**Visits to the front page** are counted with PostHog, hosted in the EU, with no cookie and nothing stored in your browser. What is sent: the page's address and the referring one without their query and fragment, how long you stayed and how far the page was scrolled, which of its buttons were clicked, and your browser, system, screen and window size, language and time zone. To count a visitor once a day, PostHog makes a number out of your IP address, your browser and the site's name that changes every day, and then discards the address; it derives no location from it. No session is recorded, and a browser that sends Do Not Track is not counted. Nothing of the browser client or of a pairing link is sent, and this privacy page is not counted.

**The language** you pick on this website or in the browser client is remembered in your browser's local storage and sent nowhere. The website otherwise follows your browser's language settings.

**Serving the pages.** The website is static files on Cloudflare Pages, which sees your browser's address and the time, under its own privacy policy. Cloudflare also asks the browser to report to it when a connection to a page fails.

**The browser client** at agent-mesh.luisotee.com/app/ has no account and runs no analytics. It keeps the list of your hosts and the tokens that let it reach them in the browser's local storage; clearing the site's data removes them. If you turn notifications on, your own host sends them to your browser's push service.

**The app: no account, no analytics.** It has no agent-mesh account and no sign-up. It contains no analytics, advertising, crash reporting or tracking SDK, and it does not read your device's advertising ID or contacts.

**What stays on your device.** The tokens that let the app reach your paired hosts, and any relay token, are sealed with a key in the Android Keystore; they are not stored in the clear and are never sent anywhere except to the host or relay they are for. Your list of hosts and your preferences are stored on the device. Uninstalling the app removes them.

**What the app and the browser client send, and to whom.** They talk only to the hosts you pair them with: the app directly over TLS with the host's certificate pinned, or through the agent-mesh relay when a host has no open port; the hosted browser client through the relay. Messages you send, attachments, voice messages, recordings, terminal input and the state the app shows all travel between your device and your host, encrypted. The developer does not operate a service that receives, stores or reads them, and has no copy, except a reply you choose to report (below).

**The relay.** The public relay is a transport for a host you paired: it forwards an end-to-end encrypted stream and keeps pairing requests in memory only, where they expire in minutes. It can see the source address, the host's id, when a connection opened and closed and how many bytes crossed. It keeps no database and no accounts. Its logs hold only what operating it needs, briefly.

**The app's permissions, used only when you use the feature.** Camera: to scan a pairing QR code (pairing by link works without it). Microphone: for voice messages and recordings you start; the recording service keeps capturing with the screen off and shows its notification. Notifications: to tell you when an agent needs you, once you turn them on. Background services: to hold your own hosts' event streams open and to record.

**Bug reports.** The agent-mesh daemon (not this app) can file bug reports about agent-mesh itself on GitHub, and, with the same switch, an agent's request for a feature it had to work around. That is off unless the host's owner turns it on, it posts under the owner's own GitHub login, and the daemon redacts likely secrets, paths, names and addresses before posting. The app does not send bug reports or feature requests.

**Reporting a reply.** In the Android app you can report an agent's reply as offensive (hold the reply, then Report this reply). The app shows the exact text first, which you can edit, and sends only that text, with no project, host, device or account beside it, to a small collector the developer runs on Cloudflare. It keeps the text and the day it came for 30 days, then deletes it; only the maintainer reads it. To limit abuse it counts posts per day under a salted hash of your address, not the address itself. Nothing is sent unless you press Send report.

**Children.** The app is a developer tool, not directed at children, and collects no data from anyone, except a reply someone chooses to report.

**Changes and contact.** A change to this policy is published at this address. Questions: the maintainer's contact in the Play listing, or the repository, https://github.com/Luisotee/agent-mesh.
