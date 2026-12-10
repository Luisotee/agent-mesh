//go:build darwin

package proc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// macOS has no /proc: the table comes from sysctl (kern.proc.*, kern.procargs2) through golang.org/x/sys/unix, in pure
// Go (no cgo), and what sysctl doesn't give (a working folder, the CPU time) from `lsof` and `ps`, which every macOS
// has. None of it was run on a Mac by an agent: it is written against Apple's documented sysctl layout and the types
// x/sys generates from the system headers, and it builds.

const szomb = 5 // kinfo_proc's p_stat of a zombie

// statOf turns a kinfo_proc into a procStat.
func statOf(k *unix.KinfoProc) procStat {
	tty := uint64(0)
	if k.Eproc.Tdev != -1 { // NODEV: no controlling terminal
		tty = uint64(uint32(k.Eproc.Tdev))
	}
	state := byte('R')
	if k.Proc.P_stat == szomb {
		state = 'Z'
	}
	sid, err := unix.Getsid(int(k.Proc.P_pid))
	if err != nil {
		sid = 0
	}
	return procStat{
		pid:     int(k.Proc.P_pid),
		ppid:    int(k.Eproc.Ppid),
		pgrp:    int(k.Eproc.Pgid),
		session: sid,
		state:   state,
		tty:     tty,
		// microseconds since the epoch: with the pid, a process's identity (it never repeats for a later process)
		start: uint64(k.Proc.P_starttime.Sec)*1_000_000 + uint64(k.Proc.P_starttime.Usec),
	}
}

func readStat(pid int) (procStat, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return procStat{}, err
	}
	if int(k.Proc.P_pid) != pid {
		return procStat{}, unix.ESRCH
	}
	return statOf(k), nil
}

func allStats() []procStat {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	out := make([]procStat, 0, len(ks))
	for i := range ks {
		if ks[i].Proc.P_pid > 0 {
			out = append(out, statOf(&ks[i]))
		}
	}
	return out
}

// procArgs reads kern.procargs2: an int32 argc, the executable's path, NUL padding, argc arguments, then the
// environment, each string ending in a NUL. A process of the same user can read it.
func procArgs(pid int) (argv, env []string, err error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) < 4 {
		return nil, nil, errors.New("short kern.procargs2")
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4])) // every macOS the daemon builds for is little-endian
	rest := raw[4:]
	if i := bytes.IndexByte(rest, 0); i >= 0 {
		rest = rest[i:]
	} else {
		return nil, nil, errors.New("unparseable kern.procargs2")
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for _, part := range bytes.Split(rest, []byte{0}) {
		if len(argv) < argc {
			argv = append(argv, string(part))
			continue
		}
		if len(part) > 0 {
			env = append(env, string(part))
		}
	}
	return argv, env, nil
}

// Environ is the environment a process started with (kern.procargs2): a process of the same user reads it.
func Environ(pid int) (map[string]string, error) {
	_, env, err := procArgs(pid)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out, nil
}

// Cmdline is a process's argument vector (kern.procargs2).
func Cmdline(pid int) ([]string, error) {
	argv, _, err := procArgs(pid)
	return argv, err
}

// cwds is every working folder of the user's processes, from one `lsof` call, kept for cwdTTL: the table is read
// every few seconds and lsof is a process of its own. Without lsof (or when it fails) no process has a Cwd, and the
// sweep of leftover processes in an agent's worktree finds nothing: it is a backstop, not the retire itself.
var cwds struct {
	sync.Mutex
	at  time.Time
	dir map[int]string
}

const cwdTTL = 10 * time.Second

func cwdOf(pid int) string {
	cwds.Lock()
	defer cwds.Unlock()
	if cwds.dir == nil || time.Since(cwds.at) > cwdTTL {
		cwds.dir, cwds.at = readCwds(), time.Now()
	}
	return cwds.dir[pid]
}

func readCwds() map[int]string {
	out := map[int]string{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "lsof", "-nP", "-a", "-d", "cwd", "-u", strconv.Itoa(os.Getuid()), "-Fpn").Output()
	if err != nil && len(b) == 0 {
		return out
	}
	pid := 0
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid > 0:
			out[pid] = line[1:]
		}
	}
	return out
}

// Table reads the processes of the host in one pass. One that exits mid-scan is skipped; one whose arguments
// can't be read (another user's: kern.procargs2 refuses it) is skipped too, where Linux lists it with no arguments; one whose cwd isn't known has Cwd "".
func Table() ([]Info, error) {
	all := allStats()
	if all == nil {
		return nil, errors.New("reading the process table (kern.proc.all) failed")
	}
	var table []Info
	for _, s := range all {
		argv, _, err := procArgs(s.pid)
		if err != nil {
			continue
		}
		table = append(table, Info{PID: s.pid, PPID: s.ppid, TTY: s.tty, Argv: argv, Cwd: cwdOf(s.pid), StartTicks: s.start})
	}
	return table, nil
}

// TaskIDs is just the pid on macOS: there is no per-thread table to read, and no thread to pin to a CPU.
func TaskIDs(pid int) []int { return []int{pid} }

// usage is every process's resident memory and CPU time from one `ps` call, kept for usageTTL: a sampling pass asks
// for each process of every agent's tree, and a `ps` per process would start hundreds of them.
var usage struct {
	sync.Mutex
	at  time.Time
	got map[int][2]uint64
}

const usageTTL = 2 * time.Second

// Usage is a process's resident memory in kB and the CPU time it has used, user plus system, in clock ticks
// (hundredths of a second) from `ps`. Unlike on Linux it leaves out the CPU of the children the process has waited
// for: macOS reports that only for the process itself.
func Usage(pid int) (rssKB, cpuTicks uint64, err error) {
	usage.Lock()
	defer usage.Unlock()
	if usage.got == nil || time.Since(usage.at) > usageTTL {
		got, err := readUsage()
		if err != nil {
			return 0, 0, err
		}
		usage.got, usage.at = got, time.Now()
	}
	v, ok := usage.got[pid]
	if !ok {
		return 0, 0, fmt.Errorf("process %d not in ps", pid)
	}
	return v[0], v[1], nil
}

func readUsage() (map[int][2]uint64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,rss=,time=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	out := map[int][2]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		rss, err2 := strconv.ParseUint(f[1], 10, 64)
		ticks, ok := parsePSTime(f[2])
		if err1 != nil || err2 != nil || !ok {
			continue
		}
		out[pid] = [2]uint64{rss, ticks}
	}
	return out, nil
}

// parsePSTime reads ps's cumulative CPU time, `[[dd-]hh:]mm:ss[.hh]` (macOS prints `mm:ss.hh`), as hundredths of a second.
func parsePSTime(s string) (uint64, bool) {
	days := 0.0
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, false
		}
		days, s = float64(n), rest
	}
	secs := 0.0
	for _, part := range strings.Split(s, ":") {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0, false
		}
		secs = secs*60 + n
	}
	return uint64((days*86400 + secs) * ClockTicks), true
}

// Argvs is the argument vector of every process of the user (kern.procargs2 is closed to other users' processes).
func Argvs() [][]string {
	var out [][]string
	for _, s := range allStats() {
		if argv, _, err := procArgs(s.pid); err == nil && len(argv) > 0 {
			out = append(out, argv)
		}
	}
	return out
}
