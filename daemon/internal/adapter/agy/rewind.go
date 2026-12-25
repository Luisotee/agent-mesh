package agy

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// ErrNotAPrompt says the entry named is not a user prompt step of the conversation.
var ErrNotAPrompt = errors.New("not a prompt of this conversation")

// ErrFirstPrompt says no model reply precedes the chosen prompt, so there is nothing to rewind to.
var ErrFirstPrompt = errors.New("no answered turn comes before that prompt to go back to")

// CutSession writes a copy of the agy conversation SQLite DB `<convDir>/<sessionID>.db` cut before the user step
// identified by stepIdxStr (the `<idx>` prefix of TranscriptEntry.Id) as `<convDir>/<newID>.db`, and returns that
// prompt's text. The original DB is never modified or write-locked: SQLite `VACUUM INTO` copies from a read-only
// connection (including WAL), then the copy trims `steps WHERE idx >= cutIdx`, drops `gen_metadata` rows whose
// `last_step_index >= cutIdx`, updates `trajectory_meta` (`cascade_id` and `trajectory_id` to `newID`), and atomically
// renames the temp DB into place with mode 0600. Checked live on agy 1.5.27.
func CutSession(convDir, sessionID, stepIdxStr, newID string) (string, error) {
	if convDir == "" || sessionID == "" || newID == "" ||
		strings.ContainsAny(sessionID, `/\`) || sessionID == ".." ||
		strings.ContainsAny(newID, `/\`) || newID == ".." {
		return "", ErrNotAPrompt
	}
	cutIdx, err := strconv.ParseInt(stepIdxStr, 10, 64)
	if err != nil || cutIdx < 0 {
		return "", ErrNotAPrompt
	}
	srcPath := filepath.Join(convDir, sessionID+".db")
	src, err := openConversation(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()

	// Verify the target step is a non-doorbell user prompt and at least one model reply precedes it.
	var typ int
	var payload []byte
	if err := src.QueryRow(`SELECT step_type, step_payload FROM steps WHERE idx = ?`, cutIdx).Scan(&typ, &payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotAPrompt
		}
		return "", err
	}
	if typ != stepUser {
		return "", ErrNotAPrompt
	}
	text := strings.TrimSpace(string(bytesAt(payload, 19, 2)))
	if text == "" || strings.HasPrefix(text, transcript.DoorbellMark) {
		return "", ErrNotAPrompt
	}
	var priorModel int
	if err := src.QueryRow(`SELECT COUNT(1) FROM steps WHERE idx < ? AND step_type = ?`, cutIdx, stepModel).Scan(&priorModel); err != nil {
		return "", err
	}
	if priorModel == 0 {
		return text, ErrFirstPrompt
	}

	tmpPath := filepath.Join(convDir, "."+newID+".db.tmp")
	_ = os.Remove(tmpPath)
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := src.Exec(`VACUUM INTO ?`, tmpPath); err != nil {
		return "", fmt.Errorf("copying agy conversation: %w", err)
	}
	// Close read-only handle before opening and mutating the copy.
	_ = src.Close()

	dstURI := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.Clean(tmpPath))
	dst, err := sql.Open("sqlite", "file:"+dstURI+"?_pragma=busy_timeout(2000)")
	if err != nil {
		return "", err
	}
	closed := false
	defer func() {
		if !closed {
			_ = dst.Close()
		}
	}()

	if _, err := dst.Exec(`DELETE FROM steps WHERE idx >= ?`, cutIdx); err != nil {
		return "", fmt.Errorf("trimming agy steps: %w", err)
	}
	if err := trimGenMetadata(dst, cutIdx); err != nil {
		return "", err
	}
	if _, err := dst.Exec(`UPDATE trajectory_meta SET cascade_id = ?, trajectory_id = ?`, newID, newID); err != nil &&
		!strings.Contains(err.Error(), "no such table") {
		return "", fmt.Errorf("updating agy trajectory_meta: %w", err)
	}
	if err := dst.Close(); err != nil {
		closed = true
		return "", err
	}
	closed = true
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return "", err
	}
	dstPath := filepath.Join(convDir, newID+".db")
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return "", err
	}
	return text, nil
}

// RemoveCut deletes a cut conversation DB created by CutSession if the transaction that requested it failed.
func RemoveCut(convDir, newID string) {
	if convDir == "" || newID == "" || strings.ContainsAny(newID, `/\`) || newID == ".." {
		return
	}
	for _, suffix := range []string{".db", ".db-wal", ".db-shm"} {
		_ = os.Remove(filepath.Join(convDir, newID+suffix))
	}
}

// trimGenMetadata removes gen_metadata rows whose metadata map holds `last_step_index >= cutIdx` (gen_metadata.idx is
// a generation counter, not a step index). Missing table is ignored for forward compatibility.
func trimGenMetadata(db *sql.DB, cutIdx int64) error {
	rows, err := db.Query(`SELECT idx, data FROM gen_metadata`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil
		}
		return fmt.Errorf("reading agy gen_metadata: %w", err)
	}
	var drop []int64
	for rows.Next() {
		var genIdx int64
		var data []byte
		if err := rows.Scan(&genIdx, &data); err != nil {
			_ = rows.Close()
			return err
		}
		if stepIdx, ok := genLastStepIndex(data); ok && stepIdx >= cutIdx {
			drop = append(drop, genIdx)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, genIdx := range drop {
		if _, err := db.Exec(`DELETE FROM gen_metadata WHERE idx = ?`, genIdx); err != nil {
			return fmt.Errorf("trimming agy gen_metadata: %w", err)
		}
	}
	return nil
}

// genLastStepIndex extracts the `last_step_index` integer stored in repeated map entry field 20 of field 1 of a
// gen_metadata row's protobuf payload (the same field path read by agy.go:1258).
func genLastStepIndex(data []byte) (int64, bool) {
	outer := bytesAt(data, 1)
	for len(outer) > 0 {
		n, typ, tl := protowire.ConsumeTag(outer)
		if tl < 0 {
			return 0, false
		}
		outer = outer[tl:]
		vl := protowire.ConsumeFieldValue(n, typ, outer)
		if vl < 0 {
			return 0, false
		}
		if n == 20 && typ == protowire.BytesType {
			v, _ := protowire.ConsumeBytes(outer)
			if string(bytesAt(v, 1)) == "last_step_index" {
				if idx, err := strconv.ParseInt(string(bytesAt(v, 2)), 10, 64); err == nil {
					return idx, true
				}
			}
		}
		outer = outer[vl:]
	}
	return 0, false
}
