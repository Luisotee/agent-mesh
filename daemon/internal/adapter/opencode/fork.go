package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"net/url"
	"strings"
	"time"
)

// forkTimeout bounds one call of a private server: it starts, does the one thing and goes.
const forkTimeout = time.Minute

// IsV2Session reports whether a conversation is in an OpenCode 2 database, whose server can fork it.
func IsV2Session(dbPath, session string) bool {
	db, err := openDB(dbPath)
	if err != nil {
		return false
	}
	defer db.Close()
	return sessionInV2(db, session)
}

// api makes one call of OpenCode 2's own API, on a private server (`opencode api --standalone`) that reads no project
// config.
func api(ctx context.Context, bin, dir string, env []string, method, path, body string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, forkTimeout)
	defer cancel()
	args := []string{"api", "--standalone", method, path}
	if body != "" {
		args = append(args, "-d", body)
	}
	cmd := proc.CommandContext(ctx, bin, args...) //nolint:gosec // G204: the CLI the host resolved, arguments built here
	cmd.Dir, cmd.WaitDelay = dir, 5*time.Second
	cmd.Env = append(append([]string{}, env...), "OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_PROJECT_CONFIG=1")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return nil, fmt.Errorf("opencode api %s %s: %w: %s", method, path, err, msg)
	}
	return out.Bytes(), nil
}

// ForkBefore copies a conversation up to before a prompt (a transcript entry's id) and returns the copy's session id.
// The original stays as it is.
func ForkBefore(ctx context.Context, bin, dir string, env []string, session, entryID string) (string, error) {
	message, _, _ := strings.Cut(entryID, ":")
	body, err := json.Marshal(map[string]string{"before": message})
	if err != nil {
		return "", err
	}
	out, err := api(ctx, bin, dir, env, "POST", "/api/session/"+url.PathEscape(session)+"/fork", string(body))
	if err != nil {
		return "", err
	}
	var res struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil || res.Data.ID == "" || res.Data.ID == session {
		return "", fmt.Errorf("opencode did not say which session it forked into: %.200s", out)
	}
	return res.Data.ID, nil
}

// RemoveSession deletes a conversation: a fork that was not used after all.
func RemoveSession(ctx context.Context, bin, dir string, env []string, session string) error {
	_, err := api(ctx, bin, dir, env, "DELETE", "/api/session/"+url.PathEscape(session), "")
	return err
}
