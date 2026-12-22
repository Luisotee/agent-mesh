package connectors

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// Grant is an account's sign-in. It holds tokens: it is only ever sealed, never logged or returned.
type Grant struct {
	Provider     string    `json:"provider"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"`
	AccessToken  string    `json:"access_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	Scopes       []string  `json:"scopes,omitempty"`
	Account      string    `json:"account,omitempty"`
}

// String keeps a grant out of a log line that prints it by mistake.
func (g *Grant) String() string { return "[sign-in of " + g.Provider + "]" }

// ErrSignedOut is a sign-in the service no longer accepts: the user withdrew it or it lapsed.
var ErrSignedOut = errors.New("the sign-in was withdrawn or has lapsed")

// SignedOut is ErrSignedOut with whose sign-in it was.
type SignedOut struct{ Account string }

func (e *SignedOut) Error() string {
	return e.Account + ": its sign-in was withdrawn or has lapsed: the user connects it again. No other account was tried"
}

func (e *SignedOut) Unwrap() error { return ErrSignedOut }

type provider struct {
	authURL, tokenURL, registerURL, revokeURL string
	scopes                                    []string
	params                                    []oauth2.AuthCodeOption
	// basic is a service that takes the client's id and secret in the Authorization header, its own registration's way.
	basic bool
}

func providerOf(name string) (provider, error) {
	switch name {
	case Google:
		p := provider{authURL: "https://accounts.google.com/o/oauth2/v2/auth", tokenURL: "https://oauth2.googleapis.com/token",
			revokeURL: "https://oauth2.googleapis.com/revoke", scopes: []string{"openid", "email"},
			// `consent` makes Google give a refresh token again to an account that signed in before.
			params: []oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent")}}
		for _, s := range services {
			if s.Provider == Google {
				for _, sc := range s.scopes {
					p.scopes = append(p.scopes, googleScope+sc)
				}
			}
		}
		return p, nil
	case Todoist:
		// `resource` (RFC 8707) names the MCP server the token is for.
		return provider{authURL: "https://todoist.com/oauth/authorize", tokenURL: "https://todoist.com/oauth/access_token",
			registerURL: "https://todoist.com/oauth/register", revokeURL: "https://todoist.com/api/v1/revoke", scopes: []string{"data:read_write"},
			params: []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("resource", "https://ai.todoist.net/mcp")}, basic: true}, nil
	}
	return provider{}, fmt.Errorf("no account %q: google or todoist", name)
}

func (p provider) config(clientID, clientSecret, redirect string) *oauth2.Config {
	style := oauth2.AuthStyleInParams
	if p.basic {
		style = oauth2.AuthStyleInHeader
	}
	return &oauth2.Config{ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirect, Scopes: p.scopes,
		Endpoint: oauth2.Endpoint{AuthURL: p.authURL, TokenURL: p.tokenURL, AuthStyle: style}}
}

// authClient makes the sign-in calls: no redirect is followed, so a token never goes to another address.
var authClient = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// SignIn is a sign-in under way: the browser is at URL, and Finish takes what it came back with.
type SignIn struct {
	URL      string
	state    string
	verifier string
	redirect string
	client   Grant // the client's id and secret
}

// ErrOtherSignIn is an address that belongs to another sign-in, so it says nothing about this one.
var ErrOtherSignIn = errors.New("that address is of another sign-in: start again")

// Start begins a sign-in that returns to redirect (a loopback address). Google needs the user's own client; Todoist
// registers one by itself. hint is the address to sign in with, when it is known: Google then offers it first.
func Start(ctx context.Context, name, clientID, clientSecret, redirect, hint string) (*SignIn, error) {
	p, err := providerOf(name)
	if err != nil {
		return nil, err
	}
	if p.registerURL != "" {
		if clientID, clientSecret, err = register(ctx, p, redirect); err != nil {
			return nil, err
		}
	}
	s := &SignIn{state: oauth2.GenerateVerifier(), verifier: oauth2.GenerateVerifier(), redirect: redirect,
		client: Grant{Provider: name, ClientID: clientID, ClientSecret: clientSecret}}
	opts := append(p.params, oauth2.S256ChallengeOption(s.verifier))
	if hint != "" && name == Google {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", hint))
	}
	s.URL = p.config(clientID, clientSecret, redirect).AuthCodeURL(s.state, opts...)
	return s, nil
}

// register makes a client at a service that offers it (RFC 7591). It has a secret, since Todoist withdraws a sign-in
// only for a client that has one.
func register(ctx context.Context, p provider, redirect string) (id, secret string, err error) {
	body, _ := json.Marshal(map[string]any{"client_name": "agent-mesh", "client_uri": "https://github.com/Luisotee/agent-mesh",
		"redirect_uris": []string{redirect}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "client_secret_basic", "scope": strings.Join(p.scopes, " ")})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.registerURL, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := authClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil || out.ClientID == "" || out.ClientSecret == "" {
		return "", "", fmt.Errorf("the service did not register agent-mesh as a client (HTTP %d)", res.StatusCode)
	}
	return out.ClientID, out.ClientSecret, nil
}

// Finish exchanges what the browser came back with for the sign-in. back is the whole address it ended on.
func (s *SignIn) Finish(ctx context.Context, back string) (*Grant, error) {
	u, err := url.Parse(strings.TrimSpace(back))
	if err != nil {
		return nil, errors.New("that is not the address the sign-in ended on")
	}
	q := u.Query()
	if q.Get("state") != s.state {
		return nil, ErrOtherSignIn
	}
	if e := q.Get("error"); e != "" {
		return nil, fmt.Errorf("the sign-in was not completed (%s)", word(e))
	}
	if q.Get("code") == "" {
		return nil, errors.New("that address holds no sign-in code")
	}
	p, err := providerOf(s.client.Provider)
	if err != nil {
		return nil, err
	}
	opts := []oauth2.AuthCodeOption{oauth2.VerifierOption(s.verifier)}
	if s.client.Provider == Todoist {
		opts = append(opts, p.params...)
	}
	tok, err := p.config(s.client.ClientID, s.client.ClientSecret, s.redirect).Exchange(
		context.WithValue(ctx, oauth2.HTTPClient, authClient), q.Get("code"), opts...)
	if err != nil {
		return nil, tokenErr(err)
	}
	g := s.client
	g.take(tok)
	if len(g.Scopes) == 0 {
		g.Scopes = p.scopes // a service that does not list them gave what was asked (RFC 6749, 5.1)
	}
	if g.Provider == Google {
		id, _ := tok.Extra("id_token").(string)
		g.Account = emailOf(id)
		if g.RefreshToken == "" {
			return nil, errors.New("Google gave no lasting sign-in: check the client is a Desktop client of a Personal mode project")
		}
		if len(g.Connected()) == 0 {
			return nil, errors.New("no service was allowed: sign in again and leave the permissions ticked")
		}
	}
	return &g, nil
}

func (g *Grant) take(tok *oauth2.Token) {
	g.AccessToken, g.Expiry = tok.AccessToken, tok.Expiry
	if tok.RefreshToken != "" {
		g.RefreshToken = tok.RefreshToken
	}
	if s, _ := tok.Extra("scope").(string); s != "" {
		g.Scopes = strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
	}
}

// Fresh reports whether the access token is good for the next call.
func (g *Grant) Fresh(now time.Time) bool {
	return g.AccessToken != "" && (g.Expiry.IsZero() || now.Add(time.Minute).Before(g.Expiry))
}

// Refresh gets a new access token. The refresh token may work only once, so the caller runs one at a time and stores
// the result before it uses it.
func (g *Grant) Refresh(ctx context.Context) error {
	if g.RefreshToken == "" {
		return ErrSignedOut
	}
	p, err := providerOf(g.Provider)
	if err != nil {
		return err
	}
	tok, err := p.config(g.ClientID, g.ClientSecret, "").TokenSource(context.WithValue(ctx, oauth2.HTTPClient, authClient),
		&oauth2.Token{RefreshToken: g.RefreshToken, Expiry: time.Unix(1, 0)}).Token()
	if err != nil {
		return tokenErr(err)
	}
	g.take(tok)
	return nil
}

// Revoke withdraws the sign-in at the service.
func (g *Grant) Revoke(ctx context.Context) error {
	p, err := providerOf(g.Provider)
	if err != nil {
		return err
	}
	token := g.RefreshToken
	if token == "" || p.basic { // Todoist withdraws an access token only, and one that still works
		if p.basic && !g.Fresh(time.Now()) {
			if err := g.Refresh(ctx); err != nil {
				return err
			}
		}
		token = g.AccessToken
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.revokeURL, strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		return err
	}
	if p.basic {
		req.SetBasicAuth(url.QueryEscape(g.ClientID), url.QueryEscape(g.ClientSecret))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := authClient.Do(req)
	if err != nil {
		return errors.New("the service did not answer")
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("the service answered HTTP %d", res.StatusCode)
	}
	return nil
}

// tokenErr words a refused token call without its body, which is the service's own text.
func tokenErr(err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if re.ErrorCode == "invalid_grant" {
			return ErrSignedOut
		}
		code := 0
		if re.Response != nil {
			code = re.Response.StatusCode
		}
		return fmt.Errorf("the service refused the sign-in (HTTP %d %s)", code, word(re.ErrorCode))
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return errors.New("the service's sign-in did not answer")
	}
	return errors.New("the service's sign-in gave an answer that can't be read")
}

// word is an error code of a service made safe to print.
func word(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	return s[:min(len(s), 60)]
}

// emailOf reads the address in an id token that came straight from Google over TLS (its signature then needs no check).
func emailOf(idToken string) string {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var c struct {
		Email string `json:"email"`
	}
	_ = json.Unmarshal(b, &c)
	return c.Email
}
