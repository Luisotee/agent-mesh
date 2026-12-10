# Relay, TLS pinning, and QR/link pairing

`mesh-relay` connects mobile and remote clients to `meshd` instances running behind NAT without opening home router ports or trusting the relay with plaintext traffic.

## Architecture

- **Persistent host TLS identity:** On first start `meshd` generates an ECDSA P-256 self-signed certificate in `<state>/tls.crt` and `<state>/tls.key` (mode `0600`) and records its canonical SHA-256 DER fingerprint (`sha256:<64-lower-hex>`) in `meshd.json` (`cert_fingerprint`). If one half of the pair is missing or corrupt, `meshd` refuses to start rather than rotating the certificate and breaking paired clients' pins.
- **Zero-trust relay:** `meshd` dials out to `mesh-relay`'s `--listen` HTTP/WebSocket endpoint and keeps a control WebSocket open. For each client connection, the relay asks `meshd` to dial back with a single-use ticket and splices the raw byte streams (`TCP_NODELAY` on every socket). Inner TLS runs end to end between the client and `meshd`, pinned to the host's certificate fingerprint; the relay never terminates inner TLS and inspects zero payload bytes.
- **Direct TLS route (LAN / Tailscale):** Passing `meshd --listen <addr>` (off by default; `--tcp` remains plain loopback HTTP) serves the same `d.Handler()` over TLS with the same persistent certificate.
- **Built-in Tailscale:** `meshd --tailscale` joins a tailnet itself and serves the same TLS API there ("Built-in Tailscale" below).

## Endpoints and wire protocols

### 1. Relay HTTP/WebSocket listener (`mesh-relay --listen`, default `:8080`)

Designed to run behind `nginx-proxy-manager` (TLS on port `443` with WebSockets enabled).

- `GET /healthz` — returns `200 ok\n` for uptime monitoring.
- `GET /v1/daemon/control` — daemon control WebSocket (`Authorization: Bearer <relay_secret>`). Invalid or missing bearer token returns HTTP `401` before upgrade (daemon stops retrying on `401`/`403`), or `429` once its source is held off ("Per-source limits"; the daemon retries it with its backoff). The right secret is never held off.
  1. The relay's upgrade response carries a fresh nonce (`X-Agentmesh-Nonce`, 32 bytes, base64url without padding). Daemon sends binary `agentmesh.relay.v1.ControlFrame` (`Register{host_id, host_name, daemon_version, device_tokens, client_tokens, daemon_spki, proof}`); `daemon_spki` and `proof` prove its TLS key ("Binding a host id to its daemon").
  2. Relay registers the session if the host id is free, or bound to this daemon's key and its old session no longer answers a ping; otherwise it closes with `4002`. A session it replaces is closed with `4001` (`replaced`). Then it replies `Registered{host_id}`.
  3. Daemon sends `Ping{seq}` heartbeats (every 25 s, 10 s to answer, else it reconnects); relay replies `Pong{seq}`. Client-backoff resets only after the first `Pong`. The relay closes a control connection that sent no frame for 90 s (`ControlIdleTimeout`), so a daemon whose link died silently is offline at once rather than timing out every dial-back. The daemon's WebSocket handshake has 15 s.
  4. When an app connects, relay sends `DialBack{ticket, stream_id}`.
  5. Whenever its devices change, the daemon sends `ClientTokens{tokens}`, which replaces the host's set ("Client relay tokens").
  6. To sign a browser in, the daemon sends `ClientTokens` and then `PairingDrop{id, sealed, ttl_seconds}`; the relay answers `PairingDropAck{id, error}` (empty error: it holds the drop). An older relay ignores the frame, and the daemon reports that it got no answer ("Pairing drops").
- `GET /v1/daemon/stream?ticket=<rtk_...>` — daemon dial-back WebSocket (`Authorization: Bearer <relay_secret>`). Pre-upgrade HTTP errors: `401` on bad token (`429` from a source held off, as on the control endpoint), `400` on missing ticket, `404` on an unknown, already-used or expired ticket (tickets are atomically deleted on claim, and the relay drops an unclaimed one when its dial-back wait ends, so a late claim finds nothing).
- `GET /v1/client/connect?host_id=<host_id>` — the WebSocket client endpoint, for browsers (the hosted web client's WebAssembly dialer: "Browser clients"). Without an `Authorization` header it runs the MESH2 challenge as WebSocket messages after the upgrade; with `Authorization: Bearer <client_relay_token>` it checks the token before the upgrade, as before. A request whose `Origin` is neither the relay's own host nor one `--web-origin` names is refused with `403`. Pre-upgrade HTTP errors: `400` on missing `host_id`, `401` on bad bearer token, `503` if the daemon is offline (whatever the token: see "Client relay tokens"), `429` if the host has too many streams open or pending ("Streams per host") or the source is held off ("Per-source limits", with `Retry-After`), `504` on dial-back timeout. Each WebSocket message is capped at 4 MiB here: unlike the raw-TCP endpoint, a browser client gets no chunking, so it must send smaller messages. The relay reads a message in 32 KiB pieces and holds at most 16 of them for a stream whose other end is slower, so a stream costs it at most about 512 KiB each way, whatever the message size.
- `GET /v1/pair/{id}?wait=<seconds>` — a browser reads a pairing drop ("Pairing drops"): `200` with the sealed bytes (`application/octet-stream`, read once, then gone), or `204` when none came within `wait` seconds (at most 25; `0` or none answers at once). `400` on a malformed id, `403` from a page whose `Origin` the relay doesn't allow, `429` from a source held off or when too many browsers wait (4 waiting from one source, an IPv4 address or an IPv6 /64, since a browser waits on one code; 100,000 on the relay). An allowed `Origin` is named back in `Access-Control-Allow-Origin` (no credentials: the relay sets and reads no cookie).

Typed WebSocket close codes sent after upgrade on `/v1/daemon/control`:
- `4001` replaced: this session stopped answering pings and a new registration for its host id took over
- `4002` host in use: the host id is registered by a session that answers pings, or bound to another daemon key ("Binding a host id to its daemon"); the daemon retries with its backoff
- `4003` bad request / invalid handshake
- `4006` relay shutdown

### 2. Relay raw TCP client listener (`mesh-relay --client-listen`, default `:8443`)

Native apps (Android OkHttp, desktop Node) connect here directly over TCP (`TCP_NODELAY`) so they do not have to layer TLS over a WebSocket:

1. Client connects via TCP to `<relay_host>:8443`.
2. **MESH2** (every client of this version): the token never crosses the wire. Each line is ASCII, at most 512 bytes, and the whole handshake has 10 s:
   ```text
   C: MESH2 <host_id>\n
   S: CHAL <nonce>\n          (32 random bytes, base64url without padding)
   C: AUTH <mac>\n            (base64url, no padding)
   S: OK\n
   ```
   `mac = HMAC-SHA256(key = SHA-256(relay_client_token), "agentmesh-relay-v2\0" + host_id + "\0" + nonce)`. The `relay_client_token` (`amr_...`) is the paired device's own token ("Client relay tokens"). It authorizes connections only to `<host_id>`, and cannot register daemons or access other hosts. The relay checks the MAC against the hash of every token the host accepts ("Client relay tokens"), so it never needs the token.
   - **Old clients, `MESH1`:** `MESH1 <host_id> <relay_client_token>\n`, sent in the clear, is still answered (see "Versions" below) until the relay runs with `--no-mesh1`. A new client never falls back to it: a relay that answers a `MESH2` line with `ERR bad_request expected MESH1 …` is older than the client, and the client says so ("update mesh-relay") instead of sending the token.
   - Nothing may follow the `MESH2` line before the challenge arrives, and the relay sends no challenge for a host that is not connected (`ERR offline`).
3. Relay replies with one line:
   - `OK\n` — the daemon dialed back and the raw TCP socket is now spliced directly to the daemon's TLS listener.
   - `ERR <code> <message>\n` (`bad_request`, `auth`, `offline`, `busy`, `timeout`, `unavailable`) — connection closes immediately. `busy` is also what a source gets from the limits below.
4. Immediately after reading `OK\n`, the client starts a TLS 1.2+ handshake (`h2` or `http/1.1` ALPN) on the same socket, verifying that the server's leaf certificate SHA-256 matches the pinned `cert_fingerprint` from the pairing payload (`tlsutil.ErrPinMismatch` on mismatch).
5. Inside TLS, the client speaks standard ConnectRPC (`POST /agentmesh.v1.PairingService/RedeemPairing`, `POST /agentmesh.v1.MeshService/<Method>`) and terminal WebSockets (`GET /v1/term/<agent>?ticket=...`, using `http/1.1` ALPN).

## Client relay tokens

Each paired device has a relay token of its own, so the relay refuses a revoked device at the preamble, before it asks the daemon to dial back:

- **The token** is `"amr_" + base64url_nopad(HMAC-SHA256(relay_secret, "agentmesh-device-v1:" + host_id + ":" + device_id))`. The daemon stores nothing new: it derives each device's token again when it needs it. That is the token of a device paired by an older daemon. A device paired now, on any relay, gets a token keyed by `<state>/relay-client.key` mixed with the relay's normalised URL instead of the relay secret, so the token is unguessable without the key and worthless to another relay's operator ("Open relay"). A daemon that holds the relay secret keeps sending the old tokens beside the new ones, so devices paired before keep working.
- **The link carries it.** `CreatePairing` mints the device's id together with the pairing (`pairings.device_id`). The link's `rt` is that device's token, valid for the redemption itself and, once redeemed, for the device's whole life. Apps store it as before.
- **`Hello` carries it back for a move.** `Hello` answers a paired device or host link (never an agent) with the relay's address and the caller's own token for that relay (`relay_client_token`, field 16), derived per device like the pairing token, over the already authenticated and pinned connection; it is never logged, never in events, and never printed by `mesh hello`. A client that follows a relay move stores that token together with the new address in one write and re-dials with it; an empty token (a host older than per-move tokens) keeps the stored one and never clears it. With `--relay-old-url` the token is for the new relay (`cfg.Relay.URL`), which is what the client switches to: a client still on the old route keeps its old token until it switches.
- **The daemon tells the relay which tokens are valid**, by SHA-256 hash (the relay never holds a token):
  - `Register.device_tokens = true` carries the first set in `client_tokens`, atomically with registration.
  - Each change sends a `ClientTokens` frame that replaces the set: a pairing made, redeemed or pruned, a device revoked. A failed read of the set retries (1 s doubling to 30 s) until the frame is sent; the relay keeps the last set meanwhile.
  - The set holds every device whose token isn't revoked, and every open pairing with its remaining lifetime (`ClientToken.ttl_seconds`, relative so the relay's clock needn't match the host's), which the relay enforces by itself. At most 1000 entries per host, open pairings first.
- **The relay's check:**
  - A host registered with `device_tokens` is reached only by a token in its set (and not expired); anything else gets `ERR auth` / `401`, the host-wide token included.
  - A host registered without it (an older daemon) keeps the host-wide token, `"amr_" + base64url_nopad(HMAC-SHA256(relay_secret, "agentmesh-client-v1:" + host_id))`.
  - A host that isn't connected answers `offline` / `503` to any token, since its set is unknown.
  - `CreatePairing` returns before the relay has the new pairing's token (the push follows within moments), so a client that redeems a link over the relay at once, a script or a test, must retry `ERR auth` / `401` for a few seconds.
- **Versions:**
  - The preamble is `MESH2` ("Relay raw TCP client listener"); the relay still answers the old `MESH1 <host_id> <token>` line.
  - A new relay serves an old daemon by the host-wide token.
  - An old relay ignores the new fields and frame and refuses the new tokens, so upgrade the relay first. It also does not speak `MESH2`: a client of this version says "the relay is older than this app" rather than sending its token in the clear.
  - A device paired before per-device tokens holds the host-wide token, which a new daemon's relay refuses: it re-pairs to use the relay (direct routes are unaffected). So does a link made before the upgrade and not yet redeemed.

## MESH2: what it protects, and what it does not

Before MESH2 a device's relay token crossed port 8443 in cleartext, ahead of the inner TLS, so anyone on the path could read it and dial the host through the relay. Now only a proof of it does, bound to the relay's fresh nonce and the host id, so a capture can't be replayed.

- **What a token reaches:** the relay asks the host to dial back, and the inner TLS (pinned to the host's certificate) and the device's API token still guard everything after that. A leaked relay token costs an attacker the dial-back load on that one host, up to its stream cap ("Streams per host"), not its data; revoking the device refuses the token at once.
- **A relay's own copy:** the relay keeps each token as `SHA-256(token)` (`ClientToken.sha256`), and MESH2 uses that hash as the HMAC key, so a stolen hash is now enough to pass the preamble (under MESH1 a stolen hash was useless). That reaches the same dial-back and nothing more; the relay already holds the shared secret that derives every token, so it could mint any of them anyway. The hash only ever sits in the relay's memory (the daemon sends it on its control connection, which is over the relay's own TLS), never on disk.
- **A downgrade:** a client never sends MESH1, so someone on the path who answers `MESH2` with an old-relay error learns nothing. Only an old client still sends the token in the clear: update it, then run the relay with `--no-mesh1`.

## Per-source limits

Before a connection or request is authenticated it counts against its **source** (an IPv4 address, or an IPv6 `/64`), on one limiter shared by both listeners: a source held off on one is held off on the other.

- **Raw TCP listener:** a new connection has 3 s to send its first line (the rest of the handshake, 10 s): a real client sends it at once. At most 32 handshakes open at once per source; more get `ERR busy too many connections`. There is no cap over all sources, on purpose: one that idle connections could fill would let a few addresses lock every client out.
- **Failures:** 20 failed handshakes or requests within a minute hold the source off for a minute: `ERR busy too many failed attempts: wait a minute` on TCP, `429` with `Retry-After: 60` on HTTP (a source at its open cap gets `429` without it). A failure is a wrong proof or token, a bad line or request (a missing `host_id`), a wrong daemon secret, or a stall (no full line in time, or the client gone). An `ERR offline` / `503` answer has a budget of its own, 120 a minute: a client retrying a host that is switched off is not an attacker, but a source probing which hosts are online is still held off.
- **HTTP listener:** `/v1/client/connect` follows the same rules as a TCP handshake until its token is checked. `/v1/daemon/control` and `/v1/daemon/stream` count only a wrong secret: the right one always passes, so a daemon behind an address it shares with a misbehaving device is never locked out. An open relay instead limits new registrations per source (`--max-hosts-per-source`) and counts a missing or used ticket as a failed handshake. `/healthz` is not limited.
- **The source address:** on TCP it is the connection's remote address, so port 8443 must face clients directly: behind a TCP proxy or a NAT that hides the client address (Docker's userland proxy, say), every client shares one key and the limits apply to all of them together. On HTTP it is the peer address, unless the peer is a trusted proxy (`--trusted-proxy`, comma-separated CIDRs or addresses, default `127.0.0.1/32,::1/128`; empty trusts none): then it is the rightmost `X-Forwarded-For` entry that is not a trusted proxy itself, the one the proxy appended, which a client can't forge. A trusted peer can name any client in that header, so it can also get another address held off on both listeners: trust only the proxy (its address, or a network only it and the relay are on), never a wide range. A CDN in front of the proxy (Cloudflare, say) puts its edge in the header, so its ranges must be trusted too, or every client of one edge shares a key. A relay that serves TLS itself (`--tls-cert`) needs nothing; one behind nginx-proxy-manager on a Docker network must trust that network (step 3 of "Deploying `mesh-relay` to a VPS").
- A connection that passed the handshake counts against none of this (it counts against its host's stream cap instead, "Streams per host"). A source behind a shared address is held off together: a revoked device that keeps retrying can block its neighbours for a minute.

## Streams per host

A host has at most `--max-streams-per-host` streams (default 256, or 64 on an open relay: "Open relay") through the relay at once, dial-backs still pending and spliced streams together, over both client listeners; one more gets `ERR busy` on TCP and `429` on the WebSocket endpoint. The older cap of 64 pending dial-backs per host stays. Each stream holds at most about 512 KiB each way in the relay ("Relay HTTP/WebSocket listener"), so one host's token holder can't fill the relay's memory, which every host on it shares.

## Binding a host id to its daemon

Every daemon of a relay holds the one shared secret, so the secret alone can't tell which daemon owns a host id. The relay binds a host id to the daemon's TLS key instead (the key of the certificate whose common name is the host id, the one paired clients pin):

- **The proof.** The relay sends a fresh nonce in the control upgrade (`X-Agentmesh-Nonce`). The daemon puts its public key in `Register.daemon_spki` (PKIX DER) and, in `Register.proof`, an ECDSA signature by it over `SHA-256("agentmesh-relay-register-v1\0" + host_id + "\0" + nonce)`. A proof that doesn't verify is closed with `4003`.
- **The binding.** A proven registration binds its host id to the key's SHA-256 while the session lives and for five minutes after it ends (`PinGrace`), long enough for the daemon to reconnect after its link drops. While bound, a registration without that key is refused (`4002`).
- **A live session is kept.** A registration for a host id that already has a session replaces it only when that session doesn't answer a WebSocket ping within 5 s: a daemon reconnecting finds its old session dead, while a second claimant finds it alive and is refused (`4002`). Two daemons with the same id no longer evict each other in turns. One exception: a registration that proves a key replaces a session that proved none (and the id is not bound), so a secret holder registering without a proof can't keep a current daemon out.
- **The daemon retries.** A daemon whose registration is refused (`4002`) or whose session is replaced (`4001`) keeps retrying with its backoff (100 ms doubling to 30 s) and logs it once at error level; only a refused secret (`401`/`403`) stops it.
- **Versions.** An older daemon sends no proof: it gets only the "live session is kept" rule, and can't register an id bound to a key. An older relay sends no nonce, so a new daemon registers without a proof; it still retries after a `4001`.
- **Open mode's stale pin.** With no shared secret the relay still binds a proved key, but only while its holder is around: a pin whose holder has had no live registration for ten minutes is claimed by a new proved key (pins are memory-only, since the hosted relay stores nothing on disk). That is a denial of service only: a claimant without the device token hashes admits no client, and clients pin the host's certificate.
- **What the secret still trusts.** The relay secret derives every host's tokens, so a holder is trusted relay-wide by design. It can still claim the id of a host that has been offline for longer than the binding lasts, or that has not reconnected since the relay restarted (the binding is in memory only). Clients pin the host's certificate, so such a claimant reads nothing and gets no token: the host is just unreachable through this relay until the claimant leaves, and then it comes back by itself (within five minutes when the claimant proved a key of its own, as the binding outlives its session). Give the relay secret only to hosts you trust as much as each other, and keep its file unreadable to agents you don't (`--relay-token-file`, mode `0600`). Agents' file tools and the shell hook refuse `~/.config/agent-mesh-relay/`, the folder these docs keep it in (a guard against a careless read, like the state dir's secret paths: a token file elsewhere is not covered).

## The secret file and systemd credentials

An open relay (`--open`) needs no secret file at all. A secret relay refuses a secret file readable by others (mode `0600` or `0400`). A file inside `$CREDENTIALS_DIRECTORY` (a unit's `LoadCredential=`) may also be group-readable (`0440`, `0640`), since the service manager sets it so for the unit's user; a group write bit, or any bit for others, is still refused. With no `--token-file` and no `$AGENT_MESH_RELAY_TOKEN`, it reads `$CREDENTIALS_DIRECTORY/relay.token` when that exists, so a unit with `LoadCredential=relay.token:/path/to/relay.token` needs no flag.

## Open relay

`mesh-relay --open` runs a relay anyone may join: no invite, no shared secret, no account (this is the mode agent-mesh's own hosted relay runs in, "The hosted relay"). What differs from a relay with a secret:

- **No shared secret.** The relay has none, so a registration is trusted only through its key proof ("Binding a host id to its daemon"), which open mode requires: a daemon that proves no key, or that declares no client tokens (`Register.device_tokens`), is refused (`4003`), since its clients would otherwise be checked against a host-wide token derived from the empty secret, which anyone could compute. Devices' tokens then come from a per-host key (`<state>/relay-client.key`) mixed with this relay's address instead of the relay secret, so they are still unguessable, host-specific, and refused by any other relay; a daemon that still has the old shared secret keeps sending the old tokens as well, until its devices re-pair or are revoked. The daemon connects without an `Authorization` header (`--relay-token-file` and `$AGENT_MESH_RELAY_TOKEN` are ignored for an open relay, and a daemon started with one still works).
- **Caps instead of an invite gate**, so one host or one address can't cost the relay much:
  - `--max-hosts` (default 1000): a new host id over it is refused (`1013` with "relay is full" on its control connection); it is also the pin cap, so the memory the bindings and bandwidth buckets hold is bounded.
  - `--max-hosts-per-source` (default 30): new host ids one source (an IPv4 address or an IPv6 `/64`) may register in a minute; more gets `429`. The per-source handshake limits ("Per-source limits") apply unchanged, and a missing or already used ticket on `/v1/daemon/stream` counts as a failed handshake of its source.
  - `--max-streams-per-host` defaults here to 64 instead of a secret relay's 256, to bound the memory one host's streams share.
  - `--stream-idle-timeout` (default 30m): a spliced stream with no traffic either way for that long is closed and the client reconnects.
  - `--host-bandwidth` (default 5, in MiB/s) and `--host-burst` (default 32, in MiB): one token bucket shared by all of a host's streams, so one host can't use the relay's whole uplink for its own.
- **Pins never expire.** A proven host id stays bound to its key for the relay's life (`PinGrace` is not used), because there is no configured set of trusted hosts to fall back to; a relay restart drops every binding at once, which is safe since clients pin the host's own certificate.
- **Memory only:** no database and no state on disk, exactly as a secret relay. Registrations, pins and device-token hashes live in memory and go with the process.
- **Logs:** `--log-level` (default `warn` here, `info` otherwise) keeps open-relay logs to errors; refusals (`relay handshake refused`, `relay request refused`) are logged at `info`, so the source-address check (step 4 of "Deploying the MESH2 relay") needs a temporary `--log-level info`. A refusal names the source and the host id or the reason, never a token.

## The hosted relay

An installed `meshd` reaches its apps and the web client through agent-mesh's hosted open relay with nothing to set up: `https://relay.agent-mesh.luisotee.com` for web and HTTP, `relay.agent-mesh.luisotee.com:8443` for paired apps. The address ships in the daemon and the apps; the user never types it.

- **When it is used:** a daemon started with no `--relay-url`, `--relay-tcp` and no matching environment variables reads the host's settings. `relay.hosted` (default on) turns the hosted relay on; a non-empty `relay.url` or `relay.tcp` (`mesh set --key relay.url --value https://relay.example.com`) names a relay of your own instead and is used together, so set both for apps and the web client. All three restart the daemon. `meshd --relay-url none` keeps one host off every relay (direct and Tailscale routes only), whatever the settings say.
- **What it sees:** the relay carries the tunnel and nothing more. Its clients and the daemon speak TLS inside it, pinned to the host's certificate, so the relay can't read the traffic, and it stores nothing (no database, no accounts). While a connection is open it sees connection metadata: the source address, the host id, the timing and the number of bytes ([relay-privacy.md](relay-privacy.md)).
- **Turning it off** is `mesh set --key relay.hosted --value false` (or the apps' Remote access settings); the host then uses only the routes it is given, and the apps pair over direct or Tailscale.
- **Self-hosting** the same setup is a `mesh-relay --open` of your own (above) and `relay.url`/`relay.tcp` pointing at it; a private relay with a shared secret works the same way ("Deploying `mesh-relay` to a VPS", [self-hosting.md](self-hosting.md)).

## Browser clients

A browser can't open a raw TCP socket or set a header on a WebSocket, and its `fetch` can't pin a certificate. The hosted web client therefore runs a WebAssembly build of Go (`daemon/cmd/mesh-web`) that dials `/v1/client/connect` through the browser's WebSocket, answers the challenge below, and then runs Go's own TLS over the WebSocket, pinned to the host's certificate fingerprint exactly as a native client pins it (`tlsutil/pin`). Its HTTP/2 and terminal WebSockets go inside that TLS. The daemon can't tell it from any other client: it sees a dialed-back stream that starts a TLS handshake. The relay can't read or change the traffic.

The challenge, as WebSocket text messages after the upgrade:
1. The relay sends `CHAL <nonce>` (32 random bytes, base64url without padding). An offline host gets `ERR offline daemon offline` at once.
2. The client answers `AUTH <mac>`, the MESH2 MAC (`wire.PreambleMAC`: `HMAC(SHA-256(token), "agentmesh-relay-v2\0" + host_id + "\0" + nonce)`). The token itself never crosses the wire.
3. The relay asks the daemon to dial back and answers `OK`, then splices binary messages to the daemon's stream. On failure it answers `ERR <code> <message>` (`auth`, `offline`, `busy`, `timeout`, `bad_request`, `unavailable`) and closes.

Until the MAC is checked, a request counts against its source on the shared limiter ("Per-source limits"), as a raw TCP handshake does.

**Origins.** `mesh-relay --web-origin` (comma-separated) names the pages, besides one served from the relay's own host, that may use the browser endpoints: host patterns (`web.example.com`, `*.example.com`), which admit an https page only (plain http only on `localhost` or a loopback address, so a page anyone on the path can rewrite isn't let in by the short form), or full origins (`https://web.example.com`), whose scheme is the one written. A request with an `Origin` the list doesn't allow is refused. A request with no `Origin` (not a browser) is not affected. No browser endpoint uses cookies or any other ambient credential, so a page the relay allows still needs the device's token to reach a host.

**The hosted page's own headers** (deployed with it, not by the relay; `desktop/public-web/_headers` carries them to Cloudflare Pages, which serves the page, and any other static host needs the same set): `Content-Security-Policy: default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; connect-src 'self' https: wss:; img-src 'self' data: blob:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`, plus `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer` and `Cross-Origin-Opener-Policy: same-origin`. `hosted.html` carries the same policy (less `frame-ancestors`) as a `<meta>` tag, a fallback for a site deployed without the header. `'wasm-unsafe-eval'` lets the page compile its WebAssembly, and `connect-src` stays open to any `https:`/`wss:` because a user's relay may be their own.

**What the relay does not protect.** Whoever serves the hosted page serves the code that holds the device token and runs the TLS, so the page is trusted the way an app's binary is. The page meshd serves on loopback (`daemon/README.md`, "Web client") trusts no one else.

## Pairing drops

A browser signs in with a code instead of a link (`mesh pair-browser`, the apps' "Sign in a browser"):

- **The code** is 16 Crockford base32 characters (80 random bits), shown as `XXXX-XXXX-XXXX-XXXX`. HKDF-SHA256 derives two things from it: the drop's id (16 bytes, base64url), which the relay sees, and an AES-256-GCM key, which it never sees (`daemon/internal/pairing/drop.go`).
- **The drop** is the host's ordinary `agentmesh://pair` link (host id, certificate fingerprint, one-time token, relay URL, the new device's relay token), sealed with that key with the id as associated data. The daemon sends it on its control connection (`PairingDrop`). The relay keeps it in memory only, at most 4 KiB, 8 per host and 10,000 in all, for at most 5 minutes. It hands it to the first `GET /v1/pair/{id}` and forgets it, and a restart forgets every drop.
- **The browser** derives the id from the code, reads the drop, opens it, and redeems the pairing through the relay over pinned TLS (see "Browser clients"). The fingerprint is inside the sealed link, so the relay can't stand in for the host.
- **Who makes the code.** With no code, the host makes one: the caller, a phone or the desktop, shows it, as a QR code of `<web.public_url>/#pair=<code>&r=<relay>` when the setting `web.public_url` is set (with the host on the hosted relay, it defaults to the hosted page, so a fresh install hands out a working link). The phone scans the browser's code, or the browser types the phone's code (it may paste the full link); the fragment never reaches the page's server. The hosted page offers "Show a code" first and "Enter a code" second, takes its relay from an opened link's `r` param else its default, and never scans: the phone holds the camera. A page opened with such a link takes the fragment out of the address and fills its sign-in form (and refuses a link for a host it already has under another certificate, before spending the token), with a warning that a code someone sent would sign the browser in to their host: it never signs in on its own. With a browser's code, the browser shows it as a QR code of `agentmesh://browser?c=<code>&r=<relay>` and waits on the drop: a phone scans or types it, asks the user, and the host drops to that id. A code that names another relay than the host's is refused, since the browser waits on its own relay: this host uses its own relay, so open the link or scan the QR code the "Sign in a browser" screen shows (they carry the relay), which works only if that relay has a public HTTPS certificate; otherwise move the host to the hosted relay (`mesh set --key relay.url --value ''`, `mesh set --key relay.tcp --value ''`, `mesh set --key relay.hosted --value true`; a `--relay-url` flag or `$AGENT_MESH_RELAY_URL`/`$AGENT_MESH_RELAY_TCP` in a systemd drop-in wins over settings). The apps warn up front when the host is on its own relay.
- **Who may sign a browser in:** the host's own device or a paired device (`PairBrowser` admits `ACTOR_CLASS_DEVICE` only, never a read-only device or an agent), and never above itself. The device list names it "browser (signed in by <device>)", and the user gets a notice for every device paired.
- **Approving a browser's code gives it the host.** Whoever made the code gets the approving device's access (full control unless `read_only`), so a code someone sends with "please approve this" is the usual device-code phishing. `mesh pair-browser` and the apps' approve screens say so before anything else: approve only a code shown by a browser you are using now. The confirm is a primary button with a "Yes, sign this browser in" label, never a destructive one. A sign-in is a device like any other, which the user revokes from the device list, and its notice comes at once.
- **Why 80 bits are enough.** An attacker who holds the drop (the relay) must find the code within the pairing's 5 minutes to use it. After that, the token in it is spent or expired, and what is left (a fingerprint and a revoked-or-bound device's relay token) gives nothing. A shorter code would need a password-authenticated key exchange, which this design avoids.

## Pairing flow and URI contract

1. On the host, the local device (`device-local`) calls `MeshService/CreatePairing` (`mesh pair --name "Pixel 9"`). Paired remote devices are refused `CreatePairing`, `ListDevices`, and `RevokeDevice` (`PermissionDenied`).
2. `CreatePairing` stores only the SHA-256 hash of a one-time `amp_...` token (default TTL 10 minutes, max 24 h) and returns structured fields plus a canonical URI:
   ```text
   agentmesh://pair?v=1&h=<host_id>&fp=<sha256_fp>&t=<amp_token>[&hn=<host_name>][&r=<relay_url>][&rtcp=<relay_tcp>][&rt=<relay_client_token>][&d=<direct_url>][&n=<device_name>]
   ```
3. The app connects over either `Direct` (`d`, `https://...` with leaf pin `fp`) or `Relay` (`rtcp` + `h` + `rt` + pin `fp`), calls `PairingService/RedeemPairing{token, device_name}` (unauthenticated by bearer token, guarded by `auth.BrowserPolicy` and the single-use `amp_...` token), receives a permanent per-device `amt_...` bearer token (`ACTOR_CLASS_DEVICE` or `ACTOR_CLASS_READ_ONLY_DEVICE`), and persists `{host_id, device_token, cert_fingerprint, direct_url, relay_tcp, relay_client_token}`.
4. `CreatePairing`'s `mutations` record is scrubbed on redemption and expiry so the one-time pairing token is not retained on disk. A retry of `CreatePairing` with the same mutation id after that returns `FailedPrecondition` (`pairing already redeemed`), not an empty link. `DevicePaired` and `DeviceRevoked` events reach only the host's own device. A `relay_url` override keeps the configured relay's TCP address and client token when it names the same relay (scheme and host case-insensitive, default port and trailing slash ignored); any other relay gets neither.
5. `ListDevices` and `RevokeDevice` list paired devices and revoke a device's `amt_...` token; revocation immediately cancels the device's open `SubscribeEvents` and `/v1/term/*` streams, and the relay refuses the device's relay token from then on. A paired device unpairs itself with `RevokeSelf` (`mesh revoke-self`; a full-access or read-only device, never the host's own): the same revocation of its own token, streams and relay token, and the Android app's Remove asks for it before forgetting the host.

## Built-in Tailscale

`meshd --tailscale` makes the daemon a node of a tailnet, through tsnet, with nothing installed on the host. It works with Tailscale or with Headscale.

- **Flags** (each with an environment twin, for a systemd drop-in):
  - `--tailscale` (`AGENT_MESH_TAILSCALE=1`): join the tailnet.
  - `--tailscale-hostname` (`AGENT_MESH_TAILSCALE_HOSTNAME`, default `mesh-<host name>`, so it doesn't collide with the machine's own Tailscale node).
  - `--tailscale-port` (`AGENT_MESH_TAILSCALE_PORT`, default 443: tsnet has its own port space).
  - `--tailscale-control-url` (`AGENT_MESH_TAILSCALE_CONTROL_URL`): a **Headscale** server; empty is Tailscale's.
  - `--tailscale-auth-key-file` (`AGENT_MESH_TAILSCALE_AUTH_KEY_FILE`, mode `0600`, or `AGENT_MESH_TAILSCALE_AUTH_KEY`): an auth key (Tailscale's admin console, or `headscale preauthkeys create`), used only while the node needs login. meshd drops the variable from its environment at start, with or without `--tailscale`.
- **Login:**
  - Without an auth key, the node waits for login. Its URL is in meshd's log (once per URL) and in `mesh tailnet` (`TailnetStatus`), with the node's state, addresses and the direct address links get.
  - Only the host's own device may read it: whoever opens the URL attaches the node to their tailnet.
  - An expired node key shows as `NeedsLogin` again.
- **State** lives in `<state>/tailscale` (mode `0700`): the node key, so the node keeps its name and address across restarts. Delete it and the node joins again under a new address, and links to the old one stop working.
- **What it serves:** the same TLS API as `--listen`: same handler, same certificate and fingerprint, same device tokens. There is no plain HTTP, Funnel, Tailscale SSH, web client or Tailscale certificate.
- **Pairing** puts `https://<tailnet IPv4>[:port]` (`https://[<IPv6>][:port]` for a node with no IPv4 address) in the link's `d` once the node runs (an explicit `direct_url` wins; `--listen` is the fallback). The IP works whether or not the device resolves MagicDNS names. The device must be on the same tailnet (the Tailscale app), and it pins the fingerprint as on any direct route. The relay stays the link's fallback route.
- **Build:** meshd must be built with `-tags ts_omit_logtail,ts_omit_peerapiserver` (`install.sh` does). Otherwise tsnet uploads its logs to log.tailscale.com and runs Tailscale's peerapi on the node, so meshd refuses `--tailscale` in a build without them.
  - tsnet adds about 17 MB to meshd (28.6 to 45.8 MB) and about a minute to a cold build; the other binaries don't change.
  - It sets the module's floor at Go 1.27.4.
- **With systemd**, put the variables in a drop-in, `~/.config/systemd/user/agent-mesh.service.d/tailscale.conf` (`install.sh` leaves it alone):
  ```ini
  [Service]
  Environment=AGENT_MESH_TAILSCALE=1
  Environment=AGENT_MESH_TAILSCALE_AUTH_KEY_FILE=%h/.config/agent-mesh-relay/tailscale.key
  ```
  Then `systemctl --user daemon-reload && systemctl --user restart agent-mesh` and `mesh tailnet`.
- **Without tsnet:** a host that already runs Tailscale can use `meshd --listen <tailscale IP>:<port>` instead.

## Integration notes for Android and Desktop workers

- **Android (`android/`):**
  - `Route.Direct(httpsUrl, pinSha256)`: OkHttp client with custom `X509TrustManager` (checks `MessageDigest.getInstance("SHA-256")` of `chain[0].encoded` against `pinSha256`) and permissive `HostnameVerifier` (pinned leaf cert replaces DNS SAN checks).
  - `Route.Relay(relayTcpHostPort, hostId, relayClientToken, pinSha256)`: OkHttp `SocketFactory` subclass whose `createSocket()` opens a TCP `Socket` with `tcpNoDelay = true`, sends `MESH2 <hostId>\n`, answers the relay's `CHAL` with `AUTH <mac>`, reads a line expecting `OK`, and returns that connected `Socket` to OkHttp's `SSLSocketFactory` + the same pinning `TrustManager` (use HTTP/2 for ConnectRPC and HTTP/1.1 for terminal WebSockets).
- **Desktop (`desktop/`):** done. On the host's own device (`device-local`, a state-dir host) the "Pair a device" screen calls `CreatePairing` (name, read-only, lifetime, direct address), shows the link as a QR code and text, lists `ListDevices` and revokes with `RevokeDevice`, following `DevicePaired` and `DeviceRevoked`. Another machine adds the host by pasting the link: main (`electron/route.ts`, `electron/pair.ts`) parses and checks it, redeems the one-time token as Connect JSON over the link's route, and keeps `{host id, device id, token, pin, direct address, relay}`. Every request and terminal stream then goes over TLS pinned to the link's fingerprint: direct (`d`) first, the relay's raw TCP route (`MESH2`, `OK`) when direct can't be reached (and for a minute after), never an unpinned connection. A paired app is refused `CreatePairing`, `ListDevices`, `RevokeDevice` and `TailnetStatus` by the host, so it has no Pair a device screen. On the host's own device that screen also shows the built-in Tailscale node (`TailnetStatus`: state, login link and QR code, addresses) and fills the pairing form's address from it; the Android app labels a tailnet route (`100.64.0.0/10`, `*.ts.net`) and says the Tailscale app must be on the phone. `desktop/e2e/pairing.e2e.ts` runs both routes against a real `meshd` and `mesh-relay`.

## Deploying `mesh-relay` to a VPS

1. **Build or prepare the artifact locally:**
   - Binary: a release archive's `bin/mesh-relay` (`scripts/release.sh` builds `linux/amd64` and `linux/arm64`, `docs/releases.md`), or `daemon/packaging/relay/build-arm64.sh` for `daemon/bin/mesh-relay-linux-arm64` (~10 MB static binary), or `daemon/packaging/relay/Dockerfile` + `daemon/packaging/relay/compose.yaml` via Dockge.
2. **Generate the relay shared secret** (keep mode `0600`). Keep it, and the Tailscale key below, in a folder of your own (`~/.config/agent-mesh-relay/`), never in `~/.config/agent-mesh`, which is the installer's and links into the installed `share/`:
   ```bash
   ./mesh-relay --gen-token > relay.token
   chmod 600 relay.token
   # Required for the Docker container (USER 65532:65532, cap_drop: ALL; mesh-relay enforces mode 0600):
   sudo chown 65532:65532 relay.token
   ```
   For the root-owned systemd unit (`agent-mesh-relay.service`), skip the `chown`. For Dockge without a host-chowned file, drop `--token-file` and the volume from `compose.yaml` and set `AGENT_MESH_RELAY_TOKEN` in Dockge's `.env`.
3. **Open both ports (required):**
   - **Port `443` (via `nginx-proxy-manager`):** create a Proxy Host (e.g. `relay.example.com`) forwarding to `127.0.0.1:8080` (or `agent-mesh-relay:8080` on NPM's Docker network). Enable **WebSockets Support** and SSL, and in the Advanced tab set `proxy_read_timeout 3600s; proxy_send_timeout 3600s;` so idle control/stream WebSockets are not closed every 60 s.
   - **Host firewall and the Docker bridge:** a relay run by systemd and bound on NPM's Docker gateway (`--listen 172.x.0.1:8080`) is reached from NPM's container through the host's INPUT chain; with ufw (INPUT drop) allow it, e.g. `sudo ufw allow from <NPM's subnet> to 172.x.0.1 port 8080 proto tcp`, or NPM answers 504.
   - **`--trusted-proxy` (required behind NPM on a Docker network):** the relay then sees every request coming from NPM's container address, not loopback, so without `--trusted-proxy <that network>` (that network's subnet from `docker network inspect`, or a fixed one as `packaging/relay/compose.yaml` sets; not a wide range such as `172.16.0.0/12`, since any container in it could then name any client) **every client shares the proxy's key**: an internet scanner's failed requests hold off the user's own devices on `/v1/client/connect` for a minute at a time. A relay run by systemd behind a proxy on the same host (`127.0.0.1:8080`) is covered by the default; a relay in a container sees the Docker gateway (`172.x.0.1`) instead, so trust that network too. Check it as in step 4 of "Deploying the MESH2 relay".
   - **Port `8443/tcp` (raw TCP client stream):** because native clients run end-to-end pinned TLS directly over TCP port `8443` without NPM terminating TLS, open **TCP 8443** in **both**:
     1. Your cloud provider's firewall (on Oracle Cloud, the VCN **Security List**; Ingress Rule: Source `0.0.0.0/0`, IP Protocol `TCP`, Destination Port Range `8443`).
     2. The VPS host firewall (`iptables` / `ufw`, e.g. `sudo iptables -I INPUT -p tcp --dport 8443 -j ACCEPT` or `sudo ufw allow 8443/tcp` and save rules).
4. **Start `meshd` on your home machine:**
   ```bash
   meshd --state "$HOME/.local/state/agent-mesh-daemon" \
     --relay-url https://relay.example.com \
     --relay-tcp relay.example.com:8443 \
     --relay-token-file "$HOME/.config/agent-mesh-relay/relay.token"
   ```
5. **Create a pairing payload on the home machine:**
   ```bash
   mesh --state "$HOME/.local/state/agent-mesh-daemon" pair --name "phone"
   ```
6. **Monitoring:** point uptime-kuma at `https://relay.example.com/healthz`.

## Moving the relay or the knowledge home

Moving `mesh-relay`, or the daemon that holds the knowledge store and secrets, to another server keeps the identities if they move with it; only the addresses change. Which relay tokens survive is under "The relay's address follows the host".

- **The relay:** copy its shared secret (`--token-file`) to the new server. Tokens made from that secret (devices paired by a daemon older than the per-relay tokens, "Client relay tokens") stay valid; a token scoped to the old relay's URL is replaced by the `Hello` token for the new relay, so it moves without being paired again, except on a host older than per-move `Hello` tokens or a device that never connects in between. A relay behind a proxy with a public certificate needs nothing more. A relay serving its own self-signed certificate (`--tls-cert`, `--tls-key`) needs a new one for the new address, and each daemon's `SSL_CERT_FILE` (set in its systemd drop-in beside `AGENT_MESH_RELAY_URL`) rebuilt as the system CAs plus that certificate; keep the old one in the bundle while a rollback is possible. Keep the old relay running until the new one is verified.
- **The home daemon:** stop it, then copy its state dir and start the new one on the copy. Leave out `meshd.sock`, `meshd.lock`, `term/`, and on a host that ran agents `worktrees/`, `adopted/` and `probe/`, which point at paths and processes of the old server. `daemon.id`, `tls.{crt,key}` (the pinned fingerprint), `secrets.key`, `meshd.db` (with its `-wal` and `-shm` when present; a clean stop usually leaves none) and `hosts/` carry the host's identity, the store, the sealed secrets and its links. systemd's `%S` was `~/.config` on systemd 249 (Ubuntu 22.04) and is `~/.local/state` on systemd 255 (Ubuntu 24.04), so the unit's `--state` path may differ between the two servers. Copy the home user's `~/.ssh/known_hosts` too: `mesh ssh --sudo` checks host keys there, and every program a secret's policy allows (`--allow`) must be at the same path.
- **Order:** `mesh ssh` and `mesh with-host` sign at the home, so a copy made over them breaks the moment the old home stops. Open both connections first (or use a plain ssh key) and stop the old home from inside the copying session. The same holds for anything on the home's path afterwards: a relay restart or a unit drop-in that keeps the relay or the home from starting cuts `mesh ssh` with no way back, so make such changes with a second way in open: a break-glass key (`mesh break-glass add --host <host>`, then `mesh break-glass check`; `mesh ssh` refuses a command that stops or restarts agent-mesh on a host without one: `daemon/README.md`, "Break-glass keys"), a plain ssh key or the provider's console.
- **The relay's address follows the host:** a host names the relay it uses (`--relay-url`, `--relay-tcp`) in `Hello` to a paired device or host link (never to an agent), together with the caller's own relay client token for the new relay, and each one that holds a relay route keeps both in one stored write: a host link rewrites its row and link file, the desktop app (`electron/relay-follow.ts`, at start and every ten minutes) and the Android app (at each `Hello`) their stored route. The pin stays, so nothing is paired again. A token made from the relay secret (a device paired by a daemon older than the per-relay tokens) is accepted by any relay while meshd still holds that secret. meshd reads the secret only when the relay address comes from `--relay-url` or `$AGENT_MESH_RELAY_URL`, not from settings, so name the new relay there for as long as such devices remain. A host older than per-move `Hello` tokens names the new address but carries no token: the client keeps its stored one, so a token scoped to the old relay's URL (any device paired since the per-relay tokens) follows the move and then gets `ERR auth` until it is paired again, while a secret-made token keeps working while the secret is held. Dropping the secret at the end of a move therefore means first pairing again every device and host link that still holds a token made from it (one already moved to a token for the new relay is not affected). To move a relay:
  1. Start the new relay with the same secret (`--token-file`), and give meshd `--relay-url`/`--relay-tcp` for it and `--relay-old-url <old relay URL>` (`AGENT_MESH_RELAY_OLD_URL`). meshd then stays registered with both, sending each relay the tokens scoped to it plus, while it holds the secret, the ones made from the secret.
  2. Wait until every device and host link has connected over the old relay once and followed (`mesh devices` shows `last_used`: one used since step 1 has heard the new relay in its `Hello`, one used before it has not; a host link logs "a paired host moved its relay"; the desktop follows within ten minutes of being open). A phone follows the next time it connects. A device that then dials the new relay and gets `ERR auth` is on a host older than per-move `Hello` tokens: pair it again on the new relay.
  3. Drop `--relay-old-url` and stop the old relay. A device or link that did not connect in between still holds the old address and pairs again (`mesh pair --for-host --owned` on the home, `mesh host add --uri` on the other host; `mesh pair` for an app), and so does one whose host predates per-move `Hello` tokens and whose token is scoped to the old URL. `knowledge.home` names the link by name or id: re-add it under the same `--name`, or set `knowledge.home` to the new one (`mesh host add --knowledge-home` does both). A root can run that `mesh host add` itself: the daemon holds it for the user's yes in the apps (`daemon/README.md`, "A root asks; the user pairs"). A direct or Tailscale route is not affected.
  - **A device that stays off for the whole move** can't follow: it reaches nothing that knows the new address, and no code on the new side can reach it. The grace period is step 2 itself: keep `--relay-old-url` and the old relay running for as long as such a device may stay off (weeks, if need be; the host serves both relays meanwhile), or pair it again afterwards. A redirect from the old relay would need the old relay running just the same, so there is none. To spare the next move all of this, give the relay a DNS name (`--relay-url https://relay.example.com`, `--relay-tcp relay.example.com:8443`): moving it is then a change of the record, and nothing has to follow.

## Deploying the MESH2 relay (root, after merge)

Update in this order, because a new client refuses an old relay and an old client still works with a new one: **the relay, then meshd, then the apps.** Have a second way in first: `mesh break-glass add --host <relay host>` (and the home's host when it is another), a plain ssh key or the provider's console: `mesh ssh` signs through the home, so a relay restart that goes wrong cuts it with no way back.

1. **Build** the relay binary: `cd daemon && CGO_ENABLED=0 go build -o bin/mesh-relay ./cmd/mesh-relay` (add `GOOS=linux GOARCH=arm64` for the VPS; `packaging/relay/build-arm64.sh` does the arm64 build; a release archive's `bin/mesh-relay` also works).
2. **Copy** it to the relay host beside the running one and keep the old one: `scp bin/mesh-relay <relay>:/usr/local/bin/mesh-relay.new`, then on the host `mv mesh-relay mesh-relay.bak && mv mesh-relay.new mesh-relay` (adjust to the unit's `ExecStart`).
3. **Restart** it: `systemctl restart agent-mesh-relay`. Each daemon reconnects by itself within a few seconds (backoff up to 30 s).
4. **Check the source address.** The limits key on the connection's remote address, so port 8443 must reach `mesh-relay` with the real client address: with Docker, `network_mode: host` or the userland proxy off (`"userland-proxy": false` in `daemon.json`), and after the restart send one bad line from a machine of yours (`printf 'x\n' | nc <relay> 8443`): the log's `relay handshake refused` line must name that machine's address in `source=`, never the Docker bridge's gateway (`172.x.0.1`). A hidden address puts every client under one limit. Do the same on the HTTP side when the relay is behind a proxy: `curl -s -o /dev/null https://<relay>/v1/client/connect` (no `host_id`) from that machine must log `relay request refused` with its address in `source=`; the proxy's own address there means `--trusted-proxy` is missing or wrong ("Deploying `mesh-relay` to a VPS", step 3).
5. **Verify:** `curl -fsS https://<relay>/healthz`; `journalctl -u agent-mesh-relay -n 20` shows `mesh-relay serving` and `daemon registered` for each host; an app that is not updated yet still connects (`MESH1`).
6. **Update meshd** on every host: `./install.sh` (it restarts the daemon). Then `mesh host-ping --host <name>` from each host that links to another: it dials over the relay with MESH2.
7. **Update the apps, then wait for the gate.** The relay logs each host's MESH1 clients, at most once an hour per host: `relay MESH1 client accepted` (host, source). Once every app and daemon has updated and `journalctl -u agent-mesh-relay --since -7d | grep 'MESH1 client accepted'` shows nothing for a week, set `--no-mesh1` on the relay (`ExecStart=… --no-mesh1`, or the compose `command:`) so the cleartext line is refused; a client still on MESH1 then gets `ERR bad_request expected MESH2 <host_id>` and must be updated. Only after that can the MESH1 branch of `HandleClientConn` go.
8. **Rollback:** `mv mesh-relay.bak mesh-relay && systemctl restart agent-mesh-relay`. A MESH2 client then reports "the relay is older than this app", and an old client works.
9. **Optional:** to read the secret as a systemd credential, add `LoadCredential=relay.token:/etc/agent-mesh-relay/relay.token` to the unit, drop `--token-file`, and keep the console open for the first restart.
