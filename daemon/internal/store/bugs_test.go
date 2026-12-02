package store

import (
	"context"
	"testing"
	"time"
)

// The bug-report record answers "did this host post this signature lately" and "how many posts of this kind in the
// window", and an old post falls out of both.
func TestBugReportsAreRecordedPerSignatureAndCountedInAWindow(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	add := func(b BugReport) {
		t.Helper()
		if err := s.Write(ctx, nil, "", func(tx *Tx) error { return tx.AddBugReport(b) }); err != nil {
			t.Fatal(err)
		}
	}
	now := fixed
	add(BugReport{Signature: "aaa", Action: "filed", Issue: 4, URL: "u4", At: now.Add(-8 * 24 * time.Hour)})
	add(BugReport{Signature: "aaa", Action: "commented", Issue: 4, URL: "u4c", At: now.Add(-time.Hour)})
	add(BugReport{Signature: "bbb", Action: "filed", Issue: 5, At: now.Add(-2 * time.Hour)})

	r := s.Read(ctx)
	if b, err := r.LastBugReport("aaa", now.Add(-7*24*time.Hour)); err != nil || b == nil || b.Action != "commented" || b.URL != "u4c" {
		t.Errorf("last aaa = %+v, %v", b, err)
	}
	if b, err := r.LastBugReport("aaa", now.Add(-30*time.Minute)); err != nil || b != nil {
		t.Errorf("aaa in the last half hour = %+v, %v", b, err)
	}
	if b, err := r.LastBugReport("zzz", time.Unix(0, 0)); err != nil || b != nil {
		t.Errorf("unknown signature = %+v, %v", b, err)
	}
	if n, err := r.CountBugReports("filed", now.Add(-24*time.Hour)); err != nil || n != 1 {
		t.Errorf("filed today = %d, %v", n, err)
	}
	if n, err := r.CountBugReports("filed", time.Unix(0, 0)); err != nil || n != 2 {
		t.Errorf("filed ever = %d, %v", n, err)
	}
}
