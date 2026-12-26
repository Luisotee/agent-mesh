// Package cli is mesh's command line, derived from the action registry at run time: one command per
// action (its `cli` name), one flag per request field, the response printed as JSON. Nothing here names an
// action, so an action added to the schemas is a command with no code.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/registry"
	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// Env is what the CLI reads from its environment and files; tests replace it.
type Env struct {
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	Getenv      func(string) string
	Getwd       func() (string, error)
	Environ     func() []string
	Exec        func(argv, env []string, dir string) error
	dialHeaders http.Header
}

// OSEnv is the process's own environment.
func OSEnv() Env {
	return Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Getwd: os.Getwd}
}

// DefaultStateDir is where the installed daemon (`install.sh`, the systemd units) keeps its state,
// relative to $XDG_STATE_HOME (else ~/.local/state).
const DefaultStateDir = "agent-mesh-daemon"

// DefaultState is the state dir to use when neither --state nor $AGENT_MESH_STATE names one: the installed
// daemon's, but only when its socket is there, so a host without it is told to give one rather than sent to a
// dir nothing runs in. meshd itself has no default.
func DefaultState(env Env) string {
	if s := env.Getenv(client.StateEnv); s != "" {
		return s
	}
	dir := InstalledState(env)
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(statedir.Paths{Dir: dir}.Socket()); err != nil {
		return ""
	}
	return dir
}

// InstalledState is where the installed daemon keeps its state: <$XDG_STATE_HOME or ~/.local/state>/agent-mesh-daemon,
// and on Windows %LOCALAPPDATA%\agent-mesh\state (the logon task's, `mesh service install`, and where the desktop app
// looks: XDG_STATE_HOME is not read there).
func InstalledState(env Env) string {
	if runtime.GOOS == "windows" {
		if base := env.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "agent-mesh", "state")
		}
		return ""
	}
	base := env.Getenv("XDG_STATE_HOME")
	if base == "" {
		home := env.Getenv("HOME")
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, DefaultStateDir)
}

// HintHeader is the response header that carries a root command's hint about the root's own context.
const HintHeader = "Agent-Mesh-Hint"

// Exit codes.
const (
	ExitOK    = 0
	ExitError = 1 // the daemon refused or failed the call
	ExitUsage = 2
)

// commandGroups are the commands whose first argument may name a subcommand, `mesh tools add` for the action
// `tools-add`. Any other command keeps its words as arguments, so `mesh stop run` is not `stop-run`.
var commandGroups = map[string]bool{"tools": true, "schedule": true, "plugin": true, "host": true, "knowledge": true, "bug": true, "feature": true, "secret": true, "guidance": true, "break-glass": true, "defaults": true, "account": true, "connector": true}

// spoken is how a user types an action's name: `tools add` for `tools-add`.
func spoken(cli string) string {
	for g := range commandGroups {
		if rest, ok := strings.CutPrefix(cli, g+"-"); ok {
			return g + " " + rest
		}
	}
	return cli
}

// subcommands are the words that may follow a group, sorted.
func subcommands(reg *registry.Registry, group string) []string {
	var out []string
	for _, a := range reg.Actions() {
		if rest, ok := strings.CutPrefix(a.CLI, group+"-"); ok {
			out = append(out, rest)
		}
	}
	sort.Strings(out)
	return out
}

// mistypedSubcommand reports that word, after a group, is a subcommand that doesn't exist rather than the agent
// the group's own action takes: agent names hold a `-` and ids are 11 characters, so a short plain word is a typo.
func mistypedSubcommand(word string) bool {
	return !strings.Contains(word, "-") && len(word) < 11
}

// Main runs one command and returns its exit code. hand holds the hand-written commands (hook, version),
// dispatched before the registry is even loaded (each gets the environment, with a global --state as $AGENT_MESH_STATE): a hook must work, and exit 0, whatever else fails.
func Main(args []string, env Env, hand map[string]func(Env, []string) int) int {
	global := flag.NewFlagSet("mesh", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	state := global.String("state", DefaultState(env), "the daemon's state dir (or $"+client.StateEnv+", else "+DefaultStateDir+" when meshd runs there)")
	// --json is also a command's own flag; given here, before the command, it is that command's.
	whole := global.String("json", "", "the whole request as JSON, for the command that follows")
	helpAsked := false
	if err := global.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(env.Stderr, "mesh:", err)
			fmt.Fprintln(env.Stderr, "usage: mesh [--state <dir>] [--json <request>] <command> [flags]; mesh help")
			return ExitUsage
		}
		helpAsked = true // --help is `mesh help`: the usage on stdout, exit 0
	}
	rest := global.Args()
	if helpAsked {
		rest = append([]string{"help"}, rest...)
	}
	env = identityFor(rest, env, *state)
	if len(rest) > 0 {
		if h, ok := hand[rest[0]]; ok {
			// The hand-written command sees the global --state as it would $AGENT_MESH_STATE (its own --state wins).
			henv := env
			if *state != "" {
				henv.Getenv = func(k string) string {
					if k == client.StateEnv {
						return *state
					}
					return env.Getenv(k)
				}
			}
			return h(henv, rest[1:])
		}
	}
	if code, ok := secretHand(env, *state, rest); ok {
		return code
	}
	rest, wait, err := connectorArgs(env, rest)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh connector connect:", err)
		return ExitUsage
	}
	reg, err := registry.Mesh()
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh:", err)
		return ExitError
	}
	if len(rest) == 0 || rest[0] == "help" {
		if len(rest) > 1 {
			// The two hand-written secret commands have a usage of their own: the registry's flags would show `--value`.
			if h := helpOfSecretHand(rest[1:]); h != nil {
				if code, ok := secretHand(env, *state, h); ok {
					return code
				}
			}
			// The hand-written ssh commands have a usage of their own: without this they get the generic line.
			if h := helpOfSSHHand(rest[1:]); h != nil {
				if fn, ok := hand[h[0]]; ok {
					return fn(env, h[1:])
				}
			}
			if len(rest) > 2 && commandGroups[rest[1]] && !strings.HasPrefix(rest[2], "-") {
				if a := find(reg, rest[1]+"-"+rest[2]); a != nil {
					newCommand(a, env, *state).usage(env.Stdout)
					return ExitOK
				}
			}
			if a := find(reg, rest[1]); a != nil {
				newCommand(a, env, *state).usage(env.Stdout)
				return ExitOK
			}
			if _, ok := hand[rest[1]]; ok {
				fmt.Fprintf(env.Stdout, "mesh %s is hand-written; run it without arguments for its usage\n", rest[1])
				return ExitOK
			}
			fmt.Fprintf(env.Stderr, "mesh help: unknown command %q\n", rest[1])
			return ExitUsage
		}
		usage(env.Stdout, reg, hand)
		return ExitOK
	}
	var a *registry.Action
	cmdArgs := rest[1:]
	if len(rest) >= 2 && commandGroups[rest[0]] && !strings.HasPrefix(rest[1], "-") {
		if sub := find(reg, rest[0]+"-"+rest[1]); sub != nil {
			a, cmdArgs = sub, rest[2:]
		} else if rest[1] == "list" {
			// `mesh tools list` / `mesh plugin list`: the group's own action is its list.
			if own := find(reg, rest[0]); own != nil {
				a, cmdArgs = own, rest[2:]
			}
		} else if mistypedSubcommand(rest[1]) {
			fmt.Fprintf(env.Stderr, "mesh %s: unknown subcommand %q (%s; or an agent's name)\n", rest[0], rest[1], strings.Join(subcommands(reg, rest[0]), ", "))
			return ExitUsage
		}
	}
	if a == nil {
		a = find(reg, rest[0])
	}
	if a == nil {
		fmt.Fprintf(env.Stderr, "mesh: unknown command %q (mesh help lists them)\n", rest[0])
		return ExitUsage
	}
	cmd := newCommand(a, env, *state)
	cmd.whole = *whole
	req, err := cmd.parse(cmdArgs)
	if errors.Is(err, flag.ErrHelp) {
		cmd.usage(env.Stdout)
		return ExitOK
	}
	if err != nil {
		// Said once: the flag package's own message is off, so a bad flag isn't reported twice with the full usage.
		fmt.Fprintf(env.Stderr, "mesh %s: %v (mesh help %s lists the flags)\n", spoken(a.CLI), err, spoken(a.CLI))
		return ExitUsage
	}
	if a.CLI == "adopt" {
		if hint := fillAdoptRequest(env, req); hint != "" {
			defer os.Remove(hint)
		}
	}
	if a.CLI == "secret-request" {
		fillSecretRequestDir(env, req, cmd.given, cmd.whole)
	}
	// A command with a text form has --format, "text" unless given: only text and json are valid, an empty one too.
	if hasText(a.CLI) && cmd.format != "text" && cmd.format != "json" {
		fmt.Fprintf(env.Stderr, "mesh %s: --format is text or json, not %q\n", spoken(a.CLI), cmd.format)
		return ExitUsage
	}
	if cmd.state == "" {
		fmt.Fprintln(env.Stderr, "mesh: give --state or $"+client.StateEnv)
		return ExitUsage
	}
	conn, err := dialAs(env, cmd.state)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh:", err)
		return ExitError
	}
	if wait {
		err = connectAndWait(context.Background(), conn, env, req)
	} else {
		err = call(context.Background(), conn, env, a, req, cmd.format == "text")
	}
	if err != nil {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh %s: %v\n", spoken(a.CLI), err)
		return ExitError
	}
	if a.CLI == "connector-call" {
		connectorNotice(env)
	}
	return ExitOK
}

// dialAs dials the daemon of a state dir. An agent acts as itself (its token in the environment); anyone else
// as the host's local device, except a process under one of this daemon's agents (agentAbove).
func dialAs(env Env, state string) (*client.Conn, error) {
	tok := env.Getenv(client.TokenEnv)
	if tok == "" {
		if env.Getenv(client.NoDeviceEnv) != "" {
			return nil, fmt.Errorf("this process runs in meshd's own headless turn (%s is set), with no agent token of its "+
				"own: it never falls back to the device token, which is the user's and may do what the compacted agent may not", client.NoDeviceEnv)
		}
		if pid, ok := noDeviceAbove(state); ok {
			return nil, fmt.Errorf("this mesh runs inside meshd's headless turn (process %d has its %s), with no agent "+
				"token of its own: it never falls back to the device token", pid, client.NoDeviceEnv)
		}
		if pid, ok := agentAbove(state); ok {
			return nil, fmt.Errorf("this mesh runs inside a mesh agent's session (process %d has its %s), with that variable "+
				"emptied: an agent acts as itself, never as the user's device. An agent: run mesh with %s as your "+
				"session set it. A person in an agent's terminal: run mesh from a terminal of your own", pid, client.TokenEnv, client.TokenEnv)
		}
		var err error
		if tok, err = fsutil.ReadSecret(statedir.Paths{Dir: state}.DeviceToken()); err != nil {
			return nil, fmt.Errorf("no %s and no device token: %v", client.TokenEnv, err)
		}
	}
	return client.Dial(state, tok, client.Options{Headers: env.dialHeaders})
}

// agentAbove finds a process above this one that one of this state dir's daemon's agents runs in: it started with an
// agent token for the same state dir. A `mesh` under it with no token of its own is that agent with its variable
// emptied, and must not fall back to the device token, which is the user's (DEVICE may do what an agent may not:
// answer a prompt meant for the user, change a secret's policy, open a shell). The user's own terminals, the app's
// shells and an adopted session have no such process above them. A check against a careless or one-line escalation:
// a process that leaves the agent's tree, or reads the token file, still gets round it (daemon/README.md, "Limits").
func agentAbove(state string) (int, bool) {
	want := sameDir(state)
	for _, p := range ancestorsOf() {
		e, err := environOf(p)
		if err != nil || e[client.TokenEnv] == "" {
			continue
		}
		if s := e[client.StateEnv]; s != "" && sameDir(s) == want {
			return p, true
		}
	}
	return 0, false
}

// noDeviceAbove finds a process above this one that meshd spawned for a headless turn (its environment carries
// NoDeviceEnv for this state dir): a `mesh` under it with no token of its own must not fall back to the device
// token, exactly as agentAbove refuses it for an agent's own session.
func noDeviceAbove(state string) (int, bool) {
	want := sameDir(state)
	for _, p := range ancestorsOf() {
		e, err := environOf(p)
		if err != nil || e[client.NoDeviceEnv] == "" {
			continue
		}
		if s := e[client.StateEnv]; s != "" && sameDir(s) != want {
			continue
		}
		return p, true
	}
	return 0, false
}

// environOf is proc.Environ; tests replace it.
var environOf = proc.Environ

// sameDir is a folder as compared: absolute, links resolved when it exists.
func sameDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Clean(dir)
}

func find(reg *registry.Registry, name string) *registry.Action {
	for _, a := range reg.Actions() {
		if a.CLI == name {
			return a
		}
	}
	return nil
}

func usage(w io.Writer, reg *registry.Registry, hand map[string]func(Env, []string) int) {
	fmt.Fprintln(w, "usage: mesh [--state <dir>] [--json <request>] <command> [flags]   (mesh help <command> for its flags)")
	fmt.Fprintln(w, "\ncommands:")
	for _, a := range reg.Actions() {
		fmt.Fprintf(w, "  %-14s %s\n", spoken(a.CLI), a.Summary)
	}
	names := make([]string, 0, len(hand))
	for n := range hand {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-14s\n", n)
	}
	fmt.Fprintln(w, "\nhow do I watch, talk to or approve an agent, or see what waits: mesh protocol how-do-i")
}

// command is one action's flag set over a dynamic request message.
type command struct {
	action *registry.Action
	flags  *flag.FlagSet
	req    *dynamicpb.Message
	env    Env
	state  string
	whole  string
	format string // text or json, for a command with a text form
	// The field flags, in the order given: applied after --json, so they override it wherever they stand. A list
	// field's first flag replaces the list --json gave; the next ones add to it.
	pending   []func()
	listSeen  map[protoreflect.FieldNumber]bool
	given     map[protoreflect.FieldNumber]bool // the fields a flag named
	stdinRead bool
	// meta: the write's mutation id and expiry, filled in unless given.
	mutationID string
	expiresIn  time.Duration
}

// FlagName is a field's flag: its proto name in kebab case.
func FlagName(f protoreflect.FieldDescriptor) string {
	return strings.ReplaceAll(string(f.Name()), "_", "-")
}

// fieldFlag sets one field. A bool field is a switch: --peek means true, --peek=false false.
type fieldFlag struct {
	c *command
	f protoreflect.FieldDescriptor
}

func (v fieldFlag) String() string { return "" }
func (v fieldFlag) IsBoolFlag() bool {
	return v.f != nil && v.f.Kind() == protoreflect.BoolKind && !v.f.IsList()
}
func (v fieldFlag) Set(s string) error {
	// Parsed once, now (so a bad value is reported at its flag, and `@-` reads stdin once), applied after --json.
	val, err := v.c.value(v.f, s)
	if err != nil {
		return err
	}
	v.c.given[v.f.Number()] = true
	v.c.pending = append(v.c.pending, func() { v.c.set(v.f, val) })
	return nil
}

func newCommand(a *registry.Action, env Env, state string) *command {
	c := &command{action: a, req: dynamicpb.NewMessage(a.Method.Input()), env: env, state: state, listSeen: map[protoreflect.FieldNumber]bool{},
		given: map[protoreflect.FieldNumber]bool{}, flags: flag.NewFlagSet("mesh "+a.CLI, flag.ContinueOnError)}
	// The flag package would print its error and the usage itself; Main prints the error once instead.
	c.flags.SetOutput(io.Discard)
	c.flags.Usage = func() {}
	c.flags.StringVar(&c.state, "state", state, "the daemon's state dir (or $"+client.StateEnv+")")
	c.flags.StringVar(&c.whole, "json", "", "the whole request as JSON; the other flags override its fields (a repeated field's first flag replaces its list)")
	if hasText(a.CLI) {
		c.flags.StringVar(&c.format, "format", "text", "text (short, for reading) or json (the whole response)")
	}
	fields := a.Method.Input().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		if a.Write && f.Name() == "meta" && f.Kind() == protoreflect.MessageKind {
			c.flags.StringVar(&c.mutationID, "mutation-id", "", "the write's id: a retry with the same id runs once (default: a new one)")
			c.flags.DurationVar(&c.expiresIn, "expires-in", 0, "refuse the write if it reaches the daemon later than this")
			continue
		}
		c.flags.Var(fieldFlag{c: c, f: f}, FlagName(f), flagHelp(f))
	}
	return c
}

// usage prints the command's summary and its flags.
func (c *command) usage(w io.Writer) {
	arg := ""
	if f := positionalField(c.action.Method.Input()); f != nil {
		if f.IsList() {
			arg = " [<" + string(f.Name()) + ">...]"
		} else {
			arg = " [<" + string(f.Name()) + ">]"
		}
	}
	if extra := extraArgsField(c.action.Method.Input()); extra != nil {
		arg += " [-- <" + string(extra.Name()) + ">...]"
	}
	fmt.Fprintf(w, "usage: mesh %s%s [flags]\n  %s\n", spoken(c.action.CLI), arg, c.action.Summary)
	fmt.Fprintln(w, "  A text flag's value starting with @ reads a file (@- stdin); @@ starts it with a literal @.")
	c.flags.SetOutput(w)
	c.flags.PrintDefaults()
	c.flags.SetOutput(io.Discard)
}

// flagHelp is a flag's help: the schema's comment on the field, then what value it takes.
func flagHelp(f protoreflect.FieldDescriptor) string {
	if doc := v1.FieldDocs[string(f.FullName())]; doc != "" {
		// Text and switches need no word on the value: usage says once what a text flag's @ does.
		k := f.Kind()
		switch {
		case k == protoreflect.BoolKind && !f.IsList(), (k == protoreflect.StringKind || k == protoreflect.BytesKind) && !f.IsList():
			return doc
		case k == protoreflect.StringKind || k == protoreflect.BytesKind: // a repeated text flag
			return doc + " (repeatable)"
		}
		return doc + " (" + describe(f) + ")"
	}
	return describe(f)
}

func describe(f protoreflect.FieldDescriptor) string {
	var kind string
	switch {
	case f.Enum() != nil:
		vals := f.Enum().Values()
		names := make([]string, 0, vals.Len())
		for i := 1; i < vals.Len(); i++ {
			names = append(names, enumShort(f.Enum(), vals.Get(i)))
		}
		kind = "one of " + strings.Join(names, ", ")
	case isValue(f):
		kind = "a JSON value; bare text that is not JSON is a string"
	case f.Kind() == protoreflect.MessageKind:
		kind = "JSON " + string(f.Message().Name())
	case f.Kind() == protoreflect.BoolKind:
		kind = "a switch"
	case f.Kind() == protoreflect.StringKind || f.Kind() == protoreflect.BytesKind:
		kind = "text; @file reads a file, @- stdin, @@ starts it with a literal @"
	default:
		kind = f.Kind().String()
	}
	if f.IsList() {
		kind += " (repeatable)"
	}
	return kind
}

// enumShort is an enum value's name without its type prefix, lowercased: AGENT_ROLE_WORKER → worker.
func enumShort(e protoreflect.EnumDescriptor, v protoreflect.EnumValueDescriptor) string {
	prefix := strings.ToUpper(strings.ReplaceAll(registry.Kebab(string(e.Name())), "-", "_")) + "_"
	return strings.ToLower(strings.TrimPrefix(string(v.Name()), prefix))
}

// atHint is appended to a failed `@` read: the rule and its escape.
const atHint = "an argument starting with @ reads a file (@- reads stdin); start it with @@ for a literal @"

// text is a text flag's value: `@-` is stdin (once), `@<path>` a file, `@@…` a literal `@…`; a bare `@` and
// anything not starting with `@` is itself.
func (c *command) text(v string) (string, error) {
	if len(v) < 2 || v[0] != '@' {
		return v, nil
	}
	if rest, ok := strings.CutPrefix(v, "@@"); ok {
		return "@" + rest, nil
	}
	if v == "@-" {
		if c.stdinRead {
			return "", errors.New("stdin (@-) is given for two fields: it can be read once")
		}
		c.stdinRead = true
		b, err := io.ReadAll(c.env.Stdin)
		return string(b), err
	}
	b, err := os.ReadFile(v[1:])
	if err != nil {
		return "", fmt.Errorf("%w (%s)", err, atHint)
	}
	return string(b), nil
}

// isValue reports whether a field is a google.protobuf.Value, which holds any JSON.
func isValue(f protoreflect.FieldDescriptor) bool {
	return f.Kind() == protoreflect.MessageKind && f.Message().FullName() == "google.protobuf.Value"
}

func (c *command) value(f protoreflect.FieldDescriptor, v string) (protoreflect.Value, error) {
	switch f.Kind() {
	case protoreflect.StringKind:
		s, err := c.text(v)
		return protoreflect.ValueOfString(s), err
	case protoreflect.BytesKind:
		s, err := c.text(v)
		return protoreflect.ValueOfBytes([]byte(s)), err
	case protoreflect.BoolKind:
		b, err := strconv.ParseBool(v)
		return protoreflect.ValueOfBool(b), err
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		n, err := strconv.ParseInt(v, 10, 32)
		return protoreflect.ValueOfInt32(int32(n)), err
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		n, err := strconv.ParseInt(v, 10, 64)
		return protoreflect.ValueOfInt64(n), err
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		n, err := strconv.ParseUint(v, 10, 32)
		return protoreflect.ValueOfUint32(uint32(n)), err
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		n, err := strconv.ParseUint(v, 10, 64)
		return protoreflect.ValueOfUint64(n), err
	case protoreflect.EnumKind:
		vals := f.Enum().Values()
		for i := 0; i < vals.Len(); i++ {
			ev := vals.Get(i)
			if strings.EqualFold(v, string(ev.Name())) || strings.EqualFold(v, enumShort(f.Enum(), ev)) {
				return protoreflect.ValueOfEnum(ev.Number()), nil
			}
		}
		return protoreflect.Value{}, fmt.Errorf("%q is not %s", v, describe(f))
	case protoreflect.MessageKind:
		m := dynamicpb.NewMessage(f.Message())
		if err := protojson.Unmarshal([]byte(v), m); err != nil {
			// Text that starts like JSON (a list, an object, a quoted string) is a JSON typo, not a string.
			if !isValue(f) || strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{") || strings.HasPrefix(v, `"`) {
				return protoreflect.Value{}, err
			}
			// A google.protobuf.Value is any JSON; text that isn't JSON is the string it spells (a setting's
			// `sonnet`, no quotes needed; `'"5"'` is the string 5, and `5` the number).
			s, terr := c.text(v)
			if terr != nil {
				return protoreflect.Value{}, terr
			}
			quoted, _ := json.Marshal(s)
			m = dynamicpb.NewMessage(f.Message())
			if err := protojson.Unmarshal(quoted, m); err != nil {
				return protoreflect.Value{}, err
			}
		}
		return protoreflect.ValueOfMessage(m), nil
	}
	return protoreflect.Value{}, fmt.Errorf("fields of kind %s can only be set with --json", f.Kind())
}

func (c *command) set(f protoreflect.FieldDescriptor, val protoreflect.Value) {
	if f.IsList() {
		if !c.listSeen[f.Number()] {
			c.listSeen[f.Number()] = true
			c.req.Clear(f)
		}
		c.req.Mutable(f).List().Append(val)
	} else {
		c.req.Set(f, val)
	}
}

// parse reads the flags into the request: --json first, then every field flag in the order given, so the
// flags override the JSON wherever they stand.
func (c *command) parse(args []string) (*dynamicpb.Message, error) {
	// The one argument that isn't a flag is the agent the command acts on (see positionalField), wherever it
	// stands among the flags: `mesh send parent --type done`, `mesh approve --tier mid <agent>`. For repeated
	// positional fields (such as `mesh tools add <names...>`), every non-flag argument appends to the list.
	pos := positionalField(c.action.Method.Input())
	extraField := extraArgsField(c.action.Method.Input())
	var words, extraArgs []string
	for {
		if err := c.flags.Parse(args); err != nil {
			return nil, err
		}
		if c.flags.NArg() == 0 {
			break
		}
		parsedN := len(args) - c.flags.NArg()
		if extraField != nil && parsedN > 0 && args[parsedN-1] == "--" {
			extraArgs = append(extraArgs, c.flags.Args()...)
			break
		}
		if pos == nil || (!pos.IsList() && len(words) > 0) {
			return nil, fmt.Errorf("unexpected argument %q: every field is a flag (mesh help %s)", c.flags.Arg(0), c.action.CLI)
		}
		words, args = append(words, c.flags.Arg(0)), c.flags.Args()[1:]
	}
	if len(extraArgs) > 0 {
		c.given[extraField.Number()] = true
		c.pending = append(c.pending, func() {
			for _, ea := range extraArgs {
				c.set(extraField, protoreflect.ValueOfString(ea))
			}
		})
	}
	if len(words) > 0 {
		if c.given[pos.Number()] && !pos.IsList() {
			return nil, fmt.Errorf("%s is given twice, as an argument and as --%s", pos.Name(), FlagName(pos))
		}
		c.pending = append(c.pending, func() {
			for _, w := range words {
				c.set(pos, protoreflect.ValueOfString(w))
			}
		})
	}
	if c.whole != "" {
		if err := protojson.Unmarshal([]byte(c.whole), c.req); err != nil {
			return nil, fmt.Errorf("--json: %w", err)
		}
	}
	for _, apply := range c.pending {
		apply()
	}
	hostSet := false
	if hf := c.action.Method.Input().Fields().ByName("host"); hf != nil && c.req.Has(hf) {
		hostSet = c.req.Get(hf).String() != ""
	}
	fields := c.action.Method.Input().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		if hostSet && f.Name() == "repo" {
			continue // the host running the work resolves the repo: a path or repos.dir name there, not here
		}
		if !isPathField(f) || !c.req.Has(f) {
			continue
		}
		resolved := func(val string) string {
			if isRepoNameField(f) && repoarg.IsBareName(val) && !localRepo(val, c.env) {
				return val // a name for the daemon to look up in its `repos.dir` setting
			}
			if isRepoNameField(f) && repoarg.IsOwnerName(val) && !localRepo(val, c.env) {
				return val // an owner/repo shape for the daemon to match against its repos.dir remotes
			}
			return resolveCLIPath(val, c.env)
		}
		if !f.IsList() {
			c.req.Set(f, protoreflect.ValueOfString(resolved(c.req.Get(f).String())))
			continue
		}
		list := c.req.Mutable(f).List()
		for i := range list.Len() {
			list.Set(i, protoreflect.ValueOfString(resolved(list.Get(i).String())))
		}
	}
	if c.action.Write {
		f := c.action.Method.Input().Fields().ByName("meta")
		meta := c.req.Mutable(f).Message()
		mfs := meta.Descriptor().Fields()
		switch {
		case c.mutationID != "":
			meta.Set(mfs.ByName("mutation_id"), protoreflect.ValueOfString(c.mutationID))
		case !meta.Has(mfs.ByName("mutation_id")):
			meta.Set(mfs.ByName("mutation_id"), protoreflect.ValueOfString(uuid.NewString()))
		}
		if c.expiresIn > 0 {
			ts := timestamppb.New(time.Now().Add(c.expiresIn))
			meta.Set(mfs.ByName("expires_at"), protoreflect.ValueOfMessage(ts.ProtoReflect()))
		}
	}
	return c.req, nil
}

var cliURLRE = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*://|[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:)`)

func isPathField(f protoreflect.FieldDescriptor) bool {
	if f.Kind() != protoreflect.StringKind {
		return false
	}
	fopts, _ := f.Options().(*descriptorpb.FieldOptions)
	return fopts != nil && proto.HasExtension(fopts, v1.E_Path) && proto.GetExtension(fopts, v1.E_Path).(bool)
}

// isRepoNameField marks a path field that may hold a bare repo name (`(agentmesh.v1.repo_name)`).
func isRepoNameField(f protoreflect.FieldDescriptor) bool {
	fopts, _ := f.Options().(*descriptorpb.FieldOptions)
	return fopts != nil && proto.HasExtension(fopts, v1.E_RepoName) && proto.GetExtension(fopts, v1.E_RepoName).(bool)
}

// localRepo reports whether a repo of that name is in the working directory (a folder with its own .git: a
// plain subfolder of the repo the caller is in is not one): then it is the repo meant, as it was before names
// existed, and `repos.dir` isn't consulted.
func localRepo(name string, env Env) bool {
	getwd := env.Getwd
	if getwd == nil {
		getwd = os.Getwd
	}
	wd, err := getwd()
	if err != nil || wd == "" {
		return true
	}
	_, err = os.Stat(filepath.Join(wd, name, ".git")) // a directory, or a file in a worktree
	return err == nil
}

func resolveCLIPath(s string, env Env) string {
	if strings.TrimSpace(s) == "" || strings.HasPrefix(s, "-") || cliURLRE.MatchString(s) {
		return s
	}
	if s == "~" || strings.HasPrefix(s, "~/") {
		home := ""
		if env.Getenv != nil {
			home = env.Getenv("HOME")
		}
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			s = filepath.Join(home, strings.TrimPrefix(s, "~"))
		}
	}
	if !filepath.IsAbs(s) {
		getwd := env.Getwd
		if getwd == nil {
			getwd = os.Getwd
		}
		if wd, err := getwd(); err == nil && wd != "" {
			s = filepath.Join(wd, s)
		}
	}
	return filepath.Clean(s)
}

// positionalField is the field a command's bare argument(s) fill: a repeated `names` list, else singular `to`,
// `agent`, `mode` or `thing` when present.
func positionalField(md protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	if f := md.Fields().ByName("names"); f != nil && f.Kind() == protoreflect.StringKind && f.IsList() {
		return f
	}
	for _, name := range []protoreflect.Name{"to", "agent", "mode", "thing"} {
		if f := md.Fields().ByName(name); f != nil && f.Kind() == protoreflect.StringKind && !f.IsList() {
			return f
		}
	}
	return nil
}

// extraArgsField returns the repeated string `extra_args` field when present, populated from arguments after `--`.
func extraArgsField(md protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	if f := md.Fields().ByName("extra_args"); f != nil && f.Kind() == protoreflect.StringKind && f.IsList() {
		return f
	}
	return nil
}

// initDynamic makes connect allocate dynamic messages of the method's types.
func initDynamic(spec connect.Spec, msg any) error {
	m, ok := msg.(*dynamicpb.Message)
	if !ok {
		return nil
	}
	md, ok := spec.Schema.(protoreflect.MethodDescriptor)
	if !ok {
		return fmt.Errorf("no method schema for %s", spec.Procedure)
	}
	if spec.IsClient {
		*m = *dynamicpb.NewMessage(md.Output())
	} else {
		*m = *dynamicpb.NewMessage(md.Input())
	}
	return nil
}

var (
	pretty  = protojson.MarshalOptions{Multiline: true, Indent: "  "}
	compact = protojson.MarshalOptions{}
)

// call runs the action. A unary response is printed as indented JSON (or in its short text form, when text is set); a stream prints one JSON object per
// line as it arrives, until the daemon ends it.
func call(ctx context.Context, conn *client.Conn, env Env, a *registry.Action, req *dynamicpb.Message, text bool) error {
	out, errOut := termSafe{env.Stdout}, termSafe{env.Stderr}
	c := connect.NewClient[dynamicpb.Message, dynamicpb.Message](conn.HTTP, client.BaseURL+a.Procedure,
		connect.WithSchema(a.Method), connect.WithResponseInitializer(initDynamic),
		connect.WithInterceptors(auth.ClientToken(conn.Token)))
	if a.Streaming() {
		stream, err := c.CallServerStream(ctx, connect.NewRequest(req))
		if err != nil {
			return err
		}
		defer stream.Close()
		var st streamState
		for stream.Receive() {
			if text {
				if err := renderStream(a.CLI, stream.Msg(), out, &st); err != nil {
					return err
				}
				continue
			}
			b, err := compact.Marshal(stream.Msg())
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s\n", b)
		}
		return stream.Err()
	}
	res, err := c.CallUnary(ctx, connect.NewRequest(req))
	if err != nil {
		return err
	}
	// What the daemon wants a root to know about its own context (`mesh brief`, design §15): on stderr, so the
	// response on stdout stays what a script reads.
	if hint := res.Header().Get(HintHeader); hint != "" {
		fmt.Fprintf(errOut, "mesh: %s (see ORCHESTRATE.md, \"Notes and your own context\")\n", hint)
	}
	if a.CLI == "connector-call" && text {
		if as := res.Msg.Get(res.Msg.Descriptor().Fields().ByName("account")).String(); as != "" {
			fmt.Fprintf(errOut, "(as %s)\n", as) // off stdout, which stays the service's answer alone
		}
	}
	if text {
		if a.CLI == "open" {
			raw, err := proto.Marshal(res.Msg)
			if err != nil {
				return err
			}
			var openRes v1.OpenAgentResponse
			if err := proto.Unmarshal(raw, &openRes); err != nil {
				return err
			}
			// A re-attach after the daemon restarted needs a fresh one-use ticket: ask again, as the first call did.
			redo := func(ctx context.Context) (*v1.OpenAgentResponse, error) {
				again, err := c.CallUnary(ctx, connect.NewRequest(req))
				if err != nil {
					return nil, err
				}
				raw, err := proto.Marshal(again.Msg)
				if err != nil {
					return nil, err
				}
				var r v1.OpenAgentResponse
				if err := proto.Unmarshal(raw, &r); err != nil {
					return nil, err
				}
				return &r, nil
			}
			return runOpen(ctx, conn, &openRes, env, redo)
		}
		return renderText(a.CLI, res.Msg, out)
	}
	// Hello carries the caller's own relay client token for a move: it is for the stored route, never for display.
	if a.CLI == "hello" {
		if fd := res.Msg.ProtoReflect().Descriptor().Fields().ByName("relay_client_token"); fd != nil {
			res.Msg.ProtoReflect().Clear(fd)
		}
	}
	b, err := pretty.Marshal(res.Msg)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s\n", b)
	return nil
}

// Request builds an action's request from flags, for tests.
func Request(a *registry.Action, args []string) (proto.Message, error) {
	m, err := newCommand(a, Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard,
		Getenv: func(string) string { return "" }}, "").parse(args)
	if err != nil {
		return nil, err
	}
	return m, nil
}
