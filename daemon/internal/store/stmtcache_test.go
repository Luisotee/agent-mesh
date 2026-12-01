package store

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// The read pool prepares a query once and reuses it, also across write transactions and read snapshots, and
// returns what an unprepared query would: a value, "not found", then the value a later write stored.
func TestCachedReadStatementsSeeEveryCommittedWrite(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if _, err := s.Read(ctx).Setting("k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unset setting: %v", err)
	}
	for _, v := range []string{"one", "two"} {
		if err := s.Write(ctx, nil, "m-"+v, func(tx *Tx) error { return tx.PutSetting("k", `"`+v+`"`) }); err != nil {
			t.Fatal(err)
		}
		if rec, err := s.Read(ctx).Setting("k"); err != nil || rec.Value != `"`+v+`"` {
			t.Fatalf("after writing %q: %v, %v", v, rec, err)
		}
		if err := s.Snapshot(ctx, func(r Reader) error {
			rec, err := r.Setting("k")
			if err != nil || rec.Value != `"`+v+`"` {
				t.Errorf("snapshot after writing %q: %v, %v", v, rec, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(s.rc.m); n == 0 || n > stmtCacheMax {
		t.Fatalf("%d cached statements", n)
	}
}

func TestCachedReadStatementsAreSafeToShareAcrossGoroutines(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.Write(ctx, nil, "m-1", func(tx *Tx) error { return tx.PutSetting("k", `"v"`) }); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if rec, err := s.Read(ctx).Setting("k"); err != nil || rec.Value != `"v"` {
					t.Errorf("read: %v, %v", rec, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
