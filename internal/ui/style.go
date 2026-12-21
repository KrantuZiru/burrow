package ui

import (
	_ "embed"
	"image/color"
	"os"
	"path/filepath"
	"runtime"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"bunshare/internal/core"
)

// The same look as BunnyBot's theme.py: orange on dark grey, with square
// bevelled controls, from Krantu's old Windows ME desktop. Names match it.

func rgb(v uint32) color.NRGBA { return color.NRGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255} }

var (
	colBG     = rgb(0x3f3f3f) // window and panel grey
	colField  = rgb(0x262626) // lists and entry boxes
	colFG     = rgb(0xf2f2f2)
	colDim    = rgb(0xb9b9b9) // hint text
	colButton = rgb(0x4d4d4d)
	colHot    = rgb(0x5e5e5e)
	colLight  = rgb(0x7a7a7a) // bevel highlight
	colShadow = rgb(0x242424) // bevel shadow
	colEdge   = rgb(0x151515)
	colOff    = rgb(0x8c8c8c) // disabled text
	colOrange = rgb(0xff9a1a)
	colSelect = rgb(0xc85a00) // selected tab, dark enough for white text
	colGrad0  = rgb(0x9a3600) // title strip, left to right
	colGrad1  = rgb(0xffa31a)
	colAccent = rgb(0xffb04a) // headings
	colGood   = rgb(0x7fd684)
	colBad    = rgb(0xff7a6b)
	colTab    = rgb(0x333333)
	colTrough = rgb(0x2b2b2b)
	colWhite  = rgb(0xffffff)
)

type bunnyTheme struct {
	fyne.Theme
	regular, bold fyne.Resource
}

// newTheme uses the classic Microsoft Sans Serif, or Segoe UI when segoe is on.
func newTheme(segoe bool) fyne.Theme {
	t := &bunnyTheme{Theme: theme.DefaultTheme()}
	if runtime.GOOS == "windows" {
		// BunnyBot's fonts. They come with Windows and can't be shipped with the
		// app, so other systems keep Fyne's own. The classic one is the scalable
		// version of Windows ME's MS Sans Serif, and has no separate bold.
		load := func(file string) fyne.Resource {
			b, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "Fonts", file))
			if err != nil {
				return nil
			}
			return fyne.NewStaticResource(file, b)
		}
		if segoe {
			t.regular, t.bold = load("segoeui.ttf"), load("segoeuib.ttf")
		} else {
			t.regular = load("micross.ttf")
			t.bold = t.regular
		}
	}
	return t
}

func (t *bunnyTheme) Font(s fyne.TextStyle) fyne.Resource {
	if !s.Monospace && !s.Italic && !s.Symbol {
		if s.Bold && t.bold != nil {
			return t.bold
		}
		if !s.Bold && t.regular != nil {
			return t.regular
		}
	}
	return t.Theme.Font(s)
}

// Color ignores the light or dark variant: like BunnyBot, there is one look.
func (t *bunnyTheme) Color(n fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch n {
	case theme.ColorNameBackground, theme.ColorNameOverlayBackground, theme.ColorNameMenuBackground, theme.ColorNameHeaderBackground:
		return colBG
	case theme.ColorNameButton:
		return colButton
	case theme.ColorNameDisabledButton:
		return colBG
	case theme.ColorNameDisabled:
		return colOff
	case theme.ColorNameForeground:
		return colFG
	case theme.ColorNameForegroundOnPrimary, theme.ColorNameForegroundOnWarning, theme.ColorNameForegroundOnError, theme.ColorNameForegroundOnSuccess:
		return colEdge
	case theme.ColorNamePlaceHolder:
		return colDim
	case theme.ColorNamePrimary, theme.ColorNameHyperlink:
		return colOrange
	case theme.ColorNameWarning:
		return colAccent
	case theme.ColorNameError:
		return colBad
	case theme.ColorNameSuccess:
		return colGood
	case theme.ColorNameInputBackground:
		return colField
	case theme.ColorNameInputBorder: // also the outline of empty checkboxes
		return colLight
	case theme.ColorNameSeparator:
		return colEdge
	case theme.ColorNameScrollBar:
		return colLight
	case theme.ColorNameScrollBarBackground:
		return colTrough
	case theme.ColorNameSelection:
		return colSelect
	case theme.ColorNameFocus:
		return color.NRGBA{0xff, 0x9a, 0x1a, 0x50}
	case theme.ColorNameHover:
		return color.NRGBA{0xff, 0xff, 0xff, 0x18}
	case theme.ColorNamePressed:
		return color.NRGBA{0, 0, 0, 0x50}
	case theme.ColorNameShadow:
		return color.NRGBA{0, 0, 0, 0x80}
	}
	return t.Theme.Color(n, theme.VariantDark)
}

func (t *bunnyTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius, theme.SizeNameScrollBarRadius, theme.SizeNameButtonRadius,
		theme.SizeNameCardRadius, theme.SizeNameDialogRadius, theme.SizeNamePopupRadius, theme.SizeNameMenuRadius,
		theme.SizeNameInnerWindowRadius, theme.SizeNameWindowButtonRadius, theme.SizeNameModalBlurRadius:
		return 0
	case theme.SizeNameText:
		return 13.5
	case theme.SizeNameInnerPadding:
		return 6
	case theme.SizeNameInlineIcon:
		return 18
	case theme.SizeNameScrollBar:
		return 14
	case theme.SizeNameScrollBarSmall:
		return 8
	}
	return t.Theme.Size(n)
}

// --- bevels ---

// bevel is a one-pixel dark outline with a lit and a shaded side just inside.
type bevel struct {
	edge                     *canvas.Rectangle
	top, left, bottom, right *canvas.Line
}

func newBevel(sunken bool) *bevel {
	lit, dark := color.Color(colLight), color.Color(colShadow)
	if sunken {
		lit, dark = colShadow, colLight
	}
	line := func(c color.Color) *canvas.Line { l := canvas.NewLine(c); l.StrokeWidth = 1; return l }
	b := &bevel{edge: canvas.NewRectangle(color.Transparent), top: line(lit), left: line(lit), bottom: line(dark), right: line(dark)}
	b.edge.StrokeColor, b.edge.StrokeWidth = colEdge, 1
	if sunken { // BunnyBot's lists have only the outline and a lit lower edge
		b.edge.StrokeWidth = 0
	}
	return b
}

func (b *bevel) objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{b.edge, b.top, b.left, b.bottom, b.right}
}

func (b *bevel) resize(s fyne.Size) {
	b.edge.Resize(s)
	in := float32(1.5)
	if b.edge.StrokeWidth == 0 {
		in = 0.5
	}
	x0, y0, x1, y1 := in, in, s.Width-in, s.Height-in
	set := func(l *canvas.Line, ax, ay, bx, by float32) {
		l.Position1, l.Position2 = fyne.NewPos(ax, ay), fyne.NewPos(bx, by)
		l.Refresh()
	}
	set(b.top, x0, y0, x1, y0)
	set(b.left, x0, y0, x0, y1)
	set(b.bottom, x0, y1, x1, y1)
	set(b.right, x1, y0, x1, y1)
}

// button is an ordinary button with a raised bevel.
type button struct{ widget.Button }

func newButton(text string, icon fyne.Resource, tapped func()) *button {
	b := &button{}
	b.Text, b.Icon, b.OnTapped = text, icon, tapped
	b.ExtendBaseWidget(b)
	return b
}

func (b *button) CreateRenderer() fyne.WidgetRenderer {
	r := &bevelRenderer{WidgetRenderer: b.Button.CreateRenderer(), b: newBevel(false)}
	for _, o := range r.WidgetRenderer.Objects() {
		if t, ok := o.(*widget.RichText); ok { // Fyne makes button text bold, BunnyBot doesn't
			if s, ok := t.Segments[0].(*widget.TextSegment); ok {
				s.Style.TextStyle.Bold = false
				t.Refresh()
			}
		}
	}
	return r
}

type bevelRenderer struct {
	fyne.WidgetRenderer
	b *bevel
}

func (r *bevelRenderer) Layout(s fyne.Size) {
	r.WidgetRenderer.Layout(s)
	r.b.resize(s)
	for _, o := range r.WidgetRenderer.Objects() {
		if i, ok := o.(*canvas.Image); ok { // centre on the button, not on the text's line box
			i.Move(fyne.NewPos(i.Position().X, (s.Height-i.Size().Height)/2))
		}
	}
}

func (r *bevelRenderer) Objects() []fyne.CanvasObject {
	return append(append([]fyne.CanvasObject(nil), r.WidgetRenderer.Objects()...), r.b.objects()...)
}

// framed puts a panel behind an object, with a bevel around it.
type framed struct {
	fill  *canvas.Rectangle
	b     *bevel
	inset float32
}

func (f *framed) MinSize(o []fyne.CanvasObject) fyne.Size {
	return o[len(o)-1].MinSize().AddWidthHeight(2*f.inset, 2*f.inset)
}

func (f *framed) Layout(o []fyne.CanvasObject, s fyne.Size) {
	f.fill.Resize(s)
	f.b.resize(s)
	inner := o[len(o)-1]
	inner.Move(fyne.NewPos(f.inset, f.inset))
	inner.Resize(s.SubtractWidthHeight(2*f.inset, 2*f.inset))
}

func frame(inner fyne.CanvasObject, fill color.Color, sunken bool, inset float32) *fyne.Container {
	f := &framed{fill: canvas.NewRectangle(fill), b: newBevel(sunken), inset: inset}
	return container.New(f, append(append([]fyne.CanvasObject{f.fill}, f.b.objects()...), inner)...)
}

// sunken is BunnyBot's black list box; group is its titled box.
func sunken(inner fyne.CanvasObject) *fyne.Container { return frame(inner, colField, true, 2) }

func group(title string, rows ...fyne.CanvasObject) *fyne.Container {
	return frame(container.NewVBox(append([]fyne.CanvasObject{heading(title)}, rows...)...), colBG, false, 6)
}

// --- progress bar ---

type bar struct {
	widget.BaseWidget
	value float32
}

func newBar() *bar { b := &bar{}; b.ExtendBaseWidget(b); return b }

func (b *bar) set(v float64) {
	if float32(v) != b.value {
		b.value = float32(v)
		b.Refresh()
	}
}

func (b *bar) CreateRenderer() fyne.WidgetRenderer {
	r := &barRenderer{w: b, trough: canvas.NewRectangle(colTrough), fill: canvas.NewRectangle(colOrange), b: newBevel(true)}
	return r
}

type barRenderer struct {
	w            *bar
	trough, fill *canvas.Rectangle
	b            *bevel
}

func (r *barRenderer) MinSize() fyne.Size { return fyne.NewSize(60, 14) }
func (r *barRenderer) Destroy()           {}
func (r *barRenderer) Refresh()           { r.Layout(r.w.Size()); r.fill.Refresh() }
func (r *barRenderer) Layout(s fyne.Size) {
	r.trough.Resize(s)
	r.fill.Move(fyne.NewPos(1, 1))
	r.fill.Resize(fyne.NewSize((s.Width-2)*min(max(r.w.value, 0), 1), s.Height-2))
	r.b.resize(s)
}
func (r *barRenderer) Objects() []fyne.CanvasObject {
	return append([]fyne.CanvasObject{r.trough, r.fill}, r.b.objects()...)
}

// --- tabs ---

// tabs is a row of solid tabs, orange for the open one.
type tabs struct {
	view     *fyne.Container
	heads    []*tabHead
	pages    []fyne.CanvasObject
	selected int
	row      *fyne.Container
}

func newTabs() *tabs { return &tabs{} }

func (t *tabs) add(title string, page fyne.CanvasObject) {
	i := len(t.heads)
	h := &tabHead{title: title, tapped: func() { t.SelectIndex(i) }}
	h.ExtendBaseWidget(h)
	t.heads = append(t.heads, h)
	t.pages = append(t.pages, page)
}

func (t *tabs) build() fyne.CanvasObject {
	row := container.New(tightRow{})
	t.row = row
	for _, h := range t.heads {
		row.Add(h)
	}
	var top fyne.CanvasObject = row
	if fyne.CurrentDevice().IsMobile() {
		top = container.NewHScroll(row)
	}
	body := container.NewStack(t.pages...)
	t.view = container.New(tabLayout{}, top, frame(body, colBG, false, 6))
	t.SelectIndex(0)
	return t.view
}

func (t *tabs) rename(i int, title string) {
	if h := t.heads[i]; h.title != title {
		h.title = title
		h.Refresh()
		t.row.Refresh()
	}
}

func (t *tabs) SelectedIndex() int { return t.selected }

func (t *tabs) SelectIndex(i int) {
	t.selected = i
	for j, h := range t.heads {
		h.on = j == i
		h.Refresh()
		if j == i {
			t.pages[j].Show()
		} else {
			t.pages[j].Hide()
		}
	}
}

// tightRow packs tabs side by side; tabLayout puts them right on the page.
type tightRow struct{}

func (tightRow) MinSize(o []fyne.CanvasObject) (s fyne.Size) {
	for _, c := range o {
		m := c.MinSize()
		s.Width += m.Width
		s.Height = max(s.Height, m.Height)
	}
	return s
}

func (tightRow) Layout(o []fyne.CanvasObject, s fyne.Size) {
	x := float32(0)
	for _, c := range o {
		w := c.MinSize().Width
		c.Move(fyne.NewPos(x, 0))
		c.Resize(fyne.NewSize(w, s.Height))
		x += w
	}
}

type tabLayout struct{}

func (tabLayout) MinSize(o []fyne.CanvasObject) fyne.Size {
	a, b := o[0].MinSize(), o[1].MinSize()
	return fyne.NewSize(max(a.Width, b.Width)+12, a.Height+b.Height+5)
}

func (tabLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	h := o[0].MinSize().Height
	o[0].Move(fyne.NewPos(8, 0))
	o[0].Resize(fyne.NewSize(s.Width-16, h))
	o[1].Move(fyne.NewPos(6, h-1))
	o[1].Resize(fyne.NewSize(s.Width-12, s.Height-h-5))
}

type tabHead struct {
	widget.BaseWidget
	title   string
	on, hot bool
	tapped  func()
}

var _ desktop.Hoverable = (*tabHead)(nil)

func (h *tabHead) Tapped(*fyne.PointEvent)        { h.tapped() }
func (h *tabHead) MouseIn(*desktop.MouseEvent)    { h.hot = true; h.Refresh() }
func (h *tabHead) MouseMoved(*desktop.MouseEvent) {}
func (h *tabHead) MouseOut()                      { h.hot = false; h.Refresh() }

func (h *tabHead) CreateRenderer() fyne.WidgetRenderer {
	r := &tabRenderer{h: h, fill: canvas.NewRectangle(colTab), text: canvas.NewText(h.title, colDim), b: newBevel(false)}
	r.text.Alignment = fyne.TextAlignCenter
	r.Refresh()
	return r
}

type tabRenderer struct {
	h    *tabHead
	fill *canvas.Rectangle
	text *canvas.Text
	b    *bevel
}

func (r *tabRenderer) Destroy() {}
func (r *tabRenderer) Objects() []fyne.CanvasObject {
	return append(append([]fyne.CanvasObject{r.fill}, r.b.objects()...), r.text)
}
func (r *tabRenderer) MinSize() fyne.Size {
	return fyne.MeasureText(r.h.title, theme.TextSize(), fyne.TextStyle{}).AddWidthHeight(26, 12)
}
func (r *tabRenderer) Layout(s fyne.Size) {
	r.fill.Resize(s)
	r.text.Resize(s)
	r.b.resize(s)
}
func (r *tabRenderer) Refresh() {
	r.fill.FillColor, r.text.Color, r.b.top.StrokeColor = colTab, colDim, colLight
	if r.h.hot {
		r.fill.FillColor, r.text.Color = colHot, colFG
	}
	if r.h.on {
		r.fill.FillColor, r.text.Color, r.b.top.StrokeColor = colSelect, colWhite, colOrange
	}
	r.b.left.StrokeColor = r.b.top.StrokeColor
	r.text.Text, r.text.TextSize = r.h.title, theme.TextSize()
	for _, o := range r.Objects() {
		o.Refresh()
	}
}

// --- title strip ---

// strip is the orange gradient across the top, with text on the left and
// buttons on the right.
func strip(text, extra *canvas.Text, buttons ...fyne.CanvasObject) fyne.CanvasObject {
	text.TextStyle.Bold = true
	text.Color, extra.Color = colWhite, rgb(0xffe6c2)
	edge := canvas.NewRectangle(colEdge)
	edge.SetMinSize(fyne.NewSize(0, 1))
	row := container.NewHBox(buttons...)
	labels := container.NewHBox(text, extra)
	return container.NewStack(canvas.NewHorizontalGradient(colGrad0, colGrad1),
		container.NewBorder(nil, edge, nil, nil,
			container.New(stripLayout{}, labels, row)))
}

type stripLayout struct{}

func (stripLayout) MinSize(o []fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(o[1].MinSize().Width+24, 43)
}

func (stripLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	for i, c := range o {
		m := c.MinSize()
		x := float32(12)
		if i == 1 {
			x = s.Width - m.Width - 10
		}
		c.Resize(m)
		c.Move(fyne.NewPos(x, (s.Height-m.Height)/2))
	}
}

// --- about ---

// By Arctus. The original, full-size drawing is assets/about.png.
//
//go:embed about.png
var aboutPNG []byte

// about is the picture, version and credit in the corner of Settings.
func about() fyne.CanvasObject {
	art := canvas.NewImageFromResource(fyne.NewStaticResource("about.png", aboutPNG))
	art.FillMode = canvas.ImageFillContain
	art.ScaleMode = canvas.ImageScaleSmooth
	art.SetMinSize(fyne.NewSize(200, 197.5))
	line := func(s string, bold bool) fyne.CanvasObject {
		return widget.NewLabelWithStyle(s, fyne.TextAlignCenter, fyne.TextStyle{Bold: bold})
	}
	return container.NewVBox(sunken(art), line("Bunshare "+core.Version, true), line("Art above by Arctus", false), line("Other art by Lilith", false))
}

// --- empty screens ---

// By Lilith. The original, full-size drawing is assets/lilith.png.
//
//go:embed lilith.png
var lilithPNG []byte

// blank is what a list shows when it has nothing in it: a few words, with
// Lilith standing next to them if there is room.
type blank struct {
	view  *fyne.Container
	art   *canvas.Image
	label *widget.Label
}

func newBlank() *blank {
	b := &blank{art: canvas.NewImageFromResource(fyne.NewStaticResource("lilith.png", lilithPNG)), label: widget.NewLabel("")}
	b.art.FillMode = canvas.ImageFillContain
	b.art.ScaleMode = canvas.ImageScaleSmooth
	b.label.Wrapping = fyne.TextWrapWord
	b.view = container.New(b, b.art, b.label)
	b.say("", false)
	return b
}

// say sets the words. Art is left out for messages that only flash by.
func (b *blank) say(text string, art bool) {
	b.label.SetText(text)
	if art {
		b.art.Show()
	} else {
		b.art.Hide()
	}
	if text == "" {
		b.view.Hide()
	} else {
		b.view.Show()
	}
	b.view.Refresh()
}

func (b *blank) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(120, 60) }

func (b *blank) Layout(_ []fyne.CanvasObject, s fyne.Size) {
	const gap, words = 16, 270
	h := min(s.Height-24, 340)
	w := h * b.art.Aspect()
	if !b.art.Visible() || h < 120 || s.Width < w+gap+160 {
		w = 0
	}
	b.art.Resize(fyne.NewSize(w, h*min(w, 1))) // no size at all when there's no room
	tw := min(s.Width-16, words)
	x := (s.Width - tw) / 2
	if w > 0 {
		tw = min(s.Width-w-gap-16, words)
		x = (s.Width - w - gap - tw) / 2
		b.art.Move(fyne.NewPos(x, (s.Height-h)/2))
		x += w + gap
	}
	b.label.Resize(fyne.NewSize(tw, 10)) // wrap first, then ask for the height
	th := b.label.MinSize().Height
	b.label.Resize(fyne.NewSize(tw, th))
	b.label.Move(fyne.NewPos(x, (s.Height-th)/2))
}
