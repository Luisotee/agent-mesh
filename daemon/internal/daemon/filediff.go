package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
)

const (
	// maxFileDiff bounds the diff of one answer: a phone reads it over the relay.
	maxFileDiff = 512 << 10
	// maxCompared is the largest file that is compared or read at all.
	maxCompared = 32 << 20
	// fileDiffTime bounds git's work for one answer, the list the path is looked up in included.
	fileDiffTime = 20 * time.Second
	// binaryLook is how far git itself looks for a NUL byte to call a file binary.
	binaryLook = 8000
)

// bigFiles is git's option not to compare a file larger than maxCompared as text.
var bigFiles = []string{"-c", "core.bigFileThreshold=" + strconv.Itoa(maxCompared)}

// GetAgentFileDiff is the diff of one file of an agent's work. The path is only ever compared with the ones git listed for
// GetAgentChanges, and git's own spelling is used from there on: a path of the caller's opens nothing.
func (d *Daemon) GetAgentFileDiff(ctx context.Context, req *connect.Request[v1.GetAgentFileDiffRequest]) (*connect.Response[v1.GetAgentFileDiffResponse], error) {
	a, err := d.findAgentCrossRun(d.store.Read(ctx), auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if req.Msg.Path == "" {
		return nil, invalid("name the file (--path), as `mesh changes` lists it")
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, fileDiffTime)
	defer cancel()
	ch := readChanges(ctx, a, true)
	if ctx.Err() != nil { // what git had not said by then would read as "not changed"
		if caller.Err() != nil {
			return nil, caller.Err()
		}
		return connect.NewResponse(&v1.GetAgentFileDiffResponse{Reason: errSlow.Error()}), nil
	}
	out := &v1.GetAgentFileDiffResponse{Reason: ch.answer.Reason}
	if !ch.answer.Available {
		return connect.NewResponse(out), nil
	}
	path, ok := ch.find(req.Msg.Path)
	if !ok {
		return nil, notFound("%q is not a file %s changed", req.Msg.Path, a.Name)
	}
	out.File = ch.files[path]
	out.File.Path = wirePath(path)
	out.OldPath = wirePath(ch.from[path])
	var diff []byte
	if out.File.Status == "untracked" {
		diff, err = untrackedDiff(ch.dir, path)
	} else {
		diff, err = ch.trackedDiff(ctx, path)
	}
	switch {
	case caller.Err() != nil:
		return nil, caller.Err()
	case errors.Is(err, errBinary):
		out.Available, out.Binary = true, true
	case err != nil:
		out.Reason = err.Error()
	case len(diff) == 0:
		out.Available, out.Reason = true, "it is as it was where the branch started"
	default:
		out.Available = true
		if len(diff) > maxFileDiff {
			diff, out.Truncated = diff[:maxFileDiff], true
			diff = diff[:bytes.LastIndexByte(diff, '\n')+1]
		}
		out.Diff = strings.ToValidUTF8(string(diff), "\uFFFD")
	}
	return connect.NewResponse(out), nil
}

var (
	errBinary = errors.New("a binary file")
	errSlow   = errors.New("git took too long to compare it")
)

// find is git's spelling of a listed path. Names that differ only in bytes that aren't UTF-8 are listed alike: the first is taken.
func (ch *changes) find(asked string) (string, bool) {
	if _, ok := ch.files[asked]; ok {
		return asked, true
	}
	found := ""
	for path := range ch.files {
		if wirePath(path) == asked && (found == "" || path < found) {
			found = path
		}
	}
	return found, found != ""
}

// trackedDiff is git's diff of a file it knows, at most a little over maxFileDiff of it. The repo's config and attributes are the
// agent's to write, so no program they name for diffs is run, and none of them changes the diff's form.
func (ch *changes) trackedDiff(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := slices.Concat(ch.pin, bigFiles, []string{"--literal-pathspecs", "-c", "core.quotePath=false", "-c", "diff.suppressBlankEmpty=false",
		"diff", "--patch", "--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/",
		"--unified=3", "--inter-hunk-context=0", "--submodule=short", ignoreSubmoduleWork, "-O/dev/null", "-M"})
	paths := []string{path}
	// A path names what is under it too, when a file took a folder's place or the other way round: the two sides differ by this.
	switch ch.files[path].Status {
	case "added":
		args = append(args, "--diff-filter=A")
	case "deleted":
		args = append(args, "--diff-filter=D")
	case "renamed":
		if old := ch.from[path]; old != "" {
			// Two files that changed places are two renames under these paths: git starts at this one, and the next is cut off.
			args = append(args, "--diff-filter=R", "--skip-to="+path)
			paths = append(paths, old)
		}
	}
	args = append(append(append(args, ch.target...), "--"), paths...)
	cmd := gitROCmd(ctx, ch.dir, args...)
	var stderr firstBytes
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	diff, rerr := io.ReadAll(io.LimitReader(pipe, maxFileDiff+1))
	full := len(diff) > maxFileDiff
	if len(paths) > 1 {
		if next := bytes.Index(diff, []byte("\ndiff --git ")); next >= 0 {
			diff = diff[:next+1]
		}
	}
	if full {
		cancel() // the rest is not wanted
	}
	werr := cmd.Wait()
	switch {
	case full:
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, errSlow
	case rerr != nil || werr != nil:
		return nil, fmt.Errorf("git could not compare it: %s", clip(wirePath(strings.TrimSpace(stderr.String())), 300))
	}
	// Git's words for a binary file stand at the start of a line, where a line of a file has its mark before it.
	if bytes.HasPrefix(diff, []byte("Binary files ")) || bytes.Contains(diff, []byte("\nBinary files ")) {
		return nil, errBinary
	}
	return diff, nil
}

// readNew is git's mode and at most `limit` bytes of a file git doesn't know, read through a handle on the worktree that
// nothing leads out of; a symlink reads as where it points.
func readNew(root *os.Root, path string, limit int64) (string, []byte, error) {
	name := filepath.FromSlash(path)
	st, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, errors.New("it is gone since")
	}
	if err != nil {
		return "", nil, errors.New("it could not be read")
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		to, err := root.Readlink(name)
		if err != nil {
			return "", nil, errors.New("it could not be read")
		}
		return "120000", []byte(to), nil
	case st.Mode().IsRegular():
		if st.Size() > maxCompared {
			return "", nil, errBinary
		}
		// Not waiting: were it a pipe by now, opening it would hang.
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", nil, errors.New("it could not be read")
		}
		defer f.Close()
		if now, err := f.Stat(); err != nil || !os.SameFile(st, now) {
			return "", nil, errors.New("it changed while it was read")
		}
		body, err := io.ReadAll(io.LimitReader(f, limit))
		if err != nil {
			return "", nil, errors.New("it could not be read")
		}
		if st.Mode()&0o111 != 0 {
			return "100755", body, nil
		}
		return "100644", body, nil
	}
	return "", nil, errors.New("it is not a regular file")
}

// untrackedDiff is a file git doesn't know as the diff that adds it, at most a little over maxFileDiff of it. A symlink is
// shown as where it points, as git shows one.
func untrackedDiff(worktree, path string) ([]byte, error) {
	if strings.HasSuffix(path, "/") {
		return nil, errors.New("it is a folder with a git repository of its own")
	}
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, errors.New("its worktree could not be opened")
	}
	defer root.Close()
	mode, body, err := readNew(root, path, maxFileDiff+1)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(body[:min(len(body), binaryLook)], 0) >= 0 {
		return nil, errBinary
	}
	var out bytes.Buffer
	from, to := quotedPath("a/"+path), quotedPath("b/"+path)
	fmt.Fprintf(&out, "diff --git %s %s\nnew file mode %s\n", from, to, mode)
	if len(body) == 0 {
		return out.Bytes(), nil
	}
	lines := bytes.SplitAfter(body, []byte("\n"))
	ended := len(lines[len(lines)-1]) == 0
	if ended {
		lines = lines[:len(lines)-1]
	}
	span := fmt.Sprintf("+1,%d", len(lines))
	if len(lines) == 1 {
		span = "+1"
	}
	if strings.Contains(path, " ") {
		to += "\t" // where the name ends, as git marks it
	}
	fmt.Fprintf(&out, "--- /dev/null\n+++ %s\n@@ -0,0 %s @@\n", to, span)
	for _, l := range lines {
		out.WriteByte('+')
		out.Write(l)
	}
	if !ended {
		out.WriteString("\n\\ No newline at end of file\n")
	}
	return out.Bytes(), nil
}

// quotedPath is a path as git writes it in a diff's header: in quotes with C's escapes when it holds a control character, a
// quote or a backslash.
func quotedPath(path string) string {
	if !strings.ContainsFunc(path, func(r rune) bool { return r < ' ' || r == 0x7f || r == '"' || r == '\\' }) {
		return path
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(path) {
		switch c := path[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		case c < ' ' || c == 0x7f:
			fmt.Fprintf(&b, `\%03o`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
