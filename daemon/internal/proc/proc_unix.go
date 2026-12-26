//go:build unix

package proc

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// ClockTicks is the unit of the CPU times Usage returns, per second: 100 (USER_HZ on every Linux the daemon runs
// on, and the hundredths of a second `ps` prints on macOS).
const ClockTicks = 100

// procStat is what the daemon needs of one process from the kernel's table (read per OS: proc_linux.go from /proc,
// proc_darwin.go from sysctl).
type procStat struct {
	pid     int
	ppid    int
	pgrp    int
	session int
	state   byte   // 'Z' for a zombie; any other value is alive
	tty     uint64 // the controlling terminal's device; 0 for none
	start   uint64 // when the process started: an identity with the pid, in a unit of the OS's own
}

// Same reports whether pid still is the process that started at startTicks.
func Same(pid int, startTicks uint64) bool {
	t, err := StartTicks(pid)
	return err == nil && t == startTicks
}

// PPID is a process's parent.
func PPID(pid int) (int, error) {
	s, err := readStat(pid)
	if err != nil {
		return 0, err
	}
	return s.ppid, nil
}

// StartTicks is a process's start time, the identity that tells it from a later process at the same pid: clock
// ticks since boot on Linux (/proc/<pid>/stat field 22), microseconds since the epoch on macOS.
func StartTicks(pid int) (uint64, error) {
	s, err := readStat(pid)
	if err != nil {
		return 0, err
	}
	return s.start, nil
}

// TTY is a process's controlling terminal; 0 for none.
func TTY(pid int) (uint64, error) {
	s, err := readStat(pid)
	if err != nil {
		return 0, err
	}
	return s.tty, nil
}

// GroupIDs is a process's process group and session.
func GroupIDs(pid int) (pgrp, session int, err error) {
	s, err := readStat(pid)
	if err != nil {
		return 0, 0, err
	}
	return s.pgrp, s.session, nil
}

// groupOnTTY reports whether some live process is in process group pgid on terminal tty: then pgid is
// still our group, even with its leader gone (the kernel doesn't reuse a pid that names a live group).
func groupOnTTY(pgid int, tty uint64) bool { return GroupAlive(pgid, tty) }

// GroupAlive reports whether a process of group pgid runs on terminal tty.
func GroupAlive(pgid int, tty uint64) bool {
	if tty == 0 {
		return false
	}
	for _, s := range allStats() {
		if s.pgrp == pgid && s.tty == tty {
			return true
		}
	}
	return false
}

// SignalGroup signals the process group pid leads, after checking it is still ours: its leader is the
// recorded process, or, once the leader exited, a member of the group still runs on the group's terminal.
func SignalGroup(pid int, startTicks, tty uint64, sig syscall.Signal) error {
	if pid <= 1 || !(Same(pid, startTicks) || groupOnTTY(pid, tty)) {
		return ErrGone
	}
	if err := syscall.Kill(-pid, sig); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return ErrGone
		}
		return err
	}
	return nil
}

// SignalSession signals the processes of the session pid leads that run on terminal tty and are not in the leader's own
// process group: a shell's background jobs, which a shell with job control puts in groups of their own. Ending a terminal
// reaches them this way and not only through the shell passing the signal on: a bash that gets SIGHUP in the moment after
// it ran a command (before it is back at its prompt) was seen to exit without telling its jobs. Call it before signalling
// the group: once the leader has gone the session has no terminal any more (tty_nr 0) and nothing matches. The kernel
// doesn't reuse a pid that names a live session, so a session of this pid on this terminal is ours.
func SignalSession(pid int, tty uint64, sig syscall.Signal) {
	if pid <= 1 || tty == 0 {
		return
	}
	for _, s := range allStats() {
		if s.pid > 1 && s.session == pid && s.tty == tty && s.pgrp != pid {
			_ = syscall.Kill(s.pid, sig)
		}
	}
}

// SignalSessionMembers signals every process of session sid but its leader, by the session id alone, and returns how
// many it signalled (none when the pid is a live process other than the leader of start time startTicks). It is for the moments after a terminal's end was signalled: a job still between fork and exec then
// runs its shell's signal handler, which swallows a SIGHUP, and a session whose leader has gone has no terminal any
// more (tty_nr 0), so SignalSession matches nothing. The kernel doesn't reuse a pid that names a live session, so a
// process of session sid is the terminal's own.
func SignalSessionMembers(sid int, startTicks uint64, sig syscall.Signal) int {
	if sid <= 1 {
		return 0
	}
	// The pid names a live process that is not the leader that was recorded: the pid was reused, and a session of it
	// is not the terminal's.
	if t, err := StartTicks(sid); err == nil && t != startTicks {
		return 0
	}
	n := 0
	for _, s := range allStats() {
		if s.pid > 1 && s.pid != sid && s.session == sid && s.state != 'Z' {
			if syscall.Kill(s.pid, sig) == nil {
				n++
			}
		}
	}
	return n
}

// Signal signals one process, after checking pid is still the recorded process.
func Signal(pid int, startTicks uint64, sig syscall.Signal) error {
	if pid <= 1 || !Same(pid, startTicks) {
		return ErrGone
	}
	return syscall.Kill(pid, sig)
}

// LeadsSession reports whether a process leads its session, as a server that detached itself does; a job a shell left in
// the background stays in the shell's.
func LeadsSession(pid int) bool {
	sid, err := unix.Getsid(pid)
	return err == nil && sid == pid
}
