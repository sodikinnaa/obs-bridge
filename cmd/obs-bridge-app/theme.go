package main

import (
	"fmt"
	"image/color"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// ---------------- Palet (sama dengan Print Monitor) ----------------

const (
	cBg     fyne.ThemeColorName = "pm-bg"
	cBg2    fyne.ThemeColorName = "pm-bg2"
	cCard   fyne.ThemeColorName = "pm-card"
	cTopbar fyne.ThemeColorName = "pm-topbar"
	cText   fyne.ThemeColorName = "pm-text"
	cText2  fyne.ThemeColorName = "pm-text2"
	cMuted  fyne.ThemeColorName = "pm-muted"
	cLine   fyne.ThemeColorName = "pm-line"
	cLine2  fyne.ThemeColorName = "pm-line2"
	cSegOn  fyne.ThemeColorName = "pm-segon"
	cShot   fyne.ThemeColorName = "pm-shot"
	cBlue   fyne.ThemeColorName = "pm-blue"
	cGreen  fyne.ThemeColorName = "pm-green"
	cAmber  fyne.ThemeColorName = "pm-amber"
	cRed    fyne.ThemeColorName = "pm-red"
	cViolet fyne.ThemeColorName = "pm-violet"
)

func hexColor(s string) color.NRGBA {
	var r, g, b uint8
	fmt.Sscanf(strings.TrimPrefix(s, "#"), "%02x%02x%02x", &r, &g, &b)
	return color.NRGBA{r, g, b, 0xff}
}

var lightPal = map[fyne.ThemeColorName]color.NRGBA{
	cBg: hexColor("#f3f5f9"), cBg2: hexColor("#eaeef5"), cCard: hexColor("#ffffff"), cTopbar: hexColor("#ffffff"),
	cText: hexColor("#0f172a"), cText2: hexColor("#334155"), cMuted: hexColor("#64748b"),
	cLine: hexColor("#e2e8f0"), cLine2: hexColor("#cbd5e1"), cSegOn: hexColor("#ffffff"), cShot: hexColor("#0b0f17"),
	cBlue: hexColor("#2563eb"), cGreen: hexColor("#16a34a"), cAmber: hexColor("#d97706"), cRed: hexColor("#dc2626"), cViolet: hexColor("#7c3aed"),
}

var darkPal = map[fyne.ThemeColorName]color.NRGBA{
	cBg: hexColor("#0b0f17"), cBg2: hexColor("#111725"), cCard: hexColor("#141a26"), cTopbar: hexColor("#0e131d"),
	cText: hexColor("#e5e9f2"), cText2: hexColor("#c3cad8"), cMuted: hexColor("#8b95a8"),
	cLine: hexColor("#232b3b"), cLine2: hexColor("#2f3a4f"), cSegOn: hexColor("#26304a"), cShot: hexColor("#05070b"),
	cBlue: hexColor("#4f8bff"), cGreen: hexColor("#22c55e"), cAmber: hexColor("#f59e0b"), cRed: hexColor("#f05252"), cViolet: hexColor("#a78bfa"),
}

// appTheme: mode "light", "dark", atau "system" (ikuti Ubuntu).
type appTheme struct{ mode string }

func (t *appTheme) dark(v fyne.ThemeVariant) bool {
	switch t.mode {
	case "light":
		return false
	case "dark":
		return true
	}
	return v == theme.VariantDark
}

func alpha(c color.NRGBA, a uint8) color.NRGBA { c.A = a; return c }

func (t *appTheme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	dark := t.dark(v)
	p := lightPal
	if dark {
		p = darkPal
	}
	if c, ok := p[n]; ok {
		return c
	}
	overlay := alpha(p[cText], 0x0c)
	if dark {
		overlay = color.NRGBA{0xff, 0xff, 0xff, 0x10}
	}
	switch n {
	case theme.ColorNameBackground:
		return p[cBg]
	case theme.ColorNameForeground:
		return p[cText]
	case theme.ColorNameForegroundOnPrimary, theme.ColorNameForegroundOnError, theme.ColorNameForegroundOnSuccess, theme.ColorNameForegroundOnWarning:
		return color.White
	case theme.ColorNameButton, theme.ColorNameInputBackground, theme.ColorNameMenuBackground, theme.ColorNameOverlayBackground:
		return p[cCard]
	case theme.ColorNameDisabledButton, theme.ColorNameHeaderBackground:
		return p[cBg2]
	case theme.ColorNameDisabled, theme.ColorNamePlaceHolder:
		return p[cMuted]
	case theme.ColorNameHover:
		return overlay
	case theme.ColorNamePressed:
		return alpha(overlay, overlay.A*2)
	case theme.ColorNamePrimary, theme.ColorNameHyperlink:
		return p[cBlue]
	case theme.ColorNameFocus:
		return alpha(p[cBlue], 0x66)
	case theme.ColorNameSelection:
		return alpha(p[cBlue], 0x2e)
	case theme.ColorNameInputBorder:
		return p[cLine2]
	case theme.ColorNameSeparator:
		return p[cLine]
	case theme.ColorNameScrollBar:
		return alpha(p[cMuted], 0x77)
	case theme.ColorNameShadow:
		if dark {
			return color.NRGBA{0, 0, 0, 0x55}
		}
		return alpha(p[cText], 0x1c)
	case theme.ColorNameSuccess:
		return p[cGreen]
	case theme.ColorNameWarning:
		return p[cAmber]
	case theme.ColorNameError:
		return p[cRed]
	}
	if dark {
		return theme.DefaultTheme().Color(n, theme.VariantDark)
	}
	return theme.DefaultTheme().Color(n, theme.VariantLight)
}

func (t *appTheme) Font(s fyne.TextStyle) fyne.Resource     { return theme.DefaultTheme().Font(s) }
func (t *appTheme) Icon(n fyne.ThemeIconName) fyne.Resource { return theme.DefaultTheme().Icon(n) }
func (t *appTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameText:
		return 13.5
	case theme.SizeNameHeadingText:
		return 21
	case theme.SizeNameSubHeadingText:
		return 17
	case theme.SizeNameCaptionText:
		return 11.5
	case theme.SizeNameInputRadius:
		return 8
	case theme.SizeNameSelectionRadius:
		return 7
	case theme.SizeNameInnerPadding:
		return 8
	case theme.SizeNamePadding:
		return 4
	}
	return theme.DefaultTheme().Size(n)
}

func col(n fyne.ThemeColorName) color.NRGBA {
	return color.NRGBAModel.Convert(theme.Color(n)).(color.NRGBA)
}

// soft mencampur warna dengan warna kartu (mirip color-mix di CSS).
func soft(n fyne.ThemeColorName, amount float32) color.NRGBA {
	a, b := col(n), col(cCard)
	if amount <= 0 || amount >= 1 {
		return a
	}
	m := func(x, y uint8) uint8 { return uint8(float32(x)*amount + float32(y)*(1-amount)) }
	return color.NRGBA{m(a.R, b.R), m(a.G, b.G), m(a.B, b.B), 0xff}
}

// ---------------- Ikon garis (sama dengan dashboard web) ----------------

var iconPaths = map[string]string{
	"home":    `<path d="M3 10.5 12 3l9 7.5V20a1 1 0 0 1-1 1h-5v-6h-6v6H4a1 1 0 0 1-1-1z"/>`,
	"video":   `<rect x="2.5" y="6" width="13" height="12" rx="2"/><path d="m15.5 10 6-3.5v11l-6-3.5"/>`,
	"folder":  `<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`,
	"key":     `<circle cx="8" cy="15" r="4"/><path d="m11 12 8-8m-3 3 3 3m-5-1 2 2"/>`,
	"list":    `<path d="M8 6h13M8 12h13M8 18h13M3.5 6h.5M3.5 12h.5M3.5 18h.5"/>`,
	"sun":     `<circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>`,
	"moon":    `<path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"/>`,
	"monitor": `<rect x="2.5" y="4" width="19" height="13" rx="2"/><path d="M8 21h8m-4-4v4"/>`,
	"upload":  `<path d="M12 16V4m0 0-5 5m5-5 5 5M4 17v2a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2"/>`,
	"image":   `<rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-5-5L5 21"/>`,
	"film":    `<rect x="3" y="3" width="18" height="18" rx="2"/><path d="M7 3v18M17 3v18M3 8h4m10 0h4M3 16h4m10 0h4"/>`,
	"globe":   `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/>`,
	"file":    `<path d="M14 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z"/><path d="M14 3v6h6"/>`,
	"alert":   `<path d="M12 3 2 20h20zM12 10v4m0 3h.5"/>`,
	"check":   `<circle cx="12" cy="12" r="9"/><path d="m8 12 3 3 5-6"/>`,
	"x":       `<circle cx="12" cy="12" r="9"/><path d="m9 9 6 6m0-6-6 6"/>`,
	"radio":   `<circle cx="12" cy="12" r="2"/><path d="M16.2 7.8a6 6 0 0 1 0 8.4M7.8 16.2a6 6 0 0 1 0-8.4M19 5a10 10 0 0 1 0 14M5 19A10 10 0 0 1 5 5"/>`,
	"rec":     `<circle cx="12" cy="12" r="9"/><circle cx="12" cy="12" r="4" fill="CURRENT"/>`,
	"gauge":   `<path d="M12 14l4-4M4 18a9 9 0 1 1 16 0"/>`,
	"cpu":     `<rect x="6" y="6" width="12" height="12" rx="2"/><path d="M9 2v4m6-4v4M9 18v4m6-4v4M2 9h4M2 15h4m12-6h4m-4 6h4"/>`,
	"skip":    `<path d="m5 4 10 8-10 8zM19 5v14"/>`,
	"layers":  `<path d="m12 3 9 5-9 5-9-5zM3 13l9 5 9-5"/>`,
}

var (
	iconMu    sync.Mutex
	iconCache = map[string]fyne.Resource{}
)

func lineIcon(name string, c color.NRGBA) fyne.Resource {
	hex := fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	key := name + "-" + hex[1:]
	iconMu.Lock()
	defer iconMu.Unlock()
	if r, ok := iconCache[key]; ok {
		return r
	}
	body := strings.ReplaceAll(iconPaths[name], "CURRENT", hex)
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="48" height="48"><g fill="none" stroke="` + hex +
		`" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">` + body + `</g></svg>`
	r := fyne.NewStaticResource("ico-"+key+".svg", []byte(svg))
	iconCache[key] = r
	return r
}

// ---------------- Komponen yang ikut berganti warna saat tema berubah ----------------

// panel: kotak bersudut bulat dengan isi, seperti .card / .stat di Print Monitor.
type panel struct {
	widget.BaseWidget
	Fill, Stroke       fyne.ThemeColorName
	FillMix, StrokeMix float32 // 0 = warna penuh; 0.14 = versi lembut
	Radius             float32
	PadX, PadY         float32
	Min                fyne.Size
	Content            fyne.CanvasObject
}

func newPanel(fill, stroke fyne.ThemeColorName, radius, pad float32, content fyne.CanvasObject) *panel {
	p := &panel{Fill: fill, Stroke: stroke, Radius: radius, PadX: pad, PadY: pad, Content: content}
	p.ExtendBaseWidget(p)
	return p
}

func (p *panel) CreateRenderer() fyne.WidgetRenderer {
	r := &panelRenderer{p: p, rect: canvas.NewRectangle(color.Transparent)}
	r.Refresh()
	return r
}

type panelRenderer struct {
	p    *panel
	rect *canvas.Rectangle
}

func (r *panelRenderer) Layout(s fyne.Size) {
	r.rect.Resize(s)
	if r.p.Content != nil {
		r.p.Content.Move(fyne.NewPos(r.p.PadX, r.p.PadY))
		r.p.Content.Resize(fyne.NewSize(s.Width-2*r.p.PadX, s.Height-2*r.p.PadY))
	}
}

func (r *panelRenderer) MinSize() fyne.Size {
	m := fyne.NewSize(2*r.p.PadX, 2*r.p.PadY)
	if r.p.Content != nil {
		m = m.Add(r.p.Content.MinSize())
	}
	return m.Max(r.p.Min)
}

func (r *panelRenderer) Refresh() {
	p := r.p
	if p.Fill != "" {
		r.rect.FillColor = soft(p.Fill, p.FillMix)
	} else {
		r.rect.FillColor = color.Transparent
	}
	if p.Stroke != "" {
		r.rect.StrokeColor = soft(p.Stroke, p.StrokeMix)
		r.rect.StrokeWidth = 1
	} else {
		r.rect.StrokeWidth = 0
	}
	r.rect.CornerRadius = p.Radius
	r.rect.Refresh()
}

func (r *panelRenderer) Objects() []fyne.CanvasObject {
	if r.p.Content == nil {
		return []fyne.CanvasObject{r.rect}
	}
	return []fyne.CanvasObject{r.rect, r.p.Content}
}
func (r *panelRenderer) Destroy() {}

// ico: ikon garis berwarna tema.
type ico struct {
	widget.BaseWidget
	Name  string
	Color fyne.ThemeColorName
	Px    float32
}

func newIco(name string, c fyne.ThemeColorName, size float32) *ico {
	i := &ico{Name: name, Color: c, Px: size}
	i.ExtendBaseWidget(i)
	return i
}

func (i *ico) Set(name string, c fyne.ThemeColorName) { i.Name, i.Color = name, c; i.Refresh() }

func (i *ico) CreateRenderer() fyne.WidgetRenderer {
	img := canvas.NewImageFromResource(nil)
	img.FillMode = canvas.ImageFillContain
	r := &icoRenderer{i: i, img: img}
	r.Refresh()
	return r
}

type icoRenderer struct {
	i   *ico
	img *canvas.Image
}

func (r *icoRenderer) Layout(s fyne.Size)           { r.img.Resize(s) }
func (r *icoRenderer) MinSize() fyne.Size           { return fyne.NewSquareSize(r.i.Px) }
func (r *icoRenderer) Refresh()                     { r.img.Resource = lineIcon(r.i.Name, col(r.i.Color)); r.img.Refresh() }
func (r *icoRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.img} }
func (r *icoRenderer) Destroy()                     {}

// textw: teks kecil berwarna tema (untuk chip, keterangan, angka statistik).
type textw struct {
	widget.BaseWidget
	Text  string
	Color fyne.ThemeColorName
	Px    float32
	Bold  bool
}

func newText(s string, c fyne.ThemeColorName, size float32, bold bool) *textw {
	t := &textw{Text: s, Color: c, Px: size, Bold: bold}
	t.ExtendBaseWidget(t)
	return t
}

func (t *textw) SetText(s string) {
	if t.Text != s {
		t.Text = s
		t.Refresh()
	}
}

func (t *textw) CreateRenderer() fyne.WidgetRenderer {
	r := &textRenderer{t: t, txt: canvas.NewText("", color.Black)}
	r.Refresh()
	return r
}

type textRenderer struct {
	t   *textw
	txt *canvas.Text
}

func (r *textRenderer) Layout(s fyne.Size) {
	m := r.txt.MinSize()
	r.txt.Resize(m)
	r.txt.Move(fyne.NewPos(0, (s.Height-m.Height)/2))
}
func (r *textRenderer) MinSize() fyne.Size { return r.txt.MinSize() }
func (r *textRenderer) Refresh() {
	r.txt.Text = r.t.Text
	r.txt.Color = col(r.t.Color)
	r.txt.TextSize = r.t.Px
	r.txt.TextStyle = fyne.TextStyle{Bold: r.t.Bold}
	r.txt.Refresh()
}
func (r *textRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.txt} }
func (r *textRenderer) Destroy()                     {}

// dot: titik status.
type dot struct {
	widget.BaseWidget
	Color fyne.ThemeColorName
}

func newDot(c fyne.ThemeColorName) *dot { d := &dot{Color: c}; d.ExtendBaseWidget(d); return d }
func (d *dot) Set(c fyne.ThemeColorName) {
	if d.Color != c {
		d.Color = c
		d.Refresh()
	}
}
func (d *dot) CreateRenderer() fyne.WidgetRenderer {
	ring, c := canvas.NewCircle(color.Transparent), canvas.NewCircle(color.Black)
	r := &dotRenderer{d: d, ring: ring, c: c}
	r.Refresh()
	return r
}

type dotRenderer struct {
	d       *dot
	ring, c *canvas.Circle
}

func (r *dotRenderer) Layout(s fyne.Size) {
	r.ring.Resize(fyne.NewSquareSize(14))
	r.ring.Move(fyne.NewPos(0, (s.Height-14)/2))
	r.c.Resize(fyne.NewSquareSize(8))
	r.c.Move(fyne.NewPos(3, (s.Height-8)/2))
}
func (r *dotRenderer) MinSize() fyne.Size { return fyne.NewSquareSize(14) }
func (r *dotRenderer) Refresh() {
	c := col(r.d.Color)
	r.c.FillColor = c
	r.ring.FillColor = alpha(c, 0x38)
	r.c.Refresh()
	r.ring.Refresh()
}
func (r *dotRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.ring, r.c} }
func (r *dotRenderer) Destroy()                     {}

// segBtn: tombol di grup tersegmen (tab dan pilihan tema).
type segBtn struct {
	widget.BaseWidget
	Icon, Text string
	On         bool
	OnTapped   func()
	hover      bool
}

func newSeg(icon, text string, tap func()) *segBtn {
	b := &segBtn{Icon: icon, Text: text, OnTapped: tap}
	b.ExtendBaseWidget(b)
	return b
}

func (b *segBtn) SetOn(on bool) {
	if b.On != on {
		b.On = on
		b.Refresh()
	}
}
func (b *segBtn) Tapped(*fyne.PointEvent) {
	if b.OnTapped != nil {
		b.OnTapped()
	}
}
func (b *segBtn) Cursor() desktop.Cursor         { return desktop.PointerCursor }
func (b *segBtn) MouseIn(*desktop.MouseEvent)    { b.hover = true; b.Refresh() }
func (b *segBtn) MouseMoved(*desktop.MouseEvent) {}
func (b *segBtn) MouseOut()                      { b.hover = false; b.Refresh() }

func (b *segBtn) CreateRenderer() fyne.WidgetRenderer {
	r := &segRenderer{b: b, bg: canvas.NewRectangle(color.Transparent), ic: newIco(b.Icon, cMuted, 15), txt: canvas.NewText(b.Text, color.Black)}
	r.txt.TextSize = 13
	r.txt.TextStyle = fyne.TextStyle{Bold: true}
	r.Refresh()
	return r
}

type segRenderer struct {
	b   *segBtn
	bg  *canvas.Rectangle
	ic  *ico
	txt *canvas.Text
}

func (r *segRenderer) padX() float32 {
	if r.b.Text == "" {
		return 8
	}
	return 13
}

func (r *segRenderer) MinSize() fyne.Size {
	w := 2*r.padX() + 15
	if r.b.Text != "" {
		w += 7 + r.txt.MinSize().Width
	}
	return fyne.NewSize(w, 30)
}

func (r *segRenderer) Layout(s fyne.Size) {
	r.bg.Resize(s)
	content := r.MinSize().Width - 2*r.padX()
	x := (s.Width - content) / 2
	r.ic.Resize(fyne.NewSquareSize(15))
	r.ic.Move(fyne.NewPos(x, (s.Height-15)/2))
	t := r.txt.MinSize()
	r.txt.Resize(t)
	r.txt.Move(fyne.NewPos(x+22, (s.Height-t.Height)/2))
}

func (r *segRenderer) Refresh() {
	c := cMuted
	if r.b.On || r.b.hover {
		c = cText
	}
	if r.b.On {
		r.bg.FillColor = col(cSegOn)
		r.bg.StrokeColor = alpha(col(cText), 0x10)
		r.bg.StrokeWidth = 1
	} else {
		r.bg.FillColor = color.Transparent
		r.bg.StrokeWidth = 0
	}
	r.bg.CornerRadius = 7
	r.bg.Refresh()
	r.ic.Set(r.b.Icon, c)
	r.txt.Text = r.b.Text
	r.txt.Color = col(c)
	r.txt.Refresh()
}

func (r *segRenderer) Objects() []fyne.CanvasObject {
	if r.b.Text == "" {
		return []fyne.CanvasObject{r.bg, r.ic}
	}
	return []fyne.CanvasObject{r.bg, r.ic, r.txt}
}
func (r *segRenderer) Destroy() {}

// clickArea: area transparan yang bisa diklik (zona upload).
type clickArea struct {
	widget.BaseWidget
	tap func()
}

func newClickArea(tap func()) *clickArea     { c := &clickArea{tap: tap}; c.ExtendBaseWidget(c); return c }
func (c *clickArea) Tapped(*fyne.PointEvent) { c.tap() }
func (c *clickArea) Cursor() desktop.Cursor  { return desktop.PointerCursor }
func (c *clickArea) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(canvas.NewRectangle(color.Transparent))
}

// fixedW: layout dengan lebar tetap.
type fixedW float32

func (f fixedW) MinSize(objs []fyne.CanvasObject) fyne.Size {
	h := float32(0)
	for _, o := range objs {
		if o.Visible() {
			h = max(h, o.MinSize().Height)
		}
	}
	return fyne.NewSize(float32(f), h)
}

func (f fixedW) Layout(objs []fyne.CanvasObject, s fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(s)
	}
}
