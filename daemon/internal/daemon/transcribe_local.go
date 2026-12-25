package daemon

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

//go:embed local_whisper.py
var localWhisperPy []byte

// lockedBuffer collects a worker's stderr while its reader goroutine may read it after the process ends.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

const (
	// Pinned faster-whisper version and PyPI release cutoff for `uv` under `auto` / `on`.
	// Kept in one place so background pre-fetch and live runs use the exact same environment.
	fasterWhisperPkg       = "faster-whisper==1.2.1"
	fasterWhisperCutoff    = "2025-11-05"
	localTranscribeTimeout = 20 * time.Minute // a 10-minute recording segment on a loaded CPU
	localWhisperLoadMax    = 2 * time.Minute
	localPrefetchTimeout   = 5 * time.Minute
)

// preferredWhisperModels orders cached Hugging Face faster-whisper models when `transcribe.local.model` is empty.
var preferredWhisperModels = []string{
	"large-v3-turbo",
	"large-v3",
	"medium",
	"small",
	"base",
	"tiny",
}

type localMemoryExhausted struct {
	availMB int64
	floorMB int64
}

func (e *localMemoryExhausted) Error() string {
	return fmt.Sprintf("only %d MB of free RAM is available, under the %d MB floor (transcribe.local.min_free_mb)", max(e.availMB, 0), e.floorMB)
}

type localRuntimeKind int

const (
	localRuntimeNone localRuntimeKind = iota
	localRuntimePython
	localRuntimeUV
)

type localWhisperSpec struct {
	command        string
	modelArg       string
	modelLabel     string
	localFilesOnly bool
	runtime        localRuntimeKind
	pythonBin      string
	uvBin          string
	uvOffline      bool
	idle           time.Duration
	minFreeMB      int64
}

type localWhisperWorker struct {
	d   *Daemon
	sem chan struct{} // serializes inference calls while allowing ctx cancellation

	mu          sync.Mutex
	closed      bool
	cmd         *exec.Cmd
	group       *proc.Group // the worker and what it starts (`uv run` runs python as a child)
	stdin       io.WriteCloser
	lines       chan string
	readErr     chan error
	modelKey    string
	idleTimer   *time.Timer
	gen         uint64
	active      bool
	pythonKnown bool
	pythonBin   string
	uvKnown     bool
	uvBin       string
	uvReady     bool
	prefetchMu  sync.Mutex
	prefetching bool
	reqSeq      atomic.Uint64
}

func newLocalWhisperWorker(d *Daemon) *localWhisperWorker {
	return &localWhisperWorker{
		d:   d,
		sem: make(chan struct{}, 1),
	}
}

func (w *localWhisperWorker) isWarm() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cmd != nil
}

func (w *localWhisperWorker) stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.gen++
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	group, stdin := w.detachLocked()
	w.mu.Unlock()
	endWorker(group, stdin)
}

// detachLocked forgets the running worker and returns what ends it.
func (w *localWhisperWorker) detachLocked() (*proc.Group, io.WriteCloser) {
	group, stdin := w.group, w.stdin
	w.cmd, w.group, w.stdin, w.lines, w.readErr, w.modelKey = nil, nil, nil, nil, nil, ""
	return group, stdin
}

func endWorker(group *proc.Group, stdin io.WriteCloser) {
	if stdin != nil {
		_ = stdin.Close()
	}
	_ = group.Kill()
	group.Close()
}

func (w *localWhisperWorker) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.stop()
}

func (w *localWhisperWorker) scheduleIdleLocked(idle time.Duration) {
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	if idle <= 0 || w.cmd == nil || w.closed {
		return
	}
	gen := w.gen
	w.idleTimer = time.AfterFunc(idle, func() {
		w.mu.Lock()
		if w.closed || w.gen != gen || w.active || w.cmd == nil {
			w.mu.Unlock()
			return
		}
		group, stdin := w.detachLocked()
		w.idleTimer = nil
		w.mu.Unlock()
		endWorker(group, stdin)
		w.d.log.Info("stopped idle local transcription worker")
	})
}

// localTranscribeThreads picks a sensible CPU thread count without exposing an extra knob.
func localTranscribeThreads() int {
	n := goruntime.NumCPU()
	if n <= 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}

func hfHubCacheDir() string {
	if v := strings.TrimSpace(os.Getenv("HF_HUB_CACHE")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("HF_HOME")); v != "" {
		return filepath.Join(v, "hub")
	}
	if v := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); v != "" {
		return filepath.Join(v, "huggingface", "hub")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".cache", "huggingface", "hub")
}

// snapshotDirWithModel returns a snapshot directory containing model.bin under a Hugging Face cache model folder.
func snapshotDirWithModel(modelFolder string) (string, bool) {
	refMain := filepath.Join(modelFolder, "refs", "main")
	if b, err := os.ReadFile(refMain); err == nil {
		rev := strings.TrimSpace(string(b))
		if rev != "" {
			snap := filepath.Join(modelFolder, "snapshots", rev)
			if st, err := os.Stat(filepath.Join(snap, "model.bin")); err == nil && !st.IsDir() {
				return snap, true
			}
		}
	}
	entries, err := os.ReadDir(filepath.Join(modelFolder, "snapshots"))
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		snap := filepath.Join(modelFolder, "snapshots", e.Name())
		if st, err := os.Stat(filepath.Join(snap, "model.bin")); err == nil && !st.IsDir() {
			return snap, true
		}
	}
	return "", false
}

// findCachedWhisperModel looks for a local CTranslate2 Whisper model directory or Hugging Face cache snapshot.
func findCachedWhisperModel(hubDir, preferred string) (path string, label string, ok bool) {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		if st, err := os.Stat(preferred); err == nil && st.IsDir() {
			if st2, err := os.Stat(filepath.Join(preferred, "model.bin")); err == nil && !st2.IsDir() {
				return preferred, filepath.Base(preferred), true
			}
		}
	}
	if hubDir == "" {
		return "", "", false
	}
	entries, err := os.ReadDir(hubDir)
	if err != nil {
		return "", "", false
	}
	matchRepo := func(needle string) (string, string, bool) {
		needle = strings.TrimSpace(needle)
		if needle == "" {
			return "", "", false
		}
		if strings.Contains(needle, "/") {
			dir := "models--" + strings.ReplaceAll(needle, "/", "--")
			if snap, ok := snapshotDirWithModel(filepath.Join(hubDir, dir)); ok {
				return snap, needle, true
			}
			return "", "", false
		}
		suffix := strings.ToLower("--faster-whisper-" + needle)
		var candidates []string
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, "models--") && strings.ToLower(name) != "" && strings.HasSuffix(strings.ToLower(name), suffix) {
				candidates = append(candidates, name)
			}
		}
		slices.Sort(candidates)
		// Prefer Systran / mobiuslabsgmbh ahead of arbitrary forks when more than one exists.
		for _, want := range []string{"models--Systran--", "models--mobiuslabsgmbh--"} {
			for _, c := range candidates {
				if strings.HasPrefix(c, want) {
					if snap, ok := snapshotDirWithModel(filepath.Join(hubDir, c)); ok {
						return snap, needle, true
					}
				}
			}
		}
		for _, c := range candidates {
			if snap, ok := snapshotDirWithModel(filepath.Join(hubDir, c)); ok {
				return snap, needle, true
			}
		}
		return "", "", false
	}
	if preferred != "" {
		return matchRepo(preferred)
	}
	for _, size := range preferredWhisperModels {
		if snap, lbl, ok := matchRepo(size); ok {
			return snap, lbl, true
		}
	}
	return "", "", false
}

func (w *localWhisperWorker) probeRuntime(ctx context.Context) (localRuntimeKind, string, string, bool) {
	w.mu.Lock()
	known, python := w.pythonKnown, w.pythonBin
	w.mu.Unlock()
	if python != "" {
		return localRuntimePython, python, "", false
	}

	names := []string{"python3", "python"}
	if known {
		names = nil // probed already: no python here imports faster_whisper
	}
	answered := true
	for _, name := range names {
		bin, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		// Not the request's context: a cancelled dictation must not decide what this host has.
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		probe := exec.CommandContext(pctx, bin, "-c", "import faster_whisper") //nolint:gosec // G204: probes fixed import on PATH python
		probe.Dir = w.d.paths.Dir                                              // `-c` puts the working folder on the import path
		err = probe.Run()
		if pctx.Err() != nil {
			answered = false
		}
		cancel()
		if err == nil {
			w.mu.Lock()
			w.pythonKnown = true
			w.pythonBin = bin
			w.mu.Unlock()
			return localRuntimePython, bin, "", false
		}
	}

	w.mu.Lock()
	w.pythonKnown = answered
	uvBin := w.uvBin
	uvKnown := w.uvKnown
	uvReady := w.uvReady
	w.mu.Unlock()

	if !uvKnown {
		if bin, err := exec.LookPath("uv"); err == nil {
			uvBin = bin
		}
		w.mu.Lock()
		w.uvKnown = true
		w.uvBin = uvBin
		w.mu.Unlock()
	}
	if uvBin != "" {
		return localRuntimeUV, "", uvBin, uvReady
	}
	return localRuntimeNone, "", "", false
}

func uvFasterWhisperArgs(offline bool, extra ...string) []string {
	args := []string{"run", "--no-project"}
	if offline {
		args = append(args, "--offline")
	}
	args = append(args, "--with", fasterWhisperPkg, "--exclude-newer", fasterWhisperCutoff, "--", "python", "-u")
	return append(args, extra...)
}

// resolveLocalWhisper inspects settings and host capabilities to decide whether local transcription can run.
// Under `auto`, it returns (zero, false, nil) silently when no command or cached model+runtime is available.
func (d *Daemon) resolveLocalWhisper(ctx context.Context, r store.Reader, explicit bool, model ...string) (localWhisperSpec, bool, error) {
	enabled, _ := d.settingString(r, "transcribe.local.enabled")
	enabled = strings.ToLower(strings.TrimSpace(enabled))
	if enabled == "" {
		enabled = "auto"
	}
	if !explicit && enabled == "off" {
		return localWhisperSpec{}, false, nil
	}
	if explicit && enabled == "off" {
		return localWhisperSpec{}, false, failedPrecondition("local transcription is turned off (transcribe.local.enabled is off)")
	}
	cmdStr, _ := d.settingString(r, "transcribe.local.command")
	cmdStr = strings.TrimSpace(cmdStr)
	modelPref, _ := d.settingString(r, "transcribe.local.model")
	modelPref = strings.TrimSpace(modelPref)
	if len(model) > 0 { // a chain entry's own model
		modelPref = model[0]
	}
	idleSecs := 180.0
	if v, err := d.Setting(r, "transcribe.local.idle_seconds"); err == nil {
		if f, ok := v.(float64); ok {
			idleSecs = f
		}
	}
	var minFreeMB int64 = 2048
	if v, err := d.Setting(r, "transcribe.local.min_free_mb"); err == nil {
		if f, ok := v.(float64); ok {
			minFreeMB = int64(f)
		}
	}
	spec := localWhisperSpec{
		command:   cmdStr,
		idle:      time.Duration(idleSecs * float64(time.Second)),
		minFreeMB: minFreeMB,
	}
	if cmdStr != "" {
		spec.modelLabel = firstNonEmpty(modelPref, "command")
		return spec, true, nil
	}

	snapPath, label, cached := findCachedWhisperModel(hfHubCacheDir(), modelPref)
	if !cached && !explicit && enabled == "auto" {
		return localWhisperSpec{}, false, nil
	}
	if cached {
		spec.modelArg = snapPath
		spec.modelLabel = label
		spec.localFilesOnly = true
	} else {
		spec.modelArg = firstNonEmpty(modelPref, "large-v3-turbo")
		spec.modelLabel = spec.modelArg
		spec.localFilesOnly = false
	}

	rt, pyBin, uvBin, uvReady := d.localWhisper.probeRuntime(ctx)
	if rt == localRuntimeNone {
		if !explicit && enabled == "auto" {
			return localWhisperSpec{}, false, nil
		}
		return localWhisperSpec{}, false, failedPrecondition("local transcription needs python3 with faster-whisper or uv installed (or set transcribe.local.command)")
	}
	spec.runtime = rt
	spec.pythonBin = pyBin
	spec.uvBin = uvBin
	spec.uvOffline = uvReady
	return spec, true, nil
}

// prefetchLocalWhisper warms the pinned `uv` environment in the background at daemon startup (or setting change)
// when a cached faster-whisper model is present and system python lacks `faster_whisper`, so the user never waits
// for package installation during dictation.
func (d *Daemon) prefetchLocalWhisper(ctx context.Context) {
	if d.localWhisper == nil {
		return
	}
	w := d.localWhisper
	w.prefetchMu.Lock()
	if w.prefetching {
		w.prefetchMu.Unlock()
		return
	}
	w.prefetching = true
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		w.prefetching = false
		w.prefetchMu.Unlock()
		return
	}
	w.prefetchMu.Unlock()
	defer func() {
		w.prefetchMu.Lock()
		w.prefetching = false
		w.prefetchMu.Unlock()
	}()

	r := d.store.Read(ctx)
	enabled, _ := d.settingString(r, "transcribe.local.enabled")
	enabled = strings.ToLower(strings.TrimSpace(enabled))
	if enabled == "off" {
		return
	}
	if cmdStr, _ := d.settingString(r, "transcribe.local.command"); strings.TrimSpace(cmdStr) != "" {
		return
	}
	modelPref, _ := d.settingString(r, "transcribe.local.model")
	if enabled == "auto" || enabled == "" {
		if _, _, ok := findCachedWhisperModel(hfHubCacheDir(), modelPref); !ok {
			return
		}
	}
	rt, _, uvBin, uvReady := w.probeRuntime(ctx)
	if rt != localRuntimeUV || uvReady {
		return
	}

	pctx, cancel := context.WithTimeout(ctx, localPrefetchTimeout)
	defer cancel()
	// Check if already cached in ~/.cache/uv without hitting the network.
	checkArgs := append(uvFasterWhisperArgs(true)[:len(uvFasterWhisperArgs(true))-1], "-c", "import faster_whisper")
	if err := d.uvCommand(pctx, uvBin, checkArgs).Run(); err == nil {
		w.mu.Lock()
		w.uvReady = true
		w.mu.Unlock()
		return
	}
	// Pre-fetch the pinned faster-whisper environment ahead of time.
	d.log.Info("pre-fetching pinned local speech-to-text runtime", "pkg", fasterWhisperPkg, "cutoff", fasterWhisperCutoff)
	fetchArgs := append(uvFasterWhisperArgs(false)[:len(uvFasterWhisperArgs(false))-1], "-c", "import faster_whisper")
	out, err := d.uvCommand(pctx, uvBin, fetchArgs).CombinedOutput()
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("local speech-to-text runtime pre-fetch failed", "err", err, "out", lastChars(strings.TrimSpace(string(out)), 240))
		}
		return
	}
	w.mu.Lock()
	w.uvReady = true
	w.mu.Unlock()
	d.log.Info("local speech-to-text runtime ready")
}

// uvCommand runs uv from the state folder, so no config of the daemon's working folder applies.
func (d *Daemon) uvCommand(ctx context.Context, bin string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: pinned uv package args
	cmd.Dir = d.paths.Dir
	return cmd
}

// forgetProbe makes the next use look for python and uv again.
func (w *localWhisperWorker) forgetProbe() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pythonKnown, w.pythonBin, w.uvKnown, w.uvBin = false, "", false, ""
}

func (d *Daemon) pokeLocalTranscribe() {
	if d.localWhisper == nil {
		return
	}
	d.localWhisper.stop()
	d.localWhisper.forgetProbe()
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.prefetchLocalWhisper(ctx)
	})
}

func (d *Daemon) checkLocalMemory(spec localWhisperSpec) error {
	if spec.minFreeMB <= 0 {
		return nil
	}
	if spec.command == "" && d.localWhisper != nil && d.localWhisper.isWarm() {
		return nil
	}
	info := d.memInfo()
	availKB, ok := info["MemAvailable"]
	if !ok {
		return nil
	}
	availMB := availKB / 1024
	if availMB < spec.minFreeMB {
		return &localMemoryExhausted{availMB: availMB, floorMB: spec.minFreeMB}
	}
	return nil
}

func (d *Daemon) transcribeLocal(ctx context.Context, spec localWhisperSpec, name string, data []byte, language, prompt string) (*spoken, *attemptOutcome) {
	if err := d.checkLocalMemory(spec); err != nil {
		return nil, &attemptOutcome{code: connect.CodeResourceExhausted, memLow: true, reason: err.Error()}
	}
	if spec.command != "" {
		return d.transcribeLocalCommand(ctx, spec.command, name, data, language, prompt)
	}
	return d.localWhisper.transcribe(ctx, spec, data, language, prompt)
}

func (w *localWhisperWorker) transcribe(ctx context.Context, spec localWhisperSpec, data []byte, language, prompt string) (*spoken, *attemptOutcome) {
	select {
	case w.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "canceled: " + ctx.Err().Error()}
	}
	defer func() { <-w.sem }()
	tctx, cancel := context.WithTimeout(ctx, localTranscribeTimeout)
	defer cancel()

	threads := localTranscribeThreads()
	modelKey := fmt.Sprintf("%s|%d|%v|%d|%s|%s", spec.modelArg, threads, spec.localFilesOnly, spec.runtime, spec.pythonBin, spec.uvBin)

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "daemon stopping"}
	}
	w.active = true
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	needStart := w.cmd == nil || w.modelKey != modelKey
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		w.active = false
		if spec.idle <= 0 {
			w.mu.Unlock()
			w.stop()
			return
		}
		w.scheduleIdleLocked(spec.idle)
		w.mu.Unlock()
	}()

	if needStart {
		w.stop()
		if err := w.start(tctx, spec, modelKey, threads); err != nil {
			return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: err.Error()}
		}
	}

	reqID := strconv.FormatUint(w.reqSeq.Add(1), 10)
	payload, err := json.Marshal(struct {
		ID       string `json:"id"`
		AudioB64 string `json:"audio_b64"`
		Language string `json:"language,omitempty"`
		Prompt   string `json:"prompt,omitempty"`
	}{
		ID:       reqID,
		AudioB64: base64.StdEncoding.EncodeToString(data),
		Language: language,
		Prompt:   prompt,
	})
	if err != nil {
		return nil, &attemptOutcome{code: connect.CodeInternal, reason: err.Error()}
	}

	w.mu.Lock()
	stdin := w.stdin
	lines := w.lines
	readErr := w.readErr
	w.mu.Unlock()
	if stdin == nil || lines == nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "local transcription worker is not running"}
	}

	if _, err := stdin.Write(append(payload, '\n')); err != nil {
		w.stop()
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "writing to local transcription worker: " + err.Error()}
	}

	var line string
	select {
	case <-tctx.Done():
		w.stop()
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "local transcription timed out or was canceled"}
	case rerr := <-readErr:
		w.stop()
		msg := "local transcription worker exited"
		if rerr != nil {
			msg += ": " + rerr.Error()
		}
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: msg}
	case l, ok := <-lines:
		if !ok {
			w.stop()
			return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "local transcription worker closed unexpectedly"}
		}
		line = l
	}

	var resp struct {
		ID       string          `json:"id"`
		Text     string          `json:"text"`
		Language string          `json:"language"`
		Segments []spokenSegment `json:"segments"`
		Error    string          `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: "unreadable local transcription answer: " + err.Error()}
	}
	if resp.Error != "" {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: resp.Error}
	}
	return &spoken{
		Text:     resp.Text,
		Language: resp.Language,
		Segments: resp.Segments,
	}, nil
}

func (w *localWhisperWorker) start(ctx context.Context, spec localWhisperSpec, modelKey string, threads int) error {
	scriptPath := filepath.Join(w.d.paths.Dir, "local_whisper.py")
	if err := fsutil.WriteAtomic(scriptPath, localWhisperPy, 0o600); err != nil {
		return fmt.Errorf("writing local_whisper.py: %w", err)
	}
	scriptArgs := []string{scriptPath, "--model", spec.modelArg, "--threads", strconv.Itoa(threads)}
	if spec.localFilesOnly {
		scriptArgs = append(scriptArgs, "--local-files-only")
	}

	var bin string
	var args []string
	switch spec.runtime {
	case localRuntimePython:
		bin = spec.pythonBin
		args = append([]string{"-u"}, scriptArgs...)
	case localRuntimeUV:
		bin = spec.uvBin
		args = uvFasterWhisperArgs(spec.uvOffline, scriptArgs...)
	default:
		return errors.New("no local speech-to-text runtime found")
	}

	cmd := exec.Command(bin, args...) //nolint:gosec // G204: fixed embedded script and daemon-chosen args
	cmd.Dir = w.d.paths.Dir
	cmd.Env = append(os.Environ(), "PYTHONUTF8=1")
	group := proc.Isolate(cmd, false)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderrBuf lockedBuffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting local transcription worker: %w", err)
	}
	group.Started()
	ready := false
	defer func() {
		if !ready {
			endWorker(group, stdin)
		}
	}()

	lines := make(chan string, 4)
	readErr := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 8<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
		err := sc.Err()
		_ = cmd.Wait()
		if err == nil && stderrBuf.Len() > 0 {
			err = errors.New(lastChars(strings.TrimSpace(stderrBuf.String()), 300))
		}
		readErr <- err
		close(lines)
	}()

	lctx, lcancel := context.WithTimeout(ctx, localWhisperLoadMax)
	defer lcancel()
	select {
	case <-lctx.Done():
		return fmt.Errorf("local transcription model timed out while loading (%s)", lastChars(strings.TrimSpace(stderrBuf.String()), 200))
	case rerr := <-readErr:
		msg := "local transcription worker failed to start"
		if rerr != nil {
			msg += ": " + rerr.Error()
		}
		return errors.New(msg)
	case readyLine, ok := <-lines:
		if !ok {
			return fmt.Errorf("local transcription worker exited before ready: %s", lastChars(strings.TrimSpace(stderrBuf.String()), 200))
		}
		var hello struct {
			Ready bool `json:"ready"`
		}
		if err := json.Unmarshal([]byte(readyLine), &hello); err != nil || !hello.Ready {
			return fmt.Errorf("unexpected startup line from local transcription worker: %s", lastChars(readyLine, 200))
		}
	}

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return errors.New("daemon stopping")
	}
	ready = true
	w.cmd = cmd
	w.group = group
	w.stdin = stdin
	w.lines = lines
	w.readErr = readErr
	w.modelKey = modelKey
	w.gen++
	w.mu.Unlock()
	w.d.log.Info("local transcription worker ready", "model", spec.modelLabel, "threads", threads)
	return nil
}

func (d *Daemon) transcribeLocalCommand(ctx context.Context, rawCmd, name string, data []byte, language, prompt string) (*spoken, *attemptOutcome) {
	argv, err := splitCommandArgs(rawCmd)
	if err != nil || len(argv) == 0 {
		msg := "transcribe.local.command is empty or invalid"
		if err != nil {
			msg = "transcribe.local.command: " + err.Error()
		}
		return nil, &attemptOutcome{code: connect.CodeFailedPrecondition, reason: msg}
	}
	tmpDir, err := os.MkdirTemp("", "mesh-transcribe-*")
	if err != nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: err.Error()}
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: err.Error()}
	}
	audioPath := filepath.Join(tmpDir, audioName(name))
	if err := os.WriteFile(audioPath, data, 0o600); err != nil {
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: err.Error()}
	}

	hasFile := false
	args := make([]string, 0, len(argv))
	for _, a := range argv {
		if strings.Contains(a, "{file}") {
			hasFile = true
			a = strings.ReplaceAll(a, "{file}", audioPath)
		}
		a = strings.ReplaceAll(a, "{lang}", language)
		a = strings.ReplaceAll(a, "{prompt}", prompt)
		args = append(args, a)
	}
	if !hasFile {
		args = append(args, audioPath)
	}

	tctx, cancel := context.WithTimeout(ctx, localTranscribeTimeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, args[0], args[1:]...) //nolint:gosec // G204: user-configured host-only transcribe.local.command without shell
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	group := proc.Isolate(cmd, false)
	cmd.Cancel = group.Kill
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Start()
	if err == nil {
		group.Started()
		err = cmd.Wait()
		group.Close()
	}
	if err != nil {
		detail := lastChars(strings.TrimSpace(stderr.String()), 240)
		if detail != "" {
			return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: fmt.Sprintf("local command failed: %v (%s)", err, detail)}
		}
		return nil, &attemptOutcome{code: connect.CodeUnavailable, reason: fmt.Sprintf("local command failed: %v", err)}
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if json.Valid(raw) {
		var out spoken
		if err := json.Unmarshal(raw, &out); err == nil {
			return &out, nil
		}
	}
	return &spoken{Text: string(raw)}, nil
}

// splitCommandArgs splits a command string into argv tokens supporting single/double quotes and backslash escapes,
// without invoking a shell.
func splitCommandArgs(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inToken := false
	var quote rune
	escaped := false

	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			inToken = true
		case r == '\\' && quote != '\'' && goruntime.GOOS != "windows":
			escaped = true
			inToken = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if escaped {
		return nil, errors.New("trailing backslash")
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}
