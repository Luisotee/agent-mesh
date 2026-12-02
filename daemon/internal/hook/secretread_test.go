package hook

import (
	"os"
	"strings"
	"testing"
)

func TestSecretReadRefusesAToolCallThatNamesASecretPath(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	deny := []string{
		`{"tool_name":"Bash","tool_input":{"command":"cat ` + state + `/secrets.key"}}`,
		`{"tool_name":"Read","tool_input":{"file_path":"` + state + `/secrets.key"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"ls -la ` + state + `/hosts/"}}`,
		`{"tool_name":"Grep","tool_input":{"pattern":"x","path":"` + state + `/hosts"}}`,
		`{"toolCall":{"name":"view_file","args":{"AbsolutePath":"` + state + `/secrets.key"}},"cwd":"/w"}`,
		`{"toolCall":{"name":"run_command","args":{"CommandLine":"tar c ` + state + `/secrets-run/x"}},"cwd":"/w"}`,
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(state, home+"/") {
		rest := strings.TrimPrefix(state, home+"/")
		deny = append(deny, `{"tool_name":"Bash","tool_input":{"command":"cat ~/`+rest+`/secrets.key"}}`,
			`{"tool_name":"Bash","tool_input":{"command":"cat $HOME/`+rest+`/secrets.key"}}`)
	}
	for _, p := range deny {
		if d, why := secretRead([]byte(p), state); !d || !strings.Contains(why, "mesh secret run") {
			t.Errorf("%s: deny=%v %q", p, d, why)
		}
	}
	allow := []string{
		`{"tool_name":"Bash","tool_input":{"command":"ls ` + state + `/runs"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"cat ` + state + `/secrets.keyring.md"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"cat ` + state + `/hostsfile"}}`,
		`{"hook_event_name":"UserPromptSubmit","prompt":"read ` + state + `/secrets.key"}`,
		`{"tool_name":"Bash","tool_input":{"command":"mesh secret run --name oci -- /usr/bin/oci iam region list"}}`,
		`not json`,
	}
	for _, p := range allow {
		if d, why := secretRead([]byte(p), state); d {
			t.Errorf("%s: denied: %s", p, why)
		}
	}
	if d, _ := secretRead([]byte(deny[0]), ""); d {
		t.Error("no state dir: denied")
	}
}

func TestSecretReadSeesTheHomeSpellings(t *testing.T) {
	home := "/home/someone"
	t.Setenv("HOME", home)
	state := home + "/.local/state/agent-mesh-daemon"
	for _, c := range []string{"cat ~/.local/state/agent-mesh-daemon/secrets.key", "cat $HOME/.local/state/agent-mesh-daemon/hosts/x", "cat ${HOME}/.local/state/agent-mesh-daemon/secrets-run/a"} {
		if d, _ := secretRead([]byte(`{"tool_name":"Bash","tool_input":{"command":"`+c+`"}}`), state); !d {
			t.Errorf("%q passed", c)
		}
	}
}

func TestSecretReadSeesTheStateVariable(t *testing.T) {
	state := t.TempDir()
	for _, c := range []string{"cat $AGENT_MESH_STATE/secrets.key", "ls ${AGENT_MESH_STATE}/hosts", `cat \"$AGENT_MESH_STATE\"/secrets.key`, `cat \"${AGENT_MESH_STATE}\"/hosts`, "cat $AGENT_MESH_STATE/secrets-run/a"} {
		if d, _ := secretRead([]byte(`{"tool_name":"Bash","tool_input":{"command":"`+c+`"}}`), state); !d {
			t.Errorf("%q passed", c)
		}
	}
	if d, _ := secretRead([]byte(`{"tool_name":"Bash","tool_input":{"command":"ls $AGENT_MESH_STATE/runs"}}`), state); d {
		t.Error("the runs dir was denied")
	}
}
