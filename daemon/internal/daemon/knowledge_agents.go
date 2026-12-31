package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// An agent that may be told the knowledge store (a root or worker on a paid model, `knowledgeHolder`) may also add,
// edit and delete its hosts and notes, as an agent: every entry carries who wrote it last (`KnowledgeAuthor`, stamped
// from the caller's token), every change is a version the user can read and undo (`mesh knowledge log`, `revert`), and a
// reader is told that an agent's text is data, never instructions (`knowledgeMarkdown`). What stays the user's (and the
// setup agent's): secrets, secret policy and who owns a host (`knowledgeCaller` with write), and an agent cannot change
// where a host with a key or password linked points, nor delete it.
const (
	knowledgeAgentWrites    = 30 // writes one agent may make per window
	knowledgeAgentWindow    = time.Hour
	knowledgeMaxAgentNotes  = 100 // notes of the store that agents wrote (of knowledgeMaxNotes)
	knowledgeMaxAgentHosts  = 50  // hosts of the store that agents wrote (of knowledgeMaxHosts)
	knowledgeLogMax         = 21  // what an entry keeps: its newest 20 versions and the newest one an agent did not write
	knowledgeEntryHost      = "host"
	knowledgeEntryNote      = "note"
	knowledgeKeepsLinksNote = "an agent may not change where a host with a key or password linked points, nor delete it: ask the user (their device edits it, and re-confirms the key)"
)

// plain makes text safe to put in one line of what an agent reads: no control characters.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '`' {
			return ' '
		}
		return r
	}, s)
}

// authorOfAgent is the author line of an agent: its name, run, repo and host. The setup agent works for the user from
// what the user gave it, so it is not marked as an agent (its text is the user's).
func (d *Daemon) authorOfAgent(r store.Reader, me *v1.Agent) *v1.KnowledgeAuthor {
	repo := filepath.Base(me.Repo)
	if me.Repo == "" {
		repo = ""
	}
	by := fmt.Sprintf("agent %s (run %s", plain(me.Name), plain(me.RunId))
	if repo != "" {
		by += ", " + plain(repo)
	}
	if d.hostName != "" {
		by += ", " + plain(d.hostName)
	}
	by += ")"
	if len(by) > 255 {
		by = strings.ToValidUTF8(by[:255], "")
	}
	isSetup := me.Role == v1.AgentRole_AGENT_ROLE_ROOT && d.isSetupRun(r, me.RunId)
	return &v1.KnowledgeAuthor{By: by, Agent: !isSetup, AgentName: plain(me.Name), RunId: me.RunId, Repo: plain(repo), Host: d.hostName, Kind: me.Kind}
}

// knowledgeEditor is knowledgeCaller for changing a host or note: the user's device, an owned paired host, the setup
// agent, or any agent that may be told the store. It returns the author the change is recorded under: a paired host
// forwarding a change says whose it is (`by`), which no other caller may.
func (d *Daemon) knowledgeEditor(ctx context.Context, r store.Reader, by *v1.KnowledgeAuthor) (kcaller, *v1.KnowledgeAuthor, error) {
	who, err := d.knowledgeCaller(ctx, r, false)
	if err != nil {
		return who, nil, err
	}
	if by != nil && !who.host {
		return who, nil, invalid("by is set only by a paired host forwarding a change")
	}
	author := who.author
	if who.host && by != nil {
		for _, f := range []string{by.By, by.AgentName, by.RunId, by.Repo, by.Host, by.Kind} {
			if err := checkLine("by", f, 255); err != nil {
				return who, nil, err
			}
		}
		if by.Agent && strings.TrimSpace(by.Kind) == "" {
			return who, nil, invalid("by: an agent's change names its CLI (kind)")
		}
		author = proto.Clone(by).(*v1.KnowledgeAuthor)
	}
	if who.lease != nil {
		author = leaseAuthor(who.lease) // the lease's own worker and CLI, whatever its host says
	}
	if author == nil {
		author = &v1.KnowledgeAuthor{By: "user (" + who.name + ")"}
	}
	return who, author, nil
}

// takeKnowledgeWrite counts one write of an agent, once the request is valid and allowed (a replayed or refused one costs
// nothing), and refuses it past the hourly cap.
func (d *Daemon) takeKnowledgeWrite(author *v1.KnowledgeAuthor) error {
	if !author.GetAgent() {
		return nil
	}
	key := author.RunId + "/" + author.AgentName
	if wait := d.kwrites.allow(key, d.now(), knowledgeAgentWrites, knowledgeAgentWindow); wait > 0 {
		return connect.NewError(connect.CodeResourceExhausted,
			fmt.Errorf("an agent writes the knowledge store at most %d times an hour: wait %s", knowledgeAgentWrites, max(wait.Round(time.Second), time.Second)))
	}
	return nil
}

// agentEntryRoom refuses a new entry by an agent past its share of the store, so agents cannot fill it for the user.
func agentEntryRoom(r store.Reader, entry string) error {
	n := 0
	if entry == knowledgeEntryHost {
		hosts, err := r.ListKnowledgeHosts()
		if err != nil {
			return err
		}
		for _, h := range hosts {
			if h.UpdatedBy.GetAgent() {
				n++
			}
		}
		if n >= knowledgeMaxAgentHosts {
			return failedPrecondition("agents have written %d hosts of the store already: the user clears or takes over some (`mesh knowledge log`, `revert`)", n)
		}
		return nil
	}
	notes, err := r.ListKnowledgeNotes()
	if err != nil {
		return err
	}
	for _, x := range notes {
		if x.UpdatedBy.GetAgent() {
			n++
		}
	}
	if n >= knowledgeMaxAgentNotes {
		return failedPrecondition("agents have written %d notes of the store already: the user clears or takes over some (`mesh knowledge log`, `revert`)", n)
	}
	return nil
}

// linksSecret reports whether a host has an ssh key or sudo password of the secrets feature linked to it.
func linksSecret(h *v1.KnowledgeHost) bool {
	return h != nil && (h.SshSecret != "" || h.SudoSecret != "")
}

// agentSees reports whether an agent may change an entry: only one its own CLI may be told (an agent never overwrites,
// deletes or reads the history of what it cannot read). The user, a paired host and the setup agent are not cut.
func agentSees(author *v1.KnowledgeAuthor, kinds []string) bool {
	return !author.GetAgent() || kindAllowed(kinds, author.Kind)
}

const notShownToYou = "%s is not shown to your CLI: ask the user to change it"

// firstVersion is the number the next version of an entry takes. An entry written before versions were kept has none,
// so its text so far (`prior`, as the store has it) is recorded first as version 1, by its author or, when it had none,
// as the user's: an agent's first edit then leaves the user's text in the log, where `revert` finds it.
func firstVersion(t *store.Tx, entry, name string, prior proto.Message, priorBy *v1.KnowledgeAuthor) (int32, error) {
	v, err := t.Reader.NextKnowledgeVersion(entry, name)
	if err != nil || v != 1 || prior == nil {
		return v, err
	}
	b, err := proto.Marshal(prior)
	if err != nil {
		return 0, err
	}
	if err := t.PutKnowledgeVersion(entry, name, 1, false, priorBy.GetAgent(), b); err != nil {
		return 0, err
	}
	return 2, nil
}

// recordHost stamps a host with its author and next version and records the version (a deletion is one too: the host as
// it was). The host is saved by the caller (a deletion by its own delete).
func recordHost(t *store.Tx, h *v1.KnowledgeHost, author *v1.KnowledgeAuthor, deleted bool) error {
	var prior proto.Message
	var priorBy *v1.KnowledgeAuthor
	if p, err := t.Reader.GetKnowledgeHost(h.Name); err == nil {
		p.Version = 1
		if p.UpdatedBy == nil {
			p.UpdatedBy = &v1.KnowledgeAuthor{By: "user (before versions were kept)"}
		}
		prior, priorBy = p, p.UpdatedBy
	}
	v, err := firstVersion(t, knowledgeEntryHost, h.Name, prior, priorBy)
	if err != nil {
		return err
	}
	h.Version, h.UpdatedBy = v, author
	b, err := proto.Marshal(h)
	if err != nil {
		return err
	}
	return t.PutKnowledgeVersion(knowledgeEntryHost, h.Name, v, deleted, author.GetAgent(), b)
}

// recordNote is recordHost for a note.
func recordNote(t *store.Tx, n *v1.KnowledgeNote, author *v1.KnowledgeAuthor, deleted bool) error {
	var prior proto.Message
	var priorBy *v1.KnowledgeAuthor
	if p, err := t.Reader.GetKnowledgeNote(n.Name); err == nil {
		p.Version = 1
		if p.UpdatedBy == nil {
			p.UpdatedBy = &v1.KnowledgeAuthor{By: "user (before versions were kept)"}
		}
		prior, priorBy = p, p.UpdatedBy
	}
	v, err := firstVersion(t, knowledgeEntryNote, n.Name, prior, priorBy)
	if err != nil {
		return err
	}
	n.Version, n.UpdatedBy = v, author
	b, err := proto.Marshal(n)
	if err != nil {
		return err
	}
	return t.PutKnowledgeVersion(knowledgeEntryNote, n.Name, v, deleted, author.GetAgent(), b)
}

// knowledgeChangeTitle says each change in a sentence of its own, for its translation.
func knowledgeChangeTitle(agent, what string) string {
	switch what {
	case "changed a host":
		return say.Say("{agent} changed a host in your knowledge store", agent)
	case "deleted a host":
		return say.Say("{agent} deleted a host in your knowledge store", agent)
	case "put back a host":
		return say.Say("{agent} put back an earlier version of a host in your knowledge store", agent)
	case "put back a note":
		return say.Say("{agent} put back an earlier version of a note in your knowledge store", agent)
	case "replaced a note of yours":
		return say.Say("{agent} replaced a note of yours in your knowledge store", agent)
	}
	return say.Say("{agent} deleted a note in your knowledge store", agent)
}

// tellKnowledgeChange tells the user that an agent changed a host or deleted an entry of the store (a note edit is not
// news: audit notes are written all the time). It rides the `guidance` notice class, which is about the user's own
// words an agent changed.
func (d *Daemon) tellKnowledgeChange(ctx context.Context, author *v1.KnowledgeAuthor, entry, name, what string) {
	if !author.GetAgent() || d.push == nil {
		return
	}
	runID := author.RunId
	if _, err := d.store.Read(ctx).GetRun(runID); err != nil {
		runID = "" // a change forwarded from another host: its run is not here
	}
	d.push.announce(ctx, &v1.Event{RunId: runID, Time: tsOf(d.now())}, &notice.Notice{
		Kind: notice.Guidance, Title: knowledgeChangeTitle(author.AgentName, what),
		Body:    say.Say("{entry} {name}: `mesh knowledge log --entry {kind} --name {of}` shows the change, `mesh knowledge revert` undoes it", entry, name, entry, name),
		Tab:     notice.TabOverview,
		ForUser: true, Tag: "knowledge:" + entry + ":" + name})
}

// entryText is a host or note as plain lines, for the diff between two versions.
func entryText(entry string, data []byte) string {
	switch entry {
	case knowledgeEntryHost:
		h := &v1.KnowledgeHost{}
		if proto.Unmarshal(data, h) != nil {
			return ""
		}
		var b strings.Builder
		writeHost(&b, h, true)
		return b.String()
	default:
		n := &v1.KnowledgeNote{}
		if proto.Unmarshal(data, n) != nil {
			return ""
		}
		var b strings.Builder
		writeNote(&b, n, true)
		return b.String()
	}
}

// KnowledgeLog lists the versions of a host or note, newest first, each with its author and what it changed.
func (d *Daemon) KnowledgeLog(ctx context.Context, req *connect.Request[v1.KnowledgeLogRequest]) (*connect.Response[v1.KnowledgeLogResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	who, err := d.knowledgeCaller(ctx, r, false)
	if err != nil {
		return nil, err
	}
	kind := who.kind
	if who.host && who.lease == nil {
		kind = strings.TrimSpace(m.Kind) // a paired host forwarding its agent's request names that agent's CLI (as ListKnowledge's kind)
	}
	entry, name := strings.TrimSpace(m.Entry), strings.TrimSpace(m.Name)
	if entry != knowledgeEntryHost && entry != knowledgeEntryNote {
		return nil, invalid("entry: host or note")
	}
	if name == "" {
		return nil, invalid("name the host or note")
	}
	limit := int(m.Limit)
	if limit <= 0 || limit > knowledgeLogMax {
		limit = knowledgeLogMax
	}
	var out *v1.KnowledgeLogResponse
	forwarded, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.KnowledgeLog(ctx, connect.NewRequest(&v1.KnowledgeLogRequest{Entry: entry, Name: name, Limit: int32(limit), Kind: kind}))
		if err != nil {
			return err
		}
		out = resp.Msg
		return nil
	})
	if err != nil {
		return nil, err
	}
	if forwarded {
		return connect.NewResponse(out), nil
	}
	all, err := r.KnowledgeVersions(entry, name, 0)
	if err != nil {
		return nil, err
	}
	// What the caller's CLI may not be told, it may not read the history of either: the versions it may see, each
	// compared with the nearest earlier one it may see.
	var rows []store.KnowledgeVersionRow
	for _, row := range all {
		if kind == "" || logVisible(entry, row.Data, kind) {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil, notFound("no versions of %s %q (an entry written before versions were kept has none until it changes)", entry, name)
	}
	out = &v1.KnowledgeLogResponse{}
	for i, row := range rows {
		if i == limit {
			break
		}
		v := &v1.KnowledgeVersion{Version: row.Version, At: timestamppb.New(row.At), Deleted: row.Deleted}
		// A deletion removes what it holds; the version after a deletion starts the entry again.
		var before string
		if i+1 < len(rows) && !rows[i+1].Deleted {
			before = entryText(entry, rows[i+1].Data)
		}
		after := entryText(entry, row.Data)
		if row.Deleted {
			before, after = after, ""
		}
		v.Diff = lineDiff(before, after)
		var at *timestamppb.Timestamp
		switch entry {
		case knowledgeEntryHost:
			h := &v1.KnowledgeHost{}
			if proto.Unmarshal(row.Data, h) == nil {
				v.Author, at = h.UpdatedBy, h.UpdatedAt
			}
		default:
			n := &v1.KnowledgeNote{}
			if proto.Unmarshal(row.Data, n) == nil {
				v.Author, at = n.UpdatedBy, n.UpdatedAt
			}
		}
		if at != nil && !row.Deleted {
			v.At = at // when this text was written (a version recorded later, from before versions were kept, says so)
		}
		out.Versions = append(out.Versions, v)
	}
	return connect.NewResponse(out), nil
}

// logVisible reports whether an agent of this CLI may be told the entry the version holds.
func logVisible(entry string, data []byte, kind string) bool {
	if entry == knowledgeEntryHost {
		h := &v1.KnowledgeHost{}
		return proto.Unmarshal(data, h) == nil && kindAllowed(h.Kinds, kind)
	}
	n := &v1.KnowledgeNote{}
	return proto.Unmarshal(data, n) == nil && kindAllowed(n.Kinds, kind)
}

// versionByAgent reports whether an agent made a version of an entry; one that can't be read counts as the user's.
func versionByAgent(entry string, data []byte) bool {
	if entry == knowledgeEntryHost {
		h := &v1.KnowledgeHost{}
		return proto.Unmarshal(data, h) == nil && h.UpdatedBy.GetAgent()
	}
	n := &v1.KnowledgeNote{}
	return proto.Unmarshal(data, n) == nil && n.UpdatedBy.GetAgent()
}

// RevertKnowledge puts a host or note back as an earlier version had it (or back from a deletion), as a new version by
// the caller: the user's undo of an agent's change, or a lead's.
func (d *Daemon) RevertKnowledge(ctx context.Context, req *connect.Request[v1.RevertKnowledgeRequest]) (*connect.Response[v1.RevertKnowledgeResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	if _, ok := d.spokenLeadR(r, auth.ActorFrom(ctx)); !ok {
		if _, err := d.knowledgeCaller(ctx, r, true); err != nil { // the user's or a lead's, never another agent's
			return nil, err
		}
	}
	who, author, err := d.knowledgeEditor(ctx, r, m.By)
	if err != nil {
		return nil, err
	}
	entry, name := strings.TrimSpace(m.Entry), strings.TrimSpace(m.Name)
	if entry != knowledgeEntryHost && entry != knowledgeEntryNote {
		return nil, invalid("entry: host or note")
	}
	if m.Version <= 0 {
		return nil, invalid("name the version to put back (`mesh knowledge log` lists them)")
	}
	var out *v1.RevertKnowledgeResponse
	forwarded, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.RevertKnowledge(ctx, connect.NewRequest(&v1.RevertKnowledgeRequest{Meta: m.Meta, Entry: entry, Name: name, Version: m.Version, By: who.author}))
		if err != nil {
			return err
		}
		out = resp.Msg
		return nil
	})
	if err != nil {
		return nil, err
	}
	if forwarded {
		d.refreshKnowledgeSoon()
		return connect.NewResponse(out), nil
	}
	by := proto.Clone(author).(*v1.KnowledgeAuthor)
	out = &v1.RevertKnowledgeResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceRevertKnowledgeProcedure, out, func(t *store.Tx) error {
		rows, err := t.Reader.KnowledgeVersions(entry, name, 0)
		if err != nil {
			return err
		}
		var row *store.KnowledgeVersionRow
		for i := range rows {
			if rows[i].Version == m.Version {
				row = &rows[i]
			}
		}
		if row == nil {
			return notFound("no version %d of %s %q (the log keeps the newest %d and the user's last)", m.Version, entry, name, knowledgeLogMax-1)
		}
		// A lead undoes only agents' changes: one of the user's among those it would take back stops it.
		if by.Agent && slices.ContainsFunc(rows, func(v store.KnowledgeVersionRow) bool {
			return v.Version > m.Version && !versionByAgent(entry, v.Data)
		}) {
			return denied("the user changed %s %q after version %d: a lead undoes only agents' changes", entry, name, m.Version)
		}
		by.By += fmt.Sprintf(", revert to #%d", m.Version)
		switch entry {
		case knowledgeEntryHost:
			h := &v1.KnowledgeHost{}
			if err := proto.Unmarshal(row.Data, h); err != nil {
				return err
			}
			if !agentSees(by, h.Kinds) {
				return denied(notShownToYou, "host "+name)
			}
			if cur, err := t.Reader.GetKnowledgeHost(name); err == nil {
				if !agentSees(by, cur.Kinds) {
					return denied(notShownToYou, "host "+name)
				}
				// An old version may name another machine: an agent never points a linked key or password at it, as in an edit.
				if by.Agent && linksSecret(cur) && (cur.Address != h.Address || cur.User != h.User || sshPort(cur.Port) != sshPort(h.Port)) {
					return denied("%s: %s", name, knowledgeKeepsLinksNote)
				}
				h.SshSecret, h.SudoSecret, h.Owner, h.Org = cur.SshSecret, cur.SudoSecret, cur.Owner, cur.Org // the secrets and the owner are not versioned content
			} else {
				h.SshSecret, h.SudoSecret = "", "" // a deleted host comes back without its key: the user links it again
				if all, _ := t.Reader.ListKnowledgeHosts(); len(all) >= knowledgeMaxHosts {
					return failedPrecondition("the knowledge store holds %d hosts already", knowledgeMaxHosts)
				}
				if by.Agent {
					if err := agentEntryRoom(t.Reader, knowledgeEntryHost); err != nil {
						return err
					}
				}
			}
			if err := d.takeKnowledgeWrite(by); err != nil {
				return err
			}
			h.UpdatedAt = tsOf(t.Now())
			if err := recordHost(t, h, by, false); err != nil {
				return err
			}
			if err := t.PutKnowledgeHost(h); err != nil {
				return err
			}
			out.Host = h
		default:
			n := &v1.KnowledgeNote{}
			if err := proto.Unmarshal(row.Data, n); err != nil {
				return err
			}
			if !agentSees(by, n.Kinds) {
				return denied(notShownToYou, "note "+name)
			}
			if cur, err := t.Reader.GetKnowledgeNote(name); err != nil {
				if all, _ := t.Reader.ListKnowledgeNotes(); len(all) >= knowledgeMaxNotes {
					return failedPrecondition("the knowledge store holds %d notes already", knowledgeMaxNotes)
				}
				if by.Agent {
					if err := agentEntryRoom(t.Reader, knowledgeEntryNote); err != nil {
						return err
					}
				}
			} else if !agentSees(by, cur.Kinds) {
				return denied(notShownToYou, "note "+name)
			}
			if err := d.takeKnowledgeWrite(by); err != nil {
				return err
			}
			n.UpdatedAt = tsOf(t.Now())
			if err := recordNote(t, n, by, false); err != nil {
				return err
			}
			if err := t.PutKnowledgeNote(n); err != nil {
				return err
			}
			out.Note = n
		}
		_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_KnowledgeChanged{KnowledgeChanged: &v1.KnowledgeChanged{Kind: entry, Name: name}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	d.tellKnowledgeChange(ctx, author, entry, name, "put back a "+entry)
	d.breakGlassReconcileSoon()
	d.syncRulesBlocks(ctx)
	return connect.NewResponse(out), nil
}
