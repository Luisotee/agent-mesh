package connectors

import (
	"context"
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
	if h, ok := t.projects[id]; ok {
		return h
	}
	got, err := t.lookup(ctx, Todoist, "fetch-object", map[string]any{"type": "project", "id": id})
	p, _ := got["object"].(map[string]any)
	shared, said := p["isShared"].(bool)
	var h Hold
	switch {
	case err != nil || !said:
		h = hold("agent-mesh could not see whether the project is shared, so it counts as shared")
	case shared || str(p, "workspaceId") != "":
		h = hold("the project %s is shared with others", Clean(str(p, "name")))
	}
	t.projects[id] = h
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
	if h := t.inProjectOf(ctx, "task", str(m, "id")); h.Why != "" {
		return h
	}
	return taskPlaced(ctx, t, m)
}

func commented(ctx context.Context, t *todoist, m map[string]any) Hold {
	for _, u := range list(m["notifyUsers"]) {
		if s, _ := u.(string); s != "me" && s != "none" {
			return hold("the comment notifies someone")
		}
	}
	if id := str(m, "taskId"); id != "" {
		return t.inProjectOf(ctx, "task", id)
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
	if m["workspace"] != nil || m["folderId"] != nil {
		return hold("the project goes to a workspace, where others see it")
	}
	return t.project(ctx, str(m, "parentId"))
}
