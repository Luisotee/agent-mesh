package settings

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Local engines: a model server this host runs itself (Basalt, llama-server, Ollama, LM Studio, vLLM), named in
// `local.engines`. Its models are routed as `local/<served id>` on every CLI that can reach an OpenAI or Anthropic
// endpoint (OpenCode, Claude Code, Codex): the catalog names one with `routes.local`, and the daemon resolves the
// engine at launch, so a chain names the model, never the server.

// LocalPrefix starts every local model's id on any CLI (`local/<served id>`): the id alone says it is local where no
// catalog is at hand (the cost sidebar), and a local route can never borrow a vendor's provider.
const LocalPrefix = "local/"

// LocalProviderPrefix is the old prefix (`local-<name>/<model>`, a pin's `local` block), read only to move a pin
// to `local.engines` (the daemon's migration).
const LocalProviderPrefix = "local-"

// LocalRoute is the catalog route key that names a local model by the id its engine serves it by: it is expanded
// into a route per CLI that can reach a local engine, so it holds no address and the signed feed may carry it.
const LocalRoute = "local"

// LocalEngine is one model server of this host's: its OpenAI-compatible base URL, an optional health URL, the
// commands that start and stop it (argv lists, run with no shell), how many agents may run on it at once, and what
// to say of its models where the server does not tell (context, output, images, efforts).
type LocalEngine struct {
	URL       string                `json:"url"`
	Health    string                `json:"health,omitempty"`
	Start     []string              `json:"start,omitempty"`
	Stop      []string              `json:"stop,omitempty"`
	MaxAgents int                   `json:"max_agents,omitempty"`
	GPU       string                `json:"gpu,omitempty"`
	Log       string                `json:"log,omitempty"` // its own log file: read for why a load failed when its server ends without a word
	Models    map[string]LocalModel `json:"models,omitempty"`
}

// LocalModel is what is known of one model an engine serves: its window, its longest answer, whether it reads
// images, and the efforts it takes.
type LocalModel struct {
	Context int      `json:"context,omitempty"`
	Output  int      `json:"output,omitempty"`
	Images  bool     `json:"images,omitempty"`
	Efforts []string `json:"efforts,omitempty"`
}

// OnHost reports whether the engine is on this machine itself (a loopback address or `localhost`): only then is a
// model it serves trusted as private. A LAN engine is reached in plain HTTP with no key, so anyone on that network
// could read its prompts or answer for it: it is routed and free, but trusted no more than a free model.
func (e LocalEngine) OnHost() bool { return CatalogLocal{BaseURL: e.URL}.OnHost() }

// HealthURL is the URL a probe reads: `health`, else the base URL's root `/health`.
func (e LocalEngine) HealthURL() string {
	if e.Health != "" {
		return e.Health
	}
	return e.Root() + "/health"
}

// Root is the base URL without its `/v1`: where the Anthropic API (`/v1/messages`) and the server's own pages are.
func (e LocalEngine) Root() string {
	u := strings.TrimRight(e.URL, "/")
	return strings.TrimSuffix(u, "/v1")
}

var engineNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ParseLocalEngines reads a `local.engines` value; nil for one that does not parse.
func ParseLocalEngines(v any) map[string]LocalEngine {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out map[string]LocalEngine
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// checkLocalEngines validates `local.engines`: each engine named in lower case, on a loopback or private http(s)
// address (privateURL), with absolute commands and sane limits.
func checkLocalEngines(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("local.engines must be a JSON object from an engine name to its server")
	}
	var engines map[string]LocalEngine
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&engines); err != nil {
		return fmt.Errorf("local.engines must be a JSON object from an engine name to {url, health, start, stop, max_agents, gpu, log, models}: %v", err)
	}
	for name, e := range engines {
		if !engineNameRE.MatchString(name) {
			return fmt.Errorf("local.engines: %q is not an engine name (lower-case letters, digits, - and _)", name)
		}
		urls := []string{e.URL}
		if e.Health != "" {
			urls = append(urls, e.Health)
		}
		for _, u := range urls {
			if err := privateURL(u); err != nil {
				return fmt.Errorf("local.engines[%q]: %w", name, err)
			}
		}
		for what, argv := range map[string][]string{"start": e.Start, "stop": e.Stop} {
			if len(argv) > 0 && !strings.HasPrefix(argv[0], "/") {
				return fmt.Errorf("local.engines[%q].%s: the program must be an absolute path (it runs with no shell)", name, what)
			}
		}
		if e.Log != "" && !filepath.IsAbs(e.Log) {
			return fmt.Errorf("local.engines[%q].log: %q must be an absolute path", name, e.Log)
		}
		if e.MaxAgents < 0 || e.MaxAgents > 16 {
			return fmt.Errorf("local.engines[%q].max_agents: 1 to 16", name)
		}
		if e.GPU != "" && e.GPU != "none" && e.GPU != "independent" && !engineNameRE.MatchString(e.GPU) {
			return fmt.Errorf("local.engines[%q].gpu: %q is not a GPU pool name (lower-case letters, digits, - and _, or \"none\"/\"independent\")", name, e.GPU)
		}
		for id, m := range e.Models {
			if strings.TrimSpace(id) == "" || strings.ContainsAny(id, " \t\n") {
				return fmt.Errorf("local.engines[%q].models: %q is not a model id", name, id)
			}
			if m.Context < 0 || m.Output < 0 {
				return fmt.Errorf("local.engines[%q].models[%q]: context and output are token counts", name, id)
			}
			for _, ef := range m.Efforts {
				if !slices.Contains([]string{"none", "low", "medium", "high", "xhigh", "max"}, ef) {
					return fmt.Errorf("local.engines[%q].models[%q].efforts names %q: none, low, medium, high, xhigh or max", name, id, ef)
				}
			}
		}
	}
	return nil
}

func localLeaves() []Leaf {
	return []Leaf{
		{Key: "local.engines", Label: "Local engines", Group: GroupAgents, Type: JSON, Default: map[string]any{}, Validate: checkLocalEngines,
			Summary: "the model servers this host runs itself (Basalt, llama-server, Ollama, LM Studio, vLLM): an object from an engine name to its `url` (the OpenAI-compatible base, on a loopback or private address, for example `http://127.0.0.1:8080/v1`), an optional `health` URL, the `start` and `stop` commands (argv lists, absolute program, no shell), `max_agents` (default: the slots the server reports, else 1), `log` (the server's own log file, read for the reason when a model does not load) and `models` (an id to its `context`, `output`, `images` and `efforts`, where the server does not tell). Its models run as `local/<id>` through OpenCode, Claude Code and Codex: free, trusted like a paid model when the engine is on this machine (loopback), ranked before the free cloud models, and skipped while it is down or turned off. Set only from the host itself"},
		{Key: "local.off", Label: "Local engines turned off", Group: GroupAgents, Type: Strings, Default: []any{},
			Summary: "engines of `local.engines` that are never started (gaming, say): one running is stopped with its `stop` command, and a pick skips its models with the reason. Take an engine off the list to let the daemon start it again when work needs it"},
		{Key: "local.skip", Label: "Runs and projects kept off the local engines", Group: GroupAgents, Type: Strings, Default: []any{},
			Summary: "run ids, projects (a repo's folder name or absolute path, as the run's lead is rooted) or super project names (`projects.groups`) that never take a local model: every pick skips them (spawns, moves off a limit, asks, `mesh llm`) with the reason, and a project entry covers all of its runs. Empty: nothing is kept off"},
		{Key: "local.idle_stop", Label: "Stop a local engine after idle minutes", Group: GroupAgents, Type: Int, Default: 10.0,
			Summary: "minutes with no request after which the daemon stops a local engine that has a `stop` command, so it gives back the GPU and memory; the next pick or message that needs it starts it again with its `start` command and waits for it to load. 0 never stops one for idleness"},
		{Key: "local.prefer", Label: "Default local model", Group: GroupAgents, Type: String, Default: "", Validate: checkLocalPrefer,
			Summary: "preferred local model id (without `local/`, for example `muse-glimmer-1.5` or `qwen4-35b-a3b`) when this host has two or more local models; empty (the default) picks by catalog fit, `routing.order` and whichever model is already loaded"},
		{Key: "local.swap_cooldown", Label: "Seconds between automatic local model swaps", Group: GroupAgents, Advanced: true, Type: Seconds, Default: 120.0,
			Summary: "minimum seconds before an automatic pick of equal priority swaps a shared GPU to another local engine or model (anti-flapping); 0 disables the cooldown. Higher-ranked runs in `local.order` and explicit user switches bypass it once in-flight turns end"},
		{Key: "local.order", Label: "Order of runs on the local engines", Group: GroupAgents, Type: Strings, Default: []any{},
			Summary: "which run comes first on the local engines and the GPU, first entry first: each entry is a run id, a project (a repo's folder name or absolute path, as the run's lead is rooted) or a super project's name (`projects.groups`). While a run that comes earlier is using a local engine (an agent of it on a local model in a turn or active within `local.order_release` minutes, a pick of it waiting for a slot, or a GPU lease), the runs after it, and runs it does not name, take no local model: their new picks skip it, and their idle agents on a local model are moved to the next model of their chain (never mid-turn, under `limits.auto` `switch`). When it is done the engine goes back down the order on its own. Empty: no order, only the pace rules apply"},
		{Key: "local.order_release", Label: "Minutes before a run gives the local engines back", Group: GroupAgents, Advanced: true, Type: Int, Default: 10.0,
			Summary: "minutes a run that comes first in `local.order` goes on holding the local engines after its last agent on a local model was active (so the gap between two turns does not hand the engine to a lower run); 0 hands it back as soon as its agents are idle"},
		{Key: "local.hold.quiet_percent", Label: "GPU use under which a held engine's holder is quiet", Group: GroupAgents, Advanced: true, Type: Int, Default: 5.0,
			Summary: "while a GPU hold (`mesh local-hold`) keeps a local engine stopped, the GPU's use (percent, whole GPU, read with nvidia-smi) under which the holder counts as quiet; quiet for `local.hold.quiet_minutes`, the holder, its parent and you are told, with the command that ends the hold. A hold is never ended for being quiet"},
		{Key: "local.hold.quiet_minutes", Label: "Minutes a held engine's holder may be quiet", Group: GroupAgents, Advanced: true, Type: Int, Default: 10.0,
			Summary: "how long the GPU may stay under `local.hold.quiet_percent` during a GPU hold before the holder, its parent and you are told (once per quiet stretch). 0 never tells"},
		{Key: "local.detect", Label: "Look for local engines", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "look for model servers on this machine's usual ports (8080, 11434, 1234, 8000) that `local.engines` does not name, and show them in the apps to add: a found engine is never routed until you add it"},
		{Key: "local.user_config", Label: "Add local engines to your own OpenCode", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "write the local engines into your own OpenCode config (`~/.config/opencode/opencode.json` or `.jsonc`, and the Windows one under WSL) as the `local` provider, so their models show in your own OpenCode too: only that provider is touched, comments are kept, and the first change leaves a `.bak-agent-mesh` copy"},
	}
}

// ValidEngineName reports whether name may name an engine in `local.engines`.
func ValidEngineName(name string) bool { return engineNameRE.MatchString(name) }

func checkLocalPrefer(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("local.prefer must be a model id string (or empty for automatic)")
	}
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, " \t\n") {
		return fmt.Errorf("local.prefer %q must not contain spaces", s)
	}
	return nil
}
