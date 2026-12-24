# web

agent-mesh in a browser: React and TypeScript, styled with Tailwind and shadcn/ui-style components on Base UI. One source makes two pages:

- **The page meshd serves** (`web.html`, `src/web-main.tsx`, built into `dist-web/`): it talks to the daemon that served it, same-origin, with its own device token. What meshd does for it (who may call, the headers, signing in with `mesh pair --web`) is in [`../daemon/README.md`](../daemon/README.md#web-client), "Web client".
- **The hosted page** (`hosted.html`, `src/hosted-main.tsx`, built into `dist-hosted/`): a public site serves it at `/app/` (`/` is the landing page of `site/`, or a forward to `/app/` without one), and it reaches each host through that host's relay, end to end encrypted ([`../docs/relay.md`](../docs/relay.md), "Browser clients"; publishing it: [`../docs/self-hosting.md`](../docs/self-hosting.md)).

`CLAUDE.md` has the commands, the layout and the rules.

## Trying it by hand

Give the daemon a state dir of its own, never the real one:

```bash
state=$(mktemp -d)                                   # keep the path short: a unix socket path holds about 107 bytes
(cd ../daemon && go build -o bin/ ./cmd/... && go build -o bin/claude ./internal/testutil/fakeclaude)
pnpm build:web
../daemon/bin/meshd --state "$state" --cli claude=../daemon/bin/claude --web 127.0.0.1:47699 --web-dir "$PWD/dist-web" &
../daemon/bin/mesh --state "$state" pair --web       # the link that signs the browser in
```

## Icons and their licence

The vendor marks (`src/vendor-marks.ts`: Claude, Google Gemini, GitHub Copilot, OpenCode, DeepSeek, Moonshot AI, Z.ai, Alibaba Qwen, MiniMax, Xiaomi, Tencent, Meituan, NVIDIA, Mistral AI) are the paths of [simple-icons](https://github.com/simple-icons/simple-icons) 16.38.1, released under CC0 1.0; xAI, StepFun and Reflection are from [lobe-icons](https://github.com/lobehub/lobe-icons), released under the MIT licence below. The marks themselves remain their owners' trademarks. OpenAI and Meta (Muse) allow their marks only with permission: their models show the mark of the CLI they run on, as does a model whose maker is unknown. Codex shows a terminal of our own (`codex`), and a CLI the page doesn't know a letter badge. The desktop app (`Vendor` in `app/crates/client/src/models.rs`) and Android (`derive/Vendor.kt`) follow the same rules. To add one, copy its `path` from `icons/<name>.svg` (or lobe-icons' `Mono` component) into `vendor-marks.ts` and map its provider prefix or family word in `vendor.ts`.

lobe-icons, MIT License, Copyright (c) 2023 LobeHub: Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions: the above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software. THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
