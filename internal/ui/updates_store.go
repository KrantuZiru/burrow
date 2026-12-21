//go:build store

package ui

import "fyne.io/fyne/v2"

// The Microsoft Store updates this version, so it has no updater of its own.
type updates struct{}

func newUpdates(*UI) *updates                  { return &updates{} }
func (*updates) bar() []fyne.CanvasObject      { return nil }
func (*updates) settings() []fyne.CanvasObject { return nil }
func (*updates) start()                        {}
