package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
)

// Audio handling a recording needs beyond what the apps cut: an imported file is cut into ten-minute segments, and a
// diarized track's speakers keep their labels from one segment to the next by short clips of each. Both use ffmpeg when
// the host has it. Without ffmpeg an imported file of at most 10 MB that the service reads goes as one segment, a
// larger one is refused with a message that says to install ffmpeg, and a diarized recording's labels are per segment.

const (
	segmentSeconds = 600 // the apps' segment length, so an imported file is cut the same
	importMax      = 2 << 30
	clipMin        = 2.0
	clipMax        = 10.0
	clipsMax       = 4 // what the diarizing service accepts
	ffmpegTimeout  = 20 * time.Minute
)

// ffmpegPath is ffmpeg on this host: `Binaries["ffmpeg"]` (a test or a custom place), else PATH.
func (d *Daemon) ffmpegPath() (string, bool) {
	if d.rt != nil {
		if bin := d.rt.cfg.Binaries["ffmpeg"]; bin != "" {
			_, err := os.Stat(bin)
			return bin, err == nil
		}
	}
	bin, err := exec.LookPath("ffmpeg")
	return bin, err == nil
}

// ffmpeg runs it with a fixed argument list (never a shell) and returns its error text, never the user's audio.
func (d *Daemon) ffmpeg(ctx context.Context, args ...string) error {
	bin, ok := d.ffmpegPath()
	if !ok {
		return errors.New("ffmpeg is not installed on this host")
	}
	ctx, cancel := context.WithTimeout(ctx, ffmpegTimeout)
	defer cancel()
	cmd := proc.CommandContext(ctx, bin, append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg: %s", lastChars(strings.TrimSpace(stderr.String()+" "+err.Error()), 300))
	}
	return nil
}

// extractClips cuts, from the audio of a diarized segment, a clip of each speaker the service named that has none yet
// (the longest stretch of 2 to 10 seconds), up to four clips in all, into the recording's folder. It returns the new
// ones, label to file name; nothing without ffmpeg or a long enough stretch.
func (d *Daemon) extractClips(ctx context.Context, id, audio string, res *spoken, have map[string]string) map[string]string {
	if _, ok := d.ffmpegPath(); !ok {
		return nil
	}
	type best struct{ start, dur float64 }
	longest := map[string]best{}
	for _, sp := range res.Segments {
		if sp.Speaker == "" || strings.TrimSpace(sp.Text) == "" || sp.NoSpeechProb > noSpeechProb {
			continue
		}
		dur := sp.End - sp.Start
		if dur < clipMin {
			continue
		}
		if dur > clipMax {
			dur = clipMax
		}
		if b, ok := longest[sp.Speaker]; !ok || dur > b.dur {
			longest[sp.Speaker] = best{sp.Start, dur}
		}
	}
	labels := make([]string, 0, len(longest))
	for l := range longest {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	out := map[string]string{}
	for _, l := range labels {
		if _, ok := have[l]; ok || len(have)+len(out) >= clipsMax {
			continue
		}
		if !clipLabel.MatchString(l) {
			continue
		}
		file := "clip-" + l + ".wav"
		b := longest[l]
		if err := d.ffmpeg(ctx, "-ss", fmt.Sprintf("%.2f", b.start), "-t", fmt.Sprintf("%.2f", b.dur), "-i", audio,
			"-vn", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", filepath.Join(d.recordingDir(id), file)); err != nil {
			d.log.Warn("recording: cutting a speaker clip", "recording", id, "err", err)
			continue
		}
		out[l] = file
	}
	return out
}

// clipLabel is a speaker label safe to use in a file name.
var clipLabel = regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`)

// loadClips reads the recording's speaker clips for a request. The caller holds recMu.
func (d *Daemon) loadClips(m *recMeta) []speakerClip {
	labels := make([]string, 0, len(m.Clips))
	for l := range m.Clips {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	var out []speakerClip
	for _, l := range labels {
		if raw, err := os.ReadFile(filepath.Join(d.recordingDir(m.ID), m.Clips[l])); err == nil && len(out) < clipsMax {
			out = append(out, speakerClip{label: l, data: raw})
		}
	}
	return out
}

// AddRecordingFile receives a whole audio file for a recording in chunks. The last chunk has the host cut it into
// segments, in the background (a long file takes a while): the recording is not finished until the cut is done.
func (d *Daemon) AddRecordingFile(ctx context.Context, req *connect.Request[v1.AddRecordingFileRequest]) (*connect.Response[v1.AddRecordingFileResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m := req.Msg
	if err := checkRecordingID(m.Id); err != nil {
		return nil, err
	}
	switch {
	case len(m.Data) == 0 && !m.Last:
		return nil, invalid("the chunk is empty")
	case len(m.Data) > maxVoiceAudio:
		return nil, invalid("a chunk is at most 10 MB: send the file in smaller chunks")
	case m.Offset < 0:
		return nil, invalid("a chunk's offset is not negative")
	case m.Offset+int64(len(m.Data)) > importMax:
		return nil, invalid("an audio file is at most 2 GB")
	}
	track := m.Track
	if track == v1.RecordingTrack_RECORDING_TRACK_UNSPECIFIED {
		track = v1.RecordingTrack_RECORDING_TRACK_MIXED
	}
	ext := strings.ToLower(fileExt(m.Name))
	if _, ok := audioExt[ext]; !ok {
		ext = ".bin" // ffmpeg reads the container by itself; without it the file is refused at the end
	}
	out := &v1.AddRecordingFileResponse{}
	cut := false
	if _, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddRecordingFileProcedure, out, func(*store.Tx) error {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		rec, err := d.recLoad(m.Id)
		if err != nil {
			return err
		}
		if err := recordingOwn(ctx, rec); err != nil {
			return err
		}
		if rec.Finished || rec.Cutting {
			return failedPrecondition("this recording is finished or still cutting a file: start another")
		}
		known := false
		for _, t := range rec.Tracks {
			known = known || t == int32(track)
		}
		if !known {
			return invalid("this recording has no %s track: start it with that track", strings.ToLower(strings.TrimPrefix(track.String(), "RECORDING_TRACK_")))
		}
		key := fmt.Sprint(int32(track))
		if rec.Imports == nil {
			rec.Imports = map[string]*recImport{}
		}
		imp := rec.Imports[key]
		if imp == nil {
			imp = &recImport{Name: m.Name, File: "import-" + key + ext}
			rec.Imports[key] = imp
		}
		path := filepath.Join(d.recordingDir(rec.ID), imp.File)
		if m.Offset > imp.Size {
			return failedPrecondition("the host has %d bytes of this file, not %d: send from offset %d", imp.Size, m.Offset, imp.Size)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := f.Truncate(m.Offset); err != nil { // a chunk sent again replaces what follows its offset
			return err
		}
		if _, err := f.WriteAt(m.Data, m.Offset); err != nil {
			return err
		}
		imp.Size = m.Offset + int64(len(m.Data))
		out.Received = imp.Size
		if m.Last {
			if imp.Size == 0 {
				return invalid("the file is empty")
			}
			if _, ok := d.ffmpegPath(); !ok && imp.Size > maxVoiceAudio {
				_ = os.Remove(path)
				delete(rec.Imports, key)
				_ = d.recSave(rec)
				return failedPrecondition("this file is %d MB and needs ffmpeg on this host to cut it into parts: install ffmpeg here, or import a file under 10 MB", (imp.Size+(1<<20)-1)>>20)
			}
			rec.Cutting, cut = true, true
		}
		if err := d.recSave(rec); err != nil {
			return err
		}
		out.Recording = recView(rec)
		return nil
	}); err != nil {
		return nil, err
	}
	if cut {
		id, tr := m.Id, int32(track)
		if !d.goBG(func() {
			bg, stop := d.stopCtx()
			defer stop()
			d.recordingCut(bg, id, tr)
		}) {
			d.recMu.Lock()
			if rec, err := d.recLoad(id); err == nil {
				rec.Cutting = false
				_ = d.recSave(rec)
			}
			d.recMu.Unlock()
		}
	}
	return connect.NewResponse(out), nil
}

// recordingCut turns a received file into segment files and records them, then has them transcribed. With ffmpeg it
// cuts ten-minute Opus parts (MP3 where the build has no Opus encoder); without it the file is the one segment.
func (d *Daemon) recordingCut(ctx context.Context, id string, track int32) {
	key := fmt.Sprint(track)
	d.recMu.Lock()
	rec, err := d.recLoad(id)
	var imp recImport
	if err == nil && rec.Imports[key] != nil {
		imp = *rec.Imports[key]
	}
	d.recMu.Unlock()
	if err != nil || imp.File == "" {
		return
	}
	dir := d.recordingDir(id)
	src := filepath.Join(dir, imp.File)
	var parts []string
	var cutErr error
	if _, ok := d.ffmpegPath(); ok {
		parts, cutErr = d.cutParts(ctx, id, src)
	} else {
		ext := strings.ToLower(filepath.Ext(imp.File))
		if _, known := audioExt[ext]; !known {
			cutErr = fmt.Errorf("%s is not a format the transcription service reads, and this host has no ffmpeg to convert it: install ffmpeg here", imp.Name)
		} else {
			part := fmt.Sprintf("seg-%s-%d-%s%s", key, 0, ids.New("", 4), ext)
			if err := os.Rename(src, filepath.Join(dir, part)); err != nil {
				cutErr = err
			} else {
				parts = []string{part}
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	d.recMu.Lock()
	cur, lerr := d.recLoad(id)
	if lerr != nil {
		d.recMu.Unlock()
		for _, p := range parts {
			_ = os.Remove(filepath.Join(dir, p))
		}
		return
	}
	cur.Cutting = false
	delete(cur.Imports, key)
	_ = os.Remove(src)
	if cutErr != nil {
		cur.Err = "cutting the audio file failed: " + errText(cutErr)
		d.log.Warn("recording: cutting an imported file", "recording", id, "err", cutErr)
	}
	for i, p := range parts {
		k := segKey(track, int32(i))
		cur.Segs[k] = &recSeg{Track: track, Index: int32(i), StartMs: int64(i) * segmentSeconds * 1000, Name: p, Audio: p}
	}
	_ = d.recSave(cur)
	d.recMu.Unlock()
	d.recordingKick(id)
}

// cutParts runs ffmpeg over the file into parts of segmentSeconds, mono 16 kHz, small enough to send, and returns their
// names in order, moved into the recording's folder under the segment naming.
func (d *Daemon) cutParts(ctx context.Context, id, src string) ([]string, error) {
	dir := d.recordingDir(id)
	tmp, err := os.MkdirTemp(dir, "cut-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	try := func(ext string, codec ...string) error {
		args := []string{"-i", src, "-vn", "-ac", "1", "-ar", "16000"}
		args = append(args, codec...)
		args = append(args, "-f", "segment", "-segment_time", fmt.Sprint(segmentSeconds), "-reset_timestamps", "1", filepath.Join(tmp, "part-%04d"+ext))
		return d.ffmpeg(ctx, args...)
	}
	ext := ".ogg"
	if err := try(ext, "-c:a", "libopus", "-b:a", "24k"); err != nil {
		matches, _ := filepath.Glob(filepath.Join(tmp, "part-*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		ext = ".mp3"
		if err2 := try(ext, "-c:a", "libmp3lame", "-b:a", "48k"); err2 != nil {
			return nil, err // the first error: the usual cause (an unreadable file) shows in both
		}
	}
	matches, _ := filepath.Glob(filepath.Join(tmp, "part-*"+ext))
	sort.Strings(matches)
	if len(matches) == 0 {
		return nil, errors.New("ffmpeg found no audio in the file")
	}
	var parts []string
	for i, m := range matches {
		if fi, err := os.Stat(m); err != nil || fi.Size() > maxVoiceAudio {
			return nil, errors.New("a part of the file is over 10 MB")
		}
		name := fmt.Sprintf("seg-cut-%d-%s%s", i, ids.New("", 4), ext)
		if err := os.Rename(m, filepath.Join(dir, name)); err != nil {
			return nil, err
		}
		parts = append(parts, name)
	}
	return parts, nil
}

// recordingCutResume starts again the cut a restart interrupted: the received file is still in the folder (it goes only
// once its segments are recorded), so the cut runs again from it and the recording is not left "still cutting" for good.
func (d *Daemon) recordingCutResume(id string) {
	d.recMu.Lock()
	rec, err := d.recLoad(id)
	var tracks []int32
	if err == nil && rec.Cutting {
		for k := range rec.Imports {
			var t int32
			if _, err := fmt.Sscan(k, &t); err == nil {
				tracks = append(tracks, t)
			}
		}
	}
	d.recMu.Unlock()
	if len(tracks) == 0 {
		return
	}
	if leftovers, _ := filepath.Glob(filepath.Join(d.recordingDir(id), "cut-*")); len(leftovers) > 0 {
		for _, l := range leftovers {
			_ = os.RemoveAll(l)
		}
	}
	for _, t := range tracks {
		d.goBG(func() {
			bg, stop := d.stopCtx()
			defer stop()
			d.recordingCut(bg, id, t)
		})
	}
}

var transcriptLineRE = regexp.MustCompile(`^\[(\d\d:\d\d:\d\d)\] ([^:\n]+): `)

// NameRecordingSpeakers replaces speaker labels in an opened recording's transcript with names (the file is the run's
// own copy: the agent reads it, so a later read has the names). A label that is not in the transcript is refused.
func (d *Daemon) NameRecordingSpeakers(ctx context.Context, req *connect.Request[v1.NameRecordingSpeakersRequest]) (*connect.Response[v1.NameRecordingSpeakersResponse], error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	if actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && actor.RunId != m.RunId {
		return nil, denied("an agent names the speakers of the recording of its own run only")
	}
	if len(m.Names) == 0 {
		return nil, invalid("give at least one label and its name (`--names 'Speaker A=Ana'`)")
	}
	if _, err := d.store.Read(ctx).GetRun(m.RunId); err != nil { // also keeps a path out of the run id
		return nil, notFound("no run %q", m.RunId)
	}
	found, _ := filepath.Glob(filepath.Join(d.paths.RunDir(m.RunId), "recordings", "*", "transcript.md"))
	if len(found) == 0 {
		return nil, notFound("run %s has no recording", m.RunId)
	}
	path := found[0]
	out := &v1.NameRecordingSpeakersResponse{Path: path}
	if _, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceNameRecordingSpeakersProcedure, out, func(*store.Tx) error {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		names := map[string]string{}
		for label, name := range m.Names {
			label, name = strings.TrimSpace(label), strings.TrimSpace(name)
			if label == "" || name == "" || len([]rune(name)) > 40 || strings.ContainsAny(name, "\n\r:[]") {
				return invalid("a name is 1 to 40 characters with no colon, bracket or line break (got %q for %q)", name, label)
			}
			names[label] = name
		}
		lines := strings.Split(string(raw), "\n")
		used := map[string]bool{}
		inHead := false
		spIdx := -1
		var seen []string
		for i, l := range lines {
			switch {
			case i == 0 && l == "---":
				inHead = true
			case inHead && l == "---":
				inHead = false
			case inHead && strings.HasPrefix(l, "speakers: ["):
				spIdx = i // rewritten below, once every line is read
			default:
				if mm := transcriptLineRE.FindStringSubmatch(l); !inHead && mm != nil {
					who := mm[2]
					if name, ok := names[who]; ok {
						used[who] = true
						who = name
						lines[i] = "[" + mm[1] + "] " + name + l[len(mm[0])-2:]
					}
					if !contains(seen, who) {
						seen = append(seen, who)
					}
				}
			}
		}
		for label := range names {
			if !used[label] {
				return invalid("the transcript has no speaker %q (its speakers: %s)", label, d.transcriptSpeakers(string(raw)))
			}
		}
		if spIdx >= 0 {
			lines[spIdx] = "speakers: [" + strings.Join(seen, ", ") + "]"
		}
		out.Speakers = seen
		return fsutil.WriteAtomic(path, []byte(strings.Join(lines, "\n")), 0o600)
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// transcriptSpeakers lists the labels a transcript's lines use, for a refusal's message.
func (d *Daemon) transcriptSpeakers(md string) string {
	var seen []string
	for _, l := range strings.Split(md, "\n") {
		if mm := transcriptLineRE.FindStringSubmatch(l); mm != nil && !contains(seen, mm[2]) {
			seen = append(seen, mm[2])
		}
	}
	return strings.Join(seen, ", ")
}
