package daemon_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
)

const testToken = "Zx9-tOkEn-0123456789abcdef"

type secretClient interface {
	SetSecret(context.Context, *connect.Request[v1.SetSecretRequest]) (*connect.Response[v1.SetSecretResponse], error)
	SetSecretPolicy(context.Context, *connect.Request[v1.SetSecretPolicyRequest]) (*connect.Response[v1.SetSecretPolicyResponse], error)
}

// putSecret stores an env secret on whichever host the client talks to, and lets the programs run with it.
func putSecret(t *testing.T, home *harness, name, value string, allow ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := home.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("ss-" + name), Name: name, Kind: "env",
		About: "a test token", Value: []byte(value)})); err != nil {
		t.Fatal(err)
	}
	if _, err := home.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("sp-" + name), Name: name,
		Allow: allow, InjectAs: "TOKEN", Env: []string{"FOO=bar"}})); err != nil {
		t.Fatal(err)
	}
}

// runSecret runs a program with a secret and returns what streamed back.
func runSecret(c agentmeshv1connect.MeshServiceClient, name string, argv ...string) (stdout, stderr string, done *v1.RunWithSecretResponse, err error) {
	return runSecretCtx(context.Background(), c, name, argv...)
}

func runSecretCtx(ctx context.Context, c agentmeshv1connect.MeshServiceClient, name string, argv ...string) (stdout, stderr string, done *v1.RunWithSecretResponse, err error) {
	st, err := c.RunWithSecret(ctx, connect.NewRequest(&v1.RunWithSecretRequest{Name: name, Argv: argv}))
	if err != nil {
		return "", "", nil, err
	}
	defer st.Close()
	var so, se bytes.Buffer
	for st.Receive() {
		m := st.Msg()
		so.Write(m.Stdout)
		se.Write(m.Stderr)
		if m.Done {
			done = m
		}
	}
	return so.String(), se.String(), done, st.Err()
}

// noStateHolds fails when any file under the state dir (the database and its log, logs, the mutation records) holds
// the plaintext of a value.
func noStateHolds(t *testing.T, dir string, values ...string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		for _, v := range values {
			if bytes.Contains(b, []byte(v)) || bytes.Contains(b, []byte(base64.StdEncoding.EncodeToString([]byte(v)))) {
				t.Errorf("%s holds a secret value", p)
			}
		}
		return nil
	})
}

// The broker runs an allowlisted program with the value in its environment and streams its output with the value
// replaced, in every form the program can print it in. The program is named by its absolute path, listed by the user,
// and gets a clean environment of its own. No response, event or file of the state dir carries the value.
func TestSecretRunBrokerRedactsAndRefuses(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	putSecret(t, &harness{device: w.device}, "tok", testToken, "/usr/bin/env", "/bin/sh")

	info, err := w.device.Mesh.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{}))
	if err != nil || len(info.Msg.Secrets) != 1 {
		t.Fatalf("ListSecrets = %v, %v", info, err)
	}
	if j := protojson.Format(info.Msg); strings.Contains(j, testToken) || info.Msg.Secrets[0].Size != int32(len(testToken)) {
		t.Fatalf("the listing: %s", j)
	}

	// The key is a 0600 file in the state dir, made on the first secret.
	if st, err := os.Stat(filepath.Join(w.state, "secrets.key")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("secrets.key: %v, %v", st, err)
	}

	// A root of a run (a holder) uses it; the program sees the value, the caller sees a placeholder.
	out, _, done, err := runSecret(w.asRoot, "tok", "/usr/bin/env")
	if err != nil || done == nil || done.ExitCode != 0 {
		t.Fatalf("env: %v, %+v", err, done)
	}
	if strings.Contains(out, testToken) || !strings.Contains(out, "TOKEN=[secret:tok]") || !strings.Contains(out, "FOO=bar") {
		t.Fatalf("env printed:\n%s", out)
	}
	// A clean environment: the caller's variables never reach the program, and HOME is its own scratch dir.
	for _, leak := range []string{"AGENT_MESH_TOKEN", "AGENT_MESH_STATE", "SSH_AUTH_SOCK"} {
		if strings.Contains(out, leak) {
			t.Errorf("the program's environment has %s:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "HOME="+filepath.Join(w.state, "secrets-run")) && !strings.Contains(out, "secrets-run/") {
		t.Errorf("HOME is not a scratch dir:\n%s", out)
	}

	// Every form the program can print the value in, whether it came on stdout or stderr.
	out, errOut, done, err := runSecret(w.asRoot, "tok", "/bin/sh", "-c",
		`printf '%s|' "$TOKEN"; printf %s "$TOKEN" | base64; printf %s "$TOKEN" | od -An -tx1 | tr -d ' \n'; echo; echo "$TOKEN" >&2; exit 3`)
	if err != nil || done == nil || done.ExitCode != 3 {
		t.Fatalf("sh: %v, %+v", err, done)
	}
	hexForm := ""
	for _, b := range []byte(testToken) {
		hexForm += string("0123456789abcdef"[b>>4]) + string("0123456789abcdef"[b&15])
	}
	for _, s := range []string{out, errOut} {
		for _, leak := range []string{testToken, base64.StdEncoding.EncodeToString([]byte(testToken)), hexForm} {
			if strings.Contains(s, leak) {
				t.Errorf("output leaks %q:\n%s", leak, s)
			}
		}
	}
	if !strings.Contains(out, "[secret:tok]") || !strings.Contains(errOut, "[secret:tok]") {
		t.Errorf("stdout %q, stderr %q", out, errOut)
	}

	// Refused: a program by name (no PATH lookup), one that shadows an allowed name, one that is not listed.
	for _, argv := range [][]string{{"env"}, {"./env"}, {"/usr/bin/printenv"}, {"/usr/bin/../bin/env"}, {"sh", "-c", "echo $TOKEN"}, {}} {
		if _, _, _, err := runSecret(w.asRoot, "tok", argv...); err == nil {
			t.Errorf("%v ran: %v", argv, err)
		}
	}
	// A secret nothing may use yet cannot be run, and a missing one is not found.
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("ss-bare"), Name: "bare", Kind: "env", Value: []byte("another-secret-value")})); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runSecret(w.asRoot, "bare", "/usr/bin/env"); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("a secret with no policy ran: %v", err)
	}
	if _, _, _, err := runSecret(w.asRoot, "nope", "/usr/bin/env"); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("a missing secret: %v", err)
	}
	// A root of a run may not store or change one: only a device (and the setup root).
	if _, err := w.asRoot.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("root-set"), Name: "mine", Kind: "env", Value: []byte("a-root-chose-this")})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a root stores a secret: %v", err)
	}
	if _, err := w.asRoot.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("root-pol"), Name: "tok", Allow: []string{"/bin/sh"}})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a root changes a policy: %v", err)
	}
	if _, err := w.asRoot.DeleteSecret(ctx, connect.NewRequest(&v1.DeleteSecretRequest{Meta: meta("root-del"), Name: "tok"})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a root deletes a secret: %v", err)
	}

	// The use is recorded, and the value is nowhere in the state dir (database, logs, mutation records).
	after, _ := w.device.Mesh.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{Name: "tok"}))
	if after == nil || after.Msg.Secrets[0].LastUsedAt == nil || after.Msg.Secrets[0].LastUsedBy == "" {
		t.Errorf("no last use recorded: %v", after)
	}
	noStateHolds(t, w.state, testToken, "another-secret-value")

	// Replacing a secret keeps its policy; deleting it removes it.
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("ss-again"), Name: "tok", Kind: "env", Value: []byte("rotated-value-123")})); err != nil {
		t.Fatal(err)
	}
	if out, _, _, err := runSecret(w.asRoot, "tok", "/usr/bin/env"); err != nil || !strings.Contains(out, "TOKEN=[secret:tok]") {
		t.Errorf("after a replace: %v\n%s", err, out)
	}
	if _, err := w.device.Mesh.DeleteSecret(ctx, connect.NewRequest(&v1.DeleteSecretRequest{Meta: meta("sd"), Name: "tok"})); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runSecret(w.asRoot, "tok", "/usr/bin/env"); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("a deleted secret ran: %v", err)
	}
	noStateHolds(t, w.state, testToken, "rotated-value-123")
}

// A run is stopped at `secrets.run_timeout`, its process group killed and its scratch dir removed.
func TestSecretRunTimeoutKillsTheGroupAndRemovesTheScratchDir(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	putSecret(t, &harness{device: w.device}, "tok", testToken, "/bin/sh")
	if _, err := w.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("rt"), Key: "secrets.run_timeout", Value: val(t, 1)})); err != nil {
		t.Fatal(err)
	}
	// An agent may not raise it.
	if _, err := w.asRoot.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("rt2"), Key: "secrets.run_timeout", Value: val(t, 3600)})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a root raised secrets.run_timeout: %v", err)
	}
	marker := filepath.Join(t.TempDir(), "survived")
	start := time.Now()
	_, _, done, err := runSecret(w.asRoot, "tok", "/bin/sh", "-c", "(sleep 3; touch "+marker+") & sleep 30")
	if err != nil || done == nil || done.ExitCode != -1 || !strings.Contains(done.Error, "secrets.run_timeout") {
		t.Fatalf("a slow run: %v, %+v", err, done)
	}
	if time.Since(start) > 15*time.Second {
		t.Errorf("the run took %s", time.Since(start))
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a child of the program outlived the run: the group was not killed")
	}
	left, _ := os.ReadDir(filepath.Join(w.state, "secrets-run"))
	if len(left) != 0 {
		t.Errorf("scratch dirs left behind: %v", left)
	}
}

// A file secret is a 0600 temp file named by the variable, gone when the run ends.
func TestSecretRunFileKindInjectsAPathAndRemovesIt(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("f1"), Name: "conf", Kind: "file", Value: []byte("[DEFAULT]\nkey_file=/x\nsecretline=abcdefgh12345\n")})); err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("f2"), Name: "conf", Allow: []string{"/bin/sh"}, InjectAs: "CONF_FILE"})); err != nil {
		t.Fatal(err)
	}
	out, _, done, err := runSecret(w.asRoot, "conf", "/bin/sh", "-c", `stat -c %a "$CONF_FILE"; cat "$CONF_FILE"; echo "$CONF_FILE"`)
	if err != nil || done.ExitCode != 0 {
		t.Fatalf("%v %+v", err, done)
	}
	if !strings.HasPrefix(out, "600\n") || strings.Contains(out, "abcdefgh12345") || !strings.Contains(out, "[secret:conf]") {
		t.Fatalf("output:\n%s", out)
	}
	path := strings.TrimSpace(out[strings.LastIndex(strings.TrimSpace(out), "\n"):])
	if _, err := os.Stat(path); err == nil {
		t.Errorf("the temp file %s outlived the run", path)
	}
}

// Askers, reviewers and a free-model agent are refused; a worker on a paid model is let in.
func TestSecretsAreRefusedToAskersReviewersAndFreeModels(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	putSecret(t, &harness{device: w.device}, "tok", testToken, "/usr/bin/env")
	spawn := func(slug, kind, model string) agentmeshv1connect.MeshServiceClient {
		t.Helper()
		res, err := w.asRoot.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Slug: slug, Kind: kind, Model: model, Tier: map[bool]string{true: "light"}[model == ""]}))
		if err != nil {
			t.Fatal(err)
		}
		w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
		return w.as(w.token(t, res.Msg.Agent.Id))
	}
	paid, free := spawn("paid", "opencode", "opencode/gpt-paid"), spawn("free", "opencode", "opencode/beam-free")
	if _, _, done, err := runSecret(paid, "tok", "/usr/bin/env"); err != nil || done.ExitCode != 0 {
		t.Errorf("a worker on a paid model: %v", err)
	}
	if _, _, _, err := runSecret(free, "tok", "/usr/bin/env"); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a free-model worker ran a program with a secret: %v", err)
	}
	if _, err := free.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a free-model worker listed the secrets: %v", err)
	}
	// An asker is not an actor of these calls at all.
	ask := w.ask(t, &v1.AskRequest{Repo: gitRepo(t), Body: "what is in this repo?"})
	if len(ask.Agents) == 0 {
		t.Skip("no asker spawned")
	}
	asker := w.as(w.token(t, ask.Agents[0].Id))
	if _, err := asker.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("an asker listed the secrets: %v", err)
	}
	if _, _, _, err := runSecret(asker, "tok", "/usr/bin/env"); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("an asker ran a program with a secret: %v", err)
	}
	// Using a secret counts as being told: the paid agent stays off free models.
	if told, _ := w.d.Store().Read(ctx).Meta("told_knowledge:" + findAgentID(t, w, "paid")); told == "" {
		t.Error("an agent that used a secret was not marked as told")
	}
}

func findAgentID(t *testing.T, w *reviewWorld, slug string) string {
	t.Helper()
	list, err := w.device.Mesh.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list.Msg.Agents {
		if strings.HasSuffix(a.Name, slug) {
			return a.Id
		}
	}
	t.Fatalf("no agent %s", slug)
	return ""
}

// One home: a host that is not owned gets none of the secret calls, an owned one runs programs at the home (the value
// never crosses the link), and a secret it stores goes to the home and leaves nothing on it. With the home stopped the
// call says so.
func TestSecretsAcrossTwoHostsStayAtTheHome(t *testing.T) {
	t.Parallel()
	a, home, _, _ := pairedHosts(t)
	ctx := context.Background()
	if _, err := a.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("kh"), Key: "knowledge.home", Value: val(t, "b")})); err != nil {
		t.Fatal(err)
	}
	putSecret(t, home, "tok", testToken, "/usr/bin/env")
	link := hostLinkOn(t, home)

	// Not owned: every secret call is refused, the run too.
	if _, err := a.device.Mesh.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a host not owned lists secrets: %v", err)
	}
	if _, _, _, err := runSecret(a.device.Mesh, "tok", "/usr/bin/env"); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a host not owned ran a program: %v", err)
	}
	if _, err := a.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("x1"), Name: "x", Kind: "env", Value: []byte("not-allowed-value")})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a host not owned stored a secret: %v", err)
	}

	setOwned(t, home, link.Id, true)
	out, _, done, err := runSecret(a.device.Mesh, "tok", "/usr/bin/env")
	if err != nil || done == nil || done.ExitCode != 0 || !strings.Contains(out, "TOKEN=[secret:tok]") || strings.Contains(out, testToken) {
		t.Fatalf("an owned host ran: %v, %+v\n%s", err, done, out)
	}
	// The program ran on the home: its scratch dir is the home's.
	if !strings.Contains(out, filepath.Join(home.state, "secrets-run")) {
		t.Errorf("the program did not run at the home:\n%s", out)
	}
	if _, _, _, err := runSecret(a.device.Mesh, "tok", "/bin/sh", "-c", "echo $TOKEN"); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a program not allowed ran at the home: %v", err)
	}

	// A value set from the other host goes to the home and nothing stays here.
	valueFile := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(valueFile, []byte("a-file-secret-value-9876"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("x2"), Name: "viafile", Kind: "env", FromFile: valueFile})); err != nil {
		t.Fatalf("an owned host stores a secret: %v", err)
	}
	if got, _ := home.device.Mesh.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{Name: "viafile"})); got == nil || len(got.Msg.Secrets) != 1 {
		t.Fatalf("the secret is not on the home: %v", got)
	}
	if n, _ := a.d.Store().Read(ctx).CountSecrets(); n != 0 {
		t.Errorf("host A holds %d secret rows", n)
	}
	if _, err := os.Stat(filepath.Join(a.state, "secrets.key")); err == nil {
		t.Error("host A made a secrets.key")
	}
	noStateHolds(t, a.state, testToken, "a-file-secret-value-9876")
	noStateHolds(t, home.state, testToken, "a-file-secret-value-9876")

	// Un-owning cuts it off; stopping the home says so.
	setOwned(t, home, link.Id, false)
	if _, _, _, err := runSecret(a.device.Mesh, "tok", "/usr/bin/env"); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a host un-owned still runs: %v", err)
	}
	setOwned(t, home, link.Id, true)
	home.cancel()
	home.done <- <-home.done
	_, _, _, err = runSecret(a.device.Mesh, "tok", "/usr/bin/env")
	if err == nil || !strings.Contains(err.Error(), "home host b unreachable") {
		t.Errorf("with the home stopped: %v", err)
	}
	if _, err := a.device.Mesh.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{})); err == nil || !strings.Contains(err.Error(), "home host b unreachable") {
		t.Errorf("listing with the home stopped: %v", err)
	}
}

// signLogin builds the publickey userauth blob an ssh client signs.
func signLogin(user string, pub ssh.PublicKey) []byte {
	var b []byte
	str := func(s []byte) {
		b = append(b, byte(len(s)>>24), byte(len(s)>>16), byte(len(s)>>8), byte(len(s)))
		b = append(b, s...)
	}
	str(bytes.Repeat([]byte{9}, 32))
	b = append(b, 50)
	str([]byte(user))
	str([]byte("ssh-connection"))
	str([]byte("publickey"))
	b = append(b, 1)
	str([]byte(pub.Type()))
	str(pub.Marshal())
	return b
}

// An ssh key is used by signing at the home: an owned host gets a valid signature of a login to the host's user and
// key, never the key; a changed address makes the home refuse until a device confirms again; another key, another
// user or other data are refused.
func TestSSHSignFromAnOwnedHostAndTheBinding(t *testing.T) {
	t.Parallel()
	a, home, _, _ := pairedHosts(t)
	ctx := context.Background()
	if _, err := a.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("kh"), Key: "knowledge.home", Value: val(t, "b")})); err != nil {
		t.Fatal(err)
	}
	addKnowledgeHost(t, home.device.Mesh, "vps") // 10.0.0.7, user ops
	pubK, privK, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(privK, "")
	if err != nil {
		t.Fatal(err)
	}
	pemKey := marshalPEM(blk)
	pub, _ := ssh.NewPublicKey(pubK)
	if _, err := home.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("k1"), Name: "vps-key", Kind: "ssh_key", Value: pemKey})); err != nil {
		t.Fatal(err)
	}
	setOwned(t, home, hostLinkOn(t, home).Id, true)

	// Not confirmed for the host yet: refused.
	if _, err := a.device.Mesh.SSHPublicKey(ctx, connect.NewRequest(&v1.SSHPublicKeyRequest{Host: "vps"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("an unconfirmed key: %v", err)
	}
	if _, err := a.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("k2"), Name: "vps-key", SshHost: "vps"})); connect.CodeOf(err) != connect.CodePermissionDenied && connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("the other host confirmed a key: %v", err)
	}
	if _, err := home.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("k3"), Name: "vps-key", SshHost: "vps"})); err != nil {
		t.Fatal(err)
	}

	pk, err := a.device.Mesh.SSHPublicKey(ctx, connect.NewRequest(&v1.SSHPublicKeyRequest{Host: "vps"}))
	if err != nil {
		t.Fatalf("SSHPublicKey: %v", err)
	}
	got, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pk.Msg.PublicKey))
	if err != nil || !bytes.Equal(got.Marshal(), pub.Marshal()) || pk.Msg.User != "ops" || pk.Msg.Address != "10.0.0.7" {
		t.Fatalf("public key = %+v, %v", pk.Msg, err)
	}
	data := signLogin("ops", pub)
	res, err := a.device.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: "vps", Key: pub.Marshal(), Data: data}))
	if err != nil {
		t.Fatalf("SSHSign: %v", err)
	}
	if err := pub.Verify(data, &ssh.Signature{Format: res.Msg.Format, Blob: res.Msg.Blob, Rest: res.Msg.Rest}); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}
	if bytes.Contains(res.Msg.Blob, pemKey) {
		t.Error("the response carries the key")
	}

	// Refusals: another user, other data, another key, an unknown host.
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	op, _ := ssh.NewPublicKey(otherPub)
	for name, req := range map[string]*v1.SSHSignRequest{
		"another user": {Host: "vps", Key: pub.Marshal(), Data: signLogin("root", pub)},
		"other data":   {Host: "vps", Key: pub.Marshal(), Data: []byte("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904")},
		"another key":  {Host: "vps", Key: op.Marshal(), Data: signLogin("ops", op)},
		"no host":      {Host: "nope", Key: pub.Marshal(), Data: data},
	} {
		if _, err := a.device.Mesh.SSHSign(ctx, connect.NewRequest(req)); err == nil {
			t.Errorf("%s: signed", name)
		}
	}

	// The host's address changes: the home refuses until a device confirms again.
	if _, err := home.device.Mesh.SetKnowledgeHost(ctx, connect.NewRequest(&v1.SetKnowledgeHostRequest{Meta: meta("kh2"), Name: "vps", Address: "10.9.9.9", User: "ops", About: "moved"})); err != nil {
		t.Fatal(err)
	}
	if _, err := a.device.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: "vps", Key: pub.Marshal(), Data: data})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("signing after the address changed: %v", err)
	}
	if _, err := home.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("k4"), Name: "vps-key", SshHost: "vps"})); err != nil {
		t.Fatal(err)
	}
	if _, err := a.device.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: "vps", Key: pub.Marshal(), Data: data})); err != nil {
		t.Errorf("signing after it was confirmed again: %v", err)
	}
	noStateHolds(t, a.state, string(pemKey))
	noStateHolds(t, home.state, string(pemKey))

	// With the home stopped the error names the home.
	home.cancel()
	home.done <- <-home.done
	if _, err := a.device.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: "vps", Key: pub.Marshal(), Data: data})); err == nil || !strings.Contains(err.Error(), "home host b unreachable") {
		t.Errorf("signing with the home stopped: %v", err)
	}
}

// With the key file gone and secrets stored, the home fails closed: it does not make a new key.
func TestAMissingSecretsKeyFailsClosed(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	putSecret(t, &harness{device: w.device}, "tok", testToken, "/usr/bin/env")
	if err := os.Remove(filepath.Join(w.state, "secrets.key")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runSecret(w.asRoot, "tok", "/usr/bin/env"); connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "secrets key") {
		t.Errorf("run with the key missing: %v", err)
	}
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("k9"), Name: "more", Kind: "env", Value: []byte("one-more-value-1")})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("a new secret with the key missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.state, "secrets.key")); err == nil {
		t.Error("a new key was made while secrets were stored")
	}
}

// What the policy accepts: absolute clean programs, safe variables, a known variable name for the value.
func TestSecretPolicyValidation(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("p0"), Name: "tok", Kind: "env", Value: []byte(testToken)})); err != nil {
		t.Fatal(err)
	}
	bad := map[string]*v1.SetSecretPolicyRequest{
		"relative program": {Name: "tok", Allow: []string{"oci"}, InjectAs: "TOKEN"},
		"unclean program":  {Name: "tok", Allow: []string{"/usr/bin/../bin/oci"}, InjectAs: "TOKEN"},
		"LD_PRELOAD":       {Name: "tok", Allow: []string{"/usr/bin/env"}, InjectAs: "TOKEN", Env: []string{"LD_PRELOAD=/x"}},
		"PATH":             {Name: "tok", Allow: []string{"/usr/bin/env"}, InjectAs: "TOKEN", Env: []string{"PATH=/x"}},
		"bad variable":     {Name: "tok", Allow: []string{"/usr/bin/env"}, InjectAs: "NOT A NAME"},
		"forbidden inject": {Name: "tok", Allow: []string{"/usr/bin/env"}, InjectAs: "LD_PRELOAD"},
		"no secret":        {Name: "nope", Allow: []string{"/usr/bin/env"}, InjectAs: "TOKEN"},
	}
	n := 0
	for name, req := range bad {
		n++
		req.Meta = meta("pv" + string(rune('a'+n)))
		if _, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(req)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A secret of a name that is no slug, a short value and a wrong kind are refused too.
	for name, req := range map[string]*v1.SetSecretRequest{
		"bad name":   {Name: "Bad Name", Kind: "env", Value: []byte("long-enough-value")},
		"short":      {Name: "short", Kind: "env", Value: []byte("abc")},
		"bad kind":   {Name: "k", Kind: "password", Value: []byte("long-enough-value")},
		"not ssh":    {Name: "k2", Kind: "ssh_key", Value: []byte("this is not a private key at all")},
		"no value":   {Name: "k3", Kind: "env"},
		"two values": {Name: "k4", Kind: "env", Value: []byte("long-enough-value"), FromFile: "/etc/hostname"},
	} {
		n++
		req.Meta = meta("sv" + string(rune('a'+n)))
		if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(req)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// No response type of the secret calls can carry a value: the schema has no field for one (the value is a request
// field only), and what a call returns is metadata.
func TestNoSecretResponseHasAValueField(t *testing.T) {
	t.Parallel()
	for _, m := range []proto.Message{&v1.SecretInfo{}, &v1.ListSecretsResponse{}, &v1.SetSecretResponse{}, &v1.SetSecretPolicyResponse{},
		&v1.DeleteSecretResponse{}, &v1.SSHPublicKeyResponse{}, &v1.SSHSignResponse{}, &v1.RunWithSecretResponse{}} {
		fields := m.ProtoReflect().Descriptor().Fields()
		for i := 0; i < fields.Len(); i++ {
			switch f := fields.Get(i); f.Name() {
			case "value", "secret_value", "private_key", "passphrase", "password", "token":
				t.Errorf("%s has a field %s", m.ProtoReflect().Descriptor().Name(), f.Name())
			}
		}
	}
}

func marshalPEM(b *pem.Block) []byte { return pem.EncodeToMemory(b) }

// A program that exits 0 but leaves a child holding its output must not read as a failure to run, and the child must
// not outlive the run with the secret in its environment.
func TestSecretRunKillsAChildTheProgramLeftBehind(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	putSecret(t, &harness{device: w.device}, "tok", testToken, "/bin/sh")
	marker := filepath.Join(t.TempDir(), "survived")
	_, _, done, err := runSecret(w.asRoot, "tok", "/bin/sh", "-c", "(sleep 4; touch "+marker+") & exit 0")
	if err != nil || done == nil || done.ExitCode != 0 || done.Error != "" {
		t.Fatalf("a run that left a child: %v, %+v", err, done)
	}
	time.Sleep(4500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a child of the program outlived the run")
	}
	_, _, done, err = runSecret(w.asRoot, "tok", "/bin/sh", "-c", "(sleep 4) & exit 3")
	if err != nil || done == nil || done.ExitCode != 3 {
		t.Errorf("the program's own exit code was lost: %v, %+v", err, done)
	}
}

// Confirming an ssh key for a host names no kinds: the key keeps the ones the user set.
func TestConfirmingAnSSHKeyKeepsItsKinds(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	addKnowledgeHost(t, w.device.Mesh, "vps")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("k1"), Name: "k", Kind: "ssh_key", Value: marshalPEM(blk)})); err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("k2"), Name: "k", Kinds: []string{"claude"}})); err != nil {
		t.Fatal(err)
	}
	resp, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("k3"), Name: "k", SshHost: "vps"}))
	if err != nil {
		t.Fatal(err)
	}
	if k := resp.Msg.Secret.Kinds; len(k) != 1 || k[0] != "claude" {
		t.Errorf("confirming the host changed the kinds: %v", k)
	}
}

// A run the broker cuts (here by the timeout) may stop in the middle of the value: what the redactor held back is a
// prefix of it and is dropped, not flushed.
func TestSecretRunCutShortFlushesNoPartOfTheValue(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	putSecret(t, &harness{device: w.device}, "tok", testToken, "/bin/sh")
	if _, err := w.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("rt"), Key: "secrets.run_timeout", Value: val(t, 1)})); err != nil {
		t.Fatal(err)
	}
	out, _, done, err := runSecret(w.asRoot, "tok", "/bin/sh", "-c", `printf %s "$(printf %s "$TOKEN" | cut -c1-12)"; sleep 30`)
	if err != nil || done == nil || done.ExitCode != -1 {
		t.Fatalf("a cut run: %v, %+v", err, done)
	}
	if strings.Contains(out, testToken[:8]) {
		t.Errorf("a prefix of the secret was flushed: %q", out)
	}
}

// `--kinds ”` on an ssh key resets it to the default; only naming the host to confirm keeps the stored kinds.
func TestAnSSHKeysKindsResetWithoutAHostToConfirm(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: meta("r1"), Name: "k", Kind: "ssh_key", Value: marshalPEM(blk)})); err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("r2"), Name: "k", Kinds: []string{"claude"}})); err != nil {
		t.Fatal(err)
	}
	resp, err := w.device.Mesh.SetSecretPolicy(ctx, connect.NewRequest(&v1.SetSecretPolicyRequest{Meta: meta("r3"), Name: "k"}))
	if err != nil {
		t.Fatal(err)
	}
	if k := resp.Msg.Secret.Kinds; len(k) != 0 {
		t.Errorf("the kinds were not reset: %v", k)
	}
}
