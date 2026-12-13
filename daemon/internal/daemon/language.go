package daemon

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
)

// The language a user dictates in. Three levels, nearest first: the agent's own (`Agent.language`), its run's
// (`Run.language`), the host's `transcribe.dictation_language` (default English: the user talks to agents in English,
// never auto unless they say so). `auto` is a value at any level and means the service detects the language.
// A recording has its own setting, `transcribe.language` (recordings.go).

var languageCode = regexp.MustCompile(`^[a-z]{2,3}(-[a-z]{2,4})?$`)

// cleanLanguage is a language as it is kept: "" (none), "auto", or a lower-case ISO-639 code with an optional region.
func cleanLanguage(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "auto" || languageCode.MatchString(s) {
		return s, nil
	}
	return "", invalid("language %q: an ISO-639-1 code such as en or pt, auto, or empty to clear it", s)
}

// dictationLanguage is the language a voice message is transcribed in: the request's own, else the agent's, else its
// run's, else the setting. A host that forwards to the home (an owned host's call) names the language itself and
// nothing else: the agent and run of another host mean nothing here.
func (d *Daemon) dictationLanguage(ctx context.Context, req *v1.TranscribeAudioRequest) (string, error) {
	lang, err := cleanLanguage(req.Language)
	if err != nil {
		return "", err
	}
	if lang != "" {
		return lang, nil
	}
	r := d.store.Read(ctx)
	if a := auth.ActorFrom(ctx); a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		runID := req.RunId
		if req.AgentId != "" {
			if ag, err := d.FindAgent(r, auth.ActorFrom(ctx), req.AgentId); err == nil {
				if ag.Language != "" {
					return ag.Language, nil
				}
				runID = ag.RunId
			}
		}
		if runID != "" {
			if run, err := r.GetRun(runID); err == nil && run.Language != "" {
				return run.Language, nil
			}
		}
	}
	v, _ := d.settingString(r, "transcribe.dictation_language")
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		v = "en"
	}
	return v, nil
}

// SetLanguage sets the language the user dictates in for a run or one of its agents, and tells the apps by an event.
func (d *Daemon) SetLanguage(ctx context.Context, req *connect.Request[v1.SetLanguageRequest]) (*connect.Response[v1.SetLanguageResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m := req.Msg
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) && m.RunId != "" && m.RunId != a.RunId {
		return nil, denied("an agent sets the language only for its own run")
	}
	lang, err := cleanLanguage(m.Language)
	if err != nil {
		return nil, err
	}
	if (m.RunId == "") == (m.Agent == "") {
		return nil, invalid("name a run (--run-id) or an agent (--agent), one of the two")
	}
	out := &v1.SetLanguageResponse{}
	var agent *v1.Agent
	if m.Agent != "" {
		if agent, err = d.FindAgent(d.store.Read(ctx), auth.ActorFrom(ctx), m.Agent); err != nil {
			return nil, err
		}
	}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetLanguageProcedure, out, func(t *store.Tx) error {
		if agent != nil {
			cur, err := t.GetAgent(agent.Id)
			if errors.Is(err, store.ErrNotFound) {
				return notFound("no agent %q", m.Agent)
			}
			if err != nil {
				return err
			}
			if cur.Language != lang {
				cur.Language = lang
				if err := t.PutAgent(cur); err != nil {
					return err
				}
				if _, err := t.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_LanguageChanged{LanguageChanged: &v1.LanguageChanged{Language: lang}}}); err != nil {
					return err
				}
			}
			out.Agent = cur
			return nil
		}
		run, err := t.GetRun(m.RunId)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no run %q", m.RunId)
		}
		if err != nil {
			return err
		}
		if run.Language != lang {
			run.Language = lang
			if err := t.UpdateRun(run); err != nil {
				return err
			}
			if _, err := t.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_LanguageChanged{LanguageChanged: &v1.LanguageChanged{Language: lang}}}); err != nil {
				return err
			}
		}
		out.Run = run
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}
