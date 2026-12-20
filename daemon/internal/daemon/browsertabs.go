package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The shared browser (an exclusive MCP server such as Playwright): every agent on it drives one browser, so a
// holder that is done must not leave its tabs behind for the next holder (or the user) to trip over. When an
// agent's launch first loads an exclusive server, the daemon records the tabs already open (the user's, and any
// earlier holder's that are still there), and when the agent retires or its process exits it closes the tabs
// opened since. A recorded baseline keeps the server's lease held (exclusiveHolders in lean.go) until that
// cleanup forgets it, so the next holder cannot baseline over the old holder's leftover tabs; a cleanup that
// fails keeps its baseline and a background sweep (browserTabsLoop) retries it. Tabs are identified only by
// index and URL (all the shared server reports), matched as a multiset against the baseline, and a tab open at
// the recording is never closed for having been navigated elsewhere; a tab the user opens by hand during a hold
// has no baseline match and is closed too, which is why PROTOCOL.md tells an agent to close its own tabs before
// it reports done. No baseline, no closing: a failed list at acquisition records nothing rather than risk
// closing the user's tabs, and neither does a launch that does not load the server (one another agent holds it,
// or `heldUnnamed` left it out of its MCP file). The daemon's sessions see a holder's tabs only when the server
// shares one browser context across sessions (`--shared-browser-context`, not `--isolated`).

// browserBaseline is what one exclusive server held at an agent's first launch with it: its url and the tab urls
// then open, in order.
type browserBaseline struct {
	URL  string   `json:"url"`
	Tabs []string `json:"tabs"`
}

// browserTabsMu serializes tab cleanups: two passes for one agent (a retire racing its process's exit) must not
// both act on one baseline snapshot, where the second's tab indexes would already have shifted.
var browserTabsMu sync.Mutex

func browserMetaKey(agentID string) string { return "browserTabs:" + agentID }

func (d *Daemon) browserBaselines(r store.Reader, agentID string) map[string]browserBaseline {
	raw, err := r.Meta(browserMetaKey(agentID))
	if err != nil || raw == "" {
		return nil
	}
	var out map[string]browserBaseline
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

func (d *Daemon) putBrowserBaselines(ctx context.Context, agentID string, m map[string]browserBaseline) {
	// A caller that gave up (a timed-out cleanup, a cancelled launch) must not lose the write with its context:
	// a forgotten cleanup leaves the lease held by a baseline nobody closes.
	ctx = context.WithoutCancel(ctx)
	raw := ""
	if len(m) > 0 {
		if b, err := json.Marshal(m); err == nil {
			raw = string(b)
		}
	}
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(browserMetaKey(agentID), raw)
	}); err != nil {
		d.log.Warn("recording browser tab baselines", "agent", agentID, "error", err)
	}
}

// forgetBrowserBaselines drops an agent's baselines without closing anything: a launch abandoned before the
// agent ever held the browser leaves no lease behind.
func (d *Daemon) forgetBrowserBaselines(ctx context.Context, agentID string) {
	d.putBrowserBaselines(ctx, agentID, nil)
}

// noteBrowserHold records, for each exclusive server a launch loads, that no other live agent holds, and that
// this agent has no baseline for yet, the tabs open now, before the agent opens any. Best effort: a launch is
// never failed (or delayed past one short call) for the shared browser's sake, and a server that does not
// answer `browser_tabs` records nothing.
func (d *Daemon) noteBrowserHold(ctx context.Context, a *v1.Agent) {
	if !mcpAgentKind(a.Kind) {
		return
	}
	r := d.store.Read(ctx)
	excl, err := d.exclusiveSet(r)
	if err != nil || len(excl) == 0 {
		return
	}
	env := d.agentEnv(a, "")
	loaded, err := d.actualLoadedNames(r, a, env, nil)
	if err != nil {
		return
	}
	var targets []string
	for _, n := range loaded {
		if excl[n] {
			targets = append(targets, n)
		}
	}
	if len(targets) == 0 {
		return
	}
	slices.Sort(targets)
	// Only a server this launch actually loads gets a baseline: one `heldUnnamed` left out of its MCP file, or
	// one another live agent holds (its tabs are that holder's, and this agent's later cleanup would close
	// them under it), is skipped. A second agy agent sharing the unholdable global server is the same case.
	held, err := d.heldUnnamed(r, a, env)
	if err != nil {
		return
	}
	holders, err := d.exclusiveHolders(r, a.Id)
	if err != nil {
		return
	}
	targets = slices.DeleteFunc(targets, func(n string) bool {
		_, heldOut := held[n]
		_, heldByOther := holders[n]
		return heldOut || heldByOther
	})
	if len(targets) == 0 {
		return
	}
	mode, _, _, err := d.mcpLoad(r, a, env, nil)
	if err != nil {
		return // the mode says which config's url the launch reaches; without it, no baseline rather than a wrong one
	}
	// Locked with the cleanups: the read-modify-write must not resurrect a baseline a concurrent cleanup just
	// forgot, and a cleanup finishing first must be visible here (its tabs gone from the list).
	browserTabsMu.Lock()
	defer browserTabsMu.Unlock()
	base := d.browserBaselines(r, a.Id)
	changed := false
	for _, name := range targets {
		if _, ok := base[name]; ok {
			continue // a reopen keeps the first baseline: tabs opened in an earlier process are still the agent's
		}
		url := d.exclusiveServerURL(r, a, env, name, mode)
		if url == "" {
			continue
		}
		tabs, err := listBrowserTabs(ctx, url)
		if err != nil {
			d.log.Warn("the shared browser did not list its tabs; none will be closed for this agent", "agent", a.Name, "server", name, "error", err)
			continue
		}
		if base == nil {
			base = map[string]browserBaseline{}
		}
		base[name] = browserBaseline{URL: url, Tabs: tabs}
		changed = true
	}
	if changed {
		d.putBrowserBaselines(ctx, a.Id, base)
	}
}

// exclusiveServerURL is an exclusive server's url as the agent's launch would reach it: the daemon's per-launch
// file (built from the user's Claude config) where one is written, else the agent's own CLI config, as
// actualLoadedNames counts them. The two can name different servers (different ports), and the baseline is only
// useful against the browser the agent actually drives.
func (d *Daemon) exclusiveServerURL(r store.Reader, a *v1.Agent, env map[string]string, name, mode string) string {
	claudeURL := func() string {
		if s, ok := claude.KnownMCPServersOf(env, a.Repo, a.Peer, nil)[name]; ok {
			if u, _ := s.Config["url"].(string); u != "" {
				return expandEnvVars(u, env)
			}
		}
		return ""
	}
	repoDir := a.Worktree
	if repoDir == "" {
		repoDir = a.Repo
	}
	repoURL := func() string {
		switch a.Kind {
		case opencode.Kind:
			return expandEnvVars(opencode.RepoMCPServers(repoDir)[name], env)
		case agy.Kind:
			return expandEnvVars(agy.RepoMCPServers(repoDir)[name], env)
		}
		return ""
	}
	ownURL := func() string {
		switch a.Kind {
		case opencode.Kind:
			if opencode.RepoDisabledMCPServers(repoDir)[name] {
				return "" // the repo's layer wins over the user's, switched off included
			}
			if u := expandEnvVars(opencode.RepoMCPServers(repoDir)[name], env); u != "" {
				return u
			}
			if u := expandEnvVars(opencode.UserMCPServers(env)[name], env); u != "" {
				return u
			}
		case agy.Kind:
			if u := expandEnvVars(agy.GlobalMCPServers(env)[name], env); u != "" {
				return u
			}
		}
		return repoURL()
	}
	switch a.Kind {
	case claude.Kind:
		return claudeURL()
	case opencode.Kind:
		if mode == claude.MCPInherit {
			if d.opencodeLeanOn(r) {
				return repoURL() // the isolated launch loads no user config
			}
			return ownURL()
		}
	case agy.Kind:
		if mode == claude.MCPInherit {
			return ownURL() // no file is written under `inherit`
		}
	}
	// An OpenCode or agy agent under another mode reaches the server through the per-launch file.
	if u := claudeURL(); u != "" {
		return u
	}
	return ownURL()
}

// expandEnvVars expands `${NAME}` and `${NAME:-default}` against env, as Claude's config substitution does; an
// unset name with no default stays as written (the call to that url then fails on its own).
func expandEnvVars(s string, env map[string]string) string {
	var out strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			out.WriteString(s)
			return out.String()
		}
		j := strings.Index(s[i+2:], "}")
		if j < 0 {
			out.WriteString(s)
			return out.String()
		}
		out.WriteString(s[:i])
		name, def, hasDef := strings.Cut(s[i+2:i+2+j], ":-")
		if v, ok := env[name]; ok && v != "" {
			out.WriteString(v)
		} else if hasDef {
			out.WriteString(def)
		} else if ok {
			out.WriteString(v)
		} else {
			out.WriteString(s[i : i+2+j+1])
		}
		s = s[i+2+j+1:]
	}
}

// closeAgentBrowserTabs closes the tabs an agent opened on its exclusive servers beyond their baselines, and
// forgets the baselines. Best effort and total: a failure keeps that server's baseline (a later pass may retry)
// and is logged; it never fails the retire or exit it rides on.
func (d *Daemon) closeAgentBrowserTabs(ctx context.Context, agentID string) {
	ctx = context.WithoutCancel(ctx)
	browserTabsMu.Lock()
	defer browserTabsMu.Unlock()
	r := d.store.Read(ctx)
	base := d.browserBaselines(r, agentID)
	if len(base) == 0 {
		return
	}
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	agentName := agentID
	if a, err := r.GetAgent(agentID); err == nil {
		agentName = a.Name
	}
	names := make([]string, 0, len(base))
	for n := range base {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, name := range names {
		if d.browserHeldByLiveOther(r, name, agentID) {
			// A live agent took the browser through a config this daemon cannot cut (an `inherit` launch, an
			// agy global config) while the old hold was ending: its tabs are beyond this baseline too, and
			// closing them would close the live holder's. The baseline stays; the sweep retries once that
			// agent is stopped as well.
			d.log.Info("leaving browser tabs while another live agent holds the server", "agent", agentName, "server", name)
			continue
		}
		b := base[name]
		closed, err := closeTabsBeyond(work, b)
		if err != nil {
			d.log.Warn("some browser tabs of an agent were left open", "agent", agentName, "server", name, "error", err)
			continue
		}
		delete(base, name)
		if closed > 0 {
			d.log.Info("closed an agent's browser tabs", "agent", agentName, "server", name, "closed", closed)
		}
	}
	d.putBrowserBaselines(ctx, agentID, base)
}

// browserHeldByLiveOther reports whether a live agent other than exceptID currently holds the named server it
// actually loads: named or `mcp_all`, or loaded unnamed and not cut from its MCP file (`heldUnnamed` names are
// left out). On any doubt it answers true, so a cleanup is skipped and the sweep retries it later.
func (d *Daemon) browserHeldByLiveOther(r store.Reader, name, exceptID string) bool {
	all, err := r.AllAgents()
	if err != nil {
		return true
	}
	for _, o := range all {
		if o.Id == exceptID || !hasProcess(o) {
			continue
		}
		if slices.Contains(o.Mcp, name) || everyServer(o.McpAll, o.McpConnectors) {
			return true
		}
		if !mcpAgentKind(o.Kind) {
			continue
		}
		env := d.agentEnvR(r, o, "")
		loaded, err := d.actualLoadedNames(r, o, env, nil)
		if err != nil || !slices.Contains(loaded, name) {
			if err != nil {
				return true
			}
			continue
		}
		held, err := d.heldUnnamed(r, o, env)
		if err != nil {
			return true
		}
		if held[name] == nil {
			return true
		}
	}
	return false
}

// browserTabsEvery is how often a failed tab cleanup is retried: the retire or exit that failed it ran once,
// so without this its baseline (and the lease it keeps held) would wait for the next retire, archive or boot.
const browserTabsEvery = time.Minute

func (d *Daemon) browserTabsLoop(ctx context.Context) {
	d.sweepBrowserTabs(ctx)
	d.sweepBrowseTabs(ctx)
	t := time.NewTicker(browserTabsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.sweepBrowserTabs(ctx)
			d.sweepBrowseTabs(ctx)
		}
	}
}

// sweepBrowserTabs retries the cleanup of every stopped agent whose baseline is still recorded. An agent with
// a process (or a reopen pending: hasProcess counts it) keeps its baseline untouched.
func (d *Daemon) sweepBrowserTabs(ctx context.Context) {
	r := d.store.Read(ctx)
	all, err := r.ListAgents("")
	if err != nil {
		d.log.Warn("browser tabs: list agents", "error", err)
		return
	}
	for _, a := range all {
		if hasProcess(a) {
			continue
		}
		if len(d.browserBaselines(r, a.Id)) > 0 {
			d.closeAgentBrowserTabs(ctx, a.Id)
		}
	}
}

// closeTabsBeyond closes every tab beyond the baseline whose url is not accounted for by it (first matches
// kept, so a tab opened to a baseline url is closed), highest index first. A tab at a baseline position is
// never closed for its url alone: the agent may have navigated the user's tab elsewhere, and what it replaced
// is already gone, but closing the user's page outright would only add loss.
func closeTabsBeyond(ctx context.Context, b browserBaseline) (int, error) {
	c, err := newTabClient(ctx, b.URL)
	if err != nil {
		return 0, err
	}
	defer c.end(ctx)
	tabs, err := c.list(ctx)
	if err != nil {
		return 0, err
	}
	have := map[string]int{}
	for _, u := range b.Tabs {
		have[u]++
	}
	var excess []int
	for i, u := range tabs {
		if have[u] > 0 {
			have[u]--
			continue
		}
		if i < len(b.Tabs) {
			continue // a baseline tab, navigated to a url the baseline never held
		}
		excess = append(excess, i)
	}
	closed := 0
	for i := len(excess) - 1; i >= 0; i-- {
		idx := excess[i]
		// Indexes are only stable while nothing below them changes: re-list and check this tab is still the one
		// meant, or a tab opened or closed meanwhile would shift a baseline tab into its place.
		now, err := c.list(ctx)
		if err != nil {
			return closed, err
		}
		if idx >= len(now) {
			return closed, fmt.Errorf("the tab list shrank to %d tabs while closing tab %d", len(now), idx)
		}
		if now[idx] != tabs[idx] {
			return closed, fmt.Errorf("tab %d changed while closing (%q, want %q)", idx, now[idx], tabs[idx])
		}
		if err := c.close(ctx, idx); err != nil {
			return closed, err
		}
		closed++
	}
	return closed, nil
}

func listBrowserTabs(ctx context.Context, url string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	c, err := newTabClient(ctx, url)
	if err != nil {
		return nil, err
	}
	defer c.end(ctx)
	return c.list(ctx)
}

// tabClient is one MCP session (streamable HTTP) with a shared browser server, for its `browser_tabs` tool.
type tabClient struct {
	url string
	sid string
	hc  *http.Client
}

type rpcMessage struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	ID json.RawMessage `json:"id"`
}

func newTabClient(ctx context.Context, url string) (*tabClient, error) {
	c := &tabClient{url: url, hc: &http.Client{Timeout: 3 * time.Second}}
	_, err := c.call(ctx, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "agent-mesh", "version": "0"},
		},
	}, true)
	if err != nil {
		return nil, err
	}
	// A stateless server needs no session; an acknowledgement with no id is all the handshake asks for.
	_, _ = c.call(ctx, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, false)
	return c, nil
}

func (c *tabClient) list(ctx context.Context) ([]string, error) {
	text, err := c.callTool(ctx, 2, map[string]any{"action": "list"})
	if err != nil {
		return nil, err
	}
	return parseTabList(text), nil
}

func (c *tabClient) close(ctx context.Context, index int) error {
	_, err := c.callTool(ctx, 3, map[string]any{"action": "close", "index": index})
	return err
}

// end terminates the MCP session with DELETE when the server gave this client one, so a baseline list or a
// cleanup leaves no session (and, on an `--isolated` server, no per-session browser) behind. Best effort: a
// server that refuses it is left to expire its own sessions.
func (c *tabClient) end(ctx context.Context) {
	if c.sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.url, nil)
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Session-Id", c.sid)
	if resp, err := c.hc.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

func (c *tabClient) callTool(ctx context.Context, id int, args map[string]any) (string, error) {
	res, err := c.call(ctx, map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": "browser_tabs", "arguments": args},
	}, true)
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	for _, block := range out.Content {
		if block.Type == "text" {
			if out.IsError {
				return "", errors.New(block.Text)
			}
			return block.Text, nil
		}
	}
	return "", errors.New("browser_tabs answered without text")
}

// call posts one JSON-RPC message and returns the result of the answer carrying the request's id (an SSE body
// may carry other messages first). wantID is false for a notification, whose body is ignored.
func (c *tabClient) call(ctx context.Context, msg map[string]any, wantID bool) (json.RawMessage, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.sid != "" {
		req.Header.Set("Mcp-Session-Id", c.sid)
		req.Header.Set("MCP-Protocol-Version", "2025-03-26")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.sid = sid
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s answered %s: %s", c.url, resp.Status, strings.TrimSpace(string(raw)))
	}
	if !wantID {
		return nil, nil
	}
	for _, line := range rpcLines(raw) {
		var m rpcMessage
		if json.Unmarshal(line, &m) != nil || m.ID == nil {
			continue
		}
		if m.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", m.Error.Code, m.Error.Message)
		}
		return m.Result, nil
	}
	return nil, errors.New("no answer carrying the request id")
}

// rpcLines is an MCP HTTP body's JSON messages: the body itself, or each SSE `data:` line of it.
func rpcLines(raw []byte) [][]byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '{' {
		if len(trimmed) > 0 {
			return [][]byte{trimmed}
		}
		return nil
	}
	var out [][]byte
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if line, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, []byte(line))
			}
		}
	}
	return out
}

// parseTabList reads a `browser_tabs` list text: one `- <index>: (current) [<title>](<url>)` row per tab, in
// index order. A row whose url cannot be read counts as "" (which matches only a baseline "" tab).
func parseTabList(text string) []string {
	var tabs []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		url := ""
		if i := strings.LastIndex(line, "]("); i >= 0 && strings.HasSuffix(line, ")") {
			url = line[i+2 : len(line)-1]
		}
		tabs = append(tabs, url)
	}
	return tabs
}
