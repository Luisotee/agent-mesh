// Package connectors signs in to the user's services (Google Workspace, Todoist) at their own official MCP servers,
// calls their tools, and says for each call whether an agent may make it alone. It keeps nothing: the daemon seals the
// sign-in (Grant) on the knowledge home and holds the calls that wait for the user.
package connectors

import (
	"context"
	"regexp"
	"slices"
	"strings"
)

// The accounts a service signs in with.
const (
	Google  = "google"
	Todoist = "todoist"
)

// The services, as commands and grants name them.
const (
	Gmail    = "gmail"
	Calendar = "google-calendar"
	Drive    = "google-drive"
	Docs     = "google-docs"
	Sheets   = "google-sheets"
	Slides   = "google-slides"
)

// Service is one service of an account.
type Service struct {
	Name, Title, About, Provider, Endpoint string
	// scopes are the permissions the sign-in asks for. The first one is what reading needs: without it (Google lets the
	// user untick each) the service is not connected.
	scopes []string
}

const googleScope = "https://www.googleapis.com/auth/"

var services = []Service{
	{Name: Gmail, Title: "Gmail", About: "read and search email, write drafts, send", Provider: Google,
		Endpoint: "https://gmailmcp.googleapis.com/mcp/v1", scopes: []string{"gmail.readonly", "gmail.compose", "gmail.modify", "gmail.settings.basic"}},
	{Name: Calendar, Title: "Google Calendar", About: "read, create and change events", Provider: Google,
		Endpoint: "https://calendarmcp.googleapis.com/mcp/v1", scopes: []string{"calendar.events.readonly", "calendar.calendarlist.readonly", "calendar.events.freebusy", "calendar.events"}},
	{Name: Drive, Title: "Google Drive", About: "search, read, create and share files", Provider: Google,
		Endpoint: "https://drivemcp.googleapis.com/mcp/v1", scopes: []string{"drive.readonly", "drive.file"}},
	{Name: Docs, Title: "Google Docs", About: "read and edit documents", Provider: Google,
		Endpoint: "https://docsmcp.googleapis.com/mcp/v1", scopes: []string{"documents"}},
	{Name: Sheets, Title: "Google Sheets", About: "read and edit spreadsheets", Provider: Google,
		Endpoint: "https://sheetsmcp.googleapis.com/mcp/v1", scopes: []string{"spreadsheets"}},
	{Name: Slides, Title: "Google Slides", About: "read and edit presentations", Provider: Google,
		Endpoint: "https://slidesmcp.googleapis.com/mcp/v1", scopes: []string{"presentations"}},
	{Name: Todoist, Title: "Todoist", About: "tasks and projects", Provider: Todoist, Endpoint: "https://ai.todoist.net/mcp"},
}

// Services are all the services, in the order they are shown.
func Services() []Service { return slices.Clone(services) }

var nameSep = regexp.MustCompile(`[\s._-]+`)

func nameKey(s string) string {
	return strings.Trim(nameSep.ReplaceAllString(strings.ToLower(s), " "), " ")
}

// Find is the service a name means: its own name, its title or the short word people use (`calendar`). A name that says
// `claude.ai` means Claude's own connector, not one of these.
func Find(name string) (Service, bool) {
	k := nameKey(name)
	for _, s := range services {
		if k != "" && (k == nameKey(s.Name) || k == nameKey(s.Title) || k == strings.TrimPrefix(nameKey(s.Title), "google ")) {
			return s, true
		}
	}
	return Service{}, false
}

// Connected are the services a sign-in covers.
func (g *Grant) Connected() []Service {
	var out []Service
	for _, s := range services {
		if s.Provider == g.Provider && (len(s.scopes) == 0 || slices.Contains(g.Scopes, googleScope+s.scopes[0])) {
			out = append(out, s)
		}
	}
	return out
}

// SendsMail reports whether a tool only sends mail: a new message (or a draft) or a reply. It is what the user may let a
// project's agents do unasked. Forwarding is not: it hands on what others wrote.
func SendsMail(service, tool string) bool {
	return service == Gmail && (tool == "send_message" || tool == "reply")
}

// Address asks a service whose account a sign-in is, for the one that does not say it at the sign-in (Todoist).
func Address(ctx context.Context, provider string, tokens Tokens) (string, error) {
	s, ok := Find(provider)
	if !ok || provider != Todoist {
		return "", nil
	}
	c, err := Open(ctx, s, tokens)
	if err != nil {
		return "", err
	}
	defer c.Close()
	res, err := c.Call(ctx, s, "user-info", map[string]any{}, false)
	if err != nil {
		return "", err
	}
	email, _ := res.Data["email"].(string)
	return Clean(strings.TrimSpace(email)), nil
}
