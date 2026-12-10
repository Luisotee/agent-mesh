package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// knowledgeCache is the last full copy of the store's hosts and notes read from a home that is another host. It lets a
// read (the apps' Knowledge screen, an agent's note index) still answer while the home is down. It is only a copy, and
// it holds no secret: the store itself stays on the home, and a cache from another home (the home moved) is ignored.
type knowledgeCache struct {
	Home    string            `json:"home"`
	SavedAt time.Time         `json:"saved_at"`
	Hosts   []json.RawMessage `json:"hosts"`
	Notes   []json.RawMessage `json:"notes"`
}

// saveKnowledgeCache keeps the hosts and notes of a full read (no name, no kind) for the next time the home is down.
// It is best effort: a cache that can't be written costs only the fallback.
func (d *Daemon) saveKnowledgeCache(h *v1.Host, resp *v1.ListKnowledgeResponse) {
	if h == nil {
		return
	}
	c := knowledgeCache{Home: h.Name, SavedAt: d.now().UTC()}
	marshal := func(m proto.Message) (json.RawMessage, bool) {
		b, err := protojson.Marshal(m)
		if err != nil {
			return nil, false
		}
		return json.RawMessage(b), true
	}
	for _, x := range resp.Hosts {
		raw, ok := marshal(x)
		if !ok {
			return
		}
		c.Hosts = append(c.Hosts, raw)
	}
	for _, x := range resp.Notes {
		raw, ok := marshal(x)
		if !ok {
			return
		}
		c.Notes = append(c.Notes, raw)
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	if err := fsutil.WriteAtomic(d.paths.KnowledgeCache(), b, 0o600); err != nil {
		d.log.Warn("could not save the knowledge cache", "err", err)
	}
}

// removeKnowledgeCache drops the saved copy for good: a host whose access the home withdrew (a revoked or un-owned
// link) must not keep the user's server addresses and notes on disk, and neither must a host whose home moved.
func (d *Daemon) removeKnowledgeCache() {
	if err := os.Remove(d.paths.KnowledgeCache()); err != nil && !os.IsNotExist(err) {
		d.log.Warn("could not remove the knowledge cache", "err", err)
	}
}

// cachedKnowledge reads the copy saved for home, when there is one for that home. A copy from a daemon of another
// version is dropped rather than half read.
func (d *Daemon) cachedKnowledge(home string) (*v1.ListKnowledgeResponse, time.Time, bool) {
	b, err := os.ReadFile(d.paths.KnowledgeCache())
	if err != nil {
		return nil, time.Time{}, false
	}
	var c knowledgeCache
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, time.Time{}, false
	}
	// The store moved to another home: this is that home's copy, not this one's, and serving it would be a lie.
	if c.Home != home || c.SavedAt.IsZero() {
		return nil, time.Time{}, false
	}
	out := &v1.ListKnowledgeResponse{}
	for _, raw := range c.Hosts {
		x := &v1.KnowledgeHost{}
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(raw, x); err != nil {
			return nil, time.Time{}, false
		}
		out.Hosts = append(out.Hosts, x)
	}
	for _, raw := range c.Notes {
		x := &v1.KnowledgeNote{}
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(raw, x); err != nil {
			return nil, time.Time{}, false
		}
		out.Notes = append(out.Notes, x)
	}
	return out, c.SavedAt, true
}

// cachedKnowledgeResponse serves a read from the last copy saved for h when the home did not answer: filtered as the
// local path filters, and with a status that says it is a copy. A read for one name the copy does not hold is still
// the unreachable refusal: the home may have it.
func (d *Daemon) cachedKnowledgeResponse(h *v1.Host, name, kind string, cause error) (*v1.ListKnowledgeResponse, bool) {
	if h == nil {
		return nil, false
	}
	full, saved, ok := d.cachedKnowledge(h.Name)
	if !ok {
		return nil, false
	}
	var hosts []*v1.KnowledgeHost
	for _, x := range full.Hosts {
		if (name == "" || x.Name == name) && kindAllowed(x.Kinds, kind) {
			hosts = append(hosts, x)
		}
	}
	var notes []*v1.KnowledgeNote
	for _, x := range full.Notes {
		if (name == "" || x.Name == name) && kindAllowed(x.Kinds, kind) {
			notes = append(notes, x)
		}
	}
	if name != "" && len(hosts)+len(notes) == 0 {
		return nil, false
	}
	ago := d.now().Sub(saved).Round(time.Minute)
	out := &v1.ListKnowledgeResponse{Hosts: hosts, Notes: notes}
	out.Status = &v1.KnowledgeStatusInfo{
		Home: h.Name, HasStore: len(full.Hosts)+len(full.Notes) > 0, Reachable: false,
		Hosts: int32(len(full.Hosts)), Notes: int32(len(full.Notes)),
		Reason: fmt.Sprintf("showing the last copy saved %s ago; %v", ago, cause),
	}
	if t := d.kstate.lastSeenOr(h); !t.IsZero() {
		out.Status.LastSeenAt = tsOf(t)
	}
	out.Markdown = knowledgeMarkdown(out.Hosts, out.Notes)
	return out, true
}
