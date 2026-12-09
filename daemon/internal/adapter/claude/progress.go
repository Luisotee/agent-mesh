package claude

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
)

// Progress is what a Claude Code session file says of how far an agent is: the todo list it keeps (the TodoWrite tool, or Claude Code's task tools TaskCreate and TaskUpdate) and the
// size of its conversation.
type Progress struct {
	Plan          []PlanItem
	ContextTokens int64
}

// PlanItem is one entry of the agent's todo list.
type PlanItem struct {
	Content string
	// "pending", "in_progress" or "completed".
	Status string
}

// maxPlanItems bounds the list a client is sent; a todo list is a dozen lines, never hundreds.
const maxPlanItems = 50

// maxTodoScan is how far back from the end of the file the plan's tool calls are looked for: a root's session grows to tens of MB, and a
// plan older than this is not the plan of what the agent does now.
const maxTodoScan = 16 << 20

// ReadProgress reads a session file backwards from its end: the plan of the main conversation (a subagent's list, in a
// sidechain line, is another conversation's), and the newest reply's prompt since the last compaction. A file that
// can't be read is an error; one with neither is an empty Progress.
func ReadProgress(path string) (Progress, error) {
	var p Progress
	tokens, have, _, _, err := transcriptUsage(path, 1<<20)
	if err != nil {
		return p, err
	}
	if have {
		p.ContextTokens = tokens
	}
	p.Plan, err = readPlan(path, 1<<20)
	return p, err
}

type todoLine struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// ToolUseResult is a user line's structured result: a TaskCreate's holds the id Claude Code gave the task
	// (`{"task":{"id":"1","subject":…}}`; any other tool's differs, and a string or list is not one).
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

// planKeys are the strings a line holds when it can change the plan: the cheap test before a line is parsed.
var planKeys = [][]byte{[]byte(`"TodoWrite"`), []byte(`"TaskCreate"`), []byte(`"TaskUpdate"`), []byte(`"toolUseResult":{"task":`)}

func planRelevant(line []byte) bool {
	for _, k := range planKeys {
		if bytes.Contains(line, k) {
			return true
		}
	}
	return false
}

// readPlan is the plan the conversation holds now, from its newest tool calls: a TodoWrite replaces the whole list
// (the scan stops at the newest), and Claude Code's task tools (TaskCreate, TaskUpdate: what 2.1.336 offers in place
// of TodoWrite, checked live) add to it and change entries by the id the create's result carries. The file is read
// from the end in chunks, back to the newest TodoWrite or the scan limit, then those lines are replayed in order;
// nil when there is none.
func readPlan(path string, chunk int64) ([]PlanItem, error) {
	plan, _, err := scanPlan(path, chunk)
	return plan.items(), err
}

// scanPlan is readPlan's scan: the replayed state, and the offset after the file's last complete line, where a later
// read of what was appended starts.
func scanPlan(path string, chunk int64) (planState, int64, error) {
	var plan planState
	f, err := os.Open(path)
	if err != nil {
		return plan, 0, err
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return plan, 0, err
	}
	done := int64(-1)
	var rest []byte
	var found [][]byte // the lines that can change the plan, newest first
	floor := end - maxTodoScan
scan:
	for end > 0 && end > floor {
		start := end - chunk
		if start < 0 {
			start = 0
		}
		buf := make([]byte, end-start)
		if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
			return plan, 0, err
		}
		if i := bytes.LastIndexByte(buf, '\n'); i >= 0 && done < 0 {
			done = start + int64(i) + 1
		}
		lines := bytes.Split(append(buf, rest...), []byte("\n"))
		rest = nil
		if start > 0 {
			rest, lines = lines[0], lines[1:]
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if !planRelevant(lines[i]) {
				continue
			}
			found = append(found, lines[i])
			if bytes.Contains(lines[i], []byte(`"TodoWrite"`)) {
				if _, ok := todoWriteOf(lines[i]); ok {
					break scan // it replaces the list: nothing older matters
				}
			}
		}
		end = start
	}
	for i := len(found) - 1; i >= 0; i-- {
		plan.apply(found[i])
	}
	return plan, max(done, 0), nil
}

// ProgressCache is ReadProgress for a file read over and over (the apps poll a working agent's card): an unchanged file
// costs a stat, and a grown one a read of what was appended, since a session file is only appended to. A file that
// shrank or was replaced is read in full again. The zero value is ready.
type ProgressCache struct {
	mu    sync.Mutex
	files map[string]*cachedProgress
}

type cachedProgress struct {
	info os.FileInfo
	done int64 // the offset after the last complete line read
	plan planState
	p    Progress
}

// maxCachedProgress bounds the cache: past it, it starts over.
const maxCachedProgress = 128

// Read is ReadProgress through the cache.
func (c *ProgressCache) Read(path string) (Progress, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Stat(path)
	if err != nil {
		return Progress{}, err
	}
	had := c.files[path]
	if had != nil && os.SameFile(had.info, info) && had.info.Size() == info.Size() && had.info.ModTime().Equal(info.ModTime()) {
		return had.p, nil
	}
	next := &cachedProgress{info: info}
	if had != nil && os.SameFile(had.info, info) && info.Size() > had.info.Size() && info.Size()-had.done <= maxTodoScan {
		next.plan, next.done = had.plan, had.done
		delete(c.files, path) // the replay changes the cached state in place: after an error it is read in full again
		if err := next.appended(path); err != nil {
			return Progress{}, err
		}
	} else if next.plan, next.done, err = scanPlan(path, 1<<20); err != nil {
		return Progress{}, err
	}
	tokens, have, _, _, err := transcriptUsage(path, 1<<20)
	if err != nil {
		return Progress{}, err
	}
	if have {
		next.p.ContextTokens = tokens
	}
	next.p.Plan = next.plan.items()
	if c.files == nil || len(c.files) >= maxCachedProgress {
		c.files = map[string]*cachedProgress{}
	}
	c.files[path] = next
	return next.p, nil
}

// appended replays the complete lines added after done.
func (c *cachedProgress) appended(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, c.info.Size()-c.done)
	if _, err := f.ReadAt(buf, c.done); err != nil && err != io.EOF {
		return err
	}
	last := bytes.LastIndexByte(buf, '\n')
	for _, line := range bytes.Split(buf[:last+1], []byte("\n")) {
		if planRelevant(line) {
			c.plan.apply(line)
		}
	}
	c.done += int64(last + 1)
	return nil
}

type planEntry struct {
	id      string
	content string
	status  string
}

// planState replays the plan's tool calls.
type planState struct {
	entries []planEntry
	pending map[string]string // a TaskCreate's tool_use id -> its subject, until its result gives the task's id
}

func (p *planState) apply(line []byte) {
	var l todoLine
	if json.Unmarshal(line, &l) != nil || l.IsSidechain {
		return
	}
	switch l.Type {
	case "assistant":
		var blocks []contentBlock
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			switch b.Name {
			case "TodoWrite":
				todos, ok := todoWriteInput(b.Input)
				if !ok {
					continue // a call that doesn't parse changes nothing
				}
				p.entries = nil
				for _, t := range todos {
					p.entries = append(p.entries, planEntry{content: t.Content, status: t.Status})
				}
			case "TaskCreate":
				var in struct {
					Subject string `json:"subject"`
				}
				if json.Unmarshal(b.Input, &in) == nil && strings.TrimSpace(in.Subject) != "" {
					if p.pending == nil {
						p.pending = map[string]string{}
					}
					p.pending[b.ID] = in.Subject
				}
			case "TaskUpdate":
				var in struct {
					TaskID  string `json:"taskId"`
					Status  string `json:"status"`
					Subject string `json:"subject"`
				}
				if json.Unmarshal(b.Input, &in) == nil {
					p.update(in.TaskID, in.Status, in.Subject)
				}
			}
		}
	case "user":
		var blocks []contentBlock
		if json.Unmarshal(l.Message.Content, &blocks) != nil || len(l.ToolUseResult) == 0 || l.ToolUseResult[0] != '{' {
			return
		}
		var res struct {
			Task struct {
				ID      string `json:"id"`
				Subject string `json:"subject"`
			} `json:"task"`
		}
		if json.Unmarshal(l.ToolUseResult, &res) != nil || res.Task.ID == "" {
			return
		}
		for _, b := range blocks {
			if subject, ok := p.pending[b.ToolUseID]; ok && b.Type == "tool_result" {
				delete(p.pending, b.ToolUseID)
				if res.Task.Subject != "" {
					subject = res.Task.Subject
				}
				p.entries = append(p.entries, planEntry{id: res.Task.ID, content: subject, status: "pending"})
			}
		}
	}
}

// update applies a TaskUpdate to the task with that id (one this scan never saw created is left out).
func (p *planState) update(id, status, subject string) {
	for i := range p.entries {
		if p.entries[i].id == "" || p.entries[i].id != id {
			continue
		}
		if status == "deleted" {
			p.entries = append(p.entries[:i], p.entries[i+1:]...)
			return
		}
		if status != "" {
			p.entries[i].status = status
		}
		if strings.TrimSpace(subject) != "" {
			p.entries[i].content = subject
		}
		return
	}
}

// items is the list as a client is sent it: bounded, with a known status and short entries.
func (p *planState) items() []PlanItem {
	var out []PlanItem
	for _, e := range p.entries {
		c := strings.TrimSpace(e.content)
		if c == "" || len(out) >= maxPlanItems {
			continue
		}
		st := e.status
		if st != "in_progress" && st != "completed" {
			st = "pending"
		}
		if len(c) > 200 {
			c = strings.ToValidUTF8(c[:200], "") // cut inside a character: a proto string must stay valid UTF-8
		}
		out = append(out, PlanItem{Content: c, Status: st})
	}
	return out
}

type todoItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

func todoWriteInput(input json.RawMessage) ([]todoItem, bool) {
	var in struct {
		Todos []todoItem `json:"todos"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil, false
	}
	return in.Todos, true
}

// todoWriteOf is the list a line's TodoWrite call holds; false for a line with none (or one of a subagent).
func todoWriteOf(line []byte) ([]todoItem, bool) {
	var l todoLine
	if json.Unmarshal(line, &l) != nil || l.Type != "assistant" || l.IsSidechain {
		return nil, false
	}
	var blocks []contentBlock
	if json.Unmarshal(l.Message.Content, &blocks) != nil {
		return nil, false
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Type == "tool_use" && blocks[i].Name == "TodoWrite" {
			return todoWriteInput(blocks[i].Input) // a call that doesn't parse is no list: the scan goes on to an older one
		}
	}
	return nil, false
}
