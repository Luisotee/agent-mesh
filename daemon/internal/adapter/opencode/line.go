package opencode

import (
	"context"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// Line is which generation of OpenCode a binary is. OpenCode 2 (npm `@opencode/cli`, 2.x) is a different program from
// 1.x (npm `opencode-ai`): another plugin API, another config shape, another database schema, another TUI command
// line (no `--agent` and no `-m`). The adapter works with both and picks by the binary's own `--version`; V1 stays
// supported until the user retires it (`daemon/README.md`, "OpenCode 2").
type Line int

const (
	// LineV1 is OpenCode 1.x: the line the adapter was built on, and the default for a binary that reports no version.
	LineV1 Line = 1
	// LineV2 is OpenCode 2.x.
	LineV2 Line = 2
)

func (l Line) String() string {
	if l == LineV2 {
		return "v2"
	}
	return "v1"
}

var versionRE = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// LineOfVersion is the line a `--version` output belongs to: its first `major.minor.patch` (`1.19.6`, `opencode
// v2.4.4`) decides, and a major of 2 or more is V2 (a newer major is treated as V2 until it is verified, with a
// notice from the caller: never a block). No version at all is V1.
func LineOfVersion(out string) Line {
	m := versionRE.FindStringSubmatch(out)
	if m == nil {
		return LineV1
	}
	if major, _ := strconv.Atoi(m[1]); major >= 2 {
		return LineV2
	}
	return LineV1
}

// VersionOf is the first `major.minor.patch` of a `--version` output, "" when it holds none.
func VersionOf(out string) string {
	if m := versionRE.FindString(out); m != "" {
		return m
	}
	return ""
}

const lineCacheTTL = 2 * time.Minute

type lineEntry struct {
	line  Line
	known bool // false when the probe failed: the line is unknown (stored as V1), remembered so every caller in the window agrees
	at    time.Time
}

var (
	lineMu    sync.Mutex
	lineCache = map[string]lineEntry{}
)

// LineOf is the line of `bin` (the binary a launch will run), from `bin --version` run as a probe, remembered for two
// minutes per binary and PATH so an upgrade is seen soon. A binary that can't be run, or that prints no version, is V1:
// the adapter's behaviour before V2 existed.
func (a *Adapter) LineOf(ctx context.Context, bin string, env map[string]string) Line {
	if bin == "" {
		bin = "opencode"
	}
	if a != nil && a.Line != nil {
		return a.Line(bin)
	}
	key := bin + "\x00" + env["PATH"]
	lineMu.Lock()
	if e, ok := lineCache[key]; ok && time.Since(e.at) < lineCacheTTL {
		lineMu.Unlock()
		return e.line
	}
	lineMu.Unlock()
	dir := ""
	if a != nil {
		dir = a.ProbeDir
	}
	out, err := probe.Run(ctx, probe.Spec{Bin: bin, Args: []string{"--version"}, Env: mapToEnv(env), Dir: dir, Timeout: 20 * time.Second})
	line := LineV1
	if err == nil {
		line = LineOfVersion(string(out))
	}
	if err == nil || ctx.Err() == nil {
		// A failed probe is remembered as unknown (known=false), not as a known V1: remembering it either way keeps
		// every caller in the window on one answer, while `cachedLine` can still tell "unknown" from "known V1".
		lineMu.Lock()
		lineCache[key] = lineEntry{line: line, known: err == nil, at: time.Now()}
		lineMu.Unlock()
	}
	return line
}

// cachedLine is the line of `bin` when a fresh successful `--version` probe (or a test's override) established it;
// the bool is false when it is unknown, which a caller that cannot afford a wrong V1 guess (the commands probe)
// must not read as V1.
func (a *Adapter) cachedLine(bin string, env map[string]string) (Line, bool) {
	if bin == "" {
		bin = "opencode"
	}
	if a != nil && a.Line != nil {
		return a.Line(bin), true
	}
	lineMu.Lock()
	defer lineMu.Unlock()
	e, ok := lineCache[bin+"\x00"+env["PATH"]]
	if !ok || !e.known || time.Since(e.at) >= lineCacheTTL {
		return LineV1, false
	}
	return e.line, true
}

// knownLine is the line of `bin` as far as it is known without running it: a test's override, a fresh answer of
// LineOf, else V1.
func (a *Adapter) knownLine(bin string, env map[string]string) Line {
	if a != nil && a.Line != nil {
		return a.Line(bin)
	}
	lineMu.Lock()
	defer lineMu.Unlock()
	if e, ok := lineCache[bin+"\x00"+env["PATH"]]; ok {
		return e.line
	}
	return LineV1
}
