// The maintainers' collector of rating evidence (docs/model-routing.md, "Checking ratings"): hosts POST the daily
// counts of `mesh ratings share` to /v1/evidence, anonymously. It keeps the payload (schema-checked, size-capped)
// and the UTC day it came, never an address, a header or a time of day. A per-sender limit keys on a hash of the
// address with a secret salt and the day (SALT, a Worker secret), so the address itself is never stored and keys of
// different days cannot be linked; the limit rows go the next day. Schema 2 (daily, since the last successful send,
// with model version and size bands) is the current format; schema 1 is still accepted for installed versions but
// kept out of tallies (its 30-day windows repeat).

const MAX_BYTES = 256 * 1024; // the daemon's own cap (ratings_share.go, ratingsShareMax)
const MAX_CELLS = 2000;
const PER_DAY = 20; // posts per sender key a day: a host sends one a day; the rest is room for shared addresses
const ALL_PER_DAY = 20000; // posts kept a day from everyone: past it, 429, so many addresses cannot fill the database
const KEEP_DAYS = 400; // evidence older than this is deleted
const CLIS = new Set(["claude", "agy", "opencode", "codex", "cursor", "copilot"]);
const JOBS = new Set(["build", "build_ui", "plan", "review", "research", "lookup", "understand", "lead",
  "judge_classify", "judge_rubric", "judge_ui", "judge_app"]);
const LEVELS = new Set(["light", "mid", "strong"]);
const RATINGS = new Set(["", "unsuitable", "light", "mid", "strong"]);
const BANDS = new Set(["le100", "le300", "le800", "gt800"]);
const COUNTS = ["prs", "rounds", "fix_rounds", "findings", "agreed", "blocking", "reviews", "review_findings",
  "review_agreed", "up_switches", "failed", "closed_unmerged", "overruled"];
const CELL_KEYS_V1 = new Set(["model", "cli", "job", "level", "rating", ...COUNTS]);
const CELL_KEYS_V2 = new Set([...CELL_KEYS_V1, "version", "author_bands", "reviewer_bands"]);
const BAND_KEYS = new Set(["band", "n", "serious"]);
const TOP_KEYS = new Set(["schema", "version", "chains_serial", "window_days", "cells"]);

// Reports of an offensive agent reply, sent by the Android app's "Report this reply" (POST /v1/report): the text the
// user confirmed and the UTC day, nothing else. Kept REPORT_DAYS days, deleted by the daily cron; read only by the
// maintainers (README.md here).
const REPORT_MAX_BYTES = 32 * 1024; // the app sends at most 4,000 characters
const REPORT_MAX_CHARS = 4000;
const REPORTS_PER_DAY = 10; // per sender key a day
const REPORTS_ALL_PER_DAY = 1000;
const REPORT_DAYS = 30;

const count = (v) => v === undefined || (Number.isInteger(v) && v >= 0 && v <= 1_000_000);

function checkBands(v) {
  if (v === undefined) return "";
  if (!Array.isArray(v) || v.length > 4) return "bad bands";
  for (const b of v) {
    if (typeof b !== "object" || b === null || Array.isArray(b)) return "bad band";
    for (const k of Object.keys(b)) if (!BAND_KEYS.has(k)) return "unknown band key " + k;
    if (!BANDS.has(b.band)) return "bad band name";
    if (!count(b.n) || !count(b.serious)) return "bad band count";
  }
  return "";
}

// check returns why a payload is refused, or "" when it is sound. Unknown keys are refused: nothing rides along.
// Schema 1 keeps its old shape; schema 2 adds version and size bands and a window of at most 30 days.
export function check(p) {
  if (typeof p !== "object" || p === null || Array.isArray(p)) return "not an object";
  for (const k of Object.keys(p)) if (!TOP_KEYS.has(k)) return "unknown key " + k;
  if (p.schema !== 1 && p.schema !== 2) return "unknown schema";
  if (typeof p.version !== "string" || !/^[0-9A-Za-z.+-]{1,64}$/.test(p.version)) return "bad version";
  if (!Number.isInteger(p.chains_serial) || p.chains_serial < 0 || p.chains_serial > 1_000_000) return "bad chains_serial";
  const maxWindow = p.schema === 2 ? 30 : 90;
  if (!Number.isInteger(p.window_days) || p.window_days < 1 || p.window_days > maxWindow) return "bad window_days";
  if (!Array.isArray(p.cells) || p.cells.length === 0 || p.cells.length > MAX_CELLS) return "bad cells";
  const cellKeys = p.schema === 2 ? CELL_KEYS_V2 : CELL_KEYS_V1;
  for (const c of p.cells) {
    if (typeof c !== "object" || c === null || Array.isArray(c)) return "bad cell";
    for (const k of Object.keys(c)) if (!cellKeys.has(k)) return "unknown cell key " + k;
    if (typeof c.model !== "string" || !/^[a-z0-9][a-z0-9.-]{0,63}$/.test(c.model)) return "bad model";
    if (!CLIS.has(c.cli) || !JOBS.has(c.job) || !LEVELS.has(c.level)) return "bad cli, job or level";
    if (c.rating !== undefined && !RATINGS.has(c.rating)) return "bad rating";
    if (c.version !== undefined && (typeof c.version !== "string" || !/^[0-9A-Za-z._+-]{1,64}$/.test(c.version))) return "bad version";
    for (const k of COUNTS) if (!count(c[k])) return "bad count " + k;
    const whyA = checkBands(c.author_bands); if (whyA) return whyA;
    const whyR = checkBands(c.reviewer_bands); if (whyR) return whyR;
  }
  return "";
}

async function senderKey(salt, day, addr) {
  const data = new TextEncoder().encode(salt + "\n" + day + "\n" + addr);
  const hash = await crypto.subtle.digest("SHA-256", data);
  return [...new Uint8Array(hash)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

const reply = (status, text) => new Response(text + "\n", { status, headers: { "content-type": "text/plain" } });

const daysAgo = (n) => new Date(Date.now() - n * 86400000).toISOString().slice(0, 10);
const dropOldReports = (env) => env.DB.prepare("DELETE FROM reports WHERE day < ?").bind(daysAgo(REPORT_DAYS)).run();

export default {
  async scheduled(_event, env) {
    await dropOldReports(env);
  },

  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname === "/health") return reply(200, "ok");
    const report = url.pathname === "/v1/report";
    if (!report && url.pathname !== "/v1/evidence") return reply(404, "not found");
    const maxBytes = report ? REPORT_MAX_BYTES : MAX_BYTES;
    if (request.method !== "POST") return reply(405, "POST only");
    if (!(request.headers.get("content-type") || "").startsWith("application/json")) return reply(415, "JSON only");
    // A length is required, so no body is read past the cap (the runtime holds a body to its declared length).
    const declared = request.headers.get("content-length");
    if (declared === null || !/^[0-9]+$/.test(declared)) return reply(411, "length required");
    if (Number(declared) > maxBytes) return reply(413, "too large");
    if (!env.SALT) return reply(503, "not configured");

    const day = new Date().toISOString().slice(0, 10);
    // The prefix keeps a report's limit apart from a host's evidence limit behind the same address.
    const addr = (report ? "report\n" : "") + (request.headers.get("cf-connecting-ip") || "");
    const key = await senderKey(env.SALT, day, addr);
    await env.DB.prepare("DELETE FROM limits WHERE day < ?").bind(day).run();
    const row = await env.DB.prepare(
      "INSERT INTO limits (key, day, n) VALUES (?, ?, 1) ON CONFLICT (key) DO UPDATE SET n = n + 1 RETURNING n",
    ).bind(key, day).first();
    if (row && row.n > (report ? REPORTS_PER_DAY : PER_DAY)) return reply(429, "too many today");
    const table = report ? "reports" : "evidence";
    const today = await env.DB.prepare(`SELECT COUNT(*) AS n FROM ${table} WHERE day = ?`).bind(day).first();
    if (today && today.n >= (report ? REPORTS_ALL_PER_DAY : ALL_PER_DAY)) return reply(429, "too many today");

    const body = await request.arrayBuffer();
    if (body.byteLength > maxBytes) return reply(413, "too large");
    let payload;
    try {
      payload = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(body));
    } catch {
      return reply(400, "not JSON");
    }
    if (report) {
      const text = payload?.text;
      if (typeof text !== "string" || !text.trim() || text.length > REPORT_MAX_CHARS || Object.keys(payload).length !== 1) {
        return reply(400, "want {text}");
      }
      await dropOldReports(env);
      await env.DB.prepare("INSERT INTO reports (day, text) VALUES (?, ?)").bind(day, text).run();
      return reply(201, "kept");
    }
    const why = check(payload);
    if (why) return reply(400, why);

    const cutoff = new Date(Date.now() - KEEP_DAYS * 86400000).toISOString().slice(0, 10);
    await env.DB.prepare("DELETE FROM evidence WHERE day < ?").bind(cutoff).run();
    await env.DB.prepare(
      "INSERT INTO evidence (day, schema, version, chains_serial, window_days, cells) VALUES (?, ?, ?, ?, ?, ?)",
    ).bind(day, payload.schema, payload.version, payload.chains_serial, payload.window_days, JSON.stringify(payload.cells)).run();
    return reply(201, "kept");
  },
};
