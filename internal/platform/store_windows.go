package platform

/*
#cgo LDFLAGS: -lruntimeobject
#include "store_windows.h"
*/
import "C"

import (
	"errors"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// packageFamily is the name Windows gave this app's package, or "" for a copy
// that didn't come from the Microsoft Store.
var packageFamily = sync.OnceValue(func() string {
	p := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentPackageFamilyName")
	if p.Find() != nil {
		return ""
	}
	buf := make([]uint16, 256)
	n := uint32(len(buf))
	if r, _, _ := p.Call(uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))); r != 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
})

// FromStore reports whether this is the Microsoft Store version. Windows then
// handles its startup switch, its firewall rule and its updates.
func FromStore() bool { return packageFamily() != "" }

// StoreDataDir is the Store version's own settings folder, or "" for other
// copies. Windows would otherwise show it a mix of its own %APPDATA% and the
// real one, and it could pick up another copy's key. Uninstalling removes it.
func StoreDataDir() string {
	if !FromStore() {
		return ""
	}
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return ""
	}
	return filepath.Join(local, "Packages", packageFamily(), "LocalState", "Bunshare")
}

// StartedAtSignIn reports whether Windows started the Store version at sign-in,
// since it can't be given HiddenFlag. Only the first call can be relied on.
func StartedAtSignIn() bool { return FromStore() && C.store_at_signin() == 1 }

// Windows.ApplicationModel.StartupTaskState
const (
	taskDisabledByUser   = 1
	taskEnabled          = 2
	taskDisabledByPolicy = 3
	taskEnabledByPolicy  = 4
)

func storeAutostart() bool {
	s := C.store_startup(C.storeQuery)
	return s == taskEnabled || s == taskEnabledByPolicy
}

func setStoreAutostart(on bool) error {
	what := C.int(C.storeDisable)
	if on {
		what = C.storeEnable
	}
	s := C.store_startup(what)
	switch enabled := s == taskEnabled || s == taskEnabledByPolicy; {
	case s < 0:
		return errors.New("Windows didn't change the startup setting. Try Windows Settings > Apps > Startup")
	case enabled == on:
		return nil
	case s == taskDisabledByUser:
		return errors.New("Bunshare was switched off in Windows' own startup list, so only you can switch it back on: Windows Settings > Apps > Startup")
	default:
		return errors.New("this PC's administrator decides whether Bunshare starts at sign-in")
	}
}
