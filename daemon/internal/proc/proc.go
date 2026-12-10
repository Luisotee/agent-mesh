// Package proc identifies processes by pid and start time, so a recorded pid is never signalled once the
// kernel has given it to another process. The process table, identity and signals are per OS (proc_linux.go reads
// /proc, proc_windows.go asks the Win32 API); what is here is the same everywhere.
package proc

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ErrGone means the process is not the one recorded: it exited, or its pid was reused.
var ErrGone = errors.New("process is gone or its pid was reused")

// Info describes one running process read from the OS.
type Info struct {
	PID        int
	PPID       int
	TTY        uint64
	Argv       []string
	Cwd        string
	StartTicks uint64
}

// Tree returns pid followed by all of its descendants found in table.
func Tree(pid int, table []Info) []int {
	children := make(map[int][]int)
	for _, p := range table {
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	var tree []int
	todo := []int{pid}
	seen := make(map[int]bool)
	for len(todo) > 0 {
		p := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		tree = append(tree, p)
		todo = append(todo, children[p]...)
	}
	return tree
}

// CPUList formats sorted CPU IDs into taskset range syntax (e.g. [9, 0, 1, 2, 5] -> "0-2,5,9").
func CPUList(cpus []int) string {
	if len(cpus) == 0 {
		return ""
	}
	sorted := append([]int(nil), cpus...)
	sort.Ints(sorted)
	type span struct{ a, b int }
	var spans []span
	for _, c := range sorted {
		if n := len(spans); n > 0 && c == spans[n-1].b+1 {
			spans[n-1].b = c
		} else if n == 0 || c != spans[n-1].b {
			spans = append(spans, span{c, c})
		}
	}
	parts := make([]string, len(spans))
	for i, s := range spans {
		if s.b > s.a {
			parts[i] = fmt.Sprintf("%d-%d", s.a, s.b)
		} else {
			parts[i] = strconv.Itoa(s.a)
		}
	}
	return strings.Join(parts, ",")
}
