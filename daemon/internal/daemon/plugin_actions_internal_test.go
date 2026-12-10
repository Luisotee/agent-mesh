package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/plugin"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
)

func pluginCtx() context.Context {
	return auth.WithActor(context.Background(), &v1.Actor{Id: "device-1", Class: v1.ActorClass_ACTOR_CLASS_DEVICE})
}

func metaFor(id string) *v1.RequestMeta { return &v1.RequestMeta{MutationId: id} }

func expiredMetaFor(id string) *v1.RequestMeta {
	return &v1.RequestMeta{MutationId: id, ExpiresAt: timestamppb.New(time.Now().Add(-time.Minute))}
}

func connectCode(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return connect.CodeUnknown
}

func TestInstallPluginFromAFolderCopiesItAndListsIt(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	ctx := pluginCtx()
	src := t.TempDir()
	writePlugin(t, src, "custom", []string{"skills", "profiles"}, true)

	res, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: metaFor("i-1"), Source: src}))
	if err != nil {
		t.Fatal(err)
	}
	p := res.Msg.Plugin
	if p.Name != "custom" || p.Builtin || p.Source != src || p.Commit != "" || len(p.Skills) != 1 || len(p.Profiles) != 1 {
		t.Fatalf("installed: %+v", p)
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "custom", "plugin.json")); err != nil {
		t.Fatalf("the copied manifest: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "custom", "plugin.lock.json")); err != nil {
		t.Fatalf("the lock file: %v", err)
	}

	list, err := d.ListPlugins(ctx, connect.NewRequest(&v1.ListPluginsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list.Msg.Plugins {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "agent-mesh,custom" {
		t.Errorf("listed %v", names)
	}
	if dirs := d.pluginDirs(true); len(dirs) != 2 {
		t.Errorf("an installed plugin does not reach an agent: %v", dirs)
	}

	// The same mutation id replays its stored answer, and a new one is refused while the name is taken.
	again, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: metaFor("i-1"), Source: src}))
	if err != nil || again.Msg.Plugin.Name != "custom" {
		t.Fatalf("the replay: %+v, %v", again, err)
	}
	_, err = d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: metaFor("i-2"), Source: src}))
	if connectCode(err) != connect.CodeAlreadyExists {
		t.Fatalf("a second install: %v", err)
	}
}

func TestRemovePluginDeletesOnlyAnInstalledOne(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writePlugin(t, filepath.Join(share, "plugins", "bundled"), "bundled", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	ctx := pluginCtx()
	src := t.TempDir()
	writePlugin(t, src, "custom", []string{"skills"}, true)
	if _, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: metaFor("i-1"), Source: src})); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"agent-mesh", "bundled"} {
		_, err := d.RemovePlugin(ctx, connect.NewRequest(&v1.RemovePluginRequest{Meta: metaFor("r-" + name), Name: name}))
		if connectCode(err) != connect.CodeInvalidArgument {
			t.Errorf("removing the built-in %s: %v", name, err)
		}
	}
	// A refused removal (an expired request) must not have deleted the folder.
	if _, err := d.RemovePlugin(ctx, connect.NewRequest(&v1.RemovePluginRequest{Meta: expiredMetaFor("r-expired"), Name: "custom"})); err == nil {
		t.Fatal("an expired removal was accepted")
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "custom")); err != nil {
		t.Fatalf("an expired removal deleted the folder: %v", err)
	}
	if _, err := d.RemovePlugin(ctx, connect.NewRequest(&v1.RemovePluginRequest{Meta: metaFor("r-1"), Name: "custom"})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "custom")); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	if _, err := d.RemovePlugin(ctx, connect.NewRequest(&v1.RemovePluginRequest{Meta: metaFor("r-2"), Name: "custom"})); connectCode(err) != connect.CodeNotFound {
		t.Errorf("removing it again: %v", err)
	}
}

func TestInstallPluginRefusesUnsupportedAndUnsafeSources(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writePlugin(t, filepath.Join(share, "plugins", "bundled"), "bundled", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	ctx := pluginCtx()
	install := func(src string) error {
		_, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: metaFor("i-" + filepath.Base(src)), Source: src}))
		return err
	}
	write := func(name, manifest string) string {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "plugin.json"), manifest)
		writeFile(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), `{"name":"`+name+`"}`)
		os.MkdirAll(filepath.Join(dir, "skills"), 0o755)
		return dir
	}
	cases := map[string]struct {
		src  string
		code connect.Code
	}{
		"process kind":                     {"dir", connect.CodeInvalidArgument},
		"not loaded":                       {"dir", connect.CodeInvalidArgument},
		"skills without a Claude manifest": {"dir", connect.CodeInvalidArgument},
		"the reserved name":                {"dir", connect.CodeInvalidArgument},
		"a bundled name":                   {"dir", connect.CodeInvalidArgument},
		"no manifest":                      {"dir", connect.CodeInvalidArgument},
		"a missing folder":                 {filepath.Join(t.TempDir(), "gone"), connect.CodeInvalidArgument},
		"a symlink":                        {"dir", connect.CodeInvalidArgument},
		"a bad URL":                        {"ext::sh -c touch% /tmp/pwned", connect.CodeInvalidArgument},
	}
	setups := map[string]func() string{
		"process kind": func() string {
			return write("demo", `{"name":"demo","description":"d","api":1,"kind":"process","content":["skills"]}`)
		},
		"not loaded": func() string {
			return write("demo", `{"name":"demo","description":"d","api":1,"kind":"declarative","content":["themes"]}`)
		},
		"skills without a Claude manifest": func() string {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "plugin.json"), `{"name":"demo","description":"d","api":1,"kind":"declarative","content":["skills"]}`)
			os.MkdirAll(filepath.Join(dir, "skills"), 0o755)
			return dir
		},
		"the reserved name": func() string {
			return write("agent-mesh", `{"name":"agent-mesh","description":"d","api":1,"kind":"declarative","content":["skills"]}`)
		},
		"a bundled name": func() string {
			return write("bundled", `{"name":"bundled","description":"d","api":1,"kind":"declarative","content":["skills"]}`)
		},
		"no manifest": func() string {
			return t.TempDir()
		},
		"a symlink": func() string {
			dir := write("demo", `{"name":"demo","description":"d","api":1,"kind":"declarative","content":["skills"]}`)
			if err := os.Symlink("/etc/passwd", filepath.Join(dir, "skills", "leak")); err != nil {
				t.Fatal(err)
			}
			return dir
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src := tc.src
			if setup, ok := setups[name]; ok {
				src = setup()
			}
			if err := install(src); connectCode(err) != tc.code {
				t.Fatalf("install %q: %v", src, err)
			}
		})
	}
	if entries, err := os.ReadDir(d.paths.Plugins()); err == nil && len(entries) > 0 {
		t.Errorf("a failed install left %d folders in %s", len(entries), d.paths.Plugins())
	}
}

func TestInstallPluginFromAGitURLIsPinnedToTheResolvedCommit(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	ctx := pluginCtx()
	repo := t.TempDir()
	writePlugin(t, repo, "gitpng", []string{"skills"}, true)
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "one")
	first := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "branch", "feature")
	writeFile(t, filepath.Join(repo, "plugin.json"), `{"name":"gitpng","description":"two","api":1,"kind":"declarative","content":["skills"]}`)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "two")

	// A branch that is not the clone's default lives only as a remote-tracking ref: `--ref feature` must find it.
	res, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{
		Meta: metaFor("i-1"), Source: "file://" + repo, Ref: "feature"}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.Plugin.Commit != first || res.Msg.Plugin.Source != "file://"+repo {
		t.Fatalf("installed at %q from %q, want %s", res.Msg.Plugin.Commit, res.Msg.Plugin.Source, first)
	}
	if _, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{
		Meta: metaFor("i-bad-ref"), Source: "file://" + repo, Ref: "no-such-branch"})); connectCode(err) != connect.CodeInvalidArgument {
		t.Errorf("an invalid ref: %v", err)
	}
	if res.Msg.Plugin.Description != "gitpng plugin" { // the first commit's manifest
		t.Errorf("description %q", res.Msg.Plugin.Description)
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "gitpng", ".git")); !os.IsNotExist(err) {
		t.Errorf(".git was copied: %v", err)
	}
}

func TestInstallPluginRefusesPastTheCapAndAnExpiredRequest(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	ctx := pluginCtx()
	for i := 0; i < MaxPluginsForTest(); i++ {
		writePlugin(t, filepath.Join(state, "plugins", fmt.Sprintf("p%02d", i)), fmt.Sprintf("p%02d", i), []string{"profiles"}, false)
	}
	src := t.TempDir()
	writePlugin(t, src, "over", []string{"skills"}, true)
	_, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: metaFor("i-cap"), Source: src}))
	if connectCode(err) != connect.CodeResourceExhausted {
		t.Fatalf("the 21st install: %v", err)
	}
	if _, err := d.InstallPlugin(ctx, connect.NewRequest(&v1.InstallPluginRequest{Meta: expiredMetaFor("i-expired"), Source: src})); err == nil {
		t.Fatal("an expired install was accepted")
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "over")); !os.IsNotExist(err) {
		t.Errorf("an expired install left a folder: %v", err)
	}
}

func MaxPluginsForTest() int { return plugin.MaxCount }

func TestAGitCloneWithASymlinkIsRefused(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	repo := t.TempDir()
	writePlugin(t, repo, "linked", []string{"skills"}, true)
	if err := os.Symlink("/etc/passwd", filepath.Join(repo, "skills", "leak")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "one")
	_, err := d.InstallPlugin(pluginCtx(), connect.NewRequest(&v1.InstallPluginRequest{
		Meta: metaFor("i-1"), Source: "file://" + repo}))
	if connectCode(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a cloned symlink: %v", err)
	}
}

func TestRedactedSourceStripsURLCredentials(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]string{
		"https://user:token@example.com/x.git": "https://example.com/x.git",
		"https://example.com/x.git":            "https://example.com/x.git",
		"git@example.com:owner/x.git":          "git@example.com:owner/x.git",
		"/some/folder":                         "/some/folder",
	} {
		if got := redactedSource(src); got != want {
			t.Errorf("redactedSource(%q) = %q, want %q", src, got, want)
		}
	}
}

func TestAFailingCloneDoesNotEchoCredentials(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	// Port 1 refuses at once; the URL carries a token, which no error may repeat.
	_, err := d.InstallPlugin(pluginCtx(), connect.NewRequest(&v1.InstallPluginRequest{
		Meta: metaFor("i-1"), Source: "ssh://user:supersecret@127.0.0.1:1/x.git"}))
	if err == nil {
		t.Fatal("the clone succeeded")
	}
	if strings.Contains(err.Error(), "supersecret") {
		t.Errorf("the error carries the token: %v", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("the error lost the host: %v", err)
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}
