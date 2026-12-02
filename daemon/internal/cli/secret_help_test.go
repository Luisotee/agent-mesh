package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestHelpOfTheSecretHandCommandsIsTheirOwnUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"help", "secret", "set"}, {"help", "secret-set"}} {
		var out, errb bytes.Buffer
		Main(args, Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Getenv: func(string) string { return "" }}, nil)
		all := out.String() + errb.String()
		if !strings.Contains(all, "It is never a flag") || strings.Contains(all, "-value") {
			t.Errorf("%v: %s", args, all)
		}
	}
}
