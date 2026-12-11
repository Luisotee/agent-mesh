package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"golang.org/x/term"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
)

// `mesh secret set` and `mesh secret run` are written by hand: a value is read with no echo (never from a flag,
// which would sit in the process list), and a program's output and exit code are streamed. The rest of `mesh secret`
// (list, policy, rm) and `mesh ssh-key` are the registry's.

const (
	secretMaxRead     = 64 << 10
	secretInputMax    = 1 << 20 // one file given to the program with --input
	secretInputsMax   = 8 << 20 // all of a run's input files
	secretInputsCount = 8       // input files in all
)

// secretHand reports whether the command is one of the two hand-written secret commands, and runs it.
func secretHand(env Env, state string, args []string) (int, bool) {
	// `secret-set` and `secret-run` are the registry's names for the same two commands: they must reach the hand-written
	// ones too, or the generic parser would take the value as a flag.
	switch {
	case len(args) >= 1 && args[0] == "secret-set":
		return SecretSet(env, state, args[1:]), true
	case len(args) >= 1 && args[0] == "secret-run":
		return SecretRun(env, state, args[1:]), true
	case len(args) >= 2 && args[0] == "secret" && args[1] == "set":
		return SecretSet(env, state, args[2:]), true
	case len(args) >= 2 && args[0] == "secret" && args[1] == "run":
		return SecretRun(env, state, args[2:]), true
	}
	return 0, false
}

// helpOfSecretHand turns `help secret set`, `help secret-set` (and run) into the hand-written command asked for its usage.
func helpOfSecretHand(args []string) []string {
	switch {
	case len(args) >= 2 && args[0] == "secret" && (args[1] == "set" || args[1] == "run"):
		return []string{"secret", args[1], "-h"}
	case len(args) >= 1 && (args[0] == "secret-set" || args[0] == "secret-run"):
		return []string{args[0], "-h"}
	}
	return nil
}

// fillSecretRequestDir defaults `mesh secret request` without --dir to the caller's working directory, the
// directory `mesh secret run` from there will send, so the grant matches the run. An explicit --dir (even empty,
// for the scratch directory) is left alone, as is a dir given in --json (even "dir":"", for the scratch
// directory: protojson reports no presence for an empty scalar, so the key is read from the JSON text).
func fillSecretRequestDir(env Env, req proto.Message, given map[protoreflect.FieldNumber]bool, whole string) {
	m := req.ProtoReflect()
	dirF := m.Descriptor().Fields().ByName("dir")
	if dirF == nil || given[dirF.Number()] || m.Get(dirF).String() != "" || jsonDirGiven(whole) {
		return
	}
	getwd := env.Getwd
	if getwd == nil {
		getwd = os.Getwd
	}
	wd, err := getwd()
	if err != nil || strings.TrimSpace(wd) == "" {
		return
	}
	m.Set(dirF, protoreflect.ValueOfString(filepath.Clean(wd)))
}

// jsonDirGiven reports whether the --json text names the dir field at all (its proto json_name is "dir" too).
func jsonDirGiven(whole string) bool {
	if strings.TrimSpace(whole) == "" {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(whole), &obj); err != nil {
		return false
	}
	_, ok := obj["dir"]
	return ok
}

// readHidden reads a value: with no echo from a terminal, else all of stdin.
func readHidden(env Env, prompt string) ([]byte, error) {
	if f, ok := env.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(env.Stderr, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(env.Stderr)
		return b, err
	}
	b, err := io.ReadAll(io.LimitReader(env.Stdin, secretMaxRead+1))
	if len(b) > secretMaxRead {
		return nil, fmt.Errorf("the value is longer than %d bytes", secretMaxRead)
	}
	return b, err
}

// SecretSet stores a secret on the home host: `mesh secret set --name N --kind ssh_key|file|env`, the value typed
// with no echo or piped on stdin, or --from-file / --from-scan.
func SecretSet(env Env, state string, args []string) int {
	fs := flag.NewFlagSet("mesh secret set", flag.ContinueOnError)
	st := fs.String("state", state, "the daemon's state dir")
	name := fs.String("name", "", "the secret's name: lowercase letters, digits and dashes")
	kind := fs.String("kind", "", "ssh_key, file, env or sudo (a host's sudo password, for mesh ssh --sudo)")
	about := fs.String("about", "", "one line: what it is for")
	fromFile := fs.String("from-file", "", "read the value from this file of this host (an ssh key's file)")
	fromScan := fs.String("from-scan", "", "the candidate of a scan: <scan id>:<n>, as `mesh knowledge scan` printed it")
	source := fs.String("source", "", "where it was imported from, to remember")
	askPass := fs.Bool("passphrase", false, "the ssh key file is protected: ask for its passphrase (no echo)")
	mutation := fs.String("mutation-id", "", "the write's id: a retry with the same id runs once")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: mesh secret set --name <name> --kind ssh_key|file|env|sudo [--about <line>] [--from-file <path> | --from-scan <scan>:<n>] [--passphrase]\nWithout --from-file or --from-scan the value is typed with no echo, or read from stdin. It is never a flag.")
		fs.PrintDefaults()
	}
	if code, done := parseHand(fs, args, env); done {
		return code
	}
	if fs.NArg() > 0 || *name == "" || *kind == "" {
		fmt.Fprintln(env.Stderr, "mesh secret set: give --name and --kind (mesh help secret set)")
		return ExitUsage
	}
	if *fromFile != "" && *fromScan != "" {
		fmt.Fprintln(env.Stderr, "mesh secret set: give --from-file or --from-scan, not both")
		return ExitUsage
	}
	req := &v1.SetSecretRequest{Name: *name, Kind: *kind, About: *about, Source: *source, FromScan: *fromScan,
		Meta: &v1.RequestMeta{MutationId: *mutation}}
	if req.Meta.MutationId == "" {
		req.Meta.MutationId = uuid.NewString()
	}
	if *fromFile != "" {
		req.FromFile = resolveCLIPath(*fromFile, env)
	}
	if *fromFile == "" && *fromScan == "" {
		v, err := readHidden(env, "Value for "+*name+" (hidden): ")
		if err != nil {
			fmt.Fprintln(env.Stderr, "mesh secret set:", err)
			return ExitError
		}
		req.Value = v
	}
	if *askPass {
		if f, ok := env.Stdin.(*os.File); !ok || !term.IsTerminal(int(f.Fd())) {
			fmt.Fprintln(env.Stderr, "mesh secret set: --passphrase asks on a terminal")
			return ExitUsage
		}
		p, err := readHidden(env, "Passphrase of the key (hidden): ")
		if err != nil {
			fmt.Fprintln(env.Stderr, "mesh secret set:", err)
			return ExitError
		}
		req.Passphrase = p
	}
	defer func() {
		for _, b := range [][]byte{req.Value, req.Passphrase} {
			for i := range b {
				b[i] = 0
			}
		}
	}()
	if *st == "" {
		fmt.Fprintln(env.Stderr, "mesh: give --state or $"+client.StateEnv)
		return ExitUsage
	}
	conn, err := dialAs(env, *st)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh:", err)
		return ExitError
	}
	resp, err := conn.Mesh.SetSecret(context.Background(), connect.NewRequest(req))
	if err != nil {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh secret set: %v\n", err)
		return ExitError
	}
	s := resp.Msg.Secret
	out := termSafe{env.Stdout}
	fmt.Fprintf(out, "stored %s (%s)", s.GetName(), s.GetKind())
	if s.GetFingerprint() != "" {
		fmt.Fprintf(out, ", key %s", s.GetFingerprint())
	}
	fmt.Fprintln(out)
	if resp.Msg.Note != "" {
		fmt.Fprintln(out, resp.Msg.Note)
	}
	return ExitOK
}

// inputsFlag collects `mesh secret run --input <path>`, given more than once.
type inputsFlag []string

func (f *inputsFlag) String() string { return strings.Join(*f, ",") }
func (f *inputsFlag) Set(s string) error {
	*f = append(*f, s)
	return nil
}

// readInputFile reads one --input file, bounded: the daemon refuses a larger one anyway, but this keeps a slip from
// pulling a huge file into memory.
func readInputFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, secretInputMax+1))
	if err != nil {
		return nil, err
	}
	if len(b) > secretInputMax {
		return nil, fmt.Errorf("the input file %s is over %d bytes", path, secretInputMax)
	}
	return b, nil
}

// SecretRun runs a program the secret allows, on the home host, and relays its redacted output and exit code:
// `mesh secret run --name oci -- /usr/bin/oci iam region list`, or the short form `mesh secret run oci -- /usr/bin/oci ...`
// (one bare word before -- is the name; the same word given with --name is accepted too).
func SecretRun(env Env, state string, args []string) int {
	own := args
	var prog []string
	for i, a := range args {
		if a == "--" {
			own, prog = args[:i], args[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("mesh secret run", flag.ContinueOnError)
	st := fs.String("state", state, "the daemon's state dir")
	name := fs.String("name", "", "the secret to run the program with")
	var inputs inputsFlag
	fs.Var(&inputs, "input", "a file to write into the program's input directory (paths in AGENT_MESH_INPUTS), by its base name (repeatable)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: mesh secret run <secret> [--input <path>]... -- <absolute path of a program the secret allows> [args]\n       mesh secret run --name <secret> [--input <path>]... -- <absolute path of a program the secret allows> [args]\nThe program runs on this host, in the current directory, when the secret allows this host (see `mesh secret request`); else it runs on the home host in a scratch directory, with any --input files in an in/ directory under it (neither its HOME nor its working directory), their paths in AGENT_MESH_INPUTS; its output comes back with the value hidden.")
		fs.PrintDefaults()
	}
	if code, done := parseHand(fs, own, env); done {
		return code
	}
	if fs.NArg() > 1 || (fs.NArg() == 1 && *name != "" && fs.Arg(0) != *name) {
		fmt.Fprintln(env.Stderr, "mesh secret run: give one secret name, as <secret> or --name (not both, different), and the program after -- (mesh help secret run)")
		return ExitUsage
	}
	if fs.NArg() == 1 {
		*name = fs.Arg(0)
	}
	if *name == "" || len(prog) == 0 {
		fmt.Fprintln(env.Stderr, "mesh secret run: give the secret's name and the program after -- (mesh help secret run)")
		return ExitUsage
	}
	if *st == "" {
		fmt.Fprintln(env.Stderr, "mesh: give --state or $"+client.StateEnv)
		return ExitUsage
	}
	conn, err := dialAs(env, *st)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh:", err)
		return ExitError
	}
	req := &v1.RunWithSecretRequest{Name: *name, Argv: prog}
	if wd, werr := os.Getwd(); werr == nil && wd != "" {
		req.Dir = wd
	}
	if len(inputs) > secretInputsCount {
		fmt.Fprintf(env.Stderr, "mesh secret run: at most %d --input files, not %d\n", secretInputsCount, len(inputs))
		return ExitUsage
	}
	var total int
	for _, p := range inputs {
		b, err := readInputFile(p)
		if err != nil {
			fmt.Fprintf(env.Stderr, "mesh secret run: %v\n", err)
			return ExitError
		}
		total += len(b)
		if total > secretInputsMax {
			fmt.Fprintf(env.Stderr, "mesh secret run: the input files are over %d bytes together\n", secretInputsMax)
			return ExitError
		}
		req.Inputs = append(req.Inputs, &v1.SecretInput{Name: filepath.Base(p), Content: b})
	}
	stream, err := conn.Mesh.RunWithSecret(context.Background(), connect.NewRequest(req))
	if err != nil {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh secret run: %v\n", err)
		return ExitError
	}
	defer stream.Close()
	code := ExitError
	finished := false
	for stream.Receive() {
		m := stream.Msg()
		if len(m.Stdout) > 0 {
			_, _ = env.Stdout.Write(m.Stdout)
		}
		if len(m.Stderr) > 0 {
			_, _ = env.Stderr.Write(m.Stderr)
		}
		if m.Done {
			finished = true
			if m.Error != "" {
				fmt.Fprintf(termSafe{env.Stderr}, "mesh secret run: %s\n", m.Error)
			}
			if m.ExitCode >= 0 && m.ExitCode < 256 {
				code = int(m.ExitCode)
			}
		}
	}
	if err := stream.Err(); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh secret run: %v\n", err)
		return ExitError
	}
	if !finished {
		fmt.Fprintln(env.Stderr, "mesh secret run: the stream ended before the program finished")
		return ExitError
	}
	return code
}
