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
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// ansiEscape is a terminal colour or cursor sequence, which `opencode run` prints around its answer.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// opencodeHeadlessTurn runs one `opencode run` turn on a model (`opencode/hy4-flash-free`) and returns what it printed:
// no plugins, an empty folder of the daemon's to work in, and no login (a probe, internal/probe). OpenCode has no flag
// for a system prompt, so it goes ahead of the text in the one message. `--format json` is not used: it hung on
// OpenCode 1.19.6, where the default format answers.
func (d *Daemon) opencodeHeadlessTurn(ctx context.Context, model, system, text string, timeout time.Duration) (string, error) {
	bin, ok := d.cliBinary(opencode.Kind)
	if !ok {
		return "", errors.New("opencode is not installed on this host")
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
