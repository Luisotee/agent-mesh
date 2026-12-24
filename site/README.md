# site

The public landing page: one page, prerendered. It follows one message to its report, with a pinned card that shows one part of the app at a time, and then tells the rest more briefly.

`pnpm install && pnpm build` writes a static folder to `dist/`: `index.html`, and everything else under `site/`, since the browser client shares the address. It runs from any path of a web server (not from `file://`: browsers refuse its scripts there).

- `src/facts.ts` holds the example and the figures the page names. The project in it is made up. The models are what `mesh route` picked for the plans named there, so check them again when the catalog changes.
- `src/page/story.tsx` is the scroll story, `src/page/page.tsx` the rest of the page.
- `public/site/enter.js` sends old links of the browser client, and people who use it, on to `/app/`.
- `public/site/preview.png` is the picture a shared link shows: the first screen at 1200 by 630. Take it again when that screen changes.
- `src/app/` holds HTML copies of the Rust app's parts (`app/crates/app/src/`), with its sizes, colours and words. The round pictures of the agents (`Disc`, `LeadDisc`) follow the coming design, not today's app. A change to one of those parts there is made here too.

React, TypeScript, Vite and Tailwind. `src/components/ui/` is copied in by the shadcn CLI from shadcn/ui (MIT). Motion (MIT) drives the scrolling, Lucide (ISC) has the icons, and the fonts are Fontsource packages (OFL-1.1).
