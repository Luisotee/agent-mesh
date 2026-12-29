package clifiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

const (
	rulesBegin = "<!-- agent-mesh:begin (managed by agent-mesh/install.sh) -->"
	rulesEnd   = "<!-- agent-mesh:end -->"
)

// daemonBlocks are the blocks meshd keeps in the same files (knowledge.go; the private one is an older install's).
var daemonBlocks = [][2]string{
	{"<!-- agent-mesh:private:begin", "<!-- agent-mesh:private:end -->"},
	{"<!-- agent-mesh:knowledge:begin", "<!-- agent-mesh:knowledge:end -->"},
}

// rules puts the block into a rules file (in its place when it has one, else at the end), or takes it out with meshd's
// own. A file that held nothing else is removed.
func (w *work) rules(file string, add bool) error {
	raw, err := os.ReadFile(file)
	if err != nil && (!errors.Is(err, fs.ErrNotExist) || !add) {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	text := string(raw)
	if add {
		block := rulesBegin + "\n" + w.block + "\n" + rulesEnd
		head, rest, found := strings.Cut(text, rulesBegin)
		_, tail, closed := strings.Cut(rest, rulesEnd)
		switch {
		case found && !closed:
			return fmt.Errorf("%s: agent-mesh's block has no end line (%s), so the file is left as it is", file, rulesEnd)
		case found:
			text = head + block + tail
		case strings.Trim(text, "\r\n") == "":
			text = block + "\n"
		default:
			text = strings.TrimRight(text, "\r\n") + "\n\n" + block + "\n"
		}
		w.rec.Rules = once(w.rec.Rules, file)
	} else {
		cut := false
		for _, b := range append([][2]string{{rulesBegin, rulesEnd}}, daemonBlocks...) {
			head, rest, found := strings.Cut(text, b[0])
			_, tail, closed := strings.Cut(rest, b[1])
			if !found || !closed {
				continue
			}
			cut = true
			text = strings.TrimRight(head, "\r\n") + "\n"
			if strings.TrimSpace(tail) != "" {
				text += strings.TrimLeft(tail, "\r\n")
			}
		}
		if !cut {
			return nil
		}
		if st, err := os.Lstat(file); err == nil && st.Mode().IsRegular() && strings.TrimSpace(text) == "" {
			fmt.Fprintf(w.o.Out, "removed %s (only the block was in it)\n", file)
			return os.Remove(file)
		}
	}
	if err := rewrite(file, raw, []byte(text)); err != nil {
		return err
	}
	if text != string(raw) {
		fmt.Fprintln(w.o.Out, "updated", file)
	}
	return nil
}

// rewrite replaces a file of the user's when its text changed, keeping the old text beside it.
func rewrite(file string, old, text []byte) error {
	if bytes.Equal(old, text) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil { //nolint:gosec // G301: a folder of the user's CLI, with the mode the CLI gives it
		return err
	}
	target, mode := file, os.FileMode(0o644)
	if t, err := filepath.EvalSymlinks(file); err == nil {
		target = t
	} else if exists(file) {
		return fmt.Errorf("%s is a link that leads nowhere, so it is left as it is", file)
	}
	if st, err := os.Stat(target); err == nil {
		mode = st.Mode().Perm()
	}
	if len(old) > 0 {
		if err := fsutil.WriteAtomic(file+".bak-agent-mesh", old, mode); err != nil {
			return err
		}
	}
	return fsutil.WriteAtomic(target, text, mode)
}

// claudeHooks puts the hooks of the user's own Claude sessions into settings.json, or takes them out: their guidance at
// the start of a session, and a refusal of a preference saved to Claude's own memory. A mesh agent has its own and skips
// these (--user). Every other hook and key stays, in its order.
func (w *work) claudeHooks(file string, add bool) error {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		if !add {
			return nil
		}
	} else if err != nil {
		return err
	}
	text := raw
	if len(bytes.TrimSpace(text)) == 0 {
		if !add {
			return nil
		}
		text = []byte("{}")
	}
	odd := fmt.Errorf("%s is not the JSON Claude Code writes, so the guidance hook is not changed there", file)
	if !json.Valid(text) {
		return odd
	}
	doc, err := hujson.Parse(text)
	if err != nil {
		return odd
	}
	top, ok := doc.Value.(*hujson.Object)
	if !ok {
		return odd
	}
	hooks := &hujson.Object{}
	if v := member(top, "hooks"); v != nil && !isNull(v) {
		if hooks, ok = v.Value.(*hujson.Object); !ok {
			return odd
		}
	}
	mesh := w.hookMesh()
	group := func(matcher string, timeout int, commands ...string) string {
		type hook struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		}
		g := struct {
			Matcher string `json:"matcher,omitempty"`
			Hooks   []hook `json:"hooks"`
		}{Matcher: matcher}
		for _, c := range commands {
			g.Hooks = append(g.Hooks, hook{"command", mesh + " " + c, timeout})
		}
		b, _ := json.Marshal(g)
		return string(b)
	}
	changed := false
	for _, e := range []struct{ event, mark, want string }{
		{"SessionStart", "guidance-hook claude --user", group("", 15, "guidance-hook claude --user --part all", "guidance-hook claude --user --part project")},
		{"PreToolUse", "memory-hook claude", group("Write|Edit|MultiEdit", 10, "memory-hook claude")},
	} {
		groups := &hujson.Array{}
		if v := member(hooks, e.event); v != nil && !isNull(v) {
			if groups, ok = v.Value.(*hujson.Array); !ok {
				return odd
			}
		}
		c, err := setHook(groups, e.mark, e.want, add)
		if err != nil {
			return err
		}
		if c {
			changed = true
			setMember(hooks, e.event, groups, len(groups.Elements) > 0)
		}
	}
	if add {
		w.rec.Settings = once(w.rec.Settings, file)
	}
	if !changed {
		return nil
	}
	setMember(top, "hooks", hooks, len(hooks.Members) > 0)
	doc.Standardize()
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(doc.Pack()), "", "  "); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	out.WriteByte('\n')
	if err := rewrite(file, raw, out.Bytes()); err != nil {
		return err
	}
	fmt.Fprintln(w.o.Out, "updated the guidance and memory hooks in", file)
	return nil
}

// setHook takes the hooks whose command holds mark out of an event's groups and, with add, puts want in as the last
// group. It reports whether that changed anything: one group that already is want stays where it is.
func setHook(groups *hujson.Array, mark, want string, add bool) (bool, error) {
	var kept []hujson.ArrayElement
	var had []string
	for _, g := range groups.Elements {
		obj, _ := g.Value.(*hujson.Object)
		var list *hujson.Array
		if obj != nil {
			if v := member(obj, "hooks"); v != nil {
				list, _ = v.Value.(*hujson.Array)
			}
		}
		if list == nil {
			kept = append(kept, g)
			continue
		}
		before := compact(g)
		var left []hujson.ArrayElement
		for _, h := range list.Elements {
			if ho, ok := h.Value.(*hujson.Object); ok {
				if c := member(ho, "command"); c != nil {
					if l, ok := c.Value.(hujson.Literal); ok && l.Kind() == '"' && strings.Contains(l.String(), mark) {
						continue
					}
				}
			}
			left = append(left, h)
		}
		if len(left) == len(list.Elements) {
			kept = append(kept, g)
			continue
		}
		had = append(had, before)
		if len(left) > 0 {
			list.Elements = left
			kept = append(kept, g)
		}
	}
	if add && len(had) == 1 && had[0] == want || !add && len(had) == 0 {
		return false, nil
	}
	if add {
		v, err := hujson.Parse([]byte(want))
		if err != nil {
			return false, err
		}
		kept = append(kept, v)
	}
	groups.Elements = kept
	return true, nil
}

// compact is a value without its white space.
func compact(v hujson.Value) string {
	v = v.Clone()
	var b bytes.Buffer
	if json.Compact(&b, v.Pack()) != nil {
		return ""
	}
	return b.String()
}

func member(o *hujson.Object, name string) *hujson.Value {
	for i := range o.Members {
		if l, ok := o.Members[i].Name.Value.(hujson.Literal); ok && l.String() == name {
			return &o.Members[i].Value
		}
	}
	return nil
}

func isNull(v *hujson.Value) bool { return v.Value.Kind() == 'n' }

// setMember sets a member (at the end when it is new), or removes it.
func setMember(o *hujson.Object, name string, v hujson.ValueTrimmed, keep bool) {
	for i := range o.Members {
		if l, ok := o.Members[i].Name.Value.(hujson.Literal); ok && l.String() == name {
			if keep {
				o.Members[i].Value.Value = v
			} else {
				o.Members = append(o.Members[:i], o.Members[i+1:]...)
			}
			return
		}
	}
	if keep {
		o.Members = append(o.Members, hujson.ObjectMember{Name: hujson.Value{Value: hujson.String(name)}, Value: hujson.Value{Value: v}})
	}
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// hookMesh is how a hook names mesh: by its path, so it runs whatever PATH Claude has. On Windows with forward slashes,
// which Git Bash, cmd and PowerShell all run unquoted; a path that would need quotes there gives the bare `mesh`, since
// PowerShell won't run a quoted path without `&`.
func (w *work) hookMesh() string {
	if runtime.GOOS == "windows" {
		p := filepath.ToSlash(filepath.Join(w.o.Lib, "bin", "mesh.exe"))
		if strings.ContainsAny(p, " \t\"'`$%&()[]{};,!^@#") {
			return "mesh"
		}
		return p
	}
	p := filepath.Join(w.o.Home, ".local", "bin", "mesh")
	if shellSafe.MatchString(p) {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'"'"'`) + "'"
}

// claudePlugin says whether Claude Code has the named plugin, from any marketplace, at user scope.
func (w *work) claudePlugin(name string) bool {
	raw, err := os.ReadFile(filepath.Join(w.o.Home, ".claude", "plugins", "installed_plugins.json"))
	if err != nil {
		return false
	}
	var doc struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	for key, val := range doc.Plugins {
		if n, _, _ := strings.Cut(key, "@"); n != name {
			continue
		}
		var entries []struct {
			Scope string `json:"scope"`
		}
		if json.Unmarshal(val, &entries) != nil {
			continue
		}
		for _, e := range entries {
			if e.Scope == "user" {
				return true
			}
		}
	}
	return false
}
