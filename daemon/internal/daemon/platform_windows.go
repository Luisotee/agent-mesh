//go:build windows

package daemon

import (
	"io/fs"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// isWindows is true in the Windows build.
const isWindows = true

// diskSpace is the volume holding path in bytes: its size, what is free, and what of that the user may use.
func diskSpace(path string) (total, free, avail float64, ok bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, 0, false
	}
	var a, t, f uint64
	if err := windows.GetDiskFreeSpaceEx(p, &a, &t, &f); err != nil {
		return 0, 0, 0, false
	}
	return float64(t), float64(f), float64(a), true
}

// hardlinkKey is never found on Windows: a size walk counts a hard-linked file at each of its names (a pnpm store
// linked into worktrees is counted more than once).
func hardlinkKey(fs.FileInfo) ([2]uint64, bool) { return [2]uint64{}, false }

// ownedBy is true on Windows: the folders it is asked about are under the user's own temp folder, which no one else
// writes.
func ownedBy(fs.FileInfo, int) bool { return true }

// accessTime is when the file was last read, as far as the file system says (NTFS may update it lazily, or not).
func accessTime(fi fs.FileInfo) (time.Time, bool) {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(0, d.LastAccessTime.Nanoseconds()), true
}

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

// memoryStatusEx is MEMORYSTATUSEX.
type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

// hostMemInfo is the system's memory counters in /proc/meminfo's fields, in kB: the commit limit beyond physical
// memory stands for swap (the page file).
func hostMemInfo() map[string]int64 {
	st := memoryStatusEx{}
	st.length = uint32(unsafe.Sizeof(st))
	if r, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st))); r == 0 {
		return nil
	}
	sub := func(a, b uint64) int64 {
		if a < b {
			return 0
		}
		return int64((a - b) / 1024)
	}
	return map[string]int64{
		"MemTotal":     int64(st.totalPhys / 1024),
		"MemAvailable": int64(st.availPhys / 1024),
		"SwapTotal":    sub(st.totalPageFile, st.totalPhys),
		"SwapFree":     sub(st.availPageFile, st.availPhys),
	}
}

// platformEnv is what an agent and a shell inherit besides inheritedEnv: the variables Windows programs expect from
// their session (a program started without SystemRoot can't even load its DLLs), and its user folders.
var platformEnv = []string{"SystemRoot", "SystemDrive", "windir", "COMSPEC", "PATHEXT", "PSModulePath",
	"USERPROFILE", "USERNAME", "USERDOMAIN", "COMPUTERNAME", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA",
	"ProgramData", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "CommonProgramFiles", "CommonProgramFiles(x86)",
	"CommonProgramW6432", "PUBLIC", "ALLUSERSPROFILE", "TEMP", "TMP", "OS", "NUMBER_OF_PROCESSORS",
	"PROCESSOR_ARCHITECTURE", "PROCESSOR_IDENTIFIER", "OneDrive"}

// shellArgv is a project shell on Windows: PowerShell 7 (pwsh) when it is installed, else Windows PowerShell.
func shellArgv() []string {
	for _, sh := range []string{"pwsh.exe", "powershell.exe"} {
		if p, err := exec.LookPath(sh); err == nil {
			return []string{p, "-NoLogo"}
		}
	}
	return []string{"cmd.exe"}
}
