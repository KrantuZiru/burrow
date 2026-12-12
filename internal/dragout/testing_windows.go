package dragout

// Parts of the test that need cgo, which test files can't use.

// #include "drag_windows.h"
import "C"

import (
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// offer makes src reachable from another process, calls use with how, and
// returns what it returned.
func offer(src Source, use func(how []byte) int) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return drag(src, func(obj *C.IDataObject) (C.HRESULT, C.int) {
		buf := make([]byte, 4096)
		var n C.ULONG
		if hr := C.test_export(obj, unsafe.Pointer(&buf[0]), C.ULONG(len(buf)), &n); hr < 0 {
			return hr, 0
		}
		result := make(chan int)
		go func() { result <- use(buf[:n]) }()
		for {
			select {
			case r := <-result:
				return 0, C.int(r)
			case <-time.After(time.Millisecond):
				C.test_pump(0)
			}
		}
	})
}

// takeAndDrop is what the second process does. It reports how the drop went,
// then waits for the copying to finish.
func takeAndDrop(how []byte, folder string, cancel bool, report func(dropped int)) error {
	runtime.LockOSThread()
	if hr := C.enter_window_thread(); hr < 0 {
		return hresult("starting", hr)
	}
	var obj *C.IDataObject
	if hr := C.test_import(unsafe.Pointer(&how[0]), C.ULONG(len(how)), &obj); hr < 0 {
		return hresult("taking", hr)
	}
	name, err := syscall.UTF16PtrFromString(folder)
	if err != nil {
		return err
	}
	var dropped C.int
	if hr := C.test_drop(obj, (*C.wchar_t)(unsafe.Pointer(name)), &dropped); hr < 0 {
		return hresult("dropping", hr)
	}
	report(int(dropped))
	var flag C.int
	if cancel {
		flag = 1
	}
	for C.is_busy(obj) != 0 {
		C.test_pump(flag)
		time.Sleep(5 * time.Millisecond)
	}
	C.release_object(obj)
	return nil
}
