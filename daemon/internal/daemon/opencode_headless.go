package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// ansiEscape is a terminal colour or cursor sequence, which `opencode run` prints around its answer.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// headlessDenyAll is the OPENCODE_PERMISSION of a headless turn: every tool denied. OpenCode merges it over the user's
// own config (which `--pure` still loads), so the tools a user's config may allow are named too, each denied whole.
const headlessDenyAll = `{"*":"deny","bash":"deny","edit":"deny","read":"deny","glob":"deny","grep":"deny","list":"deny",` +
	`"webfetch":"deny","websearch":"deny","codesearch":"deny","task":"deny","skill":"deny","todowrite":"deny","lsp":"deny",` +
	`"external_directory":"deny","doom_loop":"deny"}`

// opencodeHeadlessTurn runs one `opencode run` turn on a model (`opencode/hy4-flash-free`) and returns what it printed:
// no plugins, an empty folder of the daemon's to work in, and no login (a probe, internal/probe). OpenCode has no flag
// for a system prompt, so it goes ahead of the text in the one message. `--format json` is not used: it hung on
// OpenCode 1.19.6, where the default format answers.
func (d *Daemon) opencodeHeadlessTurn(ctx context.Context, model, system, text string, timeout time.Duration) (string, error) {
	bin, ok := d.cliBinary(opencode.Kind)
	if !ok {
		return "", errors.New("opencode is not installed on this host")
	}
	// OpenCode 2's `run` has no `--pure` (2.4.4 refuses the flag) and no OPENCODE_PERMISSION, so the deny-all below would
	// not hold there: the turn runs only on a binary that says it is 1.x, and the chain moves on otherwise (a version
	// probe that fails is no answer, where LineOf would take it for 1.x).
	version := d.cliVersionOf(ctx, opencode.Kind, 20*time.Second)
	if opencode.VersionOf(version) == "" {
		return "", errors.New("opencode --version gave no version: no headless turn on a line that can't be told")
	}
	if opencode.LineOfVersion(version) == opencode.LineV2 {
		return "", errors.New("OpenCode 2 has no headless turn here (its `run` takes no --pure and no OPENCODE_PERMISSION)")
	}
	work := filepath.Join(d.cfg.StateDir, "titles", "opencode")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "", err
	}
	env := d.cliBaseEnv()
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") { // a headless turn is not a session of the mesh
			delete(env, k)
		}
	}
	// The turn reads untrusted text (a recording's transcript, READMEs) on a model that may be a free third party's, and
	// answers in text: no tool at all (an `opencode run` with no rule runs bash unasked: checked live on 1.19.6, it wrote
	// the ssh agent's socket path to a file), no ssh agent, and no provider credentials its model doesn't use.
	env[client.NoDeviceEnv] = "1" // a mesh run by anything this turn reaches never falls back to the device token
	env["OPENCODE_PERMISSION"] = headlessDenyAll
	delete(env, "SSH_AUTH_SOCK")
	withholdProviderEnv(env, opencode.Kind, model, nil)
	out, err := probe.Run(ctx, probe.Spec{Bin: bin, Args: []string{"run", "--pure", "-m", model, system + "\n\n" + text},
		Env: envSlice(env), Cwd: work, Dir: d.paths.Probe(), Timeout: timeout})
	if errors.Is(err, probe.ErrLoginNeeded) {
		return "", errors.New("opencode needs a login")
	}
	if err != nil {
		return "", fmt.Errorf("the run failed: %s", lastChars(strings.TrimSpace(string(out)+" "+err.Error()), 1000))
	}
	return cleanOpenCodeAnswer(string(out)), nil
}

// cleanOpenCodeAnswer is the model's answer of an `opencode run` without its colours and the `> agent · model`
// header line it prints first.
func cleanOpenCodeAnswer(raw string) string {
	s := strings.TrimSpace(ansiEscape.ReplaceAllString(raw, ""))
	if strings.HasPrefix(s, ">") {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = rest
		} else {
			s = ""
		}
	}
	return strings.TrimSpace(s)
}
