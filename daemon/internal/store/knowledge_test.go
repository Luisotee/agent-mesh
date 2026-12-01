package store

import (
	"context"
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func TestKnowledgeHostsAndNotesRoundTripReplaceAndDelete(t *testing.T) {
	t.Parallel()
	s := open(t)
	ctx := context.Background()
	err := s.Write(ctx, nil, "", func(tx *Tx) error {
		if err := tx.PutKnowledgeHost(&v1.KnowledgeHost{Name: "web", Address: "10.0.0.7", User: "ops", About: "the site"}); err != nil {
			return err
		}
		if err := tx.PutKnowledgeHost(&v1.KnowledgeHost{Name: "db", Address: "10.0.0.8"}); err != nil {
			return err
		}
		return tx.PutKnowledgeNote(&v1.KnowledgeNote{Name: "deploys", Body: "tag, then push"})
	})
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := s.Read(ctx).ListKnowledgeHosts()
	if err != nil || len(hosts) != 2 || hosts[0].Name != "db" || hosts[1].Name != "web" {
		t.Fatalf("hosts by name: %v %v", hosts, err)
	}
	// A second put of a name replaces it.
	s.Write(ctx, nil, "", func(tx *Tx) error {
		return tx.PutKnowledgeHost(&v1.KnowledgeHost{Name: "web", Address: "10.0.0.9"})
	})
	if h, err := s.Read(ctx).GetKnowledgeHost("web"); err != nil || h.Address != "10.0.0.9" || h.User != "" {
		t.Fatalf("replaced host: %v %v", h, err)
	}
	var gone, again bool
	s.Write(ctx, nil, "", func(tx *Tx) (err error) {
		if gone, err = tx.DeleteKnowledgeHost("web"); err != nil {
			return err
		}
		again, err = tx.DeleteKnowledgeHost("web")
		return err
	})
	if !gone || again {
		t.Errorf("delete reported %v then %v", gone, again)
	}
	if n, err := s.Read(ctx).ListKnowledgeNotes(); err != nil || len(n) != 1 || n[0].Body != "tag, then push" {
		t.Fatalf("notes: %v %v", n, err)
	}
}
