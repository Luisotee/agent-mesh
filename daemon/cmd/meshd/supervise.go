package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// supervisedEnv names, in the meshd a supervisor starts, the supervisor's pid: that meshd may then exit 75 for a
// restart, as under systemd.
const supervisedEnv = "AGENT_MESH_SUPERVISED"

// Log file cap: past logMax bytes the log moves to <log>.1 (one older file kept) and starts again.
const logMax = 10 << 20

// supervise runs meshd with args (this meshd's own, without --supervise) and starts it again when it exits 75 (a
// restart asked for from the app) at once, or with a backoff after a crash or a clean exit nobody asked the supervisor
// for; a stop of the supervisor or a usage error (2) ends it. It is the service manager where there is no systemd: the
// Windows logon task runs `meshd --supervise`. meshd's output goes to logPath, size-capped; extraEnv (the secrets this
// process took out of its environment) goes back into meshd's.
func supervise(args []string, logPath string, extraEnv []string) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "meshd --supervise:", err)
		return 1
	}
	var out io.Writer = os.Stderr
	if logPath != "" {
		lw, err := openCappedLog(logPath, logMax)
		if err != nil {
			fmt.Fprintln(os.Stderr, "meshd --supervise:", err)
			return 1
		}
		defer lw.Close()
		out = lw
	}
	say := func(format string, a ...any) {
		fmt.Fprintf(out, "%s meshd --supervise: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, a...))
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	backoff := time.Second
	for {
		cmd := exec.Command(self, args...) //nolint:gosec // G702: self is this binary's own os.Executable path and args its own flags, nothing from a request
		cmd.Env = append(append(os.Environ(), extraEnv...), supervisedEnv+"="+strconv.Itoa(os.Getpid()))
		cmd.Stdout, cmd.Stderr = out, out
		hideWindow(cmd)
		started := time.Now()
		if err := cmd.Start(); err != nil {
			say("starting meshd: %v", err)
			return 1
		}
		holdChild(cmd)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		var err error
		select {
		case err = <-done:
		case <-ctx.Done():
			// Asked to stop: pass it on, and kill a meshd that doesn't stop in time (Windows has no signal to pass).
			if cmd.Process.Signal(syscall.SIGTERM) != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case <-done: //nolint:errcheck // the exit status is not needed: stopping was asked for
			case <-time.After(20 * time.Second):
				_ = cmd.Process.Kill()
				<-done //nolint:errcheck // reaped after the kill; its status is not needed
			}
			return 0
		}
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			code = 1
		}
		switch {
		case code == 2:
			say("meshd refused its arguments (exit 2): not starting it again")
			return 2
		case code == 75:
			say("meshd asked for a restart")
			backoff = time.Second
			continue
		}
		if time.Since(started) > 5*time.Minute {
			backoff = time.Second
		}
		say("meshd exited with %d: starting it again in %s", code, backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return 0
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// supervised says whether meshd's parent is the supervisor that started it (the variable alone could be inherited
// by a meshd started by hand from an agent's shell). It takes the variable out of the environment.
func supervised() bool {
	v := takeEnv(supervisedEnv)
	pid, err := strconv.Atoi(v)
	return err == nil && pid == os.Getppid()
}

// withoutFlag drops the boolean flag name from args: -name and --name, with any =value.
func withoutFlag(args []string, name string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if f := strings.TrimLeft(a, "-"); len(f) < len(a) && len(a)-len(f) <= 2 && (f == name || strings.HasPrefix(f, name+"=")) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// envOf returns the variables of names that are set, as KEY=VALUE.
func envOf(names ...string) []string {
	var out []string
	for _, n := range names {
		if v, ok := os.LookupEnv(n); ok {
			out = append(out, n+"="+v)
		}
	}
	return out
}

// cappedLog is a log file that moves to <path>.1 once it passes max bytes.
type cappedLog struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func openCappedLog(path string, max int64) (*cappedLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &cappedLog{path: path, max: max}
	return l, l.open()
}

func (l *cappedLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

func (l *cappedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size+int64(len(p)) > l.max && l.size > 0 {
		l.f.Close()
		os.Remove(l.path + ".1")
		_ = os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *cappedLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}
