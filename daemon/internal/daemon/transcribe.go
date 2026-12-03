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

	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Speech to text. One client speaks the OpenAI-style `POST <base>/audio/transcriptions` (multipart: file, model,
// response_format, language), which Groq, OpenAI and the self-hosted servers (faster-whisper-server, whisper.cpp's
// server, LocalAI) all answer: the user picks the service with the `transcribe.*` settings, and a local model is a
// `custom` server on this machine, with no second code path. The API key is an `env` secret of the knowledge store,
// opened here and sent only as the Authorization header of this one request; it is never given to an agent.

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
// secrets, so another host says so instead of sending without one.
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
	t, err := d.transcribeConfig(ctx, d.store.Read(ctx))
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
func (d *Daemon) TranscribeAudio(ctx context.Context, req *connect.Request[v1.TranscribeAudioRequest]) (*connect.Response[v1.TranscribeAudioResponse], error) {
	res, err := d.transcribe(ctx, req.Msg.Name, req.Msg.Data)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.TranscribeAudioResponse{Text: res.Text, Language: res.Language}), nil
}

var errNoSpeech = errors.New("no speech was found")

// refusedByService marks an error that is the transcription service's own 400 or 422 about the audio it was sent (too
// short, unreadable), as opposed to a setting of ours that is wrong.
type refusedByService struct{ error }
