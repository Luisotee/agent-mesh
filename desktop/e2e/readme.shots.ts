import { execFileSync } from 'node:child_process'
import { existsSync, globSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { afterAll, beforeAll, test } from 'vitest'
import type { Page } from 'playwright-core'
import { AgentRole, AgentState, MessageType } from '../src/gen/agentmesh/v1/types_pb'
import { launchApp, openFromSidebar, type App } from './electron'
import { testBinaries, releaseBinaries, makeHost, until, type Host } from './harness'

/**
 * The README's pictures of the desktop app (`pnpm shots` runs this): a real meshd on a state dir of its own with the
 * fake Claude CLI (the harness the e2e tests use), two throwaway git repos named shop-api and shop-web, and made-up
 * messages. Never the live daemon, the user's runs or their repos. Frames go to $SHOTS_OUT (default ../docs/media).
 */

const out = path.resolve(process.env.SHOTS_OUT ?? path.join(import.meta.dirname, '../../docs/media'))
const frames = path.join(out, 'frames')

let host: Host
let app: App
let bins: string
let projects: string

const git = (repo: string, ...args: string[]) =>
  execFileSync('git', ['-C', repo, ...args], { env: { ...process.env, HOME: host.home, GIT_CONFIG_GLOBAL: '/dev/null', GIT_AUTHOR_NAME: 'dev', GIT_AUTHOR_EMAIL: 'dev@example.com', GIT_COMMITTER_NAME: 'dev', GIT_COMMITTER_EMAIL: 'dev@example.com' }, stdio: 'pipe' })

function makeRepo(name: string): string {
  const repo = path.join(projects, name)
  mkdirSync(repo, { recursive: true })
  git(repo, 'init', '-q', '-b', 'main')
  writeFileSync(path.join(repo, 'README.md'), `# ${name}\n`)
  git(repo, 'add', '.')
  git(repo, 'commit', '-q', '-m', 'init')
  return repo
}

/**
 * Claude's quota windows as `mesh statusline` records them (`<state>/claude-usage.json`), made up: the five-hour window
 * under pace, the weekly one under pace too. The host reads the file while it is under five minutes old.
 */
function stageQuota(): void {
  const at = (ms: number) => new Date(Date.now() + ms).toISOString()
  const windows = { five_hour: { used: 31, resets: at(2 * 3_600_000) }, seven_day: { used: 47, resets: at(2.5 * 86_400_000) } }
  writeFileSync(path.join(host.state, 'claude-usage.json'), JSON.stringify({ windows, fetched: Date.now() / 1000, source: 'statusline' }))
}

/** One turn of a Claude transcript, in the shapes Claude Code writes (the chat view reads this file). */
type Step = { say: string } | { tool: string; input: Record<string, unknown>; result: string }

/**
 * The fake Claude writes "Working on: <prompt>" for every prompt; a README picture wants a believable conversation, so
 * the transcript the fake wrote for `prompt` is replaced by one written here, before the chat is opened.
 */
async function writeTranscript(prompt: string, steps: Step[]): Promise<void> {
  const find = () => globSync(path.join(host.home, '.claude/projects/*/*.jsonl')).filter((f) => readFileSync(f, 'utf8').includes(JSON.stringify(prompt).slice(1, -1)))
  // The prompt reaches the fake a moment after the agent reports idle again.
  await until('the fake to record the prompt', () => find().length > 0, 15_000)
  const files = find()
  if (files.length !== 1) throw new Error(`expected one transcript for "${prompt}", found ${files.length}`)
  const session = path.basename(files[0]!, '.jsonl')
  const lines: string[] = []
  let n = 0
  const at = () => new Date(Date.now() - (60 - n) * 20_000).toISOString()
  const line = (kind: 'user' | 'assistant', content: unknown) => {
    n++
    lines.push(JSON.stringify({ type: kind, uuid: `${session}-${n}`, timestamp: at(), sessionId: session, isSidechain: false, message: { role: kind, content } }))
  }
  line('user', prompt)
  for (const [i, step] of steps.entries()) {
    if ('say' in step) line('assistant', [{ type: 'text', text: step.say }])
    else {
      const id = `toolu_${session}_${i}`
      line('assistant', [{ type: 'tool_use', id, name: step.tool, input: step.input }])
      line('user', [{ type: 'tool_result', tool_use_id: id, content: step.result }])
    }
  }
  writeFileSync(files[0]!, `${lines.join('\n')}\n`)
}


/**
 * A frame burst for an animated picture: PNG frames of the page, as fast as the page can be captured, into
 * frames/<clip>/ with each frame's duration and the poster frame in clips.json (`scripts/clips.py` turns it into
 * <clip>.webp). `mark()` picks the poster; `stop()` ends the burst.
 */
function record(page: Page, clip: string) {
  const dir = path.join(frames, clip)
  mkdirSync(dir, { recursive: true })
  const starts: number[] = []
  let poster = 0
  let running = true
  const done = (async () => {
    while (running) {
      starts.push(Date.now())
      await page.screenshot({ path: path.join(dir, `${String(starts.length - 1).padStart(3, '0')}.png`) })
    }
  })()
  return {
    mark: () => { poster = Math.max(0, starts.length - 1) },
    async stop() {
      running = false
      await done
      const end = Date.now()
      const durations = starts.map((s, i) => (starts[i + 1] ?? end) - s)
      writeFileSync(path.join(dir, 'clips.json'), JSON.stringify({ durations, poster }))
    },
  }
}

beforeAll(async () => {
  bins = testBinaries()
  // Made-up quota readings for the footer's two bars per CLI: agy's rows here, Claude's file in `stageQuota`.
  const agyUsage = ['Gemini 4 Neon\tFive-Hour Limit Remaining\t42%\t4h', 'Gemini 4 Neon\tWeekly Limit Remaining\t68%\t3d'].join('\n')
  host = makeHost(bins, { hostName: 'workstation', agyUsage, listen: process.env.SHOTS_LISTEN, maxLifetime: process.env.SHOTS_HOLD ? '4h' : undefined, fakeClaudeEnv: { FAKECLAUDE_TRANSCRIPT: '1', FAKECLAUDE_BOX: '1' } })
  await host.start()
  stageQuota() // before the app starts: the footer reads the quota when it connects, then once a minute
  projects = mkdtempSync(path.join(os.tmpdir(), 'amd-projects-'))
  mkdirSync(frames, { recursive: true })
  app = await launchApp({ state: host.state, home: host.home })
  await app.page.setViewportSize({ width: 1440, height: 1010 })
})

afterAll(async () => {
  await app?.stop()
  await host?.dispose()
  releaseBinaries(bins)
  if (projects) rmSync(projects, { recursive: true, force: true })
})

test('stage a run and take the README pictures', async () => {
  const { page } = app
  const api = makeRepo('shop-api')
  const web = makeRepo('shop-web')
  const idle = (id: string) => until('the agent to be idle', async () => (await host.client().getAgent({ agent: id })).agent?.state === AgentState.IDLE)

  await page.getByRole('status', { name: /Host .*, ready/ }).waitFor()
  await host.client().setSetting({ key: 'titles.model', value: { kind: { case: 'stringValue', value: 'off' } } })
  // The plan of a worker in shop-api is the user's to answer, so it waits in "Waiting on you".
  await host.client().setSetting({ key: 'repos.user_approves_plans', value: { kind: { case: 'listValue', value: { values: [{ kind: { case: 'stringValue', value: api } }] } } } })

  const { run } = await host.client().startRun({ title: 'Back-in-stock badge' })
  const { agent: lead } = await host.client().spawnAgent({ runId: run!.id, repo: web, slug: 'lead', role: AgentRole.ROOT, kind: 'claude', tier: 'mid' })
  await idle(lead!.id)
  const asLead = host.client(host.agentToken(lead!.id))
  const { agent: apiWorker } = await asLead.spawnAgent({ about: 'return restockedAt on GET /products/:id', repo: api, slug: 'restocked-at', role: AgentRole.WORKER, kind: 'claude', tier: 'strong' })
  const { agent: webWorker } = await asLead.spawnAgent({ about: 'show the back-in-stock badge', repo: web, slug: 'badge', role: AgentRole.WORKER, kind: 'claude', tier: 'mid' })
  await idle(apiWorker!.id)
  await idle(webWorker!.id)

  const ask = (id: string, text: string) => host.client().promptAgent({ agent: id, text })
  const leadPrompt = 'shop-web needs restockedAt from shop-api for the "back in stock" badge: hand shop-api the field and build the badge here'
  await ask(lead!.id, leadPrompt)
  await idle(lead!.id)
  const badgePrompt = 'Add the back-in-stock badge to the product card: show it when restockedAt is within the last 7 days'
  await ask(webWorker!.id, badgePrompt)
  await idle(webWorker!.id)

  await writeTranscript(leadPrompt, [
    { say: 'This splits across two repos: shop-api has to return the field, shop-web shows the badge. I will start a worker in shop-api for the field (it plans first) and take the badge in shop-web myself.' },
    { tool: 'Bash', input: { command: 'mesh spawn --repo ../shop-api --slug restocked-at --tier strong', description: 'Start a worker in shop-api' }, result: 'started shop-api-restocked-at (claude, opus, planning)' },
    { tool: 'Bash', input: { command: 'mesh spawn --repo . --slug badge --tier mid', description: 'Start a worker for the badge' }, result: 'started shop-web-badge (claude, sonnet)' },
    { say: 'Both workers are running. shop-api-restocked-at will send its plan for review before it changes anything; the badge worker already has its task.' },
  ])
  await writeTranscript(badgePrompt, [
    { say: 'I will start from the product card and its tests.' },
    { tool: 'Read', input: { file_path: 'src/components/ProductCard.tsx' }, result: 'export function ProductCard({ product }: { product: Product }) {\n  return (\n    <article className="card">\n      <h3>{product.name}</h3>\n      <Price value={product.price} />\n    </article>\n  )\n}' },
    { tool: 'Edit', input: { file_path: 'src/components/ProductCard.tsx', old_string: '      <Price value={product.price} />', new_string: '      <Price value={product.price} />\n      {isBackInStock(product.restockedAt) && <Badge>Back in stock</Badge>}' }, result: 'The file src/components/ProductCard.tsx has been updated.' },
    { tool: 'Bash', input: { command: 'pnpm test -- ProductCard', description: 'Run the card tests' }, result: ' ✓ src/components/ProductCard.test.tsx (5 tests) 41ms\n\n Test Files  1 passed (1)\n      Tests  5 passed (5)' },
    { say: 'The badge shows when `restockedAt` is within the last 7 days and is hidden for `null` (the field shop-api-restocked-at is adding). `isBackInStock` has its own tests; `pnpm test` passes.' },
  ])

  await page.getByRole('status', { name: /Host .*, ready/ }).waitFor()
  await openFromSidebar(page, 'shop-web-lead')
  await page.waitForTimeout(1200)
  await openFromSidebar(page, 'shop-web-badge')
  await page.waitForTimeout(1200)
  await page.screenshot({ path: path.join(out, 'desktop-chat.png') })

  const asApi = host.client(host.agentToken(apiWorker!.id))
  const planText = [
      '# Plan: return `restockedAt` on GET /products/:id',
      '',
      '## Findings',
      '- `products.restocked_at` already exists (migration 0042) but `ProductDto` drops it (`src/products/dto.ts:18`).',
      '- The handler reads through `ProductRepo.find`, which selects every column.',
      '',
      '## Steps',
      '1. Add `restockedAt: string | null` (ISO 8601) to `ProductDto` and its mapper.',
      '2. Document the field in `openapi.yaml`.',
      '3. Tests: the field is present, and `null` for a product never restocked.',
      '',
      '## Done when',
      '`pnpm test && pnpm lint && pnpm build` pass.',
    ].join('\n')
  await asApi.sendMessage({ to: 'parent', type: MessageType.PLAN, body: planText })

  const waiting = page.getByRole('region', { name: 'Waiting on you' })
  await waiting.getByRole('button', { name: /sent a plan/ }).waitFor({ timeout: 30_000 })
  await waiting.getByRole('button', { name: /sent a plan/ }).click()
  const plan = page.getByRole('article', { name: 'Plan from shop-api-restocked-at' })
  await plan.waitFor()
  const scrollPlan = (top: boolean) => plan.evaluate((el, t) => { for (const e of [el, ...el.querySelectorAll('*')]) if (e.scrollHeight > e.clientHeight + 4 && getComputedStyle(e).overflowY !== 'visible') e.scrollTop = t ? 0 : e.scrollHeight }, top)
  await scrollPlan(true)
  await page.waitForTimeout(1200)
  await page.screenshot({ path: path.join(out, 'desktop-run.png') })

  // Settings › Knowledge on made-up entries: example.com names and documentation addresses (RFC 5737), never the user's.
  // `knowledge.home` is empty, so the store is this throwaway host's own.
  const c = host.client()
  await c.setKnowledgeHost({ name: 'web-1', address: '203.0.113.10', port: 22, user: 'deploy', about: 'the shop front end and its nginx', services: [{ name: 'shop-web', port: 3000, about: 'the storefront' }], notes: 'Restart with `systemctl restart shop-web`.' })
  await c.setKnowledgeHost({ name: 'db-1', address: '203.0.113.11', port: 22, user: 'deploy', about: 'Postgres for shop-api', services: [{ name: 'postgres', port: 5432, about: 'the shop database' }], notes: '' })
  await c.setKnowledgeNote({ name: 'deploys', about: 'how a release goes out', body: 'Merge to main, then run the deploy script on web-1. Never deploy on a Friday.', kinds: ['claude'] })
  await c.setSecret({ name: 'registry-token', kind: 'env', about: 'token for the shop container registry', value: new TextEncoder().encode('made-up-token-0000') })
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  const settings = page.getByRole('region', { name: 'Settings' })
  await settings.getByRole('button', { name: 'Knowledge', exact: true }).click()
  await settings.getByText('web-1', { exact: true }).first().waitFor({ timeout: 15_000 })
  await page.waitForTimeout(1200)
  await page.screenshot({ path: path.join(out, 'desktop-knowledge.png') })

  // The README's picture strip: more of the app, as JPEGs under <out>/tour. Same throwaway host and made-up run.
  const tourDir = path.join(out, 'tour')
  mkdirSync(tourDir, { recursive: true })
  const tour = (name: string) => page.screenshot({ path: path.join(tourDir, `${name}.jpg`), type: 'jpeg', quality: 88 })

  const palette = page.getByRole('combobox', { name: 'Search commands' })

  // A permission the user must answer: a push is never a worker's or a root's to make.
  await openFromSidebar(page, 'shop-web-lead')
  const leadPanel = page.getByRole('article', { name: 'shop-web-lead' })
  await leadPanel.getByRole('region', { name: 'Chat' }).waitFor({ state: 'visible' })
  await idle(lead!.id)
  await ask(lead!.id, '/perm Bash git push origin main')
  const permission = leadPanel.getByRole('article', { name: 'Permission from shop-web-lead' })
  await permission.getByText('git push origin main').waitFor({ timeout: 30_000 })
  await page.waitForTimeout(800)
  await tour('permission')
  await permission.getByRole('button', { name: 'Deny…' }).click()
  await page.getByLabel('Why shop-web-lead may not').fill('open a pull request instead')
  await page.getByRole('button', { name: 'Deny', exact: true }).click()
  await until('the permission to be answered', async () => (await permission.count()) === 0)
  await idle(lead!.id)

  // Watch all: every live agent as a tile.
  await page.keyboard.press('Control+Shift+P')
  await palette.fill('watch all')
  await page.keyboard.press('Enter')
  await page.waitForTimeout(1800)
  await tour('watch')
  await page.keyboard.press('Escape')

  // Usage and cost: the quota windows with their pace, and what each model spent.
  await page.getByRole('button', { name: /^Quota.*open usage and cost/ }).click()
  await page.getByRole('region', { name: 'Usage' }).getByRole('heading', { name: /Usage and cost of/ }).waitFor()
  // The throwaway host's fake agy lists models whose efforts the shipped tiers don't match: a warning a real host would not show.
  await page.getByText('An effort a tier asks for is not offered by a model of its chain').first().evaluate((el) => { let n = el as HTMLElement; while (n.parentElement && n.parentElement.innerText.length < 300) n = n.parentElement; n.style.display = 'none' }).catch(() => {})
  await page.waitForTimeout(2500)
  await tour('usage')

  // The Android pictures are taken from a phone against this same run (`android/README.md`, "Pictures for the README"): SHOTS_HOLD=<dir> keeps the
  // host up after the desktop pictures and writes a pairing link (for SHOTS_LISTEN, which the phone reaches by `adb reverse`)
  // to <dir>/pair.uri until <dir>/release exists.
  const hold = process.env.SHOTS_HOLD
  if (hold) {
    const listen = process.env.SHOTS_LISTEN
    if (!listen) throw new Error('SHOTS_HOLD needs SHOTS_LISTEN=127.0.0.1:<port>')
    mkdirSync(hold, { recursive: true })
    const pairing = await host.client().createPairing({ name: 'phone', ttlSeconds: 7200n, directUrl: `https://${listen}` })
    writeFileSync(path.join(hold, 'pair.uri'), pairing.uri)
    // The CLI clip (`scripts/termclip.py`) runs the real `mesh` against this host while it is held.
    writeFileSync(path.join(hold, 'env.sh'), `export PATH='${bins}':"$PATH"\nexport MESH_STATE='${host.state}'\n`)
    await until('the phone shots to finish', () => existsSync(path.join(hold, 'release')), 3 * 3_600_000)
    // The phone's Approve (or the CLI clip) may have answered the plan: the hero clip needs one waiting.
    await asApi.readInbox({}) // an unread answer (the phone's) blocks a new plan
    await asApi.sendMessage({ to: 'parent', type: MessageType.PLAN, body: planText })
  }

  // The animated pictures, taken last because the first one answers the plan (the phone pictures above need it waiting).
  // 1. hero: the plan waits in "Waiting on you", is opened and approved; the pipeline then moves on.
  await openFromSidebar(page, 'shop-web-lead')
  await page.mouse.move(700, 500)
  const hero = record(page, 'hero')
  await page.waitForTimeout(1500)
  await waiting.getByRole('button', { name: /sent a plan/ }).first().click()
  const card = plan.last()
  await card.waitFor()
  await card.evaluate((el) => { for (const e of [el, ...el.querySelectorAll('*')]) if (e.scrollHeight > e.clientHeight + 4 && getComputedStyle(e).overflowY !== 'visible') e.scrollTop = 0 })
  await page.waitForTimeout(2200)
  hero.mark()
  await card.getByRole('button', { name: 'Approve' }).hover()
  await page.waitForTimeout(700)
  await card.getByRole('button', { name: 'Approve' }).click()
  await page.waitForTimeout(4500)
  await hero.stop()
}, process.env.SHOTS_HOLD ? 4 * 3_600_000 : undefined)
