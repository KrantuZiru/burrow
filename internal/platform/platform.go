// Package platform holds the few things each operating system does its own way:
// starting at sign-in, the firewall, and running only one copy.
package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HiddenFlag starts the app in the tray without opening its window.
const HiddenFlag = "--hidden"

// FirewallFlag is how Bunshare runs itself with admin rights to add its rule.
const FirewallFlag = "--setup-firewall"

func exePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p, nil
}

var moveAutostart = moveOldAutostart // tests replace it

// MoveOldData takes over the settings of a copy from when the app was called
// Burrow: the folder next to dir, and the startup entry. It does nothing if dir
// already exists or there is no old folder.
func MoveOldData(dir string) error {
	old := filepath.Join(filepath.Dir(dir), strings.NewReplacer("Bunshare", "Burrow", "bunshare", "burrow").Replace(filepath.Base(dir)))
	if _, err := os.Stat(dir); err == nil || old == dir {
		return nil
	}
	if _, err := os.Stat(filepath.Join(old, "identity.key")); err != nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(old, "instance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	free := tryLock(f)
	f.Close()
	if !free {
		return errors.New("the old version, Burrow, is still running. Quit it from its tray icon, then start Bunshare again")
	}
	if err := os.Rename(old, dir); err != nil {
		return fmt.Errorf("moving the settings from the old version, Burrow: %w", err)
	}
	os.Rename(filepath.Join(dir, "burrow.log"), filepath.Join(dir, "bunshare.log"))
	moveAutostart()
	return nil
}

// SingleInstance takes the lock in dir. If another copy already holds it, that
// copy is asked to show its window and ok is false. After an update, the previous
// version gets some time to quit first.
func SingleInstance(dir string, wait time.Duration, show func()) (ok bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	ask := filepath.Join(dir, "show.request")
	f, err := os.OpenFile(filepath.Join(dir, "instance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	got := tryLock(f)
	for end := time.Now().Add(wait); !got && time.Now().Before(end); got = tryLock(f) {
		time.Sleep(100 * time.Millisecond)
	}
	if !got {
		f.Close()
		return false, os.WriteFile(ask, nil, 0o600)
	}
	os.Remove(ask)
	go func() {
		defer f.Close() // keeps the lock for as long as the app runs
		for range time.Tick(500 * time.Millisecond) {
			if os.Remove(ask) == nil {
				show()
			}
		}
	}()
	return true, nil
}
