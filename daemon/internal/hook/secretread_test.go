package hook

import (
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
