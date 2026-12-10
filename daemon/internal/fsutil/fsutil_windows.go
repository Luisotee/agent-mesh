//go:build windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// LockFile takes an exclusive lock on f (LockFileEx over its first byte): at once (ErrLocked if another process
// holds it) or, with wait, when it is free. The lock goes with the file's close.
func LockFile(f *os.File, wait bool) error {
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	ol := new(windows.Overlapped)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, ol); err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
			return ErrLocked
		}
		return err
	}
	return nil
}

// trusted are the accounts a private file may grant besides its user: the system, and the machine's
// administrators (who can take any file anyway). Everyone else, an ACE for Users or Everyone included, is a refusal.
var trusted = []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid}

// checkPrivate refuses a secret file whose DACL lets anyone but the current user, SYSTEM or the administrators in:
// mode bits mean nothing on Windows, the DACL is the file's privacy. groupRead has no Windows meaning.
func checkPrivate(path string, _ os.FileInfo, _ bool) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("%s has no access list (anyone may read it): refusing it", path)
	}
	me, err := currentUser()
	if err != nil {
		return err
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue // applies to children only, not to this file
		}
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		case aceDenied, aceDeniedObject, aceDeniedCallback, aceDeniedCallbackObject, aceAudit, aceMandatoryLabel:
			continue
		default:
			// An object or callback allow entry keeps its SID elsewhere: rather than misread it, refuse.
			return fmt.Errorf("%s has an access entry of type %d this check can't read: refusing it", path, ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.Equals(me) || isTrusted(sid) {
			continue
		}
		return fmt.Errorf("%s is readable by %s: refusing it", path, sid.String())
	}
	return nil
}

// The ACE types (winnt.h) that grant nothing, which x/sys/windows doesn't name.
const (
	aceDenied               = 1
	aceAudit                = 2
	aceDeniedObject         = 6
	aceDeniedCallback       = 10
	aceDeniedCallbackObject = 12
	aceMandatoryLabel       = 0x11
)

func isTrusted(sid *windows.SID) bool {
	for _, t := range trusted {
		if sid.IsWellKnown(t) {
			return true
		}
	}
	return false
}

func currentUser() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return u.User.Sid, nil
}

// restrictDir gives dir a protected DACL (no inherited entries) granting full control to the current user and SYSTEM
// only, inherited by everything made inside it.
func restrictDir(dir string) error {
	me, err := currentUser()
	if err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	entry := func(sid *windows.SID) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		}
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry(me), entry(system)}, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// IsExecutable reports whether a file found on a search path can be run: a regular file whose extension is one of
// PATHEXT's (.exe, .cmd, .bat, .com by default).
func IsExecutable(path string, st os.FileInfo) bool {
	if st.IsDir() {
		return false
	}
	ext := strings.ToLower(filepath.Ext(path))
	for _, e := range ExecExtensions() {
		if ext != "" && ext == e {
			return true
		}
	}
	return false
}

// ExecExtensions are the extensions a search for a program tries after its bare name: PATHEXT's, lowercased.
func ExecExtensions() []string {
	exts := os.Getenv("PATHEXT")
	if exts == "" {
		exts = ".com;.exe;.bat;.cmd"
	}
	var out []string
	for _, e := range strings.Split(strings.ToLower(exts), ";") {
		if e != "" {
			out = append(out, e)
		}
	}
	return out
}

// PrivateSocket does nothing on Windows, which has no mode bits: the state dir's owner-only DACL (EnsureDir) is
// what keeps a socket in it private.
func PrivateSocket(string) error { return nil }
