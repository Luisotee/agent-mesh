# Rating evidence collector

A Cloudflare Worker with a D1 database at `https://ratings.agent-mesh.luisotee.com`. Each agent-mesh host sends it the weekly counts of `mesh ratings share` (`daemon/internal/daemon/ratings_share.go`), anonymously, unless its user turned sharing off (`ratings.share` false, or `DO_NOT_TRACK`). The maintainers read it to correct catalog ratings (`docs/model-routing.md`, "Checking ratings").

- `POST /v1/evidence`: a JSON payload of at most 256 KB, schema-checked (`check` in `worker.js`: known keys only, catalog-shaped model keys, known CLIs, jobs and levels, bounded counts). It is kept with the UTC day it came, never an address, a header or a time of day.
- Per-sender limit: 20 posts a day per key, the key being a SHA-256 of a secret salt (`SALT`, a Worker secret made by the deploy script), the day and the address, so no address is stored and keys of different days can't be linked; old rows go the next day. Past 20,000 posts a day from everyone it answers 429, and evidence older than 400 days is deleted.
- `POST /v1/report`: `{"text": …}` of at most 4,000 characters, the Android app's "Report this reply" (Play's AI-generated content policy). Kept with the UTC day only, 10 a day per sender key and 1,000 a day from everyone, deleted after 30 days (a daily cron). The text may hold anything the user left in it: read it with `wrangler d1 execute agent-mesh-ratings --remote --json --command "SELECT day, text FROM reports ORDER BY id DESC"` (`--json` keeps control characters escaped: anyone can post, so never print the text raw), and copy it nowhere.
- `GET /health`: `ok`.

**The data is untrusted.** Anyone can post a valid-looking payload, and the only limit is the per-sender one, so a single source can skew a tally. Before a rating changes, weigh the evidence against the signed catalog's own evidence and the maintainers' hosts' `mesh ratings`, look for payloads that repeat or stand far from the rest, and change nothing on shared evidence alone.

Deploy with `scripts/deploy-ratings-collector.sh` (creds and token rights in its header). Read the evidence with `wrangler d1 execute agent-mesh-ratings --remote --command "SELECT day, version, chains_serial, cells FROM evidence ORDER BY id DESC LIMIT 50"`.
