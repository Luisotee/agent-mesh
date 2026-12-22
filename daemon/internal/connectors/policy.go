package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// What an agent may do alone. The rule is closed: a tool runs at once only when the service marks it read-only or it is
// listed here as changing only what the user sees; any other tool, a new one included, waits for the user.
const (
	Read    = "read"    // changes nothing
	Private = "private" // changes only what the user sees
	Check   = "check"   // private when what it touches is only the user's, which is looked up at each call
	Ask     = "ask"     // others see it, or it destroys something
)

// Lookup reads something at a service of the same account, to judge or describe a call.
type Lookup func(ctx context.Context, service, tool string, args map[string]any) (map[string]any, error)

// Hold is why a call waits for the user. The zero Hold runs.
type Hold struct {
	Why string
	// Resource is the one shared file the call changes, when the user may allow it for the agent's whole life.
	Resource string
}

func hold(format string, a ...any) Hold { return Hold{Why: fmt.Sprintf(format, a...)} }

type rule struct {
	access string
	check  func(ctx context.Context, j *judge, args map[string]any) Hold
}

// judge is what a check may ask.
type judge struct {
	account string
	lookup  Lookup
}

var rules = map[string]map[string]rule{
	Gmail: {
		"create_draft": {access: Private}, "update_draft": {access: Private},
		"create_label": {access: Private}, "update_label": {access: Private},
		"unlabel_thread": {access: Private}, "unlabel_message": {access: Private},
		"untrash_thread": {access: Private}, "untrash_message": {access: Private},
		"unmark_thread_spam": {access: Private}, "unmark_message_spam": {access: Private},
		"label_thread": {Check, labels("labelIds")}, "label_message": {Check, labels("labelIds")},
		"update_message_labels": {Check, labels("addLabelIds")},
	},
	Calendar: {"create_event": {Check, eventCreated}, "update_event": {Check, eventChanged}},
	Drive: {
		"create_file": {Check, fileCreated}, "copy_file": {Check, fileCopied}, "update_file": {Check, fileUpdated},
		"upload_file_revision": {Check, files("fileId")}, "add_comment_reply": {Check, files("fileId")},
		"resolve_comment_thread": {Check, files("fileId")},
	},
	Docs: {"update_doc": {Check, files("documentId")}},
	Sheets: {
		"update_spreadsheet": {Check, files("spreadsheetId")}, "update_values": {Check, files("spreadsheetId")},
		"update_formulas": {Check, files("spreadsheetId")}, "insert_dimension": {Check, files("spreadsheetId")},
		"append_values": {Check, files("spreadsheetId")}, "batch_clear_values": {Check, files("spreadsheetId")},
		"copy_sheet_to_another_spreadsheet": {Check, files("destinationSpreadsheetId")},
	},
	Slides:  {"update_presentation": {Check, files("presentationId")}},
	Todoist: todoistRules,
}

// Access is what a tool may do alone, before its arguments are looked at.
func Access(service string, t Tool) string {
	if t.ReadOnly {
		return Read
	}
	if r, ok := rules[service][t.Name]; ok {
		return r.access
	}
	return Ask
}

// Judge says whether a call may run now. A lookup that fails counts as shared.
func Judge(ctx context.Context, service string, t Tool, account string, args map[string]any, lookup Lookup) Hold {
	switch Access(service, t) {
	case Read, Private:
		return Hold{}
	case Check:
		return rules[service][t.Name].check(ctx, &judge{account: account, lookup: lookup}, args)
	}
	return hold("%s is seen by others or can't be undone", t.Name)
}

// CheckArgs refuses an argument the tool does not declare, or of another type than it declares: a service may take a
// second spelling of a name (`attendee_emails`), which the rules here would not see.
func CheckArgs(t Tool, args map[string]any) error {
	var schema struct {
		Properties map[string]struct {
			Type any `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(t.Schema), &schema); err != nil {
		return fmt.Errorf("%s does not say what arguments it takes", t.Name)
	}
	for k, v := range args {
		p, ok := schema.Properties[k]
		if !ok {
			return fmt.Errorf("%s takes no argument %q", t.Name, Clean(k))
		}
		okType := true
		switch p.Type {
		case "string":
			_, okType = v.(string)
		case "array":
			_, okType = v.([]any)
		case "boolean":
			_, okType = v.(bool)
		case "object":
			_, okType = v.(map[string]any)
		}
		if !okType {
			return fmt.Errorf("%s: %s must be a JSON %v", t.Name, k, p.Type)
		}
	}
	return nil
}

func str(args map[string]any, key string) string { s, _ := args[key].(string); return s }

func list(v any) []any { l, _ := v.([]any); return l }

// labels holds what would trash the mail or mark it as spam under the name of a label.
func labels(key string) func(context.Context, *judge, map[string]any) Hold {
	return func(_ context.Context, _ *judge, args map[string]any) Hold {
		for _, l := range list(args[key]) {
			if s, _ := l.(string); strings.EqualFold(s, "TRASH") || strings.EqualFold(s, "SPAM") {
				return hold("it moves mail to %s", strings.ToLower(s))
			}
		}
		return Hold{}
	}
}

// ownCalendar holds a change to any calendar but the user's main one: Google does not say whether a calendar is shared.
func (j *judge) ownCalendar(args map[string]any) Hold {
	id := str(args, "calendarId")
	if id == "" || id == "primary" || j.account != "" && strings.EqualFold(id, j.account) {
		return Hold{}
	}
	return hold("the calendar %s is not the user's main one, and Google does not say who else sees it", id)
}

func eventCreated(_ context.Context, j *judge, args map[string]any) Hold {
	for _, k := range []string{"attendees", "attendeeEmails"} {
		if len(list(args[k])) > 0 {
			return hold("the event has guests, who are invited")
		}
	}
	return j.ownCalendar(args)
}

func eventChanged(ctx context.Context, j *judge, args map[string]any) Hold {
	for _, k := range []string{"addedAttendees", "addedAttendeeEmails", "removedAttendeeEmails"} {
		if len(list(args[k])) > 0 {
			return hold("it changes the event's guests, who are told")
		}
	}
	if h := j.ownCalendar(args); h.Why != "" {
		return h
	}
	q := map[string]any{"eventId": args["eventId"]}
	if args["calendarId"] != nil {
		q["calendarId"] = args["calendarId"]
	}
	ev, err := j.lookup(ctx, Calendar, "get_event", q)
	if err != nil || ev == nil || ev["id"] == nil {
		return hold("the event could not be looked up, so it may have guests")
	}
	for _, a := range list(ev["attendees"]) {
		if m, _ := a.(map[string]any); m == nil || m["self"] != true {
			return hold("the event has guests, who see the change")
		}
	}
	if o, _ := ev["organizer"].(map[string]any); o != nil && !strings.EqualFold(str(o, "email"), j.account) {
		return hold("the event is someone else's")
	}
	return Hold{}
}

// files holds a change to a file others can open.
func files(key string) func(context.Context, *judge, map[string]any) Hold {
	return func(ctx context.Context, j *judge, args map[string]any) Hold { return j.file(ctx, str(args, key)) }
}

// file looks up who can open a file: anyone but the user, or a link that opens for anyone, makes it shared.
func (j *judge) file(ctx context.Context, id string) Hold {
	if id == "" {
		return hold("it names no file")
	}
	h := Hold{Resource: "drive:" + id}
	res, err := j.lookup(ctx, Drive, "get_file_permissions", map[string]any{"fileId": id})
	perms := list(res["permissions"])
	if err != nil || len(perms) == 0 || j.account == "" {
		h.Why = "agent-mesh could not see who else has the file, so it counts as shared"
		return h
	}
	others := 0
	for _, p := range perms {
		m, _ := p.(map[string]any)
		switch {
		case str(m, "type") == "anyone" || str(m, "id") == "anyoneWithLink":
			h.Why = "anyone with the link can open the file"
			return h
		case str(m, "type") != "user" || !strings.EqualFold(str(m, "emailAddress"), j.account):
			others++
		}
	}
	if others > 0 {
		h.Why = fmt.Sprintf("the file is shared with %d other(s)", others)
		return h
	}
	return Hold{}
}

// folder judges where a file lands. My Drive itself is the user's alone.
func (j *judge) folder(ctx context.Context, id string) Hold {
	if id == "" || id == "root" {
		return Hold{}
	}
	h := j.file(ctx, id)
	if h.Why != "" {
		h.Why = "the folder it goes to is not only the user's: " + h.Why
	}
	return h
}

func fileCreated(ctx context.Context, j *judge, args map[string]any) Hold {
	return j.folder(ctx, str(args, "parentId"))
}

func fileCopied(ctx context.Context, j *judge, args map[string]any) Hold {
	parent := str(args, "parentId")
	if parent == "" {
		// The copy lands beside the original.
		meta, err := j.lookup(ctx, Drive, "get_file_metadata", map[string]any{"fileId": args["fileId"], "excludeContentSnippets": true})
		if parent = str(meta, "parentId"); err != nil || parent == "" {
			return hold("agent-mesh could not see which folder the copy goes to, so it counts as shared")
		}
	}
	return j.folder(ctx, parent)
}

func fileUpdated(ctx context.Context, j *judge, args map[string]any) Hold {
	// The listed fields change what the file says of itself; the others change who may do what with it.
	for k := range args {
		if !slices.Contains([]string{"fileId", "title", "description", "starred", "parentId", "folderColorRgb", "etag", "upsertAppProperties", "removeAppProperties"}, k) {
			return hold("%s changes who can do what with the file", k)
		}
	}
	if h := j.file(ctx, str(args, "fileId")); h.Why != "" {
		if str(args, "parentId") != "" {
			h.Resource = "" // a move is not an edit: it is approved each time
		}
		return h
	}
	h := j.folder(ctx, str(args, "parentId"))
	h.Resource = ""
	return h
}

// ── what the user reads ──

// previewFirst are the arguments shown first, in this order; the rest follow by name.
var previewFirst = []string{"to", "cc", "bcc", "replyAll", "sender", "toRecipients", "ccRecipients", "bccRecipients", "emailAddress", "role", "attendees", "attendeeEmails", "subject", "summary", "title", "content", "startTime", "endTime", "body", "plaintextBody", "htmlBody"}

// Preview is everything a call would do, for the user to read, and a fingerprint of what it refers to but does not
// carry: a saved draft, which could change between the user's yes and the send.
func Preview(ctx context.Context, service, tool string, args map[string]any, lookup Lookup) (text, fingerprint string, err error) {
	var b strings.Builder
	write(&b, args, "")
	about := func(title, svc, t string, q map[string]any, keys ...string) map[string]any {
		got, lerr := lookup(ctx, svc, t, q)
		if lerr != nil || got == nil {
			fmt.Fprintf(&b, "\n%s could not be read.\n", title)
			return nil
		}
		show := map[string]any{}
		for k, v := range got {
			// Without a list everything is shown but what says nothing to the user, so a new field is never hidden.
			if len(keys) > 0 && slices.Contains(keys, k) || len(keys) == 0 && !slices.Contains([]string{"id", "threadId", "messageId", "labelIds", "snippet", "date"}, k) {
				show[k] = v
			}
		}
		fmt.Fprintf(&b, "\n%s:\n", title)
		write(&b, show, "  ")
		return got
	}
	switch service {
	case Gmail:
		if id := str(args, "draftId"); id != "" {
			d := about("The saved draft it sends", Gmail, "get_draft", map[string]any{"draftId": id, "messageFormat": "FULL_CONTENT"})
			if d == nil {
				return "", "", fmt.Errorf("the draft %s could not be read, so the user can't be shown what it says", Clean(id))
			}
			fingerprint = fingerprintOf(d)
		}
		for _, k := range []string{"messageId", "replyToMessageId"} {
			if id := str(args, k); id != "" {
				about("The message it is about", Gmail, "get_message", map[string]any{"messageId": id, "messageFormat": "FULL_CONTENT"},
					"sender", "toRecipients", "ccRecipients", "date", "subject", "plaintextBody", "attachments")
			}
		}
		if id := str(args, "threadId"); id != "" {
			about("The conversation it is about", Gmail, "get_thread", map[string]any{"threadId": id, "messageFormat": "MINIMAL"})
		}
	case Calendar:
		if id := str(args, "eventId"); id != "" {
			q := map[string]any{"eventId": id}
			if args["calendarId"] != nil {
				q["calendarId"] = args["calendarId"]
			}
			about("The event it is about", Calendar, "get_event", q, "summary", "start", "end", "attendees", "organizer", "location", "description")
		}
	case Todoist:
		// The things a change names only by id, as they are now.
		ids := list(args["ids"])
		for _, key := range []string{"tasks", "sections", "comments", "reminders", "projects"} {
			for _, x := range list(args[key]) {
				if m, _ := x.(map[string]any); m != nil && m["id"] != nil {
					ids = append(ids, m["id"])
				}
			}
		}
		kind := "task"
		if strings.Contains(tool, "project") {
			kind = "project"
		} else if strings.Contains(tool, "section") {
			kind = "section"
		} else if t := str(args, "type"); t != "" {
			kind = t
		}
		if id := str(args, "id"); id != "" {
			ids = append(ids, id)
		} else if id := str(args, "projectId"); id != "" {
			ids, kind = append(ids, id), "project"
		}
		for i, id := range ids {
			if i == 10 {
				fmt.Fprintf(&b, "\n(%d more not looked up)\n", len(ids)-i)
				break
			}
			got, lerr := lookup(ctx, Todoist, "fetch-object", map[string]any{"type": kind, "id": id})
			o, _ := got["object"].(map[string]any)
			if lerr != nil || o == nil {
				continue // its id is shown above
			}
			name := str(o, "content")
			if name == "" {
				name = str(o, "name")
			}
			fmt.Fprintf(&b, "\n%s %v is: %s\n", kind, id, Clean(name))
		}
	case Drive, Docs, Sheets, Slides:
		for _, k := range []string{"fileId", "documentId", "spreadsheetId", "destinationSpreadsheetId", "presentationId", "parentId"} {
			if id := str(args, k); id != "" && id != "root" {
				about("The file in "+k, Drive, "get_file_metadata", map[string]any{"fileId": id, "excludeContentSnippets": true}, "title", "mimeType", "owner", "viewUrl")
			}
		}
	}
	return b.String(), fingerprint, nil
}

// fingerprintOf is a fingerprint of a value: Go writes a map's keys in order, so the same draft gives the same one.
func fingerprintOf(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

const encodedShown = 200 // an encoded value longer than this is named by its size

func write(b *strings.Builder, m map[string]any, indent string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	rank := func(k string) int {
		if i := slices.Index(previewFirst, k); i >= 0 {
			return i
		}
		return len(previewFirst)
	}
	slices.SortFunc(keys, func(x, y string) int {
		if rank(x) != rank(y) {
			return rank(x) - rank(y)
		}
		return strings.Compare(x, y)
	})
	for _, k := range keys {
		writeValue(b, Clean(k), m[k], indent)
	}
}

func writeValue(b *strings.Builder, k string, v any, indent string) {
	switch v := v.(type) {
	case nil:
	case string:
		text := Clean(v)
		switch {
		case strings.Contains(strings.ToLower(k), "base64") && len(text) > encodedShown:
			fmt.Fprintf(b, "%s%s: (a file of about %d KB)\n", indent, k, len(text)*3/4/1024+1)
		case strings.Contains(text, "\n"):
			fmt.Fprintf(b, "%s%s:\n%s  %s\n", indent, k, indent, strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n"+indent+"  "))
		default:
			fmt.Fprintf(b, "%s%s: %s\n", indent, k, text)
		}
	case map[string]any:
		fmt.Fprintf(b, "%s%s:\n", indent, k)
		write(b, v, indent+"  ")
	case []any:
		plain := make([]string, 0, len(v))
		for _, x := range v {
			if _, isMap := x.(map[string]any); isMap {
				plain = nil
				break
			}
			if s, ok := x.(string); ok {
				plain = append(plain, Clean(s))
				continue
			}
			raw, _ := json.Marshal(x)
			plain = append(plain, Clean(string(raw)))
		}
		if plain != nil {
			fmt.Fprintf(b, "%s%s: %s\n", indent, k, strings.Join(plain, ", "))
			return
		}
		for i, x := range v {
			writeValue(b, fmt.Sprintf("%s %d", k, i+1), x, indent)
		}
	default:
		raw, _ := json.Marshal(v)
		fmt.Fprintf(b, "%s%s: %s\n", indent, k, raw)
	}
}
