package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/costweight"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	pricesAsOf   = "2026-11-26, platform.claude.com pricing"
	coldWriteMin = int64(20_000)
	costCacheTTL = time.Hour
	costTTL5m    = 5 * time.Minute
)

// priceTable maps Claude model family -> [input, w5, w1, read, output] USD per 1M tokens.
var priceOrder = []struct {
	family string
	rates  [5]float64
}{
	{"fable", [5]float64{10.0, 12.5, 20.0, 0.25, 50.0}},
	{"opus", [5]float64{4.0, 5.0, 8.0, 0.20, 20.0}},
	{"sonnet", [5]float64{2.0, 2.5, 4.0, 0.20, 10.0}},
	{"haiku", [5]float64{0.10, 0.125, 0.20, 0.01, 0.50}},
}

// haikuLongPrompt is the prompt size (input + cache writes + cache reads) above which Haiku 5.5
// bills every rate at 5x: $0.50 / $0.625 / $1 / $0.05 / $2.50 per MTok.
// (The table's Haiku row is 5.5's: only that model has the long-prompt tier.)
const haikuLongPrompt = int64(100_000)

var (
	spanRE        = regexp.MustCompile(`^(\d+)([dhm])$`)
	rootCommandRE = regexp.MustCompile(`(?m)(?:^|[;&|(]|\b(?:do|then|else|time)\b)\s*(?:timeout\s+\S+\s+)?(?:\w+=\S*\s+)*mesh (?:spawn|init|ask|approve|resume|switch|watch|start-run)\b`)
	sanitizeCwdRE = regexp.MustCompile(`[^A-Za-z0-9]`)
	reviewPRRE    = regexp.MustCompile(`^\s*Review \(read-only\) of (.+?)(?: at [0-9a-f]{7,40})?: review this pull request`)
	pullNumRE     = regexp.MustCompile(`/pull/(\d+)(?:$|[/?#])`)
)

func claudeCallCost(model string, input, w5, w1, read, output int64) float64 {
	if model == "agy" {
		return 0
	}
	ml := strings.ToLower(model)
	rates := priceOrder[1].rates // default opus
	for _, p := range priceOrder {
		if strings.Contains(ml, p.family) {
			rates = p.rates
			break
		}
	}
	if strings.Contains(ml, "fable-5-2") || strings.Contains(ml, "fable-5.2") {
		rates = [5]float64{8.0, 10.0, 16.0, 0.20, 40.0} // Fable 5.2; the table's fable row is 5.1's
	}
	if strings.Contains(ml, "sonnet-5-5") || strings.Contains(ml, "sonnet-5.5") {
		rates[3] = 0.10 // Sonnet 5.5 cache hits bill 0.05x its input price
	}
	if (strings.Contains(ml, "haiku-5-5") || strings.Contains(ml, "haiku-5.5")) && input+w5+w1+read > haikuLongPrompt {
		for i := range rates {
			rates[i] *= 5
		}
	}
	return (float64(input)*rates[0] +
		float64(w5)*rates[1] +
		float64(w1)*rates[2] +
		float64(read)*rates[3] +
		float64(output)*rates[4]) / 1e6
}

var bareGeminiRE = regexp.MustCompile(`^gemini-[0-9.]+-([a-z]+)(?:-[a-z0-9-]+)?$`)

func costModelFamily(model string) string {
	if model == "" {
		return "?"
	}
	if fam, ok := agy.ModelFamily(model); ok {
		return fam
	}
	// A conversation file names the model without an effort (`gemini-4-neon`, `gemini-3.8-flash-n`, `gemini-4-argon-trial`).
	if m := bareGeminiRE.FindStringSubmatch(model); m != nil {
		return m[1]
	}
	ml := strings.ToLower(model)
	for _, p := range priceOrder {
		if strings.Contains(ml, p.family) {
			return p.family
		}
	}
	return model
}

// ParseSince parses a window edge: relative span (`7d`, `36h`, `90m`) or ISO 8601 (local time when no offset).
func ParseSince(text string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(text)
	if m := spanRE.FindStringSubmatch(strings.ToLower(s)); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return time.Time{}, invalid("%s: invalid span", text)
		}
		var unit time.Duration
		switch m[2] {
		case "d":
			unit = 24 * time.Hour
		case "h":
			unit = time.Hour
		case "m":
			unit = time.Minute
		}
		if n < 0 || time.Duration(n) > math.MaxInt64/2/unit {
			return time.Time{}, invalid("%s: span too large", text)
		}
		return now.Add(-time.Duration(n) * unit), nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, invalid("%s: give a span back from now (7d, 36h) or ISO 8601 (2026-11-04, 2026-11-04T09:00)", text)
}

func (d *Daemon) costEnv() map[string]string {
	if testing.Testing() {
		env := map[string]string{}
		if d != nil && d.rt != nil {
			for k, v := range d.rt.cfg.Env {
				env[k] = v
			}
		}
		return env
	}
	return d.cliBaseEnv()
}

func (d *Daemon) claudeProjectsDir() string {
	env := d.costEnv()
	if dir := env["CLAUDE_CONFIG_DIR"]; dir != "" {
		return filepath.Join(dir, "projects")
	}
	home := env["HOME"]
	if home == "" && !testing.Testing() {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

func (d *Daemon) agyConversationsDir() string {
	env := d.costEnv()
	if testing.Testing() && env["AGENT_MESH_AGY_CONVERSATIONS"] == "" && env["MESH_AGY_CONVERSATIONS"] == "" && env["HOME"] == "" {
		return ""
	}
	return agy.ConversationsDir(env)
}

// agySummariesPath is agy's conversation index, where each conversation's workspace is recorded.
func (d *Daemon) agySummariesPath() string {
	env := d.costEnv()
	if testing.Testing() && env["AGENT_MESH_AGY_SUMMARIES"] == "" && env["HOME"] == "" {
		return ""
	}
	return agy.SummariesPath(env)
}

// opencodeDBPathsForCost is every OpenCode database the daemon reads cost from: the user's (or an explicit
// `OPENCODE_DB`), the user's path without that key, and the mesh's own, deduped and existing files only.
func (d *Daemon) opencodeDBPathsForCost() []string {
	env := d.costEnv()
	if testing.Testing() && env["AGENT_MESH_OPENCODE_DB"] == "" && env["MESH_OPENCODE_DB"] == "" && env[opencode.DBEnv] == "" && env["XDG_DATA_HOME"] == "" && env["HOME"] == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		if _, err := os.Stat(p); err != nil {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(opencode.DBPath(env))
	userEnv := make(map[string]string, len(env))
	for k, v := range env {
		if k != opencode.DBEnv {
			userEnv[k] = v
		}
	}
	add(opencode.DBPath(userEnv))
	add(d.paths.OpenCodeDB())
	return out
}

// copilotEnvForCost is the environment Copilot's session-state is found by, or nil under test when none is set (a test
// never reads the machine's own Copilot sessions).
func (d *Daemon) copilotEnvForCost() map[string]string {
	env := d.costEnv()
	if testing.Testing() {
		if env["COPILOT_HOME"] == "" && env["HOME"] == "" {
			return nil
		}
		return env
	}
	// A Copilot agent's own COPILOT_HOME (agentEnv passes it on) is where its sessions are written.
	if v, ok := os.LookupEnv("COPILOT_HOME"); ok && env["COPILOT_HOME"] == "" {
		env["COPILOT_HOME"] = v
	}
	return env
}

func sanitizeClaudeCwd(cwd string) string {
	return sanitizeCwdRE.ReplaceAllString(cwd, "-")
}

// ── Claude JSONL reader ──

type costCall struct {
	id     string
	t      time.Time
	model  string
	input  int64
	w5     int64
	w1     int64
	read   int64
	output int64
	usd    float64 // used for paid OpenCode calls; Claude prices via claudeCallCost
	cli    string  // "agy", "opencode" or "copilot"; empty is Claude
	// premium is a Copilot call's premium-request multiplier.
	premium float64
}

type claudeSessionInfo struct {
	entrypoint   string
	cwd          string
	doorbell     bool
	rootCommands bool
}

type rawClaudeRecord struct {
	Type       string `json:"type"`
	Timestamp  string `json:"timestamp"`
	Entrypoint string `json:"entrypoint"`
	Cwd        string `json:"cwd"`
	IsMeta     bool   `json:"isMeta"`
	RequestID  string `json:"requestId"`
	Message    *struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheCreation            *struct {
				Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
				Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
}

func extractPromptText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false
	}
	var texts []string
	for _, b := range blocks {
		if b.Type == "text" {
			texts = append(texts, b.Text)
		}
	}
	if len(texts) == 0 {
		return "", false
	}
	return strings.Join(texts, " "), true
}

// claudeRead is what was parsed of one transcript. A transcript only grows, so a reading again parses what was appended
// and no more: a long run's are hundreds of MB together, and `GetCost` is asked after every change of the run.
type claudeRead struct {
	mu       sync.Mutex
	stat     os.FileInfo
	at       int64 // parsed up to here, at a line's end
	calls    []costCall
	info     claudeSessionInfo
	seen     map[string]bool
	prompted bool
	saved    int64 // `at` when it was last put on disk (cost_reads.go)
}

var claudeReads sync.Map // path -> *claudeRead

func (d *Daemon) readClaudeCalls(path string) ([]costCall, claudeSessionInfo) {
	kept, _ := claudeReads.LoadOrStore(path, &claudeRead{})
	r := kept.(*claudeRead)
	r.mu.Lock()
	defer r.mu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		claudeReads.Delete(path)
		return nil, claudeSessionInfo{}
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, claudeSessionInfo{}
	}
	// Another file under the name, a shorter one or one rewritten in place is read from its start.
	grown := r.stat != nil && os.SameFile(r.stat, stat) &&
		(stat.Size() > r.stat.Size() || stat.Size() == r.stat.Size() && stat.ModTime().Equal(r.stat.ModTime()))
	if grown && stat.Size() == r.stat.Size() && stat.ModTime().Equal(r.stat.ModTime()) {
		return slices.Clone(r.calls), r.info
	}
	if !grown {
		first := r.stat == nil
		r.at, r.calls, r.info, r.seen, r.prompted, r.saved = 0, nil, claudeSessionInfo{}, map[string]bool{}, false, 0
		if first {
			r.load(d.paths.CostReads(), path, f)
		}
	}
	if _, err := f.Seek(r.at, io.SeekStart); err != nil {
		return nil, claudeSessionInfo{}
	}
	before := len(r.calls)
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		// A last line without its end is taken once it is whole.
		if len(line) > 0 && (err == nil || json.Valid(line)) {
			r.line(line)
			r.at += int64(len(line))
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				stat = nil // read again from the start
			}
			break
		}
	}
	r.stat = stat
	if len(r.calls) > before {
		sort.SliceStable(r.calls, func(i, j int) bool { return r.calls[i].t.Before(r.calls[j].t) })
	}
	if stat != nil {
		r.save(d.paths.CostReads(), path, f)
	}
	return slices.Clone(r.calls), r.info
}

func (r *claudeRead) line(line []byte) {
	hasUsage := bytes.Contains(line, []byte(`"usage"`)) && bytes.Contains(line, []byte(`"assistant"`))
	if hasUsage || (!r.prompted && bytes.Contains(line, []byte(`"user"`))) ||
		(r.info.entrypoint == "" && bytes.Contains(line, []byte(`"entrypoint"`))) ||
		(r.info.cwd == "" && bytes.Contains(line, []byte(`"cwd"`))) ||
		(!r.info.rootCommands && bytes.Contains(line, []byte(`"Bash"`))) {
		var rec rawClaudeRecord
		if json.Unmarshal(line, &rec) == nil {
			if r.info.entrypoint == "" && rec.Entrypoint != "" {
				r.info.entrypoint = rec.Entrypoint
			}
			if r.info.cwd == "" && rec.Cwd != "" {
				r.info.cwd = rec.Cwd
			}
			if rec.Message != nil {
				switch rec.Type {
				case "user":
					if !r.prompted && !rec.IsMeta {
						if text, ok := extractPromptText(rec.Message.Content); ok {
							r.prompted = true
							r.info.doorbell = strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "📬 [mesh]")
						}
					}
				case "assistant":
					if !r.info.rootCommands && len(rec.Message.Content) > 0 && bytes.Contains(rec.Message.Content, []byte(`"Bash"`)) {
						var blocks []struct {
							Name  string `json:"name"`
							Input struct {
								Command string `json:"command"`
							} `json:"input"`
						}
						if json.Unmarshal(rec.Message.Content, &blocks) == nil {
							for _, b := range blocks {
								if b.Name == "Bash" && rootCommandRE.MatchString(b.Input.Command) {
									r.info.rootCommands = true
									break
								}
							}
						}
					}
					if rec.Message.Usage != nil && rec.Message.Model != "<synthetic>" {
						key := rec.Message.ID
						if key == "" {
							key = rec.RequestID
						}
						t, terr := parseClaudeTimestamp(rec.Timestamp)
						if terr == nil && (key == "" || !r.seen[key]) {
							if key != "" {
								r.seen[key] = true
							}
							u := rec.Message.Usage
							var w5, w1 int64
							if u.CacheCreation != nil {
								w5 = u.CacheCreation.Ephemeral5mInputTokens
								w1 = u.CacheCreation.Ephemeral1hInputTokens
							}
							if extra := u.CacheCreationInputTokens - w5 - w1; extra > 0 {
								w1 += extra
							}
							r.calls = append(r.calls, costCall{
								id:     key,
								t:      t,
								model:  rec.Message.Model,
								input:  u.InputTokens,
								w5:     w5,
								w1:     w1,
								read:   u.CacheReadInputTokens,
								output: u.OutputTokens,
							})
						}
					}
				}
			}
		}
	}
}

// claudeFileCwd is the directory a Claude transcript ran in, read from its first line that names one: run scope probes
// a transcript before parsing it, to decide whether a child session belongs to the run.
func claudeFileCwd(path string) string {
	if cwd, ok := claudeCwds.Load(path); ok {
		return cwd.(string)
	}
	cwd := readClaudeCwd(path)
	if cwd != "" { // a transcript that names none yet is looked at again
		claudeCwds.Store(path, cwd)
	}
	return cwd
}

var claudeCwds sync.Map // path -> string: the folder a transcript began in never changes

func readClaudeCwd(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, []byte(`"cwd"`)) {
			var rec rawClaudeRecord
			if json.Unmarshal(line, &rec) == nil && rec.Cwd != "" {
				return rec.Cwd
			}
		}
		if err != nil {
			return ""
		}
	}
}

func parseClaudeTimestamp(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// ── Segment attribution ──

type phaseMark struct {
	at    time.Time
	phase string
}

type modelMark struct {
	at     time.Time
	model  string
	effort string
}

type costSegment struct {
	run         string
	name        string
	kind        string
	root        bool
	start       time.Time
	end         time.Time
	marks       []phaseMark
	tally       string // "claude", "agy", "opencode", "copilot"
	cli         string
	prs         []string
	cwds        []string
	worktree    string // the agent's own checkout: a session found inside it is its own
	repo        string // the shared main checkout: never a place of its own (every worker of a repo shares it)
	who         string
	models      []modelMark
	agentID     string
	profile     string // the plan or only phase's profile (derived)
	execProfile string // the execution phase's profile (derived)
}

type reviewTaskRecord struct {
	at   time.Time
	pr   string
	who  string
	kind string
}

type verdictRecord struct {
	at      time.Time
	verdict *v1.Verdict
}

// authorRound is a review ask joined to the agent that wrote the PR: the rounds and verdicts per author tier.
type authorRound struct {
	at       time.Time
	pr       string
	author   *v1.Agent
	round    bool // a round of the PR's (a relay's step is not one)
	verdicts []verdictRecord
}

type runWindow struct {
	start    time.Time
	end      time.Time
	stopped  bool
	rootName string
	cwds     []string
	resets   []time.Time
	reviews  []reviewTaskRecord
	verdicts []verdictRecord
	authored []authorRound
	// askerVerdicts are the verdicts on askers' answers to plain questions (kind question asks), kept apart from a review's.
	askerVerdicts []verdictRecord
	// outcomes are the review outcome lines of the workers' `done` reports (reviewFooter).
	outcomes []outcomeRecord
}

// outcomeRecord is one PR's outcome line in a worker's `done`.
type outcomeRecord struct {
	at   time.Time
	key  string // the worker and the PR: the newest of a key counts
	line string
}

// outcomeLines reads the outcome lines reviewFooter added to a `done` body.
func outcomeLines(m *v1.Message, at time.Time) (out []outcomeRecord) {
	for _, ln := range strings.Split(m.Body, "\n") {
		rest, ok := strings.CutPrefix(ln, "[mesh reviews] PR #")
		if !ok {
			continue
		}
		pr, said, ok := strings.Cut(rest, ": ")
		if ok && (strings.HasPrefix(said, "SETTLED") || strings.HasPrefix(said, "NEEDS YOU")) {
			// A copy: the record is kept (costEvents), and a part of the body would keep all of it.
			out = append(out, outcomeRecord{at: at, key: m.From.GetId() + " " + pr, line: strings.Clone(said)})
		}
	}
	return out
}

// outcomeSummary counts the newest outcome line of each worker and PR; nil with none.
func outcomeSummary(records []outcomeRecord) *v1.ReviewOutcomeSummary {
	newest := map[string]outcomeRecord{}
	for _, rec := range records {
		if had, ok := newest[rec.key]; !ok || rec.at.After(had.at) {
			newest[rec.key] = rec
		}
	}
	if len(newest) == 0 {
		return nil
	}
	out := &v1.ReviewOutcomeSummary{}
	for _, rec := range newest {
		if strings.HasPrefix(rec.line, "SETTLED") {
			out.Settled++
			continue
		}
		out.NeedsYou++
		if strings.Contains(rec.line, "declined by the author") {
			out.DeclinedBlocking++
		}
		if strings.Contains(rec.line, noRoundWord) {
			out.NoRound++
		}
	}
	return out
}

func phaseLabel(p v1.AgentPhase) string {
	switch p {
	case v1.AgentPhase_AGENT_PHASE_PLANNING:
		return "plan"
	case v1.AgentPhase_AGENT_PHASE_EXECUTING:
		return "exec"
	default:
		return ""
	}
}

func costKind(a *v1.Agent, isReviewer bool) string {
	var base string
	switch {
	case a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
		base = "root"
	case a.Peer:
		base = "peer"
	case a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || isReviewer:
		base = "reviewer"
	case a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER:
		base = "researcher"
	case a.Role == v1.AgentRole_AGENT_ROLE_ASKER:
		base = "asker"
	default:
		base = "worker"
	}
	switch a.Kind {
	case agy.Kind:
		return "agy " + base
	case opencode.Kind:
		return "opencode " + base
	case copilot.Kind:
		return "copilot " + base
	default:
		return base
	}
}

func reviewPRKey(repo, prURL string, prNum int32) string {
	num := prNum
	if num == 0 && prURL != "" {
		if m := pullNumRE.FindStringSubmatch(prURL); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				num = int32Clamped(n)
			}
		}
	}
	repoName := filepath.Base(repo)
	if repoName != "" && repoName != "." && num > 0 {
		return fmt.Sprintf("%s#%d", repoName, num)
	}
	if prURL != "" {
		return prURL
	}
	if num > 0 {
		return fmt.Sprintf("#%d", num)
	}
	return ""
}

func reviewTaskPRFromBody(repo, body string) string {
	trimmed := strings.TrimSpace(body)
	m := reviewPRRE.FindStringSubmatch(trimmed)
	if m == nil {
		return ""
	}
	ref := m[1]
	if n, err := strconv.Atoi(ref); err == nil && n > 0 {
		return reviewPRKey(repo, "", int32Clamped(n))
	}
	if pm := pullNumRE.FindStringSubmatch(ref); pm != nil {
		if n, err := strconv.Atoi(pm[1]); err == nil {
			// Extract repo name from URL `/owner/repo/pull/N` if repo empty.
			r := repo
			if r == "" {
				parts := strings.Split(strings.TrimPrefix(ref, "https://"), "/")
				for i := 0; i+2 < len(parts); i++ {
					if parts[i+1] == "pull" {
						r = parts[i]
						break
					}
				}
			}
			return reviewPRKey(r, ref, int32Clamped(n))
		}
	}
	return ref
}

func cliCostTally(kind string) (tally string, ok bool) {
	switch kind {
	case "", "claude":
		return "claude", true
	case agy.Kind:
		return "agy", true
	case opencode.Kind:
		return "opencode", true
	case copilot.Kind:
		return "copilot", true
	default:
		return "", false
	}
}

func (d *Daemon) buildCostSegments(r store.Reader) (map[string][]*costSegment, map[string]*runWindow, error) {
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil, nil, err
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil, nil, err
	}
	events, err := d.costEvents.read(d.store, r)
	if err != nil {
		return nil, nil, err
	}
	asks, err := r.RunAsks("")
	if err != nil {
		return nil, nil, err
	}

	byID := make(map[string]*v1.Agent, len(agents))
	agentsByRun := map[string][]*v1.Agent{}
	for _, a := range agents {
		byID[a.Id] = a
		agentsByRun[a.RunId] = append(agentsByRun[a.RunId], a)
	}

	oneAgent := func(id string) string {
		cur := id
		for steps := 0; steps <= len(byID); steps++ {
			a := byID[cur]
			if a == nil || a.ResumedFromAgentId == "" || a.ResumedFromAgentId == cur {
				break
			}
			cur = a.ResumedFromAgentId
		}
		if a := byID[cur]; a != nil && a.SessionId != "" {
			return a.SessionId
		}
		return cur
	}

	asksByRun := map[string][]*v1.Ask{}
	for _, ask := range asks {
		asksByRun[ask.RunId] = append(asksByRun[ask.RunId], ask)
	}

	segments := map[string][]*costSegment{}
	windows := map[string]*runWindow{}

	for _, run := range runs {
		runEvents := events[run.Id]
		runAgents := agentsByRun[run.Id]
		runAsks := asksByRun[run.Id]

		start := run.CreatedAt.AsTime()
		lastEv := start
		if runEvents.last.After(lastEv) {
			lastEv = runEvents.last
		}

		var rootAgent *v1.Agent
		for _, a := range runAgents {
			if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
				rootAgent = a
				break
			}
		}
		var rootName string
		var rootCwds []string
		if rootAgent != nil {
			rootName = rootAgent.Name
			if rootAgent.Worktree != "" {
				rootCwds = append(rootCwds, rootAgent.Worktree)
			}
			if rootAgent.Repo != "" && rootAgent.Repo != rootAgent.Worktree {
				rootCwds = append(rootCwds, rootAgent.Repo)
			}
		}

		winEnd := runEvents.stop
		stopped := !winEnd.IsZero()
		if !stopped {
			winEnd = lastEv.Add(costCacheTTL)
		}

		// Collect review tasks and verdicts from Asks, plus manual `Review (read-only)` tasks from MessageSent.
		var reviews []reviewTaskRecord
		var verdicts []verdictRecord
		var askerVerdicts []verdictRecord
		var authored []authorRound
		var owners map[string]*v1.Agent
		ownersOf := func() map[string]*v1.Agent {
			if owners == nil {
				owners = prOwners(r, runAgents)
			}
			return owners
		}
		agentPRs := map[string]map[string]bool{}
		askReviewByAgent := map[string]bool{}

		for _, ask := range runAsks {
			if ask.Kind == v1.AskKind_ASK_KIND_QUESTION || ask.Kind == v1.AskKind_ASK_KIND_RESEARCH {
				for _, v := range ask.Verdicts {
					vat := ask.CreatedAt.AsTime()
					if v.At != nil {
						vat = v.At.AsTime()
					}
					askerVerdicts = append(askerVerdicts, verdictRecord{at: vat, verdict: v})
				}
				continue
			}
			if ask.Kind != v1.AskKind_ASK_KIND_REVIEW {
				continue
			}
			pk := reviewPRKey(ask.Repo, ask.Pr, ask.PrNumber)
			askAt := ask.CreatedAt.AsTime()
			for _, mem := range ask.Members {
				if mem.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED || mem.AgentId == "" {
					continue
				}
				askReviewByAgent[mem.AgentId] = true
				if pk != "" {
					if agentPRs[mem.AgentId] == nil {
						agentPRs[mem.AgentId] = map[string]bool{}
					}
					agentPRs[mem.AgentId][pk] = true
					reviews = append(reviews, reviewTaskRecord{
						at:   askAt,
						pr:   pk,
						who:  oneAgent(mem.AgentId),
						kind: mem.Kind,
					})
				}
			}
			var askVerdicts []verdictRecord
			for _, v := range ask.Verdicts {
				vat := askAt
				if v.At != nil {
					vat = v.At.AsTime()
				}
				verdicts = append(verdicts, verdictRecord{at: vat, verdict: v})
				askVerdicts = append(askVerdicts, verdictRecord{at: vat, verdict: v})
			}
			if !ask.Security && pk != "" {
				if author := authorAsRan(askAuthor(byID, ownersOf, ask), ask.Author); author != nil {
					authored = append(authored, authorRound{at: askAt, pr: pk, author: author, round: ask.RelayStep == 0, verdicts: askVerdicts})
				}
			}
		}

		for _, m := range runEvents.tasks {
			to := byID[m.ToId]
			if to == nil || askReviewByAgent[to.Id] {
				continue
			}
			if pk := reviewTaskPRFromBody(to.Repo, m.Body); pk != "" {
				if agentPRs[to.Id] == nil {
					agentPRs[to.Id] = map[string]bool{}
				}
				agentPRs[to.Id][pk] = true
				reviews = append(reviews, reviewTaskRecord{
					at:   m.CreatedAt.AsTime(),
					pr:   pk,
					who:  oneAgent(to.Id),
					kind: orClaude(to.Kind),
				})
			}
		}

		w := &runWindow{
			start:         start,
			end:           winEnd,
			stopped:       stopped,
			rootName:      rootName,
			cwds:          rootCwds,
			resets:        runEvents.resets,
			reviews:       reviews,
			verdicts:      verdicts,
			authored:      authored,
			askerVerdicts: askerVerdicts,
			outcomes:      runEvents.outcomes,
		}
		windows[run.Id] = w

		for _, a := range runAgents {
			tallyName, ok := cliCostTally(a.Kind)
			if !ok {
				continue
			}
			isRoot := a.Role == v1.AgentRole_AGENT_ROLE_ROOT
			evs := runEvents.agents[a.Id]

			sessSet := map[string]bool{}
			var sessions []string
			addSess := func(s string) {
				if s != "" && !sessSet[s] {
					sessSet[s] = true
					sessions = append(sessions, s)
				}
			}
			addSess(a.SessionId)

			segStart := start
			if !isRoot && a.CreatedAt != nil {
				segStart = a.CreatedAt.AsTime()
			}

			var initialModel, initialEffort string
			var marks []phaseMark
			var models []modelMark
			var firstPhaseFrom string
			hasPhaseChange := false

			for _, ev := range evs {
				et := ev.Time.AsTime()
				switch p := ev.Payload.(type) {
				case *v1.Event_AgentSpawned:
					if !isRoot && et.Before(segStart) {
						segStart = et
					}
					if p.AgentSpawned.Agent != nil {
						if initialModel == "" {
							initialModel, initialEffort = p.AgentSpawned.Agent.Model, p.AgentSpawned.Agent.Effort
						}
						addSess(p.AgentSpawned.Agent.SessionId)
					}
				case *v1.Event_AgentReopened:
					addSess(p.AgentReopened.SessionId)
					if ro := p.AgentReopened.Reopen; ro != nil && (ro.Model != "" || ro.Effort != "") {
						// A reopen that changes only the effort has no model: the one before it stays (forward-filled below).
						models = append(models, modelMark{at: et, model: ro.Model, effort: ro.Effort})
					}
				case *v1.Event_AgentPhaseChanged:
					if !hasPhaseChange {
						firstPhaseFrom = phaseLabel(p.AgentPhaseChanged.From)
						hasPhaseChange = true
					}
					marks = append(marks, phaseMark{at: et, phase: phaseLabel(p.AgentPhaseChanged.To)})
				}
			}

			if initialModel == "" {
				initialModel, initialEffort = a.Model, a.Effort
			}
			if initialModel != "" {
				models = append([]modelMark{{at: time.Time{}, model: initialModel, effort: initialEffort}}, models...)
			}
			for i := 1; i < len(models); i++ { // a reopen that names only one of them keeps the other
				if models[i].model == "" {
					models[i].model = models[i-1].model
				}
				if models[i].effort == "" {
					models[i].effort = models[i-1].effort
				}
			}

			var phaseMarksOut []phaseMark
			if !isRoot {
				firstPhase := phaseLabel(a.Phase)
				if hasPhaseChange {
					firstPhase = firstPhaseFrom
				}
				phaseMarksOut = append([]phaseMark{{at: segStart, phase: firstPhase}}, marks...)
				sort.SliceStable(phaseMarksOut, func(i, j int) bool {
					return phaseMarksOut[i].at.Before(phaseMarksOut[j].at)
				})
			}

			var cwds []string
			if a.Worktree != "" {
				cwds = append(cwds, a.Worktree)
			}
			if a.Repo != "" && a.Repo != a.Worktree {
				cwds = append(cwds, a.Repo)
			}

			prs := sortedKeys(agentPRs[a.Id])
			isRev := a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || len(prs) > 0
			kindLabel := costKind(a, isRev)

			seg := &costSegment{
				run:         run.Id,
				name:        a.Name,
				kind:        kindLabel,
				root:        isRoot,
				start:       segStart,
				end:         winEnd,
				marks:       phaseMarksOut,
				tally:       tallyName,
				cli:         orClaude(a.Kind),
				prs:         prs,
				cwds:        cwds,
				worktree:    a.Worktree,
				repo:        a.Repo,
				who:         oneAgent(a.Id),
				models:      models,
				agentID:     a.Id,
				profile:     agentProfile(a, v1.AgentPhase_AGENT_PHASE_PLANNING),
				execProfile: agentProfile(a, v1.AgentPhase_AGENT_PHASE_EXECUTING),
			}
			for _, s := range sessions {
				segments[s] = append(segments[s], seg)
			}
		}
	}

	// Unstopped runs end at CACHE_TTL after their last event, or where the next run in the same root cwd starts.
	for _, w := range windows {
		if w.stopped {
			continue
		}
		for _, other := range windows {
			if sharesCwd(w.cwds, other.cwds) && other.start.After(w.start) && other.start.Before(w.end) {
				w.end = other.start
			}
		}
	}
	for _, segs := range segments {
		for _, seg := range segs {
			if w := windows[seg.run]; w != nil {
				seg.end = w.end
			}
		}
	}
	return segments, windows, nil
}

func sharesCwd(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x != "" && x == y {
				return true
			}
		}
	}
	return false
}

func segmentAt(segs []*costSegment, t time.Time) *costSegment {
	for _, s := range segs {
		if s.root && !t.Before(s.start) && (s.end.IsZero() || !t.After(s.end)) {
			return s
		}
	}
	var workers []*costSegment
	for _, s := range segs {
		if !s.root {
			workers = append(workers, s)
		}
	}
	sort.SliceStable(workers, func(i, j int) bool { return workers[i].start.Before(workers[j].start) })
	var chosen *costSegment
	for _, s := range workers {
		if !s.start.After(t) {
			chosen = s
		} else if chosen == nil {
			return nil
		} else if !chosen.end.IsZero() && t.After(chosen.end) {
			return s
		} else {
			break
		}
	}
	return chosen
}

// unattributedKind is the kind `mesh cost` shows for spend that belongs to a run but to no agent it can name: a CLI
// session a worker started that no record ties to it, found only by running in the run's own folder.
const unattributedKind = "unattributed"

// costPlace is one directory that says which agent a session belongs to: its worktree, its temp dir, its state folder,
// or its attachments folder, with the agent's segments (one key, one run).
type costPlace struct {
	dir  string // clean, and ended by a separator: there are thousands, and each unregistered session is held against all
	segs []*costSegment
}

// costIndex attributes a session the daemon never registered (a worker's own `opencode run` child, a `claude -p` it
// started): the session that started it, else the agent whose own directory it ran in, else the run's folder.
type costIndex struct {
	segments  map[string][]*costSegment // registered session -> its agents' segments
	places    []costPlace               // an agent's own directories
	parents   map[string]string         // OpenCode session -> the session that started it
	runs      map[string]bool           // known run ids: a folder names a run only when it is one
	runsDir   string
	worktrees string
}

// newCostIndex builds the resolution index once per report, from the segments of every run (an agent with no session
// on record is absent, as it can have no registered session either).
func (d *Daemon) newCostIndex(segments map[string][]*costSegment, windows map[string]*runWindow) *costIndex {
	ix := &costIndex{
		segments:  segments,
		parents:   map[string]string{},
		runs:      make(map[string]bool, len(windows)),
		runsDir:   d.paths.Runs(),
		worktrees: d.worktrees(),
	}
	for id := range windows {
		ix.runs[id] = true
	}
	byAgent := map[string][]*costSegment{}
	for _, segs := range segments {
		for _, seg := range segs {
			if seg.agentID != "" {
				byAgent[seg.agentID] = append(byAgent[seg.agentID], seg)
			}
		}
	}
	// The agent's directories are the same across its segments; its segments travel with each place so a call takes
	// the one of its own time, as the parent chain does.
	for id, segs := range byAgent {
		first := segs[0]
		if first.worktree != "" && (first.repo == "" || !sameDir(first.worktree, first.repo)) {
			ix.places = append(ix.places, costPlace{dir: placeDir(first.worktree), segs: segs})
		}
		ix.places = append(ix.places,
			costPlace{dir: placeDir(d.paths.AgentTemp(id)), segs: segs},
			costPlace{dir: placeDir(d.paths.Agent(id)), segs: segs},
			costPlace{dir: placeDir(filepath.Join(d.paths.RunDir(first.run), "attachments", id)), segs: segs},
		)
	}
	return ix
}

// addOpenCodeMetas records the parent links of an OpenCode session: a `task` child names the session that started it.
func (ix *costIndex) addOpenCodeMetas(metas []opencode.SessionMeta) {
	for _, m := range metas {
		if m.ID != "" && m.ParentID != "" {
			ix.parents[m.ID] = m.ParentID
		}
	}
}

// ancestor walks an OpenCode session's parent chain (at most 8 hops) to the first session the daemon registered.
func (ix *costIndex) ancestor(session string, t time.Time) *costSegment {
	cur := session
	for hops := 0; hops < 8; hops++ {
		cur = ix.parents[cur]
		if cur == "" {
			return nil
		}
		if segs := ix.segments[cur]; len(segs) > 0 {
			return segmentForOpaque(segs, t)
		}
	}
	return nil
}

// segmentForOpaque is the agent's segment at a call's time, else its segment with the latest end: a child can spend
// before its parent's first recorded call, and the agent's own place still decides whose spend it is.
func segmentForOpaque(segs []*costSegment, t time.Time) *costSegment {
	if seg := segmentAt(segs, t); seg != nil {
		return seg
	}
	var latest *costSegment
	for _, seg := range segs {
		if latest == nil || seg.end.After(latest.end) {
			latest = seg
		}
	}
	return latest
}

// placeDir is a directory as costPlace holds it, "" for none.
func placeDir(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir) + string(filepath.Separator)
}

// placeOpaque places a session the daemon never registered. Rule 2 is the OpenCode parent chain; rule 3 an agent's own
// directory (its worktree, temp or state folder, or its attachments); rule 4 a run's folder, which names the run but
// no agent: in a run-scoped report the run's worktrees count too, in a window only the run folder does.
func (ix *costIndex) placeOpaque(session string, cwds []string, t time.Time, runID string) (*costSegment, string) {
	if seg := ix.ancestor(session, t); seg != nil {
		return seg, ""
	}
	for _, cwd := range cwds {
		if cwd == "" {
			continue
		}
		dir := placeDir(cwd)
		for _, pl := range ix.places {
			if pl.dir != "" && strings.HasPrefix(dir, pl.dir) {
				return segmentForOpaque(pl.segs, t), ""
			}
		}
	}
	for _, cwd := range cwds {
		if cwd == "" {
			continue
		}
		if run := ix.runUnder(cwd, ix.runsDir); run != "" {
			return nil, run
		}
		if runID != "" {
			if run := ix.runUnder(cwd, ix.worktrees); run != "" {
				return nil, run
			}
		}
	}
	return nil, ""
}

// includeRun reports whether a session found only in a CLI's metadata belongs in a run-scoped report: it places to an
// agent of this run, or to this run's own folder. Anything else is another run's or the person's own work.
func (ix *costIndex) includeRun(session string, cwds []string, runID string, t time.Time) bool {
	seg, unattr := ix.placeOpaque(session, cwds, t, runID)
	if seg != nil {
		return seg.run == runID
	}
	return unattr == runID
}

// runUnder is the known run a directory names, below root: `root/<run>/...` or root/<run> itself.
func (ix *costIndex) runUnder(cwd, root string) string {
	if root == "" {
		return ""
	}
	c, r := filepath.Clean(cwd), filepath.Clean(root)
	var name string
	switch {
	case filepath.Dir(c) == r:
		name = filepath.Base(c)
	case within(c, r):
		name = strings.TrimPrefix(c, r+string(filepath.Separator))
		if i := strings.IndexRune(name, filepath.Separator); i >= 0 {
			name = name[:i]
		}
	default:
		return ""
	}
	if name != "" && ix.runs[name] {
		return name
	}
	return ""
}

func rootFallback(windows map[string]*runWindow, cwd string, t time.Time) *costSegment {
	if cwd == "" {
		return nil
	}
	ids := make([]string, 0, len(windows))
	for id := range windows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		w := windows[id]
		match := false
		for _, c := range w.cwds {
			if c == cwd {
				match = true
				break
			}
		}
		if match && !t.Before(w.start) && (w.end.IsZero() || !t.After(w.end)) {
			return &costSegment{run: id, name: w.rootName, kind: "root", root: true}
		}
	}
	return nil
}

func phaseAt(marks []phaseMark, t time.Time) string {
	phase := ""
	for _, m := range marks {
		if !m.at.After(t) {
			phase = m.phase
		}
	}
	return phase
}

// modelEffortAt is the model and the effort the agent ran at when a call was made: the latest mark at or before it
// (the first when none is).
func modelEffortAt(seg *costSegment, t time.Time) (model, effort string) {
	for _, m := range seg.models {
		if !m.at.After(t) || model == "" {
			model, effort = m.model, m.effort
		}
	}
	return model, effort
}

// ── Tally ──

type tallyBucket struct {
	kind        string
	sessions    map[string]bool
	calls       int64
	input       int64
	w5          int64
	w1          int64
	read        int64
	output      int64
	cw5         int64 // Claude's cache writes by TTL: the 5m share is theirs alone (OpenCode's sit in w5 with no TTL)
	cw1         int64
	usd         float64
	providerUSD float64
	premium     float64 // Copilot's premium requests: the sum of its calls' multipliers
	ctx         int64
	plan        float64
	exec        float64
	cold        int64
	coldUSD     float64
	subUSD      float64
	firsts      []int64
}

func newBucket(kind string) *tallyBucket {
	return &tallyBucket{kind: kind, sessions: map[string]bool{}}
}

type agentKey struct{ run, name string }
type modelPhaseKey struct{ model, phase, effort string }
type profilePhaseKey struct{ profile, phase string }
type agentProfilePair struct{ profile, execProfile string }

type costTally struct {
	agents        map[agentKey]*tallyBucket
	kinds         map[string]*tallyBucket
	models        map[modelPhaseKey]*tallyBucket
	profiles      map[profilePhaseKey]*tallyBucket
	profileAgents map[profilePhaseKey]map[agentKey]bool
	agentProfiles map[agentKey]agentProfilePair
	clis          map[string]*tallyBucket
	plans         map[planRoleKey]int64 // tokens by subscription and role (cost_plans.go)
	priced        bool
	work          *workTally                         // tasks and a root's wakes (cost_work.go), shared by the two tallies
	goBare        map[string]bool                    // bare ids of the Go models a run ran: their calls are provider-priced
	goPrice       func(model string) (goPrice, bool) // the OpenCode listing's price for a Go model
}

func newCostTally(priced bool) *costTally {
	return &costTally{
		agents:        map[agentKey]*tallyBucket{},
		kinds:         map[string]*tallyBucket{},
		models:        map[modelPhaseKey]*tallyBucket{},
		profiles:      map[profilePhaseKey]*tallyBucket{},
		profileAgents: map[profilePhaseKey]map[agentKey]bool{},
		agentProfiles: map[agentKey]agentProfilePair{},
		clis:          map[string]*tallyBucket{},
		plans:         map[planRoleKey]int64{},
		goBare:        map[string]bool{},
		priced:        priced,
	}
}

// learnGo records the Go models the run's agents ran, from their recorded models: a Claude worker on one writes
// bare Go model ids into its transcript, which would otherwise be priced at Claude's Opus rates.
func (ct *costTally) learnGo(segments map[string][]*costSegment) {
	for _, segs := range segments {
		for _, seg := range segs {
			for _, m := range seg.models {
				if goModel(seg.cli, m.model) { // the CLI, not seg.kind (a label such as "worker")
					ct.goBare[bareGoModel(m.model)] = true
				}
			}
		}
	}
}

func (ct *costTally) add(session string, call costCall, kind string, ag agentKey, phase string, sub, cold, first bool, overrideModel, effort, profile, execProfile string) (apiUSD float64) {
	modelName := overrideModel
	if modelName == "" {
		modelName = call.model
	}
	if call.cli == "" && goModel(claude.Kind, modelName) { // kind is a label ("worker"), not the CLI
		modelName = bareGoModel(modelName) // a Claude worker on Go reports the bare id
	}
	usd := call.usd
	var providerUSD float64
	if call.cli == "" && ct.goBare[bareGoModel(modelName)] && ct.goPrice != nil {
		// A Claude worker on a Go model is billed by OpenCode, not Anthropic: it is priced from the Go listing into
		// provider_usd, never Claude's Opus rates, and kept out of Claude's dollars.
		if p, ok := ct.goPrice(opencodeGoPrefix + bareGoModel(modelName)); ok {
			cacheRead := p.cacheRead
			if !p.hasCache {
				// A listing with no cache prices prices cached tokens as input rather than at 0.
				cacheRead = p.in
			}
			providerUSD = (float64(call.input+call.w5+call.w1)*p.in +
				float64(call.read)*cacheRead + float64(call.output)*p.out) / 1e6
		}
		usd = 0
	} else if ct.priced {
		usd = claudeCallCost(call.model, call.input, call.w5, call.w1, call.read, call.output)
	}
	ct.plans[planRoleKey{costPlanOf(call.cli, modelName, ct.goBare), workKindOf(roleOf(kind), phase)}] += tokenTotal(call.input, call.w1, call.w5, call.output)
	kindKey := kind
	if sub {
		kindKey += " subagents"
	}
	kb := ct.kinds[kindKey]
	if kb == nil {
		kb = newBucket(kindKey)
		ct.kinds[kindKey] = kb
	}
	mp := modelPhaseKey{model: costModelFamily(modelName), phase: phase, effort: effort}
	mb := ct.models[mp]
	if mb == nil {
		mb = newBucket("")
		ct.models[mp] = mb
	}
	ab := ct.agents[ag]
	if ab == nil {
		ab = newBucket(kind)
		ct.agents[ag] = ab
	}
	cli := call.cli
	if cli == "" {
		cli = "claude"
	}
	cb := ct.clis[cli]
	if cb == nil {
		cb = newBucket(cli)
		ct.clis[cli] = cb
	}
	if _, ok := ct.agentProfiles[ag]; !ok {
		ct.agentProfiles[ag] = agentProfilePair{profile, execProfile}
	}
	if phase == "exec" && execProfile != "" {
		profile = execProfile
	}
	var pb *tallyBucket
	if profile != "" {
		pp := profilePhaseKey{profile: profile, phase: phase}
		pb = ct.profiles[pp]
		if pb == nil {
			pb = newBucket("")
			ct.profiles[pp] = pb
			ct.profileAgents[pp] = map[agentKey]bool{}
		}
		ct.profileAgents[pp][ag] = true
	}
	targets := []*tallyBucket{kb, mb, cb}
	if pb != nil {
		targets = append(targets, pb)
	}
	if sub {
		ab.subUSD += usd
		ab.providerUSD += providerUSD
		ab.premium += call.premium
		// The subagent's tokens are the agent's work: they count in its total, so agent rows add up to total_tokens.
		// Its calls, context and cold flags stay out of the agent's row, as its dollars do (sub $).
		ab.input += call.input
		ab.w5 += call.w5
		ab.w1 += call.w1
		ab.read += call.read
		ab.output += call.output
	} else {
		targets = append(targets, ab)
	}
	ctx := call.input + call.w5 + call.w1 + call.read
	for _, b := range targets {
		b.sessions[session] = true
		b.calls++
		b.usd += usd
		b.providerUSD += providerUSD
		b.premium += call.premium
		b.ctx += ctx
		b.input += call.input
		b.w5 += call.w5
		b.w1 += call.w1
		b.read += call.read
		b.output += call.output
		if call.cli == "" {
			b.cw5 += call.w5
			b.cw1 += call.w1
		}
		if phase == "plan" {
			b.plan += usd
		} else if phase == "exec" {
			b.exec += usd
		}
		if cold {
			b.cold++
			b.coldUSD += usd
		}
		if first {
			b.firsts = append(b.firsts, ctx)
		}
	}
	if ct.priced {
		return usd // the API-equivalent; the other tally's dollars are what a provider billed
	}
	return 0
}

type placedCall struct {
	kind        string
	agent       agentKey
	phase       string
	model       string
	effort      string
	profile     string
	execProfile string
	seg         *costSegment // nil outside any run
}

// placedIn places a call in one of an agent's segments: the model the call itself names, the agent's recorded one where
// the call names none (fillModel: a Claude record always names its own), and the agent's effort unless the call ran
// another model family than the one recorded.
func placedIn(seg *costSegment, c costCall, fillModel bool) *placedCall {
	segModel, effort := modelEffortAt(seg, c.t)
	m := c.model
	if m == "" {
		if fillModel {
			m = segModel
		}
	} else if segModel != "" && costModelFamily(m) != costModelFamily(segModel) {
		effort = "" // the conversation ran another model than the one recorded: its effort is not known
	}
	return &placedCall{
		seg:         seg,
		kind:        seg.kind,
		agent:       agentKey{run: seg.run, name: seg.name},
		phase:       phaseAt(seg.marks, c.t),
		profile:     seg.profile,
		execProfile: seg.execProfile,
		model:       m,
		effort:      effort,
	}
}

// placeUnregistered places a call of a session the daemon never registered (a worker's own child CLI session) through
// the index: an agent's segment (by parent chain or its own directory), the run a folder names (`unattributed`), or
// nothing known (ok false: the report's usual label for that CLI decides).
func (ix *costIndex) placeUnregistered(session string, cwds []string, c costCall, runID string, fillModel bool) (*placedCall, bool) {
	seg, unattr := ix.placeOpaque(session, cwds, c.t, runID)
	if seg != nil {
		if runID != "" && seg.run != runID {
			return nil, true
		}
		return placedIn(seg, c, fillModel), true
	}
	if unattr != "" {
		if runID != "" && unattr != runID {
			return nil, true
		}
		return &placedCall{kind: unattributedKind, agent: agentKey{run: unattr, name: unattributedKind}}, true
	}
	return nil, false
}

func tallySession(ct *costTally, session string, calls []costCall, sub bool, place func(costCall) *placedCall, since, until time.Time, seen map[string]bool) {
	ttl := costCacheTTL
	var last time.Time
	for i, call := range calls {
		// A cold resume is a Claude cache story (its TTLs); agy and OpenCode writes never count as one.
		cold := call.cli == "" && !sub && !last.IsZero() && call.t.Sub(last) > ttl && (call.w5+call.w1) >= coldWriteMin
		last = call.t
		if call.w1 > 0 || call.w5 > 0 {
			if call.w1 > 0 {
				ttl = costCacheTTL
			} else {
				ttl = costTTL5m
			}
		}
		if call.id != "" {
			if seen[call.id] {
				continue
			}
			seen[call.id] = true
		}
		if !since.IsZero() && call.t.Before(since) {
			continue
		}
		if !until.IsZero() && !call.t.Before(until) {
			continue
		}
		if p := place(call); p != nil {
			usd := ct.add(session, call, p.kind, p.agent, p.phase, sub, cold, i == 0 && !sub, p.model, p.effort, p.profile, p.execProfile)
			if ct.work != nil && p.seg != nil {
				ct.work.add(p.seg, call.t, tokenTotal(call.input, call.w1, call.w5, call.output), usd)
			}
		}
	}
}

// ── File discovery & GetCost ──

func claudeSessionFiles(projectsDir, session string, cwds []string) []string {
	if projectsDir == "" || session == "" {
		return nil
	}
	for _, cwd := range cwds {
		if cwd == "" {
			continue
		}
		p := filepath.Join(projectsDir, sanitizeClaudeCwd(cwd), session+".jsonl")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return []string{p}
		}
	}
	matches, _ := filepath.Glob(filepath.Join(projectsDir, "*", session+".jsonl"))
	sort.Strings(matches)
	if len(matches) > 0 {
		return matches[:1]
	}
	return nil
}

func recentFiles(paths []string, since time.Time) []string {
	var out []string
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		if since.IsZero() || !st.ModTime().Before(since) {
			out = append(out, p)
		}
	}
	return out
}

func subagentFiles(sessionJSONL string) []string {
	base := strings.TrimSuffix(sessionJSONL, filepath.Ext(sessionJSONL))
	matches, _ := filepath.Glob(filepath.Join(base, "subagents", "*.jsonl"))
	sort.Strings(matches)
	return matches
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

func withinWindow(t, since, until time.Time) bool {
	if !since.IsZero() && t.Before(since) {
		return false
	}
	if !until.IsZero() && !t.Before(until) {
		return false
	}
	return true
}

// prOwners maps each PR (by `store.PRKey`) of a run's workers to the worker that owns it; when a resumed or follow-up
// worker holds the same PR too, the latest created one wins, so a PR's rounds land on one author.
func prOwners(r store.Reader, runAgents []*v1.Agent) map[string]*v1.Agent {
	owners := map[string]*v1.Agent{}
	for _, a := range runAgents {
		if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.Peer {
			continue
		}
		prs, err := r.AgentPRs(a.Id)
		if err != nil {
			continue
		}
		for _, p := range prs {
			k := store.PRKey(p.Url)
			if cur := owners[k]; cur == nil || a.CreatedAt.AsTime().After(cur.CreatedAt.AsTime()) {
				owners[k] = a
			}
		}
	}
	return owners
}

// askAuthor is the worker that wrote the PR a review ask is about: the one that asked its round, or, for a round the
// root asked (a relay, `review.by` root), the worker of the run that owns the PR (`owners`, built once per run, on first
// use). nil when none is known.
func askAuthor(byID map[string]*v1.Agent, owners func() map[string]*v1.Agent, ask *v1.Ask) *v1.Agent {
	if c := byID[ask.CallerId]; c != nil && c.Role == v1.AgentRole_AGENT_ROLE_WORKER {
		return c
	}
	if ask.Pr == "" {
		return nil
	}
	return owners()[store.PRKey(ask.Pr)]
}

// GetCost computes spend per agent, kind, model, phase, reviews, and verdicts for one run or a time window.
func (d *Daemon) GetCost(ctx context.Context, req *connect.Request[v1.GetCostRequest]) (*connect.Response[v1.GetCostResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	now := d.nowTime()

	var since, until time.Time
	var err error
	if m.Since != "" {
		if since, err = ParseSince(m.Since, now); err != nil {
			return nil, err
		}
	}
	if m.Until != "" {
		if until, err = ParseSince(m.Until, now); err != nil {
			return nil, err
		}
	}
	if !since.IsZero() && !until.IsZero() && !since.Before(until) {
		return nil, invalid("--since %s is not before --until %s", m.Since, m.Until)
	}

	hasWindow := !since.IsZero() || !until.IsZero()
	runID := m.RunId
	// A root is exempt from scopedRun on purpose (bin/mesh parity: a root's `mesh cost --since` reads every run and
	// the sessions outside any run); workers, askers and reviewers read only their own run.
	if IsAgent(actor.GetClass()) && actor.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT {
		if hasWindow && runID == "" {
			return nil, denied("an agent reads only its own run")
		}
		if runID, err = scopedRun(actor, runID); err != nil {
			return nil, err
		}
	} else if runID == "" && !hasWindow {
		if IsAgent(actor.GetClass()) && actor.GetRunId() != "" {
			runID = actor.GetRunId()
		} else {
			return nil, invalid("name a run, or a window with --since (`mesh cost --since 7d`)")
		}
	}

	wantDeleted := !IsAgent(actor.GetClass()) || actor.GetClass() == v1.ActorClass_ACTOR_CLASS_ROOT || runID != ""
	key := costFlightKey{runID: runID, since: m.Since, until: m.Until, wantDeleted: wantDeleted, commits: d.store.Commits()}
	resp, err := d.costFlights.do(d, ctx, key, func(rctx context.Context) (*v1.GetCostResponse, error) {
		return d.computeCost(rctx, runID, since, until, hasWindow, wantDeleted)
	}, func(rctx context.Context, resp *v1.GetCostResponse) {
		if !hasWindow { // a windowed report is what the size estimate itself reads: no percent there
			d.fillPlanPercents(rctx, resp.Plans)
		}
	})
	if err != nil {
		return nil, err
	}
	if runID == "" && !m.Agents {
		resp.Agents = nil
	}
	return connect.NewResponse(resp), nil
}

func (d *Daemon) computeCost(ctx context.Context, runID string, since, until time.Time, hasWindow, wantDeleted bool) (*v1.GetCostResponse, error) {
	r := d.store.Read(ctx)
	segments, windows, err := d.buildCostSegments(r)
	if err != nil {
		return nil, err
	}
	if runID != "" && windows[runID] == nil {
		return nil, notFound("unknown run %s (`mesh agents` lists runs)", runID)
	}

	projectsDir := d.claudeProjectsDir()
	worktreesSanitized := sanitizeClaudeCwd(d.worktrees())
	agyConvDir := d.agyConversationsDir()
	agySumPath := d.agySummariesPath()
	copilotEnv := d.copilotEnvForCost()

	claudeFiles := map[string]bool{}
	agySessions := map[string]string{}      // session -> kind ("agy")
	openCodeSessions := map[string]string{} // session -> the database it was found in ("" when only a segment knows it)
	copilotSessions := map[string]bool{}    // session -> true
	openCodeDBs := d.opencodeDBPathsForCost()
	openCodeDirs := map[string]string{}    // session -> the directory it ran in
	agyWorkspaces := map[string][]string{} // session -> the directories it was given
	copilotDirs := map[string]string{}     // session -> the directory it started in
	copilotCwd := func(session string) string {
		if cwd, ok := copilotDirs[session]; ok {
			return cwd
		}
		cwd := copilot.SessionCwd(copilotEnv, session)
		copilotDirs[session] = cwd
		return cwd
	}

	ix := d.newCostIndex(segments, windows)

	if runID != "" {
		w := windows[runID]
		for sess, segs := range segments {
			for _, seg := range segs {
				if seg.run != runID {
					continue
				}
				switch seg.tally {
				case "claude":
					for _, p := range claudeSessionFiles(projectsDir, sess, seg.cwds) {
						claudeFiles[p] = true
					}
				case "agy":
					agySessions[sess] = seg.cli
				case "opencode":
					openCodeSessions[sess] = ""
				case "copilot":
					copilotSessions[sess] = true
				}
			}
		}

		// A CLI session the daemon never registered (a worker's own `opencode run` or `claude -p` child) is read when
		// its metadata places it in this run: a registered one is its own run's, never this one's.
		if projectsDir != "" {
			// The root's own checkout first, as before: a transcript the run's own cwds name belongs to the run, and
			// its calls fall to the root (rootFallback) when nothing else places them.
			for _, cwd := range w.cwds {
				if cwd == "" {
					continue
				}
				glob, _ := filepath.Glob(filepath.Join(projectsDir, sanitizeClaudeCwd(cwd), "*.jsonl"))
				for _, p := range recentFiles(glob, w.start) {
					claudeFiles[p] = true
				}
			}
			glob, _ := filepath.Glob(filepath.Join(projectsDir, "*", "*.jsonl"))
			for _, p := range recentFiles(glob, w.start) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				sess := strings.TrimSuffix(filepath.Base(p), ".jsonl")
				if claudeFiles[p] || segments[sess] != nil {
					continue
				}
				if ix.includeRun(sess, []string{claudeFileCwd(p)}, runID, w.start) {
					claudeFiles[p] = true
				}
			}
		}
		for _, openCodeDB := range openCodeDBs {
			metas := opencode.RecentSessionMetas(openCodeDB, w.start)
			ix.addOpenCodeMetas(metas)
			for _, meta := range metas {
				openCodeDirs[meta.ID] = meta.Directory
				if openCodeSessions[meta.ID] != "" || segments[meta.ID] != nil {
					continue
				}
				if ix.includeRun(meta.ID, []string{meta.Directory}, runID, w.start) {
					openCodeSessions[meta.ID] = openCodeDB
				}
			}
		}
		if agyConvDir != "" {
			agyWorkspaces = agy.ConversationWorkspaces(agySumPath, w.start)
			for _, s := range agy.RecentConversations(agyConvDir, w.start) {
				if agySessions[s] != "" || segments[s] != nil {
					continue
				}
				if ix.includeRun(s, agyWorkspaces[s], runID, w.start) {
					agySessions[s] = agy.Kind
				}
			}
		}
		if copilotEnv != nil {
			for _, s := range copilot.RecentSessions(copilotEnv, w.start) {
				if copilotSessions[s] || segments[s] != nil {
					continue
				}
				if ix.includeRun(s, []string{copilotCwd(s)}, runID, w.start) {
					copilotSessions[s] = true
				}
			}
		}
	} else {
		// Windowed scope reads every recent session, as today; placement only decides what each one is called.
		if projectsDir != "" {
			glob, _ := filepath.Glob(filepath.Join(projectsDir, "*", "*.jsonl"))
			for _, p := range recentFiles(glob, since) {
				claudeFiles[p] = true
			}
		}
		if agyConvDir != "" {
			agyWorkspaces = agy.ConversationWorkspaces(agySumPath, since)
			for _, s := range agy.RecentConversations(agyConvDir, since) {
				agySessions[s] = agy.Kind
			}
		}
		for _, openCodeDB := range openCodeDBs {
			metas := opencode.RecentSessionMetas(openCodeDB, since)
			ix.addOpenCodeMetas(metas)
			for _, meta := range metas {
				openCodeDirs[meta.ID] = meta.Directory
				openCodeSessions[meta.ID] = openCodeDB
			}
		}
		if copilotEnv != nil {
			for _, s := range copilot.RecentSessions(copilotEnv, since) {
				copilotSessions[s] = true
			}
		}
	}

	type fileRead struct {
		path    string
		calls   []costCall
		info    claudeSessionInfo
		sub     bool
		session string
		inSegs  bool
	}
	var reads []fileRead
	for p := range claudeFiles {
		if ctx.Err() != nil { // the daemon stops: a run's transcripts take seconds to read
			return nil, ctx.Err()
		}
		sess := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		calls, info := d.readClaudeCalls(p)
		_, inSegs := segments[sess]
		reads = append(reads, fileRead{path: p, calls: calls, info: info, sub: false, session: sess, inSegs: inSegs})
		for _, sp := range subagentFiles(p) {
			scalls, _ := d.readClaudeCalls(sp)
			reads = append(reads, fileRead{path: sp, calls: scalls, info: info, sub: true, session: sess, inSegs: inSegs})
		}
	}
	sort.Slice(reads, func(i, j int) bool {
		a, b := reads[i], reads[j]
		if a.inSegs != b.inSegs {
			return a.inSegs
		}
		var aFirst, aLast, bFirst, bLast time.Time
		if len(a.calls) > 0 {
			aFirst, aLast = a.calls[0].t, a.calls[len(a.calls)-1].t
		}
		if len(b.calls) > 0 {
			bFirst, bLast = b.calls[0].t, b.calls[len(b.calls)-1].t
		}
		if !aFirst.Equal(bFirst) {
			return aFirst.Before(bFirst)
		}
		if !aLast.Equal(bLast) {
			return aLast.Before(bLast)
		}
		return a.path < b.path
	})

	tally := newCostTally(true)
	tokenTally := newCostTally(false)
	tally.goPrice, tokenTally.goPrice = d.openCodePrice, d.openCodePrice
	work := newWorkTally(r, segments, runID, since)
	tally.work, tokenTally.work = work, work
	tally.learnGo(segments)
	tokenTally.learnGo(segments)
	if len(tally.goBare) > 0 {
		d.warmOpenCodePrices(ctx)
	}
	reviewed := map[string]map[string]bool{}
	seenClaudeIDs := map[string]bool{}

	for _, rd := range reads {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		mine := segments[rd.session]
		sess := rd.session
		cwds := []string{rd.info.cwd}
		place := func(c costCall) *placedCall {
			var seg *costSegment
			if len(mine) > 0 {
				seg = segmentAt(mine, c.t)
			} else if p, ok := ix.placeUnregistered(sess, cwds, c, runID, false); ok {
				return p
			}
			if seg == nil && rd.info.rootCommands {
				seg = rootFallback(windows, rd.info.cwd, c.t)
			}
			if seg != nil {
				if runID != "" && seg.run != runID {
					return nil
				}
				for _, pr := range seg.prs {
					if reviewed[pr] == nil {
						reviewed[pr] = map[string]bool{}
					}
					who := seg.who
					if who == "" {
						who = seg.name
					}
					reviewed[pr][who] = true
				}
				return placedIn(seg, c, false)
			}
			if runID != "" {
				return nil
			}
			kind := "user"
			if (worktreesSanitized != "" && strings.Contains(filepath.Base(filepath.Dir(rd.path)), worktreesSanitized)) || rd.info.doorbell {
				kind = "worker (unmapped)"
			} else if rd.info.entrypoint == "sdk-cli" {
				kind = "headless"
			}
			return &placedCall{kind: kind, agent: agentKey{name: kind}}
		}
		tallySession(tally, rd.session, rd.calls, rd.sub, place, since, until, seenClaudeIDs)
	}

	if agyConvDir != "" {
		sessList := make([]string, 0, len(agySessions))
		for s := range agySessions {
			sessList = append(sessList, s)
		}
		sort.Strings(sessList)
		for _, sess := range sessList {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			rawCalls := agy.ConversationCalls(agyConvDir, sess)
			calls := make([]costCall, len(rawCalls))
			for i, rc := range rawCalls {
				calls[i] = costCall{t: rc.Time, model: rc.Model, cli: "agy", input: rc.Input, read: rc.Read, output: rc.Output}
			}
			mine := segments[sess]
			cwds := agyWorkspaces[sess]
			place := func(c costCall) *placedCall {
				var seg *costSegment
				if len(mine) > 0 {
					seg = segmentAt(mine, c.t)
				} else if p, ok := ix.placeUnregistered(sess, cwds, c, runID, true); ok {
					return p
				}
				if seg != nil {
					if runID != "" && seg.run != runID {
						return nil
					}
					return placedIn(seg, c, true)
				}
				if runID != "" {
					return nil
				}
				return &placedCall{kind: "agy user", agent: agentKey{name: "agy user"}, model: c.model}
			}
			tallySession(tokenTally, sess, calls, false, place, since, until, map[string]bool{})
		}
	}

	if len(openCodeDBs) > 0 {
		sessList := make([]string, 0, len(openCodeSessions))
		for s := range openCodeSessions {
			sessList = append(sessList, s)
		}
		sort.Strings(sessList)
		for _, sess := range sessList {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			dbPath := openCodeSessions[sess]
			var rawCalls []opencode.SessionCall
			if dbPath != "" {
				rawCalls = opencode.SessionCalls(dbPath, sess)
			}
			if len(rawCalls) == 0 { // a run's own segments name the session, not its database: try each database
				for _, p := range openCodeDBs {
					if p == dbPath {
						continue
					}
					if calls := opencode.SessionCalls(p, sess); len(calls) > 0 {
						rawCalls = calls
						break
					}
				}
			}
			calls := make([]costCall, len(rawCalls))
			for i, rc := range rawCalls {
				usd := rc.USD
				if usd == 0 {
					// OpenCode 2.2+ reports no cost: price the call from the model's listed prices, marked as an estimate.
					if p, ok := d.openCodePrice(rc.Model); ok && (p.in > 0 || p.out > 0) {
						// A listing with no cache prices prices cached tokens as input rather than at 0.
						cacheRead, cacheWrite := p.cacheRead, p.cacheWrite
						if !p.hasCache {
							cacheRead, cacheWrite = p.in, p.in
						}
						usd = (float64(rc.Input)*p.in + float64(rc.Output)*p.out + float64(rc.Read)*cacheRead + float64(rc.Write)*cacheWrite) / 1e6
					}
				}
				calls[i] = costCall{id: rc.ID, t: rc.Time, model: rc.Model, cli: "opencode", input: rc.Input, w5: rc.Write, read: rc.Read, output: rc.Output, usd: usd}
			}
			mine := segments[sess]
			cwds := []string{openCodeDirs[sess]}
			place := func(c costCall) *placedCall {
				var seg *costSegment
				if len(mine) > 0 {
					seg = segmentAt(mine, c.t)
				} else if p, ok := ix.placeUnregistered(sess, cwds, c, runID, true); ok {
					return p
				}
				if seg != nil {
					if runID != "" && seg.run != runID {
						return nil
					}
					return placedIn(seg, c, true)
				}
				if runID != "" {
					return nil
				}
				return &placedCall{kind: "opencode user", agent: agentKey{name: "opencode user"}, model: c.model}
			}
			tallySession(tokenTally, sess, calls, false, place, since, until, map[string]bool{})
		}
	}

	if env := d.copilotEnvForCost(); env != nil {
		sessList := make([]string, 0, len(copilotSessions))
		for s := range copilotSessions {
			sessList = append(sessList, s)
		}
		sort.Strings(sessList)
		for _, sess := range sessList {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			rawCalls := copilot.SessionCalls(env, sess)
			calls := make([]costCall, len(rawCalls))
			for i, rc := range rawCalls {
				calls[i] = costCall{id: rc.ID, t: rc.Time, model: rc.Model, cli: "copilot", input: rc.Input, w5: rc.Write, read: rc.Read, output: rc.Output, premium: rc.Premium}
			}
			mine := segments[sess]
			cwds := []string{copilotCwd(sess)}
			place := func(c costCall) *placedCall {
				var seg *costSegment
				if len(mine) > 0 {
					seg = segmentAt(mine, c.t)
				} else if p, ok := ix.placeUnregistered(sess, cwds, c, runID, true); ok {
					return p
				}
				if seg != nil {
					if runID != "" && seg.run != runID {
						return nil
					}
					return placedIn(seg, c, true)
				}
				if runID != "" {
					return nil
				}
				return &placedCall{kind: "copilot user", agent: agentKey{name: "copilot user"}, model: c.model}
			}
			tallySession(tokenTally, sess, calls, false, place, since, until, map[string]bool{})
		}
	}

	var resets int32
	reviewers := map[string]map[string]string{} // pr -> who -> kind
	var verdicts, askerVerdicts []*v1.Verdict
	var outcomes []outcomeRecord
	var authored []authorRound // the rounds and verdicts of the window, each verdict as it is within it

	for rid, w := range windows {
		if runID != "" && rid != runID {
			continue
		}
		for _, rt := range w.resets {
			if withinWindow(rt, since, until) {
				resets++
			}
		}
		for _, rv := range w.reviews {
			if withinWindow(rv.at, since, until) {
				if reviewers[rv.pr] == nil {
					reviewers[rv.pr] = map[string]string{}
				}
				reviewers[rv.pr][rv.who] = rv.kind
			}
		}
		for _, vr := range w.verdicts {
			if withinWindow(vr.at, since, until) {
				verdicts = append(verdicts, vr.verdict)
			}
		}
		for _, o := range w.outcomes {
			if withinWindow(o.at, since, until) {
				outcomes = append(outcomes, o)
			}
		}
		for _, vr := range w.askerVerdicts {
			if withinWindow(vr.at, since, until) {
				askerVerdicts = append(askerVerdicts, vr.verdict)
			}
		}
		for _, ar := range w.authored {
			in := authorRound{at: ar.at, pr: ar.pr, author: ar.author, round: ar.round && withinWindow(ar.at, since, until)}
			for _, vr := range ar.verdicts {
				if withinWindow(vr.at, since, until) {
					in.verdicts = append(in.verdicts, vr)
				}
			}
			if in.round || len(in.verdicts) > 0 {
				authored = append(authored, in)
			}
		}
	}

	scope := "every session"
	if runID != "" {
		scope = "run " + runID
	}
	if !since.IsZero() || !until.IsZero() {
		edge := func(t time.Time, fallback string) string {
			if t.IsZero() {
				return fallback
			}
			return t.Local().Format("2006-01-02 15:04 -0700")
		}
		scope += fmt.Sprintf(", %s → %s", edge(since, "start"), edge(until, "now"))
	}

	resp := buildCostReport(scope, tally, tokenTally, reviewed, resets, reviewers, verdicts)
	resp.Authors = authorRows(authored)
	resp.ReviewOutcomes = outcomeSummary(outcomes)
	resp.Tasks, resp.Wakes = work.taskRows(), work.wakeRows()
	resp.AskerVerdicts = verdictRows(askerVerdicts)
	if wantDeleted {
		resp.DeletedRuns = d.deletedRunRows(ctx, runID, since, until)
	}
	return resp, nil
}

// tokenTotal is the headline count: input, cache writes and output. Cache reads are shown apart: they dominate a Claude
// session's tokens but cost a plan far less than fresh input.
func tokenTotal(input, w1, w5, output int64) int64 { return input + w1 + w5 + output }

func (b *tallyBucket) tokens() int64 { return tokenTotal(b.input, b.w1, b.w5, b.output) }

// merge adds o into b (a CLI's tally into the one every CLI shares).
func (b *tallyBucket) merge(o *tallyBucket) {
	if b.kind == "" {
		b.kind = o.kind
	}
	for s := range o.sessions {
		b.sessions[s] = true
	}
	b.calls += o.calls
	b.input += o.input
	b.w5 += o.w5
	b.w1 += o.w1
	b.read += o.read
	b.output += o.output
	b.cw5 += o.cw5
	b.cw1 += o.cw1
	b.usd += o.usd
	b.providerUSD += o.providerUSD
	b.premium += o.premium
	b.ctx += o.ctx
	b.plan += o.plan
	b.exec += o.exec
	b.cold += o.cold
	b.coldUSD += o.coldUSD
	b.subUSD += o.subUSD
	b.firsts = append(b.firsts, o.firsts...)
}

// tokensOnly adds o's counts to b but none of its dollars: a row's dollars are Claude's API-equivalent price only (what
// an OpenCode provider billed is reported once, per CLI, in CliCost.usd).
func (b *tallyBucket) tokensOnly(o *tallyBucket) {
	c := *o
	c.providerUSD = o.usd // what the OpenCode provider billed, or an estimate from its listed prices
	c.usd, c.plan, c.exec, c.coldUSD, c.subUSD = 0, 0, 0, 0, 0
	b.merge(&c)
}

// mergedBuckets folds the Claude tally and the agy and OpenCode one into one map, so a row counts every CLI's tokens
// and Claude's dollars.
func mergedBuckets[K comparable](priced, tokenOnly map[K]*tallyBucket) map[K]*tallyBucket {
	out := make(map[K]*tallyBucket, len(priced)+len(tokenOnly))
	for k, v := range priced {
		out[k] = newBucket(v.kind)
		out[k].merge(v)
	}
	for k, v := range tokenOnly {
		if out[k] == nil {
			out[k] = newBucket(v.kind)
		}
		out[k].tokensOnly(v)
	}
	return out
}

// cliBasis says how far a CLI's counts can be trusted, for `mesh cost` and the apps.
var cliBasis = map[string]string{
	"claude":   "exact: the API usage Claude Code records for each call (input, cache writes by TTL, cache reads, output)",
	"opencode": "exact as the provider reports it to OpenCode (reasoning counts as output); its $ is what the provider reported, not an API-price estimate",
	"agy":      "as agy records each step: no cache-write split, so cache writes sit in input; read it as an estimate",
	"copilot":  "as Copilot reports each call (input without its cached tokens, cache reads and writes, output with reasoning); no dollar price: it bills premium requests, each call counting its model's multiplier (`premium_requests`, the `≈ $` column reads `N req`)",
}

func buildCostReport(scope string, tally, tokenTally *costTally, reviewed map[string]map[string]bool,
	resets int32, reviewers map[string]map[string]string, verdicts []*v1.Verdict) *v1.GetCostResponse {

	// usd is Claude's, priced here; an OpenCode provider's own reported cost sits in its rows.
	var total float64
	for _, b := range tally.kinds {
		total += b.usd
	}

	allAgents := mergedBuckets(tally.agents, tokenTally.agents)
	allKinds := mergedBuckets(tally.kinds, tokenTally.kinds)
	allModels := mergedBuckets(tally.models, tokenTally.models)
	allCLIs := mergedBuckets(tally.clis, tokenTally.clis)

	agents := make([]*v1.AgentCost, 0, len(allAgents))
	for ak, b := range allAgents {
		pair := tally.agentProfiles[ak]
		if pair.profile == "" && pair.execProfile == "" {
			pair = tokenTally.agentProfiles[ak]
		}
		agents = append(agents, &v1.AgentCost{
			Run:         ak.run,
			Name:        ak.name,
			Kind:        b.kind,
			Profile:     pair.profile,
			ExecProfile: pair.execProfile,
			Calls:       b.calls,
			Input:       b.input,
			W1:          b.w1,
			W5:          b.w5,
			Read:        b.read,
			Output:      b.output,
			Total:       b.tokens(),
			Usd:         round2(b.usd),
			PlanUsd:     round2(b.plan),
			ExecUsd:     round2(b.exec),
			SubUsd:      round2(b.subUSD),
			Cold:        b.cold,
			ColdUsd:     round2(b.coldUSD),
		})
	}
	// Rows sort by quota-weighted tokens: a cache read is cheap but not free, so a long cached conversation must not
	// look cheaper than it is beside a short one with more fresh input.
	sort.Slice(agents, func(i, j int) bool {
		wi := costweight.Tokens(agents[i].Input, agents[i].W1, agents[i].W5, agents[i].Read, agents[i].Output)
		wj := costweight.Tokens(agents[j].Input, agents[j].W1, agents[j].W5, agents[j].Read, agents[j].Output)
		if wi != wj {
			return wi > wj
		}
		si := agents[i].Usd + agents[i].SubUsd
		sj := agents[j].Usd + agents[j].SubUsd
		if si != sj {
			return si > sj
		}
		if agents[i].Run != agents[j].Run {
			return agents[i].Run < agents[j].Run
		}
		return agents[i].Name < agents[j].Name
	})

	// Review dollars and shares are over Claude's priced dollars (the merged rows carry no other CLI's).
	var kindUSD float64
	var kindTokens int64
	for _, b := range allKinds {
		kindUSD += b.usd
		kindTokens += b.tokens()
	}
	kinds := make([]*v1.KindCost, 0, len(allKinds))
	var reviewUSD float64
	for kind, b := range allKinds {
		if strings.HasPrefix(kind, "reviewer") {
			reviewUSD += b.usd
		}
		writes := b.cw5 + b.cw1 // Claude's only: no other CLI splits its writes by TTL
		var share, tokenShare, usdPerCall, write5mShare float64
		var ctxPerCall, outPerCall int64
		if kindUSD > 0 {
			share = round1(100 * b.usd / kindUSD)
		}
		if kindTokens > 0 {
			tokenShare = round1(100 * float64(b.tokens()) / float64(kindTokens))
		}
		if b.calls > 0 {
			usdPerCall = round4(b.usd / float64(b.calls))
			ctxPerCall = b.ctx / b.calls
			outPerCall = b.output / b.calls
		}
		if writes > 0 {
			write5mShare = round1(100 * float64(b.cw5) / float64(writes))
		}
		var firstMed int64
		hasMed := len(b.firsts) > 0
		if hasMed {
			sortedFirsts := append([]int64(nil), b.firsts...)
			sort.Slice(sortedFirsts, func(i, j int) bool { return sortedFirsts[i] < sortedFirsts[j] })
			firstMed = sortedFirsts[len(sortedFirsts)/2]
		}
		kinds = append(kinds, &v1.KindCost{
			Kind:              kind,
			Sessions:          int64(len(b.sessions)),
			Calls:             b.calls,
			Usd:               round2(b.usd),
			Share:             share,
			UsdPerCall:        usdPerCall,
			CtxPerCall:        ctxPerCall,
			OutPerCall:        outPerCall,
			Input:             b.input,
			W1:                b.w1,
			W5:                b.w5,
			Read:              b.read,
			Output:            b.output,
			Write_5MShare:     write5mShare,
			FirstCtxMedian:    firstMed,
			HasFirstCtxMedian: hasMed,
			Cold:              b.cold,
			ColdUsd:           round2(b.coldUSD),
			Total:             b.tokens(),
			TokenShare:        tokenShare,
		})
	}
	sort.Slice(kinds, func(i, j int) bool {
		wi := costweight.Tokens(kinds[i].Input, kinds[i].W1, kinds[i].W5, kinds[i].Read, kinds[i].Output)
		wj := costweight.Tokens(kinds[j].Input, kinds[j].W1, kinds[j].W5, kinds[j].Read, kinds[j].Output)
		if wi != wj {
			return wi > wj
		}
		if kinds[i].Usd != kinds[j].Usd {
			return kinds[i].Usd > kinds[j].Usd
		}
		return kinds[i].Kind < kinds[j].Kind
	})

	byModel := make([]*v1.ModelPhaseCost, 0, len(allModels))
	for mp, b := range allModels {
		var ctxPerCall, outPerCall int64
		if b.calls > 0 {
			ctxPerCall = b.ctx / b.calls
			outPerCall = b.output / b.calls
		}
		byModel = append(byModel, &v1.ModelPhaseCost{
			Model:           mp.model,
			Phase:           mp.phase,
			Effort:          mp.effort,
			Calls:           b.calls,
			Usd:             round2(b.usd),
			ProviderUsd:     round2(b.providerUSD),
			PremiumRequests: round2(b.premium),
			CtxPerCall:      ctxPerCall,
			OutPerCall:      outPerCall,
			Input:           b.input,
			W1:              b.w1,
			W5:              b.w5,
			Read:            b.read,
			Output:          b.output,
			Total:           b.tokens(),
		})
	}
	sort.Slice(byModel, func(i, j int) bool {
		wi := costweight.Tokens(byModel[i].Input, byModel[i].W1, byModel[i].W5, byModel[i].Read, byModel[i].Output)
		wj := costweight.Tokens(byModel[j].Input, byModel[j].W1, byModel[j].W5, byModel[j].Read, byModel[j].Output)
		if wi != wj {
			return wi > wj
		}
		if byModel[i].Usd != byModel[j].Usd {
			return byModel[i].Usd > byModel[j].Usd
		}
		if byModel[i].Model != byModel[j].Model {
			return byModel[i].Model < byModel[j].Model
		}
		if byModel[i].Phase != byModel[j].Phase {
			return byModel[i].Phase < byModel[j].Phase
		}
		return byModel[i].Effort < byModel[j].Effort
	})

	clis := make([]*v1.CliCost, 0, len(allCLIs))
	var totalTokens, totalRead int64
	for cli, b := range allCLIs {
		// Claude's dollars are priced here; OpenCode's are the provider's own, kept out of every other row and total.
		usd := tally.clis[cli]
		if usd == nil {
			usd = tokenTally.clis[cli]
		}
		var cliUSD float64
		if usd != nil {
			cliUSD = usd.usd
		}
		clis = append(clis, &v1.CliCost{
			Cli: cli, Calls: b.calls, Input: b.input, W1: b.w1, W5: b.w5, Read: b.read, Output: b.output,
			Total: b.tokens(), Basis: cliBasis[cli], Usd: round2(cliUSD), PremiumRequests: round2(b.premium),
		})
		totalTokens += b.tokens()
		totalRead += b.read
	}
	sort.Slice(clis, func(i, j int) bool {
		if clis[i].Total != clis[j].Total {
			return clis[i].Total > clis[j].Total
		}
		return clis[i].Cli < clis[j].Cli
	})

	byCLI := map[string]int{}
	totalReviewers := 0
	for _, whoMap := range reviewers {
		totalReviewers += len(whoMap)
		for _, k := range whoMap {
			byCLI[k]++
		}
	}
	revSummary := &v1.ReviewCostSummary{
		Prs:         int64(len(reviewed)),
		Usd:         round2(reviewUSD),
		ReviewedPrs: int64(len(reviewers)),
		ByCli:       map[string]float64{},
	}
	if len(reviewed) > 0 {
		revSummary.UsdPerPr = round2(reviewUSD / float64(len(reviewed)))
		revSummary.HasUsdPerPr = true
	}
	if len(reviewers) > 0 {
		revSummary.ReviewersPerPr = round2(float64(totalReviewers) / float64(len(reviewers)))
		revSummary.HasReviewersPerPr = true
		for k, n := range byCLI {
			revSummary.ByCli[k] = round2(float64(n) / float64(len(reviewers)))
		}
	}

	allProfiles := mergedBuckets(tally.profiles, tokenTally.profiles)
	profiles := make([]*v1.ProfileCost, 0, len(allProfiles))
	for pp, b := range allProfiles {
		agents := len(tally.profileAgents[pp])
		if agents == 0 {
			agents = len(tokenTally.profileAgents[pp])
		}
		profiles = append(profiles, &v1.ProfileCost{Profile: pp.profile, Phase: pp.phase, Tokens: b.tokens(),
			Usd: round2(b.usd), Agents: int32(agents)})
	}
	sort.Slice(profiles, func(i, j int) bool {
		if profiles[i].Tokens != profiles[j].Tokens {
			return profiles[i].Tokens > profiles[j].Tokens
		}
		if profiles[i].Profile != profiles[j].Profile {
			return profiles[i].Profile < profiles[j].Profile
		}
		return profiles[i].Phase < profiles[j].Phase
	})

	return &v1.GetCostResponse{
		Scope:       scope,
		PricesAsOf:  pricesAsOf,
		Usd:         round2(total),
		Agents:      agents,
		Kinds:       kinds,
		ByModel:     byModel,
		Reviews:     revSummary,
		Verdicts:    verdictRows(verdicts),
		Resets:      resets,
		TotalTokens: totalTokens,
		TotalRead:   totalRead,
		Clis:        clis,
		Profiles:    profiles,
		Plans:       planRows(tally, tokenTally),
	}
}

// authorRows joins the rounds and verdicts of a span to the execution tier of the agent that wrote each PR.
func authorRows(rounds []authorRound) []*v1.AuthorCostSummary {
	type aKey struct{ kind, model, tier, effort string }
	rows := map[aKey]*v1.AuthorCostSummary{}
	prs := map[aKey]map[string]bool{}
	for _, ar := range rounds {
		a := ar.author
		tier := a.ExecTier
		if tier == "" {
			tier = a.Tier
		}
		k := aKey{kind: a.Kind, model: costModelFamily(a.Model), tier: tier, effort: a.Effort}
		row := rows[k]
		if row == nil {
			row = &v1.AuthorCostSummary{Kind: k.kind, Model: k.model, Tier: k.tier, Effort: k.effort}
			rows[k] = row
			prs[k] = map[string]bool{}
		}
		prs[k][ar.pr] = true
		if ar.round {
			row.Rounds++
		}
		fixed := false
		for _, vr := range ar.verdicts {
			v := vr.verdict
			row.Findings += int64(v.Agree + v.Other + v.Disagree)
			row.Agreed += int64(v.Agree + v.Other)
			row.Blocking += int64(v.Blocking)
			if v.Judge != judgeAuthor {
				row.ByRoot++
			}
			if v.Agree+v.Other > 0 {
				fixed = true
			}
		}
		if ar.round && fixed {
			row.FixRounds++
		}
	}
	out := make([]*v1.AuthorCostSummary, 0, len(rows))
	for k, row := range rows {
		row.Prs = int64(len(prs[k]))
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Prs != out[j].Prs {
			return out[i].Prs > out[j].Prs
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		if out[i].Tier != out[j].Tier {
			return out[i].Tier < out[j].Tier
		}
		return out[i].Effort < out[j].Effort
	})
	return out
}

func verdictRows(verdicts []*v1.Verdict) []*v1.VerdictCostSummary {
	type vKey struct{ kind, model, tier, effort string }
	rows := map[vKey]*v1.VerdictCostSummary{}
	for _, v := range verdicts {
		k := vKey{kind: v.Kind, model: costModelFamily(v.Model), tier: v.Tier, effort: v.Effort}
		row := rows[k]
		if row == nil {
			row = &v1.VerdictCostSummary{Kind: k.kind, Model: k.model, Tier: k.tier, Effort: k.effort}
			rows[k] = row
		}
		row.Reviews++
		if v.Judge == judgeAuthor {
			row.ByAuthor++
		}
		row.Agree += int64(v.Agree)
		row.Other += int64(v.Other)
		row.Disagree += int64(v.Disagree)
		row.Blocking += int64(v.Blocking)
		if v.Judge == judgeAuthor {
			row.Declined += int64(v.DeclinedBlocking)
		} else if v.AuthorDeclinedBlocking > 0 {
			row.Declined += int64(v.AuthorDeclinedBlocking)
			if v.DeclinedBlocking < v.AuthorDeclinedBlocking {
				row.Overruled++
			}
		}
	}
	out := make([]*v1.VerdictCostSummary, 0, len(rows))
	for _, row := range rows {
		row.Findings = row.Agree + row.Other + row.Disagree
		if row.Findings > 0 {
			row.AgreedPct = int32(math.Round(100 * float64(row.Agree+row.Other) / float64(row.Findings)))
			row.HasAgreedPct = true
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Findings != out[j].Findings {
			return out[i].Findings > out[j].Findings
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		if out[i].Tier != out[j].Tier {
			return out[i].Tier < out[j].Tier
		}
		return out[i].Effort < out[j].Effort
	})
	return out
}

// deletedRunRows are the total rows of the deleted runs (`DeleteRun`) a report measures: the run asked for, or those whose
// span (from its start to its newest event) meets the window, or all of them when there is none. Newest deleted first.
func (d *Daemon) deletedRunRows(ctx context.Context, runID string, since, until time.Time) []*v1.DeletedRunCost {
	all, err := d.store.Read(ctx).DeletedRuns()
	if err != nil {
		d.log.Warn("reading the deleted runs' totals", "err", err)
		return nil
	}
	var out []*v1.DeletedRunCost
	for _, dr := range all {
		switch {
		case runID != "":
			if dr.RunId != runID {
				continue
			}
		case !since.IsZero() || !until.IsZero():
			end := dr.EndedAt.AsTime()
			if dr.EndedAt == nil {
				end = dr.DeletedAt.AsTime()
			}
			if !since.IsZero() && end.Before(since) || !until.IsZero() && dr.CreatedAt != nil && dr.CreatedAt.AsTime().After(until) {
				continue
			}
		}
		out = append(out, dr)
	}
	return out
}
