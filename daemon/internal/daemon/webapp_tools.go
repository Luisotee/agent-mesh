package daemon

import (
	"context"
	"fmt"
	neturl "net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// toolImportCode is the app's Import Code tool: a courier imports the run's repository, so it reads the whole repo
// and not only a diff. toolDeepResearch is the Deep Research mode, named as a tool so a caller has one flag for all.
const (
	toolImportCode   = "import-code"
	toolDeepResearch = "deep-research"
	toolSearch       = "search"
)

// webappTool is one of a site's own tools as its recipe declares it (front matter `tools`): what a caller passes, the
// menu item's visible name, one line on when it is worth it (agent-read: it is what teaches an agent to pick it), and
// what it returns, `text` (the answer) or `file` (a saved file, listed by path in the courier's `done`).
type webappTool struct {
	Name    string `yaml:"name" json:"name"`
	Label   string `yaml:"label" json:"label"`
	Use     string `yaml:"use" json:"use"`
	Returns string `yaml:"returns" json:"returns"`
}

var toolNameRe = regexp.MustCompile(`^[a-z][a-z-]*$`)

// checkWebappTools validates a recipe's tools: each named once with a menu label, a `use` line and a `returns` of `text`
// or `file`.
func checkWebappTools(tools []webappTool) error {
	seen := map[string]bool{}
	for _, t := range tools {
		if !toolNameRe.MatchString(t.Name) || seen[t.Name] {
			return fmt.Errorf("a recipe's tool names a lowercase name (`import-code`), each once: %q", t.Name)
		}
		seen[t.Name] = true
		if strings.TrimSpace(t.Label) == "" || strings.TrimSpace(t.Use) == "" {
			return fmt.Errorf("tool %q names its `label` (the menu item's visible name) and its `use`", t.Name)
		}
		if t.Returns != "text" && t.Returns != "file" {
			return fmt.Errorf("tool %q: `returns` is `text` or `file`", t.Name)
		}
	}
	return nil
}

// tool is the recipe's tool of that name.
func (w *webappRecipe) tool(name string) (webappTool, bool) {
	for _, t := range w.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return webappTool{}, false
}

// toolNames is the recipe's tool names, for an error that lists what the site offers ("none" when it offers none).
func (w *webappRecipe) toolNames() string {
	if len(w.Tools) == 0 {
		return "none"
	}
	names := make([]string, 0, len(w.Tools))
	for _, t := range w.Tools {
		names = append(names, t.Name)
	}
	return strings.Join(names, ", ")
}

// webappToolHold is the key of one tool's hold in `model_limits` (kind webapp): the site and the tool.
func webappToolHold(site, tool string) string {
	return site + "/tool:" + tool
}

// webappToolHeld is when a site's tool is held until (zero when it is not).
func (d *Daemon) webappToolHeld(r store.Reader, site, tool string, now time.Time) time.Time {
	until, _, err := r.ModelHoldExact(webappKind, "", webappToolHold(site, tool), now)
	if err != nil {
		return time.Time{}
	}
	return until
}

// webappToolUse is a tool a courier is sent to use: the tool, and for Import Code the repository's clone address.
type webappToolUse struct {
	Tool   webappTool
	URL    string
	Branch bool // the URL is a pull request's branch (a slot's courier), not the default branch
}

// githubSlugRE is a remote on github.com itself (https, ssh:// or scp form), its owner/name in the first group: a host
// that merely contains "github.com" does not match.
var githubSlugRE = regexp.MustCompile(`^(?:[a-z]+://(?:[^@/]+@)?|[^@/]+@)github\.com[:/]([^/\s]+/[^/\s]+?)(?:\.git)?/?$`)

// githubRepoOf reads the GitHub repository a checkout's `origin` names ("owner/name"), or "" when it names none.
func (d *Daemon) githubRepoOf(ctx context.Context, top string) string {
	out, err := git(ctx, top, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	m := githubSlugRE.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return ""
	}
	return m[1]
}

// repoPublic says whether a GitHub repository is public. Anything else (private, or gh cannot tell) counts as private.
func (d *Daemon) repoPublic(ctx context.Context, slug string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := d.runGH(ctx, "", "repo", "view", slug, "--json", "visibility", "--jq", ".visibility")
	return err == nil && strings.EqualFold(strings.TrimSpace(string(out)), "PUBLIC")
}

// importCodeFor decides whether a courier imports top's repository (the app's Import Code tool). A public repository is
// always allowed: nothing private leaves. A private one goes to a site that may train on it only when the user accepted
// that (`models.training` accept or accept_all; `unanswered` and `avoid` keep it home). `repos.no_free_models` lists the
// repositories kept from every model that trains, public or not. It returns the clone address to give the courier, or why
// not (the courier then does without the tool, and the response says why). A branch names the pull request's branch to
// import (a `tree/<branch>` URL) instead of the repository's default branch.
// webappCodeGate is why w may not get the repository's code at all ("" when it may): no GitHub origin, a repository
// kept from models that train, or a private one to a site that may train. The same gate for Import Code and for the
// changed files packed into a review courier's prompt (the diff alone is not gated here, as it already goes).
func (d *Daemon) webappCodeGate(ctx context.Context, r store.Reader, w *webappRecipe, top string) (slug, why string) {
	slug = d.githubRepoOf(ctx, top)
	if slug == "" {
		return "", "the run's repository has no GitHub `origin`"
	}
	if off := d.freeModelsOff(r, top); off != "" {
		return slug, fmt.Sprintf("%s keeps its code from models that train (`repos.no_free_models` lists %s)", w.Label, off)
	}
	if !d.repoPublic(ctx, slug) && d.webappTrains(r, w) && !d.trainingAccept(r) {
		return slug, fmt.Sprintf("%s may keep or train on what it is sent and %s is private (`models.training` is not accept)", w.Label, slug)
	}
	return slug, ""
}

func (d *Daemon) importCodeFor(ctx context.Context, r store.Reader, w *webappRecipe, top, branch string) (url, why string) {
	slug, why := d.webappCodeGate(ctx, r, w, top)
	if why != "" {
		return "", why
	}
	url = "https://github.com/" + slug
	if branch != "" {
		parts := strings.Split(branch, "/")
		for i, p := range parts {
			parts[i] = neturl.PathEscape(p)
		}
		url += "/tree/" + strings.Join(parts, "/")
	}
	return url, ""
}

// webappToolFor resolves a caller's tool for a site: the recipe's tool, held or not offered (why says so), and for
// Import Code the repository's gate. A tool the courier cannot use comes back with why set and no use.
func (d *Daemon) webappToolFor(ctx context.Context, r store.Reader, w *webappRecipe, top, name, branch string) (*webappToolUse, string) {
	t, ok := w.tool(name)
	if !ok {
		return nil, fmt.Sprintf("%s offers no tool %q (its tools: %s)", w.Label, name, w.toolNames())
	}
	if until := d.webappToolHeld(r, w.Name, name, d.nowTime()); until.After(d.nowTime()) {
		return nil, fmt.Sprintf("the %s tool %s is held until %s", w.Label, name, until.Local().Format("15:04"))
	}
	use := &webappToolUse{Tool: t}
	if name == toolImportCode {
		url, why := d.importCodeFor(ctx, r, w, top, branch)
		if why != "" {
			return nil, "import-code not used: " + why
		}
		use.URL = url
		use.Branch = branch != ""
	}
	return use, ""
}

// toolLine is the courier's task text for the tool it is sent to use. A file tool saves its output under the run's
// out folder, which the courier lists in its `done`.
func (w *webappRecipe) toolLine(use *webappToolUse, outDir string) string {
	if use == nil {
		return ""
	}
	t := use.Tool
	s := "\n\n## Tool: " + t.Label + "\n\nUse the " + w.Label + " tool `" + t.Label + "` for this task: " + t.Use + ". Turn it on the way the recipe's Tools step says. "
	if use.URL != "" && use.Branch {
		s += "Import Code takes the pull request's branch: `" + use.URL + "`. If that import fails, send only `" + importFailed + " <why>` as your answer, and say nothing else. "
	} else if use.URL != "" {
		s += "Import Code takes this repository (its default branch): `" + use.URL + "`. "
	}
	if t.Returns == "file" {
		s += "It makes a file: save the file under `" + filepath.ToSlash(outDir) + "` and list each saved path (absolute) in your `done`. A file you cannot save: leave it in the app and give its chat address in the `done`, said plainly. "
	}
	s += "If the menu does not offer it, or it fails (an Import Code that does not finish), say so in your `done` and go on without it: a text tool gives a chat answer instead; only a file tool that cannot be made ends `failed` with the reason."
	return s
}
