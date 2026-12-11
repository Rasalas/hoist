//go:build windows

package private

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var who = sync.OnceValues(func() ([2]*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return [2]*windows.SID{}, err
	}
	user, err := tu.User.Sid.Copy()
	if err != nil {
		return [2]*windows.SID{}, err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	return [2]*windows.SID{user, system}, err
})

// descriptor grants full access to the user and SYSTEM only; a folder's
// entries are inherited by what is created inside it.
func descriptor(dir bool) (*windows.SECURITY_DESCRIPTOR, error) {
	sids, err := who()
	if err != nil {
		return nil, err
	}
	inherit := ""
	if dir {
		inherit = "OICI"
	}
	return windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;%[1]s;FA;;;%[2]s)(A;%[1]s;FA;;;SY)", inherit, sids[0]))
}

func attributes(dir bool) (*windows.SecurityAttributes, error) {
	sd, err := descriptor(dir)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

// long adds the \\?\ prefix os uses for paths past MAX_PATH.
func long(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	switch {
	case len(abs) < 248, strings.HasPrefix(abs, `\\?\`):
		return abs, nil
	case strings.HasPrefix(abs, `\\`):
		return `\\?\UNC\` + abs[2:], nil
	}
	return `\\?\` + abs, nil
}

func mkdir(dir string) error {
	sa, err := attributes(true)
	if err != nil {
		return err
	}
	l, err := long(dir)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(l)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil {
		return &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return nil
}

// openFile maps flags the way syscall.Open does on Windows.
func openFile(name string, flag int) (*os.File, error) {
	sa, err := attributes(false)
	if err != nil {
		return nil, err
	}
	var access uint32
	switch flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR) {
	case os.O_RDONLY:
		access = windows.GENERIC_READ
	case os.O_WRONLY:
		access = windows.GENERIC_WRITE
	case os.O_RDWR:
		access = windows.GENERIC_READ | windows.GENERIC_WRITE
	}
	if flag&os.O_CREATE != 0 {
		access |= windows.GENERIC_WRITE
	}
	if flag&os.O_APPEND != 0 {
		access &^= windows.GENERIC_WRITE
		access |= windows.FILE_APPEND_DATA | windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA | windows.STANDARD_RIGHTS_WRITE | windows.SYNCHRONIZE
	}
	var create uint32
	switch {
	case flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		create = windows.CREATE_NEW
	case flag&(os.O_CREATE|os.O_TRUNC) == os.O_CREATE|os.O_TRUNC:
		create = windows.CREATE_ALWAYS
	case flag&os.O_CREATE == os.O_CREATE:
		create = windows.OPEN_ALWAYS
	case flag&os.O_TRUNC == os.O_TRUNC:
		create = windows.TRUNCATE_EXISTING
	default:
		create = windows.OPEN_EXISTING
	}
	l, err := long(name)
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(l)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, create, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}

func ensure(p string, dir bool) error {
	if check(p, dir) == nil {
		return nil
	}
	sd, err := descriptor(dir)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	l, err := long(p)
	if err != nil {
		return err
	}
	err = windows.SetNamedSecurityInfo(l, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	if err != nil && !keepsACLs(l) {
		return nil // FAT and exFAT have no permissions to set
	}
	if err != nil {
		return &os.PathError{Op: "set owner-only access on", Path: p, Err: err}
	}
	return nil
}

// check accepts a DACL whose allow entries name only the user and SYSTEM.
func check(p string, _ bool) error {
	sids, err := who()
	if err != nil {
		return err
	}
	l, err := long(p)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(l, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || dacl == nil {
		return fmt.Errorf("%s: no DACL: %w", p, ErrNotPrivate)
	}
	if err != nil {
		return err
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(sids[0]) && !sid.Equals(sids[1]) {
			return fmt.Errorf("%s: %s has access: %w", p, sid, ErrNotPrivate)
		}
	}
	return nil
}

// keepsACLs reports whether p's volume stores permissions.
func keepsACLs(p string) bool {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return true
	}
	vol := make([]uint16, windows.MAX_PATH+1)
	if windows.GetVolumePathName(name, &vol[0], uint32(len(vol))) != nil {
		return true
	}
	var flags uint32
	if windows.GetVolumeInformation(&vol[0], nil, 0, nil, nil, &flags, nil, 0) != nil {
		return true
	}
	return flags&windows.FILE_PERSISTENT_ACLS != 0
}
