package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/tailscale/hujson"
)

// The user's own OpenCode sees the host's local models too (`local.user_config`, on by default): the daemon writes a
// `local` provider (`provider.local`, and `provider.local-<name>` for a second engine) into the user's global
// OpenCode config, the WSL one and, under WSL, the Windows one, so `local/<id>` means the same model there as in the
// mesh. Only those keys change: the file is edited as HuJSON (its comments and the rest kept), a copy of it is left
// as `<file>.bak-agent-mesh` before the first edit, and a key is removed only when its `name` carries the daemon's
// mark (an engine removed or turned off) and this daemon wrote it: under WSL the Windows user's file is written by the
// daemon here and by one installed on Windows, and each took out the other's. OpenCode 2 reads the V1 `provider` shape unchanged.

// userOpenCodeMark ends the name of every provider the daemon writes, so it never removes one of the user's.
const userOpenCodeMark = " (agent-mesh)"

// syncUserOpenCode brings the user's OpenCode configs in line with the engines, when what they should hold changed
// since the last write.
func (d *Daemon) syncUserOpenCode(ctx context.Context, r store.Reader) {
	on := true
	if v, err := d.Setting(r, "local.user_config"); err == nil {
		if b, ok := v.(bool); ok {
			on = b
		}
	}
	if !on || !d.ownsUserFiles() {
		return
	}
	want := d.userOpenCodeProviders()
	sig, _ := json.Marshal(want)
	lr := &d.rt.local
	lr.mu.Lock()
	same := lr.userConfigSig == string(sig)
	lr.mu.Unlock()
	if same {
		return
	}
	ok := true
	paths, err := userOpenCodeConfigs(ctx)
	if err != nil {
		ok = false // the other files are written; this one is tried again at the next sync
		if !lr.userConfigTold.Swap(true) {
			d.log.Warn("finding the Windows user's OpenCode config", "err", err)
		}
	}
	for _, path := range paths {
		wrote, known := userOpenCodeWrote(r, path)
		if !known {
			wrote = d.provenUserOpenCode(path)
		}
		kept, err := patchUserOpenCode(path, want, wrote)
		if err == nil {
			err = d.keepUserOpenCodeWrote(ctx, path, wrote, known, want, kept)
		}
		if err != nil {
			ok = false
			d.log.Warn("writing the local models into the user's OpenCode config", "file", path, "err", err)
		}
		for _, k := range kept {
			d.log.Warn("not replacing a provider the user wrote in their OpenCode config", "file", path, "provider", k)
		}
	}
	if ok {
		lr.mu.Lock()
		lr.userConfigSig = string(sig)
		lr.mu.Unlock()
	}
}

// userOpenCodeKeys (meta, per file) is the provider keys this daemon has in a user's OpenCode config.
const userOpenCodeKeys = "user_opencode:"

func userOpenCodeWrote(r store.Reader, path string) (keys []string, known bool) {
	v, err := r.Meta(userOpenCodeKeys + path)
	if err != nil {
		return nil, false
	}
	return strings.Fields(v), true
}

// provenUserOpenCode is, for a file this daemon has no list for yet (written before it kept one), the marked entries it
// can prove are its own: they point at an engine of its settings, turned off ones included. Any other stays, whoever wrote
// it, and is named once in the log.
func (d *Daemon) provenUserOpenCode(path string) []string {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the user's own OpenCode config path
	if err != nil {
		return nil
	}
	std, err := hujson.Standardize(raw)
	if err != nil {
		return nil
	}
	var cur struct {
		Provider map[string]struct {
			Name    string `json:"name"`
			Options struct {
				BaseURL string `json:"baseURL"`
			} `json:"options"`
		} `json:"provider"`
	}
	if json.Unmarshal(std, &cur) != nil {
		return nil
	}
	urls := map[string]bool{}
	for _, v := range d.localViews() {
		urls[v.spec.URL] = true
	}
	var mine []string
	for k, p := range cur.Provider {
		if !strings.HasSuffix(p.Name, userOpenCodeMark) {
			continue
		}
		if urls[p.Options.BaseURL] {
			mine = append(mine, k)
			continue
		}
		d.log.Info("left a local model provider in the user's OpenCode config: another agent-mesh may have written it (remove it by hand if none did)",
			"file", path, "provider", k, "url", p.Options.BaseURL)
	}
	sort.Strings(mine)
	return mine
}

// keepUserOpenCodeWrote stores the keys that are this daemon's now: what it wants there, but for those the user wrote.
func (d *Daemon) keepUserOpenCodeWrote(ctx context.Context, path string, before []string, known bool, want map[string]any, kept []string) error {
	var now []string
	for k := range want {
		if !slices.Contains(kept, k) {
			now = append(now, k)
		}
	}
	sort.Strings(now)
	if known && slices.Equal(now, before) {
		return nil
	}
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(userOpenCodeKeys+path, strings.Join(now, " "))
	})
}

// ownsUserFiles reports whether this daemon may write files of the user's own (their rules files, their OpenCode
// config). A second daemon, for development or a test, holds an empty store and would take out what the installed one
// put there. So where the home has an installed daemon's state, only that daemon writes; a user whose only daemon keeps
// its state elsewhere has none there, and theirs writes.
func (d *Daemon) ownsUserFiles() bool {
	installed := installedState(d.userHome())
	return installed == "" || sameDir(installed, d.paths.Dir) || !fileExists(Paths{Dir: installed}.DB())
}

// installedState is where the installed daemon of that home keeps its state (cli.InstalledState reads the same places).
func installedState(home string) string {
	if goruntime.GOOS == "windows" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "agent-mesh", "state")
		}
		return ""
	}
	if home == "" {
		return ""
	}
	base := filepath.Join(home, ".local", "state")
	if x := os.Getenv("XDG_STATE_HOME"); x != "" && accountHome() == filepath.Clean(home) {
		base = x
	}
	return filepath.Join(base, "agent-mesh-daemon")
}

// accountHome is the home of the account this process runs as, whatever $HOME says; "" when it can't be read.
func accountHome() string {
	u, err := user.Current()
	if err != nil || u.HomeDir == "" {
		return ""
	}
	return filepath.Clean(u.HomeDir)
}

// userOpenCodeProviders is the providers the user's config should hold: one per engine not turned off, `local` for
// the first by name and `local-<name>` for the others, each with the models it serves.
func (d *Daemon) userOpenCodeProviders() map[string]any {
	out := map[string]any{}
	first := true
	views := d.localViews()
	// `provider.local` is a loopback engine when there is one: the user's own sessions on it stay on this machine.
	sort.SliceStable(views, func(i, j int) bool { return views[i].spec.OnHost() && !views[j].spec.OnHost() })
	for _, v := range views {
		if v.off || len(v.models) == 0 {
			continue
		}
		key, name := "local", "Local"
		if !first {
			key, name = "local-"+v.name, "Local "+v.name
		}
		first = false
		models := map[string]any{}
		for id, m := range v.models {
			input := []string{"text"}
			if m.Images {
				input = append(input, "image")
			}
			mdl := map[string]any{"name": id + " (local)", "modalities": map[string]any{"input": input, "output": []string{"text"}},
				"cost": map[string]any{"input": 0, "output": 0}}
			limit := map[string]any{}
			if m.Context > 0 {
				limit["context"] = m.Context
			}
			if m.Output > 0 {
				limit["output"] = m.Output
			}
			if len(limit) > 0 {
				mdl["limit"] = limit
			}
			if len(m.Efforts) > 0 {
				vs := map[string]any{}
				for _, e := range m.Efforts {
					vs[e] = map[string]any{"reasoningEffort": e}
				}
				mdl["variants"] = vs
			}
			models[id] = mdl
		}
		out[key] = map[string]any{"name": name + userOpenCodeMark, "npm": "@ai-sdk/openai-compatible",
			"options": map[string]any{"baseURL": v.spec.URL, "apiKey": "local"}, "models": models}
	}
	return out
}

// userOpenCodeConfigs is the user's global OpenCode config files: the native one (`opencode.jsonc` when it exists,
// else `opencode.json`) and, by OS, any other the user's OpenCode reads (userOpenCodeOther).
func userOpenCodeConfigs(ctx context.Context) ([]string, error) {
	var out []string
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".config")
		}
	}
	if dir != "" {
		out = append(out, openCodeConfigIn(filepath.Join(dir, "opencode")))
	}
	other, err := userOpenCodeOther(ctx)
	return append(out, other...), err
}

func openCodeConfigIn(dir string) string {
	if p := filepath.Join(dir, "opencode.jsonc"); fileExists(p) {
		return p
	}
	return filepath.Join(dir, "opencode.json")
}

// patchUserOpenCode sets want's providers in the config at path and removes the daemon's others, keeping the rest of
// the file. A provider of the same key the user wrote (its name lacks userOpenCodeMark) is left alone and returned.
// A file with nothing to change is not written; a missing one is created only when there is a provider.
func patchUserOpenCode(path string, want map[string]any, wrote []string) (kept []string, err error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the user's own OpenCode config path
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	missing := err != nil
	if missing {
		if len(want) == 0 {
			return nil, nil
		}
		raw = []byte("{\n  \"$schema\": \"https://opencode.ai/config.json\"\n}\n")
	}
	v, err := hujson.Parse(raw)
	if err != nil {
		return kept, err
	}
	std := v.Clone()
	std.Standardize()
	var cur struct {
		Provider map[string]json.RawMessage `json:"provider"`
	}
	if err := json.Unmarshal(std.Pack(), &cur); err != nil {
		return kept, err
	}
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value,omitempty"`
	}
	var ops []op
	if cur.Provider == nil && len(want) > 0 {
		ops = append(ops, op{Op: "add", Path: "/provider", Value: map[string]any{}})
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ours := func(raw json.RawMessage) bool {
		var p struct {
			Name string `json:"name"`
		}
		return json.Unmarshal(raw, &p) == nil && strings.HasSuffix(p.Name, userOpenCodeMark)
	}
	adding := map[string]any{}
	for _, k := range keys {
		b, _ := json.Marshal(want[k])
		var oldV, newV any
		old, exists := cur.Provider[k]
		if exists && !ours(old) {
			kept = append(kept, k)
			continue
		}
		if exists && json.Unmarshal(old, &oldV) == nil && json.Unmarshal(b, &newV) == nil && jsonEqual(oldV, newV) {
			continue
		}
		adding[k] = want[k]
		ops = append(ops, op{Op: "add", Path: "/provider/" + k, Value: want[k]})
	}
	for k, old := range cur.Provider {
		if _, keep := want[k]; keep || (k != "local" && !strings.HasPrefix(k, "local-")) {
			continue
		}
		if ours(old) && slices.Contains(wrote, k) {
			ops = append(ops, op{Op: "remove", Path: "/provider/" + k})
		}
	}
	if len(ops) == 0 {
		return kept, nil
	}
	patch, err := json.Marshal(ops)
	if err != nil {
		return kept, err
	}
	if err := v.Patch(patch); err != nil {
		return kept, err
	}
	indentAdded(&v, adding, cur.Provider == nil)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return kept, err
	}
	mode := fs.FileMode(0o600)
	if !missing {
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
		if bak := path + ".bak-agent-mesh"; !fileExists(bak) {
			if err := os.WriteFile(bak, raw, mode); err != nil {
				return kept, err
			}
		}
	}
	tmp := path + ".agent-mesh.tmp"
	if err := os.WriteFile(tmp, v.Pack(), mode); err != nil {
		return kept, err
	}
	return kept, os.Rename(tmp, path)
}

// indentAdded lays out what the patch added (it inserts each value on one line) the way the file is indented: the
// `provider` object when it was new, and each of keys under it, at the indent of the file's first member (two
// spaces when it has none). The rest of the file is left byte for byte. A value already laid out over
// several lines (left as it was by the patch) is not touched.
func indentAdded(v *hujson.Value, want map[string]any, newProvider bool) {
	top, ok := v.Value.(*hujson.Object)
	if !ok {
		return
	}
	unit := "  "
	if len(top.Members) > 0 {
		if b := string(top.Members[0].Name.BeforeExtra); strings.Contains(b, "\n") {
			if u := b[strings.LastIndex(b, "\n")+1:]; u != "" && strings.Trim(u, " \t") == "" {
				unit = u
			}
		}
	}
	prov := objectMember(top, "provider")
	if prov == nil {
		return
	}
	pobj, ok := prov.Value.Value.(*hujson.Object)
	if !ok {
		return
	}
	if newProvider {
		prov.Name.BeforeExtra, prov.Value.BeforeExtra = hujson.Extra("\n"+unit), hujson.Extra(" ")
		pobj.AfterExtra = hujson.Extra("\n" + unit)
	}
	for k, w := range want {
		m := objectMember(pobj, k)
		if m == nil || strings.Contains(string(m.Value.Pack()), "\n") {
			continue // laid out already: the patch left it as it was
		}
		b, err := json.MarshalIndent(w, unit+unit, unit)
		if err != nil {
			continue
		}
		nv, err := hujson.Parse(b)
		if err != nil {
			continue
		}
		if !strings.Contains(string(m.Name.BeforeExtra), "\n") {
			m.Name.BeforeExtra = hujson.Extra("\n" + unit + unit)
		}
		m.Value.Value = nv.Value
		m.Value.BeforeExtra = hujson.Extra(" ")
	}
	v.UpdateOffsets()
}

// objectMember is the member of o named name, or nil.
func objectMember(o *hujson.Object, name string) *hujson.ObjectMember {
	for i := range o.Members {
		if lit, ok := o.Members[i].Name.Value.(hujson.Literal); ok && lit.String() == name {
			return &o.Members[i]
		}
	}
	return nil
}
