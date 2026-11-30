package daemon

// Profiles: a named pick that folds into the tiers (design: `runs/<run>/plans/agent-mesh-agent-profiles.md`).
// The tiers are the built-in profiles; a user profile is a key in the `profiles` setting and a plugin ships one
// as `profiles/<name>.md` in its folder. Inside the daemon a profile is only a *route key*, `@<name>`, that
// `tierChain`, `reviewEffort` and `execEffort` resolve through the one resolver: a profile never adds a second
// routing path.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/profile"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Where a profile comes from.
const (
	profileSourceTier   = "tier"
	profileSourceUser   = "user"
	profileSourcePlugin = "plugin"
)

// profileRow is one profile as the daemon lists and resolves it: its spec, where it came from, and what is wrong
// with it. A broken profile stays listed, with its Err, and every pick of it is refused with the same sentence.
type profileRow struct {
	profile.Spec
	Source     string
	Path       string
	Warnings   []string
	Err        error
	ShadowedBy string
}

// tierPair is a tier the schema has a row for.
type tierPair struct{ kind, tier string }

// tierPairs lists every `tiers.<kind>.<tier>.model` row, sorted by key.
func (d *Daemon) tierPairs() []tierPair {
	var out []tierPair
	for _, key := range d.schema.Keys("tiers.") {
		rest, ok := strings.CutSuffix(strings.TrimPrefix(key, "tiers."), ".model")
		if !ok {
			continue
		}
		kind, tier, ok := strings.Cut(rest, ".")
		if !ok {
			continue
		}
		out = append(out, tierPair{kind, tier})
	}
	return out
}

// builtinName is an agent's built-in profile name, `<kind>-<tier>`.
func builtinName(kind, tier string) string { return kind + "-" + tier }

// builtinPairs maps each built-in profile name to the tier it is.
func (d *Daemon) builtinPairs() map[string]tierPair {
	m := map[string]tierPair{}
	for _, p := range d.tierPairs() {
		m[builtinName(p.kind, p.tier)] = p
	}
	return m
}

// tierNames lists the tiers a kind has, sorted.
func (d *Daemon) tierNames(kind string) []string {
	var out []string
	for _, p := range d.tierPairs() {
		if p.kind == kind {
			out = append(out, p.tier)
		}
	}
	return out
}

// profileDirs lists the folders a plugin's profiles live in. The share folder (itself the agent-mesh plugin) is
// the first; the plugins loader appends its install dirs here. A missing folder is no profiles.
func (d *Daemon) profileDirs() []string {
	if d.rt == nil {
		return nil
	}
	share := d.rt.cfg.Share
	if !filepath.IsAbs(share) {
		return nil
	}
	return []string{filepath.Join(share, "profiles")}
}

// profileSource names the plugin a profiles folder belongs to: the share folder's own is `agent-mesh`.
func (d *Daemon) profileSource(dir string) string {
	if d.rt != nil {
		share := d.rt.cfg.Share
		if filepath.IsAbs(share) && dir == filepath.Join(share, "profiles") {
			return profileSourcePlugin + ":agent-mesh"
		}
	}
	return profileSourcePlugin + ":" + filepath.Base(filepath.Dir(dir))
}

// builtinRow reads one tier as a built-in profile, live from the settings.
func (d *Daemon) builtinRow(r store.Reader, p tierPair) (profileRow, error) {
	prefix := "tiers." + p.kind + "." + p.tier + "."
	spec := profile.Spec{Name: builtinName(p.kind, p.tier), Kind: p.kind, Tier: p.tier}
	models, err := d.settingStrings(r, prefix+"model")
	if err != nil {
		return profileRow{}, err
	}
	spec.Model = models
	for _, f := range []struct {
		key string
		to  *string
	}{{prefix + "effort", &spec.Effort}, {prefix + "exec_effort", &spec.ExecEffort},
		{prefix + "review_effort", &spec.ReviewEffort}, {prefix + "note", &spec.Note}} {
		if _, ok := d.schema.Lookup(f.key); !ok {
			continue
		}
		if *f.to, err = d.settingString(r, f.key); err != nil {
			return profileRow{}, err
		}
	}
	return profileRow{Spec: spec, Source: profileSourceTier}, nil
}

// builtinProfiles reads every tier as a built-in profile, live from the settings.
func (d *Daemon) builtinProfiles(r store.Reader) ([]profileRow, error) {
	out := make([]profileRow, 0, len(d.tierPairs()))
	for _, p := range d.tierPairs() {
		row, err := d.builtinRow(r, p)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// userProfiles reads the `profiles` setting leaf, one row per key.
func (d *Daemon) userProfiles(r store.Reader) []profileRow {
	if _, ok := d.schema.Lookup("profiles"); !ok {
		return nil // a schema of an app's own that left the leaf out
	}
	v, err := d.Setting(r, "profiles")
	if err != nil {
		d.log.Warn("reading the profiles setting", "err", err)
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	specs, warnings, err := profile.ParseJSON(m)
	if err != nil {
		return nil // the leaf's Validate refused it when it was stored; never trust a bad one further
	}
	names := make([]string, 0, len(specs))
	for name := range specs {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]profileRow, 0, len(names))
	for _, name := range names {
		row := profileRow{Spec: specs[name], Source: profileSourceUser, Warnings: warnings[name]}
		row.Err = d.profileErr(row.Spec)
		out = append(out, row)
	}
	return out
}

// pluginProfiles reads every plugin folder's `profiles/`, one row per file.
func (d *Daemon) pluginProfiles() []profileRow {
	var out []profileRow
	for _, dir := range d.profileDirs() {
		source := d.profileSource(dir)
		for _, l := range profile.LoadDir(dir) {
			row := profileRow{Spec: l.Spec, Source: source, Path: l.Path, Warnings: l.Warnings, Err: l.Err}
			if row.Err == nil {
				row.Err = d.profileErr(row.Spec)
			}
			out = append(out, row)
		}
	}
	return out
}

// allProfiles lists the built-ins, then the user's, then the plugins', marking a plugin a user profile shadows
// and a name two plugins both ship as ambiguous.
func (d *Daemon) allProfiles(r store.Reader) ([]profileRow, error) {
	out, err := d.builtinProfiles(r)
	if err != nil {
		return nil, err
	}
	users := d.userProfiles(r)
	out = append(out, users...)
	plugins := d.pluginProfiles()
	userNames := map[string]bool{}
	for _, u := range users {
		userNames[u.Name] = true
	}
	seen := map[string]int{}
	for i, p := range plugins {
		if userNames[p.Name] {
			plugins[i].ShadowedBy = profileSourceUser
			continue
		}
		seen[p.Name]++
	}
	for i := range plugins {
		if plugins[i].ShadowedBy == "" && seen[plugins[i].Name] > 1 {
			plugins[i].ShadowedBy = "ambiguous"
		}
	}
	return append(out, plugins...), nil
}

// profileErr checks a profile's static fields and its tier against its kind's: the one error every pick of it
// is refused with, and what a listing shows.
func (d *Daemon) profileErr(s profile.Spec) error {
	if err := s.Check(settings.AgentKinds, settings.Efforts); err != nil {
		return err
	}
	if p, ok := d.builtinPairs()[s.Name]; ok {
		return fmt.Errorf("profile %q is the name of a built-in profile: edit tiers.%s.%s.* instead", s.Name, p.kind, p.tier)
	}
	if _, ok := d.schema.Lookup("tiers." + s.Kind + "." + s.Tier + ".model"); !ok {
		have := d.tierNames(s.Kind)
		if len(have) == 0 {
			return fmt.Errorf("profile %q: %s has no tiers in the settings", s.Name, s.Kind)
		}
		return fmt.Errorf("profile %q: %s has no %q tier: one of %s", s.Name, s.Kind, s.Tier, strings.Join(have, ", "))
	}
	return nil
}

// userProfile reads one user profile from the `profiles` leaf; found is false when the leaf has no such key.
func (d *Daemon) userProfile(r store.Reader, name string) (row profileRow, found bool, err error) {
	if _, ok := d.schema.Lookup("profiles"); !ok {
		return profileRow{}, false, nil // a schema of an app's own that left the leaf out
	}
	v, err := d.Setting(r, "profiles")
	if err != nil {
		return profileRow{}, false, err
	}
	m, _ := v.(map[string]any)
	obj, ok := m[name]
	if !ok {
		return profileRow{}, false, nil
	}
	specs, warnings, err := profile.ParseJSON(map[string]any{name: obj})
	if err != nil {
		return profileRow{}, false, err
	}
	row = profileRow{Spec: specs[name], Source: profileSourceUser, Warnings: warnings[name]}
	row.Err = d.profileErr(row.Spec)
	return row, true, nil
}

// pluginProfile reads one profile file from the plugin folder whose source is wanted.
func (d *Daemon) pluginProfile(want, name string) (profileRow, bool) {
	for _, dir := range d.profileDirs() {
		if d.profileSource(dir) != want {
			continue
		}
		path := filepath.Join(dir, name+".md")
		if _, err := os.Stat(path); err != nil {
			return profileRow{}, false
		}
		spec, warnings, err := profile.ParseFile(path)
		row := profileRow{Spec: spec, Source: want, Path: path, Warnings: warnings, Err: err}
		if row.Err == nil {
			row.Err = d.profileErr(row.Spec)
		}
		return row, true
	}
	return profileRow{}, false
}

// findProfile finds one profile by name: a built-in, then a user profile, then a plugin's (whose bare name must
// be unique; `plugin:name` names one). The row may carry its own Err: the caller refuses the pick with it.
func (d *Daemon) findProfile(r store.Reader, ref string) (profileRow, error) {
	name := strings.TrimPrefix(ref, "@")
	if name == "" {
		return profileRow{}, invalid("an empty profile name")
	}
	if pluginName, bare, ok := strings.Cut(name, ":"); ok {
		if !profile.ValidName(pluginName) || !profile.ValidName(bare) {
			return profileRow{}, invalid("profile %q: a plugin profile is <plugin>:<name>, each lowercase letters, digits and `-`", name)
		}
		if row, found := d.pluginProfile(profileSourcePlugin+":"+pluginName, bare); found {
			return row, nil
		}
		return profileRow{}, notFound("no profile %q in plugin %q (the `profiles` setting and a plugin's `profiles/<name>.md` have them)", bare, pluginName)
	}
	if !profile.ValidName(name) {
		return profileRow{}, invalid("profile name %q: lowercase letters, digits and `-`, starting with a letter or digit, at most 40 characters", name)
	}
	if p, ok := d.builtinPairs()[name]; ok {
		return d.builtinRow(r, p)
	}
	if row, found, err := d.userProfile(r, name); err != nil {
		return profileRow{}, err
	} else if found {
		return row, nil
	}
	var found []profileRow
	for _, dir := range d.profileDirs() {
		path := filepath.Join(dir, name+".md")
		if _, err := os.Stat(path); err != nil {
			continue
		}
		spec, warnings, err := profile.ParseFile(path)
		row := profileRow{Spec: spec, Source: d.profileSource(dir), Path: path, Warnings: warnings, Err: err}
		if row.Err == nil {
			row.Err = d.profileErr(row.Spec)
		}
		found = append(found, row)
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return profileRow{}, notFound("no profile %q (the `profiles` setting and a plugin's `profiles/<name>.md` have them)", name)
	default:
		return profileRow{}, invalid("profile %q comes from more than one plugin: name it <plugin>:%s", name, name)
	}
}

// routeKey is the internal key a tier or profile pick resolves through: the tier's own name, or `@<profile>`.
// It is never stored or sent.
func routeKey(tier, profileName string) string {
	if profileName != "" {
		return "@" + profileName
	}
	return tier
}

// route is what one route key resolves to: the kind, the tier class, the model chain and the efforts, with a
// profile's own fields laid over its base tier's.
type route struct {
	Kind, Tier, Profile              string
	Chain                            []string
	Effort, ExecEffort, ReviewEffort string
	MCP, Tools                       []string
}

// tierRoute is the base a plain tier key resolves to.
func (d *Daemon) tierRoute(r store.Reader, kind, tier string) (route, error) {
	prefix := "tiers." + kind + "." + tier + "."
	if _, ok := d.schema.Lookup(prefix + "model"); !ok {
		have := d.tierNames(kind)
		if len(have) == 0 {
			return route{}, invalid("%s has no tiers in the settings: name a model", kind)
		}
		return route{}, invalid("%s has no %q tier: one of %s", kind, tier, strings.Join(have, ", "))
	}
	models, err := d.settingStrings(r, prefix+"model")
	if err != nil {
		return route{}, err
	}
	out := route{Kind: kind, Tier: tier, Chain: models}
	for _, f := range []struct {
		key string
		to  *string
	}{{prefix + "effort", &out.Effort}, {prefix + "exec_effort", &out.ExecEffort},
		{prefix + "review_effort", &out.ReviewEffort}} {
		if _, ok := d.schema.Lookup(f.key); !ok {
			continue
		}
		e, err := d.settingString(r, f.key)
		if err != nil {
			return route{}, err
		}
		*f.to = e
	}
	return out, nil
}

// resolveRoute resolves a tier name or an `@<profile>` key into the route it stands for. A profile of another
// kind than the one asked is InvalidArgument naming both.
func (d *Daemon) resolveRoute(r store.Reader, kind, key string) (route, error) {
	name, isProfile := strings.CutPrefix(key, "@")
	if !isProfile {
		return d.tierRoute(r, kind, key)
	}
	row, err := d.findProfile(r, name)
	if err != nil {
		return route{}, err
	}
	if row.Err != nil {
		return route{}, invalid("%v", row.Err)
	}
	if kind != "" && row.Kind != kind {
		return route{}, invalid("profile %q is a %s profile, not %s", row.Name, row.Kind, kind)
	}
	out, err := d.tierRoute(r, row.Kind, row.Tier)
	if err != nil {
		return route{}, err
	}
	out.Profile = row.Name
	if len(row.Model) > 0 {
		out.Chain = row.Model
	}
	if row.Effort != "" {
		out.Effort = row.Effort
	}
	if row.ExecEffort != "" {
		out.ExecEffort = row.ExecEffort
	}
	if row.ReviewEffort != "" {
		out.ReviewEffort = row.ReviewEffort
	}
	out.MCP = row.MCP
	out.Tools = row.Tools
	return out, nil
}

// phaseRoute is the route key of the tier or profile an agent's current phase runs on. The profile fields come
// with the proto (PR2); before that an agent runs on a tier's own name.
func phaseRoute(a *v1.Agent) string {
	if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
		return a.ExecTier
	}
	return a.Tier
}
