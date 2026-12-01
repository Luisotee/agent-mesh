package daemon

import (
	"strings"
	"testing"
	"time"
)

func TestTheScanHidesKeysPasswordsAndTokensAndKeepsTheProse(t *testing.T) {
	t.Parallel()
	pem := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ\n-----END OPENSSH PRIVATE KEY-----"
	secrets := []string{
		"hunter2hunter2",
		"ghp_0123456789abcdefghijABCDEFGHIJ012345",
		"s3cr3t-p4ss",
		"AKIAABCDEFGHIJKLMNOP",
	}
	text := "# The VPS\n\nSSH to ops@203.0.113.7 on port 22.\n\npassword: " + secrets[0] + "\n\nGitHub token " + secrets[1] +
		"\n\nclone https://deploy:" + secrets[2] + "@git.example.com/x.git\n\nkey id " + secrets[3] + "\n\n" + pem + "\n\nthe web app runs on port 8080\n"
	out, values, cands := scanText("scan1", text)
	for _, s := range append(secrets, "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ") {
		if strings.Contains(out, s) {
			t.Errorf("the scanned text still holds %q:\n%s", s, out)
		}
	}
	for _, keep := range []string{"# The VPS", "ops@203.0.113.7", "port 22", "the web app runs on port 8080", "password: [secret?:scan1:1]", "git.example.com/x.git"} {
		if !strings.Contains(out, keep) {
			t.Errorf("the scan lost %q:\n%s", keep, out)
		}
	}
	if len(values) != 5 || len(cands) != 5 {
		t.Fatalf("candidates: %d values, %d described: %v", len(values), len(cands), cands)
	}
	for i, c := range cands {
		if int(c.N) != i+1 || c.Kind == "" || c.Line < 1 {
			t.Errorf("candidate %d: %v", i, c)
		}
	}
	if values[4] != pem {
		t.Errorf("the PEM block is one candidate, got %q", values[4])
	}
	// A candidate's value is never in a response type.
	for _, c := range cands {
		if strings.Contains(c.String(), "hunter2") || strings.Contains(c.String(), "ghp_") {
			t.Errorf("the candidate message holds a value: %v", c)
		}
	}
}

func TestTheScanLeavesPlaceholdersAndNamesOfWhereASecretIs(t *testing.T) {
	t.Parallel()
	text := "password: $DB_PASSWORD\ntoken: <your token>\napi_key = changeme\npassword: none\nthe password is in 1Password\n"
	out, values, _ := scanText("s", text)
	if len(values) != 0 || out != text {
		t.Errorf("flagged what only names a secret: %v\n%s", values, out)
	}
}

func TestAScansCandidatesAreKeptThirtyMinutesAndNoLonger(t *testing.T) {
	t.Parallel()
	var s scanStore
	now := time.Now()
	s.put("a", []string{"v1", "v2"}, now)
	if v, ok := s.take("a", 2, now.Add(29*time.Minute)); !ok || v != "v2" {
		t.Errorf("within the time: %q %v", v, ok)
	}
	if _, ok := s.take("a", 3, now); ok {
		t.Error("a candidate past the list was returned")
	}
	if _, ok := s.take("a", 1, now.Add(31*time.Minute)); ok {
		t.Error("a candidate was kept past its time")
	}
	for i := 0; i < scanMaxHeld+10; i++ {
		s.put(string(rune('A'+i%26))+strings.Repeat("x", i), []string{"v"}, now)
	}
	s.mu.Lock()
	n := len(s.m)
	s.mu.Unlock()
	if n > scanMaxHeld {
		t.Errorf("the table holds %d scans", n)
	}
}
