package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

	"bunshare/internal/core"
)

func TestDragRow(t *testing.T) {
	starts, taps := 0, 0
	r := newDragRow(widget.NewLabel("x"))
	r.start, r.tap = func() { starts++ }, func() { taps++ }
	drag := func(steps int) {
		for range steps {
			r.Dragged(&fyne.DragEvent{Dragged: fyne.NewDelta(2, 1)})
		}
		r.DragEnd()
	}
	drag(1) // a click with a shaky hand
	if starts != 0 || taps != 1 {
		t.Fatalf("%d starts, %d taps", starts, taps)
	}
	drag(20)
	drag(20)
	if starts != 2 || taps != 1 {
		t.Fatalf("%d starts, %d taps", starts, taps)
	}
}

func TestDragTakesTickedItems(t *testing.T) {
	b := &browser{items: []core.Entry{{Name: "a"}, {Name: "b"}, {Name: "c"}}, picked: map[string]bool{"a": true, "c": true}}
	if l := b.dragged(b.items[2]); len(l) != 2 || l[0].Name != "a" || l[1].Name != "c" {
		t.Errorf("%v", l)
	}
	if l := b.dragged(b.items[1]); len(l) != 1 || l[0].Name != "b" {
		t.Errorf("%v", l)
	}
}
