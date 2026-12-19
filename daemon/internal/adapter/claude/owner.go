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
)

// A Claude Code conversation belongs to the sign-in it ran under: its transcript records a `session-owner` line, the
// account's uuid for a claude.ai login, or the name of the variable for a key or a gateway token
// (`ANTHROPIC_AUTH_TOKEN`). Resumed under another one (a worker moved from its login onto an OpenCode Go or local
// model through a gateway, or back), Claude Code 2.1.353 stops at "This session belongs to another account" with
// "Exit Claude Code" selected, before any hook runs: the doorbell typed into it ends the session with code 0 (#690).
// Its other choice copies the conversation to the new account after a consent prompt about sharing its history, which
// is the user's to give. `--fork-session` meets the same dialog. Two gateways (any tokens) count as one owner. Checked
// live on 2.1.353, 2026-12-19.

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
	f, err := os.Open(found[0])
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

// launchOwner is the owner a launch with this environment runs under, "" when it can't be told (no login recorded in
// the config it reads). A key or token in the environment outranks the login, as it does in Claude Code.
func launchOwner(env map[string]string) string {
	for _, k := range []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if env[k] != "" {
			return k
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

// gatewayOwner reports whether an owner is a key or token rather than a login: every gateway counts as one.
func gatewayOwner(owner string) bool {
	return owner == "ANTHROPIC_AUTH_TOKEN" || owner == "ANTHROPIC_API_KEY"
}

// otherOwner reports whether a resume of session with this environment would meet Claude Code's "belongs to another
// account" dialog: both owners known and different (two gateways are one owner).
func otherOwner(env map[string]string, session string) bool {
	was := transcriptOwner(env, session)
	now := launchOwner(env)
	if was == "" || now == "" || was == now {
		return false
	}
	return !gatewayOwner(was) || !gatewayOwner(now)
}
