package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func isLink(i os.FileInfo) bool {
	return i.Mode()&os.ModeSymlink != 0 || i.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
func created(i os.FileInfo) int64 {
	return i.Sys().(*syscall.Win32FileAttributeData).CreationTime.Nanoseconds() / 1e6
}

func stamp(f *os.File, _ os.FileInfo) (string, error) {
	h := windows.Handle(f.Fd())
	var id windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &id); err != nil {
		return "", err
	}
	if id.NumberOfLinks != 1 {
		return "", linkedFile(fmt.Sprintf("%x:%x:%x", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow))
	}
	// FILE_BASIC_INFO includes NTFS ChangeTime even if a copier restores LastWriteTime.
	var basic struct {
		Creation, Access, Write, Change int64
		Attributes, Padding             uint32
	}
	err := windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x:%x:%x:%x", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow, basic.Change), nil
}

var reopenFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReOpenFile")

func writerClosed(f *os.File) error {
	// Probe sharing against the existing handle. A writer may keep the same
	// length for minutes during a preallocated copy. Never hold this lock.
	h, _, err := reopenFile.Call(f.Fd(), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, 0)
	runtime.KeepAlive(f)
	if windows.Handle(h) == windows.InvalidHandle {
		return err
	}
	return windows.CloseHandle(windows.Handle(h))
}

func mediaVersion(f *os.File, _ os.FileInfo) (string, error) {
	h := windows.Handle(f.Fd())
	var id windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &id); err != nil {
		return "", err
	}
	if id.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return "", os.ErrInvalid
	}
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes, Padding                 uint32
	}
	if err := windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return "", err
	}
	if basic.Changed == 0 || id.FileIndexHigh == 0 && id.FileIndexLow == 0 {
		return "", os.ErrInvalid
	}
	return fmt.Sprintf("%x:%x:%x:%x:%x:%x:%x:%x", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow, basic.Created, basic.Written, basic.Changed, id.FileSizeHigh, id.FileSizeLow), nil
}

// NTFS may resolve the old spelling even after a case-only rename. Resolve
// through the bound root and keep just the spelling on disk in SQLite.
func exactName(f *os.File, local string) (bool, error) {
	buf := make([]uint16, 512)
	for {
		n, e := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if e != nil {
			return false, e
		}
		if n < uint32(len(buf)) {
			return strings.HasSuffix(windows.UTF16ToString(buf[:n]), "\\"+local), nil
		}
		if n > 32768 {
			return false, os.ErrInvalid
		}
		buf = make([]uint16, n+1)
	}
}
