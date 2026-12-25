//go:build unix

// Command fakeopencode stands in for OpenCode (`opencode`) in tests. It supports `opencode models --verbose`,
// logs launches to $FAKEOPENCODE_ARGV_LOG, reads OPENCODE_CONFIG_CONTENT / OPENCODE_PERMISSION, draws
// OpenCode's `┃` gutter input box (with optional placeholder and wrapped status rows), writes OpenCode-compatible
// SQLite rows into $AGENT_MESH_OPENCODE_DB (or XDG_DATA_HOME/opencode/opencode.db), and acts out turns from
// lines typed into its terminal:
//
//	any text       inserts user + completed assistant message in opencode.db
//	/hold          inserts user + open assistant message, waits for a line, then completes. With $FAKEOPENCODE_ESC
//	               set, two Escs in a row abort it as OpenCode 1.19.6 does (the first only draws `esc again to
//	               interrupt`; a line typed in between disarms it)
//	/init, /review with $FAKEOPENCODE_POPUP set: the first Enter only completes the command into the box (as the `/`
//	               popup of OpenCode 1.19.6 does for a bare prompt-template command), the second submits it
//	/abort         writes MessageAbortedError assistant message (Esc abort)
//	/edit          creates blocked.txt unless OPENCODE_PERMISSION denies edits
//	/push          prints "pushed" unless OPENCODE_PERMISSION denies git push
//	/limit-free    writes FreeUsageLimitError reply and prints retry banner
//	/limit-429     writes 429 reply
//	/limit-pane    leaves the assistant reply open and draws the footer line OpenCode 1.19.6 shows under the input
//	               box while it retries a limit in its own loop (`■■⬝⬝⬝⬝⬝⬝ Too Many Requests [retrying in 30s attempt #4]`)
//	/limit-pane-free  the same with `Free usage exceeded, subscribe to Go [retrying in 5h 27m attempt #1]` (seen live)
//	/limit-pane-noreply  the footer line of /limit-pane-free with the user's message in the DB and no reply row at all
//	/limit-pane-gutter  the same line in the `┃` callout older versions drew
//	/limit-go      the same with Go's shared `5 hour usage limit reached. It will reset in …` line, no DB row
//	               FAKEOPENCODE_PANE_FIRST=1 draws the line first, writes the DB 600 ms later and the reply another 600 ms after the user's message (a limit on the screen before the DB has the reply)
//	/unavailable   writes "Upstream request failed: Model is unavailable." reply (status 400)
//	/error         writes 500 error reply
//	/exit          exits 0
//	/crash         exits 7
//
// Like OpenCode, it installs `@opencode-ai/plugin` into $XDG_CONFIG_HOME/opencode while it draws (a folder with
// `node_modules` already is left alone): $FAKEOPENCODE_INSTALL_DELAY is how long that takes (default none) and
// $FAKEOPENCODE_PLUGIN_VERSION the version written (default 1.19.6). The install ends with `package.json`.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/termios"
	_ "modernc.org/sqlite"
)

const goModels = `opencode-go/deepseek-v4.1-flash
{
  "id": "deepseek-v4.1-flash",
  "providerID": "opencode-go",
  "status": "active",
  "family": "deepseek",
  "cost": {"input": 0.15, "output": 0.6, "cache": {"read": 0.003, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-10",
  "variants": {"low": {"reasoningEffort": "low"}, "high": {"reasoningEffort": "high"}}
}
opencode-go/glm-5.3
{
  "id": "glm-5.3",
  "providerID": "opencode-go",
  "status": "active",
  "family": "glm",
  "cost": {"input": 0.6, "output": 2.2, "cache": {"read": 0.06, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-01",
  "variants": {"low": {"reasoningEffort": "low"}, "high": {"reasoningEffort": "high"}}
}
`

const defaultModels = `opencode/big-pickle
{
  "id": "big-pickle",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0, "cache": {"read": 0, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-20",
  "variants": {"low": {"reasoningEffort": "low"}, "medium": {"reasoningEffort": "medium"}, "high": {"reasoningEffort": "high"}}
}
opencode/deepseek-v4.1-flash-free
{
  "id": "deepseek-v4.1-flash-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0, "cache": {"read": 0, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-10",
  "variants": {"low": {"reasoningEffort": "low"}, "high": {"reasoningEffort": "high"}}
}
opencode/flint-40b-free
{
  "id": "flint-40b-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0, "cache": {"read": 0, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-10-20",
  "variants": {"low": {"reasoningEffort": "low"}, "high": {"reasoningEffort": "high"}}
}
opencode/beam-free
{
  "id": "beam-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0, "cache": {"read": 0, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-10-05",
  "variants": {"low": {"reasoningEffort": "low"}, "high": {"reasoningEffort": "high"}}
}
opencode/tidepool-alpha-free
{
  "id": "tidepool-alpha-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0, "cache": {"read": 0, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-09-01",
  "variants": {"high": {"reasoningEffort": "high"}}
}
opencode/gpt-paid
{
  "id": "gpt-paid",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 1.25, "output": 10, "cache": {"read": 0.1, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-01"
}
openai/gpt-5.2
{
  "id": "gpt-5.2",
  "providerID": "openai",
  "status": "active",
  "cost": {"input": 5, "output": 15},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-20"
}
openai/gpt-5.3
{
  "id": "gpt-5.3",
  "providerID": "openai",
  "status": "active",
  "cost": {"input": 5, "output": 15},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-21"
}
openrouter/some-model:free
{
  "id": "some-model:free",
  "providerID": "openrouter",
  "status": "active",
  "cost": {"input": 0, "output": 0},
  "capabilities": {"toolcall": true},
  "release_date": "2026-08-01"
}
opencode/old-free
{
  "id": "old-free",
  "providerID": "opencode",
  "status": "deprecated",
  "cost": {"input": 0, "output": 0},
  "capabilities": {"toolcall": true},
  "release_date": "2026-01-01"
}
opencode/mute-free
{
  "id": "mute-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0},
  "capabilities": {"toolcall": false},
  "release_date": "2026-02-01"
}
local/mystery
{
  "id": "mystery",
  "providerID": "local",
  "status": "active",
  "capabilities": {"toolcall": true},
  "release_date": "2026-03-01"
}
`

var (
	sessionID string
	agentName string
	model     string
	cwd, _    = os.Getwd()
	seq       atomic.Int64
	lastMs    atomic.Int64
)

func nextMs() int64 {
	now := time.Now().UnixMilli()
	for {
		prev := lastMs.Load()
		next := now
		if next <= prev {
			next = prev + 1
		}
		if lastMs.CompareAndSwap(prev, next) {
			return next
		}
	}
}

func main() {
	args := os.Args[1:]
	if len(args) >= 1 && args[0] == "models" {
		if p := os.Getenv("FAKEOPENCODE_MODELS_FILE"); p != "" {
			if b, err := os.ReadFile(p); err == nil {
				fmt.Print(string(b))
				return
			}
		}
		if s := os.Getenv("FAKEOPENCODE_MODELS"); s != "" {
			fmt.Print(s)
			return
		}
		fmt.Print(defaultModels)
		fmt.Print(goModels)
		return
	}

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--agent":
			if i+1 < len(args) {
				i++
				agentName = args[i]
			}
		case "-m", "--model":
			if i+1 < len(args) {
				i++
				model = args[i]
			}
		case "-s", "--session":
			if i+1 < len(args) {
				i++
				sessionID = args[i]
			}
		}
	}

	if logPath := os.Getenv("FAKEOPENCODE_ARGV_LOG"); logPath != "" {
		rec := map[string]any{
			"argv":       args,
			"agent":      agentName,
			"model":      model,
			"session":    sessionID,
			"config":     os.Getenv("OPENCODE_CONFIG_CONTENT"),
			"permission": os.Getenv("OPENCODE_PERMISSION"),
			"autoupdate": os.Getenv("OPENCODE_DISABLE_AUTOUPDATE"),
			"role":       os.Getenv("AGENT_MESH_ROLE"),
			"xdg_config": os.Getenv("XDG_CONFIG_HOME"),
			"repo":       os.Getenv("AGENT_MESH_REPO"),
		}
		if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			b, _ := json.Marshal(rec)
			f.Write(append(b, '\n'))
			f.Close()
		}
	}

	if d, err := time.ParseDuration(os.Getenv("FAKEOPENCODE_START_DELAY")); err == nil && d > 0 {
		time.Sleep(d)
	}
	fmt.Printf("fake opencode %s (%s)\r\n", agentName, model)
	go installPlugin()
	if d, err := time.ParseDuration(os.Getenv("FAKEOPENCODE_DRAW_FOR")); err == nil && d > 0 {
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			fmt.Print(".")
		}
	}
	prompt()

	in := bufio.NewScanner(os.Stdin)
	// next is the next line typed (a lone "\x1b" for an Esc with $FAKEOPENCODE_ESC set).
	next := func() (string, bool) { ok := in.Scan(); return in.Text(), ok }
	if os.Getenv("FAKEOPENCODE_ESC") != "" {
		keys := make(chan string)
		go readKeys(keys)
		next = func() (string, bool) { l, ok := <-keys; return l, ok }
	}
	for {
		text, ok := next()
		if !ok {
			return
		}
		line := strings.TrimSpace(strings.NewReplacer("\x1b[200~", "", "\x1b[201~", "").Replace(text))
		if line == "\x1b" {
			continue // an Esc at the idle prompt does nothing
		}
		if line == "" {
			prompt()
			continue
		}
		if os.Getenv("FAKEOPENCODE_POPUP") != "" && (line == "/init" || line == "/review") {
			// The `/` popup swallows the first Enter of a bare prompt-template command to complete it into the box.
			promptWith(line)
			if _, ok := next(); !ok {
				return
			}
		}
		if line == "/exit" {
			fmt.Print("bye\r\n")
			return
		}
		if line == "/crash" {
			os.Exit(7)
		}

		// FAKEOPENCODE_PANE_FIRST: the footer line is drawn before anything is written to the DB, which comes a moment
		// later (the order the daemon's poll can see on a loaded host: a limit on the screen, a DB with no reply).
		panePrinted := false
		if os.Getenv("FAKEOPENCODE_PANE_FIRST") != "" && (strings.HasPrefix(line, "/limit-pane") || line == "/limit-go") {
			fmt.Print(paneLine(line))
			panePrinted = true
			time.Sleep(600 * time.Millisecond)
		}
		db := openDB()
		if sessionID == "" {
			sessionID = "ses_" + newHex(6)
		}
		ensureSession(db, sessionID)
		userMsgID := "msg_" + newHex(8)
		writeUserMessage(db, sessionID, userMsgID, line)
		if panePrinted {
			fmt.Print("working\r\n") // output that makes the daemon look: the user's message is in the DB, its reply is not yet
			time.Sleep(600 * time.Millisecond)
		}

		if line == "/limit-pane-noreply" {
			// A turn that never got a reply row: the user's message is in the DB, the model refused at once and the
			// footer retries (an agent opened at its limit: the first reply has no row, so no model has replied yet).
			fmt.Print(paneLine("/limit-pane-free"))
			if db != nil {
				db.Close()
			}
			continue
		}
		providerID, modelID, _ := strings.Cut(model, "/")
		asstID := "msg_" + newHex(8)
		created := writeAssistantMessage(db, sessionID, asstID, providerID, modelID, 0, "", nil)

		switch line {
		case "/hold":
			fmt.Print("holding\r\n")
			stop := busy()
			held, _ := next()
			stop()
			nextLine := strings.TrimSpace(strings.NewReplacer("\x1b[200~", "", "\x1b[201~", "").Replace(held))
			if nextLine == "\x1b" {
				// The first Esc only arms the interrupt (OpenCode 1.19.6: `esc again to interrupt`).
				fmt.Print("esc again to interrupt\r\n")
				if again, _ := next(); again == "\x1b" {
					nextLine = "/abort"
				} else {
					nextLine = ""
				}
			}
			if nextLine == "/abort" {
				writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "", map[string]any{
					"name": "MessageAbortedError",
					"data": map[string]any{"message": "Aborted"},
				})
				fmt.Print("aborted\r\n")
			} else {
				writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "stop", nil)
				fmt.Print("resumed\r\n")
			}
		case "/abort":
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "", map[string]any{
				"name": "MessageAbortedError",
				"data": map[string]any{"message": "Aborted"},
			})
			fmt.Print("aborted\r\n")
		case "/edit":
			if editDenied() {
				fmt.Print("edit denied\r\n")
			} else {
				_ = os.WriteFile(filepath.Join(cwd, "blocked.txt"), []byte("hi"), 0o600)
				fmt.Print("wrote blocked.txt\r\n")
			}
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "stop", nil)
		case "/push":
			if bashDenied("git push origin HEAD") {
				fmt.Print("git push denied\r\n")
			} else {
				fmt.Print("pushed\r\n")
			}
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "stop", nil)
		case "/limit-free":
			errObj := map[string]any{
				"name": "APIError",
				"data": map[string]any{
					"statusCode":   429,
					"message":      "Free usage exceeded, subscribe to Go",
					"responseBody": `{"error":"FreeUsageLimitError"}`,
				},
			}
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "", errObj)
			fmt.Print("  \u2503  Free usage exceeded, subscribe to Go [retrying in 2s attempt #1]\r\n")
		case "/limit-429":
			errObj := map[string]any{
				"name": "APIError",
				"data": map[string]any{
					"statusCode": 429,
					"message":    "Too Many Requests",
				},
			}
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "", errObj)
			fmt.Print("  \u2503  Too Many Requests\r\n")
		case "/limit-pane":
			if !panePrinted {
				fmt.Print(paneLine(line))
			}
		case "/limit-pane-free":
			if !panePrinted {
				fmt.Print(paneLine(line))
			}
		case "/limit-pane-gutter":
			if !panePrinted {
				fmt.Print(paneLine(line))
			}
		case "/limit-go":
			if !panePrinted {
				fmt.Print(paneLine(line))
			}
		case "/unavailable":
			errObj := map[string]any{
				"name": "APIError",
				"data": map[string]any{
					"statusCode":   400,
					"message":      "Upstream request failed: Model is unavailable.",
					"responseBody": `{"error":{"type":"server_error","message":"Upstream request failed: Model is unavailable."}}`,
				},
			}
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "", errObj)
			fmt.Print("  \u2503  Upstream request failed: Model is unavailable.\r\n")
		case "/error":
			errObj := map[string]any{
				"name": "APIError",
				"data": map[string]any{
					"statusCode": 500,
					"message":    "internal server error",
				},
			}
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "", errObj)
			fmt.Print("error: internal server error\r\n")
		default:
			writeAssistantMessage(db, sessionID, asstID, providerID, modelID, created, "stop", nil)
			fmt.Printf("done: %s\r\n", line)
		}
		if db != nil {
			db.Close()
		}
		prompt()
	}
}

// paneLine is the footer line a /limit-pane command draws.
func paneLine(cmd string) string {
	switch cmd {
	case "/limit-pane":
		return "   \u25a0\u25a0\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d Too Many Requests [retrying in 30s attempt #4]        esc interrupt\r\n"
	case "/limit-pane-free":
		return "   \u25a0\u25a0\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d Free usage exceeded, subscribe to Go [retrying in 5h 27m attempt #1]        esc interrupt\r\n"
	case "/limit-go":
		return "   \u25a0\u25a0\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d 5 hour usage limit reached. It will reset in 3 hours 36 minutes. [retrying in 30s attempt #1]        esc interrupt\r\n"
	}
	return "  \u2503  Too Many Requests [retrying in 30s attempt #4]\r\n"
}

func prompt() { promptWith("") }

// promptWith draws the box with text already in it (a command the `/` popup completed).
func promptWith(typed string) {
	const gut = "\x1b[0m\x1b[38;2;255;255;255m\x1b[48;2;10;10;10m  \x1b[0m\x1b[38;2;245;167;66m\x1b[48;2;10;10;10m\u2503\x1b[0m"
	const bottom = "\x1b[0m\x1b[38;2;255;255;255m\x1b[48;2;10;10;10m  \x1b[0m\x1b[38;2;245;167;66m\u2579\x1b[0m\x1b[38;2;30;30;30m\u2580\u2580\u2580\u2580\x1b[0m"
	fmt.Printf("\r\n%s  \r\n", gut)
	if os.Getenv("FAKEOPENCODE_PLACEHOLDER") != "" {
		fmt.Printf("%s\x1b[48;2;30;30;30m  \x1b[0m\x1b[38;2;128;128;128m\x1b[48;2;30;30;30mAsk anything\u2026 \"Fix a TODO in the codebase\"\x1b[0m\r\n", gut)
	} else {
		fmt.Printf("%s  %s\r\n", gut, typed)
	}
	fmt.Printf("%s  \r\n", gut)
	if os.Getenv("FAKEOPENCODE_STATUS_WRAP") != "" {
		for _, row := range []string{
			"Mesh-    \u00b7DeepSeek V4.1 Flash Free Op\u00b7 h",
			"Abc123                             en  i",
			"                                   Co  g",
			"                                   de  h",
			"",
			"",
		} {
			if row == "" {
				fmt.Printf("%s  \r\n", gut)
			} else {
				fmt.Printf("%s\x1b[48;2;30;30;30m  \x1b[0m\x1b[38;2;128;128;128m%s\x1b[0m\r\n", gut, row)
			}
		}
	} else {
		fmt.Printf("%s\x1b[48;2;30;30;30m  \x1b[0m\x1b[38;2;245;167;66m%s\x1b[0m \x1b[38;2;128;128;128m%s auto\x1b[0m\r\n", gut, agentName, model)
	}
	fmt.Printf("%s\r\n", bottom)
}

func editDenied() bool {
	raw := os.Getenv("OPENCODE_PERMISSION")
	if raw == "" {
		return false
	}
	var p struct {
		Edit map[string]string `json:"edit"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil {
		return true
	}
	return p.Edit["*"] == "deny"
}

func bashDenied(cmd string) bool {
	raw := os.Getenv("OPENCODE_PERMISSION")
	if raw == "" {
		return false
	}
	var p struct {
		Bash map[string]string `json:"bash"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil {
		return true
	}
	for pat, act := range p.Bash {
		if act == "deny" && strings.HasPrefix(cmd, strings.TrimSuffix(pat, "*")) {
			return true
		}
	}
	return false
}

func dbPath() string {
	if p := os.Getenv("AGENT_MESH_OPENCODE_DB"); p != "" {
		return p
	}
	if p := os.Getenv("MESH_OPENCODE_DB"); p != "" {
		return p
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		if home := os.Getenv("HOME"); home != "" {
			base = filepath.Join(home, ".local", "share")
		}
	}
	if p := os.Getenv("OPENCODE_DB"); p != "" {
		// OpenCode's own resolution: `:memory:` is not a file, an absolute path stays, a bare name is in the data dir.
		if p == ":memory:" {
			return ""
		}
		if filepath.IsAbs(p) {
			return p
		}
		if base == "" {
			return ""
		}
		return filepath.Join(base, "opencode", p)
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "opencode", "opencode.db")
}

func openDB() *sql.DB {
	p := dbPath()
	if p == "" {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	db, err := sql.Open("sqlite", "file:"+p+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil
	}
	_, _ = db.Exec(`
		CREATE TABLE IF NOT EXISTS session (id TEXT PRIMARY KEY, directory TEXT NOT NULL, parent_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS part (id TEXT PRIMARY KEY, message_id TEXT NOT NULL, session_id TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL);
	`)
	return db
}

func ensureSession(db *sql.DB, sid string) {
	if db == nil {
		return
	}
	now := nextMs()
	_, _ = db.Exec(`INSERT OR IGNORE INTO session (id, directory, parent_id, time_created, time_updated) VALUES (?, ?, NULL, ?, ?)`,
		sid, cwd, now, now)
	_, _ = db.Exec(`UPDATE session SET time_updated = ? WHERE id = ?`, now, sid)
}

func writeUserMessage(db *sql.DB, sid, mid, text string) {
	if db == nil {
		return
	}
	now := nextMs()
	data, _ := json.Marshal(map[string]any{"role": "user", "time": map[string]any{"created": now}})
	_, _ = db.Exec(`INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES (?, ?, ?, ?, ?)`,
		mid, sid, now, now, string(data))
	pdata, _ := json.Marshal(map[string]any{"type": "text", "text": text})
	_, _ = db.Exec(`INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES (?, ?, ?, ?, ?, ?)`,
		"prt_"+newHex(8), mid, sid, now, now, string(pdata))
	_, _ = db.Exec(`UPDATE session SET time_updated = ? WHERE id = ?`, now, sid)
}

func writeAssistantMessage(db *sql.DB, sid, mid, providerID, modelID string, created int64, finish string, errObj map[string]any) int64 {
	if db == nil {
		return 0
	}
	now := nextMs()
	if created == 0 {
		created = now
	}
	t := map[string]any{"created": created}
	if finish != "" || errObj != nil {
		t["completed"] = now
	}
	msg := map[string]any{
		"role":       "assistant",
		"providerID": providerID,
		"modelID":    modelID,
		"time":       t,
	}
	if finish != "" {
		msg["finish"] = finish
	}
	if errObj != nil {
		msg["error"] = errObj
	}
	if v := os.Getenv("FAKEOPENCODE_TOKENS"); v != "" {
		// "input,output[,cacheRead,cacheWrite]"
		parts := strings.Split(v, ",")
		n := func(i int) int64 {
			if i >= len(parts) {
				return 0
			}
			x, _ := strconv.ParseInt(strings.TrimSpace(parts[i]), 10, 64)
			return x
		}
		msg["tokens"] = map[string]any{"input": n(0), "output": n(1), "cache": map[string]any{"read": n(2), "write": n(3)}}
	}
	if v := os.Getenv("FAKEOPENCODE_COST"); v != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			msg["cost"] = f
		}
	}
	data, _ := json.Marshal(msg)
	_, _ = db.Exec(`INSERT OR REPLACE INTO message (id, session_id, time_created, time_updated, data) VALUES (?, ?, ?, ?, ?)`,
		mid, sid, created, now, string(data))
	_, _ = db.Exec(`UPDATE session SET time_updated = ? WHERE id = ?`, now, sid)
	return created
}

func newHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", seq.Add(1))
	}
	return fmt.Sprintf("%x", b)
}

// installPlugin acts out OpenCode's dependency install in the config folder the daemon made.
func installPlugin() {
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		return
	}
	cfg := filepath.Join(xdg, "opencode")
	pkg := filepath.Join(cfg, "node_modules", "@opencode-ai", "plugin")
	if _, err := os.Stat(filepath.Join(pkg, "package.json")); err == nil {
		return
	}
	if d, err := time.ParseDuration(os.Getenv("FAKEOPENCODE_INSTALL_DELAY")); err == nil && d > 0 {
		time.Sleep(d)
	}
	version := os.Getenv("FAKEOPENCODE_PLUGIN_VERSION")
	if version == "" {
		version = "1.19.6"
	}
	if os.MkdirAll(pkg, 0o700) != nil {
		return
	}
	os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":"@opencode-ai/plugin","version":"`+version+`"}`), 0o600)
	os.WriteFile(filepath.Join(cfg, "package-lock.json"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(cfg, "package.json"), []byte(`{"dependencies":{"@opencode-ai/plugin":"`+version+`"}}`), 0o600)
}

// readKeys feeds lines typed into the terminal to lines, one per Enter, and a lone Esc as "\x1b" at once: the
// terminal leaves canonical mode, so an Esc reaches the program as a key, as it does a real TUI (FAKEOPENCODE_ESC).
func readKeys(lines chan<- string) {
	fd := int(os.Stdin.Fd())
	if t, err := unix.IoctlGetTermios(fd, termios.Get); err == nil {
		t.Lflag &^= unix.ICANON
		t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
		unix.IoctlSetTermios(fd, termios.Set, t)
	}
	buf := make([]byte, 4096)
	var line []byte
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil || n == 0 {
			close(lines)
			return
		}
		if len(line) == 0 && n == 1 && buf[0] == 0x1b {
			lines <- "\x1b"
			continue
		}
		for _, b := range buf[:n] {
			switch {
			case (b == '\r' || b == '\n') && bytes.Contains(line, []byte("\x1b[200~")) && !bytes.Contains(line, []byte("\x1b[201~")):
				line = append(line, '\n')
			case b == '\r' || b == '\n':
				lines <- string(line)
				line = line[:0]
			case b == 0x15:
				line = line[:0]
			case b == 0x7f:
				if len(line) > 0 {
					line = line[:len(line)-1]
				}
			default:
				line = append(line, b)
			}
		}
	}
}

// busy draws for as long as a turn is held, as a working CLI's spinner does: meshd takes a still screen with an empty box
// for a turn a person stopped. Only with $FAKECLI_BUSY (app/scripts/ui.sh); the call it returns ends it.
func busy() func() {
	if os.Getenv("FAKECLI_BUSY") == "" {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				fmt.Print("\x1b[?25h") // shows the cursor, which is shown already
			}
		}
	}()
	return func() { close(done) }
}
