package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// Environment variables an interactive agy session sets in its shell tool.
const (
	EnvLSAddress      = "ANTIGRAVITY_LS_ADDRESS"
	EnvCSRFToken      = "ANTIGRAVITY_CSRF_TOKEN"
	EnvConversationID = "ANTIGRAVITY_CONVERSATION_ID"
)

// Local Unix-socket HTTP headers carrying an adopted agy session's live credentials (never persisted to disk or proto).
const (
	HeaderAddress      = "X-Mesh-Agy-Address"
	HeaderCSRF         = "X-Mesh-Agy-Csrf"
	HeaderConversation = "X-Mesh-Agy-Conversation"
	HeaderCwd          = "X-Mesh-Agy-Cwd"
)

// MaxDoorbellBytes bounds a single-line doorbell sent through `agy agentapi send-message` (which arrives as a
// <SYSTEM_MESSAGE>, so only daemon-built doorbells pass ValidateDoorbell).
const MaxDoorbellBytes = 1024

const agentAPITimeout = 5 * time.Second

var convIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// IsProcess reports whether argv is an Antigravity (`agy`) CLI process: `agy` itself, or a JS runtime (`node`,
// `bun`, `deno`) launching it.
func IsProcess(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	first := strings.TrimSuffix(strings.ToLower(filepath.Base(argv[0])), ".exe")
	if first == "agy" {
		return true
	}
	if first == "node" || first == "bun" || first == "deno" {
		for _, a := range argv[1:] {
			if strings.HasPrefix(a, "-") {
				continue
			}
			return strings.TrimSuffix(strings.ToLower(filepath.Base(a)), ".exe") == "agy"
		}
	}
	return false
}

// ValidateLoopbackAddr checks that addr is a bare loopback `host:port` (`localhost`, `127.0.0.1`, or `::1`, port
// 1..65535) with no scheme, path, query, or whitespace. Prevents SSRF via a crafted ANTIGRAVITY_LS_ADDRESS.
func ValidateLoopbackAddr(addr string) error {
	if addr == "" || len(addr) > 256 || strings.ContainsAny(addr, " \t\r\n/?#@\\") || strings.Contains(addr, "://") {
		return errors.New("agy language server address must be a bare loopback host:port")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("agy language server address must be host:port")
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return errors.New("agy language server address must be loopback (localhost, 127.0.0.1, or ::1)")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("agy language server port is out of range")
	}
	return nil
}

// ValidateConversationID checks that id is a safe alphanumeric/dash/underscore identifier (cannot start with `-`,
// preventing flag injection or path traversal).
func ValidateConversationID(id string) error {
	if !convIDRe.MatchString(id) {
		return errors.New("agy conversation id has an invalid format")
	}
	return nil
}

// ValidateCSRF checks that tok is a non-empty bounded printable ASCII token with no whitespace or control characters.
func ValidateCSRF(tok string) error {
	if tok == "" || len(tok) > 512 {
		return errors.New("agy CSRF token is empty or too long")
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] <= 0x20 || tok[i] >= 0x7f {
			return errors.New("agy CSRF token contains invalid characters")
		}
	}
	return nil
}

// ValidateDoorbell enforces the doorbell-only invariant for `agy agentapi send-message`, which injects messages as a
// `<SYSTEM_MESSAGE>`: strictly a single-line daemon doorbell starting with `📬 [mesh] `, bounded in length, free of
// control characters, and never carrying `<SYSTEM_MESSAGE>` tag delimiters.
func ValidateDoorbell(text string) error {
	if text == "" || len(text) > MaxDoorbellBytes {
		return errors.New("doorbell is empty or exceeds maximum length")
	}
	if !strings.HasPrefix(text, transcript.DoorbellMark) {
		return errors.New("agy agentapi accepts daemon doorbells only")
	}
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			return errors.New("doorbell must be single-line without control characters")
		}
	}
	low := strings.ToLower(text)
	if strings.Contains(low, "<system_message") || strings.Contains(low, "</system_message") {
		return errors.New("doorbell must not contain system message tags")
	}
	return nil
}

// agentAPIEnv builds a minimal child environment carrying only standard OS/HOME/PATH variables plus the validated
// language-server address and CSRF token. ANTIGRAVITY_AGENTAPI_EXE and AGENT_MESH_* are intentionally excluded.
func agentAPIEnv(baseEnv map[string]string, lsAddr, csrf string) []string {
	allow := []string{
		"PATH", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
		"TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL", "SystemRoot", "COMSPEC",
	}
	vals := make(map[string]string, len(allow)+2)
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			vals[k] = v
		}
	}
	for _, k := range allow {
		if v := baseEnv[k]; v != "" {
			vals[k] = v
		}
	}
	vals[EnvLSAddress] = lsAddr
	vals[EnvCSRFToken] = csrf
	out := make([]string, 0, len(vals))
	for k, v := range vals {
		out = append(out, k+"="+v)
	}
	return out
}

// ProbeAgentAPI verifies that the live agy language server accepts the credentials for convID by running
// `<bin> agentapi get-conversation-metadata <convID>`, and returns the session's workspace directory when reported.
// Secrets are passed only through child env and never included in errors.
func ProbeAgentAPI(ctx context.Context, bin string, baseEnv map[string]string, lsAddr, csrf, convID string) (string, error) {
	if err := ValidateLoopbackAddr(lsAddr); err != nil {
		return "", err
	}
	if err := ValidateCSRF(csrf); err != nil {
		return "", err
	}
	if err := ValidateConversationID(convID); err != nil {
		return "", err
	}
	if bin == "" {
		bin = "agy"
	}
	tctx, cancel := context.WithTimeout(ctx, agentAPITimeout)
	defer cancel()
	// #nosec G204 -- bin is the daemon's configured agy binary (never from caller env/headers); convID is strictly validated.
	cmd := proc.CommandContext(tctx, bin, "agentapi", "get-conversation-metadata", convID)
	cmd.Env = agentAPIEnv(baseEnv, lsAddr, csrf)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if tctx.Err() != nil {
			return "", errors.New("timed out contacting the agy language server")
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("agy agentapi get-conversation-metadata failed (exit %d)", ee.ExitCode())
		}
		return "", errors.New("could not launch agy agentapi")
	}
	return parseWorkspaceDir(stdout.Bytes()), nil
}

// ErrRejected is a send-message that ran and failed: the language server refused the call (a rotated CSRF token, a
// restarted server, a closed conversation), so the credentials it was given are no use any more.
var ErrRejected = errors.New("agy agentapi send-message failed")

// SendDoorbell delivers a single-line mesh doorbell into an adopted agy session via
// `<bin> agentapi send-message --title=agent-mesh <convID> <text>`. Credentials pass only through child env;
// ValidateDoorbell blocks non-doorbell text from entering `<SYSTEM_MESSAGE>`.
func SendDoorbell(ctx context.Context, bin string, baseEnv map[string]string, lsAddr, csrf, convID, text string) error {
	if err := ValidateLoopbackAddr(lsAddr); err != nil {
		return err
	}
	if err := ValidateCSRF(csrf); err != nil {
		return err
	}
	if err := ValidateConversationID(convID); err != nil {
		return err
	}
	if err := ValidateDoorbell(text); err != nil {
		return err
	}
	if bin == "" {
		bin = "agy"
	}
	tctx, cancel := context.WithTimeout(ctx, agentAPITimeout)
	defer cancel()
	// #nosec G204 -- bin is the daemon's configured agy binary; convID and text are strictly validated above.
	cmd := proc.CommandContext(tctx, bin, "agentapi", "send-message", "--title=agent-mesh", convID, text)
	cmd.Env = agentAPIEnv(baseEnv, lsAddr, csrf)
	if err := cmd.Run(); err != nil {
		if tctx.Err() != nil {
			return errors.New("timed out delivering doorbell to the agy language server")
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("%w (exit %d)", ErrRejected, ee.ExitCode())
		}
		return errors.New("could not launch agy agentapi")
	}
	return nil
}

func parseWorkspaceDir(raw []byte) string {
	var body struct {
		Response struct {
			ConversationMetadata struct {
				Metadata struct {
					Workspaces []struct {
						WorkspaceFolderAbsoluteURI string `json:"workspaceFolderAbsoluteUri"`
						GitRootAbsoluteURI         string `json:"gitRootAbsoluteUri"`
					} `json:"workspaces"`
					WorkspaceURIs []string `json:"workspaceUris"`
				} `json:"metadata"`
			} `json:"conversationMetadata"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ""
	}
	meta := body.Response.ConversationMetadata.Metadata
	for _, ws := range meta.Workspaces {
		if p := fileURIToPath(ws.WorkspaceFolderAbsoluteURI); p != "" {
			return p
		}
		if p := fileURIToPath(ws.GitRootAbsoluteURI); p != "" {
			return p
		}
	}
	for _, u := range meta.WorkspaceURIs {
		if p := fileURIToPath(u); p != "" {
			return p
		}
	}
	return ""
}

func fileURIToPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	if p == "" {
		return ""
	}
	return filepath.FromSlash(p)
}
