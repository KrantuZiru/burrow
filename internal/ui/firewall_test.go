package ui

import (
	"errors"
	"sync/atomic"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"bunshare/internal/platform"
)

func TestFirewallBar(t *testing.T) {
	if !platform.HasFirewall {
		t.Skip("only on Windows")
	}
	r, s := firewallReady, setupFirewall
	t.Cleanup(func() { firewallReady, setupFirewall = r, s })
	var ready, decline atomic.Bool
	var checks atomic.Int32
	firewallReady = func() bool { checks.Add(1); return ready.Load() }
	setupFirewall = func() error {
		if decline.Load() {
			return errors.New("permission was declined")
		}
		ready.Store(true)
		return nil
	}
	app := test.NewTempApp(t)
	app.Settings().SetTheme(newTheme(false))
	n := node(t, "Laptop")
	u := &UI{app: app, node: n}
	fyne.DoAndWait(func() { u.build(); u.window().Show() })
	bar := u.settings.fwBar
	until(t, "checked", func() bool { return u.settings.fwText.Text != "" })
	if bar.Visible() {
		t.Error("shown before the first run has asked")
	}
	n.FinishSetup()
	u.settings.checkNetwork()
	until(t, "bar shown", bar.Visible)
	shot(t, u, "firewall")

	decline.Store(true)
	before := checks.Load()
	fyne.DoAndWait(func() { test.Tap(u.settings.fwAllow) })
	until(t, "declined", func() bool { return checks.Load() > before && !u.settings.fwAllow.Disabled() })
	if !bar.Visible() {
		t.Error("gone, although it is still blocked")
	}
	decline.Store(false)
	fyne.DoAndWait(func() { test.Tap(u.settings.fwAllow) })
	until(t, "allowed", func() bool { return !bar.Visible() && !u.settings.fwButton.Visible() })
	u.settings.checkNetwork() // waits for any check that is still going
	if bar.Visible() {
		t.Error("an older check brought it back")
	}
}
