# Privacy and the hosted relay

An installed agent-mesh needs no server of your own: the daemon joins agent-mesh's hosted relay (`relay.agent-mesh.luisotee.com`), and the apps and the web client reach it through it ([relay.md](relay.md#the-hosted-relay)). This page is what that means for your data.

## What the relay carries, and what it cannot read

The relay moves encrypted bytes; the endpoints do the talking. An app and its daemon speak TLS inside the relay's tunnel, pinned to the host's own certificate, and the browser channel is encrypted the same way before it reaches the relay ([relay.md](relay.md)). So the relay forwards a stream it cannot open: not your agents, terminals, files, prompts, answers, settings or secrets.

What it can read is the outside of the connection: the source address, the host id of the daemon, when a connection opened and closed, how many bytes crossed, and whether a registration or a token was refused.

## What it keeps

- **In memory, while it runs:** which host id belongs to which daemon key, and the connections open right now. There is no database, no account and no message store; a restart forgets all of it.
- **Logs, for debugging only and for a short time:** the refusals and failures above, with the source address, the host id, the request path and a status code. No request or response body, no terminal output, no file, no prompt.

The hosted site serves static files from Cloudflare Pages: a landing page at `/` and the web client at `/app/`. It has no account and stores nothing about you, and the web client runs no analytics. The landing page counts visits with PostHog (hosted in the EU), with no cookie and nothing stored in the browser: the page's address and the referring one without their query and fragment, how long the page was open and how far it was scrolled, which of its buttons were clicked, the browser, system, screen and window size, language and time zone. To count a visitor once a day, PostHog hashes the IP address, the browser and the site's name into a number that changes every day, then discards the address; it derives no location from it. It records no session, and a browser that sends Do Not Track is not counted. Serving a page, like any site, shows the host that serves it the browser's address and the time: for the page that is Cloudflare, under its own privacy policy. Cloudflare also adds its own `report-to` and `nel` (Network Error Logging) headers to the page's responses, which ask a browser to send Cloudflare a report when a connection to the page fails; the page's own headers cannot turn that off. The relay is a separate server and sees neither the page's visitors nor their traffic's content.

## What is not the relay's

- **Push notifications** go from your daemon straight to the browser's push service with VAPID keys the daemon holds, never through the relay; the push service is the same one every web app on that browser uses. On Android they go through UnifiedPush and your own notification app (or ntfy.sh), not through agent-mesh.
- **Bug reports and feature requests** are separate, opt-in and redacted: they go to GitHub through your own `gh` login only if you turn them on ([configuration.md](configuration.md#bug-reports)).

## Your own routes

A direct `--listen` address and the built-in Tailscale node bypass the relay completely. To carry remote access yourself, run your own relay: it is the same `mesh-relay` binary, with the same encryption, and one setting points the daemon at it ([self-hosting.md](self-hosting.md)). `mesh set --key relay.hosted --value false` turns the hosted relay off for a host while direct and tailnet routes keep working.

## What the relay does not protect against

Encryption hides the traffic, not the endpoints: a device token or a pairing link is enough to act as that device or to pair a new one, so treat both like passwords and revoke what you no longer use (`mesh devices`, `mesh revoke-device`). Metadata is still metadata: someone watching the relay sees that a host and a device talk, and how much, even without knowing what they say.
