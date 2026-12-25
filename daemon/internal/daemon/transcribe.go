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
	"regexp"
	"slices"
	"strconv"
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

// Speech to text. Three request shapes are spoken: the OpenAI-style `POST <base>/audio/transcriptions` (multipart:
// file, model, response_format, language), which Groq, OpenAI and the self-hosted servers (faster-whisper-server,
// whisper.cpp's server, LocalAI) answer; Cloudflare Workers AI's JSON run endpoint (`audio` base64) for Whisper on
// Cloudflare; and Deepgram's pre-recorded `POST /v1/listen` (raw audio body, Token auth) for Nova-3. The user picks
// the service with the `transcribe.*` settings and an ordered fallback chain (`transcribe.fallbacks`, defaulting
// under Groq `whisper-large-v3` to Groq `whisper-large-v3-turbo`). A service at its limit (429, or a quota/rate-limit
// answer) stays out of rotation until its retry-after passes (in memory, keyed by provider, endpoint, model and key
// secret); a request moves at once to the next target, waits a bounded delay for a limited target when no other
// answered (recordings up to `transcribeRecordWait`, device dictation up to `transcribeDictationWait`, forwarded
// calls the wait their caller carries), and a final error names every service tried and why each refused. The API
// key is an `env` secret of the knowledge store, opened here and sent only as the Authorization header of this one
// request; it is never given to an agent, nor written to an error or a log.
//
// Every request carries a vocabulary `prompt` (`transcriptionPrompt`, built from `transcribe.vocabulary`, the
// agent-mesh built-ins, the models the settings know, project names and live agents' titles, trimmed to fit); a
// service that refuses it is asked once more without it.
//
// A host that is not the knowledge home does not hold the keys: with `transcribe.key_secret` set it forwards the
// audio to the home over its owned host link (`forwardTranscribe`), and the home transcribes with its own
// `transcribe.*` settings. A keyless local main target keeps its audio local; a fallback's own `key_secret` is
// opened only on the home, so on another host that fallback is a config error if it is tried.

const (
	transcribeTimeout       = 4 * time.Minute // a segment is at most 10 MB: a few minutes of audio at the slowest service
	transcribeBodyMax       = 8 << 20         // the most of an answer read
	maxVoiceAudio           = 10 << 20        // a voice message or a recording segment, like an attachment
	groqBase                = "https://api.groq.com/openai/v1"
	groqModel               = "whisper-large-v3"
	groqTurboModel          = "whisper-large-v3-turbo"
	openaiBase              = "https://api.openai.com/v1"
	openaiModel             = "whisper-1"
	cloudflareBase          = "https://api.cloudflare.com/client/v4"
	cloudflareModel         = "@cf/openai/whisper-large-v3-turbo"
	deepgramBase            = "https://api.deepgram.com/v1"
	deepgramModel           = "nova-3"
	transcribeRecordWait    = 5 * time.Minute  // how long a recording's segment waits for a limited service
	transcribeDictationWait = 60 * time.Second // how long a device's voice message waits (under Android's 3-minute timeout)
	transcribeDefaultBench  = 60 * time.Second // how long a limited target stays out of rotation when it named no retry-after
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
	// waitMax is the most a single call waits (in total) for a service at a rate or quota limit: recordings get
	// transcribeRecordWait, device dictation transcribeDictationWait. Zero means transcribeDictationWait. A forwarded
	// call carries it to the home in a header, so the home waits no longer than the caller would.
	waitMax time.Duration
}

// effectiveWaitMax is opts.waitMax, or the device dictation budget when unset.
func effectiveWaitMax(d time.Duration) time.Duration {
	if d <= 0 {
		return transcribeDictationWait
	}
	return d
}

// speakerClip is a short clip of one speaker (label, wav bytes) that keeps a label across segments.
type speakerClip struct {
	label string
	data  []byte
}

// transcribeTarget is one place a request can go: its provider kind, the endpoint, the model and the key (empty for none).
type transcribeTarget struct {
	// index is 0 for the main target, 1.. for the fallbacks in order.
	index    int
	provider string
	endpoint string
	model    string
	key      []byte
	// keySecret is the secret's name (never its value), part of the rotation key and nothing sent to a service.
	keySecret string
	language  string
	// diarizeModel is the model that separates speakers ("" when the host has none or its provider cannot).
	diarizeModel string
	diarizeWhy   string // why there is none, when diarization was asked for
	// prompt is the vocabulary hint sent with the request (`transcriptionPrompt`); "" sends none.
	prompt string
	// localSpec holds the resolved local worker/command configuration when provider is "local".
	hasLocal  bool
	localSpec localWhisperSpec
	// configErr is why this fallback could not be built (a missing key, URL or account): the target is skipped and
	// named in the failure, never breaks the main target.
	configErr error
}

// modelFor is the model a request sends: the diarizing one when speakers are asked apart.
func (t *transcribeTarget) modelFor(diarize bool) string {
	if diarize {
		return t.diarizeModel
	}
	return t.model
}

// labelFor is how the target is named to the user and the log: provider and model (and the server for custom); a
// key never appears in it and userinfo is stripped from a custom URL.
func (t *transcribeTarget) labelFor(model string) string {
	if t.provider == "custom" {
		base := "custom"
		if u, err := url.Parse(t.endpoint); err == nil && u.Host != "" {
			u.User = nil
			base += " " + strings.TrimRight(u.String(), "/")
		}
		if model != "" {
			base += " " + model
		}
		return base
	}
	if model == "" {
		return t.provider
	}
	return t.provider + " " + model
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

// cloudflareModelRE is a Workers AI model name that is safe in the request path (`@cf/<author>/<model>`):
// transcribe.model is agent-settable, so anything else could steer a keyed request to another path.
var cloudflareModelRE = regexp.MustCompile(`^@cf/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

func cloudflareModelError(setting, model string) error {
	return failedPrecondition("%s %q is not a Workers AI model name for provider cloudflare: use @cf/<provider>/<model> (for example %s)", setting, model, cloudflareModel)
}

func transcribeProviderCanDiarize(provider string) bool {
	return provider == "openai" || provider == "custom"
}

func transcribeProviderUsesFormats(provider string) bool {
	return provider == "groq" || provider == "openai" || provider == "custom"
}

func transcribeProviderUsesPrompt(provider string) bool {
	return provider != "deepgram"
}

func transcribeNoDiarizeWhy(provider, dm string) string {
	if provider == "groq" {
		return "diarization is not available: Groq's models cannot tell speakers apart (use `openai` or a `custom` server for transcribe.diarize_model " + dm + ")"
	}
	return fmt.Sprintf("diarization is not available: the %s provider cannot tell speakers apart (use `openai` or a `custom` server for transcribe.diarize_model %s)", provider, dm)
}

// openTranscribeKey opens an env secret of the knowledge store holding a transcription API key. Only the knowledge
// home holds secrets; the refusal is the guard that never sends a keyless request where one was named.
func (d *Daemon) openTranscribeKey(r store.Reader, name string) ([]byte, error) {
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
		return nil, failedPrecondition("the transcription key secret %q is a %s secret: it must be an env secret that holds the API key", name, info.Kind)
	}
	return bytes.TrimSpace(append([]byte(nil), val.expose()...)), nil
}

func parseTranscribeURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	return strings.TrimRight(u.String(), "/"), true
}

func (d *Daemon) cloudflareEndpoint(r store.Reader) (string, error) {
	acct, err := d.settingString(r, "transcribe.cloudflare_account")
	if err != nil {
		return "", err
	}
	acct = strings.TrimSpace(acct)
	if acct == "" {
		return "", failedPrecondition("the cloudflare transcription target needs transcribe.cloudflare_account: set your Cloudflare account id (`mesh set transcribe.cloudflare_account <account-id>`)")
	}
	return cloudflareBase + "/accounts/" + url.PathEscape(acct) + "/ai/run", nil
}

// transcribeMainConfig reads the settings into the main target. The key is opened only here and in
// transcribeFallback: only the knowledge home holds secrets, so another host never gets this far with a key set
// (`transcribe` forwards to the home first); the refusal is the guard that never sends without one.
func (d *Daemon) transcribeMainConfig(ctx context.Context, r store.Reader, opts transcribeOpts) (*transcribeTarget, error) {
	provider, err := d.settingString(r, "transcribe.provider")
	if err != nil {
		return nil, err
	}
	provider = strings.TrimSpace(provider)
	t := &transcribeTarget{provider: provider}
	switch provider {
	case "groq":
		t.endpoint, t.model = groqBase, groqModel
	case "openai":
		t.endpoint, t.model = openaiBase, openaiModel
	case "cloudflare":
		ep, err := d.cloudflareEndpoint(r)
		if err != nil {
			return nil, err
		}
		t.endpoint, t.model = ep, cloudflareModel
	case "deepgram":
		t.endpoint, t.model = deepgramBase, deepgramModel
	case "custom":
		raw, err := d.settingString(r, "transcribe.url")
		if err != nil {
			return nil, err
		}
		ep, ok := parseTranscribeURL(raw)
		if !ok {
			return nil, failedPrecondition("transcribe.provider is custom but transcribe.url is %q: set it to the base URL of a speech-to-text server (`mesh set transcribe.url http://localhost:8000/v1`)", raw)
		}
		t.endpoint, t.model = ep, openaiModel
	case "local":
		spec, _, err := d.resolveLocalWhisper(ctx, r, true)
		if err != nil {
			return nil, err
		}
		t.hasLocal = true
		t.localSpec = spec
		t.model = spec.modelLabel
	default:
		return nil, invalid("transcribe.provider %q: one of %s", provider, strings.Join(settings.TranscribeProviders, ", "))
	}
	if provider != "local" {
		if m, _ := d.settingString(r, "transcribe.model"); strings.TrimSpace(m) != "" {
			t.model = strings.TrimSpace(m)
		}
	}
	if provider == "cloudflare" && !cloudflareModelRE.MatchString(t.model) {
		return nil, cloudflareModelError("transcribe.model", t.model)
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
		case !transcribeProviderCanDiarize(provider):
			t.diarizeWhy = transcribeNoDiarizeWhy(provider, dm)
		default:
			t.diarizeModel = dm
		}
	}
	if provider != "local" {
		if name, _ := d.settingString(r, "transcribe.key_secret"); strings.TrimSpace(name) != "" {
			name = strings.TrimSpace(name)
			key, err := d.openTranscribeKey(r, name)
			if err != nil {
				return nil, err
			}
			t.keySecret, t.key = name, key
		}
	}
	return t, nil
}

// transcribeFallback builds one fallback target from an entry of `transcribe.fallbacks`. A bare model name or an
// entry naming no provider (or the main one) inherits the main target's provider, endpoint and key, except that a
// custom fallback naming a different url drops the main key unless the entry names its own key_secret; an entry
// naming another provider stands alone (its own url for custom, its own key_secret, provider defaults).
// diarize_model is never inherited: a fallback separates speakers only when it names one itself. Any fault here
// becomes the target's configErr, so one broken fallback is named and skipped without breaking the main target.
func (d *Daemon) transcribeFallback(ctx context.Context, r store.Reader, main *transcribeTarget, i int, entry any) *transcribeTarget {
	t := &transcribeTarget{provider: main.provider, endpoint: main.endpoint, model: main.model, key: main.key, keySecret: main.keySecret, language: main.language, hasLocal: main.hasLocal, localSpec: main.localSpec}
	var prov, rawURL, model, keyName, diarize string
	switch e := entry.(type) {
	case string:
		model = strings.TrimSpace(e)
	case map[string]any:
		get := func(k string) string { s, _ := e[k].(string); return strings.TrimSpace(s) }
		prov, rawURL, model, keyName, diarize = get("provider"), get("url"), get("model"), get("key_secret"), get("diarize_model")
	default:
		t.configErr = invalid("transcribe.fallbacks[%d] is not a model name or an object", i)
		t.model = main.model
		return t
	}
	if prov == "" || prov == main.provider {
		if model != "" {
			t.model = model
		}
		if t.provider == "custom" && rawURL != "" {
			ep, ok := parseTranscribeURL(rawURL)
			if !ok {
				t.configErr = failedPrecondition("transcribe.fallbacks[%d].url %q: an http:// or https:// URL with a host", i, rawURL)
				t.endpoint = ""
				t.key, t.keySecret = nil, ""
			} else if ep != t.endpoint {
				// Another custom server never receives the main server's key unless the entry names that secret itself.
				t.endpoint = ep
				t.key, t.keySecret = nil, ""
			}
		}
		if keyName != "" && t.provider != "local" {
			if keyName == main.keySecret && len(main.key) > 0 {
				t.keySecret, t.key = main.keySecret, main.key
			} else {
				key, err := d.openTranscribeKey(r, keyName)
				if err != nil {
					if t.configErr == nil {
						t.configErr = err
					}
				} else {
					t.keySecret, t.key = keyName, key
				}
			}
		}
		if diarize != "" {
			if transcribeProviderCanDiarize(t.provider) {
				t.diarizeModel = diarize
			} else {
				t.diarizeWhy = transcribeNoDiarizeWhy(t.provider, diarize)
			}
		}
	} else {
		t.provider = prov
		t.endpoint, t.model, t.key, t.keySecret = "", "", nil, ""
		t.hasLocal = false
		t.localSpec = localWhisperSpec{}
		switch prov {
		case "groq":
			t.endpoint, t.model = groqBase, groqModel
		case "openai":
			t.endpoint, t.model = openaiBase, openaiModel
		case "deepgram":
			t.endpoint, t.model = deepgramBase, deepgramModel
		case "cloudflare":
			ep, err := d.cloudflareEndpoint(r)
			if err != nil {
				t.configErr = err
			} else {
				t.endpoint = ep
			}
			t.model = cloudflareModel
		case "custom":
			t.model = openaiModel
			if rawURL == "" {
				t.configErr = failedPrecondition("transcribe.fallbacks[%d] names provider custom without url: add the server's base URL", i)
			} else if ep, ok := parseTranscribeURL(rawURL); !ok {
				t.configErr = failedPrecondition("transcribe.fallbacks[%d].url %q: an http:// or https:// URL with a host", i, rawURL)
			} else {
				t.endpoint = ep
			}
		case "local":
			spec, _, err := d.resolveLocalWhisper(ctx, r, true)
			if err != nil {
				t.configErr = err
			} else {
				t.hasLocal = true
				t.localSpec = spec
				t.model = spec.modelLabel
			}
		default:
			t.configErr = invalid("transcribe.fallbacks[%d].provider %q: one of %s", i, prov, strings.Join(settings.TranscribeProviders, ", "))
		}
		if model != "" {
			t.model = model
		}
		if prov != "custom" && prov != "local" && keyName == "" && t.configErr == nil {
			t.configErr = failedPrecondition("transcribe.fallbacks[%d] names provider %s without key_secret: add the name of an env secret that holds its API key", i, prov)
		}
		if keyName != "" && prov != "local" && t.configErr == nil {
			key, err := d.openTranscribeKey(r, keyName)
			if err != nil {
				t.configErr = err
			} else {
				t.keySecret, t.key = keyName, key
			}
		}
		if diarize != "" {
			if transcribeProviderCanDiarize(prov) {
				t.diarizeModel = diarize
			} else {
				t.diarizeWhy = transcribeNoDiarizeWhy(prov, diarize)
			}
		}
	}
	if t.configErr == nil && t.provider == "cloudflare" && !cloudflareModelRE.MatchString(t.model) {
		t.configErr = cloudflareModelError(fmt.Sprintf("transcribe.fallbacks[%d].model", i), t.model)
	}
	if t.provider == "local" && model != "" && t.configErr == nil {
		spec, _, err := d.resolveLocalWhisper(ctx, r, true, model)
		t.hasLocal, t.localSpec, t.model, t.configErr = err == nil, spec, model, err
	}
	return t
}

// transcribeConfig reads the settings into the ordered chain: the main target, then `transcribe.fallbacks`. When the
// list is empty and the main target is Groq `whisper-large-v3`, Groq `whisper-large-v3-turbo` (its own model bucket)
// is appended automatically; an explicit list replaces that default so the user can turn it off. Unless a local
// target is already in the chain, an available local engine (`transcribe.local.enabled` = auto/on) is appended last.
func (d *Daemon) transcribeConfig(ctx context.Context, r store.Reader, opts transcribeOpts) ([]*transcribeTarget, error) {
	main, err := d.transcribeMainConfig(ctx, r, opts)
	if err != nil {
		return nil, err
	}
	prompt := d.transcriptionPrompt(ctx, r)
	main.prompt = prompt
	main.index = 0
	targets := []*transcribeTarget{main}
	raw, _ := d.Setting(r, "transcribe.fallbacks")
	list, _ := raw.([]any)
	if len(list) == 0 {
		if main.provider == "groq" && main.model == groqModel {
			targets = append(targets, &transcribeTarget{index: 1, provider: main.provider, endpoint: main.endpoint,
				model: groqTurboModel, key: main.key, keySecret: main.keySecret, language: main.language, prompt: prompt})
		}
	} else {
		for i, entry := range list {
			t := d.transcribeFallback(ctx, r, main, i, entry)
			t.prompt = prompt
			t.index = i + 1
			targets = append(targets, t)
		}
	}
	hasLocal := false
	for _, t := range targets {
		if t.provider == "local" {
			hasLocal = true
			break
		}
	}
	if !hasLocal {
		if spec, ok, lerr := d.resolveLocalWhisper(ctx, r, false); lerr != nil {
			targets = append(targets, &transcribeTarget{index: len(targets), provider: "local", model: "local", prompt: prompt, configErr: lerr})
		} else if ok {
			targets = append(targets, &transcribeTarget{index: len(targets), provider: "local", model: spec.modelLabel,
				language: main.language, prompt: prompt, hasLocal: true, localSpec: spec})
		}
	}
	return targets, nil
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

// transcribe sends audio to the service chain and returns what it heard. The key stays out of every error text.
func (d *Daemon) transcribe(ctx context.Context, name string, data []byte, opts transcribeOpts) (*spoken, error) {
	if len(data) == 0 {
		return nil, invalid("the audio is empty")
	}
	if len(data) > maxVoiceAudio {
		return nil, invalid("audio is at most 10 MB: send a shorter piece")
	}
	r := d.store.Read(ctx)
	// Forwarding is decided by the main target's key alone: a keyless local main server keeps the audio local, and
	// a fallback's own key_secret is opened only on the knowledge home (elsewhere it is a config error if tried).
	provider, _ := d.settingString(r, "transcribe.provider")
	if keyName, _ := d.settingString(r, "transcribe.key_secret"); strings.TrimSpace(keyName) != "" && strings.TrimSpace(provider) != "local" {
		local, h, err := d.knowledgeHome(r)
		if err != nil {
			return nil, err
		}
		if !local {
			if !opts.langSet { // the home answers with its own dictation language for a request without one
				l, _ := d.settingString(r, "transcribe.language")
				if l = strings.ToLower(strings.TrimSpace(l)); l == "" {
					l = "auto"
				}
				opts.language, opts.langSet = l, true
			}
			// A local engine on this host is the last resort when the home's services all fail or hit a limit, so
			// the home is not waited on for a minute of limit-sleep before this host hands back to it.
			spec, hasLocal, _ := d.resolveLocalWhisper(ctx, r, false)
			if hasLocal && effectiveWaitMax(opts.waitMax) <= transcribeDictationWait && d.checkLocalMemory(spec) == nil {
				opts.waitMax = 10 * time.Second
			}
			out, ferr := d.forwardTranscribe(ctx, h, name, data, opts) // name is the audio's file name: never the key's name
			if ferr == nil {
				return out, nil
			}
			if !hasLocal {
				return nil, ferr
			}
			language := opts.language
			if language == "auto" {
				language = ""
			}
			lt := &transcribeTarget{provider: "local", model: spec.modelLabel, language: language,
				prompt: d.transcriptionPrompt(ctx, r), hasLocal: true, localSpec: spec}
			run := &transcribeRun{d: d, ctx: ctx, name: name, data: data, opts: opts}
			out, _ = run.tryChain([]*transcribeTarget{lt}, false)
			if out == nil {
				for _, f := range run.failures(false) {
					d.log.Warn("local transcription fallback failed", "reason", f.reason)
				}
				return nil, ferr // the home's error stands: it keeps its limit/refusal meaning for the caller
			}
			if opts.diarize {
				out.Note = "diarization failed, so this part is not separated: the home could not transcribe it"
			}
			out.Text = strings.TrimSpace(out.Text)
			if out.Language == "" {
				out.Language = lt.language
			}
			if len(out.Segments) == 0 && out.Text != "" {
				out.Segments = []spokenSegment{{Text: out.Text}}
			}
			return out, nil
		}
	}
	targets, err := d.transcribeConfig(ctx, r, opts)
	if err != nil {
		return nil, err
	}
	run := &transcribeRun{d: d, ctx: ctx, name: name, data: data, opts: opts, waitLeft: effectiveWaitMax(opts.waitMax)}
	note := ""
	var out *spoken
	var used *transcribeTarget
	if opts.diarize {
		var cands []*transcribeTarget
		for _, t := range targets {
			if t.diarizeModel != "" {
				cands = append(cands, t)
			}
		}
		if len(cands) == 0 {
			note = targets[0].diarizeWhy
		} else {
			out, used = run.tryChain(cands, true)
			if out == nil {
				df := run.failures(true)
				for _, f := range df {
					if !f.diarizeFallthrough() {
						// A timeout, 5xx or auth failure is not the service lacking diarization: return it so the
						// segment is retried instead of being saved without speakers and its audio deleted.
						return nil, run.finalError(df)
					}
				}
				// A service that cannot diarize (or is limited) still transcribes plainly: the part is not separated.
				note = "diarization failed, so this part is not separated: " + run.diarizeReason()
			}
		}
	}
	if out == nil {
		out, used = run.tryChain(targets, false)
		if out == nil {
			return nil, run.finalError(run.failures(false))
		}
		out.Note = note
	}
	out.Text = strings.TrimSpace(out.Text)
	if out.Language == "" && used != nil {
		out.Language = used.language
	}
	if len(out.Segments) == 0 && out.Text != "" {
		out.Segments = []spokenSegment{{Text: out.Text}}
	}
	return out, nil
}

// refusedHeader marks, on an error the home answers, that the transcription service itself refused the audio (the
// `refusedByService` case), so the forwarding host can tell a tiny segment it refused from a setting that is wrong.
// limitedHeader marks an error whose services were at a limit and whose wait budget was spent (limitedByService), so
// the forwarding host's recording loop does not retry the segment again at once. waitMaxHeader carries the forwarding
// caller's own limit-wait budget in seconds, so the home waits no longer than the caller would (a recording segment
// five minutes, a forwarded dictation one minute, both under the caller's own timeout).
const (
	refusedHeader = "Mesh-Refused-By-Service"
	limitedHeader = "Mesh-Limited-By-Service"
	waitMaxHeader = "Mesh-Wait-Max"
)

// forwardTranscribe sends the audio to the knowledge home and returns what its `TranscribeAudio` answers. The call
// carries the audio and its file name and nothing else: never a secret name, a URL or a model of this host. The home
// transcribes with its own `transcribe.*` settings (provider, URL, model, language and key), so a linked host cannot
// make the home send any secret of its own to any address; the home also refuses the call unless this host is marked
// as owned there (`knowledgeCaller`). The call is bounded as `forwardSudo` is: a dial of 30 s, then the home's
// targets (each may be asked twice: verbose_json, then json), its limit wait budget and a margin.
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
	waitMax := effectiveWaitMax(opts.waitMax)
	if waitMax > transcribeRecordWait {
		waitMax = transcribeRecordWait
	}
	cctx, cancel := context.WithTimeout(ctx, 4*transcribeTimeout+waitMax+forwardWaitMargin)
	defer cancel()
	req := &v1.TranscribeAudioRequest{Name: name, Data: data, Language: opts.language, Diarize: opts.diarize}
	for _, c := range opts.clips {
		req.Speakers = append(req.Speakers, &v1.SpeakerClip{Label: c.label, Name: c.label, Data: c.data})
	}
	creq := connect.NewRequest(req)
	creq.Header().Set(waitMaxHeader, strconv.FormatInt(int64(waitMax/time.Second), 10))
	resp, err := c.Mesh.TranscribeAudio(cctx, creq)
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
		// The home answered with an error of its own: its (short) message stands as it is, with no host name in front.
		var wrapped error = errors.New(ce.Message())
		if ce.Meta().Get(refusedHeader) != "" {
			wrapped = &refusedByService{wrapped}
		}
		if v := ce.Meta().Get(limitedHeader); v != "" {
			secs, _ := strconv.ParseInt(v, 10, 64)
			wrapped = &limitedByService{err: wrapped, retryAfter: time.Duration(secs) * time.Second}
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

// transcribeOnce makes one request (with the target's vocabulary prompt) and returns the answer or why it failed. A
// service that refuses the prompt (400 or 422) is asked once more without it, so the hint never fails a dictation;
// every other refusal stands as it is.
func transcribeOnce(ctx context.Context, t *transcribeTarget, name string, data []byte, format string, clips []speakerClip, diarize bool) (*spoken, *attemptOutcome) {
	model := t.modelFor(diarize)
	out, res := transcribeRequest(ctx, t, name, data, format, model, diarize, clips, t.prompt)
	if res != nil && !res.limited && t.prompt != "" && transcribeProviderUsesPrompt(t.provider) &&
		(res.status == http.StatusBadRequest || res.status == http.StatusUnprocessableEntity) {
		return transcribeRequest(ctx, t, name, data, format, model, diarize, clips, "")
	}
	return out, res
}

// transcribeRequest sends one request in the target provider's own shape and reads its answer. The key is sent only
// as this request's Authorization header, and net/http's error holds the URL, never a header.
func transcribeRequest(ctx context.Context, t *transcribeTarget, name string, data []byte, format, model string, diarize bool, clips []speakerClip, prompt string) (*spoken, *attemptOutcome) {
	rctx, cancel := context.WithTimeout(ctx, transcribeTimeout)
	defer cancel()
	var req *http.Request
	var err error
	switch t.provider {
	case "cloudflare":
		req, err = cloudflareTranscribeRequest(rctx, t, data, model, prompt)
	case "deepgram":
		req, err = deepgramTranscribeRequest(rctx, t, name, data, model)
	default:
		req, err = openAITranscribeRequest(rctx, t, name, data, format, model, diarize, clips, prompt)
	}
	if err != nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "could not build the request: " + err.Error()}
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: fmt.Sprintf("the service did not answer: %v", err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, transcribeBodyMax))
	if err != nil {
		return nil, &attemptOutcome{status: resp.StatusCode, code: connect.CodeUnavailable, reason: "reading the answer: " + err.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyTranscribeFailure(resp.StatusCode, resp.Header, raw)
	}
	switch t.provider {
	case "cloudflare":
		return parseCloudflareAnswer(raw)
	case "deepgram":
		return parseDeepgramAnswer(raw, t.language)
	default:
		return parseOpenAIAnswer(raw, format)
	}
}

// openAITranscribeRequest is the OpenAI-shaped multipart request Groq, OpenAI and the custom servers answer.
func openAITranscribeRequest(ctx context.Context, t *transcribeTarget, name string, data []byte, format, model string, diarize bool, clips []speakerClip, prompt string) (*http.Request, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	file := audioName(name)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, file))
	h.Set("Content-Type", audioExt[fileExt(file)])
	part, err := mw.CreatePart(h)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	fields := [][2]string{{"model", model}, {"response_format", format}, {"temperature", "0"}}
	if diarize {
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
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint+"/audio/transcriptions", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "agent-mesh")
	if len(t.key) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(t.key))
	}
	return req, nil
}

// cloudflareTranscribeRequest is Workers AI's own JSON shape: the audio is base64 in the body, and the model is part
// of the path (no `/audio/transcriptions`).
func cloudflareTranscribeRequest(ctx context.Context, t *transcribeTarget, data []byte, model, prompt string) (*http.Request, error) {
	payload := map[string]any{"audio": base64.StdEncoding.EncodeToString(data), "task": "transcribe"}
	if t.language != "" {
		payload["language"] = t.language
	}
	if prompt != "" {
		payload["initial_prompt"] = prompt
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint+"/"+strings.TrimLeft(model, "/"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "agent-mesh")
	if len(t.key) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(t.key))
	}
	return req, nil
}

// deepgramTranscribeRequest is Deepgram's pre-recorded shape: the raw audio is the body and the options are query
// parameters. `mip_opt_out=true` keeps the audio out of Deepgram's model-improvement programme; a fixed language is
// sent as `language`, otherwise the service detects it.
func deepgramTranscribeRequest(ctx context.Context, t *transcribeTarget, name string, data []byte, model string) (*http.Request, error) {
	q := url.Values{}
	q.Set("model", model)
	q.Set("mip_opt_out", "true")
	q.Set("smart_format", "true")
	q.Set("punctuate", "true")
	q.Set("utterances", "true")
	if t.language != "" {
		q.Set("language", t.language)
	} else {
		q.Set("detect_language", "true")
	}
	file := audioName(name)
	ct := audioExt[fileExt(file)]
	if ct == "" {
		ct = "audio/webm"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint+"/listen?"+q.Encode(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "agent-mesh")
	if len(t.key) > 0 {
		req.Header.Set("Authorization", "Token "+string(t.key))
	}
	return req, nil
}

func parseOpenAIAnswer(raw []byte, format string) (*spoken, *attemptOutcome) {
	if format == "text" || !json.Valid(raw) {
		return &spoken{Text: string(raw)}, nil
	}
	out := &spoken{}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, &attemptOutcome{status: http.StatusOK, code: connect.CodeUnavailable, reason: "the service sent something unreadable: " + err.Error()}
	}
	return out, nil
}

// cloudflareError is one entry of Workers AI's `errors` list (a numeric code and a message).
type cloudflareError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func parseCloudflareAnswer(raw []byte) (*spoken, *attemptOutcome) {
	var env struct {
		Success bool `json:"success"`
		Result  struct {
			Text              string          `json:"text"`
			Segments          []spokenSegment `json:"segments"`
			TranscriptionInfo struct {
				Language string `json:"language"`
			} `json:"transcription_info"`
		} `json:"result"`
		Errors []cloudflareError `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &attemptOutcome{status: http.StatusOK, code: connect.CodeUnavailable, reason: "the service sent something unreadable: " + err.Error()}
	}
	if !env.Success {
		var msgs []string
		for _, e := range env.Errors {
			if m := strings.TrimSpace(e.Message); m != "" {
				msgs = append(msgs, m)
			}
		}
		msg := strings.Join(msgs, "; ")
		if msg == "" {
			msg = lastChars(strings.TrimSpace(string(raw)), 240)
		}
		if transcribeLimitRE.MatchString(string(raw)) {
			retry := parseRetryHint(raw)
			reason := "rate limited"
			if retry > 0 {
				reason += " (retry in " + formatWait(retry) + ")"
			}
			if msg != "" {
				reason += ": " + msg
			}
			return nil, &attemptOutcome{status: http.StatusOK, limited: true, code: connect.CodeUnavailable, reason: reason, retryAfter: retry}
		}
		return nil, &attemptOutcome{status: http.StatusOK, code: connect.CodeUnavailable, reason: "the service said: " + msg}
	}
	return &spoken{Text: env.Result.Text, Language: env.Result.TranscriptionInfo.Language, Segments: env.Result.Segments}, nil
}

// deepgramUtterance is one stretch of speech Deepgram timed. `utterances=true` returns them at the top level and
// under `results` depending on the API version, so both are read.
type deepgramUtterance struct {
	Start      float64 `json:"start"`
	End        float64 `json:"end"`
	Transcript string  `json:"transcript"`
}

func parseDeepgramAnswer(raw []byte, fallbackLang string) (*spoken, *attemptOutcome) {
	var dg struct {
		Results struct {
			Channels []struct {
				DetectedLanguage string `json:"detected_language"`
				Alternatives     []struct {
					Transcript string `json:"transcript"`
				} `json:"alternatives"`
			} `json:"channels"`
			Utterances []deepgramUtterance `json:"utterances"`
		} `json:"results"`
		Utterances []deepgramUtterance `json:"utterances"`
	}
	if err := json.Unmarshal(raw, &dg); err != nil {
		return nil, &attemptOutcome{status: http.StatusOK, code: connect.CodeUnavailable, reason: "the service sent something unreadable: " + err.Error()}
	}
	out := &spoken{Language: fallbackLang}
	if len(dg.Results.Channels) > 0 {
		ch := dg.Results.Channels[0]
		if ch.DetectedLanguage != "" {
			out.Language = ch.DetectedLanguage
		}
		if len(ch.Alternatives) > 0 {
			out.Text = ch.Alternatives[0].Transcript
		}
	}
	utts := dg.Results.Utterances
	if len(utts) == 0 {
		utts = dg.Utterances
	}
	for _, u := range utts {
		out.Segments = append(out.Segments, spokenSegment{Start: u.Start, End: u.End, Text: u.Transcript})
	}
	return out, nil
}

// attemptOutcome is why one request failed: the HTTP status, whether the service was at a rate or quota limit (and
// how long it asked to be left alone), whether it refused this audio itself, and the reason shown to the user.
type attemptOutcome struct {
	status     int
	limited    bool
	refused    bool
	memLow     bool // the local fallback was refused for lack of free RAM (transcribe_local.go)
	code       connect.Code
	reason     string
	retryAfter time.Duration
}

var (
	// transcribeLimitRE matches a service saying it is at a rate or quota limit in a body whose status is not 429
	// (402/403/400/422 and Workers AI's `success: false` envelope).
	transcribeLimitRE = regexp.MustCompile(`(?i)rate[-_ ]?limit|too many requests|insufficient_quota|\bquota\b|capacity temporarily exceeded|allocation[^.]*(?:exhausted|used up)`)
	// transcribeRetryRE finds the delay a service names in words: "try again in 2m50s", "resets in 9m", "retry after 30s".
	transcribeRetryRE = regexp.MustCompile(`(?i)(?:try again|retry(?:\s+after)?|resets?|reset after|available again)\s*(?:in\s+|after\s+|:\s*)?((?:\d+(?:\.\d+)?\s*(?:ms|milliseconds?|sec(?:ond)?s?|s|min(?:ute)?s?|m|hours?|hr|h)\s*)+)`)
	// transcribeDurPartRE reads one number and unit of such a delay.
	transcribeDurPartRE = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(ms|milliseconds?|sec(?:ond)?s?|s|min(?:ute)?s?|m|hours?|hr|h)`)
)

// classifyTranscribeFailure turns a non-200 answer into an outcome. A limit (429, or a quota/rate-limit body on
// 402/403/400/422) is Unavailable and carries the named retry-after; 401/403 is FailedPrecondition; 400/422/413 is
// the service's own refusal of this audio (refusedByService); every other status is Unavailable.
func classifyTranscribeFailure(status int, header http.Header, raw []byte) *attemptOutcome {
	text := strings.TrimSpace(string(raw))
	snippet := lastChars(text, 240)
	retry := parseRetryAfterHeader(header)
	if retry <= 0 {
		retry = parseRetryHint(raw)
	}
	limited := status == http.StatusTooManyRequests
	if !limited {
		switch status {
		case http.StatusPaymentRequired, http.StatusForbidden, http.StatusBadRequest, http.StatusUnprocessableEntity:
			limited = transcribeLimitRE.MatchString(text)
		}
	}
	if limited {
		reason := fmt.Sprintf("HTTP %d rate limited", status)
		if retry > 0 {
			reason += " (retry in " + formatWait(retry) + ")"
		}
		if snippet != "" {
			reason += ": " + snippet
		}
		return &attemptOutcome{status: status, limited: true, code: connect.CodeUnavailable, reason: reason, retryAfter: retry}
	}
	code := connect.CodeUnavailable
	refused := false
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		code = connect.CodeFailedPrecondition
	case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge:
		code = connect.CodeInvalidArgument
		refused = true
	}
	reason := fmt.Sprintf("HTTP %d", status)
	if snippet != "" {
		reason += ": " + snippet
	}
	return &attemptOutcome{status: status, refused: refused, code: code, reason: reason}
}

// parseRetryAfterHeader reads the Retry-After header (delay-seconds, a float, or an HTTP date) or retry-after-ms.
func parseRetryAfterHeader(h http.Header) time.Duration {
	if h == nil {
		return 0
	}
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if secs, err := strconv.ParseFloat(v, 64); err == nil {
			if secs > 0 {
				return time.Duration(secs * float64(time.Second))
			}
		} else if ts, err := http.ParseTime(v); err == nil {
			if d := time.Until(ts); d > 0 {
				return d
			}
		}
	}
	if v := strings.TrimSpace(h.Get("retry-after-ms")); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil && ms > 0 {
			return time.Duration(ms * float64(time.Millisecond))
		}
	}
	return 0
}

// parseRetryHint reads the delay a service names in its body ("Please try again in 2m50s"), in ms, s, m or h.
func parseRetryHint(raw []byte) time.Duration {
	m := transcribeRetryRE.FindSubmatch(raw)
	if m == nil {
		return 0
	}
	var total time.Duration
	for _, p := range transcribeDurPartRE.FindAllSubmatch(m[1], -1) {
		val, err := strconv.ParseFloat(string(p[1]), 64)
		if err != nil {
			continue
		}
		switch unit := strings.ToLower(string(p[2])); {
		case strings.HasPrefix(unit, "ms") || strings.HasPrefix(unit, "milli"):
			total += time.Duration(val * float64(time.Millisecond))
		case strings.HasPrefix(unit, "h"):
			total += time.Duration(val * float64(time.Hour))
		case strings.HasPrefix(unit, "m"):
			total += time.Duration(val * float64(time.Minute))
		default:
			total += time.Duration(val * float64(time.Second))
		}
	}
	return total
}

// formatWait is a delay as the user reads it, rounded to a second (a named 13.36s is "13s").
func formatWait(d time.Duration) string {
	if d < time.Second {
		d = time.Second
	}
	return d.Round(time.Second).String()
}

// transcribeBenchKey identifies a target in the in-memory rotation: a limit belongs to the service, endpoint, model
// actually sent and key (never the key's value).
func (d *Daemon) transcribeBenchKey(t *transcribeTarget, model string) string {
	return t.provider + "\x00" + t.endpoint + "\x00" + model + "\x00" + t.keySecret
}

// transcribeBenched is how long a target stays out of rotation, or 0 when it is usable.
func (d *Daemon) transcribeBenched(key string) time.Duration {
	d.transcribeMu.Lock()
	defer d.transcribeMu.Unlock()
	until, ok := d.transcribeBench[key]
	if !ok {
		return 0
	}
	left := until.Sub(d.now())
	if left <= 0 {
		delete(d.transcribeBench, key)
		return 0
	}
	return left
}

func (d *Daemon) transcribeBenchUntil(key string, wait time.Duration) {
	if wait <= 0 {
		wait = transcribeDefaultBench
	}
	d.transcribeMu.Lock()
	defer d.transcribeMu.Unlock()
	if d.transcribeBench == nil {
		d.transcribeBench = map[string]time.Time{}
	}
	if until := d.now().Add(wait); until.After(d.transcribeBench[key]) {
		d.transcribeBench[key] = until
	}
}

func (d *Daemon) transcribeUnbench(key string) {
	d.transcribeMu.Lock()
	defer d.transcribeMu.Unlock()
	delete(d.transcribeBench, key)
}

// attemptKey identifies one target's attempt in one mode (diarizing or plain) in the run's failure list.
type attemptKey struct {
	t       *transcribeTarget
	diarize bool
}

// transcribeFailure is one target's latest failed attempt, as the final error names it.
type transcribeFailure struct {
	key       attemptKey
	label     string
	status    int
	limited   bool
	refused   bool
	memLow    bool
	configErr bool
	benched   bool
	code      connect.Code
	reason    string
	cooldown  time.Duration // how long the target is out of rotation after a limit
}

func (f *transcribeFailure) retryable() bool {
	return !f.refused && !f.configErr && (f.limited || f.code == connect.CodeUnavailable)
}

// diarizeFallthrough says a diarization failure lets the plain pass run with a note: a service that cannot tell
// speakers apart (400/422/413 refusal, 404 no such model), a limit (the plain model or another target may answer),
// or a broken fallback entry. A timeout, 5xx or auth failure is returned so the segment is tried again.
func (f *transcribeFailure) diarizeFallthrough() bool {
	return f.configErr || f.limited || f.refused || f.status == http.StatusNotFound
}

// transcribeRun is one transcribe call's chain walk: the shared limit-wait budget and every failed attempt.
type transcribeRun struct {
	d        *Daemon
	ctx      context.Context
	name     string
	data     []byte
	opts     transcribeOpts
	waitLeft time.Duration
	order    []attemptKey
	latest   map[attemptKey]*transcribeFailure
}

func (r *transcribeRun) record(f *transcribeFailure) {
	if r.latest == nil {
		r.latest = map[attemptKey]*transcribeFailure{}
	}
	if old, ok := r.latest[f.key]; ok {
		if f.benched && old.limited {
			// A target still benched on a retry pass keeps what the service said when it last answered.
			old.cooldown = f.cooldown
			return
		}
	} else {
		r.order = append(r.order, f.key)
	}
	r.latest[f.key] = f
}

func (r *transcribeRun) failures(diarize bool) []*transcribeFailure {
	var out []*transcribeFailure
	for _, k := range r.order {
		if k.diarize != diarize {
			continue
		}
		if f := r.latest[k]; f != nil {
			out = append(out, f)
		}
	}
	return out
}

func (r *transcribeRun) sleep(wait time.Duration) bool {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-r.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// attemptTarget tries one target once (a plain request may be asked again for json after a verbose_json 400). A
// target at its limit is skipped, and a success takes it out of the bench.
func (r *transcribeRun) attemptTarget(t *transcribeTarget, format string, diarize bool) (*spoken, *transcribeFailure) {
	model := t.modelFor(diarize)
	label := t.labelFor(model)
	if t.configErr != nil {
		return nil, &transcribeFailure{key: attemptKey{t, diarize}, label: label, configErr: true, code: connect.CodeOf(t.configErr), reason: errText(t.configErr)}
	}
	key := r.d.transcribeBenchKey(t, model)
	if left := r.d.transcribeBenched(key); left > 0 {
		return nil, &transcribeFailure{key: attemptKey{t, diarize}, label: label, limited: true, benched: true, code: connect.CodeUnavailable,
			reason: "is at its limit, retry in " + formatWait(left) + " (not tried)", cooldown: left}
	}
	if t.provider == "local" {
		// On this machine, in memory (or through the user's own command): no request is built and the audio is not stored.
		out, res := r.d.transcribeLocal(r.ctx, t.localSpec, r.name, r.data, t.language, t.prompt)
		if res == nil {
			r.d.log.Info("transcription answered", "provider", t.provider, "model", model, "fallback", t.index > 0)
			return out, nil
		}
		return nil, &transcribeFailure{key: attemptKey{t, diarize}, label: label, memLow: res.memLow, configErr: res.code == connect.CodeFailedPrecondition,
			code: res.code, reason: res.reason}
	}
	out, res := transcribeOnce(r.ctx, t, r.name, r.data, format, r.opts.clips, diarize)
	if res != nil && !diarize && format == "verbose_json" && !res.limited && res.status == http.StatusBadRequest && transcribeProviderUsesFormats(t.provider) {
		// A server that has no verbose_json (some local ones) is asked again for the plain answer: no timings.
		out, res = transcribeOnce(r.ctx, t, r.name, r.data, "json", nil, false)
	}
	if res == nil {
		r.d.transcribeUnbench(key)
		r.d.log.Info("transcription answered", "provider", t.provider, "model", model, "fallback", t.index > 0)
		return out, nil
	}
	f := &transcribeFailure{key: attemptKey{t, diarize}, label: label, status: res.status, limited: res.limited, refused: res.refused, memLow: res.memLow, code: res.code, reason: res.reason}
	if res.limited {
		wait := res.retryAfter
		if wait <= 0 {
			wait = transcribeDefaultBench
		}
		r.d.transcribeBenchUntil(key, wait)
		f.cooldown = wait
	}
	return nil, f
}

// tryChain walks targets in order: a failure moves at once to the next target (a refusal is recorded and the chain
// goes on: another target may take an audio this one refused, or a refusal must not hide a limit that will end). After
// the pass, if a target was at a limit and the wait budget still covers its retry-after, the call waits once and
// retries the limited and unavailable targets, bounded by the remaining budget. The diarizing pass never sleeps: a
// limited diarizing target falls through to the plain pass, which has the whole budget and every target. It returns
// the answer and the target that gave it.
func (r *transcribeRun) tryChain(targets []*transcribeTarget, diarize bool) (*spoken, *transcribeTarget) {
	format := "verbose_json"
	if diarize {
		format = "diarized_json"
	}
	pending := append([]*transcribeTarget(nil), targets...)
	for len(pending) > 0 {
		var retryable []*transcribeTarget
		sawLimit := false
		var minWait time.Duration
		for _, t := range pending {
			if err := r.ctx.Err(); err != nil {
				r.record(&transcribeFailure{key: attemptKey{t, diarize}, label: t.labelFor(t.modelFor(diarize)), code: connect.CodeUnavailable, reason: "canceled: " + err.Error()})
				return nil, nil
			}
			out, f := r.attemptTarget(t, format, diarize)
			if f == nil {
				return out, t
			}
			r.record(f)
			if f.configErr || f.refused {
				continue
			}
			if f.limited {
				sawLimit = true
				if f.cooldown > 0 && (minWait == 0 || f.cooldown < minWait) {
					minWait = f.cooldown
				}
			}
			if f.retryable() {
				retryable = append(retryable, t)
			}
		}
		if diarize || !sawLimit || len(retryable) == 0 {
			return nil, nil
		}
		if minWait <= 0 {
			minWait = transcribeDefaultBench
		}
		if minWait < time.Second {
			minWait = time.Second
		}
		if minWait > r.waitLeft {
			return nil, nil
		}
		if !r.sleep(minWait) {
			return nil, nil
		}
		r.waitLeft -= minWait
		pending = retryable
	}
	return nil, nil
}

func (r *transcribeRun) diarizeReason() string {
	var parts []string
	for _, f := range r.failures(true) {
		parts = append(parts, f.label+": "+f.reason)
	}
	return strings.Join(parts, "; ")
}

// finalError is the user-facing failure for one pass's failures: one short, plain sentence in the message, with
// every service tried and why each refused in the daemon's log (and in the next-step line there). A refusal is kept
// as refusedByService (a tiny refused segment becomes a gap) only when no service was limited or unavailable; a
// limit whose wait budget was spent is kept as limitedByService so a recording's outer retry does not hammer the
// service again.
func (f *transcribeFailure) local() bool { return f.key.t.provider == "local" }

func (r *transcribeRun) finalError(failures []*transcribeFailure) error {
	var parts []string
	anyRefused := false
	anyLimited := false
	anyUnavailable := false
	anyMemLow := false
	anyConfig := false
	anyAuth := false
	var retryAfter time.Duration
	code := connect.CodeUnknown
	// A service that refused the audio or has a fault the user can fix keeps that meaning: this machine failing
	// as the last resort says nothing about it (a refused recording segment must still become a gap).
	serviceSaid := slices.ContainsFunc(failures, func(f *transcribeFailure) bool {
		return !f.local() && (f.refused || f.configErr || f.code == connect.CodeFailedPrecondition)
	})
	for i, f := range failures {
		parts = append(parts, f.label+": "+f.reason)
		if serviceSaid && f.local() {
			continue
		}
		if i == 0 {
			code = f.code
		}
		if f.refused {
			anyRefused = true
		}
		if f.memLow {
			anyMemLow = true
		}
		if f.configErr {
			anyConfig = true
		}
		if f.code == connect.CodeFailedPrecondition && !f.configErr {
			anyAuth = true
		}
		if f.limited {
			anyLimited = true
			if f.cooldown > 0 && (retryAfter == 0 || f.cooldown < retryAfter) {
				retryAfter = f.cooldown
			}
		}
		if f.limited || (f.code == connect.CodeUnavailable && !f.configErr) {
			anyUnavailable = true
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "no transcription target answered")
	}
	detail := strings.Join(parts, "; ") + "\nnext: " + transcribeNextStep(failures)
	r.d.log.Warn("transcription failed", "detail", detail)
	body := "Couldn't transcribe the voice message."
	switch {
	case anyLimited && anyMemLow:
		body = "Transcription is at its limit, and this machine doesn't have enough free memory for local fallback."
	case anyLimited && retryAfter > 0:
		body = "Transcription is at its limit — try again in " + formatWait(retryAfter) + "."
	case anyLimited:
		body = "Transcription is at its limit — try again in a little while."
	case anyAuth:
		body = "Transcription failed: check your API key in Settings."
	case anyConfig:
		body = "Transcription isn't set up correctly: check the transcription settings."
	case anyMemLow:
		body = "This machine doesn't have enough free memory for local transcription."
	}
	if effectiveWaitMax(r.opts.waitMax) > transcribeDictationWait {
		body += " (" + strings.Join(parts, "; ") + ")" // a recording stores this as the segment's error
	}
	if code == 0 || code == connect.CodeUnknown {
		code = connect.CodeUnavailable
	}
	if anyRefused && !anyUnavailable {
		return connect.NewError(connect.CodeInvalidArgument, &refusedByService{errors.New(body)})
	}
	if anyLimited {
		return connect.NewError(connect.CodeUnavailable, &limitedByService{err: errors.New(body), retryAfter: retryAfter})
	}
	if anyUnavailable {
		code = connect.CodeUnavailable
	}
	return connect.NewError(code, errors.New(body))
}

// transcribeNextStep is the suggestion on the composed error's last line.
func transcribeNextStep(failures []*transcribeFailure) string {
	var limited, config, auth, refused bool
	for _, f := range failures {
		switch {
		case f.limited:
			limited = true
		case f.configErr:
			config = true
		case f.refused:
			refused = true
		case f.code == connect.CodeFailedPrecondition:
			auth = true
		}
	}
	switch {
	case limited:
		return "add more services to transcribe.fallbacks (a different provider gets its own quota), or try again once the limit resets"
	case auth:
		return "check the API key secrets named by transcribe.key_secret and transcribe.fallbacks"
	case config:
		return "fix the transcribe.fallbacks entries or the transcribe.* settings"
	case refused:
		return "check the audio and the transcribe.* settings, or try another service in transcribe.fallbacks"
	default:
		return "check the transcribe.* settings, or add a fallback in transcribe.fallbacks"
	}
}

// TranscribeAudio turns a voice message into text. The audio is sent to the service and dropped: nothing is stored.
// An owned host's link calls it too, for a host that is not the knowledge home (`forwardTranscribe`): the audio is
// transcribed with this host's own settings, and only an owned host of the home may ask, as for the other knowledge
// calls.
func (d *Daemon) TranscribeAudio(ctx context.Context, req *connect.Request[v1.TranscribeAudioRequest]) (*connect.Response[v1.TranscribeAudioResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	isHost := false
	if a := auth.ActorFrom(ctx); a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
		isHost = true
		if _, err := d.knowledgeCaller(ctx, d.store.Read(ctx), false); err != nil {
			return nil, err
		}
	}
	opts := transcribeOpts{diarize: req.Msg.Diarize, waitMax: transcribeDictationWait}
	if isHost {
		// A forwarded call carries the caller's own wait budget (a recording segment five minutes, dictation one), so
		// the home never sleeps past the caller's timeout; a call without the header gets the dictation budget, and
		// any budget is clamped to the recording one.
		if v := strings.TrimSpace(req.Header().Get(waitMaxHeader)); v != "" {
			if secs, err := strconv.ParseInt(v, 10, 64); err == nil && secs > 0 {
				opts.waitMax = time.Duration(secs) * time.Second
			}
		}
		if opts.waitMax > transcribeRecordWait {
			opts.waitMax = transcribeRecordWait
		}
	}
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
		var limited *limitedByService
		if errors.As(err, &ce) {
			if errors.As(err, &refused) {
				ce.Meta().Set(refusedHeader, "1")
			}
			if errors.As(err, &limited) {
				ce.Meta().Set(limitedHeader, strconv.FormatInt(int64(limited.retryAfter/time.Second), 10))
			}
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

// limitedByService marks an error whose services were at a rate or quota limit and whose wait budget was spent (or
// shorter than the retry-after): a recording's segment is not retried again with its short backoff, because the
// transcribe call already waited as long as it could.
type limitedByService struct {
	err        error
	retryAfter time.Duration
}

func (l *limitedByService) Error() string { return l.err.Error() }
func (l *limitedByService) Unwrap() error { return l.err }
