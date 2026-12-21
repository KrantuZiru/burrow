package ui

import (
	"errors"
	"io"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"github.com/ncruces/zenity"
)

// The system's own file pickers are used where they exist. On Linux that needs
// zenity or similar, so Fyne's picker is the fallback there and on Android.

func (u *UI) pickFolder(title string, then func(dir string)) {
	fallback := func() {
		dialog.ShowFolderOpen(func(l fyne.ListableURI, err error) {
			if err != nil {
				u.fail(err)
			} else if l != nil && l.Scheme() == "file" {
				then(l.Path())
			} else if l != nil {
				u.fail(errors.New("Android only lets Bunshare use that folder one file at a time, so it can't be picked here"))
			}
		}, u.win)
	}
	if fyne.CurrentDevice().IsMobile() {
		fallback()
		return
	}
	if u.picking {
		return
	}
	u.picking = true
	go func() {
		dir, err := zenity.SelectFile(zenity.Title(title), zenity.Directory())
		fyne.Do(func() {
			u.picking = false
			if err == nil {
				then(dir)
			} else if !errors.Is(err, zenity.ErrCanceled) {
				fallback()
			}
		})
	}()
}

func (u *UI) pickFiles(to place) {
	fallback := func() {
		dialog.ShowFileOpen(func(r fyne.URIReadCloser, err error) {
			if err != nil {
				u.fail(err)
				return
			}
			if r == nil {
				return
			}
			uri := r.URI()
			r.Close()
			if uri.Scheme() == "file" {
				to.upload(u, []string{uri.Path()})
				return
			}
			u.node.UploadStream(to.peer, to.share, to.dir, uri.Name(), func() (io.ReadCloser, error) { return storage.Reader(uri) })
			u.tabs.SelectIndex(2)
		}, u.win)
	}
	if fyne.CurrentDevice().IsMobile() {
		fallback()
		return
	}
	if u.picking {
		return
	}
	u.picking = true
	go func() {
		files, err := zenity.SelectFileMultiple(zenity.Title("Choose files to send"))
		fyne.Do(func() {
			u.picking = false
			if err == nil {
				to.upload(u, files)
			} else if !errors.Is(err, zenity.ErrCanceled) {
				fallback()
			}
		})
	}()
}
