package private

import (
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// only is a security descriptor for the user and the system alone. What is
// made in a folder that has it gets the same.
func only(folder bool) (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	id, inherit := user.User.Sid.String(), ""
	if folder {
		inherit = "OICI"
	}
	return windows.SecurityDescriptorFromString("O:" + id + "D:P(A;" + inherit + ";FA;;;" + id + ")(A;" + inherit + ";FA;;;SY)")
}

func attributes(folder bool) (*windows.SecurityAttributes, error) {
	sd, err := only(folder)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, nil
}

// Create makes a new file. It never opens one that is there.
func Create(path string) (*os.File, error) {
	fail := func(err error) (*os.File, error) { return nil, &os.PathError{Op: "create", Path: path, Err: err} }
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fail(err)
	}
	sa, err := attributes(false)
	if err != nil {
		return fail(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fail(err)
	}
	f := os.NewFile(uintptr(h), path)
	// Some file systems, such as FAT on a stick, have no access lists.
	if err := Alone(f); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fail(err)
	}
	return f, nil
}

// Mkdir makes one folder.
func Mkdir(dir string) error {
	name, err := windows.UTF16PtrFromString(dir)
	if err == nil {
		var sa *windows.SecurityAttributes
		if sa, err = attributes(true); err == nil {
			err = windows.CreateDirectory(name, sa)
		}
	}
	if err != nil {
		return &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return nil
}

// Protect makes a file or folder that is there private.
func Protect(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	sd, err := only(info.IsDir())
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return &os.PathError{Op: "protect", Path: path, Err: err}
	}
	return nil
}

// reach is what makes an entry of an access list matter: reading or changing
// the contents, or giving oneself the right to.
const reach = windows.FILE_READ_DATA | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.WRITE_DAC | windows.WRITE_OWNER |
	windows.GENERIC_READ | windows.GENERIC_WRITE | windows.GENERIC_ALL

// Alone fails if others can reach an open file or folder: if the owner or an entry of the access list is anyone but the
// user, the system and the administrators, who can read everything anyway.
// What it does not understand counts as someone else.
func Alone(f *os.File) error {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	trusted := func(id *windows.SID) bool {
		return id.Equals(user.User.Sid) || id.IsWellKnown(windows.WinLocalSystemSid) ||
			id.IsWellKnown(windows.WinBuiltinAdministratorsSid) || id.IsWellKnown(windows.WinCreatorOwnerRightsSid)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !trusted(owner) {
		return ErrShared
	}
	// Without a list, as on a file system that has none, everyone may read.
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return ErrShared
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return ErrShared
		}
		if ace.Mask&reach != 0 && !trusted((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			return ErrShared
		}
	}
	return nil
}

// Folder fails if what another program makes in a folder could be read by
// others: files get the access list of their folder.
func Folder(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := Alone(f); err != nil {
		return fmt.Errorf("%s: %w; use a folder of your own", dir, err)
	}
	return nil
}

// Advice is the command that makes a file private, for PowerShell.
func Advice(path string) string {
	return `icacls "` + path + `" /inheritance:r /grant:r "${env:USERNAME}:F"`
}

// Replace renames a file, over another if there is one, or a folder. A
// program that reads it at that moment, such as a virus scanner, holds it only
// for an instant.
func Replace(from, to string) error {
	var err error
	for wait := 5 * time.Millisecond; wait < time.Second; wait *= 2 {
		if err = os.Rename(from, to); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return err
		}
		time.Sleep(wait)
	}
	return err
}
