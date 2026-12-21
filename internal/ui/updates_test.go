//go:build !store

package ui

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"bunshare/internal/update"
)

func TestUpdateBar(t *testing.T) {
	app := test.NewTempApp(t)
	app.Settings().SetTheme(newTheme(false))
	u := &UI{app: app, node: node(t, "Laptop")}
	fyne.DoAndWait(func() { u.build(); u.window().Show() })
	p := u.updates
	var found *update.Release
	var problem error
	installed, restarted, quit, page := 0, 0, 0, ""
	p.find = func(context.Context) (*update.Release, error) { return found, problem }
	p.put = func(_ *update.Release, _ string, progress func(float64)) error {
		progress(0.5)
		installed++
		return problem
	}
	p.restart = func(string) error { restarted++; return nil }
	p.quit = func() { quit++ }
	p.openPage = func(s string) { page = s }
	look := func() {
		fyne.DoAndWait(func() { p.look(true) })
		until(t, "checked", func() bool { return !p.busy })
	}

	look()
	if p.view.Visible() {
		t.Error("offers an update when there is none")
	}
	problem = errors.New("GitHub can't be reached")
	look()
	if p.view.Visible() || p.status.Text != "Couldn't check: GitHub can't be reached." {
		t.Error(p.status.Text)
	}

	problem, found = nil, &update.Release{Version: "9.0.0"} // nothing for this system
	look()
	fyne.DoAndWait(func() { test.Tap(p.get) })
	if installed != 0 || page != found.Page() {
		t.Error("should have opened the download page")
	}

	if runtime.GOOS == "darwin" {
		return
	}
	found = &update.Release{Version: "9.0.0", Files: map[string]update.File{runtime.GOOS + "/" + runtime.GOARCH: {Name: "x"}}}
	look()
	fyne.DoAndWait(func() { u.tabs.SelectIndex(3) })
	shot(t, u, "update")
	if !p.view.Visible() || installed != 0 {
		t.Error("should offer the update, and wait to be asked")
	}
	problem = errors.New("disk full")
	fyne.DoAndWait(func() { test.Tap(p.get) })
	until(t, "failed", func() bool { return !p.busy })
	shot(t, u, "update-failed")
	if quit != 0 || restarted != 0 || p.get.Disabled() {
		t.Error("a failed update has to leave this version running")
	}
	problem = nil
	fyne.DoAndWait(func() { test.Tap(p.get) })
	until(t, "installed", func() bool { return quit == 1 })
	if installed != 2 || restarted != 1 {
		t.Error(installed, restarted)
	}
}
