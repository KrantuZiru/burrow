// Package ui is Bunshare's window and tray icon.
package ui

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/ncruces/zenity"

	"bunshare/internal/core"
	"bunshare/internal/platform"
)

//go:embed icon.png
var iconPNG []byte

var Icon = fyne.NewStaticResource("icon.png", iconPNG)

type UI struct {
	app     fyne.App
	win     fyne.Window // nil until first shown
	content fyne.CanvasObject
	node    *core.Node

	tabs      *tabs
	title     *canvas.Text // on the orange strip
	online    *canvas.Text
	pauseBtn  *button
	devices   *fyne.Container // left column, rebuilt on change
	pairNote  *widget.Label
	browser   *browser
	shares    *fyne.Container
	transfers *transferList
	settings  *settingsTab
	updates   *updates
	pauseItem *fyne.MenuItem
	startItem *fyne.MenuItem
	trayMenu  *fyne.Menu

	pending atomic.Bool
	focused bool // the window is in front
	picking bool // a system file picker is open
}

// Run shows the app until it is quit.
func Run(a fyne.App, node *core.Node, hidden bool, ready func(show func())) {
	a.Settings().SetTheme(newTheme(node.Config().SegoeFont))
	u := &UI{app: a, node: node}
	u.build()
	node.OnChange = u.changed
	node.OnTransferFailed = func() { fyne.Do(u.transfers.failed) }
	node.OnPairRequest = func(r *core.PairRequest) { fyne.Do(func() { u.incomingPair(r) }) }
	ready(func() { fyne.Do(u.show) })
	if node.Config().SetupDone {
		u.startNode()
		if !hidden {
			u.show()
		}
	} else {
		u.show()
		u.welcome()
	}
	u.updates.start()
	a.Run()
}

func (u *UI) startNode() {
	warning, err := u.node.Start()
	u.fail(errors.Join(err, warning))
	u.refresh()
}

// window makes the window the first time it's needed. Fyne crashes if its
// settings or Windows' light or dark mode change while there is a window that
// was never shown, which is how the app would otherwise wait in the tray.
func (u *UI) window() fyne.Window {
	if u.win != nil {
		return u.win
	}
	u.win = u.app.NewWindow("Bunshare")
	u.win.SetIcon(Icon)
	u.win.SetPadded(false)
	u.win.SetContent(u.content)
	u.win.Resize(fyne.NewSize(960, 640))
	u.win.CenterOnScreen()
	u.win.SetOnDropped(func(_ fyne.Position, uris []fyne.URI) { u.browser.dropped(uris) })
	if _, ok := u.app.(desktop.App); ok {
		u.win.SetCloseIntercept(u.win.Hide)
	}
	return u.win
}

func (u *UI) show() {
	u.window().Show()
	u.win.RequestFocus()
	if w, ok := u.win.(driver.NativeWindow); ok { // the title bar matches BunnyBot's
		w.RunNative(func(c any) {
			if c, ok := c.(driver.WindowsWindowContext); ok {
				platform.ColorTitleBar(c.HWND, 0x2b2b2b, 0xffffff, 0x151515)
			}
		})
	}
}

func (u *UI) refreshStrip() {
	cfg := u.node.Config()
	on := 0
	for _, p := range cfg.Peers {
		if u.node.Status(p.ID).Online {
			on++
		}
	}
	u.title.Text, u.pauseBtn.Text = "Sharing as "+cfg.Name, "Pause sharing"
	if cfg.Paused {
		u.title.Text, u.pauseBtn.Text = "Sharing is paused", "Resume sharing"
	}
	u.online.Text = fmt.Sprintf("   %d of %d devices online", on, len(cfg.Peers))
	if len(cfg.Peers) == 0 {
		u.online.Text = "   No devices paired yet"
	}
	u.title.TextSize, u.online.TextSize = theme.TextSize(), theme.TextSize()
	u.pauseBtn.Refresh()
	if u.win != nil {
		u.content.Refresh()
	}
}

func (u *UI) build() {
	u.browser = newBrowser(u)
	u.devices = container.NewVBox()
	u.shares = container.NewVBox()
	u.transfers = newTransferList(u)
	u.updates = newUpdates(u)
	u.settings = newSettings(u)
	u.pairNote = widget.NewLabel("")
	u.pairNote.Wrapping = fyne.TextWrapWord
	u.pairNote.Hide()

	allow := newButton("Allow pairing", theme.VisibilityIcon(), func() {
		u.node.OpenPairing()
		u.refresh()
	})
	left := container.NewBorder(nil,
		container.NewVBox(widget.NewSeparator(), u.pairNote, allow,
			container.NewGridWithColumns(2,
				newButton("By address", theme.ContentAddIcon(), u.pairByAddress),
				newButton("Refresh", theme.ViewRefreshIcon(), func() { go u.node.Refresh(); u.browser.reload() }))),
		nil, nil, sunken(container.NewVScroll(u.devices)))

	var devicesTab fyne.CanvasObject
	if fyne.CurrentDevice().IsMobile() {
		devicesTab = container.NewVSplit(left, u.browser.view)
	} else {
		split := container.NewHSplit(left, u.browser.view)
		split.Offset = 0.3
		devicesTab = split
	}

	addShare := newButton("Share a folder", theme.FolderNewIcon(), u.addShare)
	addShare.Importance = widget.HighImportance
	hint := widget.NewLabel("New folders start out private. Choose below which paired devices can see each one.")
	hint.Wrapping = fyne.TextWrapWord

	u.tabs = newTabs()
	u.tabs.add("Devices", devicesTab)
	u.tabs.add("Shared folders", container.NewBorder(container.NewVBox(hint, container.NewHBox(addShare)), nil, nil, nil, scrollPage(u.shares)))
	u.tabs.add("Transfers", u.transfers.view)
	u.tabs.add("Settings", u.settings.view)

	u.title, u.online = canvas.NewText("", colWhite), canvas.NewText("", colWhite)
	u.pauseBtn = newButton("Pause sharing", nil, u.togglePause)
	buttons := []fyne.CanvasObject{u.pauseBtn}
	if !fyne.CurrentDevice().IsMobile() { // the window's X only hides Bunshare
		buttons = append(buttons, newButton("Quit", nil, u.app.Quit))
	}
	u.content = container.NewBorder(container.NewVBox(append(append([]fyne.CanvasObject{strip(u.title, u.online, buttons...), u.settings.fwBar}, u.updates.bar()...),
		container.NewGridWrap(fyne.NewSize(1, 2)))...), nil, nil, nil, u.tabs.build())
	u.app.Lifecycle().SetOnEnteredForeground(func() { u.focused = true })
	u.app.Lifecycle().SetOnExitedForeground(func() { u.focused = false })

	if d, ok := u.app.(desktop.App); ok {
		u.pauseItem = fyne.NewMenuItem("Pause sharing", u.togglePause)
		u.trayMenu = fyne.NewMenu("Bunshare", fyne.NewMenuItem("Open Bunshare", u.show), u.pauseItem)
		if platform.CanAutostart {
			u.startItem = fyne.NewMenuItem("Run on startup", func() { u.setStartup(!platform.Autostart()) })
			u.startItem.Checked = platform.Autostart()
			u.trayMenu.Items = append(u.trayMenu.Items, u.startItem)
		}
		d.SetSystemTrayIcon(Icon)
		d.SetSystemTrayMenu(u.trayMenu) // adds Quit by itself
	}
	go func() { // progress bars and the pairing countdown
		for range time.Tick(400 * time.Millisecond) {
			fyne.Do(func() { u.transfers.tick(); u.updatePairNote() })
		}
	}()
	u.refresh()
}

// changed is called from background goroutines, often in bursts.
func (u *UI) changed() {
	if u.pending.Swap(true) {
		return
	}
	time.AfterFunc(100*time.Millisecond, func() {
		u.pending.Store(false)
		fyne.Do(u.refresh)
	})
}

func (u *UI) refresh() {
	u.refreshStrip()
	u.refreshDevices()
	u.refreshShares()
	u.transfers.refresh()
	u.settings.refresh()
	u.browser.peerChanged()
	if u.pauseItem != nil {
		label := "Pause sharing"
		if u.node.Config().Paused {
			label = "Resume sharing"
		}
		if u.pauseItem.Label != label {
			u.pauseItem.Label = label
			u.trayMenu.Refresh()
		}
	}
}

// setStartup turns "Run on startup" on or off, and makes the checkbox and the
// tray menu show what really happened.
func (u *UI) setStartup(on bool) {
	err := platform.SetAutostart(on)
	now := platform.Autostart()
	u.settings.start.SetChecked(now)
	if u.startItem != nil {
		u.startItem.Checked = now
		u.trayMenu.Refresh()
	}
	u.fail(err)
}

func (u *UI) togglePause() {
	if err := u.node.SetPaused(!u.node.Config().Paused); err != nil {
		u.fail(err)
	}
}

func (u *UI) fail(err error) {
	if err != nil {
		u.show()
		dialog.ShowError(err, u.win)
	}
}

func heading(s string) *widget.Label {
	l := widget.NewLabel(s)
	l.TextStyle.Bold = true
	l.Importance = widget.WarningImportance // the accent colour
	return l
}

// listRow keeps a list's rows clear of its scrollbar, which is drawn on top.
func listRow(row fyne.CanvasObject) fyne.CanvasObject {
	return container.New(layout.NewCustomPaddedLayout(0, 0, 0, 16), row)
}

func rowContent(o fyne.CanvasObject) *fyne.Container {
	return o.(*fyne.Container).Objects[0].(*fyne.Container)
}

// scrollPage scrolls a page and leaves room beside it for the scrollbar.
func scrollPage(page fyne.CanvasObject) fyne.CanvasObject {
	return container.NewVScroll(container.New(layout.NewCustomPaddedLayout(0, 0, 0, 14), page))
}

func clipped(s string) *widget.Label {
	l := widget.NewLabel(s)
	l.Truncation = fyne.TextTruncateEllipsis
	return l
}

func shortID(id string) string { return id[:4] + "-" + id[4:8] }

// --- devices ---

func (u *UI) updatePairNote() {
	if u.node.PairingOpen() {
		u.pairNote.SetText("Other devices can ask to pair with \"" + u.node.Config().Name + "\" for the next few minutes.")
		u.pairNote.Show()
	} else {
		u.pairNote.Hide()
	}
}

func (u *UI) refreshDevices() {
	cfg := u.node.Config()
	rows := []fyne.CanvasObject{heading("My devices")}
	for _, p := range cfg.Peers {
		st := u.node.Status(p.ID)
		dot := canvas.NewCircle(theme.Color(theme.ColorNameDisabled))
		if st.Online {
			dot.FillColor = theme.Color(theme.ColorNameSuccess)
		}
		b := newButton(p.Name, nil, func() { u.browser.open(p.ID) })
		b.Alignment = widget.ButtonAlignLeading
		if u.browser.peer == p.ID {
			b.Importance = widget.HighImportance
		}
		rows = append(rows, container.NewBorder(nil, nil,
			container.NewCenter(container.NewGridWrap(fyne.NewSize(12, 12), dot)), nil, b))
	}
	if len(cfg.Peers) == 0 {
		l := widget.NewLabel("None yet. Start Bunshare on another device, click \"Allow pairing\" there, then pick it below.")
		l.Wrapping = fyne.TextWrapWord
		rows = append(rows, l)
	}
	rows = append(rows, heading("Nearby, not paired"))
	near := u.node.Nearby()
	for _, d := range near {
		rows = append(rows, container.NewBorder(nil, nil, nil,
			newButton("Pair", nil, func() { u.startPair(d.ID, d.Name, d.Addrs) }),
			clipped(d.Name+"  "+shortID(d.ID))))
	}
	if len(near) == 0 {
		rows = append(rows, widget.NewLabel("Looking..."))
	}
	u.devices.Objects = rows
	u.devices.Refresh()
	u.updatePairNote()
}

func (u *UI) pairByAddress() {
	e := widget.NewEntry()
	e.SetPlaceHolder("192.168.1.20")
	d := dialog.NewForm("Pair by address", "Pair", "Cancel", []*widget.FormItem{{Text: "IP address", Widget: e,
		HintText: "It's shown in Settings on the other device"}}, func(ok bool) {
		if !ok {
			return
		}
		s := strings.TrimSpace(e.Text)
		if _, err := netip.ParseAddr(s); err == nil {
			s += ":" + strconv.Itoa(core.DefaultPort)
		}
		if _, err := netip.ParseAddrPort(s); err != nil {
			u.fail(errors.New("that isn't an IP address like 192.168.1.20"))
			return
		}
		u.startPair("", s, []string{s})
	}, u.win)
	d.Resize(fyne.NewSize(420, 200))
	d.Show()
}

func codeView(intro, code string) fyne.CanvasObject {
	t := canvas.NewText(code, theme.Color(theme.ColorNamePrimary))
	t.TextSize = 44
	t.TextStyle = fyne.TextStyle{Bold: true, Monospace: true}
	t.Alignment = fyne.TextAlignCenter
	l := widget.NewLabel(intro)
	l.Wrapping = fyne.TextWrapWord
	warn := widget.NewLabel("If the codes are different, cancel: something is interfering with the connection.")
	warn.Wrapping = fyne.TextWrapWord
	return container.NewVBox(l, t, warn)
}

func (u *UI) wait(title, text string, cancel func()) *dialog.CustomDialog {
	bar := widget.NewProgressBarInfinite()
	d := dialog.NewCustom(title, "Cancel", container.NewVBox(widget.NewLabel(text), bar), u.win)
	d.SetOnClosed(cancel)
	d.Show()
	return d
}

func (u *UI) startPair(id, name string, addrs []string) {
	ctx, cancel := context.WithCancel(context.Background())
	wait := u.wait("Pairing", "Contacting "+name+"...", cancel)
	go func() {
		o, err := u.node.StartPair(ctx, id, addrs)
		gaveUp := ctx.Err() != nil
		fyne.Do(func() {
			wait.Hide()
			if gaveUp {
				if o != nil {
					go o.Cancel()
				}
				return
			}
			if err != nil {
				u.fail(err)
				return
			}
			d := dialog.NewCustomConfirm("Pair with "+o.Name, "The codes match", "Cancel",
				codeView("Check that "+o.Name+" shows this same code:", o.Code), func(ok bool) {
					if !ok {
						go o.Cancel()
						return
					}
					u.finishPair(o)
				}, u.win)
			d.Resize(fyne.NewSize(460, 300))
			d.Show()
		})
	}()
}

func (u *UI) finishPair(o *core.Outgoing) {
	ctx, cancel := context.WithCancel(context.Background())
	wait := u.wait("Pairing", "Now confirm the code on "+o.Name+"...", cancel)
	go func() {
		err := o.Confirm(ctx)
		gaveUp := ctx.Err() != nil
		fyne.Do(func() {
			wait.Hide()
			switch {
			case err == nil:
				dialog.ShowInformation("Paired", o.Name+" is now one of your devices.\nNothing is shared with it until you choose to, under Shared folders.", u.win)
			case !gaveUp:
				u.fail(err)
			}
		})
	}()
}

func (u *UI) incomingPair(r *core.PairRequest) {
	u.show()
	var wait *dialog.CustomDialog
	d := dialog.NewCustomConfirm("Pair with "+r.Name+"?", "The codes match", "Decline",
		codeView(r.Name+" wants to pair. Check that it shows this same code:", r.Code), func(ok bool) {
			r.Answer(ok)
			if ok {
				wait = dialog.NewCustomWithoutButtons("Pairing", widget.NewLabel("Now confirm the code on "+r.Name+"..."), u.win)
				wait.Show()
			}
		}, u.win)
	d.Resize(fyne.NewSize(460, 300))
	d.Show()
	go func() {
		<-r.Done()
		fyne.Do(func() {
			if wait != nil {
				wait.Hide()
			} else {
				r.Answer(false)
				d.Hide()
			}
			if r.Paired() {
				dialog.ShowInformation("Paired", r.Name+" is now one of your devices.\nNothing is shared with it until you choose to, under Shared folders.", u.win)
			}
		})
	}()
}

// --- shared folders ---

var accessLabels = []string{"No access", "Can view and download", "Can also add and delete"}

func accessIndex(level string) int {
	switch level {
	case core.AccessRead:
		return 1
	case core.AccessWrite:
		return 2
	}
	return 0
}

func (u *UI) addShare() {
	u.pickFolder("Choose a folder to share", func(dir string) {
		if _, err := u.node.AddShare(dir); err != nil {
			u.fail(err)
		}
	})
}

func (u *UI) refreshShares() {
	cfg := u.node.Config()
	var rows []fyne.CanvasObject
	for _, s := range cfg.Shares {
		var lines []fyne.CanvasObject
		for _, p := range cfg.Peers {
			sel := widget.NewSelect(accessLabels, nil)
			was := accessIndex(s.Access[p.ID])
			sel.SetSelectedIndex(was)
			sel.OnChanged = func(string) {
				level := []string{"", core.AccessRead, core.AccessWrite}[sel.SelectedIndex()]
				if err := u.node.SetAccess(s.ID, p.ID, level); err != nil {
					u.fail(err)
				}
			}
			lines = append(lines, container.NewGridWithColumns(2, clipped(p.Name), sel))
		}
		if len(lines) == 0 {
			lines = append(lines, widget.NewLabel("Pair a device first, then choose its access here."))
		}
		remove := newButton("Stop sharing", theme.CancelIcon(), func() {
			dialog.ShowConfirm("Stop sharing "+s.Name+"?", "Other devices lose access right away. The folder itself isn't touched.", func(ok bool) {
				if ok {
					u.fail(u.node.RemoveShare(s.ID))
				}
			}, u.win)
		})
		open := newButton("", theme.FolderOpenIcon(), func() { u.fail(platform.OpenFolder(s.Path)) })
		top := container.NewBorder(nil, nil, nil, container.NewHBox(open, remove), clipped(s.Path))
		rows = append(rows, group(s.Name, append([]fyne.CanvasObject{top}, lines...)...))
	}
	if len(rows) == 0 {
		rows = append(rows, widget.NewLabel("You aren't sharing anything."))
	}
	u.shares.Objects = rows
	u.shares.Refresh()
}

// --- transfers ---

type transferList struct {
	u     *UI
	view  fyne.CanvasObject
	list  *widget.List
	empty *blank
	items []core.Transfer
	live  bool

	total, counts *widget.Label // the summary above the list
	speed         speedometer
	unseen        int // failures since the tab was last open
	notify        *time.Timer
}

func newTransferList(u *UI) *transferList {
	t := &transferList{u: u, empty: newBlank()}
	t.empty.say("Nothing yet. Downloads and uploads show up here.", true)
	t.list = widget.NewList(func() int { return len(t.items) }, func() fyne.CanvasObject {
		return listRow(container.NewBorder(nil, nil, widget.NewIcon(theme.DownloadIcon()), newButton("", theme.CancelIcon(), nil),
			container.NewVBox(clipped("name"), newBar(), clipped("detail"))))
	}, t.row)
	t.total, t.counts = heading(""), clipped("")
	t.view = container.NewBorder(container.NewVBox(container.NewHBox(
		newButton("Open download folder", theme.FolderOpenIcon(), func() { u.fail(platform.OpenFolder(u.node.Config().DownloadDir)) }),
		layout.NewSpacer(),
		newButton("Clear finished", theme.ContentClearIcon(), u.node.ClearTransfers)),
		container.NewBorder(nil, nil, t.total, nil, t.counts)),
		nil, nil, nil, sunken(container.NewStack(t.list, t.empty.view)))
	return t
}

func (t *transferList) row(i widget.ListItemID, o fyne.CanvasObject) {
	if i >= len(t.items) {
		return
	}
	x := t.items[i]
	c := rowContent(o)
	mid := c.Objects[0].(*fyne.Container)
	icon, btn := c.Objects[1].(*widget.Icon), c.Objects[2].(*button)
	dir := "from"
	icon.SetResource(theme.DownloadIcon())
	if x.Upload {
		dir = "to"
		icon.SetResource(theme.UploadIcon())
	}
	mid.Objects[0].(*widget.Label).SetText(x.Name + "  " + dir + " " + x.Peer)
	prog := mid.Objects[1].(*bar)
	switch {
	case x.Total > 0:
		prog.set(min(float64(x.Done)/float64(x.Total), 1))
	case x.State == core.Finished:
		prog.set(1)
	default:
		prog.set(0)
	}
	detail := string(x.State)
	switch x.State {
	case core.Running:
		detail = size(x.Done) + " of " + size(x.Total)
		if !x.Sized {
			detail = "Looking through the folder..."
			break
		}
		if s := time.Since(x.Started).Seconds(); s > 1 {
			rate := float64(x.Done) / s
			detail += ", " + size(int64(rate)) + "/s"
			if rate > 0 && x.Total > x.Done {
				detail += ", " + span(float64(x.Total-x.Done)/rate) + " left"
			}
		}
	case core.Failed:
		detail = "Failed: " + x.Err
	case core.Finished:
		detail = "Done, " + size(x.Done)
		if x.Files > 1 {
			detail += fmt.Sprintf(" in %d files", x.Files)
		}
		if x.SavedAs != "" {
			detail += ", saved to " + x.SavedAs
		}
	}
	l := mid.Objects[2].(*widget.Label)
	l.Importance = widget.MediumImportance
	if x.State == core.Failed {
		l.Importance = widget.DangerImportance
	}
	l.SetText(detail)
	had := btn.Visible()
	if x.State == core.Queued || x.State == core.Running {
		btn.OnTapped = func() { t.u.node.CancelTransfer(x.ID) }
		btn.Show()
	} else {
		btn.Hide()
	}
	if btn.Visible() != had { // let the rest of the row use the space, or give it back
		c.Refresh()
	}
}

func (t *transferList) refresh() {
	t.items = t.u.node.Transfers()
	t.live = false
	for _, x := range t.items {
		t.live = t.live || x.State == core.Running
	}
	if len(t.items) == 0 {
		t.empty.view.Show()
	} else {
		t.empty.view.Hide()
	}
	s := summarize(t.items, t.speed.rate())
	t.total.SetText(s.total)
	t.counts.SetText(s.counts)
	t.view.Refresh()
	t.list.Refresh()
}

func (t *transferList) tick() {
	t.speed.sample(time.Now(), t.u.node.Moved())
	if t.live {
		t.refresh()
	}
	if t.unseen > 0 && t.u.tabs.SelectedIndex() == 2 && t.u.focused {
		t.unseen = 0
		t.badge()
	}
}

// failed is called for every failed transfer. A burst of them makes only one
// notification.
func (t *transferList) failed() {
	t.unseen++
	t.badge()
	if t.notify != nil {
		return
	}
	t.notify = time.AfterFunc(3*time.Second, func() {
		fyne.Do(func() {
			t.notify = nil
			if t.unseen > 0 {
				notify(failureText(t.unseen))
			}
		})
	})
}

func (t *transferList) badge() {
	title := "Transfers"
	if t.unseen > 0 {
		title = fmt.Sprintf("Transfers (%d failed)", t.unseen)
	}
	t.u.tabs.rename(2, title)
}

func failureText(n int) string {
	if n == 1 {
		return "A transfer failed. Open the Transfers tab in Bunshare to see why."
	}
	return fmt.Sprintf("%d transfers failed. Open the Transfers tab in Bunshare to see why.", n)
}

// notify shows a system notification. Only pass it fixed text: some systems
// build these by running a script, and names from other devices could be
// crafted to break out of it.
func notify(text string) {
	go func() {
		if err := zenity.Notify(text, zenity.Title("Bunshare"), zenity.WarningIcon); err != nil {
			fyne.Do(func() { fyne.CurrentApp().SendNotification(fyne.NewNotification("Bunshare", text)) })
		}
	}()
}

// speedometer works out the speed over the last few seconds.
type speedometer struct {
	at    []time.Time
	moved []int64
}

const speedWindow = 8 * time.Second

func (s *speedometer) sample(now time.Time, moved int64) {
	s.at, s.moved = append(s.at, now), append(s.moved, moved)
	for len(s.at) > 2 && now.Sub(s.at[1]) >= speedWindow {
		s.at, s.moved = s.at[1:], s.moved[1:]
	}
}

func (s *speedometer) rate() float64 {
	n := len(s.at) - 1
	if n < 1 {
		return 0
	}
	d := s.at[n].Sub(s.at[0]).Seconds()
	if d <= 0 {
		return 0
	}
	return float64(s.moved[n]-s.moved[0]) / d
}

type summary struct{ total, counts string }

func summarize(items []core.Transfer, rate float64) summary {
	n := map[core.State]int{}
	var left int64
	unsized := false
	for _, x := range items {
		n[x.State]++
		if x.State == core.Running || x.State == core.Queued {
			left += max(x.Total-x.Done, 0)
			unsized = unsized || !x.Sized
		}
	}
	var s summary
	if busy := n[core.Running] + n[core.Queued]; busy > 0 {
		s.total = "Working out the time left..."
		if rate >= 1000 && left > 0 {
			s.total = span(float64(left)/rate) + " left"
			if unsized { // a waiting folder isn't measured until its turn
				s.total = "At least " + s.total
			}
			s.total += "  at  " + size(int64(rate)) + "/s"
		}
		s.counts = size(left) + " to go"
	} else if len(items) > 0 {
		s.total = "Nothing running"
	}
	for _, c := range []struct {
		state core.State
		word  string
	}{{core.Running, "running"}, {core.Queued, "waiting"}, {core.Finished, "done"}, {core.Failed, "failed"}, {core.Cancelled, "cancelled"}} {
		if n[c.state] > 0 {
			if s.counts != "" {
				s.counts += ", "
			}
			s.counts += fmt.Sprintf("%d %s", n[c.state], c.word)
		}
	}
	return s
}

// span writes a number of seconds the way you'd say it.
func span(sec float64) string {
	s := int64(math.Ceil(sec))
	switch {
	case s < 60:
		return fmt.Sprintf("%d sec", max(s, 1))
	case s < 3600:
		return fmt.Sprintf("%d min %d sec", s/60, s%60)
	case s < 100*3600:
		return fmt.Sprintf("%d h %d min", s/3600, s%3600/60)
	}
	return "Days"
}

func size(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	f := float64(n)
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		f /= 1000
		if f < 1000 {
			return fmt.Sprintf("%.3g %s", f, u)
		}
	}
	return fmt.Sprintf("%.0f PB", f/1000)
}

// Fatal shows why Bunshare can't start, then quits.
func Fatal(a fyne.App, err error) {
	a.Settings().SetTheme(newTheme(false))
	w := a.NewWindow("Bunshare")
	w.Resize(fyne.NewSize(520, 220))
	msg := widget.NewLabel("Bunshare can't start: " + err.Error())
	msg.Wrapping = fyne.TextWrapWord
	w.SetContent(container.NewBorder(nil, newButton("Close", nil, a.Quit), nil, nil, msg))
	w.ShowAndRun()
}
