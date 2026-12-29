package daemon

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Installing a CLI and signing in to it must need no agent: a computer with no usable CLI has none to ask. Every command
// here is the vendor's own, a constant, read in the vendors' docs on 2026-12-29.

// gitTarget is OpenSetupTerminal's target for git, beside the CLIs' kinds.
const gitTarget = "git"

const gitURL = "https://git-scm.com/downloads"

// errNoGit is what every git call says on a host without git.
var errNoGit = errors.New("git is not installed on this host, and every agent works in a git worktree: install it, then try again")

// cliInstallURL is each vendor's page on installing its CLI.
var cliInstallURL = map[string]string{
	claude.Kind:   "https://code.claude.com/docs/en/setup",
	agy.Kind:      "https://antigravity.google",
	opencode.Kind: "https://opencode.ai/docs/",
	copilot.Kind:  "https://github.com/features/copilot/cli",
	codex.Kind:    "https://developers.openai.com/codex/cli",
	cursor.Kind:   "https://x.ai/cli",
}

// unixInstall and windowsInstall are the commands, run by bash and by PowerShell. None holds a single quote
// (installArgv quotes them with it).
var (
	unixInstall = map[string]string{
		claude.Kind:   "curl -fsSL https://claude.ai/install.sh | bash",
		agy.Kind:      "curl -fsSL https://antigravity.google/cli/install.sh | bash",
		opencode.Kind: "curl -fsSL https://opencode.ai/v2/install | bash",
		copilot.Kind:  "curl -fsSL https://gh.io/copilot-install | bash",
		codex.Kind:    "curl -fsSL https://chatgpt.com/codex/install.sh | sh",
		cursor.Kind:   "curl -fsSL https://x.ai/cli/install.sh | bash",
	}
	windowsInstall = map[string]string{
		claude.Kind:   "irm https://claude.ai/install.ps1 | iex",
		agy.Kind:      "irm https://antigravity.google/cli/install.ps1 | iex",
		opencode.Kind: "npm install -g @opencode/cli", // no installer of its own there: Node only (cliInstallCommand)
		copilot.Kind:  "winget install --id GitHub.Copilot -e --source winget",
		codex.Kind:    "irm https://chatgpt.com/codex/install.ps1 | iex",
		cursor.Kind:   "irm https://x.ai/cli/install.ps1 | iex",
	}
)

const windowsGit = "winget install --id Git.Git -e --source winget"

// cliInstallCommand is the command that installs a CLI on this host, "" when its vendor has none that would work here.
func (d *Daemon) cliInstallCommand(kind string) string {
	if !isWindows {
		return unixInstall[kind]
	}
	cmd := windowsInstall[kind]
	if tool, _, _ := strings.Cut(cmd, " "); tool == "npm" || tool == "winget" {
		if _, ok := d.lookUpCLI(tool); !ok {
			return ""
		}
	}
	return cmd
}

// loginCommand is what the user would type to sign in to a CLI.
func loginCommand(kind string) string {
	args := loginArgs(kind)
	if args == nil {
		return ""
	}
	return binaryName(kind) + " " + strings.Join(args, " ")
}

func (d *Daemon) hasGit() bool {
	path, ok := d.lookUpCLI("git")
	if ok && goruntime.GOOS == "darwin" && path == "/usr/bin/git" {
		// macOS's own is a stand-in until the developer tools are installed.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "/usr/bin/xcode-select", "-p").Run() == nil
	}
	return ok
}

// gitInstall is the command OpenSetupTerminal installs git with, which asks for the administrator's password in that
// terminal where it needs one, or why there is none and what the user does instead.
func (d *Daemon) gitInstall() (command, note string) {
	switch {
	case isWindows:
		if _, ok := d.lookUpCLI("winget"); ok {
			return windowsGit, ""
		}
		return "", say.Say("This Windows has no winget to install it with. Get Git for Windows from {url}", gitURL)
	case goruntime.GOOS == "darwin":
		if _, ok := d.lookUpCLI("brew"); ok {
			return "brew install git", ""
		}
		return "", say.Say("macOS installs it from a dialog on the Mac itself: run {command} in a terminal there.", "xcode-select --install")
	}
	cmd := distroGit()
	switch _, sudo := d.lookUpCLI("sudo"); {
	case cmd == "":
		return "", say.Say("Install it with this system's package manager.")
	case os.Geteuid() == 0:
		return strings.ReplaceAll(cmd, "sudo ", ""), ""
	case !sudo:
		return "", say.Say("Installing it takes this system's administrator, who runs: {command}", strings.ReplaceAll(cmd, "sudo ", ""))
	}
	return cmd, ""
}

// distroGit is this Linux distribution's command to install git, "" for one it doesn't know.
func distroGit() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return ""
	}
	defer f.Close()
	var ids []string
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok && (k == "ID" || k == "ID_LIKE") {
			ids = append(ids, strings.Fields(strings.Trim(v, `"'`))...)
		}
	}
	for _, c := range []struct {
		cmd string
		ids []string
	}{
		{"sudo apt-get update && sudo apt-get install -y git", []string{"debian", "ubuntu"}},
		{"sudo dnf install -y git", []string{"fedora", "rhel", "centos"}},
		{"sudo pacman -S --noconfirm git", []string{"arch"}},
		{"sudo zypper --non-interactive install git", []string{"suse", "opensuse"}},
		{"sudo apk add git", []string{"alpine"}},
	} {
		if slices.ContainsFunc(c.ids, func(id string) bool { return slices.Contains(ids, id) }) {
			return c.cmd
		}
	}
	return ""
}

// installArgv runs an install command in the shell its vendor wrote it for. It shows the command first, and one that
// failed waits for Enter: the terminal goes away with its process, and the error with it.
func installArgv(command string) []string {
	if isWindows {
		return []string{"powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
			"$c = '" + command + "'; Write-Host \"> $c`n\"; & powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -Command $c; " +
				"$s = $LASTEXITCODE; if ($s -ne 0) { Read-Host \"`nIt failed (exit $s). Press Enter to close\" | Out-Null }; exit $s"}
	}
	return []string{"bash", "-c", `printf '$ %s\n\n' "$1"; bash -o pipefail -c "$1"; s=$?; ` +
		`if [ "$s" -ne 0 ]; then printf '\nIt failed (exit %s). Press Enter to close. ' "$s"; read -r _; fi; exit "$s"`, "setup", command}
}

// setupLabel is on a login terminal that OpenSetupTerminal opened: its step and target.
const setupLabel = "setup"

// OpenSetupTerminal runs a vendor's install or login command in a terminal the apps open like an account's login.
func (d *Daemon) OpenSetupTerminal(ctx context.Context, req *connect.Request[v1.OpenSetupTerminalRequest]) (*connect.Response[v1.OpenSetupTerminalResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	if actor == nil || IsAgent(actor.Class) || !d.reg.Has("terminal.input", actor.Class) {
		return nil, denied("only a device with the terminal.input right installs or signs in a CLI")
	}
	if d.rt == nil || d.rt.term == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("this daemon runs without a terminal host"))
	}
	target := strings.TrimSpace(m.Target)
	if target == "grok" {
		target = cursor.Kind
	}
	if target != gitTarget && !slices.Contains(setupKinds, target) {
		return nil, invalid("target %q: one of %s, %s", m.Target, strings.Join(setupKinds, ", "), gitTarget)
	}
	var argv []string
	var command, step string
	switch m.Step {
	case v1.SetupStep_SETUP_STEP_INSTALL:
		step = "install"
		if target == gitTarget {
			var note string
			if command, note = d.gitInstall(); command == "" {
				return nil, failedPrecondition("git can't be installed from here. %s", note)
			}
		} else if command = d.cliInstallCommand(target); command == "" {
			return nil, failedPrecondition("%s has no install command for this computer: see %s", cliName(target), cliInstallURL[target])
		}
		argv = installArgv(command)
	case v1.SetupStep_SETUP_STEP_LOGIN:
		step = "login"
		if target == gitTarget {
			return nil, invalid("git has no login: only step install")
		}
		bin, ok := d.cliBinary(target)
		if !ok {
			return nil, failedPrecondition("%s", notInstalled(target))
		}
		command, argv = loginCommand(target), append([]string{bin}, loginArgs(target)...)
	default:
		return nil, invalid("step: install or login")
	}
	label := step + ":" + target
	out := &v1.OpenSetupTerminalResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceOpenSetupTerminalProcedure, out, func(*store.Tx) error {
		out.Command = command
		live, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
		if err != nil {
			return err
		}
		for _, t := range live.Msg.Terminals {
			if !t.Exited && t.Labels["kind"] == accountLoginKind && t.Labels[setupLabel] == label {
				out.TerminalId = t.Id
				return nil
			}
		}
		cols := uint32(100)
		if step == "login" {
			cols = loginCols
		}
		res, err := d.rt.term.API.CreateTerminal(ctx, connect.NewRequest(&termv1.CreateTerminalRequest{
			Argv: argv, Env: d.setupEnv(), Cwd: d.userHome(), Cols: cols, Rows: 40,
			Labels: map[string]string{"kind": accountLoginKind, "cli": target, setupLabel: label, "started_by": actor.Id}}))
		if err != nil {
			return err
		}
		out.TerminalId = res.Msg.Terminal.Id
		return nil
	})
	if err != nil {
		return nil, err
	}
	if step == "login" {
		out.Url = d.loginURL(ctx, out.TerminalId)
	}
	return connect.NewResponse(out), nil
}

// setupEnv is a shell's environment, with the folders the CLIs keep their login in where the agents' environment moves
// them: a login must land where the agents, and cliLogin, look for it.
func (d *Daemon) setupEnv() map[string]string {
	env := d.shellEnv()
	delete(env, "SSH_AUTH_SOCK")
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "GROK_HOME", "COPILOT_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if v := d.usageEnv(k); v != "" {
			env[k] = v
		}
	}
	return env
}

// setupTerminalEnded looks for what an install or login left: the program's folder may be new to PATH, and an earlier
// search that found nothing is remembered.
func (d *Daemon) setupTerminalEnded(ctx context.Context, labels map[string]string) {
	if labels[setupLabel] == "" {
		return
	}
	d.goBG(func() {
		d.cliPaths.Clear()
		d.growPathFromShell(context.WithoutCancel(ctx), 0)
		d.addCLIFiles(context.WithoutCancel(ctx))
	})
}
