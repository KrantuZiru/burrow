package dragout

// #cgo CFLAGS: -DUNICODE -D_WIN32_WINNT=0x0A00
// #cgo LDFLAGS: -lole32 -lshell32 -luuid
// #include "drag_windows.h"
// #include <shlobj.h>
import "C"

import (
	"errors"
	"fmt"
	"io"
	"runtime/cgo"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const Supported = true

type session struct {
	src   Source
	end   sync.Once
	once  sync.Once
	files []File
	err   error
}

func (s *session) list() ([]File, error) {
	s.once.Do(func() { s.files, s.err = s.src.Files() })
	return s.files, s.err
}

func (s *session) finish(ok bool) { s.end.Do(func() { go s.src.End(ok) }) }

// Drag lets the user drop src somewhere, and returns when they let go. It must
// be called on the window's thread while the left button is down. Copying can
// go on long after that, without needing the window's thread.
func Drag(window uintptr, src Source) error {
	return drag(src, func(obj *C.IDataObject) (C.HRESULT, C.int) {
		var dropped C.int
		hr := C.run_drag(C.uintptr_t(window), obj, &dropped)
		return hr, dropped
	})
}

func drag(src Source, do func(*C.IDataObject) (C.HRESULT, C.int)) error {
	s := &session{src: src}
	if hr := C.enter_window_thread(); hr < 0 {
		s.finish(false)
		return hresult("starting", hr)
	}
	obj, err := newObject(s)
	if err != nil {
		s.finish(false)
		return err
	}
	defer C.release_object(obj)
	hr, dropped := do(obj)
	switch dropped {
	case 0:
		s.finish(false)
	case 1: // it copied everything before returning
		src.Dropped()
		s.finish(true)
	case 2: // as_end or goClose will say when it is done
		src.Dropped()
	}
	if hr < 0 {
		return hresult("dragging", hr)
	}
	return nil
}

func newObject(s *session) (*C.IDataObject, error) {
	var ticket *C.IStream
	if hr := C.new_object(C.uintptr_t(cgo.NewHandle(s)), &ticket); hr < 0 {
		return nil, hresult("preparing", hr)
	}
	var obj *C.IDataObject
	if hr := C.take_object(ticket, &obj); hr < 0 {
		return nil, hresult("preparing", hr)
	}
	return obj, nil
}

func hresult(what string, hr C.HRESULT) error {
	return fmt.Errorf("%s the drag failed (%#x)", what, uint32(hr))
}

func of(h C.uintptr_t) *session { return cgo.Handle(h).Value().(*session) }

//export goFiles
func goFiles(h C.uintptr_t, out *C.HGLOBAL) C.HRESULT {
	files, err := of(h).list()
	if err != nil || len(files) == 0 {
		return C.E_FAIL
	}
	var d C.FILEDESCRIPTORW
	head := unsafe.Offsetof(C.FILEGROUPDESCRIPTORW{}.fgd)
	mem := C.GlobalAlloc(C.GHND, C.SIZE_T(head+uintptr(len(files))*unsafe.Sizeof(d)))
	if mem == nil {
		return C.E_OUTOFMEMORY
	}
	p := unsafe.Pointer(C.GlobalLock(mem))
	(*C.FILEGROUPDESCRIPTORW)(p).cItems = C.UINT(len(files))
	list := unsafe.Slice((*C.FILEDESCRIPTORW)(unsafe.Add(p, head)), len(files))
	for i, f := range files {
		e := &list[i]
		name := utf16.Encode([]rune(strings.ReplaceAll(f.Path, "/", `\`)))
		if len(name) >= len(e.cFileName) {
			C.GlobalUnlock(mem)
			C.GlobalFree(mem)
			return C.E_INVALIDARG
		}
		for k, c := range name {
			e.cFileName[k] = C.WCHAR(c)
		}
		e.dwFlags = 0x80000000 | C.FD_ATTRIBUTES | C.FD_PROGRESSUI // the first is FD_UNICODE
		if f.Dir {
			e.dwFileAttributes = C.FILE_ATTRIBUTE_DIRECTORY
			continue
		}
		e.dwFileAttributes = C.FILE_ATTRIBUTE_NORMAL
		e.dwFlags |= C.FD_FILESIZE
		e.nFileSizeHigh, e.nFileSizeLow = C.DWORD(f.Size>>32), C.DWORD(f.Size&0xffffffff)
		if f.ModTime.Year() >= 1980 && f.ModTime.Year() < 2200 {
			e.dwFlags |= C.FD_WRITESTIME
			t := syscall.NsecToFiletime(f.ModTime.UnixNano())
			e.ftLastWriteTime.dwLowDateTime, e.ftLastWriteTime.dwHighDateTime = C.DWORD(t.LowDateTime), C.DWORD(t.HighDateTime)
		}
	}
	C.GlobalUnlock(mem)
	*out = mem
	return C.S_OK
}

//export goSize
func goSize(h C.uintptr_t, i C.LONG, size *C.int64_t) C.HRESULT {
	files, err := of(h).list()
	if err != nil || int(i) >= len(files) || files[i].Dir {
		return C.DV_E_LINDEX
	}
	*size = C.int64_t(files[i].Size)
	return C.S_OK
}

//export goRead
func goRead(h C.uintptr_t, i C.LONG, buf unsafe.Pointer, n C.ULONG, off C.int64_t, got *C.ULONG) C.HRESULT {
	if n == 0 {
		return C.S_OK
	}
	c, err := of(h).src.ReadAt(int(i), unsafe.Slice((*byte)(buf), int(n)), int64(off))
	*got = C.ULONG(c)
	if err != nil && !errors.Is(err, io.EOF) {
		return C.STG_E_READFAULT
	}
	return C.S_OK
}

//export goEnd
func goEnd(h C.uintptr_t, ok C.int) { of(h).finish(ok != 0) }

//export goClose
func goClose(h C.uintptr_t) {
	of(h).finish(false)
	cgo.Handle(h).Delete()
}
