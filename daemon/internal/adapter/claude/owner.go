package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A Claude Code conversation belongs to the sign-in it ran under: its transcript records a `session-owner` line, the
// account's uuid for a claude.ai login, or the name of the variable for a key or a gateway token
// (`ANTHROPIC_AUTH_TOKEN`). Resumed under another one (a worker moved from its login onto an OpenCode Go or local
// model through a gateway, or back), Claude Code 2.1.353 stops at "This session belongs to another account" with
// "Exit Claude Code" selected, before any hook runs: the doorbell typed into it ends the session with code 0 (#690).
// Its other choice copies the conversation to the new account after a consent prompt about sharing its history, which
// is the user's to give. `--fork-session` meets the same dialog. Two gateways (any tokens) are one owner. Checked
// live on 2.1.353, 2026-12-18 (login to gateway, gateway to login, gateway to gateway, and the fork); a move between
// two Claude logins and one to or from an API key are unchecked.

// ownerLine is the transcript line that names the conversation's owner.
type ownerLine struct {
	Type        string `json:"type"`
	AccountUUID string `json:"accountUuid"`
}

// transcriptOwner is the owner the conversation last ran under, "" when its transcript names none (an older Claude
// Code, or no transcript found).
func transcriptOwner(env map[string]string, session string) string {
	home := configHome(env)
	if home == "" || session == "" || strings.ContainsAny(session, `/\*?[`) {
		return ""
	}
	found, err := filepath.Glob(filepath.Join(home, "projects", "*", session+".jsonl"))
	if err != nil || len(found) == 0 {
		return ""
	}
	// The same id under two project folders (a moved or respelled cwd): the newest transcript is the one resumed.
	path, newest := found[0], time.Time{}
	for _, p := range found {
		if st, err := os.Stat(p); err == nil && st.ModTime().After(newest) {
			path, newest = p, st.ModTime()
		}
	}
	f, err := os.Open(path) //nolint:gosec // G304: a transcript under Claude Code's own config home
	if err != nil {
		return ""
	}
	defer f.Close()
	owner := ""
	r := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"session-owner"`)) {
			var o ownerLine
			if json.Unmarshal(line, &o) == nil && o.Type == "session-owner" && o.AccountUUID != "" {
				owner = o.AccountUUID
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return ""
			}
			return owner
		}
	}
}

// launchOwner is the owner a launch with this environment runs under, "" when it can't be told: no login recorded in
// the config it reads, or an `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN` or cloud provider (the owner is not the
// config's login, or unknown, so the resume is left alone). A gateway token (`ANTHROPIC_AUTH_TOKEN`, what the daemon's gateway launches set) outranks the
// login, as it did live.
func launchOwner(env map[string]string) string {
	if env["ANTHROPIC_AUTH_TOKEN"] != "" {
		return "ANTHROPIC_AUTH_TOKEN"
	}
	// A key, an OAuth token or a cloud provider: the owner is not the config's login, and is unknown here.
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		if env[k] != "" {
			return ""
		}
	}
	file, err := configFile(env)
	if err != nil || file == "" {
		return ""
	}
	b, err := os.ReadFile(file) //nolint:gosec // G304: Claude Code's own config file for this launch's environment
	if err != nil {
		return ""
	}
	var cfg struct {
		OAuthAccount struct {
			AccountUUID string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return ""
	}
	return cfg.OAuthAccount.AccountUUID
}

// otherOwner reports whether a resume of session with this environment would meet Claude Code's "belongs to another
// account" dialog: both owners known and different. A conversation that ran on an API key is left alone (unchecked live).
func otherOwner(env map[string]string, session string) bool {
	was := transcriptOwner(env, session)
	now := launchOwner(env)
	return was != "" && now != "" && was != now && was != "ANTHROPIC_API_KEY"
}
