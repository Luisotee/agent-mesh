# Security

## Reporting a vulnerability

Please report it privately through [GitHub's private vulnerability reporting](https://github.com/Luisotee/agent-mesh/security/advisories/new) (the repo's Security tab), not in a public issue. Say what you found, how to reproduce it and what it lets someone do.

## What to know about the threat model

- **Workers run without permission prompts** (`--dangerously-skip-permissions`) so they can work unattended. They are confined by convention and deny lists, not by a sandbox: each works in its own git worktree on a `mesh/<run>/<slug>` branch, read-only agents run under a deny list, and workers are told to push only their own branch and never merge or deploy. Run agent-mesh only where that is acceptable, or turn it off (`mesh set --key skip_permissions --value false`). A report that shows a way past the deny lists is in scope.
- **The daemon answers on a local socket by default.** Network listening (`meshd --listen`) is opt-in, and another device reaches it only after you pair it (`mesh pair`: a one-time link, a certificate-pinned connection) or through your own relay. Pairing, device tokens and the relay are in scope.
- **The relay secret is trusted relay-wide.** Every daemon of one relay holds the same secret. The relay binds a host id to its daemon's TLS key and keeps a live session, but a holder of the secret can still claim a host id while that host is offline (past a five-minute grace, or after a relay restart). Clients pin the host's certificate, so this costs reachability through the relay, not data ([`docs/relay.md`](docs/relay.md#binding-a-host-id-to-its-daemon)). Share one relay only among hosts you trust alike.
- **App updates** install only a release whose minisign signature over `SHA256SUMS` verifies against the key the app ships ([`docs/releases.md`](docs/releases.md#the-apps)).
- **Secrets** (keys, tokens) are sealed in the knowledge store on one home host; agents use them through `mesh secret run` / `mesh ssh` and never read them. A way to read a value is in scope; what the design does and does not stop is in [`daemon/README.md`](daemon/README.md).
- **Agents run as your user.** The daemon's API keeps an agent to its own class (an asker or reviewer to its own text, an agent off the device's token, a guest run of a host you link but do not own off your knowledge and secrets), and the deny lists keep the CLIs' tools off the state dir's secret and token files. Neither stops a determined process of your user from reading the state dir: that limit is stated in [`daemon/README.md`](daemon/README.md) ("Limits, stated plainly"). A way past these checks through the API is in scope.
- **Bug reports to GitHub** are redacted heuristically, not guaranteed ([what is sent](docs/configuration.md#bug-reports)).

Only the latest commit on `main` is supported.
