package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// ErrNotAPrompt says the entry named is not a user prompt of the conversation.
var ErrNotAPrompt = errors.New("not a prompt of this conversation")

// ErrFirstPrompt says no assistant reply precedes the chosen prompt, so there is nothing to rewind to.
var ErrFirstPrompt = errors.New("no answered turn comes before that prompt to go back to")

// maxRolloutLine bounds one line of a rollout file (a tool output can be large).
const maxRolloutLine = 64 << 20

// CutSession writes a copy of the rollout at path cut before the user prompt whose line starts at byte
// offset offsetStr (the `<offset>` prefix of a TranscriptEntry id), as the sibling rollout file for
// newID, and returns that prompt's text. Lines before the prompt are kept as they are except a
// session_meta line's payload id, set to newID. The original is left as it was. From docs, unverified
// live: if the rollout shape differs, the cut refuses (ErrNotAPrompt) rather than guessing.
func CutSession(path, offsetStr, oldID, newID string) (string, error) {
	offset, err := strconv.ParseInt(offsetStr, 10, 64)
	if err != nil || offset < 0 || newID == "" || strings.ContainsAny(newID, `/\`) {
		return "", ErrNotAPrompt
	}
	dst, err := cutDest(path, oldID, newID)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxRolloutLine)
	var out bytes.Buffer
	var at int64
	var text string
	answered := false
	for sc.Scan() {
		lineStart := at
		at += int64(len(sc.Bytes())) + 1 // the newline the scanner stripped (a final unterminated line overshoots, harmlessly)
		if lineStart >= offset {
			break
		}
		raw := sc.Bytes()
		if isAnsweredLine(raw) {
			answered = true
		}
		out.Write(withMetaID(raw, newID))
		out.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	// Re-read just the target line to verify it is the prompt named.
	target, err := lineAt(path, offset)
	if err != nil {
		return "", err
	}
	text, ok := promptLineText(target)
	if !ok {
		return "", ErrNotAPrompt
	}
	if !answered {
		return text, ErrFirstPrompt
	}
	if err := fsutil.WriteAtomic(dst, out.Bytes(), 0o600); err != nil {
		return "", fmt.Errorf("writing the rewound conversation: %w", err)
	}
	return text, nil
}

// RemoveCut removes the copy CutSession wrote for newID beside path (a rewind refused after the cut).
func RemoveCut(path, oldID, newID string) {
	if dst, err := cutDest(path, oldID, newID); err == nil {
		_ = os.Remove(dst)
	}
}

// cutDest is the rollout filename for newID beside path: the source name with its session-id suffix
// replaced. The old id is a full UUID (several hyphen segments), so the whole `-<oldID>` suffix comes off
// (a repeated rewind must not accumulate UUID prefixes). A name that does not end in -<oldID>.jsonl cannot
// be made a findable rollout, so it refuses.
func cutDest(path, oldID, newID string) (string, error) {
	base := filepath.Base(path)
	stem, ok := strings.CutSuffix(base, ".jsonl")
	if !ok {
		return "", ErrNotAPrompt
	}
	if oldID != "" {
		if s, cut := strings.CutSuffix(stem, "-"+oldID); cut {
			return filepath.Join(filepath.Dir(path), s+"-"+newID+".jsonl"), nil
		}
		return "", ErrNotAPrompt
	}
	i := strings.LastIndex(stem, "-")
	if i < 0 || i+1 >= len(stem) {
		return "", ErrNotAPrompt
	}
	return filepath.Join(filepath.Dir(path), stem[:i+1]+newID+".jsonl"), nil
}

func lineAt(path string, offset int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, 0); err != nil {
		return nil, ErrNotAPrompt
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxRolloutLine)
	if !sc.Scan() {
		return nil, ErrNotAPrompt
	}
	return append([]byte(nil), sc.Bytes()...), nil
}

// promptLineText is a rollout line's user prompt text, and whether it is one: an event_msg
// user_message, or a response_item message from the user. A doorbell line is mesh-injected, not a
// prompt the user typed, so it is not one.
func promptLineText(raw []byte) (string, bool) {
	var rl rolloutLine
	if json.Unmarshal(raw, &rl) != nil {
		return "", false
	}
	var p rolloutPayload
	if json.Unmarshal(rl.Payload, &p) != nil {
		return "", false
	}
	switch rl.Type {
	case "event_msg":
		if p.Type != "user_message" {
			return "", false
		}
		t := strings.TrimSpace(p.Message)
		if t == "" || strings.HasPrefix(t, transcript.DoorbellMark) {
			return "", false
		}
		return t, true
	case "response_item":
		if p.Type != "message" && p.Type != "message_from_event_stream_only" {
			return "", false
		}
		if p.Role != "user" {
			return "", false
		}
		t := strings.TrimSpace(contentText(p))
		if t == "" || strings.HasPrefix(t, transcript.DoorbellMark) {
			return "", false
		}
		return t, true
	}
	return "", false
}

// isAnsweredLine reports whether a rollout line is assistant-origin work (an agent_message, an assistant
// message, or a tool call the assistant made): a turn that answered only through tool calls still counts.
func isAnsweredLine(raw []byte) bool {
	var rl rolloutLine
	if json.Unmarshal(raw, &rl) != nil {
		return false
	}
	var p rolloutPayload
	if json.Unmarshal(rl.Payload, &p) != nil {
		return false
	}
	switch rl.Type {
	case "event_msg":
		return p.Type == "agent_message" && strings.TrimSpace(p.Message) != ""
	case "response_item":
		if p.Type == "function_call" || p.Type == "custom_tool_call" {
			return true // assistant-made, whatever the payload calls its role
		}
		return (p.Type == "message" || p.Type == "message_from_event_stream_only") && p.Role == "assistant" && strings.TrimSpace(contentText(p)) != ""
	}
	return false
}

// withMetaID is a session_meta line with its payload id set to id; any other line is kept as it is.
func withMetaID(line []byte, id string) []byte {
	var rl rolloutLine
	if json.Unmarshal(line, &rl) != nil || rl.Type != "session_meta" {
		return append([]byte(nil), line...)
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(rl.Payload, &p) != nil {
		return append([]byte(nil), line...)
	}
	if _, ok := p["id"]; !ok {
		return append([]byte(nil), line...)
	}
	v, _ := json.Marshal(id)
	p["id"] = v
	payload, err := json.Marshal(p)
	if err != nil {
		return append([]byte(nil), line...)
	}
	// Rebuild the whole line as a field map so any other top-level field survives the id change.
	whole := map[string]json.RawMessage{}
	if json.Unmarshal(line, &whole) != nil {
		return append([]byte(nil), line...)
	}
	whole["payload"] = payload
	out, err := json.Marshal(whole)
	if err != nil {
		return append([]byte(nil), line...)
	}
	return out
}
