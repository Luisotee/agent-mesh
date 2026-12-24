# design-webclient

Four clickable directions for the browser client, to choose one from: `rail/`, `inbox/`, `pages/` and `columns/`, with an index page to all of them. Made-up data, no daemon behind them, not the product. Only the chosen one stays.

`pnpm install && pnpm build` writes a static folder to `dist/` that runs from any path of a web server (not from `file://`: browsers refuse its scripts there). `PLAYWRIGHT=<a playwright-core folder> node scripts/pictures.mjs dist <folder>` clicks through all four at 1440 and 390 and takes their pictures; the iPhone ones are Chromium at the size Safari leaves, with Safari's bars drawn around it.

- `src/data.ts`, `src/store.tsx`: the projects, and the address (`#/`, `#/p/<project>`, `#/a/<agent>`, `#/new`), so Back works.
- `src/parts/`: what all four share: chat, plan and question cards, composer, New lead, the menu and its static surfaces.
- `src/<version>/`: a version's layout and colours.
- `src/components/ui/`: copied in by the shadcn CLI (shadcn/ui on Base UI, MIT).

Made by hand because no library has them: an agent's disc, the limit ring, the five-step bar and the agent tree. Motion (MIT) and Lucide (ISC); the fonts are Fontsource packages (OFL-1.1); the vendor marks are from simple-icons (CC0 1.0).
