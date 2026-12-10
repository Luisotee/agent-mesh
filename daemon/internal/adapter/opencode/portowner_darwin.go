//go:build darwin

package opencode

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// waitPortOwned waits until the loopback port has a listening socket held by the probe's process group or session
// (the `opencode serve` the probe started: Setsid makes both the probe's pid), and returns errPortForeign when
// another process holds it. macOS has no /proc: the listener is found with `lsof`, which every macOS has, and a host
// without it can't tell, so the port is trusted as before.
func waitPortOwned(ctx context.Context, port, pgid int) error {
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		holders, err := portListeners(ctx, port)
		if err != nil {
			return nil // no lsof, or it failed: trust the port rather than fail a listing on it
		}
		if len(holders) > 0 {
			for _, h := range holders {
				if h.uid != os.Getuid() {
					return errPortForeign
				}
				if pgrp, sid, err := proc.GroupIDs(h.pid); err != nil || (pgrp != pgid && sid != pgid) {
					return errPortForeign
				}
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

type portHolder struct{ pid, uid int }

// portListeners is the processes with a LISTEN socket on the TCP port: `lsof -Fpu` prints a `p<pid>` line, then the
// `u<uid>` of that process. An error means lsof could not answer; no listener is an empty list.
func portListeners(ctx context.Context, port int) ([]portHolder, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpu").Output()
	if err != nil && len(b) == 0 {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, nil // lsof's exit status for "nothing found"
		}
		return nil, fmt.Errorf("lsof: %w", err)
	}
	var out []portHolder
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ := strconv.Atoi(line[1:])
			out = append(out, portHolder{pid: pid, uid: -1})
		case strings.HasPrefix(line, "u") && len(out) > 0:
			out[len(out)-1].uid, _ = strconv.Atoi(line[1:])
		}
	}
	return out, nil
}
