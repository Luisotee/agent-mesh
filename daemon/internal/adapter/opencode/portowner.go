package opencode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// errPortForeign is the loopback port's listener being a process other than the probe's: it would be handed the
// password with the first request, so another port is tried.
var errPortForeign = errors.New("the loopback port was taken by another process")

// waitPortOwned waits until 127.0.0.1:port has a listening socket held by the probe's process group or session (the
// `opencode serve` the probe started: Setsid makes both the probe's pid), and returns errPortForeign when another
// process holds it. A host with no /proc (not Linux) can't tell, and the port is trusted as before.
func waitPortOwned(ctx context.Context, port, pgid int) error {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		return nil
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		inode, uid, err := listenInode(port)
		if err != nil {
			return nil // /proc was readable a moment ago: trust the port rather than fail a listing on it
		}
		if inode != "" {
			if uid != os.Getuid() { // /proc may hide another user's descriptors: the socket's own uid can't be hidden
				return errPortForeign
			}
			found, mine, err := inodeHolder(inode, pgid)
			if err != nil {
				return nil
			}
			if found && !mine {
				return errPortForeign
			}
			if mine {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// listenInode is the inode and owner uid of the LISTEN socket on 127.0.0.1:port, "" when none is listening yet.
func listenInode(port int) (string, int, error) {
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return "", 0, err
	}
	want := fmt.Sprintf("0100007F:%04X", port)
	for _, line := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 10 || f[1] != want || f[3] != "0A" {
			continue
		}
		uid, err := strconv.Atoi(f[7])
		if err != nil {
			return "", 0, err
		}
		return f[9], uid, nil
	}
	return "", 0, nil
}

// inodeHolder finds the processes with a descriptor on the socket inode: whether one has it at all, and whether one
// is in pgid's process group or session. A socket with a holder and no readable one is someone else's (the probe's
// own process is readable to it).
func inodeHolder(inode string, pgid int) (found, mine bool, err error) {
	want := "socket:[" + inode + "]"
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return false, false, err
	}
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		fds, err := os.ReadDir("/proc/" + p.Name() + "/fd")
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink("/proc/" + p.Name() + "/fd/" + fd.Name())
			if err != nil || target != want {
				continue
			}
			found = true
			if pgrp, sid := procGroup(pid); pgrp == pgid || sid == pgid {
				mine = true
			}
		}
	}
	return found, mine, nil
}

// procGroup is a process's process group and session from /proc/<pid>/stat (fields 5 and 6: the command name in
// field 2 may hold spaces and parentheses, so the fields are read after its last ')').
func procGroup(pid int) (pgrp, sid int) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return -1, -1
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return -1, -1
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 4 {
		return -1, -1
	}
	pgrp, _ = strconv.Atoi(f[2])
	sid, _ = strconv.Atoi(f[3])
	return pgrp, sid
}
