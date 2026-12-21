package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver"
	"fyne.io/fyne/v2/widget"

	"bunshare/internal/core"
	"bunshare/internal/dragout"
)

// dragRow is a row of the file list that can be dragged out of the window.
type dragRow struct {
	widget.BaseWidget
	content fyne.CanvasObject
	start   func() // the mouse moved far enough with the button down
	tap     func()
	moved   fyne.Delta
	begun   bool
}

// dragSlop is how far counts as dragging. Fyne says so after 2, which is easy
// to do by accident when clicking.
const dragSlop = 6

func newDragRow(content fyne.CanvasObject) *dragRow {
	r := &dragRow{content: content}
	r.ExtendBaseWidget(r)
	return r
}

func (r *dragRow) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(r.content) }

func (r *dragRow) Dragged(e *fyne.DragEvent) {
	r.moved.DX += e.Dragged.DX
	r.moved.DY += e.Dragged.DY
	if !r.begun && r.moved.DX*r.moved.DX+r.moved.DY*r.moved.DY >= dragSlop*dragSlop {
		r.begun = true
		r.start()
	}
}

func (r *dragRow) DragEnd() {
	if !r.begun {
		r.tap() // Fyne no longer counts this as a click, but it was one
	}
	r.begun, r.moved = false, fyne.Delta{}
}

// dragged lists what a drag that starts on e takes along: everything that is
// ticked if e is too, and otherwise only e.
func (b *browser) dragged(e core.Entry) []core.Entry {
	if b.picked[e.Name] {
		return b.chosen()
	}
	return []core.Entry{e}
}

func (b *browser) dragOut(e core.Entry) {
	if b.share == nil {
		return
	}
	peer, share, dir, items := b.peer, b.share.ID, b.dir, b.dragged(e)
	// Windows takes over the mouse until the files are let go. That has to
	// start from the main loop and not while Fyne is handling the mouse.
	go fyne.Do(func() {
		win, ok := b.u.win.(driver.NativeWindow)
		if !ok {
			return
		}
		win.RunNative(func(c any) {
			if w, ok := c.(driver.WindowsWindowContext); ok && w.HWND != 0 {
				b.u.fail(dragout.Drag(w.HWND, dragSource{b.u.node.DragOut(peer, share, dir, items)}))
			}
		})
	})
}

type dragSource struct{ *core.Dragged }

func (d dragSource) Dropped() { d.Show() }

func (d dragSource) Files() ([]dragout.File, error) {
	files, err := d.Dragged.Files()
	out := make([]dragout.File, len(files))
	for i, f := range files {
		out[i] = dragout.File{Path: f.Path, Dir: f.Dir, Size: f.Size, ModTime: f.ModTime}
	}
	return out, err
}
