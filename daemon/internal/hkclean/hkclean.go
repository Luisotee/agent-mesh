package hkclean

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// OffloadClean is the build-host cleanup script embedded for `mesh offload` and `scripts/release.sh --remote`.
//
//go:embed offload_clean.sh
var OffloadClean string

// Params configures one run of OffloadClean on a build host.
type Params struct {
	GoDays     int
	GoGB       int
	AppDays    int
	AppMaxGB   int
	GradleDays int
	TmpHours   int
	Line       int    // disk_alert_percent (pressure threshold)
	Mode       string // "pre", "post", or "force"
}

// Vars formats Params as a shell header line prepended to OffloadClean.
func (p Params) Vars() string {
	line := p.Line
	if line <= 0 {
		line = 80
	}
	mode := p.Mode
	if mode == "" {
		mode = "post"
	}
	tmpHours := p.TmpHours
	if tmpHours <= 0 {
		tmpHours = 1
	}
	return fmt.Sprintf("go_days=%d go_gb=%d app_days=%d app_max_gb=%d gradle_days=%d tmp_hours=%d line=%d mode=%s\n",
		p.GoDays, p.GoGB, p.AppDays, p.AppMaxGB, p.GradleDays, tmpHours, line, mode)
}

var (
	diskLineRE  = regexp.MustCompile(`(?m)^disk ([0-9]{1,3}) ([0-9]+)$`)
	freedLineRE = regexp.MustCompile(`(?m)^freed ([a-z_]+) ([0-9]+)$`)
)

// ParseDisk extracts the `disk <used%> <own_kb>` reading emitted by OffloadClean.
func ParseDisk(out string) (usedPercent int, ownBytes int64, ok bool) {
	m := diskLineRE.FindStringSubmatch(out)
	if m == nil {
		return 0, 0, false
	}
	used, _ := strconv.Atoi(m[1])
	kb, _ := strconv.ParseInt(m[2], 10, 64)
	return used, kb << 10, true
}

// FreedEntry is one `freed <rule> <bytes>` line emitted by OffloadClean.
type FreedEntry struct {
	Rule  string
	Bytes int64
}

// ParseFreed extracts every positive `freed <rule> <bytes>` line emitted by OffloadClean.
func ParseFreed(out string) []FreedEntry {
	matches := freedLineRE.FindAllStringSubmatch(out, -1)
	var outEntries []FreedEntry
	for _, m := range matches {
		n, err := strconv.ParseInt(m[2], 10, 64)
		if err == nil && n > 0 {
			outEntries = append(outEntries, FreedEntry{Rule: m[1], Bytes: n})
		}
	}
	return outEntries
}

// Record is one line of `<state>/housekeeping.jsonl`.
type Record struct {
	At      time.Time `json:"at"`
	Host    string    `json:"host"`
	Rule    string    `json:"rule"`
	Path    string    `json:"path,omitempty"`
	Bytes   int64     `json:"bytes"`
	Trigger string    `json:"trigger"`
}

const (
	ledgerKeepDays = 30
	ledgerMaxLines = 5000
)

// Append writes one or more removal records to `<state>/housekeeping.jsonl`, pruning entries older than 30 days
// or past ledgerMaxLines under a cross-process file lock so the daemon and `mesh offload` never corrupt each other.
func Append(logPath string, now time.Time, recs ...Record) error {
	if logPath == "" || len(recs) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return err
	}
	lockFile, err := os.OpenFile(logPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lockFile.Close()
	if err := fsutil.LockFile(lockFile, true); err != nil {
		return err
	}
	existing := readUnlocked(logPath)
	cutoff := now.AddDate(0, 0, -ledgerKeepDays)
	kept := make([]Record, 0, len(existing)+len(recs))
	for _, r := range existing {
		if !r.At.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	for _, r := range recs {
		if r.At.IsZero() {
			r.At = now.UTC()
		} else {
			r.At = r.At.UTC()
		}
		if r.Host == "" {
			r.Host = "local"
		}
		kept = append(kept, r)
	}
	if len(kept) > ledgerMaxLines {
		kept = kept[len(kept)-ledgerMaxLines:]
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range kept {
		_ = enc.Encode(r)
	}
	return fsutil.WriteAtomic(logPath, buf.Bytes(), 0o600)
}

// Read returns all records in `<state>/housekeeping.jsonl` within the last 30 days, newest first.
func Read(logPath string, now time.Time) []Record {
	if logPath == "" {
		return nil
	}
	all := readUnlocked(logPath)
	cutoff := now.AddDate(0, 0, -ledgerKeepDays)
	out := make([]Record, 0, len(all))
	for _, r := range all {
		if !r.At.Before(cutoff) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// Freed7DByHost sums bytes freed in the last 7 days per host ("local" or host name).
func Freed7DByHost(logPath string, now time.Time) map[string]int64 {
	recs := Read(logPath, now)
	cutoff := now.AddDate(0, 0, -7)
	out := map[string]int64{}
	for _, r := range recs {
		if r.At.Before(cutoff) || r.Bytes <= 0 {
			continue
		}
		h := r.Host
		if h == "" {
			h = "local"
		}
		out[h] += r.Bytes
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func readUnlocked(logPath string) []Record {
	f, err := os.Open(logPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r Record
		if json.Unmarshal([]byte(line), &r) == nil && r.Rule != "" {
			out = append(out, r)
		}
	}
	return out
}
