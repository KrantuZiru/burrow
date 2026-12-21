package platform

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	CanAutostart = true
	HasFirewall  = true
	runKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	approvedKey  = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

func tryLock(f *os.File) bool {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}) == nil
}

func autostartCommand() (string, error) {
	exe, err := exePath()
	return `"` + exe + `" ` + HiddenFlag, err
}

func Autostart() bool {
	if FromStore() {
		return storeAutostart()
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue("Bunshare")
	want, _ := autostartCommand()
	return err == nil && strings.EqualFold(v, want)
}

func SetAutostart(on bool) error {
	if FromStore() {
		return setStoreAutostart(on)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue("Bunshare"); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	cmd, err := autostartCommand()
	if err != nil {
		return err
	}
	return k.SetStringValue("Bunshare", cmd)
}

// moveOldAutostart replaces the startup entry from when the app was called
// Burrow, unless it was switched off in Windows' own list of startup apps.
func moveOldAutostart() {
	if FromStore() {
		return
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	if k.DeleteValue("Burrow") != nil {
		return // there was none
	}
	if a, err := registry.OpenKey(registry.CURRENT_USER, approvedKey, registry.QUERY_VALUE); err == nil {
		defer a.Close()
		if b, _, err := a.GetBinaryValue("Burrow"); err == nil && len(b) > 0 && b[0]&1 == 1 {
			return
		}
	}
	SetAutostart(true)
}

// netsh runs the system's own copy by full path, because this also runs as
// admin and must not pick up a file planted nearby.
func netsh(args string) error {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	bin := filepath.Join(sys, "netsh.exe")
	c := exec.Command(bin)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CmdLine: `"` + bin + `" advfirewall firewall ` + args}
	return c.Run()
}

// The rule's name includes the path, so moving the app is noticed.
func ruleName(app, exe string) string { return `name="` + app + ` - ` + exe + `"` }

// FirewallReady reports whether this exact program has its rule.
func FirewallReady() bool {
	if FromStore() {
		return true // the package brings its own rule
	}
	exe, err := exePath()
	// The app was called Burrow before, and its rule is just as good.
	return err == nil && (netsh("show rule "+ruleName("Bunshare", exe)) == nil || netsh("show rule "+ruleName("Burrow", exe)) == nil)
}

// SetupFirewall asks Windows for admin rights once, to add the rule.
func SetupFirewall() error {
	exe, err := exePath()
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	args, _ := windows.UTF16PtrFromString(FirewallFlag)
	if err := windows.ShellExecute(0, verb, file, args, nil, windows.SW_HIDE); err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return errors.New("permission was declined, so other devices may not be able to reach this one")
		}
		return err
	}
	for range 40 {
		if FirewallReady() {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("Windows didn't add the firewall rule")
}

// RunFirewallSetup is the admin half of SetupFirewall. It only lets Bunshare
// itself accept connections, only from the local subnet, and never on networks
// marked Public.
func RunFirewallSetup() error {
	exe, err := exePath()
	if err != nil {
		return err
	}
	// Closing Windows' own firewall popup leaves a blocking rule for the app,
	// which would beat ours, so clear this program's old rules first.
	netsh(`delete rule name=all dir=in program="` + exe + `"`)
	if err := netsh(fmt.Sprintf(`add rule %s dir=in action=allow program="%s" profile=private,domain remoteip=localsubnet enable=yes`, ruleName("Bunshare", exe), exe)); err != nil {
		return fmt.Errorf("netsh: %w", err)
	}
	return nil
}

// PublicNetworks names the connected networks that Windows treats as Public,
// where the firewall rule deliberately doesn't apply.
func PublicNetworks() []string {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil
	}
	c := exec.Command(filepath.Join(sys, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command",
		"[Console]::OutputEncoding=[Text.Encoding]::UTF8; Get-NetConnectionProfile | Where-Object { $_.NetworkCategory -eq 'Public' } | ForEach-Object { $_.Name }")
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := c.Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names
}

// OpenFolder shows a folder in Explorer. It is only used on folders, never on
// received files.
func OpenFolder(dir string) error {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return errors.New("that folder doesn't exist yet")
	}
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		return err
	}
	return exec.Command(filepath.Join(root, "explorer.exe"), filepath.Clean(dir)).Start()
}

var dwmSetAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")

// ColorTitleBar sets the window's real title bar, its text and its border
// (0xRRGGBB). Windows 10 ignores this.
func ColorTitleBar(hwnd uintptr, caption, text, border uint32) {
	if dwmSetAttribute.Find() != nil {
		return
	}
	for attr, c := range map[uintptr]uint32{35: caption, 36: text, 34: border} {
		bgr := c>>16 | c&0xff00 | c&0xff<<16
		dwmSetAttribute.Call(hwnd, attr, uintptr(unsafe.Pointer(&bgr)), 4)
	}
}
