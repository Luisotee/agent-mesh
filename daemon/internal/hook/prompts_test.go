package hook

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

// askServer is a daemon that answers every RequestPermission with its `reply` and keeps the last request.
type askServer struct {
	agentmeshv1connect.UnimplementedMeshServiceHandler
	reply *v1.RequestPermissionResponse
	got   *v1.RequestPermissionRequest
}

func (s *askServer) RequestPermission(_ context.Context, r *connect.Request[v1.RequestPermissionRequest]) (*connect.Response[v1.RequestPermissionResponse], error) {
	s.got = r.Msg
	return connect.NewResponse(s.reply), nil
}

// askWorld starts a fake daemon on a state dir's socket and returns hook options for an agent of that dir.
func askWorld(t *testing.T, kind string, reply *v1.RequestPermissionResponse) (*askServer, Options) {
	t.Helper()
	p := statedir.Paths{Dir: shortdir.State(t)}
	os.MkdirAll(p.Agent("a1"), 0o700)
	if err := fsutil.WriteAtomic(p.AgentToken("a1"), []byte("amt_x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &askServer{reply: reply}
	_, h := agentmeshv1connect.NewMeshServiceHandler(srv)
	mux := http.NewServeMux()
	mux.Handle("/", h)
	l, err := net.Listen("unix", p.Socket())
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: mux}
	go hs.Serve(l)
	t.Cleanup(func() { hs.Close() })
	return srv, Options{StateDir: p.Dir, AgentID: "a1", Kind: kind, DialTimeout: time.Second, PermissionTimeout: 5 * time.Second}
}

const agyAsk = `{"toolCall":{"id":"call_1","name":"ask_question","args":{"questions":[` +
	`{"question":"Which color?","is_multi_select":false,"options":["Red","Blue"]},` +
	`{"question":"Which toppings?","is_multi_select":true,"options":["Cheese","Ham"]}]}}}`

// An answer to agy's ask_question goes out as a denial whose reason is the answer (the only way agy takes one) and
// starts with the prefix the hook's shell wrapper passes on; with no answer nothing is printed, so agy asks itself.
func TestAnAgyAskQuestionIsAnsweredByADenialCarryingTheAnswers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply *v1.RequestPermissionResponse
		want  []string // substrings; none: nothing printed
	}{
		{"answers", &v1.RequestPermissionResponse{Decision: "allow", Answers: map[string]string{
			"Which color?": "Blue", "Which toppings?": "Cheese, Ham, jam"}},
			[]string{`{"decision":"deny"`, "Which color?", "Blue", "Cheese, Ham, jam", "do not call ask_question again"}},
		{"a refusal", &v1.RequestPermissionResponse{Decision: "deny", Reason: "not now"}, []string{`{"decision":"deny"`, "not now"}},
		{"allowed with no answers", &v1.RequestPermissionResponse{Decision: "allow"}, nil},
		{"nobody answered", &v1.RequestPermissionResponse{}, nil},
	} {
		srv, o := askWorld(t, "agy", tc.reply)
		var out bytes.Buffer
		o.Event, o.Stdout, o.Stdin = "AskQuestion", &out, strings.NewReader(agyAsk)
		if err := Run(o); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if srv.got == nil || srv.got.Tool != "ask_question" || srv.got.ToolUseId != "call_1" || !strings.Contains(srv.got.Input, "Which toppings?") {
			t.Errorf("%s: the daemon was asked %v", tc.name, srv.got)
		}
		if tc.want == nil && out.Len() != 0 {
			t.Errorf("%s: printed %q", tc.name, out.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%s: printed %q, want %q", tc.name, out.String(), w)
			}
		}
		if tc.want != nil && !strings.HasPrefix(out.String(), `{"decision":"deny"`) {
			t.Errorf("%s: the output does not start with what the agy hook script passes on: %q", tc.name, out.String())
		}
	}
}

// A call that isn't a question the daemon can draw never reaches it.
func TestAnAgyAskQuestionItCantDrawIsLeftToAgy(t *testing.T) {
	for _, in := range []string{
		`{not json`,
		`{"toolCall":{"id":"c","name":"run_command","args":{}}}`,
		`{"toolCall":{"id":"c","name":"ask_question","args":{"questions":[{"question":"Q","options":["A","A"]}]}}}`,
	} {
		srv, o := askWorld(t, "agy", &v1.RequestPermissionResponse{Decision: "deny", Reason: "x"})
		var out bytes.Buffer
		o.Event, o.Stdout, o.Stdin = "AskQuestion", &out, strings.NewReader(in)
		_ = Run(o)
		if srv.got != nil || out.Len() != 0 {
			t.Errorf("%q: asked %v, printed %q", in, srv.got, out.String())
		}
	}
}

const ocQuestion = `{"event":"question-request","sessionID":"ses_1","requestID":"que_1","properties":{"id":"que_1","sessionID":"ses_1","questions":[` +
	`{"question":"Which color?","header":"Color","options":[{"label":"Red","description":"r"},{"label":"Blue","description":"b"}]},` +
	`{"question":"Which toppings?","header":"Top","multiple":true,"options":[{"label":"Cheese","description":"c"},{"label":"Ham","description":"h"}]}]}}`

const ocPermission = `{"event":"permission-request","sessionID":"ses_1","requestID":"per_1","properties":{"id":"per_1","sessionID":"ses_1","permission":"bash",` +
	`"patterns":["make build"],"metadata":{"command":"make build"},"always":["make *"]}}`

// OpenCode's prompts are asked of the daemon and the answer is printed for the plugin to reply with: a question's
// answers as the labels chosen per question, a permission's decision and reason.
func TestAnOpenCodePromptIsAskedOfTheDaemonAndTheAnswerPrintedForThePlugin(t *testing.T) {
	for _, tc := range []struct {
		name, event, in string
		reply           *v1.RequestPermissionResponse
		wantReq         func(*v1.RequestPermissionRequest) bool
		want            []string // substrings; none: nothing printed
	}{
		{"allow", "permission-request", ocPermission, &v1.RequestPermissionResponse{Decision: "allow"},
			func(r *v1.RequestPermissionRequest) bool {
				return r.Tool == "bash" && r.Summary == "make build" && r.ToolUseId == "per_1"
			}, []string{`"decision":"allow"`}},
		{"deny", "permission-request", ocPermission, &v1.RequestPermissionResponse{Decision: "deny", Reason: "no"},
			func(r *v1.RequestPermissionRequest) bool { return r.Tool == "bash" }, []string{`"decision":"deny"`, `"reason":"no"`}},
		{"nobody answered", "permission-request", ocPermission, &v1.RequestPermissionResponse{}, nil, nil},
		{"answers", "question-request", ocQuestion, &v1.RequestPermissionResponse{Decision: "allow", Answers: map[string]string{
			"Which color?": "Blue", "Which toppings?": "Cheese, Ham"}},
			func(r *v1.RequestPermissionRequest) bool {
				return r.Tool == "question" && r.ToolUseId == "que_1" && strings.Contains(r.Input, "Which toppings?")
			}, []string{`"decision":"allow"`, `"answers":[["Blue"],["Cheese","Ham"]]`}},
		{"a refused question", "question-request", ocQuestion, &v1.RequestPermissionResponse{Decision: "deny", Reason: "skip"},
			nil, []string{`"decision":"deny"`, `"reason":"skip"`}},
		{"allowed with no answers", "question-request", ocQuestion, &v1.RequestPermissionResponse{Decision: "allow"}, nil, nil},
	} {
		srv, o := askWorld(t, "opencode", tc.reply)
		var out bytes.Buffer
		o.Event, o.Stdout, o.Stdin = tc.event, &out, strings.NewReader(tc.in)
		if err := Run(o); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if srv.got == nil || (tc.wantReq != nil && !tc.wantReq(srv.got)) {
			t.Errorf("%s: the daemon was asked %v", tc.name, srv.got)
		}
		if tc.want == nil && out.Len() != 0 {
			t.Errorf("%s: printed %q", tc.name, out.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%s: printed %q, want %q", tc.name, out.String(), w)
			}
		}
	}
}

// With no daemon to ask, an OpenCode or agy prompt prints nothing (the hook fails, like Claude's): the prompt stays on
// the screen.
func TestAPromptWithNoDaemonToAskIsLeftOnTheScreen(t *testing.T) {
	for _, tc := range []struct{ kind, event, in string }{{"agy", "AskQuestion", agyAsk}, {"opencode", "question-request", ocQuestion}, {"opencode", "permission-request", ocPermission}} {
		_, o := setup(t)
		var out bytes.Buffer
		o.Kind, o.Event, o.Stdout, o.Stdin, o.PermissionRedial = tc.kind, tc.event, &out, strings.NewReader(tc.in), -1 // no redial: the daemon is not coming back
		if err := Run(o); err == nil || out.Len() != 0 {
			t.Errorf("%s %s: err %v, printed %q", tc.kind, tc.event, err, out.String())
		}
	}
}
