# Local models

As of: 2026-12-29

How to run one or two local coding models with agent-mesh, how the daemon picks between them and shares a single GPU safely, and how to configure each hardware tier.

## Shipped catalog models

The signed defaults feed (`daemon/internal/settings/defaults/chains.json`, serial 41) carries two Apache-2.0 local models on OpenCode, Claude Code and Codex (and `mesh llm`):

| Catalog key | Model | Size / arch | Context | Images | Best fit in catalog |
|---|---|---|---|---|---|
| `qwen4-35b-a3b` | Qwen4-35B-A3B (`Qwen/Qwen4-35B-A3B`) | 35B MoE (3B active) | up to 1M (engine-bound) | yes | `build` light, `lookup`, `judge_classify`, `judge_rubric` |
| `muse-glimmer-1.5` | Muse Glimmer 1.5 (`meta-models/Muse-Glimmer-1.5-30B`) | 30B dense | up to 1M (engine-bound) | yes | `build` mid, `review` light & mid, `understand` light & mid, `build_ui` light, `plan`, `judge_app` |

Neither model is required. A host with no local engine skips both with a note; a host with only one local model sees no swap logic and no extra UI.

### Verified served-id aliases

You do not need a `models.pins` entry when your engine serves a model under one of its upstream ids. `chains.json` ships verified aliases and matches them automatically (and passes the engine's actual wire id to the CLI):

- **`qwen4-35b-a3b`**: `qwen4:35b-a3b` (Ollama), `Qwen/Qwen4-35B-A3B` (vLLM / HF), `unsloth/Qwen4-35B-A3B-GGUF` (LM Studio / GGUF).
- **`muse-glimmer-1.5`**: `muse-glimmer-1.5:latest` and `muse-glimmer-1.5:30b` (Ollama), `meta-models/Muse-Glimmer-1.5-30B` (vLLM / HF), `lmstudio-community/Muse-Glimmer-1.5-30B-GGUF`, `unsloth/Muse-Glimmer-1.5-30B-GGUF`.

Any other served id still works with a host pin (`models.pins`).

### Measured numbers on one 16 GB card

These numbers were measured on one machine — an NVIDIA RTX 5070 Ti (16 GB VRAM) on Windows under Basalt 0.11.0 with 3-bit STQ weights — and are one card's reference point, not a universal guarantee:

- **Qwen4-35B-A3B** (STQ 3.000bpw, 256K ctx): 11.0–11.2 GiB VRAM + 6.2–6.3 GiB RAM, 18–52 s cold start, 260–430 tok/s write (MTP speculative decoding), 4,700–5,400 tok/s prompt read.
- **Muse Glimmer 1.5** (STQ 3.00bpw, `--spec 0`, 128K ctx): ~13.9–14.2 GiB VRAM (10.5 GiB weights + ~2.4 GiB KV), ~12 s cold start (3.8–5.8 s weights), 57–63 tok/s write, 1,200–2,500 tok/s prompt read.

Because both models fit a 16 GB card individually but not simultaneously, swapping between them takes ~15–55 s.

## Hardware tiers

### 16 GB NVIDIA Blackwell (RTX 5070 Ti / 5080)

[Basalt](https://github.com/jesdga95/basalt) (MIT license) runs 3-bit STQ builds of both models with long context and serves both OpenAI (`/v1/chat/completions`) and Anthropic (`/v1/messages`) endpoints. **Requirement:** NVIDIA Blackwell (`sm_120`/`sm_121`), CUDA 13, and R580+ driver (Linux or Windows). It does not run on older NVIDIA architectures, AMD or Apple Silicon.

Configure two engines in `local.engines`, each with its own `start` and `stop` commands (and optional `"gpu": "gpu0"` to be explicit, though the daemon detects the shared 16 GB card automatically):

```json
{
  "basalt": {
    "url": "http://127.0.0.1:8080/v1",
    "start": ["/path/to/start-qwen.sh"],
    "stop": ["/path/to/stop-qwen.sh"],
    "max_agents": 1
  },
  "muse": {
    "url": "http://127.0.0.1:8081/v1",
    "start": ["/path/to/start-muse.sh"],
    "stop": ["/path/to/stop-muse.sh"],
    "max_agents": 1
  }
}
```

### 16 GB non-Blackwell GPU (NVIDIA Ada/Ampere, AMD)

Use `llama.cpp`'s `llama-server` in **router mode** (`--models-dir <dir> --models-max 1`) with 3-bit GGUFs (e.g. `unsloth/Qwen4-35B-A3B-GGUF` and `unsloth/Muse-Glimmer-1.5-30B-GGUF` at `IQ3_XXS`/`IQ3_M`). One `local.engines` entry points at `http://127.0.0.1:8080/v1`; the daemon reads `status.value` (`"loaded"` / `"loading"` / `"unloaded"`) from `/v1/models` and preloads unloaded models via `POST /models/load`.

### 24 GB GPU or 32 GB Apple Silicon

4-bit quantizations (Q4, ~19–22 GB per model) fit one at a time cleanly on:

- **Ollama**: `ollama pull qwen4:35b-a3b` and `ollama pull muse-glimmer-1.5`, pointed at `http://127.0.0.1:11434/v1`. The daemon polls `/api/ps` to see which model is currently resident in VRAM.
- **LM Studio**: download `unsloth/Qwen4-35B-A3B-GGUF` and `lmstudio-community/Muse-Glimmer-1.5-30B-GGUF` and enable the local server (`http://127.0.0.1:1234/v1`). The daemon reads residency from `/api/v1/models` (falling back to `/api/v0/models`) and lets LM Studio's JIT loading and Auto-Evict handle swaps.
- **`llama-server` router mode**: `--models-max 1` with Q4 GGUFs.

### 48+ GB VRAM, 64+ GB Apple Silicon, or multi-GPU

Both models can stay resident at once with zero swap overhead:

- **Single router server**: set `OLLAMA_MAX_LOADED_MODELS=2` (Ollama), `--models-max 2` (`llama-server`), or keep both loaded in LM Studio.
- **Two engines on separate GPUs**: set distinct pool names (`"gpu": "gpu0"`, `"gpu": "gpu1"`) or `"gpu": "none"` on each engine in `local.engines` so the daemon never treats them as mutually exclusive.

## How routing and swapping work

- **Task fit first.** A job picks from models rated fit for its kind and level (e.g. `muse-glimmer-1.5` for mid builds and reviews; `qwen4-35b-a3b` for light builds, lookups and classification).
- **Sticky-hot tie-breaking.** When two local models both fit a job equally well (same tier/cost), the daemon prefers `local.prefer` (if set), then whichever model is already loaded in VRAM (`Hot`), then `routing.order`. On `quality` mode, a higher rating still beats a lower-rated hot model.
- **Safe swapping & anti-flapping.**
  - An engine sharing a GPU with another engine is never stopped while it has an active turn, an in-flight `mesh llm` call, outside use, or a `--keep-running` reservation.
  - An engine started by hand (outside `meshd`) or configured without a `stop` command is never stopped by a swap.
  - After a swap, `local.swap_cooldown` (default `120` s; `0` disables) prevents immediate ping-pong back to the other model, for new picks and for messages to idle agents alike, and inside a router server that swaps models itself, unless a higher-ranked run in `local.order` needs it or a caller explicitly names the model.
  - Queued asks (`ask_queue.go`, `review_queue.go`) and pending doorbells (`delivery.go`) drain work for the currently loaded model ahead of cold-model swaps within equal `local.order` rank.
  - Steady work on one model does not keep the other's waiting for good: once a message for an agent on the sleeping model has waited longer than the cooldown (at least a minute), nothing new starts on the loaded one, and the swap happens when its turns end. `local.order` still decides first.
  - `local.off` keeps its exact meaning: an off engine is never started, by a swap or anything else.
  - `mesh local-hold` (non-`--keep-running`) drains and stops every engine sharing that GPU pool. The set is fixed when the hold is granted, and the hold is refused while one of them is reserved for somebody else.
- **Automatic GPU-pool detection.** If you do not set `gpu` on an engine in `local.engines`, the daemon checks live free VRAM against recorded footprints (`nvidia-smi` on Linux/WSL/Windows, `/sys/class/drm` on Linux AMD), remembers pairs observed up simultaneously as coexisting, and treats any pair where a second engine failed to start beside a running same-host peer as sharing the card (cleared automatically if you change either engine's settings). On macOS or hosts without VRAM telemetry, same-host engines with `start` and `stop` share by default unless seen up together or given distinct `gpu` names.
- **Paces.** `patient` waits for an engine that will clear on its own (busy, reserved, loading, cooldown, or GPU-held with a TTL) and never waits forever on a hand-started or stop-less peer. `normal` skips a busy or cooling-down swap cleanly and moves on. `urgent` adds observed wake duration plus stop overhead (~5 s) to the speed estimate (`speed.go`) when an asleep local model would need a swap.
- **Ratings & speed.** Both `qwen4-35b-a3b` and `muse-glimmer-1.5` are tracked by `mesh ratings` (and included in anonymous weekly rating evidence when `ratings.share` is on) and measured by `speed.go` so future catalog updates reflect real outcomes.

## When a model can't load

- **Loaded means proven.** A start counts once the engine says its model is in memory; one that answers with nothing in memory is asked for one token first. Before a launch on Ollama, LM Studio or a `llama-server` router, the daemon makes the server load the model the same way.
- **The engine's own words are shown**: in the notice, the refusal and the agent's chat. A server that ends without a word is explained by the last error in its `log`, when you set one.
- **Nothing keeps trying.** The daemon runs the engine's `stop` (so a supervisor stops restarting it) and gives the GPU's turn back at once.
- **Tried again when it can work.** A load that was short of GPU memory on this machine waits until as much more is free as the engine said it was short of (512 MiB when it gives no numbers) (looked at every 20 s). Any other failure, and any on a Mac or a LAN engine, is tried again after 5, 10, then 30 minutes, when work needs it. The daemon does not guess a model's size beforehand: it depends on the context, the K/V format and how far the engine shrinks to fit.
- **After you change the engine's own settings** (a smaller context, say), name the model once (`mesh spawn --model local/<id>`) or turn the engine off and on: the daemon can't see that change. Naming a model tries it again at once, at most once a minute.
- **A model routing picked** gives way to the next one. **A local model you or a lead named** moves by itself only to another local model rated for the work; otherwise the agent waits, says why and what else could take over, and goes on once the model loads. It never goes to a cloud model unasked.

## Settings

- `local.engines.<name>.log`: optional absolute path of the server's own log file.
- `local.engines.<name>.gpu`: optional pool name (`""` auto, `"none"`/`"independent"` never shares, any other string groups engines on the same card).
- `local.prefer`: optional local model key or served id (`""` automatic) to break ties among fitting local models. Exposed in Settings › Local models across Web, Desktop and Android when two or more local models are configured.
- `local.swap_cooldown`: minimum seconds between automatic GPU swaps in the same pool (default `120`, `0` off; advanced setting).

## Live-verification note

Swapping between two engines and alias matching were exercised against stand-in HTTP engines, not yet with the two real models on one card; Ollama (`/api/ps`), LM Studio (`/api/v1/models` and `/api/v0/models`) and `llama-server` router mode (`status.value` and `/models/load`) were written against their current upstream API docs (2026-12-25) and have not yet been tested live on this machine.
