// Package platform holds the few things each operating system does its own way:
// starting at sign-in, the firewall, and running only one copy.
package platform

import (
	"os"
	"path/filepath"
	"time"
)

// HiddenFlag starts the app in the tray without opening its window.
const HiddenFlag = "--hidden"

// FirewallFlag is how Burrow runs itself with admin rights to add its rule.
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

// SingleInstance takes the lock in dir. If another copy already holds it, that
// copy is asked to show its window and ok is false.
func SingleInstance(dir string, show func()) (ok bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	ask := filepath.Join(dir, "show.request")
	f, err := os.OpenFile(filepath.Join(dir, "instance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	if !tryLock(f) {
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
