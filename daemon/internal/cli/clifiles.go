package cli

import (
	"flag"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/Luisotee/agent-mesh/daemon/internal/clifiles"
)

const cliFilesUsage = `usage: mesh cli-files install [--plugin] | remove   [--lib <dir>] [--from <checkout>]

Puts agent-mesh's skills, rules block and guidance hooks into the folders of the CLIs installed here (Claude Code,
Antigravity, OpenCode, Codex, Grok Build), for the sessions you start yourself, or takes them out. The installers run it.
  --plugin   Claude Code gets the skills and the hook from the agent-mesh plugins instead
  --lib      the install root (default: where install.sh and the Windows installer put it)
  --from     the checkout install.sh runs from: links into it are an old install's
`

// CLIFiles is `mesh cli-files`.
func CLIFiles(env Env, args []string) int {
	if len(args) == 0 || args[0] != "install" && args[0] != "remove" {
		fmt.Fprint(env.Stderr, cliFilesUsage)
		return 2
	}
	// It writes and removes files in the user's home, from a folder the caller may name: never for an agent, whose read-only
	// fence may let any `mesh` command through. install.sh takes these variables away, for a lead that runs it.
	if env.Getenv("AGENT_MESH_AGENT") != "" || env.Getenv("AGENT_MESH_TOKEN") != "" {
		fmt.Fprintln(env.Stderr, "mesh cli-files: not from an agent's session: the installers and meshd run it")
		return 1
	}
	home, lib := env.Getenv("HOME"), filepath.Join(env.Getenv("HOME"), ".local", "lib", "agent-mesh")
	if runtime.GOOS == "windows" {
		home, lib = env.Getenv("USERPROFILE"), filepath.Join(env.Getenv("LOCALAPPDATA"), "agent-mesh", "lib")
	}
	fset := flag.NewFlagSet("mesh cli-files "+args[0], flag.ContinueOnError)
	fset.SetOutput(env.Stderr)
	fset.Usage = func() { fmt.Fprint(env.Stderr, cliFilesUsage) }
	plugin := fset.Bool("plugin", false, "")
	fset.StringVar(&lib, "lib", lib, "")
	from := fset.String("from", "", "")
	if err := fset.Parse(args[1:]); err != nil {
		return 2
	}
	run := clifiles.Install
	if args[0] == "remove" {
		run = clifiles.Remove
	}
	if err := run(cliFilesOptions(env, home, lib, *from, *plugin)); err != nil {
		fmt.Fprintf(env.Stderr, "mesh cli-files %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func cliFilesOptions(env Env, home, lib, from string, plugin bool) clifiles.Options {
	return clifiles.Options{Home: home, Lib: lib, From: from, Plugin: plugin, Getenv: env.Getenv, Out: env.Stdout,
		Has: func(cli string) bool { _, err := exec.LookPath(cli); return err == nil }}
}
