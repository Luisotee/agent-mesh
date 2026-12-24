// Clicks through the four built versions and takes their pictures.
//   node scripts/pictures.mjs <build folder> <pictures folder>   (PLAYWRIGHT: a folder with playwright-core)
import { createServer } from "node:http"
import { createRequire } from "node:module"
import { mkdir, readFile } from "node:fs/promises"
import { extname, join, resolve } from "node:path"

const [build, out] = process.argv.slice(2).map((p) => resolve(p))
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT ?? "playwright-core")
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".woff2": "font/woff2" }
// Under a sub-path, to prove that the links are relative.
const server = createServer(async (req, res) => {
  const path = new URL(req.url, "http://x").pathname.replace(/^\/some\/path/, "")
  try {
    const body = await readFile(join(build, path.endsWith("/") ? `${path}index.html` : path))
    res.writeHead(200, { "content-type": TYPES[extname(path)] ?? "text/html" }).end(body)
  } catch {
    res.writeHead(404).end()
  }
}).listen(0)
await new Promise((r) => server.once("listening", r))
const base = `http://localhost:${server.address().port}/some/path`
await mkdir(out, { recursive: true })

const browser = await chromium.launch()
const problems = []
// An iPhone 14: 844 high, of which Safari leaves the page 664 between the status bar (47) and its own bar (133).
const PHONE = { width: 390, height: 664 }

async function framed(png, file, dark) {
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 2 })
  const [bg, fg, pill] = dark ? ["#1c1c1e", "#fff", "#3a3a3c"] : ["#f2f2f7", "#000", "#fff"]
  await page.setContent(`<body style="margin:0;background:${bg};color:${fg};font:600 16px sans-serif">
    <div style="height:47px;display:flex;justify-content:space-between;align-items:center;padding:0 32px">14:40<span style="font-size:13px">5G 82%</span></div>
    <img style="display:block;width:390px;height:664px" src="data:image/png;base64,${png.toString("base64")}">
    <div style="padding:10px 16px;font-weight:400"><div style="background:${pill};border-radius:12px;padding:12px;text-align:center">agent-mesh.luisotee.com</div>
    <div style="display:flex;justify-content:space-between;padding:12px 12px;font-size:20px;line-height:1"><span>‹</span><span>›</span><span>⇧</span><span>▢</span></div></div>`)
  await page.screenshot({ path: file })
  await page.close()
}

async function version(name, phone) {
  const at = `${name}-${phone ? "iphone" : "mac"}`
  const context = await browser.newContext(phone ? { viewport: PHONE, deviceScaleFactor: 2, hasTouch: true, isMobile: true } : { viewport: { width: 1440, height: 900 } })
  const page = await context.newPage()
  page.setDefaultTimeout(6000)
  page.on("console", (m) => ["error", "warning"].includes(m.type()) && problems.push(`${at}: ${m.text().slice(0, 300)}`))
  page.on("pageerror", (e) => problems.push(`${at}: ${e}`))
  const shot = async (what, dark = true) => {
    await page.waitForTimeout(700)
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    if (wide > 0) problems.push(`${at} ${what}: the page is ${wide}px too wide`)
    const file = join(out, `${at}-${what}.png`)
    if (phone) await framed(await page.screenshot(), file, dark)
    else await page.screenshot({ path: file })
  }
  const step = async (what, run) => {
    try {
      await run()
    } catch (e) {
      problems.push(`${at} ${what}: ${String(e).split("\n").slice(0, 4).join(" ")}`)
      await page.screenshot({ path: join(out, `FAILED-${at}-${what}.png`) })
    }
  }
  const see = (l) => l.filter({ visible: true }).first()
  const url = `${base}/${name}/index.html`
  await page.goto(url)
  await step("home", () => shot("home"))
  await step("open the lead", async () => {
    await see(page.getByRole("link", { name: /Show restock dates/ })).click()
    await see(page.getByRole("button", { name: "Approve plan" })).waitFor()
    await shot("plan")
  })
  await step("approve", async () => {
    await see(page.getByRole("button", { name: "Approve plan" })).click()
    await page.waitForTimeout(500)
    if (await page.getByRole("button", { name: "Approve plan" }).filter({ visible: true }).count()) throw new Error("the plan is still there")
  })
  await step("worker", async () => {
    if (name === "rail" && phone) {
      await see(page.getByRole("link", { name: "Back to the project" }).or(page.getByRole("button", { name: "Back to the project" }))).click()
      await see(page.getByRole("heading", { name: "shop", exact: true })).waitFor()
    }
    await see(page.getByRole("link", { name: /Product page badge/ })).click()
    await see(page.getByText("Lint and type check pass")).waitFor()
  })
  await step("message", async () => {
    const box = see(page.getByRole("textbox", { name: "Message the worker" }))
    await box.fill("Is the date localised?")
    await box.press("Enter")
    await see(page.getByText("Is the date localised?")).waitFor()
  })
  await step("back", async () => {
    await page.goBack()
    if (name === "rail" && phone) await page.goBack()
    await see(page.getByText(/The date is in the stock table|The date is already stored/)).waitFor()
  })
  await step("question", async () => {
    await page.goto(`${url}#/`)
    await see(page.getByRole("link", { name: /Work through TODO.md/ })).click()
    await page.getByRole("radio", { name: /Both at once/ }).first().check()
    await shot("question")
    await see(page.getByRole("button", { name: "Answer", exact: true })).click()
    await see(page.getByText("Both at once. Starting now.")).waitFor()
  })
  await step("new lead", async () => {
    await page.goto(`${url}#/new`)
    await see(page.getByRole("button", { name: "Where?" })).click()
    await see(page.getByRole("option", { name: /weather/ })).waitFor()
    await shot("new")
    await see(page.getByRole("option", { name: /weather/ })).click()
    await see(page.getByRole("textbox", { name: "What should the lead do?" })).fill("Cache the forecast for ten minutes")
    await see(page.getByRole("button", { name: "Start", exact: true })).click()
    await see(page.getByText("Reading the repo first")).waitFor()
  })
  await step("menu", async () => {
    await page.goto(`${url}#/`)
    await see(page.getByRole("button", { name: "More", exact: true })).click()
    await see(page.getByRole("menuitem", { name: "Computers" })).click()
    await see(page.getByText("macOS, 6 agents")).waitFor()
  })
  await step("light", async () => {
    await page.goto(`${url}?light#/a/restock`)
    await shot("light", false)
  })
  await context.close()
}

const only = process.env.ONLY?.split(",") ?? ["rail", "inbox", "pages", "columns"]
await Promise.all(only.flatMap((v) => [version(v, false), version(v, true)]))
await browser.close()
server.close()
console.log(problems.length ? problems.join("\n") : "all versions click through, no console errors, no sideways overflow")
process.exitCode = problems.length ? 1 : 0
