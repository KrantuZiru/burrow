//go:build !store

package ui

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"bunshare/internal/core"
	"bunshare/internal/update"
)

// updates looks for new versions, and installs one when asked to.
type updates struct {
	u        *UI
	exe      string // read at the start, because it changes once the file is moved
	found    *update.Release
	busy     bool
	told     string // the version the user has had a notification about
	view     *fyne.Container
	text     *canvas.Text
	get      *button
	status   *widget.Label
	check    *button
	find     func(context.Context) (*update.Release, error) // these are replaced in tests
	put      func(r *update.Release, exe string, progress func(float64)) error
	restart  func(exe string) error
	quit     func()
	openPage func(string)
}

func newUpdates(u *UI) *updates {
	p := &updates{u: u, find: update.Check, restart: update.Restart, quit: u.app.Quit}
	p.put = func(r *update.Release, exe string, progress func(float64)) error {
		return r.Install(context.Background(), exe, progress)
	}
	p.openPage = func(s string) {
		if a, err := url.Parse(s); err == nil {
			u.fail(u.app.OpenURL(a))
		}
	}
	if exe, err := os.Executable(); err == nil {
		if p.exe, err = filepath.EvalSymlinks(exe); err != nil {
			p.exe = exe
		}
	}
	p.text = canvas.NewText("", colWhite)
	p.get = newButton("Update", nil, p.update)
	p.get.Importance = widget.HighImportance
	later := newButton("Later", nil, func() { p.view.Hide(); u.content.Refresh() })
	p.view = container.NewPadded(container.NewBorder(nil, nil, container.NewPadded(p.text), container.NewHBox(p.get, later)))
	p.view.Hide()
	return p
}

func (p *updates) bar() []fyne.CanvasObject { return []fyne.CanvasObject{p.view} }

func (p *updates) settings() []fyne.CanvasObject {
	auto := widget.NewCheck("Check once a day", nil)
	auto.SetChecked(!p.u.node.Config().NoUpdateCheck)
	auto.OnChanged = func(on bool) { p.u.fail(p.u.node.SetUpdateCheck(on)) }
	p.status = wrapped("Looks for a new version on GitHub. Nothing is installed until you choose Update.")
	p.check = newButton("Check now", nil, func() { p.look(true) })
	return []fyne.CanvasObject{group("Updates", container.NewBorder(nil, nil, nil, p.check, auto), p.status)}
}

func (p *updates) start() {
	go func() {
		if p.exe != "" {
			time.Sleep(time.Minute) // it works, so the previous version can go
			update.CleanUp(p.exe)
		}
		for {
			fyne.Do(func() {
				if c := p.u.node.Config(); c.SetupDone && !c.NoUpdateCheck {
					p.look(false)
				}
			})
			time.Sleep(24 * time.Hour)
		}
	}()
}

// look checks for a new version. Problems are only shown if the user asked.
func (p *updates) look(asked bool) {
	if p.busy {
		return
	}
	p.busy = true
	p.check.Disable()
	if asked {
		p.status.SetText("Checking...")
	}
	go func() {
		r, err := p.find(context.Background())
		fyne.Do(func() {
			p.busy = false
			p.check.Enable()
			switch {
			case err != nil && asked:
				p.status.SetText("Couldn't check: " + err.Error() + ".")
			case err == nil && r == nil:
				p.status.SetText("Bunshare " + core.Version + " is the newest version.")
			case r != nil:
				p.show(r)
				if !asked && !p.u.focused && p.told != r.Version {
					notify("A new version of Bunshare is ready. Open Bunshare to update.")
				}
				p.told = r.Version
			}
		})
	}()
}

func (p *updates) show(r *update.Release) {
	p.found = r
	p.get.Text = "Update"
	if !r.CanInstall() {
		p.get.Text = "Open download page"
	}
	p.get.Refresh()
	p.say("Bunshare " + r.Version + " is available")
	p.view.Show()
	p.u.content.Refresh()
}

func (p *updates) say(s string) {
	p.text.Text = s
	p.text.Refresh()
	p.status.SetText(s + ".")
}

func (p *updates) update() {
	if p.busy || p.found == nil {
		return
	}
	if !p.found.CanInstall() || p.exe == "" {
		p.openPage(p.found.Page())
		return
	}
	for _, t := range p.u.node.Transfers() {
		if t.State == core.Queued || t.State == core.Running {
			dialog.ShowConfirm("Update now?", "Bunshare restarts to update, which stops the transfers that are still running.", func(ok bool) {
				if ok {
					p.install()
				}
			}, p.u.win)
			return
		}
	}
	p.install()
}

func (p *updates) install() {
	r := p.found
	p.busy = true
	p.get.Disable()
	p.check.Disable()
	last := -1
	go func() {
		err := p.put(r, p.exe, func(part float64) {
			if n := int(part * 100); n != last {
				last = n
				fyne.Do(func() { p.say(fmt.Sprintf("Downloading Bunshare %s: %d%%", r.Version, n)) })
			}
		})
		if err == nil {
			err = p.restart(p.exe)
		}
		fyne.Do(func() {
			p.busy = false
			p.get.Enable()
			p.check.Enable()
			if err == nil {
				p.say("Restarting")
				p.quit()
				return
			}
			p.show(r)
			d := dialog.NewCustomConfirm("Couldn't update", "Yes", "No", wrapped(err.Error()+".\n\nOpen the download page instead?"), func(ok bool) {
				if ok {
					p.openPage(r.Page())
				}
			}, p.u.win)
			d.Resize(fyne.NewSize(460, 0))
			d.Show()
		})
	}()
}
