//go:build windows

package daemon

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// diskCase is a clean absolute path with an upper-case drive letter and each folder that exists named as the disk has
// it (letter case, long names for short ones). Links are not followed: a project keeps the name the user gave it.
func diskCase(p string) string {
	vol := filepath.VolumeName(p)
	rest := strings.Trim(p[len(vol):], `\`)
	if len(vol) == 2 {
		vol = strings.ToUpper(vol)
	}
	out := vol + `\`
	if rest == "" {
		return out
	}
	parts := strings.Split(rest, `\`)
	for i, part := range parts {
		name, ok := diskName(filepath.Join(out, part))
		if !ok {
			return filepath.Join(append([]string{out}, parts[i:]...)...)
		}
		out = filepath.Join(out, name)
	}
	return out
}

// diskName is the last part of an existing path as the disk has it.
func diskName(p string) (string, bool) {
	if strings.ContainsAny(p, "*?") { // a pattern to FindFirstFile, and no file's name
		return "", false
	}
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", false
	}
	var data windows.Win32finddata
	h, err := windows.FindFirstFile(u, &data)
	if err != nil {
		return "", false
	}
	_ = windows.FindClose(h)
	return windows.UTF16ToString(data.FileName[:]), true
}
