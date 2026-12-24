// Package say writes the daemon's texts that the apps show translated: a notification's title and body. The daemon
// sends them in English, as before; an app matches one against its template and shows its own language's, with the
// same values in it (docs/languages.md). scripts/lang.py reads the templates from the calls, so each is written out in
// its call, with a `{name}` where a value goes. What agents read is plain English and does not come through here.
package say

import (
	"fmt"
	"regexp"
	"strconv"
)

var placeholder = regexp.MustCompile(`\{\w+\}`)

// Say is template with args in its placeholders, in the order they first appear.
func Say(template string, args ...any) string {
	return fill(template, map[string]string{}, args)
}

// N is the singular or the plural of a counted text, with n in its `{n}`.
func N(one, other string, n int, args ...any) string {
	template := other
	if n == 1 {
		template = one
	}
	return fill(template, map[string]string{"{n}": strconv.Itoa(n)}, args)
}

func fill(template string, named map[string]string, args []any) string {
	return placeholder.ReplaceAllStringFunc(template, func(name string) string {
		if value, ok := named[name]; ok {
			return value
		}
		if len(args) == 0 {
			return name
		}
		named[name], args = fmt.Sprint(args[0]), args[1:]
		return named[name]
	})
}
