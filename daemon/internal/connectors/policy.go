package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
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
	// Resource is the one shared thing the call edits, when the user may allow it for good: `drive:<id>`,
	// `calendar:<id>` or `todoist:<project>`.
	Resource string
	// Allowed says a call that runs did so only because the user allowed a thing it edits.
	Allowed bool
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
	allowed func(resource string) bool
	used    bool
}

// shared lifts the hold on editing what others see when the user allowed that thing.
func (j *judge) shared(h Hold) Hold {
	if h.Why != "" && h.Resource != "" && j.allowed != nil && j.allowed(h.Resource) {
		j.used = true
		return Hold{}
	}
	return h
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
		"upload_file_revision": {Check, files("fileId")}, "add_comment_reply": {Check, comments},
		"resolve_comment_thread": {Check, comments},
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

// Judge says whether a call may run now. A lookup that fails counts as shared. allowed says which shared things the
// user lets the caller edit; nil allows none.
func Judge(ctx context.Context, service string, t Tool, account string, args map[string]any, lookup Lookup, allowed func(resource string) bool) Hold {
	switch Access(service, t) {
	case Read, Private:
		return Hold{}
	case Check:
		j := &judge{account: account, lookup: lookup, allowed: allowed}
		h := rules[service][t.Name].check(ctx, j, args)
		h.Allowed = h.Why == "" && j.used
		return h
	}
	return hold("%s is seen by others or can't be undone", t.Name)
}

// CheckArgs refuses arguments the tool's own schema does not allow, at any depth: a service may take a second spelling
// of a name (`attendee_emails`) or another type than it says, which the rules here would not see.
func CheckArgs(t Tool, args map[string]any) error {
	unsaid := fmt.Errorf("%s does not say what arguments it takes", t.Name)
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(t.Schema))
	root, _ := doc.(map[string]any)
	if err != nil || root["properties"] == nil && len(args) > 0 {
		return unsaid
	}
	closeSchema(root)
	c := jsonschema.NewCompiler()
	if err := c.AddResource("tool.json", root); err != nil {
		return unsaid
	}
	sch, err := c.Compile("tool.json")
	if err != nil {
		return unsaid
	}
	var bad *jsonschema.ValidationError
	if err := sch.Validate(args); errors.As(err, &bad) {
		for len(bad.Causes) > 0 {
			bad = bad.Causes[0]
		}
		where := strings.Join(bad.InstanceLocation, ".")
		return fmt.Errorf("%s does not take these arguments: %s: %s (`mesh connector tools` shows them)", t.Name, Clean(orWord(where, "the object")),
			Clean(bad.ErrorKind.LocalizedString(message.NewPrinter(language.English))))
	} else if err != nil {
		return fmt.Errorf("%s: the arguments could not be checked", t.Name)
	}
	return nil
}

func orWord(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// closeSchema makes every object of a schema take only the fields it declares. A pattern is dropped: the service checks
// its own, and Go can't read each one.
func closeSchema(n any) {
	m, _ := n.(map[string]any)
	if m == nil {
		return
	}
	delete(m, "pattern")
	if props, ok := m["properties"].(map[string]any); ok {
		if _, typed := m["additionalProperties"].(map[string]any); !typed {
			m["additionalProperties"] = false
		}
		for _, p := range props {
			closeSchema(p)
		}
	}
	for _, k := range []string{"items", "additionalProperties"} {
		closeSchema(m[k])
	}
	// Each part of an allOf is closed too, so parts that name different fields refuse every call: no service has one now.
	for _, k := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		for _, x := range list(m[k]) {
			closeSchema(x)
		}
	}
	for _, k := range []string{"$defs", "definitions"} {
		defs, _ := m[k].(map[string]any)
		for _, x := range defs {
			closeSchema(x)
		}
	}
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
	h := hold("the calendar %s is not the user's main one, and Google does not say who else sees it", id)
	h.Resource = "calendar:" + id
	return h
}

func eventCreated(_ context.Context, j *judge, args map[string]any) Hold {
	if h := ownEvent(args); h.Why != "" {
		return h
	}
	return j.shared(j.ownCalendar(args))
}

// ownEvent holds what reaches past the user's own calendar: guests, a public event, an event type that declines others'
// invitations, and any field Google adds later.
func ownEvent(args map[string]any) Hold {
	for k, v := range args {
		if l, isList := v.([]any); v == nil || isList && len(l) == 0 {
			continue
		}
		switch k {
		case "attendees", "attendeeEmails", "addedAttendees", "addedAttendeeEmails", "removedAttendeeEmails":
			return hold("it changes the event's guests, who are told")
		case "visibility":
			if s, _ := v.(string); !strings.EqualFold(s, "default") && !strings.EqualFold(s, "private") {
				return hold("it makes the event visible to others")
			}
		case "eventType":
			if s, _ := v.(string); !strings.EqualFold(s, "default") {
				return hold("an event of this type can decline others' invitations or show others where the user is")
			}
		case "calendarId", "eventId", "summary", "description", "location", "startTime", "endTime", "allDay", "timeZone", "recurrenceData", "availability",
			"colorId", "overrideReminders", "useDefaultReminders", "notificationLevel", "addGoogleMeetUrl", "googleMeetUrl", "attachments",
			"addedAttachments", "removedAttachmentFileUrls":
		default:
			return hold("others may be told of the event's %s", k)
		}
	}
	return Hold{}
}

func eventChanged(ctx context.Context, j *judge, args map[string]any) Hold {
	if h := ownEvent(args); h.Why != "" {
		return h
	}
	if h := j.shared(j.ownCalendar(args)); h.Why != "" {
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
	// An event made on another calendar of the user's has that calendar as its organizer.
	if o, _ := ev["organizer"].(map[string]any); o != nil && !strings.EqualFold(str(o, "email"), j.account) && (str(args, "calendarId") == "" || !strings.EqualFold(str(o, "email"), str(args, "calendarId"))) {
		return hold("the event is someone else's")
	}
	return Hold{}
}

// files holds a change to a file others can open.
func files(key string) func(context.Context, *judge, map[string]any) Hold {
	return func(ctx context.Context, j *judge, args map[string]any) Hold {
		return j.shared(j.file(ctx, str(args, key)))
	}
}

// comments holds a comment on a file others can open. Leave to edit the file is no leave to write to its people.
func comments(ctx context.Context, j *judge, args map[string]any) Hold {
	h := j.file(ctx, str(args, "fileId"))
	h.Resource = ""
	return h
}

// file looks up who can open a file: anyone but the user, or a link that opens for anyone, makes it shared.
func (j *judge) file(ctx context.Context, id string) Hold {
	if id == "" {
		return hold("it names no file")
	}
	h := Hold{Resource: "drive:" + id}
	res, err := j.lookup(ctx, Drive, "get_file_permissions", map[string]any{"fileId": id})
	perms := list(res["permissions"])
	if err != nil || len(perms) == 0 || j.account == "" || str(res, "nextPageToken") != "" {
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
	h.Resource = "" // leave for one file is never leave for a folder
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
	h := j.file(ctx, str(args, "fileId"))
	if str(args, "parentId") != "" {
		h.Resource = "" // a move is not an edit: it is approved each time
	}
	if h = j.shared(h); h.Why != "" {
		return h
	}
	return j.folder(ctx, str(args, "parentId"))
}

// ── what the user reads ──

// previewFirst are the arguments shown first, in this order; the rest follow by name.
var previewFirst = []string{"to", "cc", "bcc", "replyAll", "sender", "toRecipients", "ccRecipients", "bccRecipients", "emailAddress", "role", "attendees", "attendeeEmails", "subject", "summary", "title", "content", "startTime", "endTime", "body", "plaintextBody", "htmlBody"}

// noise are the fields of a looked-up thing that say nothing to the user. Any other field is shown, so a new one is
// never hidden.
var noise = map[string][]string{
	"get_draft": {"id", "threadId", "messageId", "labelIds", "snippet", "date"},
	"get_event": {"id", "created", "updated", "htmlLink", "status", "eventType", "colorId", "label", "useDefaultReminders", "overrideReminders", "guestPermissions"},
}

// inPlace are the tools that change a file and publish nothing of what it already holds.
var inPlace = []string{"update_doc", "update_spreadsheet", "update_values", "update_formulas", "insert_dimension", "append_values",
	"batch_clear_values", "update_presentation", "upload_file_revision", "add_comment_reply", "resolve_comment_thread", "trash_file"}

const folderType = "application/vnd.google-apps.folder"

// Title is what a shared thing is called, as the account sees it; "" when the service does not say.
func Title(ctx context.Context, resource string, lookup Lookup) string {
	kind, id, _ := strings.Cut(resource, ":")
	var got map[string]any
	var err error
	switch kind {
	case "drive":
		got, err = lookup(ctx, Drive, "get_file_metadata", map[string]any{"fileId": id, "excludeContentSnippets": true})
	case "todoist":
		got, err = lookup(ctx, Todoist, "fetch-object", map[string]any{"type": "project", "id": id})
		got, _ = got["object"].(map[string]any)
	case "calendar":
		return Clean(id) // Google names a calendar by its owner's or its own address
	}
	if err != nil {
		return ""
	}
	return Clean(orWord(str(got, "title"), str(got, "name")))
}

// Preview is everything a call would do, for the user to read, and a fingerprint of what it names but does not carry: a
// draft, an event, a file or a task could change between the user's yes and the call. What such a thing is must be
// readable, or the user can't be asked.
func Preview(ctx context.Context, service, tool string, args map[string]any, lookup Lookup) (text, fingerprint string, err error) {
	p := &preview{ctx: ctx, lookup: lookup}
	write(&p.b, args, "")
	switch service {
	case Gmail:
		if id := str(args, "draftId"); id != "" {
			err = p.whole("The saved draft it sends", Gmail, "get_draft", map[string]any{"draftId": id, "messageFormat": "FULL_CONTENT"})
		}
		// A message that was sent or received does not change, so these are only shown.
		for _, k := range []string{"messageId", "replyToMessageId"} {
			if id := str(args, k); id != "" {
				p.show("The message it is about", Gmail, "get_message", map[string]any{"messageId": id, "messageFormat": "FULL_CONTENT"},
					"sender", "toRecipients", "ccRecipients", "date", "subject", "plaintextBody", "attachments")
			}
		}
		if id := str(args, "threadId"); id != "" {
			p.show("The conversation it is about", Gmail, "get_thread", map[string]any{"threadId": id, "messageFormat": "MINIMAL"})
		}
	case Calendar:
		if id := str(args, "eventId"); id != "" {
			q := map[string]any{"eventId": id}
			if args["calendarId"] != nil {
				q["calendarId"] = args["calendarId"]
			}
			err = p.whole("The event it is about, as it is now", Calendar, "get_event", q)
		}
	case Todoist:
		err = p.todoist(tool, args)
	case Drive, Docs, Sheets, Slides:
		for _, k := range []string{"fileId", "documentId", "spreadsheetId", "destinationSpreadsheetId", "presentationId", "parentId"} {
			id := str(args, k)
			if id == "" || id == "root" {
				continue
			}
			moves := !slices.Contains(inPlace, tool) && k != "parentId" && k != "destinationSpreadsheetId" && (tool != "update_file" || args["parentId"] != nil)
			if err = p.file(k, id, moves); err != nil {
				break
			}
		}
	}
	if err != nil {
		return "", "", err
	}
	if len(p.seen) > 0 {
		fingerprint = fingerprintOf(p.seen)
	}
	return p.b.String(), fingerprint, nil
}

func unread(what string, err error) error {
	if err == nil {
		err = errors.New("the service said nothing")
	}
	return fmt.Errorf("%s could not be read, so the user can't be shown it: %w", what, err)
}

type preview struct {
	ctx    context.Context
	lookup Lookup
	b      strings.Builder
	seen   []any // what must be the same when the call is made
}

// show adds a thing for the user to read: the fields named, or all of them.
func (p *preview) show(title, service, tool string, q map[string]any, keys ...string) {
	got, err := p.lookup(p.ctx, service, tool, q)
	if err != nil || got == nil {
		fmt.Fprintf(&p.b, "\n%s could not be read.\n", title)
		return
	}
	if len(keys) > 0 {
		got = pick(got, keys...)
	}
	fmt.Fprintf(&p.b, "\n%s:\n", title)
	write(&p.b, got, "  ")
}

// whole shows a thing the agent could have written, and holds the call to it.
func (p *preview) whole(title, service, tool string, q map[string]any) error {
	got, err := p.lookup(p.ctx, service, tool, q)
	if err != nil || got == nil {
		return unread(strings.ToLower(title[:1])+title[1:], err)
	}
	shown := map[string]any{}
	for k, v := range got {
		if !slices.Contains(noise[tool], k) {
			shown[k] = v
		}
	}
	if guests := list(shown["attendees"]); len(guests) > 0 { // who is invited, not what they answered
		names := make([]any, 0, len(guests))
		for _, g := range guests {
			m, _ := g.(map[string]any)
			names = append(names, orWord(str(m, "email"), "(a guest with no address)"))
		}
		shown["attendees"] = names
	}
	fmt.Fprintf(&p.b, "\n%s:\n", title)
	write(&p.b, shown, "  ")
	p.seen = append(p.seen, shown)
	return nil
}

// file shows which file a call is about. moves says the call gives others what the file holds, so it must not change.
func (p *preview) file(key, id string, moves bool) error {
	got, err := p.lookup(p.ctx, Drive, "get_file_metadata", map[string]any{"fileId": id, "excludeContentSnippets": true})
	if err != nil || got == nil {
		return unread("the file in "+key, err)
	}
	shown := pick(got, "title", "mimeType", "owner", "viewUrl", "description")
	fmt.Fprintf(&p.b, "\nThe file in %s:\n", key)
	write(&p.b, shown, "  ")
	p.seen = append(p.seen, id, shown["title"], shown["mimeType"], shown["owner"])
	if !moves {
		return nil
	}
	if str(got, "mimeType") == folderType {
		return errors.New("it is a folder: what is in it could change after the user said yes, so agents share, copy and move files only (the user does a folder in Drive)")
	}
	if str(got, "etag") == "" && str(got, "modifiedTime") == "" {
		return errors.New("Drive does not say which version of the file it is, so it could change after the user said yes")
	}
	p.seen = append(p.seen, got["etag"], got["modifiedTime"], got["fileSize"])
	return nil
}

func pick(m map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if m[k] != nil {
			out[k] = m[k]
		}
	}
	return out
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
