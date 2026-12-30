package main

import (
	"golang.org/x/sys/windows"
	"io"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestInitPrivateACL(t *testing.T) {
	state := filepath.Join(t.TempDir(), "private")
	must(t, runInit([]string{"--root", t.TempDir(), "--state", state, "--admin"}, io.Discard))
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	must(t, err)
	for _, name := range []string{"", "catalog.sqlite", "api.token", "admin.token"} {
		sd, err := windows.GetNamedSecurityInfo(filepath.Join(state, name), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		must(t, err)
		if name == "" {
			control, _, e := sd.Control()
			must(t, e)
			if control&windows.SE_DACL_PROTECTED == 0 {
				t.Fatal("inherited parent access")
			}
		}
		acl, _, e := sd.DACL()
		must(t, e)
		if acl == nil || acl.AceCount == 0 {
			t.Fatal("missing ACL")
		}
		for i := uint32(0); i < uint32(acl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			must(t, windows.GetAce(acl, i, &ace))
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || (!sid.Equals(user.User.Sid) && !sid.IsWellKnown(windows.WinLocalSystemSid)) {
				t.Fatal("unexpected ACL entry on", name)
			}
		}
	}
}
