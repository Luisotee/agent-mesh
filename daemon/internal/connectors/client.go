package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Luisotee/agent-mesh/daemon/internal/version"
)

const answerMax = 32 << 20 // the largest answer read from a service

// Tokens gives the access token of the next request. stale is the one the service just refused, empty before that.
type Tokens func(ctx context.Context, stale string) (string, error)

// bearer adds the token to the requests to one host and nowhere else, and asks for a new one once when it is refused
// (a refused request ran nothing, so sending it again is safe).
type bearer struct {
	host   string
	tokens Tokens
}

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != b.host {
		return nil, errors.New("the service sent the call to another address")
	}
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	stale := ""
	for {
		tok, err := b.tokens(req.Context(), stale)
		if err != nil {
			return nil, err
		}
		out := req.Clone(req.Context())
		out.Header.Set("Authorization", "Bearer "+tok)
		if req.Body != nil {
			out.Body, out.GetBody = io.NopCloser(bytes.NewReader(body)), nil
			out.ContentLength = int64(len(body))
		}
		res, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			return nil, err
		}
		if res.StatusCode == http.StatusUnauthorized && stale == "" {
			res.Body.Close()
			stale = tok
			continue
		}
		res.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(res.Body, answerMax), res.Body}
		return res, nil
	}
}

// Session is a connection to one service, for one call and the lookups around it.
type Session struct {
	mcp   *mcp.ClientSession
	allow bool   // the user approved this call: say yes when the service asks
	asked string // what the service asked and was not told yes to
}

// Open connects to a service.
func Open(ctx context.Context, s Service, tokens Tokens) (*Session, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, err
	}
	out := &Session{}
	c := mcp.NewClient(&mcp.Implementation{Name: "agent-mesh", Version: version.Version}, &mcp.ClientOptions{
		Capabilities:       &mcp.ClientCapabilities{},
		ElicitationHandler: out.elicit,
	})
	out.mcp, err = c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: s.Endpoint, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: bearer{host: u.Host, tokens: tokens}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil)
	if err != nil {
		return nil, notRun(callErr(s, err))
	}
	return out, nil
}

// Close ends the connection.
func (s *Session) Close() { _ = s.mcp.Close() }

// elicit answers the service's own question before an action others would see. Only an approved call is told yes, and
// only for this once: an "always" choice is never taken.
func (s *Session) elicit(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	no := &mcp.ElicitResult{Action: "decline"}
	if !s.allow {
		s.asked = Clean(req.Params.Message)
		return no, nil
	}
	raw, err := json.Marshal(req.Params.RequestedSchema)
	if err != nil {
		return no, nil
	}
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
			Enum []any  `json:"enum"`
		} `json:"properties"`
	}
	if json.Unmarshal(raw, &schema) != nil {
		return no, nil
	}
	content := map[string]any{}
	for name, p := range schema.Properties {
		found := false
		for _, v := range p.Enum {
			if v == "ALLOW_ONCE" {
				content[name], found = v, true
			}
		}
		if !found {
			s.asked = "the service asked something agent-mesh can't answer: " + Clean(req.Params.Message)
			return no, nil
		}
	}
	return &mcp.ElicitResult{Action: "accept", Content: content}, nil
}

// Tool is a tool as the service describes it.
type Tool struct {
	Name, About string
	Schema      string // the arguments, as JSON
	ReadOnly    bool
}

// Tools lists the service's tools.
func (s *Session) Tools(ctx context.Context, of Service) ([]Tool, error) {
	var out []Tool
	for t, err := range s.mcp.Tools(ctx, nil) {
		if err != nil {
			return nil, notRun(callErr(of, err))
		}
		schema, _ := json.Marshal(t.InputSchema)
		out = append(out, Tool{Name: t.Name, About: strings.TrimSpace(t.Description), Schema: string(schema), ReadOnly: t.Annotations != nil && t.Annotations.ReadOnlyHint})
	}
	return out, nil
}

// Result is what a call gave.
type Result struct {
	Text    string
	IsError bool
	// Asked is set when the call did not run because the service wants the user's yes: its own words.
	Asked string
	Data  map[string]any // the answer as a JSON object, when it is one
}

// ErrUnknown is a call that was sent and whose outcome never came: it may have run.
var ErrUnknown = errors.New("the service did not answer, so it is not known whether the call ran")

// ErrDown is a service that did not answer before anything was asked of it.
var ErrDown = errors.New("the service does not answer now, and nothing was run: try again later")

func notRun(err error) error {
	if errors.Is(err, ErrUnknown) {
		return ErrDown
	}
	return err
}

// Call runs a tool. allow is the user's approval of exactly this call.
func (s *Session) Call(ctx context.Context, of Service, tool string, args map[string]any, allow bool) (Result, error) {
	s.allow, s.asked = allow, ""
	res, err := s.mcp.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if s.asked != "" {
		return Result{Asked: s.asked}, nil
	}
	if err != nil {
		return Result{}, callErr(of, err)
	}
	out := Result{IsError: res.IsError}
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			out.Text += c.Text
		case *mcp.ImageContent:
			b, _ := json.Marshal(map[string]any{"mimeType": c.MIMEType, "base64": c.Data})
			out.Text += string(b)
		}
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if out.Data = object(raw); out.Data == nil {
		out.Data = object([]byte(out.Text))
	}
	if out.Text == "" && res.StructuredContent != nil {
		out.Text = string(raw)
	}
	if out.IsError {
		out.Text = limitText(of, out.Text)
	}
	return out, nil
}

func object(b []byte) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

var quotaRE = regexp.MustCompile(`(?i)quota|rate.?limit|RESOURCE_EXHAUSTED|too many requests|\b429\b`)

// limitText says when a reached limit ends, for the service whose limit is known.
func limitText(of Service, text string) string {
	if of.Provider == Google && quotaRE.MatchString(text) {
		return text + "\n(agent-mesh: this looks like Google's limit. The free daily quota of the user's own Google project starts again at midnight Pacific time, a per-minute one in a minute: do not retry in a loop.)"
	}
	return text
}

// callErr words a failed call. The service's text is outside content and is cut short.
func callErr(of Service, err error) error {
	if errors.Is(err, ErrSignedOut) {
		return ErrSignedOut
	}
	var ue *url.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &ue) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%s: %w", of.Title, ErrUnknown)
	}
	text := []rune(Clean(err.Error()))
	return fmt.Errorf("%s refused the call: %s", of.Title, limitText(of, string(text[:min(len(text), 600)])))
}

// Clean makes a service's or an agent's text safe to show: no terminal codes, and the characters that hide or reorder
// text are shown as what they are.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < ' ' || r >= 0x7f && r < 0xa0:
			return -1
		case r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff || r >= 0xe0000 && r <= 0xe007f:
			return '\ufffd'
		}
		return r
	}, s)
}

// CallTimeout bounds one call with its lookups, inside what a linked host waits for the home.
const CallTimeout = 25 * time.Second
