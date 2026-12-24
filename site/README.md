# site

Two designs of the public website, to choose a direction from, with an index page to both. Only the chosen one stays.

- `task/` (One task) follows one message to its report. A pinned card shows one part of the app at a time.
- `rail/` (Rail) has a room for each strength, with the app's project rail as its navigation.

`pnpm install && pnpm build` writes a static folder to `dist/` that runs from any path of a web server (not from `file://`: browsers refuse its scripts there).

- `src/story.ts` holds the example both pages tell and the facts they name. The project in it is made up. The models are what `mesh route` picked in balanced mode for a host with Claude Max, Google AI Pro and OpenCode Go, so check them again when the catalog changes.
- `src/app/` holds HTML copies of the Rust app's parts (`app/crates/app/src/`), with its sizes, colours and words. A change to one of those parts there is made here too.

React, TypeScript, Vite and Tailwind. `src/components/ui/` is copied in by the shadcn CLI from shadcn/ui (MIT). Motion (MIT) drives the scrolling, Lucide (ISC) has the icons, and the fonts are Fontsource packages (OFL-1.1).
