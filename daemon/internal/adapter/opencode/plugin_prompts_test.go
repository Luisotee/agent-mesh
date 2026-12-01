package opencode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A prompt through the plugin, run in node as OpenCode runs it, with the captured events of 1.19.6 (testdata) and a
// fake `mesh` whose answer depends on the request id: the plugin hands the prompt to `mesh hook opencode
// permission-request|question-request`, replies with what the hook prints through OpenCode's client, replies to
// nothing when the hook prints nothing, and ends a held hook (reporting `permission-ended`) when the terminal
// answers first.
func TestTheMeshPluginForwardsPromptsAndRepliesWithTheAnswers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node to run the plugin with")
	}
	dir := t.TempDir()
	hooks, replies, started := filepath.Join(dir, "hooks.log"), filepath.Join(dir, "replies.log"), filepath.Join(dir, "started")
	// $1..: hook opencode --state S --agent A <event>; the body has "requestID":"<id>".
	fake := `#!/bin/sh
body=$(cat)
printf '%s\n%s\n' "$*" "$body" >> ` + hooks + `
case "$*" in *permission-ended*) exit 0;; esac
case "$body" in
  *'"requestID":"per_allow"'*) echo '{"decision":"allow"}';;
  *'"requestID":"per_deny"'*) echo '{"decision":"deny","reason":"not now"}';;
  *'"requestID":"que_allow"'*) echo '{"decision":"allow","answers":[["Apple"]]}';;
  *'"requestID":"que_deny"'*) echo '{"decision":"deny","reason":"no"}';;
  *'"requestID":"per_silent"'*) ;;
  *'"requestID":"per_slow"'*) echo $$ > ` + started + `; exec sleep 30;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "mesh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := filepath.Abs("../../../share/opencode/mesh-plugin.js")
	if err != nil {
		t.Fatal(err)
	}
	perm, err := os.ReadFile("testdata/permission-asked-1.19.6.json")
	if err != nil {
		t.Fatal(err)
	}
	que, err := os.ReadFile("testdata/question-asked-1.19.6.json")
	if err != nil {
		t.Fatal(err)
	}
	script := `import fs from "node:fs"
const m = await import(process.argv[1])
const post = async (o) => { fs.appendFileSync(process.argv[2], JSON.stringify({ url: o.url, body: o.body }) + "\n"); return { data: true } }
const h = await m.MeshPlugin({ client: { _client: { post } } })
process.env.AGENT_MESH_STATE = "/state"
process.env.AGENT_MESH_AGENT = "a1"
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const perm = ` + string(perm) + `
const que = ` + string(que) + `
const ask = (ev, id) => h.event({ event: { ...ev, properties: { ...ev.properties, id } } })
await ask(perm, "per_allow")
await ask(perm, "per_deny")
await ask(perm, "per_silent")
await ask(que, "que_allow")
await ask(que, "que_deny")
await sleep(1500)
// Our own reply's event is nothing more to say; a terminal answer to the silent prompt is.
await h.event({ event: { type: "permission.replied", properties: { sessionID: "ses_0001", requestID: "per_allow", reply: "once" } } })
await h.event({ event: { type: "permission.replied", properties: { sessionID: "ses_0001", requestID: "per_silent", reply: "once" } } })
// A held prompt answered at the terminal: its hook is ended and the daemon told.
await ask(perm, "per_slow")
for (let i = 0; i < 50 && !(fs.existsSync(process.argv[3]) && fs.readFileSync(process.argv[3], "utf8").trim()); i++) await sleep(100)
await h.event({ event: { type: "permission.replied", properties: { sessionID: "ses_0001", requestID: "per_slow", reply: "once" } } })
await sleep(500)
process.exit(0)`
	cmd := exec.Command(node, "--input-type=module", "-e", script, "file://"+file, replies, started)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	done := make(chan error, 1)
	var out []byte
	go func() { var e error; out, e = cmd.CombinedOutput(); done <- e }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("node: %v: %s", err, out)
		}
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("node did not finish")
	}

	var got []struct {
		URL  string          `json:"url"`
		Body json.RawMessage `json:"body"`
	}
	raw, _ := os.ReadFile(replies)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var r struct {
			URL  string          `json:"url"`
			Body json.RawMessage `json:"body"`
		}
		if json.Unmarshal([]byte(line), &r) == nil {
			got = append(got, r)
		}
	}
	want := map[string]string{
		"/permission/per_allow/reply": `{"reply":"once"}`,
		"/permission/per_deny/reply":  `{"reply":"reject","message":"not now"}`,
		"/question/que_allow/reply":   `{"answers":[["Apple"]]}`,
		"/question/que_deny/reject":   ``,
	}
	if len(got) != len(want) {
		t.Fatalf("replies = %v, want exactly %v (a silent hook replies to nothing)", got, want)
	}
	for _, r := range got {
		w, ok := want[r.URL]
		if !ok || string(r.Body) != w && !(w == "" && (len(r.Body) == 0 || string(r.Body) == "null")) {
			t.Errorf("reply %s %s, want %q", r.URL, r.Body, w)
		}
	}

	log, _ := os.ReadFile(hooks)
	text := string(log)
	for _, sub := range []string{
		"hook opencode --state /state --agent a1 permission-request",
		"hook opencode --state /state --agent a1 question-request",
		`"requestID":"per_allow"`, `"permission":"bash"`, `"question":"Pick a fruit?"`,
	} {
		if !strings.Contains(text, sub) {
			t.Errorf("hook log lacks %q:\n%s", sub, text)
		}
	}
	// permission-ended: the silent prompt and the held one (answered at the terminal), never the one we replied to.
	if n := strings.Count(text, `"event":"permission-ended"`); n != 2 {
		t.Errorf("permission-ended reported %d times, want 2:\n%s", n, text)
	}
	if strings.Contains(text, `"event":"permission-ended","sessionID":"ses_0001","requestID":"per_allow"`) {
		t.Errorf("our own reply was reported as a terminal answer:\n%s", text)
	}
	if !strings.Contains(text, `"requestID":"per_slow"`) {
		t.Errorf("the held prompt's hook never started:\n%s", text)
	}
	// The held hook was killed, not left to sleep: its pid (written by the fake) is gone.
	pidText, _ := os.ReadFile(started)
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidText)))
	if err != nil {
		t.Fatalf("the held hook wrote no pid: %q", pidText)
	}
	for i := 0; i < 30 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		syscall.Kill(pid, syscall.SIGKILL) // only the pid this test's fake wrote
		t.Errorf("the held hook (pid %d) is still running after the terminal answered", pid)
	}
}
