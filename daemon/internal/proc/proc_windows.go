//go:build windows

package proc

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows a process's identity is its pid plus its creation time (a FILETIME, 100 ns units since 1601), which
// stands in for Linux's start ticks: the pair never names two processes. There is no controlling terminal and no
// session: a terminal's processes are kept together by its job object (termhost), so the tty arguments and the
// session calls below have nothing to act on.

// ClockTicks is the unit Usage reports CPU time in: 100 per second, as on Linux.
const ClockTicks = 100

// filetimesPerTick is how many 100 ns FILETIME units make one ClockTicks tick.
const filetimesPerTick = 10_000_000 / ClockTicks

func open(pid int, access uint32) (windows.Handle, error) {
	if pid <= 0 {
		return 0, ErrGone
	}
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return 0, ErrGone
		}
		return 0, err
	}
	return h, nil
}

// alive reports whether a process handle's process still runs (a handle keeps an exited process's record).
func alive(h windows.Handle) bool {
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == 259 // STILL_ACTIVE
}

func times(h windows.Handle) (created, cpu uint64, err error) {
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return 0, 0, err
	}
	ft := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return ft(c), ft(k) + ft(u), nil
}

// StartTicks is a process's creation time (FILETIME units), its identity beside the pid.
func StartTicks(pid int) (uint64, error) {
	h, err := open(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	if !alive(h) {
		return 0, ErrGone
	}
	c, _, err := times(h)
	return c, err
}

// TTY is always 0: Windows has no controlling terminal.
func TTY(int) (uint64, error) { return 0, nil }

// GroupAlive is always false: Windows has no process groups on a terminal.
func GroupAlive(int, uint64) bool { return false }

// Same reports whether pid still is the process created at startTicks.
func Same(pid int, startTicks uint64) bool {
	t, err := StartTicks(pid)
	return err == nil && t == startTicks
}

// terminate ends one process. Windows has no signals to ask a process to stop: every signal but 0 (which only
// checks the process is there) ends it, with exit code 128+sig as a shell would report it.
func terminate(pid int, sig syscall.Signal) error {
	if sig == 0 {
		h, err := open(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION)
		if err != nil {
			return err
		}
		windows.CloseHandle(h)
		return nil
	}
	h, err := open(pid, windows.PROCESS_TERMINATE)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 128+uint32(sig)); err != nil && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return err
	}
	return nil
}

// SignalGroup ends the process pid and every descendant of it (Windows has no process groups; the tree by parent
// pid is the nearest thing), after checking pid is still the recorded process.
func SignalGroup(pid int, startTicks, _ uint64, sig syscall.Signal) error {
	if pid <= 4 || !Same(pid, startTicks) {
		return ErrGone
	}
	table, err := Table()
	if err != nil {
		return terminate(pid, sig)
	}
	tree := descendants(pid, startTicks, table)
	// Children first, so none is left to start more once its parent has gone.
	for i := len(tree) - 1; i >= 0; i-- {
		_ = terminate(tree[i], sig)
	}
	return nil
}

// descendants is Tree with Windows' pid reuse in mind: a parent pid is only a number, so a child counts only when it
// was created after its parent.
func descendants(pid int, startTicks uint64, table []Info) []int {
	start := map[int]uint64{pid: startTicks}
	children := map[int][]Info{}
	for _, p := range table {
		children[p.PPID] = append(children[p.PPID], p)
	}
	out, todo := []int{pid}, []int{pid}
	for len(todo) > 0 {
		p := todo[0]
		todo = todo[1:]
		for _, c := range children[p] {
			if _, seen := start[c.PID]; seen || c.StartTicks < start[p] {
				continue
			}
			start[c.PID] = c.StartTicks
			out = append(out, c.PID)
			todo = append(todo, c.PID)
		}
	}
	return out
}

// SignalSession does nothing on Windows: a terminal's background jobs are in its job object, which termhost ends.
func SignalSession(int, uint64, syscall.Signal) {}

// SignalSessionMembers does nothing on Windows (see SignalSession) and returns 0.
func SignalSessionMembers(int, uint64, syscall.Signal) int { return 0 }

// Signal ends one process (see terminate), after checking pid is still the recorded process.
func Signal(pid int, startTicks uint64, sig syscall.Signal) error {
	if pid <= 4 || !Same(pid, startTicks) {
		return ErrGone
	}
	return terminate(pid, sig)
}

type memoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// Usage is a process's working set in kB and the CPU time it has used, user plus kernel, in ClockTicks. Windows
// keeps no total for children it waited on, so a build that starts and ends between two samples is not seen.
func Usage(pid int) (rssKB, cpuTicks uint64, err error) {
	h, err := open(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION)
	if err != nil {
		return 0, 0, err
	}
	defer windows.CloseHandle(h)
	_, cpu, err := times(h)
	if err != nil {
		return 0, 0, err
	}
	m := memoryCounters{cb: uint32(unsafe.Sizeof(memoryCounters{}))}
	if r, _, e := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.cb)); r == 0 {
		return 0, 0, e
	}
	return uint64(m.workingSetSize) / 1024, cpu / filetimesPerTick, nil
}

// PPID is a process's parent pid, from a process snapshot. Windows doesn't reparent orphans: a parent that exited
// leaves a pid that may since name another process.
func PPID(pid int) (int, error) {
	var found int = -1
	err := snapshot(func(e *windows.ProcessEntry32) bool {
		if int(e.ProcessID) == pid {
			found = int(e.ParentProcessID)
			return false
		}
		return true
	})
	if err != nil {
		return 0, err
	}
	if found < 0 {
		return 0, ErrGone
	}
	return found, nil
}

func snapshot(each func(*windows.ProcessEntry32) bool) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if !each(&e) {
			return nil
		}
	}
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil
	}
	return err
}

// Table lists the processes in one snapshot. Argv comes from the process's command line and Cwd from its PEB; both
// are empty for a process this user can't open (another user's, a protected one), which keeps its pid and parent.
func Table() ([]Info, error) {
	var table []Info
	err := snapshot(func(e *windows.ProcessEntry32) bool {
		pid := int(e.ProcessID)
		if pid == 0 {
			return true
		}
		info := Info{PID: pid, PPID: int(e.ParentProcessID)}
		if h, err := open(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ); err == nil {
			info.StartTicks, _, _ = times(h)
			info.Argv = commandLine(h)
			if p, err := readParams(h); err == nil {
				info.Cwd = p.cwd
			}
			windows.CloseHandle(h)
		} else if h, err := open(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION); err == nil {
			info.StartTicks, _, _ = times(h)
			info.Argv = commandLine(h)
			windows.CloseHandle(h)
		}
		if len(info.Argv) == 0 {
			info.Argv = []string{windows.UTF16ToString(e.ExeFile[:])}
		}
		table = append(table, info)
		return true
	})
	return table, err
}

// commandLine is a process's argv, split from its command line the way the C runtime does.
func commandLine(h windows.Handle) []string {
	buf := make([]byte, 4096)
	for {
		var n uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n)
		if err == nil {
			s := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			if s.Buffer == nil || s.Length == 0 {
				return nil
			}
			line := windows.UTF16ToString(unsafe.Slice(s.Buffer, s.Length/2))
			argv, err := windows.DecomposeCommandLine(line)
			if err != nil {
				return []string{line}
			}
			return argv
		}
		if !errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) || int(n) <= len(buf) || n > 1<<20 {
			return nil
		}
		buf = make([]byte, n)
	}
}

type params struct {
	cwd     string
	environ []uint16
}

// readParams reads a process's current directory and environment out of its PEB (the same user's process, same
// bitness: the daemon is built for the machine's own architecture).
func readParams(h windows.Handle) (params, error) {
	var pbi windows.PROCESS_BASIC_INFORMATION
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi),
		uint32(unsafe.Sizeof(pbi)), nil); err != nil {
		return params{}, err
	}
	if pbi.PebBaseAddress == nil {
		return params{}, ErrGone
	}
	var peb windows.PEB
	if err := read(h, uintptr(unsafe.Pointer(pbi.PebBaseAddress)), unsafe.Pointer(&peb), unsafe.Sizeof(peb)); err != nil {
		return params{}, err
	}
	if peb.ProcessParameters == nil {
		return params{}, ErrGone
	}
	var pp windows.RTL_USER_PROCESS_PARAMETERS
	if err := read(h, uintptr(unsafe.Pointer(peb.ProcessParameters)), unsafe.Pointer(&pp), unsafe.Sizeof(pp)); err != nil {
		return params{}, err
	}
	var out params
	if d := pp.CurrentDirectory.DosPath; d.Buffer != nil && d.Length > 0 {
		s := make([]uint16, d.Length/2)
		if read(h, uintptr(unsafe.Pointer(d.Buffer)), unsafe.Pointer(&s[0]), uintptr(d.Length)) == nil {
			out.cwd = trimSlash(windows.UTF16ToString(s))
		}
	}
	if pp.Environment != nil && pp.EnvironmentSize > 0 && pp.EnvironmentSize < 1<<24 {
		env := make([]uint16, pp.EnvironmentSize/2)
		if read(h, uintptr(pp.Environment), unsafe.Pointer(&env[0]), pp.EnvironmentSize) == nil {
			out.environ = env
		}
	}
	return out, nil
}

// trimSlash drops the trailing separator the PEB keeps on a current directory (C:\x\), but not a drive root's.
func trimSlash(p string) string {
	if len(p) > 3 && (p[len(p)-1] == '\\' || p[len(p)-1] == '/') {
		return p[:len(p)-1]
	}
	return p
}

func read(h windows.Handle, addr uintptr, into unsafe.Pointer, size uintptr) error {
	var n uintptr
	if err := windows.ReadProcessMemory(h, addr, (*byte)(into), size, &n); err != nil {
		return err
	}
	if n != size {
		return errors.New("short read of process memory")
	}
	return nil
}

// Environ is the environment a process has now (from its PEB): a process of the same user reads it.
func Environ(pid int) (map[string]string, error) {
	h, err := open(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	p, err := readParams(h)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	start := 0
	for i, c := range p.environ {
		if c != 0 {
			continue
		}
		if i == start {
			break
		}
		kv := windows.UTF16ToString(p.environ[start:i])
		start = i + 1
		// Entries like "=C:=C:\x" are the shell's per-drive directories, not variables.
		if k, v, ok := cut(kv); ok && k != "" {
			out[k] = v
		}
	}
	return out, nil
}

func cut(kv string) (string, string, bool) {
	for i := 1; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:], true
		}
	}
	return "", "", false
}

// TaskIDs is just the pid: Windows affinity is set per process (see affinity_windows.go).
func TaskIDs(pid int) []int { return []int{pid} }

// LeadsSession has no answer on Windows, which has no sessions of this kind: true, so an orphan is taken for a server.
func LeadsSession(int) bool { return true }
