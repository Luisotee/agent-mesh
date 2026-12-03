package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Speech to text. One client speaks the OpenAI-style `POST <base>/audio/transcriptions` (multipart: file, model,
// response_format, language), which Groq, OpenAI and the self-hosted servers (faster-whisper-server, whisper.cpp's
// server, LocalAI) all answer: the user picks the service with the `transcribe.*` settings, and a local model is a
// `custom` server on this machine, with no second code path. The API key is an `env` secret of the knowledge store,
// opened here and sent only as the Authorization header of this one request; it is never given to an agent.
//
// A host that is not the knowledge home does not hold the key: with `transcribe.key_secret` set it forwards the audio
// to the home over its owned host link (`forwardTranscribe`), and the home transcribes with its own `transcribe.*`
// settings.

const (
	transcribeTimeout = 4 * time.Minute // a segment is at most 10 MB: a few minutes of audio at the slowest service
	transcribeBodyMax = 8 << 20         // the most of an answer read
	maxVoiceAudio     = 10 << 20        // a voice message or a recording segment, like an attachment
	groqBase          = "https://api.groq.com/openai/v1"
	groqModel         = "whisper-large-v3-turbo"
	openaiBase        = "https://api.openai.com/v1"
	openaiModel       = "whisper-1"
)

// spokenSegment is one stretch of speech a service timed, in seconds from the start of the audio sent.
type spokenSegment struct {
	Start        float64 `json:"start"`
	End          float64 `json:"end"`
	Text         string  `json:"text"`
	NoSpeechProb float64 `json:"no_speech_prob"`
}

// spoken is what a service heard.
type spoken struct {
	Text     string          `json:"text"`
	Language string          `json:"language"`
	Segments []spokenSegment `json:"segments"`
}

// transcribeTarget is where one request goes: the endpoint, the model and the key (empty for none).
type transcribeTarget struct {
	endpoint string
	model    string
	key      []byte
	language string
}

var audioExt = map[string]string{".webm": "audio/webm", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".m4a": "audio/mp4",
	".mp4": "audio/mp4", ".mp3": "audio/mpeg", ".mpga": "audio/mpeg", ".mpeg": "audio/mpeg", ".wav": "audio/wav", ".flac": "audio/flac"}

// audioName is the file name sent to the service, which reads the container from its extension: the client's own
// extension when it is a known audio one, else .webm.
func audioName(name string) string {
	ext := strings.ToLower(fileExt(name))
	if _, ok := audioExt[ext]; !ok {
		ext = ".webm"
	}
	return "audio" + ext
}

// fileExt is the extension of a client's file name, or "" when it is not a plain one (letters and digits).
func fileExt(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i < 0 || !attachmentExt.MatchString(name[i:]) {
		return ""
	}
	return name[i:]
}

// transcribeConfig reads the settings into a target. The key is opened only here: only the knowledge home holds
// secrets, so another host never gets this far with a key set (`transcribe` forwards to the home first); the refusal
// is the guard that never sends without one.
func (d *Daemon) transcribeConfig(ctx context.Context, r store.Reader) (*transcribeTarget, error) {
	provider, err := d.settingString(r, "transcribe.provider")
	if err != nil {
		return nil, err
	}
	t := &transcribeTarget{}
	switch provider {
	case "groq":
		t.endpoint, t.model = groqBase, groqModel
	case "openai":
		t.endpoint, t.model = openaiBase, openaiModel
	case "custom":
		raw, err := d.settingString(r, "transcribe.url")
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, failedPrecondition("transcribe.provider is custom but transcribe.url is %q: set it to the base URL of a speech-to-text server (`mesh set transcribe.url http://localhost:8000/v1`)", raw)
		}
		t.endpoint, t.model = strings.TrimRight(u.String(), "/"), openaiModel
	default:
		return nil, invalid("transcribe.provider %q: groq, openai or custom", provider)
	}
	if m, _ := d.settingString(r, "transcribe.model"); strings.TrimSpace(m) != "" {
		t.model = strings.TrimSpace(m)
	}
	l, _ := d.settingString(r, "transcribe.language")
	if l = strings.ToLower(strings.TrimSpace(l)); l != "" && l != "auto" {
		t.language = l
	}
	if name, _ := d.settingString(r, "transcribe.key_secret"); strings.TrimSpace(name) != "" {
		name = strings.TrimSpace(name)
		local, h, err := d.knowledgeHome(r)
		if err != nil {
			return nil, err
		}
		if !local {
			return nil, failedPrecondition("the transcription key is kept on %s: transcribe there (an app connected to it), or set transcribe.key_secret to nothing on this host for a server that needs no key", h.Name)
		}
		info, val, err := d.openSecret(r, name)
		if err != nil {
			return nil, err
		}
		defer val.wipe()
		if info.Kind != "env" {
			return nil, failedPrecondition("transcribe.key_secret %q is a %s secret: it must be an env secret that holds the API key", name, info.Kind)
		}
		t.key = bytes.TrimSpace(append([]byte(nil), val.expose()...))
	}
	return t, nil
}

// transcribe sends audio to the service and returns what it heard. The key stays out of every error text.
func (d *Daemon) transcribe(ctx context.Context, name string, data []byte) (*spoken, error) {
	if len(data) == 0 {
		return nil, invalid("the audio is empty")
	}
	if len(data) > maxVoiceAudio {
		return nil, invalid("audio is at most 10 MB: send a shorter piece")
	}
	r := d.store.Read(ctx)
	if keyName, _ := d.settingString(r, "transcribe.key_secret"); strings.TrimSpace(keyName) != "" {
		if local, h, err := d.knowledgeHome(r); err != nil {
			return nil, err
		} else if !local {
			return d.forwardTranscribe(ctx, h, name, data) // name is the audio's file name: never the key's name
		}
	}
	t, err := d.transcribeConfig(ctx, r)
	if err != nil {
		return nil, err
	}
	out, status, err := transcribeOnce(ctx, t, name, data, "verbose_json")
	if err != nil && status == http.StatusBadRequest {
		// A server that has no verbose_json (some local ones) is asked again for the plain answer: no timings.
		out, _, err = transcribeOnce(ctx, t, name, data, "json")
	}
	if err != nil {
		return nil, err
	}
	out.Text = strings.TrimSpace(out.Text)
	if out.Language == "" {
		out.Language = t.language
	}
	if len(out.Segments) == 0 && out.Text != "" {
		out.Segments = []spokenSegment{{Text: out.Text}}
	}
	return out, nil
}

// refusedHeader marks, on an error the home answers, that the transcription service itself refused the audio (the
// `refusedByService` case), so the forwarding host can tell a tiny segment it refused from a setting that is wrong.
const refusedHeader = "Mesh-Refused-By-Service"

// forwardTranscribe sends the audio to the knowledge home and returns what its `TranscribeAudio` answers. The call
// carries the audio and its file name and nothing else: never a secret name, a URL or a model of this host. The home
// transcribes with its own `transcribe.*` settings (provider, URL, model, language and key), so a linked host cannot
// make the home send any secret of its own to any address; the home also refuses the call unless this host is marked
// as owned there (`knowledgeCaller`). The call is bounded as `forwardSudo` is: a dial of 30 s, then two requests of
// the service (verbose_json, then json) and a margin.
func (d *Daemon) forwardTranscribe(ctx context.Context, h *v1.Host, name string, data []byte) (*spoken, error) {
	// A link that does not answer is Unavailable, as a service that does not answer is, so a recording's segment is
	// tried again; the text is knowledgeUnreachable's.
	unreachable := func(cause error) error {
		err := d.knowledgeUnreachable(h, cause)
		var ce *connect.Error
		if errors.As(err, &ce) {
			err = errors.New(ce.Message())
		}
		return connect.NewError(connect.CodeUnavailable, err)
	}
	route, token, err := d.hostRoute(h)
	if err != nil {
		return nil, unreachable(err)
	}
	dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
	c, err := remote.Dial(dctx, route, token)
	dcancel()
	if err != nil {
		return nil, unreachable(err)
	}
	defer c.HTTP.CloseIdleConnections()
	cctx, cancel := context.WithTimeout(ctx, 2*transcribeTimeout+forwardWaitMargin)
	defer cancel()
	resp, err := c.Mesh.TranscribeAudio(cctx, connect.NewRequest(&v1.TranscribeAudioRequest{Name: name, Data: data}))
	if err != nil {
		var ce *connect.Error
		if !errors.As(err, &ce) {
			return nil, err
		}
		if !connect.IsWireError(err) {
			if ce.Code() == connect.CodeUnavailable || ce.Code() == connect.CodeDeadlineExceeded {
				return nil, unreachable(err) // the link, not the home, did not answer
			}
			return nil, err
		}
		// The home answered with an error of its own: say which host's settings it is about.
		var wrapped error = fmt.Errorf("on %s: %s", h.Name, ce.Message())
		if ce.Meta().Get(refusedHeader) != "" {
			wrapped = &refusedByService{wrapped}
		}
		return nil, connect.NewError(ce.Code(), wrapped)
	}
	d.kstate.seen(d.now())
	out := &spoken{Text: resp.Msg.Text, Language: resp.Msg.Language}
	for _, s := range resp.Msg.Segments {
		out.Segments = append(out.Segments, spokenSegment{Start: s.Start, End: s.End, Text: s.Text, NoSpeechProb: s.NoSpeechProb})
	}
	return out, nil
}

// transcribeOnce makes one request and returns the HTTP status with an error for a non-200.
func transcribeOnce(ctx context.Context, t *transcribeTarget, name string, data []byte, format string) (*spoken, int, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	file := audioName(name)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, file))
	h.Set("Content-Type", audioExt[fileExt(file)])
	part, err := mw.CreatePart(h)
	if err != nil {
		return nil, 0, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, 0, err
	}
	fields := [][2]string{{"model", t.model}, {"response_format", format}, {"temperature", "0"}}
	if t.language != "" {
		fields = append(fields, [2]string{"language", t.language})
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return nil, 0, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, 0, err
	}
	rctx, cancel := context.WithTimeout(ctx, transcribeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, t.endpoint+"/audio/transcriptions", &body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "agent-mesh")
	if len(t.key) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(t.key))
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		// net/http's error holds the URL, never a header: the key is not in it.
		return nil, 0, connect.NewError(connect.CodeUnavailable, fmt.Errorf("the transcription service did not answer: %v", err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, transcribeBodyMax))
	if err != nil {
		return nil, resp.StatusCode, connect.NewError(connect.CodeUnavailable, fmt.Errorf("reading the transcription: %v", err))
	}
	if resp.StatusCode != http.StatusOK {
		code := connect.CodeUnavailable
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = connect.CodeFailedPrecondition
		case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge:
			code = connect.CodeInvalidArgument
		}
		msg := fmt.Errorf("the transcription service said %d: %s", resp.StatusCode, lastChars(strings.TrimSpace(string(raw)), 240))
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusRequestEntityTooLarge {
			return nil, resp.StatusCode, connect.NewError(code, &refusedByService{msg}) // the service's own refusal of this audio, not a setting of ours
		}
		return nil, resp.StatusCode, connect.NewError(code, msg)
	}
	out := &spoken{}
	if format == "text" || !json.Valid(raw) {
		out.Text = string(raw)
		return out, resp.StatusCode, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, resp.StatusCode, connect.NewError(connect.CodeUnavailable, fmt.Errorf("the transcription service sent something unreadable: %v", err))
	}
	return out, resp.StatusCode, nil
}

// TranscribeAudio turns a voice message into text. The audio is sent to the service and dropped: nothing is stored.
// An owned host's link calls it too, for a host that is not the knowledge home (`forwardTranscribe`): the audio is
// transcribed with this host's own settings, and only an owned host of the home may ask, as for the other knowledge
// calls.
func (d *Daemon) TranscribeAudio(ctx context.Context, req *connect.Request[v1.TranscribeAudioRequest]) (*connect.Response[v1.TranscribeAudioResponse], error) {
	if a := auth.ActorFrom(ctx); a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
		if _, err := d.knowledgeCaller(ctx, d.store.Read(ctx), false); err != nil {
			return nil, err
		}
	}
	res, err := d.transcribe(ctx, req.Msg.Name, req.Msg.Data)
	if err != nil {
		var ce *connect.Error
		var refused *refusedByService
		if errors.As(err, &ce) && errors.As(err, &refused) {
			ce.Meta().Set(refusedHeader, "1")
		}
		return nil, err
	}
	out := &v1.TranscribeAudioResponse{Text: res.Text, Language: res.Language}
	for _, s := range res.Segments {
		out.Segments = append(out.Segments, &v1.TranscribedSegment{Start: s.Start, End: s.End, Text: s.Text, NoSpeechProb: s.NoSpeechProb})
	}
	return connect.NewResponse(out), nil
}

var errNoSpeech = errors.New("no speech was found")

// refusedByService marks an error that is the transcription service's own 400 or 422 about the audio it was sent (too
// short, unreadable), as opposed to a setting of ours that is wrong.
type refusedByService struct{ error }
