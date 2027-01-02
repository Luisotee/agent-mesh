package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
)

// Recordings: a long capture (a meeting, an interview, a note) the client sends in segments as it goes. Each segment
// is transcribed as it arrives and its audio deleted at once, so audio lives for minutes, never for the whole
// meeting. When the client finishes it, the host merges the segments into one transcript, picks the project the
// recording is about (recording_pick.go) and opens a plain agent there that interprets it.
//
// The state is a folder per recording, no database: <state>/recordings/<id>/meta.json, with the audio of a segment
// not yet transcribed beside it. A finished recording's folder is deleted once its transcript is in the run's own
// folder (runs/<run>/recordings/<id>/transcript.md, removed with the run).

var recordingID = regexp.MustCompile(`^r[a-z0-9]{6,20}$`)

const (
	recordingRetries = 3
	// noSpeechProb is the chance above which a timed stretch counts as silence: a service often "hears" a phrase of
	// its own ("Thank you.") on a track with nobody talking.
	noSpeechProb = 0.6
	// speakerGap joins two lines of one speaker that follow each other within this many seconds.
	speakerGap = 6.0
)

// recSeg is one segment of one track.
type recSeg struct {
	Track    int32   `json:"track"`
	Index    int32   `json:"index"`
	StartMs  int64   `json:"start_ms"`
	Name     string  `json:"name"`
	Audio    string  `json:"audio,omitempty"` // the file in the recording's folder, until it is transcribed
	Done     bool    `json:"done,omitempty"`
	Failed   bool    `json:"failed,omitempty"`
	Attempts int     `json:"attempts,omitempty"`
	Err      string  `json:"err,omitempty"`
	Spoken   *spoken `json:"spoken,omitempty"`
	// Retried is set when Finish asked for this failed segment again; a service that refuses it again makes it a gap
	// (Gap) in the transcript, not a recording that can never be finished.
	Retried bool `json:"retried,omitempty"`
	Gap     bool `json:"gap,omitempty"`
	// Linked: this segment's speaker labels continue the ones before it (known-speaker clips were sent), so `Speaker A`
	// here is `Speaker A` there. Without it a label is only this segment's (buildTranscript numbers it).
	Linked bool `json:"linked,omitempty"`
}

// recImport is a whole audio file being received for a track, in chunks.
type recImport struct {
	Name string `json:"name"`
	File string `json:"file"`
	Size int64  `json:"size"`
}

type recMeta struct {
	ID        string             `json:"id"`
	Title     string             `json:"title"`
	Tracks    []int32            `json:"tracks"`
	StartedAt time.Time          `json:"started_at"`
	Finished  bool               `json:"finished"`
	Err       string             `json:"err,omitempty"`
	Segs      map[string]*recSeg `json:"segs"`
	// StartedBy is the actor id that started the recording (empty for one a pre-field host started). An agent
	// caller touches only a recording it started itself; a device any.
	StartedBy string `json:"started_by,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	OpenedIn  string `json:"opened_in,omitempty"`
	OpenedWhy string `json:"opened_why,omitempty"`
	// Opening is the run started for the agent before RunID is known to be saved: a restart that finds it stops that run
	// first, so a crash between the spawn and the save never leaves two agents on one recording.
	Opening string `json:"opening,omitempty"`
	// DiarizeNote is why the other side's speakers were not told apart (a provider that cannot, a failed request).
	DiarizeNote string `json:"diarize_note,omitempty"`
	// Clips are the speaker clips kept between segments: a label to the wav file in the recording's folder.
	Clips map[string]string `json:"clips,omitempty"`
	// Imports are the audio files being received, by track; Cutting is set while the host cuts one into segments.
	Imports map[string]*recImport `json:"imports,omitempty"`
	Cutting bool                  `json:"cutting,omitempty"`
	// Told is the failure the user was last notified of, so one failure is one notice.
	Told      string    `json:"told,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

func segKey(track, index int32) string { return fmt.Sprintf("%d-%d", track, index) }

func (d *Daemon) recordingsDir() string { return filepath.Join(d.paths.Dir, "recordings") }

func (d *Daemon) recordingDir(id string) string { return filepath.Join(d.recordingsDir(), id) }

// isRecordingsFolder says whether a path is the scratch repo recordings opened in before General, when no project fit.
func (d *Daemon) isRecordingsFolder(p string) bool {
	return sameDir(p, filepath.Join(d.paths.Dir, "recordings-project"))
}

// isScratchFolder says whether a path is a folder of the daemon's own, never a project of the user's: General's, a super
// project's, or the one recordings opened in before General.
func (d *Daemon) isScratchFolder(p string) bool {
	return d.isGeneral(p) || d.isGroupFolder(p) || d.isRecordingsFolder(p)
}

// recordingOwn refuses an agent caller touching a recording it did not start: a device may touch any, an
// agent only its own (a recording started before StartedBy existed has no starter, so only a device touches it).
func recordingOwn(ctx context.Context, m *recMeta) error {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) {
		return nil
	}
	if m.StartedBy != "" && m.StartedBy == a.Id {
		return nil
	}
	return denied("an agent touches only a recording it started itself: bring the user to the recording in the app instead")
}

func checkRecordingID(id string) error {
	if !recordingID.MatchString(id) {
		return invalid("%q is not a recording's id (`mesh recordings`)", id)
	}
	return nil
}

// recLoad reads a recording's meta. The caller holds recMu.
func (d *Daemon) recLoad(id string) (*recMeta, error) {
	raw, err := os.ReadFile(filepath.Join(d.recordingDir(id), "meta.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, notFound("no recording %q (`mesh recordings`): it was finished and opened, or discarded", id)
	}
	if err != nil {
		return nil, err
	}
	m := &recMeta{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("recording %s: unreadable meta: %w", id, err)
	}
	if m.Segs == nil {
		m.Segs = map[string]*recSeg{}
	}
	return m, nil
}

// recSave writes the meta atomically. The caller holds recMu.
func (d *Daemon) recSave(m *recMeta) error {
	m.UpdatedAt = d.now()
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(filepath.Join(d.recordingDir(m.ID), "meta.json"), raw, 0o600)
}

// recView is a recording as the API shows it.
func recView(m *recMeta) *v1.Recording {
	out := &v1.Recording{Id: m.ID, Title: m.Title, StartedAt: timestamppb.New(m.StartedAt), RunId: m.RunID, AgentId: m.AgentID,
		OpenedIn: m.OpenedIn, OpenedWhy: m.OpenedWhy, Error: m.Err, UpdatedAt: timestamppb.New(m.UpdatedAt)}
	for _, t := range m.Tracks {
		out.Tracks = append(out.Tracks, v1.RecordingTrack(t))
	}
	pending := 0
	var firstErr string
	for _, s := range m.Segs {
		out.Segments++
		switch {
		case s.Done:
			out.Transcribed++
		case s.Failed:
			out.Failed++
			if firstErr == "" || s.Err < firstErr {
				firstErr = s.Err
			}
		default:
			pending++
		}
	}
	switch {
	case m.RunID != "":
		out.State = v1.RecordingState_RECORDING_STATE_DONE
	case out.Failed > 0 && pending == 0:
		out.State = v1.RecordingState_RECORDING_STATE_FAILED
		if out.Error == "" {
			out.Error = firstErr
		}
	case m.Err != "" && pending == 0 && !m.Cutting:
		out.State = v1.RecordingState_RECORDING_STATE_FAILED
	case m.Finished:
		out.State = v1.RecordingState_RECORDING_STATE_TRANSCRIBING
	default:
		out.State = v1.RecordingState_RECORDING_STATE_RECORDING
	}
	return out
}

// StartRecording makes a recording's folder.
func (d *Daemon) StartRecording(ctx context.Context, req *connect.Request[v1.StartRecordingRequest]) (*connect.Response[v1.StartRecordingResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	startedBy := ""
	if a := auth.ActorFrom(ctx); a != nil {
		startedBy = a.Id
	}
	m := &recMeta{ID: ids.New("r", 10), Title: strings.TrimSpace(req.Msg.Title), StartedAt: d.now(), StartedBy: startedBy, Segs: map[string]*recSeg{}}
	if len([]rune(m.Title)) > 120 {
		return nil, invalid("the title is at most 120 characters")
	}
	for _, t := range req.Msg.Tracks {
		if t == v1.RecordingTrack_RECORDING_TRACK_UNSPECIFIED {
			return nil, invalid("a track is mic, system or mixed")
		}
		m.Tracks = append(m.Tracks, int32(t))
	}
	if len(m.Tracks) == 0 {
		m.Tracks = []int32{int32(v1.RecordingTrack_RECORDING_TRACK_MIC)}
	}
	out := &v1.StartRecordingResponse{}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceStartRecordingProcedure, out, func(*store.Tx) error {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		if err := os.MkdirAll(d.recordingDir(m.ID), 0o700); err != nil {
			return err
		}
		out.Recording = recView(m)
		return d.recSave(m)
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// AddRecordingSegment stores a segment's audio and has it transcribed. A segment sent again replaces the one with its
// number (a client's retry after a lost answer).
func (d *Daemon) AddRecordingSegment(ctx context.Context, req *connect.Request[v1.AddRecordingSegmentRequest]) (*connect.Response[v1.AddRecordingSegmentResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m := req.Msg
	if err := checkRecordingID(m.Id); err != nil {
		return nil, err
	}
	switch {
	case len(m.Data) == 0:
		return nil, invalid("the segment is empty")
	case len(m.Data) > maxVoiceAudio:
		return nil, invalid("a segment is at most 10 MB: cut the recording into shorter segments")
	case m.Index < 0 || m.StartMs < 0:
		return nil, invalid("a segment's index and start are not negative")
	}
	ext := strings.ToLower(fileExt(m.Name))
	if _, ok := audioExt[ext]; !ok {
		ext = ".webm"
	}
	out := &v1.AddRecordingSegmentResponse{}
	if _, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddRecordingSegmentProcedure, out, func(*store.Tx) error {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		rec, err := d.recLoad(m.Id)
		if err != nil {
			return err
		}
		if err := recordingOwn(ctx, rec); err != nil {
			return err
		}
		if rec.Finished {
			return connect.NewError(connect.CodeFailedPrecondition, errors.New("this recording is finished: start another"))
		}
		known := false
		for _, t := range rec.Tracks {
			known = known || t == int32(m.Track)
		}
		if !known {
			return invalid("this recording has no %s track", strings.ToLower(strings.TrimPrefix(m.Track.String(), "RECORDING_TRACK_")))
		}
		key := segKey(int32(m.Track), m.Index)
		if old := rec.Segs[key]; old != nil && old.Audio != "" {
			_ = os.Remove(filepath.Join(d.recordingDir(rec.ID), old.Audio))
		}
		file := fmt.Sprintf("seg-%s-%s%s", key, ids.New("", 4), ext) // a name of its own per upload: a replacement is seen by it
		if err := fsutil.WriteAtomic(filepath.Join(d.recordingDir(rec.ID), file), m.Data, 0o600); err != nil {
			return err
		}
		rec.Segs[key] = &recSeg{Track: int32(m.Track), Index: m.Index, StartMs: m.StartMs, Name: file, Audio: file}
		if err := d.recSave(rec); err != nil {
			return err
		}
		out.Recording = recView(rec)
		return nil
	}); err != nil {
		return nil, err
	}
	d.recordingKick(m.Id)
	return connect.NewResponse(out), nil
}

// FinishRecording ends the capture. Segments that failed are tried again, and once every one is transcribed the host
// merges the transcript and opens the agent.
func (d *Daemon) FinishRecording(ctx context.Context, req *connect.Request[v1.FinishRecordingRequest]) (*connect.Response[v1.FinishRecordingResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	if err := checkRecordingID(req.Msg.Id); err != nil {
		return nil, err
	}
	out := &v1.FinishRecordingResponse{}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceFinishRecordingProcedure, out, func(*store.Tx) error {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		rec, err := d.recLoad(req.Msg.Id)
		if err != nil {
			return err
		}
		if err := recordingOwn(ctx, rec); err != nil {
			return err
		}
		if rec.Cutting {
			return failedPrecondition("the host is still cutting the audio file into parts: finish again in a moment")
		}
		if rec.Err != "" && len(rec.Segs) == 0 && !rec.Finished {
			// A file that could not be cut has no segments to retry: finishing would only hide why behind "no speech".
			return failedPrecondition("%s: discard this recording and import the file again (or a copy in another format)", rec.Err)
		}
		rec.Finished, rec.Err, rec.Told = true, "", ""
		for _, s := range rec.Segs {
			if s.Failed && s.Audio != "" {
				s.Failed, s.Attempts, s.Err, s.Retried = false, 0, "", true
			}
		}
		if err := d.recSave(rec); err != nil {
			return err
		}
		out.Recording = recView(rec)
		return nil
	}); err != nil {
		return nil, err
	}
	d.recordingKick(req.Msg.Id)
	return connect.NewResponse(out), nil
}

// DiscardRecording deletes a recording and everything kept of it.
func (d *Daemon) DiscardRecording(ctx context.Context, req *connect.Request[v1.DiscardRecordingRequest]) (*connect.Response[v1.DiscardRecordingResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	if err := checkRecordingID(req.Msg.Id); err != nil {
		return nil, err
	}
	out := &v1.DiscardRecordingResponse{}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceDiscardRecordingProcedure, out, func(*store.Tx) error {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		rec, err := d.recLoad(req.Msg.Id)
		if err != nil {
			return err
		}
		if err := recordingOwn(ctx, rec); err != nil {
			return err
		}
		return os.RemoveAll(d.recordingDir(req.Msg.Id))
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// ListRecordings lists the recordings that are not yet an agent's run, newest first.
func (d *Daemon) ListRecordings(ctx context.Context, req *connect.Request[v1.ListRecordingsRequest]) (*connect.Response[v1.ListRecordingsResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	if req.Msg.Opened {
		return d.openedRecordings(ctx, req.Msg.RunId)
	}
	d.recordingsSweep()
	d.recMu.Lock()
	defer d.recMu.Unlock()
	entries, err := os.ReadDir(d.recordingsDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var all []*recMeta
	for _, e := range entries {
		if !e.IsDir() || !recordingID.MatchString(e.Name()) {
			continue
		}
		if m, err := d.recLoad(e.Name()); err == nil {
			all = append(all, m)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].StartedAt.After(all[j].StartedAt) })
	out := &v1.ListRecordingsResponse{}
	for _, m := range all {
		if recordingOwn(ctx, m) != nil {
			continue // an agent lists only recordings it started itself
		}
		out.Recordings = append(out.Recordings, recView(m))
	}
	return connect.NewResponse(out), nil
}

// openedRecordings lists the finished recordings: their own folder is gone, and what is left of each is its run and the
// transcript in the run's folder. With runID, that run's alone, with the transcript.
func (d *Daemon) openedRecordings(ctx context.Context, runID string) (*connect.Response[v1.ListRecordingsResponse], error) {
	out := &v1.ListRecordingsResponse{}
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) {
		return connect.NewResponse(out), nil
	}
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if runID != "" && run.Id != runID {
			continue
		}
		found, _ := filepath.Glob(filepath.Join(d.paths.RunDir(run.Id), "recordings", "*", "transcript.md"))
		if len(found) == 0 {
			continue
		}
		rec := &v1.Recording{Id: filepath.Base(filepath.Dir(found[0])), Title: run.Title, State: v1.RecordingState_RECORDING_STATE_DONE, StartedAt: run.CreatedAt, RunId: run.Id,
			OpenedIn: d.recordingOpenedIn(r, run.Id)}
		if agents, err := r.ListAgents(run.Id); err == nil && len(agents) > 0 {
			rec.AgentId = agents[0].Id
		}
		if runID != "" {
			// The host writes it as a plain file: a link would name one outside the run.
			if at, err := os.Lstat(found[0]); err != nil || !at.Mode().IsRegular() {
				return nil, failedPrecondition("the transcript of this recording is not a plain file")
			}
			text, err := os.ReadFile(found[0])
			if err != nil {
				return nil, err
			}
			rec.Transcript = string(text)
		}
		out.Recordings = append(out.Recordings, rec)
	}
	sort.Slice(out.Recordings, func(i, j int) bool {
		return out.Recordings[i].StartedAt.AsTime().After(out.Recordings[j].StartedAt.AsTime())
	})
	return connect.NewResponse(out), nil
}

// recordingsResume picks up the recordings a restart left half way: segments not yet transcribed, and finished
// recordings whose agent was not opened.
func (d *Daemon) recordingsResume(ctx context.Context) {
	d.recordingsSweep()
	entries, err := os.ReadDir(d.recordingsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && recordingID.MatchString(e.Name()) {
			d.recordingCutResume(e.Name())
			d.recordingKick(e.Name())
		}
	}
}

// recordingExpiry is how long a recording nobody touched is kept: it holds the user's private words (and the audio of a
// segment that failed), so one never finished or discarded goes after this, not "until the user remembers".
const recordingExpiry = 14 * 24 * time.Hour

// recordingsSweep deletes the recordings left untouched for recordingExpiry.
func (d *Daemon) recordingsSweep() {
	d.recMu.Lock()
	defer d.recMu.Unlock()
	entries, err := os.ReadDir(d.recordingsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !recordingID.MatchString(e.Name()) {
			continue
		}
		info, err := os.Stat(filepath.Join(d.recordingDir(e.Name()), "meta.json"))
		if err == nil && d.now().Sub(info.ModTime()) < recordingExpiry {
			continue
		}
		if err == nil || errors.Is(err, os.ErrNotExist) { // a folder with no meta is a cut-off start: nothing to keep
			d.log.Info("recording: expired", "recording", e.Name())
			_ = os.RemoveAll(d.recordingDir(e.Name()))
		}
	}
}

// recordingKick has a recording's pending segments transcribed, and its agent opened once it is finished and every
// segment is. One worker per recording at a time; a kick while it works makes it look again.
func (d *Daemon) recordingKick(id string) {
	if _, busy := d.recBusy.LoadOrStore(id, true); busy {
		d.recAgain.Store(id, true)
		return
	}
	if !d.goBG(func() {
		for {
			d.recordingWork(id)
			if _, again := d.recAgain.LoadAndDelete(id); !again {
				break
			}
		}
		d.recBusy.Delete(id)
		if _, again := d.recAgain.LoadAndDelete(id); again {
			d.recordingKick(id) // a kick came between the last look and the release
		}
	}) {
		d.recBusy.Delete(id)
	}
}

// recordingWork transcribes what is pending, then completes a finished recording.
func (d *Daemon) recordingWork(id string) {
	ctx, stop := d.stopCtx()
	defer stop()
	for ctx.Err() == nil {
		d.recMu.Lock()
		m, err := d.recLoad(id)
		var seg *recSeg
		if err == nil {
			// In order of track then index (numerically: a diarized track carries its speakers' clips from one segment to the next).
			order := make([]*recSeg, 0, len(m.Segs))
			for _, s := range m.Segs {
				order = append(order, s)
			}
			sort.Slice(order, func(i, j int) bool {
				if order[i].Track != order[j].Track {
					return order[i].Track < order[j].Track
				}
				return order[i].Index < order[j].Index
			})
			for _, s := range order {
				if !s.Done && !s.Failed && s.Audio != "" {
					seg = &recSeg{}
					*seg = *s
					break
				}
			}
		}
		d.recMu.Unlock()
		if err != nil {
			return // discarded, or opened
		}
		if seg == nil {
			break
		}
		d.recordingSegment(ctx, id, seg)
	}
	if ctx.Err() == nil {
		d.recordingTellFailure(ctx, id)
		d.recordingComplete(ctx, id)
	}
}

// recordingTellFailure tells the user, once, that a recording's segment could not be transcribed (the reason in the
// notice's brief text, in full in the recording's `error` and in the apps' Record list, where Retry is).
func (d *Daemon) recordingTellFailure(ctx context.Context, id string) {
	d.recMu.Lock()
	m, err := d.recLoad(id)
	if err != nil || m.RunID != "" {
		d.recMu.Unlock()
		return
	}
	v := recView(m)
	if v.State != v1.RecordingState_RECORDING_STATE_FAILED || v.Error == "" || m.Told == v.Error {
		d.recMu.Unlock()
		return
	}
	m.Told = v.Error
	_ = d.recSave(m)
	title := m.Title
	d.recMu.Unlock()
	d.tellRecording(ctx, id, "", "", say.Say("Recording failed"), recordingLabel(title)+": "+v.Error)
}

func recordingLabel(title string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return "a recording"
}

// tellRecording stores and pushes a notice about a recording: it needs the user (retry it, or look where it opened).
func (d *Daemon) tellRecording(ctx context.Context, recID, runID, agentID, title, body string) {
	if d.push == nil {
		return
	}
	tab := ""
	if agentID != "" {
		tab = notice.TabChat
	}
	d.push.announce(ctx, &v1.Event{RunId: runID, AgentId: agentID, Time: tsOf(d.now())}, &notice.Notice{
		Kind: notice.Error, Title: title, Body: notice.Brief(body), AgentID: agentID, Tab: tab, ForUser: true, Tag: "recording:" + recID + ":" + title})
}

// recordingSegment transcribes one segment with retries, then records the result.
func (d *Daemon) recordingSegment(ctx context.Context, id string, seg *recSeg) {
	path := filepath.Join(d.recordingDir(id), seg.Audio)
	data, err := os.ReadFile(path)
	var res *spoken
	opts := transcribeOpts{waitMax: transcribeRecordWait}
	if seg.Track != int32(v1.RecordingTrack_RECORDING_TRACK_MIC) {
		// The other side of a call (or a mixed track) may be several people: ask for them apart, with a clip of each
		// speaker heard so far so a label stays the same from one segment to the next.
		opts.diarize = true
		d.recMu.Lock()
		if m, lerr := d.recLoad(id); lerr == nil {
			opts.clips = d.loadClips(m)
		}
		d.recMu.Unlock()
	}
	var newClips map[string]string
	if err == nil {
		for try := 1; try <= recordingRetries; try++ {
			res, err = d.transcribe(ctx, seg.Name, data, opts)
			if err == nil || ctx.Err() != nil {
				break
			}
			var limited *limitedByService
			if errors.As(err, &limited) {
				// Every service was at a limit and the wait budget was spent: retrying now would only hit it again.
				break
			}
			var ce *connect.Error
			if errors.As(err, &ce) && ce.Code() != connect.CodeUnavailable {
				// A fault only the user can fix (a key, a setting): no retry would change it. A tiny trailing
				// segment the service itself refuses (HTTP 400 or 422) is silence, not a failure; a bad setting is.
				var refused *refusedByService
				if errors.As(err, &refused) && len(data) < 16<<10 {
					res, err = &spoken{}, nil
				}
				break
			}
			if try < recordingRetries {
				select {
				case <-ctx.Done():
				case <-time.After(time.Duration(try*try) * 3 * time.Second):
				}
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err == nil && opts.diarize && res != nil && len(opts.clips) < clipsMax {
		have := map[string]string{}
		for _, c := range opts.clips {
			have[c.label] = ""
		}
		newClips = d.extractClips(ctx, id, path, res, have) // before the audio is deleted below
	}
	d.recMu.Lock()
	defer d.recMu.Unlock()
	m, lerr := d.recLoad(id)
	if lerr != nil {
		return
	}
	cur := m.Segs[segKey(seg.Track, seg.Index)]
	if cur == nil || cur.Audio != seg.Audio || cur.StartMs != seg.StartMs {
		return // replaced while it was sent
	}
	var refusedAgain *refusedByService
	if err != nil && cur.Retried && errors.As(err, &refusedAgain) {
		// The service refuses this audio for good (a corrupt segment): the other segments must not be lost with it.
		cur.Gap, cur.Done, cur.Failed, cur.Err, cur.Audio = true, true, false, errText(err), ""
		_ = os.Remove(path)
		d.log.Warn("recording: segment left as a gap", "recording", id, "segment", segKey(seg.Track, seg.Index), "err", err)
	} else if err != nil {
		cur.Attempts += recordingRetries
		cur.Failed, cur.Err = true, errText(err)
		d.log.Warn("recording: segment not transcribed", "recording", id, "segment", segKey(seg.Track, seg.Index), "err", err)
	} else {
		cur.Done, cur.Spoken, cur.Audio = true, res, ""
		_ = os.Remove(path)
		if opts.diarize {
			cur.Linked = len(opts.clips) > 0 || len(newClips) > 0
			if res.Note != "" && m.DiarizeNote == "" {
				m.DiarizeNote = res.Note
			}
			if m.Clips == nil && len(newClips) > 0 {
				m.Clips = map[string]string{}
			}
			for l, f := range newClips {
				m.Clips[l] = f
			}
		}
	}
	_ = d.recSave(m)
}

func errText(err error) string {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Message()
	}
	return err.Error()
}

// transcriptLine is one speaker's words, from second at (since the recording began).
type transcriptLine struct {
	at, end float64
	who     string // empty for a gap
	text    string
}

func speakerOf(track int32) string {
	switch v1.RecordingTrack(track) {
	case v1.RecordingTrack_RECORDING_TRACK_MIC:
		return "Me"
	case v1.RecordingTrack_RECORDING_TRACK_SYSTEM:
		return "Them"
	}
	return "Speaker"
}

// buildTranscript merges the segments into Markdown: a header, then one line per stretch of speech, in time order,
// as `[hh:mm:ss] Me: …`. The speakers are free-text labels, so a later diarization can write `Them 1` or a name.
func buildTranscript(m *recMeta) (md string, lines, gaps int) {
	var all []transcriptLine
	diarized := map[int32][]string{} // the labels a diarized track's lines use
	perSegment := false
	lang := ""
	var dur float64 // from the segments themselves: finishing late (a recording left over and finished days later) must not stretch it
	for _, s := range m.Segs {
		base := float64(s.StartMs) / 1000
		if base > dur {
			dur = base
		}
		if s.Gap {
			gaps++
			all = append(all, transcriptLine{at: base, end: base, text: fmt.Sprintf("(%s part %d could not be transcribed: %s)", strings.ToLower(speakerOf(s.Track)), s.Index+1, foldText(s.Err, 100))})
			continue
		}
		if s.Spoken == nil {
			continue
		}
		if lang == "" {
			lang = s.Spoken.Language
		}
		for _, sp := range s.Spoken.Segments {
			if t := base + sp.End; t > dur {
				dur = t
			}
			text := strings.TrimSpace(sp.Text)
			if text == "" || sp.NoSpeechProb > noSpeechProb {
				continue
			}
			who := speakerOf(s.Track)
			if sp.Speaker != "" {
				who = diarizedLabel(m, s, sp.Speaker)
				diarized[s.Track] = appendUnique(diarized[s.Track], who)
				if !s.Linked && trackSegments(m, s.Track) > 1 {
					perSegment = true
				}
			}
			all = append(all, transcriptLine{at: base + sp.Start, end: base + sp.End, who: who, text: text})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at < all[j].at })
	var merged []transcriptLine
	for _, l := range all {
		if n := len(merged); n > 0 && l.who != "" && merged[n-1].who == l.who && l.at-merged[n-1].end <= speakerGap {
			merged[n-1].text += " " + l.text
			merged[n-1].end = l.end
			continue
		}
		merged = append(merged, l)
	}
	var b strings.Builder
	speakers := []string{}
	for _, t := range m.Tracks {
		if labels := diarized[t]; len(labels) > 0 {
			sort.Strings(labels)
			for _, w := range labels {
				speakers = appendUnique(speakers, w)
			}
		} else if w := speakerOf(t); !contains(speakers, w) {
			speakers = append(speakers, w)
		}
	}
	tracks := []string{}
	for _, t := range m.Tracks {
		tracks = append(tracks, strings.ToLower(strings.TrimPrefix(v1.RecordingTrack(t).String(), "RECORDING_TRACK_")))
	}
	fmt.Fprintf(&b, "---\nrecording: %s\ntitle: %s\ndate: %s\nduration: %s\ntracks: [%s]\nspeakers: [%s]\n", m.ID, yamlString(m.Title),
		m.StartedAt.Format(time.RFC3339), clock(dur), strings.Join(tracks, ", "), strings.Join(speakers, ", "))
	if lang != "" {
		fmt.Fprintf(&b, "language: %s\n", lang)
	}
	switch {
	case perSegment:
		b.WriteString("diarization: per segment (a label's number before its letter is the ten-minute part it is from: the same letter in two parts is not known to be the same person)\n")
	case len(diarized) > 0:
		b.WriteString("diarization: on\n")
	case m.DiarizeNote != "":
		fmt.Fprintf(&b, "diarization: %s\n", yamlString(m.DiarizeNote))
	}
	b.WriteString("---\n\n")
	for _, l := range merged {
		if l.who == "" {
			fmt.Fprintf(&b, "[%s] %s\n", clock(l.at), l.text)
			continue
		}
		fmt.Fprintf(&b, "[%s] %s: %s\n", clock(l.at), l.who, l.text)
		lines++
	}
	return b.String(), lines, gaps
}

// diarizedLabel is a service's speaker label as the transcript writes it: `Speaker A`, and where the labels are only
// the segment's own (no clips linked them) `Speaker 2A`, the ten-minute part before the letter.
func diarizedLabel(m *recMeta, s *recSeg, label string) string {
	label = strings.TrimSpace(label)
	if strings.HasPrefix(strings.ToLower(label), "speaker") {
		return label
	}
	if s.Linked || trackSegments(m, s.Track) <= 1 {
		return "Speaker " + label
	}
	return fmt.Sprintf("Speaker %d%s", s.Index+1, label)
}

func trackSegments(m *recMeta, track int32) int {
	n := 0
	for _, s := range m.Segs {
		if s.Track == track {
			n++
		}
	}
	return n
}

func appendUnique(l []string, s string) []string {
	if contains(l, s) {
		return l
	}
	return append(l, s)
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func yamlString(s string) string {
	if s == "" {
		return `""`
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func clock(sec float64) string {
	n := int(sec)
	if n < 0 {
		n = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d", n/3600, n%3600/60, n%60)
}

// recordingComplete opens the agent once the recording is finished and every segment is transcribed.
func (d *Daemon) recordingComplete(ctx context.Context, id string) {
	d.recMu.Lock()
	m, err := d.recLoad(id)
	d.recMu.Unlock()
	if err != nil || !m.Finished {
		return
	}
	if m.RunID != "" { // opened before a restart cut the cleanup short
		d.recMu.Lock()
		_ = os.RemoveAll(d.recordingDir(id))
		d.recMu.Unlock()
		return
	}
	if m.Opening != "" {
		// A restart cut an opening off between the run's start and the note of its id: that agent may be half made, so
		// it is stopped (with its copy of the transcript) and this opens a fresh one, never two.
		d.discardOpening(recordingActor(ctx), m.Opening, id)
		d.recMu.Lock()
		if cur, err := d.recLoad(id); err == nil {
			cur.Opening = ""
			_ = d.recSave(cur)
		}
		d.recMu.Unlock()
	}
	for _, s := range m.Segs {
		if !s.Done {
			return // a failed one waits for Retry (FinishRecording)
		}
	}
	md, lines, gaps := buildTranscript(m)
	fail := func(msg string) {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		if cur, err := d.recLoad(id); err == nil {
			cur.Err, cur.Opening, cur.Told = msg, "", msg
			_ = d.recSave(cur)
		}
		d.goBG(func() {
			d.tellRecording(context.WithoutCancel(ctx), id, "", "", say.Say("Recording failed"), recordingLabel(m.Title)+": "+msg)
		})
	}
	if lines == 0 {
		fail(errNoSpeech.Error() + " (discard it, or finish it again after a segment is added)")
		return
	}
	body := md
	if i := strings.Index(md, "\n---\n\n"); i >= 0 {
		body = md[i+6:]
	}
	actx := recordingActor(ctx)
	at := d.pickPlace(actx, m.Title, body)
	// The user may have discarded the recording while the pick ran: its transcript must not open an agent then.
	if !d.recordingExists(id) {
		return
	}
	mark := func(runID string) {
		d.recMu.Lock()
		defer d.recMu.Unlock()
		if cur, err := d.recLoad(id); err == nil {
			cur.Opening = runID
			_ = d.recSave(cur)
		}
	}
	opened, err := d.openRecording(actx, at, recordingOpen{id: id, title: m.Title, started: m.StartedAt, transcript: md, tracks: m.Tracks, gaps: gaps, mark: mark})
	if err != nil {
		d.log.Warn("recording: opening the agent", "recording", id, "err", err)
		fail("opening the agent failed: " + errText(err) + " (Retry to try again)")
		return
	}
	d.recMu.Lock()
	cur, err := d.recLoad(id)
	if err != nil { // discarded while the agent was being opened: the transcript goes with it
		d.recMu.Unlock()
		d.discardOpening(actx, opened.runID, id)
		return
	}
	defer d.recMu.Unlock()
	// told first: a crash before the cleanup must not open it twice
	cur.RunID, cur.AgentID, cur.OpenedIn, cur.OpenedWhy, cur.Opening = opened.runID, opened.agentID, at.label(), at.why, ""
	_ = d.recSave(cur)
	_ = os.RemoveAll(d.recordingDir(id))
	d.log.Info("recording: opened", "recording", id, "run", opened.runID, "agent", opened.agentID, "in", at.label())
	if at.failed {
		// It opened in General because the pick could not be made, not because nothing fit: the user may want
		// to reopen it where it belongs (`ReopenRecording`), and gets the whole reason in the agent's first message.
		d.goBG(func() {
			d.tellRecording(context.WithoutCancel(ctx), id, opened.runID, opened.agentID, say.Say("Recording opened in General"), recordingLabel(m.Title)+": "+at.why)
		})
	}
}

// recordingActor is the daemon itself acting for the user's recording: a device, as the title and retire jobs are.
func recordingActor(ctx context.Context) context.Context {
	return auth.WithActor(ctx, &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "recordings", Name: "mesh"})
}

// recordingExists says whether the recording is still there (not discarded, not opened).
func (d *Daemon) recordingExists(id string) bool {
	d.recMu.Lock()
	defer d.recMu.Unlock()
	_, err := d.recLoad(id)
	return err == nil
}

// discardOpening stops a run opened for a recording that must not have one (discarded meanwhile, or cut off by a
// restart) and deletes the transcript copied into it.
func (d *Daemon) discardOpening(ctx context.Context, runID, id string) {
	if runID == "" {
		return
	}
	_, _ = d.StopRun(ctx, connect.NewRequest(&v1.StopRunRequest{RunId: runID}))
	_ = os.RemoveAll(filepath.Join(d.paths.RunDir(runID), "recordings", id))
}
