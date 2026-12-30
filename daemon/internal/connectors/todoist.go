package connectors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Todoist's writes come as lists. An entry is judged by the project it is in or goes to: Todoist says of each project
// whether it is shared, and a workspace's project counts as shared.

const todoistMax = 30 // entries of one call that are looked up; more wait for the user

var todoistRules = map[string]rule{
	"add-tasks":        {Check, entries("tasks", taskPlaced)},
	"update-tasks":     {Check, entries("tasks", taskChanged)},
	"reschedule-tasks": {Check, entries("tasks", taskChanged)},
	"complete-tasks":   {Check, tasksByID}, "uncomplete-tasks": {Check, tasksByID},
	"add-sections":  {Check, entries("sections", taskPlaced)},
	"add-comments":  {Check, entries("comments", commented)},
	"add-reminders": {Check, entries("reminders", reminded)},
	"add-projects":  {Check, entries("projects", projectAdded)},
	"add-labels":    {access: Private}, "add-filters": {access: Private},
}

// todoist is the lookups of one call.
type todoist struct {
	*judge
	projects map[string]Hold
	// strict is set for an entry that does more than edit what is in a project (a comment, a move, a new subproject):
	// leave for a project does not cover it.
	strict bool
}

func entries(key string, one func(context.Context, *todoist, map[string]any) Hold) func(context.Context, *judge, map[string]any) Hold {
	return func(ctx context.Context, j *judge, args map[string]any) Hold {
		all := list(args[key])
		if len(all) > todoistMax {
			return hold("it changes %d things at once, more than are looked up (%d)", len(all), todoistMax)
		}
		t := &todoist{judge: j, projects: map[string]Hold{}}
		for _, x := range all {
			m, ok := x.(map[string]any)
			if !ok {
				return hold("an entry of %s is no object", key)
			}
			for k, v := range m {
				if _, isText := v.(string); v != nil && !isText && (k == "id" || strings.HasSuffix(k, "Id")) {
					return hold("%s of an entry of %s is no text", Clean(k), key)
				}
			}
			t.strict = false
			if h := one(ctx, t, m); h.Why != "" {
				return h
			}
		}
		return Hold{}
	}
}

func tasksByID(ctx context.Context, j *judge, args map[string]any) Hold {
	ids := list(args["ids"])
	if len(ids) > todoistMax {
		return hold("it changes %d things at once, more than are looked up (%d)", len(ids), todoistMax)
	}
	t := &todoist{judge: j, projects: map[string]Hold{}}
	for _, x := range ids {
		id, _ := x.(string)
		if h := t.inProjectOf(ctx, "task", id); h.Why != "" {
			return h
		}
	}
	return Hold{}
}

// project judges a project. The user's Inbox is theirs alone.
func (t *todoist) project(ctx context.Context, id string) Hold {
	if id == "" || strings.EqualFold(id, "inbox") {
		return Hold{}
	}
	h, ok := t.projects[id]
	if !ok {
		h = t.lookProject(ctx, id)
		t.projects[id] = h
	}
	if t.strict {
		h.Resource = ""
		return h
	}
	return t.shared(h)
}

func (t *todoist) lookProject(ctx context.Context, id string) Hold {
	got, err := t.lookup(ctx, Todoist, "fetch-object", map[string]any{"type": "project", "id": id})
	p, _ := got["object"].(map[string]any)
	shared, said := p["isShared"].(bool)
	var h Hold
	switch {
	case err != nil || !said:
		h = hold("agent-mesh could not see whether the project is shared, so it counts as shared")
	case shared || str(p, "workspaceId") != "":
		h = hold("the project %s is shared with others", Clean(str(p, "name")))
		h.Resource = "todoist:" + id
	}
	return h
}

// inProjectOf judges the project a task or section is in.
func (t *todoist) inProjectOf(ctx context.Context, kind, id string) Hold {
	got, err := t.lookup(ctx, Todoist, "fetch-object", map[string]any{"type": kind, "id": id})
	o, _ := got["object"].(map[string]any)
	pid := str(o, "projectId")
	if err != nil || pid == "" {
		return hold("agent-mesh could not see which project a %s is in, so it counts as shared", kind)
	}
	return t.project(ctx, pid)
}

// someone reports a field that names a person other than the user.
func someone(m map[string]any, key string) bool {
	v, given := m[key]
	s, isText := v.(string)
	return given && v != nil && (!isText || s != "" && !strings.EqualFold(s, "me"))
}

// taskPlaced judges where an entry goes: under a task, in a section, in a project, else the Inbox.
func taskPlaced(ctx context.Context, t *todoist, m map[string]any) Hold {
	if someone(m, "responsibleUser") {
		return hold("it assigns a task to someone")
	}
	if id := str(m, "parentId"); id != "" {
		if h := t.inProjectOf(ctx, "task", id); h.Why != "" {
			return h
		}
	}
	if id := str(m, "sectionId"); id != "" {
		if h := t.inProjectOf(ctx, "section", id); h.Why != "" {
			return h
		}
	}
	return t.project(ctx, str(m, "projectId"))
}

func taskChanged(ctx context.Context, t *todoist, m map[string]any) Hold {
	t.strict = m["projectId"] != nil || m["sectionId"] != nil || m["parentId"] != nil // a move is approved each time
	if h := t.inProjectOf(ctx, "task", str(m, "id")); h.Why != "" {
		return h
	}
	return taskPlaced(ctx, t, m)
}

func commented(ctx context.Context, t *todoist, m map[string]any) Hold {
	t.strict = true
	if _, isList := m["notifyUsers"].([]any); m["notifyUsers"] != nil && !isList {
		return hold("the comment notifies someone")
	}
	for _, u := range list(m["notifyUsers"]) {
		if s, _ := u.(string); s != "me" && s != "none" {
			return hold("the comment notifies someone")
		}
	}
	if id := str(m, "taskId"); id != "" {
		if h := t.inProjectOf(ctx, "task", id); h.Why != "" {
			return h
		}
	}
	return t.project(ctx, str(m, "projectId"))
}

func reminded(ctx context.Context, t *todoist, m map[string]any) Hold {
	if someone(m, "notifyUser") {
		return hold("it reminds someone else")
	}
	return t.inProjectOf(ctx, "task", str(m, "taskId"))
}

func projectAdded(ctx context.Context, t *todoist, m map[string]any) Hold {
	t.strict = true
	if m["workspace"] != nil || m["workspaceId"] != nil || m["folderId"] != nil {
		return hold("the project goes to a workspace, where others see it")
	}
	return t.project(ctx, str(m, "parentId"))
}

// ── what the user reads ──

// named are the fields of a list's entries that name something by its id, and what each one names.
var named = map[string]map[string]string{
	"tasks":     {"id": "task", "parentId": "task", "sectionId": "section", "projectId": "project"},
	"sections":  {"id": "section", "projectId": "project"},
	"comments":  {"id": "comment", "taskId": "task", "projectId": "project"},
	"reminders": {"id": "reminder", "taskId": "task"},
	"projects":  {"id": "project", "parentId": "project"},
}

// todoist shows the things a change names only by id as they are now, and holds the call to them.
func (p *preview) todoist(tool string, args map[string]any) error {
	if tool == "project-move" {
		return errors.New("it moves a whole project: what is in it could change after the user said yes, so the user moves it in Todoist")
	}
	type ref struct{ kind, id string }
	var refs []ref
	add := func(kind string, v any) {
		if id, _ := v.(string); id != "" && !strings.EqualFold(id, "inbox") && !slices.Contains(refs, ref{kind, id}) {
			refs = append(refs, ref{kind, id})
		}
	}
	of := "task"
	for _, k := range []string{"project", "section", "comment", "reminder", "label", "filter"} {
		if strings.Contains(tool, k) {
			of = k
		}
	}
	of = orWord(str(args, "type"), of)
	for _, id := range list(args["ids"]) {
		add(of, id)
	}
	add(of, args["id"])
	add("project", args["projectId"])
	add("task", args["taskId"])
	for _, key := range []string{"tasks", "sections", "comments", "reminders", "projects"} {
		for _, x := range list(args[key]) {
			m, _ := x.(map[string]any)
			for _, field := range []string{"id", "taskId", "parentId", "sectionId", "projectId"} {
				if kind := named[key][field]; kind != "" {
					add(kind, m[field])
				}
			}
			if id := str(m, "id"); key == "tasks" && id != "" && (m["projectId"] != nil || m["sectionId"] != nil || m["parentId"] != nil) {
				if err := p.movesAlone(id); err != nil {
					return err
				}
			}
		}
	}
	if tool == "delete-object" && slices.Contains([]string{"task", "section", "project", "folder"}, of) {
		p.b.WriteString("\nWhat is inside it (subtasks, tasks, sections, comments) is deleted too, and may not be shown here.\n")
	}
	if len(refs) > todoistMax {
		return fmt.Errorf("it names %d things, more than the user can be shown at once (%d): split it", len(refs), todoistMax)
	}
	for _, r := range refs {
		got, err := p.lookup(p.ctx, Todoist, "fetch-object", map[string]any{"type": r.kind, "id": r.id})
		o, _ := got["object"].(map[string]any)
		if err != nil || o == nil {
			if r.kind == "task" {
				return unread("the task "+Clean(r.id), err)
			}
			fmt.Fprintf(&p.b, "\nThe %s %s could not be read.\n", Clean(r.kind), Clean(r.id))
			p.seen = append(p.seen, r.id, "not read")
			continue
		}
		shown := pick(o, "content", "name", "description")
		fmt.Fprintf(&p.b, "\nThe %s %s:\n", Clean(r.kind), Clean(r.id))
		write(&p.b, shown, "  ")
		p.seen = append(p.seen, r.id, shown, pick(o, "projectId", "sectionId", "parentId"))
	}
	return nil
}

// movesAlone refuses to move a task that takes subtasks or comments along, which the user would not see.
func (p *preview) movesAlone(id string) error {
	for _, q := range []struct{ tool, key, of string }{{"find-tasks", "tasks", "parentId"}, {"find-comments", "comments", "taskId"}} {
		got, err := p.lookup(p.ctx, Todoist, q.tool, map[string]any{q.of: id})
		found, said := got[q.key].([]any)
		if err != nil || !said {
			return unread("what the task "+Clean(id)+" takes along", err)
		}
		if len(found) > 0 {
			return fmt.Errorf("the task %s has %s, which would go with it and could change after the user said yes: the user moves it in Todoist, or you add a new task there", Clean(id), q.key)
		}
	}
	return nil
}
