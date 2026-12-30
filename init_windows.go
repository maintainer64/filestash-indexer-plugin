package main

import (
	"errors"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Set the protected, inheritable DACL at creation time. A private state
// directory must never inherit broader access from the parent.
func createPrivateState(parent *os.Root, name string) (*os.Root, error) {
	if strings.TrimRight(name, ". ") != name || strings.ContainsAny(name, "?*<>|\"") {
		return nil, os.ErrInvalid
	}
	f, err := parent.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := windows.Handle(f.Fd())
	var flags uint32
	if err = windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return nil, err
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return nil, errors.New("state volume must support persistent ACLs")
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	dacl := "D:P(A;OICI;FA;;;SY)"
	if !user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		dacl += "(A;OICI;FA;;;" + user.User.Sid.String() + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(dacl)
	if err != nil {
		return nil, err
	}
	component, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attr := windows.OBJECT_ATTRIBUTES{
		RootDirectory: h, ObjectName: component, Attributes: windows.OBJ_CASE_INSENSITIVE, SecurityDescriptor: sd,
	}
	attr.Length = uint32(unsafe.Sizeof(attr))
	var created windows.Handle
	err = windows.NtCreateFile(&created, windows.FILE_GENERIC_READ, &attr, &windows.IO_STATUS_BLOCK{},
		nil, windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_CREATE,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(created)
	return parent.OpenRoot(name)
}

// Existing caches must not grant any other account access to new files.
// New caches use the same inheritable ACL as the private catalog.
func checkPrivateDir(dir *os.Root) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	bad := errors.New("cache ACL must be private to the account, SYSTEM or administrators")
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return bad
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var entry *windows.ACCESS_ALLOWED_ACE
		if err = windows.GetAce(acl, i, &entry); err != nil {
			return err
		}
		if entry.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return bad
		}
		sid := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
		if !sid.Equals(user.User.Sid) && !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			return bad
		}
	}
	return nil
}
