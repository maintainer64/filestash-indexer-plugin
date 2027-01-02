package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func catalogLink(st os.FileInfo) bool {
	attrs := st.Sys().(*syscall.Win32FileAttributeData).FileAttributes
	return attrs&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0
}

func catalogExact(h windows.Handle, want string) bool {
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil || n == 0 || n > 32768 {
			return false
		}
		if n < uint32(len(buf)) {
			return windows.UTF16ToString(buf[:n]) == `\\?\`+want
		}
		buf = make([]uint16, n+1)
	}
}

// Only ordinary local drive paths are supported. Pin each configured root
// without delete sharing, rejecting junctions even above that root.
func catalogDir(name string) (*os.File, error) {
	volume := filepath.VolumeName(name)
	if len(volume) != 2 || volume[1] != ':' {
		return nil, os.ErrInvalid
	}
	for dir := name; ; dir = filepath.Dir(dir) {
		st, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() || catalogLink(st) {
			return nil, os.ErrInvalid
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(path, windows.FILE_GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != windows.FILE_ATTRIBUTE_DIRECTORY ||
		!catalogExact(h, name) {
		windows.CloseHandle(h)
		return nil, os.ErrInvalid
	}
	return os.NewFile(uintptr(h), name), nil
}

// Resolve one component relative to a trusted directory handle. FILE_OPEN
// never creates anything. Only other readers may share the returned leaf,
// so a writer cannot replace or edit it during an HTTP range response.
func catalogOpen(root *os.File, rel string) (*os.File, error) {
	if !catalogPath(rel) {
		return nil, os.ErrInvalid
	}
	defer runtime.KeepAlive(root)
	dir := windows.Handle(root.Fd())
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		name, err := windows.NewNTUnicodeString(part)
		if err != nil {
			return nil, err
		}
		attr := windows.OBJECT_ATTRIBUTES{
			RootDirectory: dir, ObjectName: name,
			Attributes: windows.OBJ_DONT_REPARSE,
		}
		attr.Length = uint32(unsafe.Sizeof(attr))
		leaf := i == len(parts)-1
		share, kind := uint32(windows.FILE_SHARE_READ), uint32(windows.FILE_NON_DIRECTORY_FILE)
		if !leaf {
			kind = windows.FILE_DIRECTORY_FILE
			share |= windows.FILE_SHARE_WRITE
		}
		var h windows.Handle
		err = windows.NtCreateFile(&h, windows.FILE_GENERIC_READ, &attr, &windows.IO_STATUS_BLOCK{},
			nil, windows.FILE_ATTRIBUTE_NORMAL, share, windows.FILE_OPEN,
			kind|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
		if err != nil {
			return nil, err
		}
		var info windows.ByHandleFileInformation
		if windows.GetFileInformationByHandle(h, &info) != nil ||
			info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
			windows.CloseHandle(h)
			return nil, os.ErrInvalid
		}
		if !leaf {
			defer windows.CloseHandle(h)
			dir = h
			continue
		}
		// Reject case aliases, short names, hard links and normalization.
		if info.NumberOfLinks != 1 || !catalogExact(h, filepath.Join(root.Name(), filepath.FromSlash(rel))) {
			windows.CloseHandle(h)
			return nil, os.ErrInvalid
		}
		return os.NewFile(uintptr(h), rel), nil
	}
	return nil, os.ErrInvalid
}

// Same NTFS version fields and hexadecimal encoding as the Filestash indexer.
// ChangeTime distinguishes even in-place edits with restored LastWriteTime.
func catalogVersion(f *os.File) (string, int64, error) {
	defer runtime.KeepAlive(f)
	h := windows.Handle(f.Fd())
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return "", 0, err
	}
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes, Padding                 uint32
	}
	if err := windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return "", 0, err
	}
	if info.NumberOfLinks != 1 || info.FileIndexHigh == 0 && info.FileIndexLow == 0 ||
		basic.Changed == 0 || basic.Attributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return "", 0, os.ErrInvalid
	}
	return fmt.Sprintf("%x:%x:%x:%x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, basic.Changed),
		info.CreationTime.Nanoseconds() / 1e6, nil
}

// EvalSymlinks enumerates parent directories on Windows. The service can
// traverse the key directory and read this file, but cannot list its siblings.
// Validate the final path and read the credential through the same handle.
func openRankingKey(path string) (*os.File, string, error) {
	if len(filepath.VolumeName(path)) != 2 || path != filepath.Clean(path) || strings.Contains(path[2:], ":") {
		return nil, "", os.ErrInvalid
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, "", err
	}
	h, err := windows.CreateFile(name, windows.FILE_GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, "", err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.NumberOfLinks != 1 ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 ||
		!catalogExact(h, path) {
		windows.CloseHandle(h)
		return nil, "", os.ErrInvalid
	}
	return os.NewFile(uintptr(h), path), path, nil
}
