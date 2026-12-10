//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/charmbracelet/x/term"
)

// defaultExec runs argv in dir with this console and exits with its code: Windows can't replace a process.
func defaultExec(argv, env []string, dir string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

// resizes sends a value each time the console's size changes: Windows has no SIGWINCH, so the size is polled.
func resizes(ctx context.Context, fd uintptr) (<-chan os.Signal, func()) {
	out := make(chan os.Signal, 1)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		w, h, _ := term.GetSize(fd)
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if nw, nh, err := term.GetSize(fd); err == nil && (nw != w || nh != h) {
					w, h = nw, nh
					select {
					case out <- os.Interrupt:
					default:
					}
				}
			}
		}
	}()
	return out, cancel
}
