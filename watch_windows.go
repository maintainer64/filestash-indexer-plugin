package main

import (
	"context"
	"os"
	"runtime"

	"golang.org/x/sys/windows"
)

const nativeWatch = true

func backgroundPriority() {
	_ = windows.SetPriorityClass(windows.CurrentProcess(), windows.BELOW_NORMAL_PRIORITY_CLASS)
}

// One recursive subscription, without a handle on the volume or elevated
// journal privileges. Keep the kernel buffer pinned until completion/cancel.
func watchDirectory(ctx context.Context, root *os.Root, ready chan<- struct{}, send func([]notification) error) error {
	path, err := windows.UTF16PtrFromString(root.Name())
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(path, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var attr windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h, &attr); err != nil {
		return err
	}
	if attr.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return lostEvents
	}
	current, err := root.Open(".")
	if err != nil {
		return err
	}
	var bound windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(windows.Handle(current.Fd()), &bound)
	current.Close()
	if err != nil || attr.FileIndexHigh != bound.FileIndexHigh || attr.FileIndexLow != bound.FileIndexLow || attr.VolumeSerialNumber != bound.VolumeSerialNumber {
		return lostEvents
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)
	quit, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(quit)
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { windows.SetEvent(quit); close(finished) })
	defer func() {
		if !stop() {
			<-finished
		}
	}()
	buf := make([]byte, 64<<10)
	op := new(windows.Overlapped)
	var pins runtime.Pinner
	pins.Pin(&buf[0])
	pins.Pin(op)
	defer pins.Unpin()
	const mask = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_LAST_WRITE | windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_CREATION
	for ctx.Err() == nil {
		if err := windows.ResetEvent(event); err != nil {
			return err
		}
		*op = windows.Overlapped{HEvent: event}
		err = windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), true, mask, nil, op, 0)
		if err != nil && err != windows.ERROR_IO_PENDING {
			return err
		}
		if ready != nil {
			close(ready)
			ready = nil
		}
		index, err := windows.WaitForMultipleObjects([]windows.Handle{event, quit}, false, windows.INFINITE)
		var n uint32
		if err != nil || index != windows.WAIT_OBJECT_0 {
			_ = windows.CancelIoEx(h, op)
			_ = windows.GetOverlappedResult(h, op, &n, true)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return lostEvents
		}
		if err = windows.GetOverlappedResult(h, op, &n, true); err != nil {
			return err
		}
		if n == 0 || int(n) > len(buf) {
			return lostEvents
		}
		events, err := parseEvents(buf[:n])
		if err != nil {
			return err
		}
		if err = send(events); err != nil {
			return err
		}
	}
	return ctx.Err()
}
