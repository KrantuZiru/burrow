package ui

import (
	"context"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"burrow/internal/core"
)

func node(t *testing.T, name string) *core.Node {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	dir := t.TempDir()
	n, err := core.New(core.Options{DataDir: filepath.Join(dir, "data"), Name: name, Port: port, DownloadDir: filepath.Join(dir, "dl"), Loopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		done := false
		fyne.DoAndWait(func() { done = ok() })
		if done {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

// Set BURROW_SHOTS to a folder to keep pictures of each step.
func shot(t *testing.T, u *UI, name string) {
	dir := os.Getenv("BURROW_SHOTS")
	if dir == "" {
		return
	}
	fyne.DoAndWait(func() {
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		png.Encode(f, u.win.Canvas().Capture())
	})
}

func TestBrowseDownloadUpload(t *testing.T) {
	a, b := node(t, "Laptop"), node(t, "Desktop PC")
	b.OnPairRequest = func(r *core.PairRequest) { r.Answer(true) }
	b.OpenPairing()
	o, err := a.StartPair(context.Background(), b.ID(), []string{"127.0.0.1:" + strconv.Itoa(b.Port())})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Confirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Stuff")
	os.MkdirAll(filepath.Join(dir, "Photos"), 0o755)
	os.WriteFile(filepath.Join(dir, "Photos", "cat.jpg"), make([]byte, 3<<20), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o644)
	id, err := b.AddShare(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.SetAccess(id, a.ID(), core.AccessRead)

	app := test.NewTempApp(t)
	app.Settings().SetTheme(newTheme())
	u := &UI{app: app, node: a, win: app.NewWindow("Burrow")}
	owner := &UI{app: app, node: b, win: app.NewWindow("Burrow")}
	fyne.DoAndWait(func() { u.build(); u.win.Show(); owner.build(); owner.win.Show() })
	a.OnChange, b.OnChange = u.changed, owner.changed
	br := u.browser

	shot(t, u, "0-empty")
	fyne.DoAndWait(func() { u.tabs.SelectIndex(2) })
	shot(t, u, "0-transfers")
	fyne.DoAndWait(func() { u.tabs.SelectIndex(0); br.open(b.ID()) })
	until(t, "shares listed", func() bool { return len(br.shares) == 1 })
	shot(t, u, "1-shares")
	fyne.DoAndWait(func() { br.tapped(0) })
	until(t, "folder listed", func() bool { return len(br.items) == 2 })
	if br.items[0].Name != "Photos" {
		t.Error("folders should come first")
	}
	if br.put.Visible() || br.del.Visible() {
		t.Error("a read-only share offers changes")
	}
	if !br.get.Disabled() {
		t.Error("nothing is picked, but Download is enabled")
	}
	shot(t, u, "2-readonly")

	fyne.DoAndWait(func() { test.Tap(br.all); test.Tap(br.get) })
	until(t, "downloads finished", func() bool {
		x := a.Transfers()
		return len(x) == 2 && x[0].State == core.Finished && x[1].State == core.Finished
	})
	if _, err := os.Stat(filepath.Join(a.Config().DownloadDir, "Photos", "cat.jpg")); err != nil {
		t.Error(err)
	}

	// The owner allows changes using the drop-down.
	fyne.DoAndWait(func() {
		owner.tabs.SelectIndex(1)
		owner.refreshShares()
		for _, o := range test.LaidOutObjects(owner.shares) {
			if s, ok := o.(*widget.Select); ok {
				s.SetSelectedIndex(2)
				break
			}
		}
	})
	if got := b.Config().Share(id).Access[a.ID()]; got != core.AccessWrite {
		t.Fatalf("access is %q", got)
	}
	shot(t, owner, "3-owner-shares")
	fyne.DoAndWait(func() { u.tabs.SelectIndex(0); br.open(b.ID()) })
	until(t, "share is writable", func() bool { return len(br.shares) == 1 && br.shares[0].Write })
	fyne.DoAndWait(func() { br.tapped(0) })
	until(t, "folder listed", func() bool { return len(br.items) == 2 })
	if !br.put.Visible() || !br.del.Visible() {
		t.Error("a writable share doesn't offer changes")
	}
	end := float32(0)
	for _, w := range []*button{br.get, br.put, br.putDir, br.mkdir, br.del} {
		if w.Position().X < end || w.Size().Width < w.MinSize().Width {
			t.Errorf("button %q overlaps or is squashed", w.Text)
		}
		end = w.Position().X + w.Size().Width
	}
	shot(t, u, "4-writable")
	src := filepath.Join(t.TempDir(), "new.txt")
	os.WriteFile(src, []byte("new"), 0o644)
	fyne.DoAndWait(func() { br.dropped([]fyne.URI{storage.NewFileURI(src)}) })
	until(t, "upload arrived", func() bool { _, err := os.Stat(filepath.Join(dir, "new.txt")); return err == nil })
	until(t, "upload finished", func() bool { return a.Transfers()[0].State == core.Finished })

	// Losing access shows a reason instead of old contents.
	b.SetAccess(id, a.ID(), "")
	fyne.DoAndWait(func() { u.tabs.SelectIndex(0); br.reload() })
	until(t, "refusal shown", func() bool { return strings.Contains(br.blank.label.Text, "isn't available any more") })
	shot(t, u, "4b-refused")
	fyne.DoAndWait(func() { u.win.Resize(fyne.NewSize(620, 420)) })
	shot(t, u, "4c-small")
	fyne.DoAndWait(func() { u.win.Resize(fyne.NewSize(960, 640)) })
	a.Download(b.ID(), id, "", []core.Entry{{Name: "notes.txt", Size: 5}})
	until(t, "download refused", func() bool { return a.Transfers()[0].State == core.Failed })
	fyne.DoAndWait(func() { u.tabs.SelectIndex(2); u.refresh() })
	shot(t, u, "5-transfers")
	fyne.DoAndWait(func() { u.tabs.SelectIndex(3) })
	shot(t, u, "6-settings")
	fyne.DoAndWait(func() { u.welcome() })
	shot(t, u, "7-welcome")
	fyne.DoAndWait(func() {
		u.win.Canvas().Overlays().Top().Hide()
		dialog.NewCustomConfirm("Pair with Desktop PC", "The codes match", "Cancel", codeView("Check that Desktop PC shows this same code:", "519 037"), nil, u.win).Show()
	})
	shot(t, u, "8-pair")
}

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1500: "1.5 KB", 62914560: "62.9 MB", 3e12: "3 TB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %s, want %s", n, got, want)
		}
	}
}
