# site

Four prototypes of the public website, to choose a direction from: `rail/`, `task/`, `manual/` and `mesh/`, with an index page to all of them. Only the chosen one stays.

`pnpm install && pnpm build` writes a static folder to `dist/` that runs from any path of a web server (not from `file://`: browsers refuse its scripts there).

React, TypeScript, Vite and Tailwind. `src/components/ui/` is copied in by the shadcn CLI: `animated-beam` from Magic UI (MIT; the beam also measures under a zoom), the rest from shadcn/ui (MIT). Motion (MIT) drives the scrolling, Lucide (ISC) has the icons, and the fonts are Fontsource packages (OFL-1.1). The comparison table is read from the repo's `README.md` at build.
