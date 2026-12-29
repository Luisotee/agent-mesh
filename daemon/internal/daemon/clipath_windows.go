//go:build windows

package daemon

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

// cliFolders are where the CLIs' own installers, npm and WinGet put their programs.
func cliFolders(home string) []string {
	var out []string
	if home != "" {
		for _, rel := range []string{`.local\bin`, `.grok\bin`, `.opencode\bin`, `.bun\bin`} {
			out = append(out, filepath.Join(home, rel))
		}
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		out = append(out, filepath.Join(local, `agy\bin`), filepath.Join(local, `Microsoft\WinGet\Links`))
	}
	if roaming := os.Getenv("APPDATA"); roaming != "" {
		out = append(out, filepath.Join(roaming, "npm"))
	}
	return out
}

// systemPathDirs is the Path Windows keeps for this machine and this user, as a program started now would get it: an
// installer changes it there, and a running process keeps the one it started with.
func systemPathDirs() []string {
	var out []string
	for _, k := range []struct {
		root registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{registry.CURRENT_USER, `Environment`},
	} {
		key, err := registry.OpenKey(k.root, k.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		v, _, err := key.GetStringValue("Path")
		key.Close()
		if err != nil {
			continue
		}
		if full, err := registry.ExpandString(v); err == nil {
			v = full
		}
		out = append(out, filepath.SplitList(v)...)
	}
	return out
}
