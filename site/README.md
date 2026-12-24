# site

The public landing page: a prerendered page, and `/privacy`. It follows one message to its report, with a pinned card that shows one part of the app at a time, and then tells what that story has no place for.

`pnpm install && pnpm build` writes a static folder to `dist/`: `index.html`, and everything else under `site/`, since the browser client shares the address. It runs from any path of a web server (not from `file://`: browsers refuse its scripts there).

- `src/facts.ts` holds the example the page tells and the list of CLIs. The project in it is made up. The models are what `mesh route` picked for the plans named there, so check them again when the catalog changes.
- `src/page/story.tsx` is the scroll story, `src/page/super.tsx` the app with a super project open, `src/page/page.tsx` the rest of the page. `src/page/back-to-install.tsx` is the Install button that comes back when one scrolls up past the first screen. The pinned card shows the stage under the middle of the window, computed from the scroll position alone.
- `public/404.html` answers an unknown address. Without it Cloudflare Pages answers with the front page and 200, which under `/assets/` would be kept for a year as a script.
- `public/site/enter.js` sends old links of the browser client and the installed web app on to `/app/`; every other visit, a paired browser's too, stays on the page. `?home` keeps the installed app on it.
- `src/analytics.ts` counts visits with PostHog (EU) without cookies and without their library (it posts the few events itself), and `public/_worker.js` passes them on from `/ingest/`, so the browser talks to this site alone. It counts only on agent-mesh.luisotee.com, only in a build given `VITE_POSTHOG_KEY`, and sends addresses without their query and fragment. A click is counted when the element has `data-count`.
- `privacy.html` and `src/page/privacy.tsx` are `/privacy`, built from `docs/privacy.md`, with no script.
- `install.md` is the page a coding agent fetches, written at build time from `docs/install.md` by `scripts/install-doc.mjs` (called from `scripts/prerender.mjs`): two contributor sections are dropped and relative links point at the repo. The same file extracts the prompt block under "Let your agent install it": `vite.config.ts` defines it at build time so only the prompt ships to the landing page (`src/content.ts`), and the build fails if docs/install.md lacks its headings or block, or if README.md's prompt differs. `web/public-web/_headers` serves `/install.md` as plain text with `no-cache`.
- `public/site/preview.png` is the picture a shared link shows: the first screen at 1200 by 630. Take it again when that screen changes.
- `src/app/` holds HTML copies of the Rust app's parts (`app/crates/app/src/`), with its sizes, colours and words. The round pictures of the agents (`Disc`, `LeadDisc`) and the framed rail of a super project follow the coming design, not today's app. A change to one of those parts there is made here too.

React, TypeScript, Vite and Tailwind. `src/components/ui/` is copied in by the shadcn CLI from shadcn/ui (MIT). Lucide (ISC) has the icons, and the fonts are Fontsource packages (OFL-1.1).
