package ui

import (
	"context"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"bunshare/internal/core"
	"bunshare/internal/dragout"
	"bunshare/internal/platform"
)

// browser shows what one paired device shares with us. With no share open it
// lists the shares themselves.
type browser struct {
	u    *UI
	view fyne.CanvasObject

	peer   string
	online bool
	shares []core.RemoteShare
	share  *core.RemoteShare
	dir    string
	items  []core.Entry
	picked map[string]bool
	load   int // counts loads, so that a slow answer can't replace a newer one

	where                                    *widget.Label
	blank                                    *blank
	up, unpair, get, put, putDir, mkdir, del *button
	all                                      *widget.Check
	list                                     *widget.List
	bars                                     []fyne.CanvasObject // innermost first
}

func newBrowser(u *UI) *browser {
	b := &browser{u: u, picked: map[string]bool{}}
	b.where = heading("")
	b.where.Truncation = fyne.TextTruncateEllipsis
	b.blank = newBlank()
	b.up = newButton("", theme.NavigateBackIcon(), b.goUp)
	b.unpair = newButton("Unpair", theme.DeleteIcon(), b.askUnpair)
	b.get = newButton("Download", theme.DownloadIcon(), b.download)
	b.get.Importance = widget.HighImportance
	b.put = newButton("Add files", theme.UploadIcon(), func() { u.pickFiles(b.target()) })
	b.putDir = newButton("Add folder", theme.FolderIcon(), func() {
		to := b.target()
		u.pickFolder("Choose a folder to send", func(p string) { to.upload(u, []string{p}) })
	})
	b.mkdir = newButton("New folder", theme.FolderNewIcon(), b.newFolder)
	b.del = newButton("Delete", theme.DeleteIcon(), b.delete)
	b.all = widget.NewCheck("Select all", func(on bool) {
		clear(b.picked)
		if on {
			for _, e := range b.items {
				b.picked[e.Name] = true
			}
		}
		b.buttons()
		b.list.Refresh()
	})
	b.list = widget.NewList(func() int {
		if b.share == nil {
			return len(b.shares)
		}
		return len(b.items)
	}, func() fyne.CanvasObject {
		// Rows keep the column width of this sample text.
		info := widget.NewLabelWithStyle("2026-12-28 23:58   888 MB", fyne.TextAlignTrailing, fyne.TextStyle{})
		row := listRow(container.NewBorder(nil, nil, container.NewHBox(widget.NewCheck("", nil), widget.NewIcon(theme.FileIcon())),
			info, clipped("name")))
		if dragout.Supported {
			return newDragRow(row)
		}
		return row
	}, b.row)
	b.list.OnSelected = func(i widget.ListItemID) { b.list.UnselectAll(); b.tapped(i) }

	row := container.NewHBox(b.all, b.get, layout.NewSpacer(), b.put, b.putDir, b.mkdir, b.del)
	var actions fyne.CanvasObject = row
	if fyne.CurrentDevice().IsMobile() {
		actions = container.NewHScroll(row)
	}
	title := container.NewBorder(nil, nil, b.up, b.unpair, b.where)
	top := container.NewVBox(title, actions)
	b.view = container.NewBorder(top, nil, nil, nil,
		sunken(container.NewStack(b.list, b.blank.view)))
	b.bars = []fyne.CanvasObject{row, title, top, b.view}
	b.redraw()
	return b
}

// place is a folder on another device, fixed at the moment a button was
// pressed: the user may have browsed elsewhere by the time a file picker closes.
type place struct{ peer, share, dir string }

func (b *browser) target() place { return place{b.peer, b.share.ID, b.dir} }

func (p place) upload(u *UI, paths []string) {
	u.node.Upload(p.peer, p.share, p.dir, paths)
	u.tabs.SelectIndex(2)
}

func (b *browser) row(i widget.ListItemID, o fyne.CanvasObject) {
	if r, ok := o.(*dragRow); ok {
		o = r.content
		r.start, r.tap = func() {}, func() { b.tapped(i) }
		if b.share != nil && i < len(b.items) {
			e := b.items[i]
			r.start = func() { b.dragOut(e) }
		}
	}
	c := rowContent(o)
	name, left, info := c.Objects[0].(*widget.Label), c.Objects[1].(*fyne.Container), c.Objects[2].(*widget.Label)
	check, icon := left.Objects[0].(*widget.Check), left.Objects[1].(*widget.Icon)
	check.OnChanged = nil
	if b.share == nil {
		if i >= len(b.shares) {
			return
		}
		s := b.shares[i]
		check.Hide()
		icon.SetResource(theme.FolderIcon())
		name.SetText(s.Name)
		if s.Write {
			info.SetText("can add and delete")
		} else {
			info.SetText("view and download")
		}
		return
	}
	if i >= len(b.items) {
		return
	}
	e := b.items[i]
	check.Show()
	check.SetChecked(b.picked[e.Name])
	check.OnChanged = func(on bool) { b.pick(e.Name, on) }
	name.SetText(e.Name)
	if e.Dir {
		icon.SetResource(theme.FolderIcon())
		info.SetText("")
	} else {
		icon.SetResource(theme.FileIcon())
		info.SetText(e.ModTime.Local().Format("2006-01-02 15:04") + "   " + size(e.Size))
	}
}

func (b *browser) pick(name string, on bool) {
	if on {
		b.picked[name] = true
	} else {
		delete(b.picked, name)
	}
	b.buttons()
}

func (b *browser) tapped(i int) {
	if b.share == nil {
		if i < len(b.shares) {
			s := b.shares[i]
			b.share, b.dir = &s, ""
			b.reload()
		}
		return
	}
	if i >= len(b.items) {
		return
	}
	if e := b.items[i]; e.Dir {
		b.dir = path.Join(b.dir, e.Name)
		b.reload()
	} else {
		b.pick(e.Name, !b.picked[e.Name])
		b.list.RefreshItem(i)
	}
}

func (b *browser) goUp() {
	if b.dir == "" {
		b.share = nil
	} else if b.dir = path.Dir(b.dir); b.dir == "." {
		b.dir = ""
	}
	b.reload()
}

func (b *browser) open(peer string) {
	b.peer, b.share, b.dir, b.shares = peer, nil, "", nil
	b.reload()
	b.u.refreshDevices()
}

// peerChanged reacts to a device coming online, leaving, or being unpaired.
func (b *browser) peerChanged() {
	if b.peer == "" {
		return
	}
	cfg := b.u.node.Config()
	if cfg.Peer(b.peer) == nil {
		b.peer, b.share, b.shares, b.items = "", nil, nil, nil
		b.load++
		b.redraw()
		return
	}
	if on := b.u.node.Status(b.peer).Online; on != b.online {
		b.online = on
		if on && len(b.items)+len(b.shares) == 0 { // don't disturb a list someone is using
			b.reload()
		}
	}
}

func (b *browser) reload() {
	b.load++
	id := b.load
	b.items = nil
	clear(b.picked)
	if b.peer == "" {
		b.redraw()
		return
	}
	b.redraw()
	b.blank.say("Loading...", false)
	peer, share, dir := b.peer, b.share, b.dir
	go func() {
		var shares []core.RemoteShare
		var items []core.Entry
		var err error
		if share == nil {
			shares, err = b.u.node.Shares(peer)
		} else {
			items, err = b.u.node.List(context.Background(), peer, share.ID, dir)
			core.SortEntries(items)
		}
		fyne.Do(func() {
			if id != b.load {
				return
			}
			b.shares, b.items = shares, items
			b.redraw()
			switch {
			case err != nil:
				b.blank.say(sentence(err.Error()), true)
			case share == nil && len(shares) == 0:
				b.blank.say("This device isn't sharing anything with you yet. On it, open Shared folders and give this device access.", true)
			case share != nil && len(items) == 0:
				b.blank.say("This folder is empty.", true)
			}
		})
	}()
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func (b *browser) redraw() {
	b.blank.say("", false)
	if b.peer == "" {
		b.where.SetText("")
		b.blank.say("Pick a device on the left to see what it shares.", true)
		b.up.Hide()
		b.unpair.Hide()
	} else {
		cfg := b.u.node.Config()
		where := ""
		if p := cfg.Peer(b.peer); p != nil {
			where = p.Name
		}
		if b.share != nil {
			where += " / " + b.share.Name
			if b.dir != "" {
				where += " / " + strings.ReplaceAll(b.dir, "/", " / ")
			}
			b.up.Show()
			b.unpair.Hide()
		} else {
			b.up.Hide()
			b.unpair.Show()
		}
		b.where.SetText(where)
	}
	b.buttons()
	b.list.Refresh()
	b.list.ScrollToTop()
}

func (b *browser) buttons() {
	show := func(on bool, ws ...interface {
		Show()
		Hide()
	}) {
		for _, w := range ws {
			if on {
				w.Show()
			} else {
				w.Hide()
			}
		}
	}
	write := b.share != nil && b.share.Write
	show(b.share != nil, b.all, b.get)
	show(write, b.put, b.putDir, b.mkdir, b.del)
	for _, w := range []*button{b.get, b.del} {
		if len(b.picked) == 0 {
			w.Disable()
		} else {
			w.Enable()
		}
	}
	if all := len(b.items) > 0 && len(b.picked) == len(b.items); b.all.Checked != all {
		f := b.all.OnChanged // don't let this count as a click
		b.all.OnChanged = nil
		b.all.SetChecked(all)
		b.all.OnChanged = f
	}
	// Showing a hidden button doesn't make its row arrange itself again.
	for _, c := range b.bars {
		c.Refresh()
	}
}

func (b *browser) chosen() []core.Entry {
	var out []core.Entry
	for _, e := range b.items {
		if b.picked[e.Name] {
			out = append(out, e)
		}
	}
	return out
}

func (b *browser) download() {
	b.u.node.Download(b.peer, b.share.ID, b.dir, b.chosen())
	clear(b.picked)
	b.buttons()
	b.list.Refresh()
	b.u.tabs.SelectIndex(2)
}

func (b *browser) dropped(uris []fyne.URI) {
	if b.share == nil || !b.share.Write || b.u.tabs.SelectedIndex() != 0 {
		dialog.ShowInformation("Where should this go?", "Open a folder on one of your devices that you're allowed to add to, then drop files here.", b.u.win)
		return
	}
	var paths []string
	for _, u := range uris {
		if u.Scheme() == "file" {
			paths = append(paths, u.Path())
		}
	}
	b.target().upload(b.u, paths)
}

func (b *browser) newFolder() {
	to := b.target()
	e := widget.NewEntry()
	d := dialog.NewForm("New folder", "Create", "Cancel", []*widget.FormItem{widget.NewFormItem("Name", e)}, func(ok bool) {
		name := strings.TrimSpace(e.Text)
		if !ok || name == "" {
			return
		}
		go func() {
			_, err := b.u.node.Mkdir(context.Background(), to.peer, to.share, to.dir, name)
			fyne.Do(func() { b.u.fail(err); b.reload() })
		}()
	}, b.u.win)
	d.Resize(fyne.NewSize(400, 160))
	d.Show()
}

func (b *browser) delete() {
	to, items := b.target(), b.chosen()
	what := "\"" + items[0].Name + "\""
	if len(items) > 1 {
		what = "these " + strconv.Itoa(len(items)) + " items"
	}
	dialog.ShowConfirm("Delete "+what+"?", "They move to a hidden .bunshare-trash folder inside the shared folder,\nwhere the owner can get them back.", func(ok bool) {
		if !ok {
			return
		}
		go func() {
			var first error
			for _, e := range items {
				if err := b.u.node.Delete(to.peer, to.share, path.Join(to.dir, e.Name)); err != nil && first == nil {
					first = err
				}
			}
			fyne.Do(func() { b.u.fail(first); b.reload() })
		}()
	}, b.u.win)
}

func (b *browser) askUnpair() {
	peer := b.peer
	cfg := b.u.node.Config()
	p := cfg.Peer(peer)
	if p == nil {
		return
	}
	dialog.ShowConfirm("Unpair "+p.Name+"?", "It loses access to everything you share, right away.\nYou'd have to compare codes again to reconnect.", func(ok bool) {
		if ok {
			b.u.fail(b.u.node.Unpair(peer))
		}
	}, b.u.win)
}

// --- settings ---

// Replaced in tests.
var firewallReady, setupFirewall = platform.FirewallReady, platform.SetupFirewall

type settingsTab struct {
	u               *UI
	view            fyne.CanvasObject
	name            *widget.Entry
	dir, addr       *widget.Label
	fwText, pubText *widget.Label
	fwButton        *button
	fwBox           *fyne.Container
	fwBar           *fyne.Container // on every tab, while other devices can't connect
	fwAllow         *button
	checking        sync.Mutex
	start           *widget.Check
}

func wrapped(s string) *widget.Label {
	l := widget.NewLabel(s)
	l.Wrapping = fyne.TextWrapWord
	return l
}

func newSettings(u *UI) *settingsTab {
	s := &settingsTab{u: u, name: widget.NewEntry(), dir: clipped(""), addr: wrapped("")}
	s.name.SetText(u.node.Config().Name)
	saveName := func() {
		u.fail(u.node.SetName(s.name.Text))
		s.name.SetText(u.node.Config().Name)
	}
	s.name.OnSubmitted = func(string) { saveName() }

	s.start = widget.NewCheck("Run on startup", nil)
	s.start.SetChecked(platform.Autostart())
	s.start.OnChanged = func(on bool) {
		if on != platform.Autostart() {
			u.setStartup(on)
		}
	}
	if !platform.CanAutostart {
		s.start.Hide()
	}

	s.fwAllow = newButton("Allow", nil, func() { s.setupFirewall() })
	s.fwAllow.Importance = widget.HighImportance
	s.fwBar = noticeBar(canvas.NewText("Windows is blocking other devices from connecting to Bunshare", colWhite), s.fwAllow,
		newButton("Later", nil, func() { s.fwBar.Hide(); u.content.Refresh() }))
	s.fwText, s.pubText = wrapped(""), wrapped("")
	s.fwButton = newButton("Allow through firewall", nil, func() { s.setupFirewall() })
	s.pubText.Hide()
	s.fwBox = group("Windows firewall", s.fwText, container.NewHBox(s.fwButton), s.pubText)
	if !platform.HasFirewall {
		s.fwBox.Hide()
	} else {
		go s.checkNetwork()
	}

	segoe := widget.NewCheck("Newer font (Segoe UI)", nil)
	segoe.SetChecked(u.node.Config().SegoeFont)
	segoe.OnChanged = func(on bool) {
		u.fail(u.node.SetSegoeFont(on))
		u.app.Settings().SetTheme(newTheme(on))
	}
	look := group("Font", segoe)
	if runtime.GOOS != "windows" {
		look.Hide() // both fonts come with Windows
	}

	id := widget.NewLabel(u.node.ID())
	id.Wrapping = fyne.TextWrapBreak
	id.Selectable = true
	rows := []fyne.CanvasObject{
		group("This device's name", container.NewBorder(nil, nil, nil, newButton("Save", nil, saveName), s.name)),
		group("Downloads go to", container.NewBorder(nil, nil, nil, newButton("Change", nil, func() {
			u.pickFolder("Choose where downloads go", func(p string) { u.fail(u.node.SetDownloadDir(p)); s.refresh() })
		}), s.dir)),
		group("Startup", s.start),
	}
	rows = append(rows, u.updates.settings()...)
	rows = append(rows, look, s.fwBox, group("This device's address", s.addr), group("Key fingerprint", id))
	s.view = container.NewVBox(rows...)
	if fyne.CurrentDevice().IsMobile() { // too narrow for two columns
		s.view = scrollPage(container.NewVBox(s.view, about()))
	} else {
		s.view = container.NewBorder(nil, nil, nil, container.NewVBox(layout.NewSpacer(), about()), scrollPage(s.view))
	}
	return s
}

func (s *settingsTab) refresh() {
	s.dir.SetText(s.u.node.Config().DownloadDir)
	s.addr.SetText(strings.Join(core.LocalAddrs(), ", ") + "  (port " + strconv.Itoa(s.u.node.Port()) + ")")
}

func (s *settingsTab) setupFirewall() {
	s.fwButton.Disable()
	s.fwAllow.Disable()
	go func() {
		err := setupFirewall()
		fyne.Do(func() { s.fwButton.Enable(); s.fwAllow.Enable(); s.u.fail(err) })
		s.checkNetwork()
	}()
}

func (s *settingsTab) checkNetwork() {
	s.checking.Lock() // or a slow check could finish last and show old news
	defer s.checking.Unlock()
	public := platform.PublicNetworks() // takes a second or so
	ready := firewallReady()
	fyne.Do(func() {
		// The rule is for one file, so it's missing after the program was moved.
		// The first run asks for it by itself.
		if s.fwBar.Hidden = ready || !s.u.node.Config().SetupDone; s.u.content != nil {
			s.u.content.Refresh()
		}
		if ready {
			s.fwText.SetText("Bunshare is allowed, only from your local network.")
			s.fwButton.Hide()
		} else {
			s.fwText.SetText("Other devices probably can't reach this one yet. Windows will ask for admin permission once.")
			s.fwButton.Show()
		}
		if len(public) > 0 {
			s.pubText.Show()
			s.pubText.Importance = widget.WarningImportance
			s.pubText.SetText("Windows has \"" + strings.Join(public, "\", \"") + "\" set as a Public network, so it blocks Bunshare there. " +
				"If that's your home network, change it to Private in Windows Settings > Network & internet > (your connection) > Properties.")
		} else {
			s.pubText.Hide()
		}
	})
}

// noticeBar is a line under the title strip, hidden until there's something to say.
func noticeBar(text *canvas.Text, buttons ...fyne.CanvasObject) *fyne.Container {
	b := container.NewPadded(container.NewBorder(nil, nil, container.NewPadded(text), container.NewHBox(buttons...)))
	b.Hide()
	return b
}

// welcome is shown the first time Bunshare runs.
func (u *UI) welcome() {
	name := widget.NewEntry()
	name.SetText(u.node.Config().Name)
	start := widget.NewCheck("Run on startup", nil)
	start.SetChecked(true)
	items := []fyne.CanvasObject{wrapped("Bunshare shares folders between your own devices, directly over your local network. Nothing is shared until you pair a device and give it access."),
		heading("What should other devices call this one?"), name}
	if platform.CanAutostart {
		items = append(items, start)
	}
	if platform.HasFirewall && !platform.FromStore() {
		items = append(items, wrapped("Next, Windows asks for admin permission once, so your other devices can connect. The rule only covers your local network."))
	}
	d := dialog.NewCustomWithoutButtons("Welcome to Bunshare", container.NewVBox(items...), u.win)
	ok := newButton("Continue", nil, func() {
		d.Hide()
		u.fail(u.node.SetName(name.Text))
		u.settings.name.SetText(u.node.Config().Name)
		if platform.CanAutostart {
			u.setStartup(start.Checked)
		}
		u.fail(u.node.FinishSetup())
		// Add the rule before listening, or Windows shows its own popup first.
		go func() {
			var err error
			if platform.HasFirewall && !platform.FirewallReady() {
				err = platform.SetupFirewall()
			}
			fyne.Do(func() { u.fail(err); u.startNode() })
			u.settings.checkNetwork()
		}()
	})
	ok.Importance = widget.HighImportance
	d.SetButtons([]fyne.CanvasObject{ok})
	d.Resize(fyne.NewSize(520, 380))
	d.Show()
}
