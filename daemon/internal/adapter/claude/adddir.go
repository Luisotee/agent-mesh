package claude

import (
	"path/filepath"
	"strings"
)

// AddDirs is the folders a launch's arguments add with `--add-dir` (one or several values, up to the next flag, or
// `--add-dir=<dir>`), made absolute against cwd.
func AddDirs(args []string, cwd string) []string {
	var out []string
	add := func(d string) {
		if d == "" {
			return
		}
		if !filepath.IsAbs(d) {
			d = filepath.Join(cwd, d)
		}
		out = append(out, filepath.Clean(d))
	}
	for i := 0; i < len(args); i++ {
		if v, ok := strings.CutPrefix(args[i], "--add-dir="); ok {
			add(v)
			continue
		}
		if args[i] != "--add-dir" {
			continue
		}
		for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
			add(args[i])
		}
	}
	return out
}

// AddDirDialog reads Claude Code's "Adding a new directory" dialog off a screen (2.1.334: a folder added with
// `--add-dir` or `/add-dir` that no config trusts; it holds the session before any hook fires, even under
// --dangerously-skip-permissions). It reports the folder it names (a long path is wrapped over several lines, joined
// here) and whether the cursor is on "Yes, add it" (else on the "No" option: "No, exit", which exits Claude, or
// since 2.1.34x "No, start without it", which starts without the folder).
func AddDirDialog(lines []string) (dir string, onYes, ok bool) {
	start := -1
	for i, l := range lines {
		if strings.Contains(l, "Adding a new directory:") {
			start = i // the last one: an earlier one may still be in the scrollback
		}
	}
	if start < 0 {
		return "", false, false
	}
	var path strings.Builder
	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.Contains(lines[i], "hasn't worked here before") {
			end = i
			break
		}
		path.WriteString(strings.TrimSpace(lines[i]))
	}
	if end < 0 || path.Len() == 0 {
		return "", false, false
	}
	var no, yes bool
	for _, l := range lines[end:] {
		l = strings.TrimSpace(l)
		cursor := strings.HasPrefix(l, "❯")
		l = strings.TrimSpace(strings.TrimPrefix(l, "❯"))
		switch l {
		case "No, exit", "No, start without it":
			no = true
		case "Yes, add it":
			yes = true
			onYes = cursor
		}
	}
	if !no || !yes {
		return "", false, false
	}
	return path.String(), onYes, true
}
