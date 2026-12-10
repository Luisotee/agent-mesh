//go:build linux

package proc

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// stat returns /proc/<pid>/stat from field 3 on: fields[0] is field 3 (state), so field n is fields[n-3].
func stat(pid int) ([]string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	// The command name (field 2) is in parentheses and may contain spaces or parentheses itself.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return nil, fmt.Errorf("unparseable /proc/%d/stat", pid)
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 20 {
		return nil, fmt.Errorf("short /proc/%d/stat", pid)
	}
	return fields, nil
}

// readStat is one process from /proc/<pid>/stat (fields: state, ppid, pgrp, session, tty_nr, ... starttime).
func readStat(pid int) (procStat, error) {
	f, err := stat(pid)
	if err != nil {
		return procStat{}, err
	}
	ppid, err1 := strconv.Atoi(f[1])
	pgrp, err2 := strconv.Atoi(f[2])
	sid, err3 := strconv.Atoi(f[3])
	tty, err4 := strconv.ParseUint(f[4], 10, 64)
	start, err5 := strconv.ParseUint(f[19], 10, 64)
	for _, e := range []error{err1, err2, err3, err4, err5} {
		if e != nil {
			return procStat{}, fmt.Errorf("unparseable /proc/%d/stat: %w", pid, e)
		}
	}
	return procStat{pid: pid, ppid: ppid, pgrp: pgrp, session: sid, state: f[0][0], tty: tty, start: start}, nil
}

// allStats reads every process visible in /proc; one that exits mid-scan is skipped.
func allStats() []procStat {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []procStat
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if s, err := readStat(pid); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// Usage is a process's resident memory in kB (/proc/<pid>/statm) and the CPU time it has used, user plus system,
// in clock ticks (/proc/<pid>/stat fields 14 and 15), with that of the children it has waited for (fields 16 and
// 17): a build or a test run that starts and ends between two samples is only ever seen there.
func Usage(pid int) (rssKB, cpuTicks uint64, err error) {
	f, err := stat(pid)
	if err != nil {
		return 0, 0, err
	}
	var ticks uint64
	for _, i := range []int{11, 12, 13, 14} { // utime, stime, cutime, cstime
		n, perr := strconv.ParseUint(f[i], 10, 64)
		if perr != nil {
			return 0, 0, fmt.Errorf("unparseable CPU times in /proc/%d/stat", pid)
		}
		ticks += n
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0, 0, err
	}
	m := strings.Fields(string(b))
	if len(m) < 2 {
		return 0, 0, fmt.Errorf("short /proc/%d/statm", pid)
	}
	pages, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	return pages * uint64(os.Getpagesize()) / 1024, ticks, nil
}

// Environ is the environment a process started with (/proc/<pid>/environ): a process of the same user reads it.
func Environ(pid int) (map[string]string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, kv := range strings.Split(string(b), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out, nil
}

// Cmdline is a process's argument vector (/proc/<pid>/cmdline).
func Cmdline(pid int) ([]string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	return splitArgv(raw), nil
}

func splitArgv(raw []byte) []string {
	var argv []string
	for _, part := range bytes.Split(raw, []byte{0}) {
		if len(part) > 0 {
			argv = append(argv, string(part))
		}
	}
	return argv
}

// Table reads the processes visible in /proc in one pass. A process that exits mid-scan is skipped; one whose
// cwd cannot be read has Cwd "".
func Table() ([]Info, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var table []Info
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		s, err := readStat(pid)
		if err != nil {
			continue
		}
		rawCmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		cwd, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
		table = append(table, Info{PID: pid, PPID: s.ppid, TTY: s.tty, Argv: splitArgv(rawCmd), Cwd: cwd, StartTicks: s.start})
	}
	return table, nil
}

// TaskIDs returns a process's thread IDs (/proc/<pid>/task); falls back to []int{pid} when unreadable.
func TaskIDs(pid int) []int {
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		return []int{pid}
	}
	tids := make([]int, 0, len(entries))
	for _, e := range entries {
		if tid, err := strconv.Atoi(e.Name()); err == nil && tid > 0 {
			tids = append(tids, tid)
		}
	}
	if len(tids) == 0 {
		return []int{pid}
	}
	return tids
}

// Argvs is the argument vector of every process visible in /proc (a process that exits mid-scan, or has none, is left out).
func Argvs() [][]string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out [][]string
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		if b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline"); err == nil && len(b) > 0 {
			out = append(out, splitArgv(b))
		}
	}
	return out
}
