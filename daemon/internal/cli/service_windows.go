//go:build windows

package cli

import (
	"bytes"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// serviceOpts are a `mesh service` call's folders and switches. The defaults are the installed ones; the flags let a
// try run beside them (another task name, lib and state) and leave the user's files and PATH alone.
type serviceOpts struct {
	from, lib, state, task string
	noUserFiles, noPath    bool
}

const serviceUsage = `usage: mesh service install [--from <dir>] | uninstall | start | stop | status

Sets up the agent-mesh daemon on Windows, as install.sh does on Linux (the desktop's installer runs it):
  install    copy bin, share, web and rules from --from (default: the folder above this mesh.exe's) into
             %LOCALAPPDATA%\agent-mesh\lib, register the logon task "agent-mesh" (meshd --supervise), put lib\bin
             on the user's PATH, the skills, the rules block and the guidance hooks into the installed CLIs, and
             (re)start the daemon; safe to re-run, it upgrades
  uninstall  stop the daemon and its terminal host, remove the task, the PATH entry, what install put into the
             CLIs' folders, and lib; the state dir (%LOCALAPPDATA%\agent-mesh\state) is kept
  start      run the logon task now
  stop       end the logon task (meshd; the terminal host and its agents keep running)
  status     the task's state and whether meshd runs

flags (all subcommands): --lib <dir> --state <dir> --task <name> --no-user-files --no-path
`

// Service is `mesh service`.
func Service(env Env, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(env.Stdout, serviceUsage)
		return 0
	}
	sub := args[0]
	local := env.Getenv("LOCALAPPDATA")
	fset := flag.NewFlagSet("mesh service "+sub, flag.ContinueOnError)
	fset.SetOutput(env.Stderr)
	var o serviceOpts
	fset.StringVar(&o.from, "from", "", "the folder holding bin, share and rules to install (default: the folder above this mesh.exe's)")
	fset.StringVar(&o.lib, "lib", filepath.Join(local, "agent-mesh", "lib"), "where the daemon is installed")
	fset.StringVar(&o.state, "state", InstalledState(env), "the daemon's state dir")
	fset.StringVar(&o.task, "task", "agent-mesh", "the logon task's name")
	fset.BoolVar(&o.noUserFiles, "no-user-files", false, "leave the CLIs' folders (skills, rules, hooks) alone")
	fset.BoolVar(&o.noPath, "no-path", false, "leave the user's PATH alone")
	if err := fset.Parse(args[1:]); err != nil {
		return 2
	}
	if local == "" || o.state == "" {
		fmt.Fprintln(env.Stderr, "mesh service: LOCALAPPDATA is not set")
		return 1
	}
	var err error
	switch sub {
	case "install":
		err = serviceInstall(env, o)
	case "uninstall":
		err = serviceUninstall(env, o)
	case "start":
		err = schtasks("/Run", "/TN", o.task)
	case "stop":
		err = schtasks("/End", "/TN", o.task)
	case "status":
		err = serviceStatus(env, o)
	default:
		fmt.Fprint(env.Stderr, serviceUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh service "+sub+":", err)
		return 1
	}
	return 0
}

func schtasks(args ...string) error {
	cmd := exec.Command("schtasks", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func serviceInstall(env Env, o serviceOpts) error {
	if o.from == "" {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		o.from = filepath.Dir(filepath.Dir(self))
	}
	for _, need := range []string{`bin\meshd.exe`, `bin\mesh-term.exe`, `bin\mesh.exe`, `share\protocol`, `rules\global-snippet.md`} {
		if _, err := os.Stat(filepath.Join(o.from, need)); err != nil {
			return fmt.Errorf("%s has no %s: --from names a release folder (bin, share, rules)", o.from, need)
		}
	}
	same := strings.EqualFold(filepath.Clean(o.from), filepath.Clean(o.lib))
	if !same {
		if err := installTree(env, o); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(o.state, 0o700); err != nil {
		return err
	}
	if err := registerTask(o); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "registered the logon task %q\n", o.task)
	if !o.noPath {
		if err := userPath(filepath.Join(o.lib, "bin"), true); err != nil {
			fmt.Fprintln(env.Stderr, "warning: PATH:", err)
		} else {
			fmt.Fprintf(env.Stdout, "%s is on your PATH (a new terminal has it)\n", filepath.Join(o.lib, "bin"))
		}
	}
	if !o.noUserFiles {
		installUserFiles(env, o)
	}
	// A running meshd is restarted on the new files; the terminal host keeps running its old program (and its agents)
	// until it exits, as on Linux.
	_ = schtasks("/End", "/TN", o.task)
	var runErr error
	for try := 0; try < 5; try++ {
		if try > 0 {
			time.Sleep(time.Second)
		}
		if runErr = schtasks("/Run", "/TN", o.task); runErr == nil {
			break
		}
	}
	if runErr != nil {
		return runErr
	}
	fmt.Fprintf(env.Stdout, "agent-mesh installed and started (state in %s). Try: mesh hello\n", o.state)
	return nil
}

// installTree copies bin, share and rules into lib. A program that is running (meshd, mesh-term, this mesh) can't be
// overwritten but can be renamed: it is moved aside to <name>.old-<time> and removed by a later install once free.
// A file an earlier install shipped that this one doesn't is removed; one it never shipped (the user's) is kept.
func installTree(env Env, o serviceOpts) error {
	bin := filepath.Join(o.lib, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	olds, _ := filepath.Glob(filepath.Join(bin, "*.old-*"))
	for _, p := range olds {
		_ = os.Remove(p)
	}
	entries, err := os.ReadDir(filepath.Join(o.from, "bin"))
	if err != nil {
		return err
	}
	stamp := time.Now().Format("20060102150405")
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		dst := filepath.Join(bin, e.Name())
		if _, err := os.Stat(dst); err == nil {
			if err := os.Rename(dst, dst+".old-"+stamp); err != nil {
				return fmt.Errorf("move the old %s aside: %w", dst, err)
			}
		}
		if err := copyFile(filepath.Join(o.from, "bin", e.Name()), dst); err != nil {
			return err
		}
	}
	for _, part := range []string{"share", "web", "rules"} {
		if part == "web" {
			// The web client is optional: a folder with no web/ (an older release) installs without it.
			if _, err := os.Stat(filepath.Join(o.from, "web")); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		dst := filepath.Join(o.lib, part)
		shippedPath := filepath.Join(dst, ".shipped")
		var before []string
		if raw, err := os.ReadFile(shippedPath); err == nil {
			before = strings.Split(strings.TrimSpace(string(raw)), "\n")
		}
		files, err := copyTree(filepath.Join(o.from, part), dst)
		if err != nil {
			return err
		}
		for _, f := range before {
			if f != "" && f != ".shipped" && !slices.Contains(files, f) {
				_ = os.Remove(filepath.Join(dst, filepath.FromSlash(f)))
			}
		}
		files = slices.DeleteFunc(files, func(f string) bool { return f == ".shipped" })
		if err := os.WriteFile(shippedPath, []byte(strings.Join(files, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stdout, "installed bin, share, web and rules into %s\n", o.lib)
	return nil
}

// installUserFiles puts the skills, the rules block and the guidance hooks into each CLI that is installed, as
// install.sh does (copies, not links: a link on Windows needs developer mode). What it writes is recorded in
// lib\installed.json for uninstall. A folder of the same name it didn't write is left alone, with a note.
func installUserFiles(env Env, o serviceOpts) {
	home := env.Getenv("USERPROFILE")
	if home == "" {
		fmt.Fprintln(env.Stderr, "warning: USERPROFILE is not set: no skills, rules or hooks installed")
		return
	}
	share := filepath.Join(o.lib, "share")
	manifestPath := filepath.Join(o.lib, "installed.json")
	m := readManifest(manifestPath)
	snippet, err := os.ReadFile(filepath.Join(o.lib, "rules", "global-snippet.md"))
	if err != nil {
		fmt.Fprintln(env.Stderr, "warning:", err)
		return
	}
	has := func(cli string) bool { _, err := exec.LookPath(cli); return err == nil }
	// userAgentsSkill: the user has their own frontend-design/animate in ~/.agents/skills, which several CLIs
	// read beside the folders below: don't copy ours next to it (install.sh's user_skill, same rule; a mesh
	// agent still gets ours per launch).
	userAgentsSkill := func(skill string) bool {
		if skill != "frontend-design" && skill != "animate" {
			return false
		}
		_, err := os.Stat(filepath.Join(home, ".agents", "skills", skill))
		return err == nil
	}
	warn := func(err error) {
		if err != nil {
			fmt.Fprintln(env.Stderr, "warning:", err)
		}
	}
	// copyOwned copies one file, unless a file of that name is there that an earlier install didn't write (the
	// user's own command or plugin): that one is left alone, with a note, and never recorded for uninstall.
	copyOwned := func(src, dst string) {
		if _, err := os.Stat(dst); err == nil && !slices.Contains(m.Files, dst) {
			fmt.Fprintf(env.Stderr, "skip: %s exists and is not agent-mesh's\n", dst)
			return
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			warn(err)
			return
		}
		if err := copyFile(src, dst); err != nil {
			warn(err)
			return
		}
		m.Files = addOnce(m.Files, dst)
	}
	copySkill := func(src, dst string) {
		if _, err := os.Stat(dst); err == nil && !slices.Contains(m.Dirs, dst) {
			fmt.Fprintf(env.Stderr, "skip: %s exists and is not agent-mesh's\n", dst)
			return
		}
		_ = os.RemoveAll(dst)
		if _, err := copyTree(src, dst); err != nil {
			warn(err)
			return
		}
		m.Dirs = addOnce(m.Dirs, dst)
	}
	claudeDir := filepath.Join(home, ".claude")
	xdgConfig := env.Getenv("XDG_CONFIG_HOME")
	if xdgConfig == "" {
		xdgConfig = filepath.Join(home, ".config")
	}
	for _, c := range []struct{ cli, skills, rules string }{
		{"claude", filepath.Join(claudeDir, "skills"), filepath.Join(claudeDir, "CLAUDE.md")},
		{"agy", filepath.Join(home, ".gemini", "config", "skills"), filepath.Join(home, ".gemini", "AGENTS.md")},
	} {
		if !has(c.cli) {
			fmt.Fprintf(env.Stdout, "skip: %s is not on PATH, so nothing goes into %s (run this again after installing it)\n", c.cli, c.rules)
			continue
		}
		if err := setRulesBlock(c.rules, string(snippet), true); err != nil {
			warn(err)
		} else {
			m.Rules = addOnce(m.Rules, c.rules)
			fmt.Fprintf(env.Stdout, "updated %s\n", c.rules)
		}
		for _, skill := range serviceSkills {
			if c.cli == "claude" && claudePluginAtUserScope(claudeDir, skillPlugin(skill)) {
				continue
			}
			// The official frontend-design plugin at user scope is the user's own copy in their Claude
			// sessions (install.sh skips the link the same way; a lean mesh launch turns it off per launch).
			if c.cli == "claude" && skill == "frontend-design" && claudePluginAtUserScope(claudeDir, "frontend-design") {
				continue
			}
			if userAgentsSkill(skill) {
				fmt.Fprintf(env.Stderr, "skip: %s: you already have your own %s skill in ~/.agents/skills, so ours is not copied there (a mesh agent still gets ours per launch)\n", filepath.Join(c.skills, skill), skill)
				continue
			}
			copySkill(skillSource(share, skill), filepath.Join(c.skills, skill))
		}
	}
	if has("claude") {
		settings := filepath.Join(claudeDir, "settings.json")
		plugin := claudePluginAtUserScope(claudeDir, "agent-mesh")
		if err := claudeUserHooks(settings, hookMesh(o.lib), !plugin); err != nil {
			warn(err)
		} else if !plugin {
			m.Settings = addOnce(m.Settings, settings)
		}
	}
	if has("opencode") {
		oc := filepath.Join(xdgConfig, "opencode")
		copyOwned(filepath.Join(share, "opencode", "guidance-plugin.js"), filepath.Join(oc, "plugins", "agent-mesh-guidance.js"))
		copySkill(filepath.Join(share, "opencode", "v2", "guidance"), filepath.Join(oc, "plugins", "agent-mesh-guidance-v2"))
		copyOwned(filepath.Join(share, "opencode", "adopt-plugin.js"), filepath.Join(oc, "plugins", "agent-mesh-adopt.js"))
		copySkill(filepath.Join(share, "opencode", "v2", "adopt"), filepath.Join(oc, "plugins", "agent-mesh-adopt-v2"))
		for _, name := range openCodeCommands {
			if userAgentsSkill(name) {
				fmt.Fprintf(env.Stderr, "skip: %s: you already have your own %s skill in ~/.agents/skills, so ours is not copied there (a mesh agent still gets ours per launch)\n", filepath.Join(oc, "skills", name), name)
			} else {
				copySkill(skillSource(share, name), filepath.Join(oc, "skills", name))
			}
			copyOwned(filepath.Join(share, "opencode", "commands", name+".md"), filepath.Join(oc, "commands", name+".md"))
		}
		rules := filepath.Join(oc, "AGENTS.md")
		if _, err := os.Stat(rules); err == nil || !has("claude") {
			if err := setRulesBlock(rules, string(snippet), true); err != nil {
				warn(err)
			} else {
				m.Rules = addOnce(m.Rules, rules)
			}
		}
	}
	warn(m.write(manifestPath))
}

// hookMesh is how the user's Claude hooks name mesh: lib's mesh.exe by its path with forward slashes, which Git Bash,
// cmd and PowerShell all run unquoted (so the hooks work before a new PATH reaches Claude, and with --no-path); a path
// that would need quotes (a space in the user's name) gives the bare `mesh`, since PowerShell won't run a quoted path
// without `&`.
func hookMesh(lib string) string {
	p := filepath.ToSlash(filepath.Join(lib, "bin", "mesh.exe"))
	if strings.ContainsAny(p, " \t\"'`$%&()[]{};,!^@#") {
		return "mesh"
	}
	return p
}

func serviceUninstall(env Env, o serviceOpts) error {
	_ = schtasks("/End", "/TN", o.task)
	if err := schtasks("/Delete", "/TN", o.task, "/F"); err != nil {
		fmt.Fprintln(env.Stderr, "note:", err)
	} else {
		fmt.Fprintf(env.Stdout, "removed the logon task %q\n", o.task)
	}
	// The terminal host outlives meshd by design; uninstall ends it, and with it the agents it holds. Only a process
	// running this install's own mesh-term.exe (or meshd.exe), or a copy an upgrade moved aside (<name>.old-<time>),
	// is ended, found by its program's path.
	if n := endPrograms(filepath.Join(o.lib, "bin"), "mesh-term.exe", "meshd.exe"); n > 0 {
		fmt.Fprintf(env.Stdout, "ended the daemon processes left (%d)\n", n)
	}
	if !o.noPath {
		if err := userPath(filepath.Join(o.lib, "bin"), false); err != nil {
			fmt.Fprintln(env.Stderr, "warning: PATH:", err)
		}
	}
	if !o.noUserFiles {
		m := readManifest(filepath.Join(o.lib, "installed.json"))
		for _, d := range m.Dirs {
			_ = os.RemoveAll(d)
		}
		for _, f := range m.Files {
			_ = os.Remove(f)
		}
		for _, r := range m.Rules {
			if err := setRulesBlock(r, "", false); err != nil {
				fmt.Fprintln(env.Stderr, "warning:", err)
			}
		}
		for _, s := range m.Settings {
			if err := claudeUserHooks(s, hookMesh(o.lib), false); err != nil {
				fmt.Fprintln(env.Stderr, "warning:", err)
			}
		}
	}
	// lib goes; a program still running from it (this mesh.exe, when run from lib) is renamed aside and left.
	self, _ := os.Executable()
	inLib := self != "" && strings.HasPrefix(strings.ToLower(self), strings.ToLower(filepath.Clean(o.lib))+`\`)
	if inLib {
		_ = os.Rename(self, self+".old-"+time.Now().Format("20060102150405"))
	}
	// Windows lets go of an ended program's exe a moment after it ends: try again for a few seconds (this mesh.exe,
	// when it runs from lib, stays until it exits).
	err := os.RemoveAll(o.lib)
	for try := 0; err != nil && try < 5; try++ {
		time.Sleep(time.Second)
		err = os.RemoveAll(o.lib)
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "note: %s is not fully removed (%v): delete it once nothing runs from it\n", o.lib, err)
	}
	fmt.Fprintf(env.Stdout, "agent-mesh uninstalled (the state in %s is kept)\n", o.state)
	return nil
}

// endPrograms ends every process whose program is one of names in dir, or such a program moved aside by an upgrade
// (<name>.old-<time>), compared case-blind, and returns how many.
func endPrograms(dir string, names ...string) int {
	table, err := proc.Table()
	if err != nil {
		return 0
	}
	ours := func(exe string) bool {
		if !strings.EqualFold(filepath.Dir(exe), filepath.Clean(dir)) {
			return false
		}
		base := strings.ToLower(filepath.Base(exe))
		for _, n := range names {
			n = strings.ToLower(n)
			if base == n || strings.HasPrefix(base, n+".old-") {
				return true
			}
		}
		return false
	}
	n := 0
	for _, p := range table {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(p.PID))
		if err != nil {
			continue
		}
		buf := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) == nil && ours(windows.UTF16ToString(buf[:size])) {
			if windows.TerminateProcess(h, 1) == nil {
				n++
			}
		}
		windows.CloseHandle(h)
	}
	return n
}

func serviceStatus(env Env, o serviceOpts) error {
	cmd := exec.Command("schtasks", "/Query", "/TN", o.task, "/FO", "LIST")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Fprintf(env.Stdout, "task %q: not registered\n", o.task)
	} else {
		for _, line := range strings.Split(string(out), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "Status" {
				fmt.Fprintf(env.Stdout, "task %q: %s\n", o.task, strings.TrimSpace(v))
			}
		}
	}
	info, err := statedir.ReadInfo(o.state)
	if err == nil && info.PID > 0 {
		if _, perr := proc.PPID(info.PID); perr == nil {
			fmt.Fprintf(env.Stdout, "meshd: running (pid %d, %s)\n", info.PID, info.TCP)
			return nil
		}
	}
	fmt.Fprintf(env.Stdout, "meshd: not running (state %s)\n", o.state)
	return nil
}

// registerTask registers (or replaces) the logon task: meshd --supervise for this user at logon, with no time limit
// (schtasks' own default stops a task after 72 hours), on battery too, one instance, run only while the user is
// logged on (no password is stored), not elevated.
func registerTask(o serviceOpts) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	meshd := filepath.Join(o.lib, "bin", "meshd.exe")
	args := `--supervise --state "` + o.state + `"`
	doc := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>agent-mesh daemon (meshd --supervise)</Description></RegistrationInfo>
  <Triggers><LogonTrigger><Enabled>true</Enabled><UserId>` + esc(u.Username) + `</UserId></LogonTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>` + esc(u.Username) + `</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>3</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author"><Exec><Command>` + esc(meshd) + `</Command><Arguments>` + esc(args) + `</Arguments><WorkingDirectory>` + esc(filepath.Dir(meshd)) + `</WorkingDirectory></Exec></Actions>
</Task>
`
	tmp, err := os.CreateTemp("", "agent-mesh-task-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	u16 := utf16.Encode([]rune(doc))
	b := make([]byte, 2+2*len(u16))
	b[0], b[1] = 0xFF, 0xFE
	for i, c := range u16 {
		b[2+2*i], b[3+2*i] = byte(c), byte(c>>8)
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return schtasks("/Create", "/TN", o.task, "/XML", tmp.Name(), "/F")
}

// userPath adds dir to the user's PATH (HKCU\Environment, kept as REG_EXPAND_SZ when it was) or takes it out, and
// tells running programs the environment changed (a new terminal then has it).
func userPath(dir string, add bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	cur, typ, err := k.GetStringValue("Path")
	if err != nil && !errors.Is(err, registry.ErrNotExist) && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var parts []string
	found := false
	for _, p := range strings.Split(cur, ";") {
		if p == "" {
			continue
		}
		if strings.EqualFold(strings.TrimRight(p, `\`), strings.TrimRight(dir, `\`)) {
			found = true
			if !add {
				continue
			}
		}
		parts = append(parts, p)
	}
	if add == found {
		return nil
	}
	if add {
		parts = append(parts, dir)
	}
	val := strings.Join(parts, ";")
	if typ == registry.SZ {
		err = k.SetStringValue("Path", val)
	} else {
		err = k.SetExpandStringValue("Path", val)
	}
	if err != nil {
		return err
	}
	env, _ := windows.UTF16PtrFromString("Environment")
	user32 := windows.NewLazySystemDLL("user32.dll")
	send := user32.NewProc("SendMessageTimeoutW")
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xFFFF, 0x001A, 0x0002
	var result uintptr
	_, _, _ = send.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(env)), smtoAbortIfHung, 5000, uintptr(unsafe.Pointer(&result)))
	return nil
}
