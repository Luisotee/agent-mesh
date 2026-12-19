package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// agySmallModel is the cheapest model `agy models` lists: a Flash if it lists one, else Helium or Hydrogen, at the lowest effort
// each has. ok is false when neither is listed (or agy cannot be asked).
func (d *Daemon) agySmallModel(ctx context.Context) (id, display string, ok bool) {
	for _, family := range []string{"flash", "helium", "hydrogen"} {
		for _, effort := range []string{"low", "medium"} {
			got, disp := d.resolveAgyModelDisplay(ctx, family, effort, true)
			if got != "" && got != family { // an unresolved family comes back as itself
				return got, disp, true
			}
		}
	}
	return "", "", false
}

// agyHeadlessTurn runs one `agy -p` turn and returns what it printed. It is a probe (internal/probe): no terminal, so it
// can never open a login, and agy with no token is not run at all. No `--dangerously-skip-permissions`: a pick needs no
// tool, so any tool call is denied. The system text goes ahead of the task in the one prompt, agy having no flag for it.
func (d *Daemon) agyHeadlessTurn(ctx context.Context, model, system, text string, timeout time.Duration) (string, error) {
	// The daemon's own agy login: a title or a recording's project pick is the daemon's question, never an agent's
	// account (plan: "agy_headless.go stays on the default login").
	if d.agyProbeBlocked("") {
		return "", errors.New("agy is not logged in on this host")
	}
	bin, ok := d.agyBinary()
	if !ok {
		return "", errors.New("agy is not installed on this host")
	}
	work := filepath.Join(d.cfg.StateDir, "titles")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "", err
	}
	env := d.cliBaseEnv()
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") { // a headless turn is not a session of the mesh
			delete(env, k)
		}
	}
	env[client.NoDeviceEnv] = "1" // a mesh run by anything this turn reaches never falls back to the device token
	out, err := probe.Run(ctx, probe.Spec{Bin: bin, Args: []string{"--model", model, "-p", system + "\n\n" + text},
		Env: envSlice(env), Cwd: work, Dir: d.paths.Probe(), Timeout: timeout})
	if errors.Is(err, probe.ErrLoginNeeded) {
		d.noteAgyLogin("")
		return "", errors.New("agy needs a login")
	}
	if err != nil {
		return "", fmt.Errorf("the run failed: %s", lastChars(strings.TrimSpace(string(out)+" "+err.Error()), 1000))
	}
	return strings.TrimSpace(string(out)), nil
}
