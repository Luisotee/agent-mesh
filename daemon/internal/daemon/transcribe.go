package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Speech to text. One client speaks the OpenAI-style `POST <base>/audio/transcriptions` (multipart: file, model,
// response_format, language), which Groq, OpenAI and the self-hosted servers (faster-whisper-server, whisper.cpp's
// server, LocalAI) all answer: the user picks the service with the `transcribe.*` settings, and a local model is a
// `custom` server on this machine, with no second code path. The API key is an `env` secret of the knowledge store,
// opened here and sent only as the Authorization header of this one request; it is never given to an agent.
//
// Every request carries a vocabulary `prompt` (`transcriptionPrompt`, built from `transcribe.vocabulary`, the
// agent-mesh built-ins, the models the settings know, project names and live agents' titles, trimmed to fit); a
// service that refuses it is asked once more without it.
//
// A host that is not the knowledge home does not hold the key: with `transcribe.key_secret` set it forwards the audio
// to the home over its owned host link (`forwardTranscribe`), and the home transcribes with its own `transcribe.*`
// settings.

const (
	transcribeTimeout = 4 * time.Minute // a segment is at most 10 MB: a few minutes of audio at the slowest service
	transcribeBodyMax = 8 << 20         // the most of an answer read
	maxVoiceAudio     = 10 << 20        // a voice message or a recording segment, like an attachment
	groqBase          = "https://api.groq.com/openai/v1"
	groqModel         = "whisper-large-v3"
	openaiBase        = "https://api.openai.com/v1"
	openaiModel       = "whisper-1"
)

// spokenSegment is one stretch of speech a service timed, in seconds from the start of the audio sent.
type spokenSegment struct {
	Start        float64 `json:"start"`
	End          float64 `json:"end"`
	Text         string  `json:"text"`
	NoSpeechProb float64 `json:"no_speech_prob"`
	Speaker      string  `json:"speaker,omitempty"` // when the service told the speakers apart
}

// spoken is what a service heard.
type spoken struct {
	Text     string          `json:"text"`
	Language string          `json:"language"`
	Segments []spokenSegment `json:"segments"`
	// Note says why diarization was asked for and not done (empty when it was done, or not asked for).
	Note string `json:"note,omitempty"`
}

// transcribeOpts is what one request asks beyond the audio.
type transcribeOpts struct {
	// language is the language of this request when langSet: a code, or "auto" for the service to detect it. Without
	// langSet the `transcribe.language` setting (the recordings' language) applies.
	language string
	langSet  bool
	// diarize asks the service to tell the speakers apart; clips are speakers already heard (at most four).
	diarize bool
	clips   []speakerClip
}

// speakerClip is a short clip of one speaker (label, wav bytes) that keeps a label across segments.
type speakerClip struct {
	label string
	data  []byte
}

// transcribeTarget is where one request goes: the endpoint, the model and the key (empty for none).
type transcribeTarget struct {
	endpoint string
	model    string
	key      []byte
	language string
	// diarizeModel is the model that separates speakers ("" when the host has none or its provider cannot).
	diarizeModel string
	diarizeWhy   string // why there is none, when diarization was asked for
	// prompt is the vocabulary hint sent with the request (`transcriptionPrompt`); "" sends none.
	prompt string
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
func (d *Daemon) transcribeConfig(ctx context.Context, r store.Reader, opts transcribeOpts) (*transcribeTarget, error) {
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
	l := opts.language
	if !opts.langSet {
		l, _ = d.settingString(r, "transcribe.language")
	}
	if l = strings.ToLower(strings.TrimSpace(l)); l != "" && l != "auto" {
		t.language = l
	}
	if opts.diarize {
		dm, _ := d.settingString(r, "transcribe.diarize_model")
		switch dm = strings.TrimSpace(dm); {
		case dm == "":
			t.diarizeWhy = "diarization is off: transcribe.diarize_model is empty"
		case provider == "groq":
			t.diarizeWhy = "diarization is not available: Groq's models cannot tell speakers apart (use `openai` or a `custom` server for transcribe.diarize_model " + dm + ")"
		default:
			t.diarizeModel = dm
		}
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
	t.prompt = d.transcriptionPrompt(ctx, r)
	return t, nil
}

// vocabularyBuiltins are the agent-mesh words dictation must spell right, whatever the host.
var vocabularyBuiltins = []string{
	"agent-mesh", "mesh", "meshd", "Claude Code", "Opus", "Sonnet", "Haiku", "agy", "Antigravity",
	"OpenCode", "OpenCode Go", "Copilot", "Codex", "Cursor", "worker", "lead", "root", "PR",
}

// transcriptionPrompt builds the request's `prompt`: the user's own words first (`transcribe.vocabulary`), then the
// built-ins, the spoken names of the models the settings know, the host's project and super project names, and its
// live agents' titles. It never fails a dictation: a source that cannot be read is dropped, and an empty result
// means no `prompt` field is sent at all. Nothing private goes in by construction: no guidance, knowledge notes or
// secrets, only names the user already sees in the apps (an agent title can name a server or client, as written).
func (d *Daemon) transcriptionPrompt(ctx context.Context, r store.Reader) string {
	var terms []string
	if v, _ := d.settingString(r, "transcribe.vocabulary"); v != "" {
		// Comma-separated by the setting's contract, but newlines and semicolons split too: a vocabulary pasted
		// without commas is still the user's words, and an over-long one is cut, never dropped whole.
		for _, w := range strings.FieldsFunc(v, func(c rune) bool { return c == ',' || c == ';' || c == '\n' || c == '\r' }) {
			terms = append(terms, truncRunes(strings.TrimSpace(w), 80))
		}
	}
	terms = append(terms, vocabularyBuiltins...)
	terms = append(terms, d.vocabularyModelWords(r)...)
	if paths, used, _, err := d.projectPaths(ctx); err == nil {
		// Most recently used first (projectPaths ranges over a map), and folders that are gone — or the daemon's
		// own recordings scratch project — are not vocabulary.
		slices.SortFunc(paths, func(a, b string) int {
			if c := used[b].Compare(used[a]); c != 0 {
				return c
			}
			return strings.Compare(strings.ToLower(filepath.Base(a)), strings.ToLower(filepath.Base(b)))
		})
		recordings := filepath.Join(d.paths.Dir, "recordings-project")
		paths = slices.DeleteFunc(paths, func(p string) bool {
			if _, err := os.Stat(p); err != nil {
				return true
			}
			return d.isSetupFolder(p) || d.isGroupFolder(p) || filepath.Clean(p) == recordings
		})
		for _, p := range paths {
			terms = append(terms, filepath.Base(p))
		}
	}
	if v, err := d.Setting(r, "projects.groups"); err == nil {
		if groups, ok := v.(map[string]any); ok {
			names := make([]string, 0, len(groups))
			for name := range groups {
				names = append(names, name)
			}
			slices.Sort(names)
			terms = append(terms, names...)
		}
	}
	if agents, err := r.ListAgents(""); err == nil {
		for _, a := range agents {
			if !hasProcess(a) {
				continue
			}
			terms = append(terms, firstNonEmpty(a.Title, a.Name))
		}
	}
	return joinVocabulary(terms)
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// vocabularyModelWords are the names a user would actually say for the models the settings know: the effective
// chain and reviewer-slot values and the `models.facts` keys, reduced to their spoken family words (Ember and
// Muse from `muse-ember-1.1-free`, Flash from `hy4-flash-free`, Hydrogen from a Gemini id) — never the raw id,
// which wastes the prompt's small budget and is never said aloud.
func (d *Daemon) vocabularyModelWords(r store.Reader) []string {
	var ids []string
	for _, l := range settings.DefaultLeaves() {
		if l.Type != settings.Chain && l.Type != settings.Slots {
			continue
		}
		if v, err := d.Setting(r, l.Key); err == nil {
			collectStrings(v, &ids)
		}
	}
	if v, ok := d.rawSetting(r, "models.facts"); ok {
		if facts, ok2 := v.(map[string]any); ok2 {
			keys := make([]string, 0, len(facts))
			for k := range facts {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			ids = append(ids, keys...)
		}
	}
	var out []string
	for _, id := range ids {
		out = append(out, spokenModelWords(id)...)
	}
	return out
}

// collectStrings gathers every string in a setting's decoded value, in order.
func collectStrings(v any, out *[]string) {
	switch t := v.(type) {
	case string:
		*out = append(*out, t)
	case []any:
		for _, e := range t {
			collectStrings(e, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			collectStrings(t[k], out)
		}
	}
}

// spokenModelWords shrinks one model id to the words of it a person says. Provider/host prefixes, version numbers
// and tier suffixes ("free") are dropped; a Hunyuan guess (`hy4-…`) is named Hunyuan.
func spokenModelWords(id string) []string {
	m := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	if i := strings.LastIndex(m, ":"); i >= 0 {
		m = m[i+1:]
	}
	var out []string
	if hasHy(m) {
		out = append(out, "Hunyuan")
	}
	var word strings.Builder
	flush := func() {
		w := word.String()
		word.Reset()
		if len(w) < 3 || w == "free" || w == "auto" || w == "contributor" || w == "the" {
			return
		}
		out = append(out, spokenWord(w))
	}
	for _, ch := range m {
		if unicode.IsLetter(ch) {
			word.WriteRune(ch)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// spokenWord cases a family word the way it is written (DeepSeek, OpenAI, GPT), else plainly capitalised.
func spokenWord(w string) string {
	switch w {
	case "deepseek":
		return "DeepSeek"
	case "openai":
		return "OpenAI"
	case "gpt":
		return "GPT"
	case "glm":
		return "GLM"
	}
	r := []rune(w)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// truncRunes cuts s to at most n runes.
func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return strings.TrimSpace(string(r))
}

// joinVocabulary joins terms into the prompt string: deduped case-insensitively (the first, highest-priority
// spelling wins), empties and over-long terms skipped, and selected in priority order only up to 500 characters —
// a low estimate of Whisper's ~224-token prompt limit — so the lowest-priority sources are what is trimmed, never
// the user's words or the built-ins. The kept terms are then emitted in reverse priority: Whisper's decoder keeps
// the last tokens of an over-long prompt, so the user's words go last and survive any truncation a hosted service
// does instead of being cut first.
func joinVocabulary(terms []string) string {
	seen := map[string]bool{}
	var out []string
	n := 0
	for _, term := range terms {
		term = strings.TrimSpace(term)
		if term == "" || len(term) > 80 {
			continue
		}
		key := strings.ToLower(term)
		if seen[key] {
			continue
		}
		seen[key] = true
		add := len(term)
		if len(out) > 0 {
			add += 2 // ", "
		}
		if n+add > 500 {
			break
		}
		n += add
		out = append(out, term)
	}
	slices.Reverse(out)
	return strings.Join(out, ", ")
}

// transcribe sends audio to the service and returns what it heard. The key stays out of every error text.
func (d *Daemon) transcribe(ctx context.Context, name string, data []byte, opts transcribeOpts) (*spoken, error) {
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
			if !opts.langSet { // the home answers with its own dictation language for a request without one
				l, _ := d.settingString(r, "transcribe.language")
				if l = strings.ToLower(strings.TrimSpace(l)); l == "" {
					l = "auto"
				}
				opts.language, opts.langSet = l, true
			}
			return d.forwardTranscribe(ctx, h, name, data, opts) // name is the audio's file name: never the key's name
		}
	}
	t, err := d.transcribeConfig(ctx, r, opts)
	if err != nil {
		return nil, err
	}
	var out *spoken
	var status int
	note := ""
	if t.diarizeModel != "" {
		out, status, err = transcribeOnce(ctx, t, name, data, "diarized_json", opts.clips)
		if err != nil && (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity || status == http.StatusNotFound) {
			// A server that does not know the model or the format: the plain transcript, with the reason.
			note = "diarization failed, so this part is not separated: " + errText(err)
			out = nil
		}
		if err != nil && note == "" {
			return nil, err
		}
	} else {
		note = t.diarizeWhy
	}
	if out == nil {
		t.diarizeModel = ""
		out, status, err = transcribeOnce(ctx, t, name, data, "verbose_json", nil)
		if err != nil && status == http.StatusBadRequest {
			// A server that has no verbose_json (some local ones) is asked again for the plain answer: no timings.
			out, _, err = transcribeOnce(ctx, t, name, data, "json", nil)
		}
		if err != nil {
			return nil, err
		}
		out.Note = note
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
func (d *Daemon) forwardTranscribe(ctx context.Context, h *v1.Host, name string, data []byte, opts transcribeOpts) (*spoken, error) {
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
	req := &v1.TranscribeAudioRequest{Name: name, Data: data, Language: opts.language, Diarize: opts.diarize}
	for _, c := range opts.clips {
		req.Speakers = append(req.Speakers, &v1.SpeakerClip{Label: c.label, Name: c.label, Data: c.data})
	}
	resp, err := c.Mesh.TranscribeAudio(cctx, connect.NewRequest(req))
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
	out := &spoken{Text: resp.Msg.Text, Language: resp.Msg.Language, Note: resp.Msg.DiarizationNote}
	for _, s := range resp.Msg.Segments {
		out.Segments = append(out.Segments, spokenSegment{Start: s.Start, End: s.End, Text: s.Text, NoSpeechProb: s.NoSpeechProb, Speaker: s.Speaker})
	}
	return out, nil
}

// transcribeOnce makes one request and returns the HTTP status with an error for a non-200. A service that
// refuses the vocabulary `prompt` (400 or 422) is asked once more, without it, so the hint never fails a
// dictation; every other refusal stands as it is.
func transcribeOnce(ctx context.Context, t *transcribeTarget, name string, data []byte, format string, clips []speakerClip) (*spoken, int, error) {
	out, status, err := transcribeOncePrompt(ctx, t, name, data, format, clips, t.prompt)
	if err != nil && t.prompt != "" && (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) {
		return transcribeOncePrompt(ctx, t, name, data, format, clips, "")
	}
	return out, status, err
}

func transcribeOncePrompt(ctx context.Context, t *transcribeTarget, name string, data []byte, format string, clips []speakerClip, prompt string) (*spoken, int, error) {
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
	model := t.model
	if t.diarizeModel != "" {
		model = t.diarizeModel
	}
	fields := [][2]string{{"model", model}, {"response_format", format}, {"temperature", "0"}}
	if t.diarizeModel != "" {
		// A diarizing model needs chunking over 30 s; the clips are the speakers of the segments before this one.
		fields = append(fields, [2]string{"chunking_strategy", "auto"})
		for _, c := range clips {
			fields = append(fields, [2]string{"known_speaker_names[]", c.label},
				[2]string{"known_speaker_references[]", "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(c.data)})
		}
	}
	if t.language != "" {
		fields = append(fields, [2]string{"language", t.language})
	}
	if prompt != "" {
		fields = append(fields, [2]string{"prompt", prompt})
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
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	if a := auth.ActorFrom(ctx); a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
		if _, err := d.knowledgeCaller(ctx, d.store.Read(ctx), false); err != nil {
			return nil, err
		}
	}
	opts := transcribeOpts{diarize: req.Msg.Diarize}
	for _, c := range req.Msg.Speakers {
		if len(opts.clips) < 4 && len(c.Data) > 0 && len(c.Data) <= maxVoiceAudio {
			opts.clips = append(opts.clips, speakerClip{label: c.Label, data: c.Data})
		}
	}
	lang, err := d.dictationLanguage(ctx, req.Msg)
	if err != nil {
		return nil, err
	}
	opts.language, opts.langSet = lang, true
	res, err := d.transcribe(ctx, req.Msg.Name, req.Msg.Data, opts)
	if err != nil {
		var ce *connect.Error
		var refused *refusedByService
		if errors.As(err, &ce) && errors.As(err, &refused) {
			ce.Meta().Set(refusedHeader, "1")
		}
		return nil, err
	}
	out := &v1.TranscribeAudioResponse{Text: res.Text, Language: res.Language, DiarizationNote: res.Note}
	for _, s := range res.Segments {
		out.Segments = append(out.Segments, &v1.TranscribedSegment{Start: s.Start, End: s.End, Text: s.Text, NoSpeechProb: s.NoSpeechProb, Speaker: s.Speaker})
	}
	return connect.NewResponse(out), nil
}

var errNoSpeech = errors.New("no speech was found")

// refusedByService marks an error that is the transcription service's own 400 or 422 about the audio it was sent (too
// short, unreadable), as opposed to a setting of ours that is wrong.
type refusedByService struct{ error }
