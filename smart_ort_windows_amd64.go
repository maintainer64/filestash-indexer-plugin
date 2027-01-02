package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CPU-only subset of the stable OrtApi v22 C ABI, Windows x64.
// Slot numbers count from CreateStatus in onnxruntime_c_api.h (v1.22.0).
// The Go binary remains CGO-free. No DLL lookup in the working directory.
type ortRuntime struct {
	dll               windows.Handle
	api               *[101]uintptr
	env, mem, options uintptr
	sessions          map[string]uintptr
}

func nativePointer(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
func pinArg[T any](pins *runtime.Pinner, p *T) uintptr {
	pins.Pin(p)
	return uintptr(unsafe.Pointer(p))
}
func pinName(pins *runtime.Pinner, name string) uintptr {
	b := append([]byte(name), 0)
	return pinArg(pins, &b[0])
}

func (o *ortRuntime) call(slot int, args ...uintptr) error {
	status, _, _ := syscall.SyscallN(o.api[slot], args...)
	if status == 0 {
		return nil
	}
	defer syscall.SyscallN(o.api[93], status) // ReleaseStatus
	msg, _, _ := syscall.SyscallN(o.api[2], status)
	return fmt.Errorf("ONNX Runtime (%d): %s", slot, windows.BytePtrToString((*byte)(nativePointer(msg))))
}
func (o *ortRuntime) close() {
	if o.api != nil {
		for _, s := range o.sessions {
			syscall.SyscallN(o.api[95], s)
		}
		if o.options != 0 {
			syscall.SyscallN(o.api[100], o.options)
		}
		if o.mem != 0 {
			syscall.SyscallN(o.api[94], o.mem)
		}
		if o.env != 0 {
			syscall.SyscallN(o.api[92], o.env)
		}
	}
	if o.dll != 0 {
		windows.FreeLibrary(o.dll)
	}
	*o = ortRuntime{}
}
func (o *ortRuntime) open(dir string) (err error) {
	if o.env != 0 {
		return nil
	}
	if err = smartAssets[smartDLL].verify(dir); err != nil {
		return err
	}
	o.dll, err = windows.LoadLibraryEx(filepath.Join(dir, smartDLL), 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32|windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			o.close()
		}
	}()
	f, err := windows.GetProcAddress(o.dll, "OrtGetApiBase")
	if err != nil {
		return err
	}
	base, _, _ := syscall.SyscallN(f)
	if base == 0 {
		return errors.New("missing ONNX API")
	}
	table, _, _ := syscall.SyscallN(*(*uintptr)(nativePointer(base)), 22)
	if table == 0 {
		return errors.New("unsupported ONNX Runtime")
	}
	o.api = (*[101]uintptr)(nativePointer(table))
	o.sessions = map[string]uintptr{}
	var pins runtime.Pinner
	defer pins.Unpin()
	if err = o.call(3, 3, pinName(&pins, "filestash-indexer"), pinArg(&pins, &o.env)); err != nil {
		return err
	}
	if err = o.call(6, o.env); err != nil {
		return err
	} // disable telemetry
	if err = o.call(69, 1, 0, pinArg(&pins, &o.mem)); err != nil {
		return err
	} // OrtArenaAllocator, default memory
	if err = o.call(10, pinArg(&pins, &o.options)); err != nil {
		return err
	}
	for _, slot := range []int{24, 25} {
		if err = o.call(slot, o.options, 1); err != nil {
			return err
		}
	}
	return o.call(19, o.options) // disable per-session CPU memory arenas
}
func (o *ortRuntime) infer(dir, name string, inputs []smartTensor, outputs []string) ([][]float32, error) {
	if err := o.open(dir); err != nil {
		return nil, err
	}
	var pins runtime.Pinner
	defer pins.Unpin()
	session := o.sessions[name]
	if session == 0 {
		if err := smartAssets[name].verify(dir); err != nil {
			return nil, err
		}
		path, err := windows.UTF16PtrFromString(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if err = o.call(7, o.env, pinArg(&pins, path), o.options, pinArg(&pins, &session)); err != nil {
			return nil, err
		}
		o.sessions[name] = session
	}
	names, values := make([]uintptr, len(inputs)), make([]uintptr, len(inputs))
	outnames, outvalues := make([]uintptr, len(outputs)), make([]uintptr, len(outputs))
	defer func() {
		for _, list := range [][]uintptr{values, outvalues} {
			for _, v := range list {
				if v != 0 {
					syscall.SyscallN(o.api[96], v)
				}
			}
		}
	}()
	for i, t := range inputs {
		names[i] = pinName(&pins, t.name)
		var data, n, kind uintptr
		if len(t.ints) > 0 {
			data = pinArg(&pins, &t.ints[0])
			n = uintptr(len(t.ints) * 8)
			kind = 7
		} else {
			data = pinArg(&pins, &t.pixels[0])
			n = uintptr(len(t.pixels) * 4)
			kind = 1
		}
		if err := o.call(49, o.mem, data, n, pinArg(&pins, &t.shape[0]), uintptr(len(t.shape)), kind, pinArg(&pins, &values[i])); err != nil {
			return nil, err
		}
	}
	for i, n := range outputs {
		outnames[i] = pinName(&pins, n)
	}
	if err := o.call(9, session, 0, pinArg(&pins, &names[0]), pinArg(&pins, &values[0]), uintptr(len(values)), pinArg(&pins, &outnames[0]), uintptr(len(outnames)), pinArg(&pins, &outvalues[0])); err != nil {
		return nil, err
	}
	result := make([][]float32, len(outputs))
	for i, v := range outvalues {
		var info, n, data uintptr
		var dtype int32
		if err := o.call(65, v, pinArg(&pins, &info)); err != nil {
			return nil, err
		}
		err := o.call(64, info, pinArg(&pins, &n))
		if err == nil {
			err = o.call(60, info, pinArg(&pins, &dtype))
		}
		syscall.SyscallN(o.api[99], info)
		if err != nil || dtype != 1 || n == 0 || n > 4<<20 {
			return nil, errors.New("unexpected ONNX output")
		}
		if err = o.call(51, v, pinArg(&pins, &data)); err != nil {
			return nil, err
		}
		result[i] = append([]float32(nil), unsafe.Slice((*float32)(nativePointer(data)), int(n))...)
	}
	return result, nil
}

var getSmartTimes = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")

type cpuTimes struct{ idle, kernel, user uint64 }

func (e *smartEngine) busy() bool {
	var cur cpuTimes
	ok, _, _ := getSmartTimes.Call(uintptr(unsafe.Pointer(&cur.idle)), uintptr(unsafe.Pointer(&cur.kernel)), uintptr(unsafe.Pointer(&cur.user)))
	if ok == 0 {
		return false
	}
	last := e.cpu
	e.cpu = cur
	total := cur.kernel + cur.user - last.kernel - last.user
	return last.kernel > 0 && total > 0 && (cur.idle-last.idle)*100 < total*30
}
