package daemon_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/cli"
)

// The hand-written secret commands: `secret set` takes the value from stdin (never a flag) or a file, `secret run`
// relays the redacted output and the program's exit code, and `with-host` runs a program with an ssh-agent that holds
// the host's public key only, in place of the caller's own SSH_AUTH_SOCK.
func TestSecretCommandsSetRunAndWithHost(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	run := func(stdin string, environ []string, args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := cli.Main(append([]string{"--state", w.state}, args...), cli.Env{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb,
			Getenv: func(string) string { return "" }, Environ: func() []string { return environ }},
			map[string]func(cli.Env, []string) int{"with-host": cli.WithHost})
		return code, out.String(), errb.String()
	}

	code, out, errOut := run(testToken+"\n", nil, "secret", "set", "--name", "tok", "--kind", "env", "--about", "a token")
	if code != cli.ExitOK || !strings.Contains(out, "stored tok (env)") || strings.Contains(out+errOut, testToken) {
		t.Fatalf("secret set = %d\n%s\n%s", code, out, errOut)
	}
	if code, _, errOut := run("", nil, "secret", "set", "--name", "tok", "--kind", "env", "--value", "x"); code != cli.ExitUsage {
		t.Errorf("a value as a flag was accepted: %d %s", code, errOut)
	}
	// The registry's own name for the command reaches the hand-written one too: no value as a flag, whatever the spelling.
	if code, _, errOut := run("", nil, "secret-set", "--name", "tok", "--kind", "env", "--value", "x"); code != cli.ExitUsage {
		t.Errorf("secret-set took a value as a flag: %d %s", code, errOut)
	}
	// Run: refused until the policy lets a program.
	if code, _, errOut := run("", nil, "secret", "run", "--name", "tok", "--", "/usr/bin/env"); code == cli.ExitOK || !strings.Contains(errOut, "policy") && !strings.Contains(errOut, "may be run") {
		t.Errorf("run without a policy = %d %s", code, errOut)
	}
	if _, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("cp"), Name: "tok", Allow: []string{"/usr/bin/env", "/bin/sh"}, InjectAs: "TOKEN"})); err != nil {
		t.Fatal(err)
	}
	code, out, _ = run("", nil, "secret", "run", "--name", "tok", "--", "/usr/bin/env")
	if code != cli.ExitOK || !strings.Contains(out, "TOKEN=[secret:tok]") || strings.Contains(out, testToken) {
		t.Fatalf("secret run = %d\n%s", code, out)
	}
	if code, out, _ = run("", nil, "secret", "run", "--name", "tok", "--", "/bin/sh", "-c", "echo $TOKEN; exit 4"); code != 4 || strings.TrimSpace(out) != "[secret:tok]" {
		t.Errorf("exit code and redaction = %d %q", code, out)
	}

	// with-host: the key's file is read by the CLI, sent to the home, and the child's agent lists the public key.
	addKnowledgeHost(t, w.device.Mesh, "vps")
	pubK, privK, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(privK, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyFile, marshalPEM(blk), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("", nil, "secret", "set", "--name", "vps-key", "--kind", "ssh_key", "--from-file", keyFile); code != cli.ExitOK || !strings.Contains(out, "stored vps-key (ssh_key)") {
		t.Fatalf("secret set --from-file = %d\n%s\n%s", code, out, errOut)
	}
	if _, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("cp2"), Name: "vps-key", SshHost: "vps"})); err != nil {
		t.Fatal(err)
	}
	pub, _ := ssh.NewPublicKey(pubK)
	want := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	stale := "SSH_AUTH_SOCK=/nonexistent/stale.sock"
	environ := []string{"PATH=" + os.Getenv("PATH"), stale}
	if _, err := exec.LookPath("ssh-add"); err == nil {
		code, out, errOut := run("", environ, "with-host", "--state", w.state, "--host", "vps", "--", "ssh-add", "-L")
		if code != cli.ExitOK || !strings.HasPrefix(out, strings.Fields(want)[0]+" "+strings.Fields(want)[1]) || strings.Contains(out, "BEGIN") {
			t.Fatalf("with-host ssh-add -L = %d\n%s\n%s", code, out, errOut)
		}
	}
	code, out, _ = run("", environ, "with-host", "--state", w.state, "--host", "vps", "--", "/bin/sh", "-c", `echo "$SSH_AUTH_SOCK"; exit 7`)
	if code != 7 || strings.Contains(out, "stale.sock") || !strings.HasSuffix(strings.TrimSpace(out), "agent.sock") {
		t.Errorf("the child's agent socket = %d %q", code, out)
	}
	if code, _, errOut := run("", nil, "with-host", "--state", w.state, "--host", "nope", "--", "/bin/true"); code == cli.ExitOK || !strings.Contains(errOut, "nope") {
		t.Errorf("with-host for an unknown host = %d %s", code, errOut)
	}
	if code, _, _ := run("", nil, "with-host", "--state", w.state, "--host", "vps"); code != cli.ExitUsage {
		t.Errorf("with-host with no program = %d", code)
	}
}
