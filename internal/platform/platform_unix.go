//go:build !windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	CanAutostart = runtime.GOOS == "linux" || runtime.GOOS == "darwin"
	HasFirewall  = false
)

func tryLock(f *os.File) bool {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
}

func autostartFile() (path, content string, err error) {
	exe, err := exePath()
	if err != nil {
		return "", "", err
	}
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(exe)
		return filepath.Join(home, "Library", "LaunchAgents", "bunshare.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>bunshare</string>
<key>ProgramArguments</key><array><string>` + esc + `</string><string>` + HiddenFlag + `</string></array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, err
	}
	cfg, err := os.UserConfigDir()
	// Quoting rules of the desktop entry format.
	esc := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`).Replace(exe)
	return filepath.Join(cfg, "autostart", "bunshare.desktop"), "[Desktop Entry]\nType=Application\nName=Bunshare\nExec=\"" + esc + "\" " + HiddenFlag + "\nTerminal=false\n", err
}

func Autostart() bool {
	p, want, err := autostartFile()
	if err != nil || !CanAutostart {
		return false
	}
	b, err := os.ReadFile(p)
	return err == nil && string(b) == want
}

func SetAutostart(on bool) error {
	p, content, err := autostartFile()
	if err != nil {
		return err
	}
	if !on {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

// moveOldAutostart replaces the startup file from when the app was called Burrow.
func moveOldAutostart() {
	p, _, err := autostartFile()
	if err != nil {
		return
	}
	old := filepath.Join(filepath.Dir(p), strings.Replace(filepath.Base(p), "bunshare", "burrow", 1))
	if os.Remove(old) == nil {
		SetAutostart(true)
	}
}

func FromStore() bool          { return false }
func StoreDataDir() string     { return "" }
func StartedAtSignIn() bool    { return false }
func FirewallReady() bool      { return true }
func SetupFirewall() error     { return nil }
func RunFirewallSetup() error  { return nil }
func PublicNetworks() []string { return nil }

// OpenFolder shows a folder in the file manager. It is only used on folders,
// never on received files.
func OpenFolder(dir string) error {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return errors.New("that folder doesn't exist yet")
	}
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	return exec.Command(bin, dir).Start()
}

// ColorTitleBar does nothing here: the window manager draws the title bar.
func ColorTitleBar(hwnd uintptr, caption, text, border uint32) {}
