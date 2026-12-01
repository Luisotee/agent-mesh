package opencode

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// props reads the `properties` of a captured event (testdata/*-1.19.6.json, scrubbed, from a live 1.19.6 session).
func props(t *testing.T, file string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	return ev.Properties
}

func TestPermissionSummaryOfTheCapturedEvent(t *testing.T) {
	if got := PermissionSummary(props(t, "permission-asked-1.19.6.json")); got != "echo perm-ok" {
		t.Fatalf("summary = %q", got)
	}
	// A path permission has no command: its patterns, one to a line.
	if got := PermissionSummary(json.RawMessage(`{"permission":"edit","patterns":["a.go","b/c.go"],"metadata":{}}`)); got != "a.go\nb/c.go" {
		t.Fatalf("summary = %q", got)
	}
	if got := PermissionSummary(json.RawMessage(`not json`)); got != "" {
		t.Fatalf("summary of junk = %q", got)
	}
}

func TestParseQuestionsOfTheCapturedEvent(t *testing.T) {
	qs := ParseQuestions(props(t, "question-asked-1.19.6.json"))
	if len(qs) != 1 || qs[0].Question != "Pick a fruit?" || qs[0].Header != "Fruit" || qs[0].MultiSelect {
		t.Fatalf("questions = %v", qs)
	}
	if len(qs[0].Options) != 2 || qs[0].Options[0].Label != "Apple" || qs[0].Options[0].Description != "red" {
		t.Fatalf("options = %v", qs[0].Options)
	}
}

func TestParseQuestionsRefusesWhatCannotBeAnswered(t *testing.T) {
	for name, in := range map[string]string{
		"none":         `{"questions":[]}`,
		"no text":      `{"questions":[{"question":" ","options":[{"label":"a"}]}]}`,
		"no options":   `{"questions":[{"question":"q","options":[]}]}`,
		"empty label":  `{"questions":[{"question":"q","options":[{"label":""}]}]}`,
		"same label":   `{"questions":[{"question":"q","options":[{"label":"a"},{"label":"a"}]}]}`,
		"same text":    `{"questions":[{"question":"q","options":[{"label":"a"}]},{"question":"q","options":[{"label":"a"}]}]}`,
		"not an event": `[1]`,
	} {
		if qs := ParseQuestions([]byte(in)); qs != nil {
			t.Errorf("%s: got %v, want nil", name, qs)
		}
	}
}

func TestReconstructAnswers(t *testing.T) {
	qs := []*agentmeshv1.PromptQuestion{
		{Question: "one", Options: []*agentmeshv1.PromptOption{{Label: "Apple"}, {Label: "Banana"}}},
		{Question: "many", MultiSelect: true, Options: []*agentmeshv1.PromptOption{{Label: "x"}, {Label: "y, z"}, {Label: "w"}}},
		{Question: "other", MultiSelect: true, Options: []*agentmeshv1.PromptOption{{Label: "x"}}},
	}
	got := ReconstructAnswers(qs, map[string]string{"one": "Apple", "many": "x, y, z, w", "other": "x, my own, text"})
	want := [][]string{{"Apple"}, {"x", "y, z", "w"}, {"x", "my own, text"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("answers = %v, want %v", got, want)
	}
}

func decode(t *testing.T, session, payload string) []*adapterv1.AgentEvent {
	t.Helper()
	res, err := New().DecodeHook(context.Background(), connect.NewRequest(&adapterv1.DecodeHookRequest{
		SessionId: session, EventName: "permission-ended", Payload: []byte(payload)}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.Events
}

func TestPermissionEndedIsActivityOfTheAgentsOwnSession(t *testing.T) {
	evs := decode(t, "ses_0001", `{"event":"permission-ended","sessionID":"ses_0001","requestID":"per_0001"}`)
	if len(evs) != 1 || evs[0].GetActivity() == nil {
		t.Fatalf("events = %v, want one Activity", evs)
	}
	if evs := decode(t, "ses_0001", `{"event":"permission-ended","sessionID":"ses_child"}`); len(evs) != 0 {
		t.Fatalf("a child session's event made %v", evs)
	}
}

func TestAbortedMessageFixtureIsAnIdleEnd(t *testing.T) {
	b, err := os.ReadFile("testdata/message-aborted-1.19.6.json")
	if err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Properties struct {
			SessionID string `json:"sessionID"`
			Error     struct {
				Name string `json:"name"`
				Data struct {
					Message string `json:"message"`
				} `json:"data"`
			} `json:"error"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"event": "error", "sessionID": ev.Properties.SessionID,
		"error": map[string]any{"name": ev.Properties.Error.Name, "message": ev.Properties.Error.Data.Message}})
	res, err := New().DecodeHook(context.Background(), connect.NewRequest(&adapterv1.DecodeHookRequest{
		SessionId: ev.Properties.SessionID, EventName: "error", Payload: payload}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Msg.Events) != 1 || res.Msg.Events[0].GetTurnEnded() == nil {
		t.Fatalf("an interrupt made %v, want one TurnEnded", res.Msg.Events)
	}
}
