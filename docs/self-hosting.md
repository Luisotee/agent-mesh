# Self-host your relay and web client

Every remote route can be yours: the relay is one `mesh-relay` process, the web client one static page, and a host setting points at them. Nothing here needs agent-mesh's servers, and the hosted defaults are a starting point, not a dependency ([relay-privacy.md](relay-privacy.md)).

## The relay

`mesh-relay` ships with the daemon (release archive and `install.sh`). Run it open, or with a shared secret:

```bash
# Open: anyone may register, behind the per-source and per-host limits (docs/relay.md, "Open relay").
mesh-relay --open --listen :8080 --client-listen :8443

# Private: one secret for every daemon and app; the HTTP listener needs TLS in front (Caddy, or nginx-proxy-manager).
mesh-relay --gen-token > relay.token && chmod 600 relay.token
mesh-relay --listen :8080 --client-listen :8443 --token-file relay.token
```

- **Ports.** `--listen` serves the daemon control connection and dial-backs over HTTP/WebSocket; put it behind a TLS reverse proxy that forwards WebSockets and keeps `Host`, or give the relay its own certificate (`--tls-cert`, `--tls-key`) and point daemons at it directly. `--client-listen` (default `:8443`) is the raw TCP client stream; the apps connect to it on that port, so it must be open in the host firewall and reachable from your devices. It carries pinned TLS of its own and cannot sit behind an HTTP proxy. A device on a network that blocks it uses the WebSocket on `443` of the same host name instead (docs/relay.md, "Paired apps on a network that blocks 8443").
- **Limits.** `--max-hosts`, `--max-hosts-per-source`, `--max-streams-per-host`, `--host-bandwidth`, `--host-burst`, `--stream-idle-timeout`, `--max-pins`, all with defaults sized for a hosted relay (docs/relay.md, "Open relay"). A relay for a handful of hosts can keep the defaults.
- **Memory only.** Registrations, pins and streams live in memory; a restart forgets them and every daemon reconnects in seconds. There is nothing to back up.
- **systemd.** A `Type=simple` unit running the command above with `Restart=always` is enough; keep the secret file readable only by the service user (`daemon/packaging` has an nginx-proxy-manager layout, and `daemon/packaging/relay` a container with the right defaults).
- **Docker.** `daemon/packaging/relay/compose.yaml` builds the relay, publishes `8080` loopback-only and `8443`, and reads `relay.token` as a secret; adjust the trusted proxy if your reverse proxy reaches it from another network.

## Point a host at it

On each host, set the relay and restart it (the apps' **Remote access** settings write the same keys):

```bash
mesh set --key relay.url --value https://relay.example.com
mesh set --key relay.tcp --value relay.example.com:8443
```

Both are resolved as one unit: set both, or neither. `relay.hosted` (default on) only applies while they are empty; `mesh set --key relay.hosted --value false` turns the hosted relay off for a host that uses direct or Tailscale routes alone. Flags and `$AGENT_MESH_RELAY_URL` still win over settings.

A device's relay token is bound to the address of the relay it was paired on, on any relay, so after a move pair it again on the new relay. Only a device paired by a daemon older than the per-relay tokens keeps working, and only while meshd still holds the old relay secret ([relay.md](relay.md), "The relay's address follows the host").

## The web client

The web client is a static build served over **HTTPS** from an origin your relay allows; the daemon itself only serves it on loopback (`meshd --web`). Build the public page with `web/scripts/build-hosted.sh` (it prints `web/dist-hosted`, and `VITE_DEFAULT_RELAY` names the relay it offers first; the client is at `/app/`, and `/` forwards to it, links included, unless the checkout has a landing page in `site/`), or the loopback page with `pnpm build:web`. The build includes `_headers` (the page's Content-Security-Policy and cache rules, in Cloudflare Pages' format: another host needs the same headers set its own way, [relay.md](relay.md#browser-clients)). Give the relay the page's origin, and the host the page's address so a browser sign-in code can open it:

```bash
mesh-relay --web-origin web.example.com --listen :8080 --client-listen :8443
mesh set --key web.public_url --value https://web.example.com/app
```

HTTPS is not optional: the page needs a secure context for the end-to-end encryption in the browser (`crypto.subtle`), for the service worker and installability, and for web push (on iPhone and iPad only in an installed app; Safari sends no push to a plain tab). A phone opening `http://192.168.1.5` gets none of them.

Ways to get a certificate without running a certificate authority:

- **Tailscale Serve**, when the devices are on your tailnet: it publishes a local address as an `https://<host>.ts.net` page with a real certificate, reachable by your paired devices (`tailscale serve --help` has the current syntax). Add that origin to `--web-origin`.
- **Your own domain behind Caddy**: a `reverse_proxy` to the static build (or to `meshd --web` on loopback) with automatic certificates; forward the daemon's API and WebSockets too if the page talks to the same origin.
- **Cloudflare Tunnel**: publish the same static build or reverse proxy without opening a port; HTTPS is Cloudflare's.
- **A self-signed certificate** works on desktops with a warning, but iOS needs the certificate trusted as a profile first; a public certificate from one of the options above is less work.

## Moving or removing a relay

Change `relay.url`/`relay.tcp` on each host, and point `web.public_url` at the new page. Everything reconnects; the old relay keeps nothing once it stops. To drop remote access entirely, set `relay.hosted=false` and leave both URLs empty: direct `--listen` and the built-in Tailscale node keep working, and the apps pair over those.
