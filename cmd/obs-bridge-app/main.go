// obs-bridge-app adalah aplikasi desktop (Fyne) untuk mengelola OBS Bridge:
// status OBS, scene, aset, token agent, dan log aktivitas. Tampilannya
// mengikuti Print Monitor, dengan tema terang, gelap, atau ikuti sistem.
package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

//go:embed icon.svg
var iconSVG []byte

type ui struct {
	a   fyne.App
	w   fyne.Window
	api *api
	mu  sync.Mutex

	pages     map[string]fyne.CanvasObject
	segs      map[string]*segBtn
	tab       string
	themeSegs map[string]*segBtn
	toasts    *fyne.Container

	// bar atas
	pillDot  *dot
	pillText *textw
	publicBx *fyne.Container // penanda PUBLIK + tombol matikan

	// akses dari luar
	modeTag    *panel
	remoteList *fyne.Container
	remoteHint *widget.Label
	remoteKey  string
	remoteOff  *widget.Button

	// status
	stUpdated            *widget.Label
	alert                *panel
	alertIco             *ico
	alertTitle, alertMsg *widget.Label
	stats                map[string]*stat
	facts                map[string]*widget.Label
	mcpURL               *widget.Label
	assetDir             string
	connected            bool

	// scene
	scenes                 []scene
	curScene               string
	sceneCount             *textw
	sceneList              *widget.List
	sceneTitle             *widget.Label
	btnProgram, btnPreview *widget.Button
	shot                   *canvas.Image
	shotNote               *widget.Label
	items                  []sceneItem
	itemList               *widget.List

	// aset
	assets    []asset
	assetList *widget.List
	assetCnt  *textw
	assetSub  *widget.Label
	assetNote *widget.Label
	upBar     *widget.ProgressBarInfinite

	// token
	tokens    []token
	tokenList *widget.List
	tokenCnt  *textw
	newTok    *panel
	tokSecret *widget.Entry
	tokCmd    *widget.Entry
	tokNet    *widget.Check

	// log
	acts      []activity
	logTable  *widget.Table
	logCnt    *textw
	logFilter *widget.Select
}

var tabOrder = []struct{ key, icon, label string }{
	{"status", "home", "Status"},
	{"scene", "video", "Scene"},
	{"aset", "folder", "Aset"},
	{"token", "key", "Token"},
	{"log", "list", "Log"},
}

func main() {
	a := app.NewWithID("io.obsbridge.app")
	for i, arg := range os.Args {
		if arg == "--theme" && i+1 < len(os.Args) && slices.Contains([]string{"light", "dark", "system"}, os.Args[i+1]) {
			a.Preferences().SetString("theme", os.Args[i+1])
		}
	}
	a.Settings().SetTheme(&appTheme{mode: a.Preferences().StringWithFallback("theme", "system")})
	icon := fyne.NewStaticResource("obs-bridge.svg", iconSVG)
	a.SetIcon(icon)
	w := a.NewWindow("OBS Bridge")
	w.SetIcon(icon)
	w.Resize(fyne.NewSize(1180, 800))

	u := &ui{a: a, w: w, api: newAPI(), pages: map[string]fyne.CanvasObject{}, segs: map[string]*segBtn{},
		themeSegs: map[string]*segBtn{}, stats: map[string]*stat{}, facts: map[string]*widget.Label{}}

	u.pages["status"] = u.statusPage()
	u.pages["scene"] = u.scenePage()
	u.pages["aset"] = u.assetPage()
	u.pages["token"] = u.tokenPage()
	u.pages["log"] = u.logPage()
	var stack []fyne.CanvasObject
	for _, t := range tabOrder {
		stack = append(stack, u.pages[t.key])
	}
	body := container.New(layout.NewCustomPaddedLayout(18, 12, 20, 20), container.NewStack(stack...))

	u.toasts = container.NewVBox()
	overlay := container.NewBorder(nil,
		container.New(layout.NewCustomPaddedLayout(0, 16, 0, 16), container.NewHBox(layout.NewSpacer(), container.New(fixedW(370), u.toasts))),
		nil, nil)

	w.SetContent(container.NewBorder(u.topbar(), nil, nil, nil, container.NewStack(body, overlay)))
	w.SetOnDropped(func(_ fyne.Position, uris []fyne.URI) {
		u.show("aset")
		go u.uploadURIs(uris)
	})

	start := "status"
	for i, arg := range os.Args {
		if arg == "--tab" && i+1 < len(os.Args) {
			for _, t := range tabOrder {
				if strings.EqualFold(t.key, os.Args[i+1]) || strings.EqualFold(t.label, os.Args[i+1]) {
					start = t.key
				}
			}
		}
	}
	u.show(start)
	u.ensureService()
	go u.poll()
	w.ShowAndRun()
}

// ensureService menyalakan service kalau belum jalan.
func (u *ui) ensureService() {
	var s statusResp
	if u.api.get("/api/status", &s) == nil {
		return
	}
	_ = exec.Command("systemctl", "--user", "start", "obs-bridge.service").Run()
}

// ---------------- Bar atas ----------------

func (u *ui) topbar() fyne.CanvasObject {
	logo := canvas.NewImageFromResource(fyne.NewStaticResource("logo.svg", iconSVG))
	logo.FillMode = canvas.ImageFillContain
	logo.SetMinSize(fyne.NewSquareSize(30))
	brand := newText("OBS Bridge", cText, 17, true)

	var segs []fyne.CanvasObject
	for _, t := range tabOrder {
		key := t.key
		b := newSeg(t.icon, t.label, func() { u.show(key) })
		u.segs[key] = b
		segs = append(segs, b)
	}
	tabs := newPanel(cBg2, cLine, 10, 3, container.New(&hgap{2}, segs...))

	u.pillDot = newDot(cMuted)
	u.pillText = newText("Memuat…", cText, 12.5, true)
	pill := newPanel(cCard, cLine, 15, 0, container.New(layout.NewCustomPaddedLayout(5, 5, 10, 12), container.New(&hgap{7}, u.pillDot, u.pillText)))

	// Penanda merah selama Tailscale Funnel aktif (bridge terbuka ke internet).
	pub := newPanel(cRed, cRed, 15, 0, container.New(layout.NewCustomPaddedLayout(5, 5, 10, 12), container.New(&hgap{7}, newDot(cRed), newText("PUBLIK", cRed, 12.5, true))))
	pub.FillMix, pub.StrokeMix = 0.14, 0.4
	offBtn := widget.NewButtonWithIcon("Matikan akses luar", theme.CancelIcon(), u.turnOffRemote)
	offBtn.Importance = widget.DangerImportance
	u.publicBx = container.New(&hgap{8}, container.NewCenter(pub), container.NewCenter(offBtn))
	u.publicBx.Hide()

	var tsegs []fyne.CanvasObject
	for _, m := range []struct{ mode, icon string }{{"light", "sun"}, {"system", "monitor"}, {"dark", "moon"}} {
		mode := m.mode
		b := newSeg(m.icon, "", func() { u.setTheme(mode) })
		u.themeSegs[mode] = b
		tsegs = append(tsegs, b)
	}
	u.markTheme(u.a.Preferences().StringWithFallback("theme", "system"))
	themes := newPanel(cBg2, cLine, 10, 3, container.New(&hgap{2}, tsegs...))

	row := container.New(&hgap{14},
		container.NewCenter(logo), container.NewCenter(brand), container.NewCenter(tabs),
		layout.NewSpacer(), u.publicBx, container.NewCenter(pill), container.NewCenter(themes))
	bar := newPanel(cTopbar, "", 0, 0, container.New(layout.NewCustomPaddedLayout(10, 10, 20, 20), row))
	return container.NewBorder(nil, widget.NewSeparator(), nil, nil, bar)
}

func (u *ui) markTheme(mode string) {
	for m, b := range u.themeSegs {
		b.SetOn(m == mode)
	}
}

func (u *ui) setTheme(mode string) {
	u.a.Preferences().SetString("theme", mode)
	u.markTheme(mode)
	u.a.Settings().SetTheme(&appTheme{mode: mode})
}

func (u *ui) show(key string) {
	u.tab = key
	for k, p := range u.pages {
		if k == key {
			p.Show()
		} else {
			p.Hide()
		}
	}
	for k, b := range u.segs {
		b.SetOn(k == key)
	}
	switch key {
	case "scene":
		go u.loadScenes()
	case "aset":
		go u.loadAssets()
	case "token":
		go u.loadTokens()
	case "log":
		go u.loadLog()
	}
}

// hgap: baris horizontal dengan jarak tertentu (HBox Fyne memakai padding tema).
type hgap struct{ gap float32 }

func (h *hgap) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var w, ht float32
	n := 0
	for _, o := range objs {
		if !o.Visible() {
			continue
		}
		m := o.MinSize()
		w += m.Width
		ht = max(ht, m.Height)
		n++
	}
	if n > 1 {
		w += h.gap * float32(n-1)
	}
	return fyne.NewSize(w, ht)
}

func (h *hgap) Layout(objs []fyne.CanvasObject, s fyne.Size) {
	spacers := 0
	fixed := float32(0)
	n := 0
	for _, o := range objs {
		if !o.Visible() {
			continue
		}
		n++
		if sp, ok := o.(layout.SpacerObject); ok && sp.ExpandHorizontal() {
			spacers++
			continue
		}
		fixed += o.MinSize().Width
	}
	extra := s.Width - fixed - h.gap*float32(max(n-1, 0))
	x := float32(0)
	for _, o := range objs {
		if !o.Visible() {
			continue
		}
		w := o.MinSize().Width
		if sp, ok := o.(layout.SpacerObject); ok && sp.ExpandHorizontal() {
			w = max(extra/float32(spacers), 0)
		}
		o.Move(fyne.NewPos(x, 0))
		o.Resize(fyne.NewSize(w, s.Height))
		x += w + h.gap
	}
}

// ---------------- Komponen bersama ----------------

func heading(title string, sub *widget.Label) fyne.CanvasObject {
	t := widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	t.SizeName = theme.SizeNameHeadingText
	sub.Importance = widget.LowImportance
	sub.Wrapping = fyne.TextWrapWord
	return container.New(layout.NewCustomPaddedLayout(0, 10, -8, 0), container.NewVBox(t, container.New(layout.NewCustomPaddedLayout(-14, 0, 0, 0), sub)))
}

func chip(t *textw) fyne.CanvasObject {
	p := newPanel(cBg2, "", 9, 0, container.New(layout.NewCustomPaddedLayout(1, 1, 8, 8), t))
	return container.NewCenter(p)
}

// card: kotak dengan judul dan garis pemisah, seperti .card di Print Monitor.
func card(title string, count *textw, right fyne.CanvasObject, body fyne.CanvasObject) *panel {
	parts := []fyne.CanvasObject{newText(title, cText, 14, true)}
	if count != nil {
		parts = append(parts, chip(count))
	}
	left := container.New(&hgap{8}, parts...)
	if right == nil {
		right = layout.NewSpacer()
	}
	minH := newPanel("", "", 0, 0, nil)
	minH.Min = fyne.NewSize(0, 50)
	head := container.NewStack(minH, container.New(layout.NewCustomPaddedLayout(8, 8, 16, 12), container.NewBorder(nil, nil, container.NewCenter(left), right)))
	return newPanel(cCard, cLine, 12, 0, container.NewBorder(container.NewVBox(head, widget.NewSeparator()), nil, nil, nil, body))
}

type stat struct {
	root *panel
	box  *panel
	ic   *ico
	val  *textw
}

func newStat(icon string, c fyne.ThemeColorName, caption string) *stat {
	s := &stat{ic: newIco(icon, c, 19), val: newText("-", cText, 20, true)}
	s.box = newPanel(c, "", 10, 0, container.NewCenter(s.ic))
	s.box.FillMix = 0.14
	s.box.Min = fyne.NewSquareSize(38)
	texts := container.NewVBox(s.val, newText(caption, cMuted, 12.5, false))
	s.root = newPanel(cCard, cLine, 12, 14, container.New(&hgap{12}, container.NewCenter(s.box), texts))
	return s
}

func (s *stat) set(v string, c fyne.ThemeColorName) {
	if r := []rune(v); len(r) > 22 {
		v = string(r[:21]) + "…"
	}
	s.val.SetText(v)
	if s.box.Fill != c {
		s.box.Fill = c
		s.box.Refresh()
		s.ic.Set(s.ic.Name, c)
	}
}

func showIf(o fyne.CanvasObject, v bool) {
	if v {
		o.Show()
	} else {
		o.Hide()
	}
}

func lowLabel(s string) *widget.Label {
	l := widget.NewLabel(s)
	l.Importance = widget.LowImportance
	return l
}

func vgap(h float32) fyne.CanvasObject {
	r := canvas.NewRectangle(nil)
	r.SetMinSize(fyne.NewSize(0, h))
	return r
}

// grid: kolom sama lebar dengan jarak tertentu.
type grid struct {
	cols int
	gap  float32
}

func (g *grid) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var w, h float32
	rows := (len(objs) + g.cols - 1) / g.cols
	rowH := make([]float32, rows)
	for i, o := range objs {
		m := o.MinSize()
		w = max(w, m.Width)
		rowH[i/g.cols] = max(rowH[i/g.cols], m.Height)
	}
	for _, r := range rowH {
		h += r
	}
	return fyne.NewSize(w*float32(g.cols)+g.gap*float32(g.cols-1), h+g.gap*float32(max(rows-1, 0)))
}

func (g *grid) Layout(objs []fyne.CanvasObject, s fyne.Size) {
	cw := (s.Width - g.gap*float32(g.cols-1)) / float32(g.cols)
	rows := (len(objs) + g.cols - 1) / g.cols
	y := float32(0)
	for r := 0; r < rows; r++ {
		var rh float32
		for c := 0; c < g.cols && r*g.cols+c < len(objs); c++ {
			rh = max(rh, objs[r*g.cols+c].MinSize().Height)
		}
		for c := 0; c < g.cols && r*g.cols+c < len(objs); c++ {
			o := objs[r*g.cols+c]
			o.Move(fyne.NewPos(float32(c)*(cw+g.gap), y))
			o.Resize(fyne.NewSize(cw, rh))
		}
		y += rh + g.gap
	}
}

// ---------------- Status ----------------

func (u *ui) statusPage() fyne.CanvasObject {
	u.stUpdated = widget.NewLabel("Memuat…")

	u.alertIco = newIco("alert", cRed, 20)
	u.alertTitle = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	u.alertMsg = widget.NewLabel("")
	u.alertMsg.Wrapping = fyne.TextWrapWord
	u.alert = newPanel(cRed, cRed, 12, 6, container.NewBorder(nil, nil,
		container.New(layout.NewCustomPaddedLayout(8, 0, 6, 0), container.NewVBox(u.alertIco)), nil,
		container.NewVBox(u.alertTitle, container.New(layout.NewCustomPaddedLayout(-12, 0, 0, 0), u.alertMsg))))
	u.alert.FillMix, u.alert.StrokeMix = 0.09, 0.35
	u.alert.Hide()

	defs := []struct {
		key, icon string
		c         fyne.ThemeColorName
	}{
		{"Scene Program", "video", cBlue}, {"Streaming", "radio", cMuted}, {"Recording", "rec", cMuted},
		{"FPS", "gauge", cGreen}, {"CPU OBS", "cpu", cViolet}, {"Frame output terlewat", "skip", cAmber},
	}
	var cells []fyne.CanvasObject
	for _, d := range defs {
		s := newStat(d.icon, d.c, d.key)
		u.stats[d.key] = s
		cells = append(cells, s.root)
	}
	stats := container.New(&grid{cols: 3, gap: 12}, cells...)

	var facts []fyne.CanvasObject
	for _, k := range []string{"Preview", "Scene collection", "Profile", "Versi OBS", "obs-websocket", "Frame render terlewat"} {
		v := widget.NewLabelWithStyle("-", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		v.Truncation = fyne.TextTruncateEllipsis
		u.facts[k] = v
		facts = append(facts, container.NewVBox(newText(k, cMuted, 12, false), container.New(layout.NewCustomPaddedLayout(-6, 0, -8, 0), v)))
	}
	factCard := card("Detail OBS", nil, nil, container.New(layout.NewCustomPaddedLayout(12, 12, 16, 16), container.New(&grid{cols: 3, gap: 14}, facts...)))

	u.mcpURL = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
	copyBtn := widget.NewButtonWithIcon("Salin", theme.ContentCopyIcon(), func() {
		u.a.Clipboard().SetContent(u.mcpURL.Text)
		u.toast("Alamat MCP disalin.", false)
	})
	openDir := widget.NewButtonWithIcon("Buka folder aset", theme.FolderOpenIcon(), u.openAssetDir)
	code := newPanel(cBg2, cLine, 6, 0, container.New(layout.NewCustomPaddedLayout(-2, -2, 0, 0), u.mcpURL))
	hint := container.New(layout.NewCustomPaddedLayout(2, 4, 8, 8),
		lowLabel("Buat token di tab Token. Perintah claude mcp add lengkap akan ditampilkan untuk disalin."))
	mcpCard := card("Sambungkan agent", nil, nil, container.NewVBox(
		container.New(layout.NewCustomPaddedLayout(10, 10, 16, 16), container.NewBorder(nil, nil,
			container.NewCenter(newText("Endpoint MCP   ", cMuted, 13, false)), container.NewHBox(copyBtn, openDir), container.NewHBox(container.NewCenter(code)))),
		widget.NewSeparator(), hint))

	u.modeTag = tag("lokal saja", cMuted)
	u.remoteList = container.NewVBox()
	u.remoteHint = lowLabel("")
	u.remoteHint.Wrapping = fyne.TextWrapWord
	u.remoteOff = widget.NewButtonWithIcon("Matikan akses luar", theme.CancelIcon(), u.turnOffRemote)
	u.remoteOff.Importance = widget.DangerImportance
	u.remoteOff.Hide()
	remoteCard := card("Akses dari perangkat lain", nil, container.NewHBox(container.NewCenter(u.modeTag), u.remoteOff), container.NewVBox(
		container.New(layout.NewCustomPaddedLayout(10, 6, 16, 16), u.remoteList),
		widget.NewSeparator(), container.New(layout.NewCustomPaddedLayout(2, 4, 8, 8), u.remoteHint)))

	return container.NewVScroll(container.NewVBox(
		heading("Status", u.stUpdated), u.alert, stats, vgap(4), factCard, vgap(4), mcpCard, vgap(4), remoteCard))
}

var modeText = map[string]string{"lokal": "lokal saja", "tailscale": "Tailscale", "serve": "Tailscale Serve", "funnel": "Funnel · PUBLIK"}

// setTag mengganti teks dan warna tag(...).
func setTag(p *panel, text string, c fyne.ThemeColorName) {
	p.Stroke = c
	p.Refresh()
	t := p.Content.(*fyne.Container).Objects[0].(*textw)
	t.Color = c
	t.SetText(text)
	t.Refresh()
}

// renderRemote memperbarui kartu akses dari luar dan penanda PUBLIK. Dipanggil di dalam fyne.Do.
func (u *ui) renderRemote(r remoteInfo) {
	showIf(u.publicBx, r.Public)
	mc := cMuted
	switch r.Mode {
	case "funnel":
		mc = cRed
	case "serve", "tailscale":
		mc = cBlue
	}
	setTag(u.modeTag, orDash(modeText[r.Mode]), mc)
	showIf(u.remoteOff, r.Mode == "serve" || r.Mode == "funnel")

	key := fmt.Sprintf("%+v", r)
	if key == u.remoteKey {
		return
	}
	u.remoteKey = key
	var rows []fyne.CanvasObject
	if r.Public {
		msg := "PUBLIK: Tailscale Funnel aktif. Siapa saja di internet bisa mencoba alamat ini; hanya token berizin internet yang diterima."
		if r.PublicDashboard {
			msg += " Dashboard juga terbuka (public_dashboard = true)."
		} else {
			msg += " Dashboard tertutup untuk internet."
		}
		l := widget.NewLabel(msg)
		l.Wrapping = fyne.TextWrapWord
		l.Importance = widget.DangerImportance
		warn := newPanel(cRed, cRed, 10, 4, container.NewBorder(nil, nil, container.NewCenter(newIco("alert", cRed, 18)), nil, l))
		warn.FillMix, warn.StrokeMix = 0.09, 0.35
		rows = append(rows, warn)
	}
	for _, a := range r.MCPURLs {
		url := widget.NewLabelWithStyle(a.URL, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
		url.Truncation = fyne.TextTruncateEllipsis
		cpURL := widget.NewButtonWithIcon("Salin alamat", theme.ContentCopyIcon(), func() {
			u.a.Clipboard().SetContent(a.URL)
			u.toast("Alamat MCP disalin.", false)
		})
		cpCmd := widget.NewButtonWithIcon("Salin perintah claude mcp add", theme.ContentCopyIcon(), func() {
			u.a.Clipboard().SetContent(a.Command)
			u.toast("Perintah disalin. Ganti <TOKEN> dengan token dari tab Token.", false)
		})
		code := newPanel(cBg2, cLine, 6, 0, container.New(layout.NewCustomPaddedLayout(-2, -2, 0, 0), url))
		rows = append(rows, container.NewVBox(newText(a.Label, cMuted, 12, true),
			container.NewBorder(nil, nil, nil, container.NewHBox(cpURL, cpCmd), code)))
	}
	if len(r.MCPURLs) == 0 {
		rows = append(rows, lowLabel("Bridge hanya bisa dipakai dari PC ini."))
	}
	for _, l := range r.Listen {
		if !l.OK {
			w := widget.NewLabel("Peringatan: alamat " + l.Addr + " belum bisa dibuka (" + l.Error + "). Bridge mencoba lagi tiap 30 detik.")
			w.Wrapping = fyne.TextWrapWord
			w.Importance = widget.WarningImportance
			rows = append(rows, w)
		}
	}
	u.remoteList.Objects = rows
	u.remoteList.Refresh()
	switch {
	case r.Tailscale == nil:
		u.remoteHint.SetText("Tailscale tidak terbaca di PC ini. Pasang dan login Tailscale untuk akses dari perangkat lain.")
	case !r.Tailscale.Running:
		u.remoteHint.SetText("Tailscale tidak aktif (" + r.Tailscale.State + ").")
	default:
		u.remoteHint.SetText("Ganti <TOKEN> dengan token dari tab Token. Atur mode di terminal: obs-bridge remote tailscale | serve | public | off. Token hanya berlaku lokal dan Tailscale, kecuali diberi izin internet.")
	}
}

// turnOffRemote mematikan Tailscale Serve dan Funnel (sama dengan obs-bridge remote off).
func (u *ui) turnOffRemote() {
	go func() {
		var r struct {
			Message string `json:"message"`
		}
		if err := u.api.send("POST", "/api/remote/off", nil, &r); err != nil {
			u.toast(err.Error(), true)
			return
		}
		u.toast(r.Message, false)
		u.refreshStatus()
	}()
}

func (u *ui) poll() {
	for {
		u.refreshStatus()
		time.Sleep(2 * time.Second)
	}
}

func outText(o *output) (string, fyne.ThemeColorName) {
	if o == nil {
		return "-", cMuted
	}
	if o.Active {
		d := o.Duration
		if d == "" {
			d = "aktif"
		}
		return "● " + d, cRed
	}
	return "Tidak aktif", cMuted
}

var stateLabel = map[string]string{
	"tersambung": "OBS tersambung", "menyambung": "Menyambung…", "menunggu_obs": "Menunggu OBS",
	"websocket_mati": "WebSocket OBS mati", "password_salah": "Password OBS salah", "error": "Error",
}

func (u *ui) refreshStatus() {
	var s statusResp
	err := u.api.get("/api/status", &s)
	fyne.Do(func() {
		u.stUpdated.SetText("Diperbarui " + time.Now().Format("15.04.05") + " · refresh otomatis tiap 2 detik")
		if err != nil {
			u.connected = false
			u.pillDot.Set(cRed)
			u.pillText.SetText("Bridge tidak menjawab")
			u.setAlert(cRed, "Bridge tidak menjawab", "Jalankan di terminal: systemctl --user start obs-bridge")
			return
		}
		st, c := s.Status, s.Status.Connection
		was := u.connected
		u.connected = c.State == "tersambung"
		u.assetDir = s.AssetDir
		u.mcpURL.SetText(s.MCPURL)
		u.renderRemote(s.Remote)

		label := stateLabel[c.State]
		if label == "" {
			label = c.State
		}
		dotc := cRed
		switch c.State {
		case "tersambung":
			dotc = cGreen
		case "menyambung", "menunggu_obs":
			dotc = cAmber
		}
		streaming := st.Streaming != nil && st.Streaming.Active
		recording := st.Recording != nil && st.Recording.Active
		switch {
		case u.connected && streaming:
			u.pillDot.Set(cRed)
			u.pillText.SetText("LIVE · " + st.ProgramScene)
		case u.connected && recording:
			u.pillDot.Set(cRed)
			u.pillText.SetText("REC · " + st.ProgramScene)
		case u.connected:
			u.pillDot.Set(dotc)
			u.pillText.SetText(label + " · " + st.ProgramScene)
		default:
			u.pillDot.Set(dotc)
			u.pillText.SetText(label)
		}

		if u.connected {
			u.alert.Hide()
		} else {
			ac := cRed
			if dotc == cAmber {
				ac = cAmber
			}
			msg := c.Fix
			if msg == "" {
				msg = c.Message
			}
			u.setAlert(ac, c.Message, msg)
		}

		set := func(k, v string) { u.facts[k].SetText(v) }
		if u.connected {
			u.stats["Scene Program"].set(st.ProgramScene, cBlue)
			v, cc := outText(st.Streaming)
			u.stats["Streaming"].set(v, cc)
			v, cc = outText(st.Recording)
			u.stats["Recording"].set(v, cc)
			if st.Stats != nil {
				u.stats["FPS"].set(fmt.Sprintf("%.1f", st.Stats.FPS), cGreen)
				u.stats["CPU OBS"].set(strings.Replace(fmt.Sprintf("%.1f%%", st.Stats.CPU), ".", ",", 1), cViolet)
				u.stats["Frame output terlewat"].set(fmt.Sprint(st.Stats.OSkip), cAmber)
				set("Frame render terlewat", fmt.Sprint(st.Stats.RSkip))
			}
			if st.StudioMode {
				set("Preview", st.PreviewScene)
			} else {
				set("Preview", "Studio Mode mati")
			}
		} else {
			for _, s := range u.stats {
				s.set("-", cMuted)
			}
			set("Preview", "-")
			set("Frame render terlewat", "-")
		}
		set("Scene collection", orDash(st.SceneCollection))
		set("Profile", orDash(st.Profile))
		set("Versi OBS", orDash(st.OBSVersion))
		ws := c.URL
		if c.WSVer != "" {
			ws += " (v" + c.WSVer + ")"
		}
		set("obs-websocket", ws)
		if u.connected && !was && u.tab == "scene" {
			go u.loadScenes()
		}
	})
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (u *ui) setAlert(c fyne.ThemeColorName, title, msg string) {
	u.alert.Fill, u.alert.Stroke = c, c
	u.alertIco.Set("alert", c)
	u.alertTitle.SetText(title)
	u.alertMsg.SetText(msg)
	u.alert.Show()
	u.alert.Refresh()
}

func (u *ui) openAssetDir() {
	if u.assetDir != "" {
		os.MkdirAll(u.assetDir, 0o755)
		exec.Command("xdg-open", u.assetDir).Start()
	}
}

// ---------------- Scene ----------------

func tag(text string, c fyne.ThemeColorName) *panel {
	p := newPanel("", c, 9, 0, container.New(layout.NewCustomPaddedLayout(2, 2, 8, 8), newText(text, c, 11, true)))
	p.StrokeMix = 0.45
	return p
}

func (u *ui) scenePage() fyne.CanvasObject {
	u.sceneCount = newText("0", cMuted, 12, true)
	u.sceneList = widget.NewList(
		func() int { u.mu.Lock(); defer u.mu.Unlock(); return len(u.scenes) },
		func() fyne.CanvasObject {
			ic := newPanel(cBlue, "", 8, 0, container.NewCenter(newIco("layers", cBlue, 15)))
			ic.FillMix, ic.Min = 0.14, fyne.NewSquareSize(28)
			name := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			name.Truncation = fyne.TextTruncateEllipsis
			tags := container.NewHBox(container.NewCenter(tag("PROGRAM", cRed)), container.NewCenter(tag("PREVIEW", cBlue)))
			return container.NewBorder(nil, nil, container.NewCenter(ic), tags, name)
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			u.mu.Lock()
			if id >= len(u.scenes) {
				u.mu.Unlock()
				return
			}
			s := u.scenes[id]
			u.mu.Unlock()
			c := o.(*fyne.Container)
			c.Objects[0].(*widget.Label).SetText(s.Name)
			tags := c.Objects[2].(*fyne.Container)
			showIf(tags.Objects[0], s.IsProgram)
			showIf(tags.Objects[1], s.IsPreview)
			tags.Refresh()
			c.Refresh()
		})
	u.sceneList.OnSelected = func(id widget.ListItemID) {
		u.mu.Lock()
		changed := false
		if id < len(u.scenes) && u.curScene != u.scenes[id].Name {
			u.curScene = u.scenes[id].Name
			changed = true
		}
		u.mu.Unlock()
		if changed {
			go u.loadSceneDetail()
		}
	}
	reload := widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() { go u.loadScenes() })
	reload.Importance = widget.LowImportance
	left := card("Scene", u.sceneCount, reload, container.New(layout.NewCustomPaddedLayout(6, 6, 6, 6), u.sceneList))

	u.sceneTitle = widget.NewLabelWithStyle("Pilih scene", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	u.sceneTitle.Truncation = fyne.TextTruncateEllipsis
	u.btnPreview = widget.NewButtonWithIcon("Ke Preview", theme.VisibilityIcon(), func() { go u.switchScene("preview") })
	u.btnProgram = widget.NewButtonWithIcon("Tayangkan", theme.MediaPlayIcon(), func() {
		u.mu.Lock()
		sc := u.curScene
		u.mu.Unlock()
		dialog.ShowConfirm("Tayangkan scene?", "Scene \""+sc+"\" akan langsung terlihat penonton.", func(ok bool) {
			if ok {
				go u.switchScene("program")
			}
		}, u.w)
	})
	u.btnProgram.Importance = widget.HighImportance
	u.btnPreview.Disable()
	u.btnProgram.Disable()

	u.shot = canvas.NewImageFromResource(nil)
	u.shot.FillMode = canvas.ImageFillContain
	u.shot.SetMinSize(fyne.NewSize(480, 270))
	u.shotNote = widget.NewLabel("Belum ada gambar")
	u.shotNote.Alignment = fyne.TextAlignCenter
	u.shotNote.Wrapping = fyne.TextWrapWord
	shot := newPanel(cShot, cLine, 10, 1, container.NewStack(u.shot, container.NewCenter(u.shotNote)))

	u.itemList = widget.NewList(
		func() int { u.mu.Lock(); defer u.mu.Unlock(); return len(u.items) },
		func() fyne.CanvasObject {
			chk := widget.NewCheck("", nil)
			name := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			name.Truncation = fyne.TextTruncateEllipsis
			kind := newText("", cMuted, 12, false)
			pos := newText("", cMuted, 12, false)
			return container.NewBorder(nil, nil, chk, container.New(layout.NewCustomPaddedLayout(0, 0, 0, 10), container.New(&hgap{18}, kind, pos)), name)
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			u.mu.Lock()
			if id >= len(u.items) {
				u.mu.Unlock()
				return
			}
			it := u.items[id]
			scene := u.curScene
			u.mu.Unlock()
			c := o.(*fyne.Container)
			n := it.Name
			if it.Locked {
				n += "  · terkunci"
			}
			c.Objects[0].(*widget.Label).SetText(n)
			chk := c.Objects[1].(*widget.Check)
			right := c.Objects[2].(*fyne.Container).Objects[0].(*fyne.Container)
			right.Objects[0].(*textw).SetText(it.Kind)
			right.Objects[1].(*textw).SetText(fmt.Sprintf("%.0f, %.0f   %.0f × %.0f", it.X, it.Y, it.Width, it.Height))
			c.Refresh()
			chk.OnChanged = nil
			chk.SetChecked(it.Visible)
			chk.OnChanged = func(v bool) {
				go func() {
					err := u.api.send("POST", "/api/sources/visible", map[string]any{"scene": scene, "source": it.Name, "visible": v}, nil)
					if err != nil {
						u.toast(err.Error(), true)
					}
					u.loadSceneDetail()
				}()
			}
		})
	srcHead := container.New(layout.NewCustomPaddedLayout(6, 2, 16, 16), newText("SOURCE  ·  paling atas dulu  ·  centang = tampil", cMuted, 11.5, true))
	rightBody := container.NewBorder(
		container.NewVBox(container.New(layout.NewCustomPaddedLayout(14, 10, 16, 16), shot), widget.NewSeparator(), srcHead),
		nil, nil, nil, container.New(layout.NewCustomPaddedLayout(0, 6, 6, 6), u.itemList))
	rightHead := container.New(layout.NewCustomPaddedLayout(6, 6, 8, 12), container.NewBorder(nil, nil, nil, container.NewHBox(u.btnPreview, u.btnProgram), u.sceneTitle))
	right := newPanel(cCard, cLine, 12, 0, container.NewBorder(container.NewVBox(rightHead, widget.NewSeparator()), nil, nil, nil, rightBody))

	sub := widget.NewLabel("Klik scene untuk melihat isinya. Centang source untuk menampilkan atau menyembunyikan.")
	return container.NewBorder(heading("Scene", sub), nil,
		container.New(layout.NewCustomPaddedLayout(0, 0, 0, 12), container.New(fixedW(280), left)), nil, right)
}

func (u *ui) loadScenes() {
	var list []scene
	if err := u.api.get("/api/scenes", &list); err != nil {
		fyne.Do(func() { u.shotNote.SetText(err.Error()); u.shotNote.Show() })
		return
	}
	u.mu.Lock()
	u.scenes = list
	if !slices.ContainsFunc(list, func(s scene) bool { return s.Name == u.curScene }) {
		u.curScene = ""
		for _, s := range list {
			if s.IsProgram {
				u.curScene = s.Name
			}
		}
		if u.curScene == "" && len(list) > 0 {
			u.curScene = list[0].Name
		}
	}
	idx := slices.IndexFunc(list, func(s scene) bool { return s.Name == u.curScene })
	u.mu.Unlock()
	fyne.Do(func() {
		u.sceneCount.SetText(fmt.Sprint(len(list)))
		u.sceneList.Refresh()
		if idx >= 0 {
			u.sceneList.Select(idx)
		}
	})
	u.loadSceneDetail()
}

func (u *ui) loadSceneDetail() {
	u.mu.Lock()
	sc := u.curScene
	var cur scene
	for _, s := range u.scenes {
		if s.Name == sc {
			cur = s
		}
	}
	u.mu.Unlock()
	if sc == "" {
		return
	}
	var items []sceneItem
	err := u.api.get("/api/scenes/"+esc(sc)+"/sources", &items)
	var img []byte
	shotErr := u.api.get("/api/screenshot?width=960&source="+esc(sc), &img)
	u.mu.Lock()
	if u.curScene != sc {
		u.mu.Unlock()
		return
	}
	if err == nil {
		u.items = items
	}
	u.mu.Unlock()
	fyne.Do(func() {
		u.sceneTitle.SetText(sc)
		if cur.IsProgram {
			u.btnProgram.Disable()
		} else {
			u.btnProgram.Enable()
		}
		if cur.IsPreview {
			u.btnPreview.Disable()
		} else {
			u.btnPreview.Enable()
		}
		if shotErr == nil {
			u.shot.Resource = fyne.NewStaticResource(fmt.Sprintf("shot-%d.jpg", time.Now().UnixNano()), img)
			u.shotNote.Hide()
		} else {
			u.shot.Resource = nil
			u.shotNote.SetText(shotErr.Error())
			u.shotNote.Show()
		}
		u.shot.Refresh()
		u.itemList.Refresh()
		if err != nil {
			u.toast(err.Error(), true)
		}
	})
}

func (u *ui) switchScene(target string) {
	u.mu.Lock()
	sc := u.curScene
	u.mu.Unlock()
	var r struct {
		Message string `json:"message"`
	}
	if err := u.api.send("POST", "/api/scenes/switch", map[string]string{"scene": sc, "target": target}, &r); err != nil {
		u.toast(err.Error(), true)
		return
	}
	u.toast(r.Message, false)
	u.loadScenes()
	u.refreshStatus()
}

// ---------------- Aset ----------------

func humanSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.0f KB", float64(n)/1024)
	default:
		return strings.Replace(fmt.Sprintf("%.1f MB", float64(n)/(1<<20)), ".", ",", 1)
	}
}

type kindStyle struct {
	icon string
	c    fyne.ThemeColorName
}

var kindIcon = map[string]kindStyle{"image": {"image", cBlue}, "media": {"film", cViolet}, "browser": {"globe", cGreen}}

func (u *ui) pickFile() {
	d := dialog.NewFileOpen(func(r fyne.URIReadCloser, err error) {
		if err != nil || r == nil {
			return
		}
		go func() {
			defer r.Close()
			fyne.Do(func() { u.upBar.Show() })
			err := u.api.upload(r.URI().Name(), r)
			fyne.Do(func() { u.upBar.Hide() })
			if err != nil {
				u.toast(err.Error(), true)
				return
			}
			u.toast("Terunggah: "+r.URI().Name(), false)
			u.loadAssets()
		}()
	}, u.w)
	d.Resize(fyne.NewSize(900, 600))
	d.Show()
}

func (u *ui) assetPage() fyne.CanvasObject {
	u.assetSub = widget.NewLabel("")
	u.upBar = widget.NewProgressBarInfinite()
	u.upBar.Hide()

	dz := newPanel("", cLine2, 12, 22, container.NewVBox(
		container.NewCenter(newIco("upload", cBlue, 28)),
		container.NewCenter(newText("Seret file ke jendela ini atau klik untuk memilih", cText, 14, true)),
		container.NewCenter(newText("gambar, video, audio, atau HTML", cMuted, 12.5, false)),
	))
	drop := container.NewStack(dz, newClickArea(u.pickFile))
	openDir := widget.NewButtonWithIcon("Buka folder", theme.FolderOpenIcon(), u.openAssetDir)
	upCard := card("Upload file", nil, openDir, container.New(layout.NewCustomPaddedLayout(14, 14, 16, 16), container.NewVBox(drop, u.upBar)))

	u.assetCnt = newText("0", cMuted, 12, true)
	u.assetNote = lowLabel("OBS belum tersambung, kolom \"dipakai\" belum terisi")
	u.assetNote.Hide()
	u.assetList = widget.NewList(
		func() int { u.mu.Lock(); defer u.mu.Unlock(); return len(u.assets) },
		func() fyne.CanvasObject {
			thumb := canvas.NewImageFromResource(nil)
			thumb.FillMode = canvas.ImageFillContain
			thumb.SetMinSize(fyne.NewSize(64, 36))
			fic := newPanel(cBlue, "", 6, 0, container.NewCenter(newIco("file", cBlue, 17)))
			fic.FillMix, fic.Min = 0.14, fyne.NewSize(64, 36)
			name := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			name.Truncation = fyne.TextTruncateEllipsis
			meta := newText("", cMuted, 12.5, false)
			del := widget.NewButton("Hapus", nil)
			del.Importance = widget.DangerImportance
			texts := container.NewVBox(name, container.New(layout.NewCustomPaddedLayout(-10, 4, 8, 0), meta))
			return container.NewBorder(nil, nil, container.NewCenter(container.NewStack(thumb, fic)), container.NewCenter(del), texts)
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			u.mu.Lock()
			if id >= len(u.assets) {
				u.mu.Unlock()
				return
			}
			f := u.assets[id]
			u.mu.Unlock()
			c := o.(*fyne.Container)
			texts := c.Objects[0].(*fyne.Container)
			media := c.Objects[1].(*fyne.Container).Objects[0].(*fyne.Container)
			del := c.Objects[2].(*fyne.Container).Objects[0].(*widget.Button)
			texts.Objects[0].(*widget.Label).SetText(f.Name)
			used := "tidak dipakai"
			if len(f.UsedBy) > 0 {
				used = "dipakai: " + strings.Join(f.UsedBy, ", ")
			}
			texts.Objects[1].(*fyne.Container).Objects[0].(*textw).SetText(fmt.Sprintf("%s  ·  %s  ·  %s  ·  %s", humanSize(f.Size), f.Kind, f.Modified.Local().Format("02 Jan 15.04"), used))
			thumb := media.Objects[0].(*canvas.Image)
			fic := media.Objects[1].(*panel)
			low := strings.ToLower(f.Name)
			if strings.HasSuffix(low, ".png") || strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".jpeg") {
				thumb.File = f.Path
				thumb.Show()
				fic.Hide()
				thumb.Refresh()
			} else {
				thumb.Hide()
				k, ok := kindIcon[f.Kind]
				if !ok {
					k = kindStyle{"file", cMuted}
				}
				fic.Fill = k.c
				fic.Show()
				fic.Refresh()
				fic.Content.(*fyne.Container).Objects[0].(*ico).Set(k.icon, k.c)
			}
			if len(f.UsedBy) > 0 {
				del.Disable()
			} else {
				del.Enable()
			}
			del.OnTapped = func() {
				dialog.ShowConfirm("Hapus file?", f.Name+" akan dihapus dari folder aset.", func(ok bool) {
					if !ok {
						return
					}
					go func() {
						if err := u.api.send("DELETE", "/api/assets/"+esc(f.Name), nil, nil); err != nil {
							u.toast(err.Error(), true)
							return
						}
						u.toast("Dihapus: "+f.Name, false)
						u.loadAssets()
					}()
				}, u.w)
			}
		})
	files := card("File", u.assetCnt, u.assetNote, container.New(layout.NewCustomPaddedLayout(6, 6, 6, 6), u.assetList))
	return container.NewBorder(container.NewVBox(heading("Aset", u.assetSub), upCard, vgap(8)), nil, nil, nil, files)
}

func (u *ui) loadAssets() {
	var r assetsResp
	if err := u.api.get("/api/assets", &r); err != nil {
		u.toast(err.Error(), true)
		return
	}
	u.mu.Lock()
	u.assets = r.Files
	u.mu.Unlock()
	fyne.Do(func() {
		u.assetSub.SetText("Folder: " + r.Folder)
		u.assetCnt.SetText(fmt.Sprint(len(r.Files)))
		if r.UsageKnown {
			u.assetNote.Hide()
		} else {
			u.assetNote.Show()
		}
		u.assetList.Refresh()
	})
}

func (u *ui) uploadURIs(uris []fyne.URI) {
	n := 0
	fyne.Do(func() { u.upBar.Show() })
	for _, uri := range uris {
		if uri.Scheme() != "file" {
			continue
		}
		f, err := os.Open(uri.Path())
		if err != nil {
			u.toast(err.Error(), true)
			continue
		}
		err = u.api.upload(uri.Name(), f)
		f.Close()
		if err != nil {
			u.toast(uri.Name()+": "+err.Error(), true)
			continue
		}
		n++
	}
	fyne.Do(func() { u.upBar.Hide() })
	if n > 0 {
		u.toast(fmt.Sprintf("%d file terunggah.", n), false)
	}
	u.loadAssets()
}

// ---------------- Token ----------------

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("02 Jan 2006, 15.04")
}

func (u *ui) tokenPage() fyne.CanvasObject {
	name := widget.NewEntry()
	name.SetPlaceHolder("Nama, misalnya Claude laptop")
	scope := widget.NewSelect([]string{"full: boleh mengubah OBS", "read: hanya melihat"}, nil)
	scope.SetSelectedIndex(0)
	create := widget.NewButtonWithIcon("Buat token", theme.ContentAddIcon(), nil)
	create.Importance = widget.HighImportance
	u.tokNet = widget.NewCheck("Boleh dari internet", nil)
	create.OnTapped = func() {
		sc := "full"
		if scope.SelectedIndex() == 1 {
			sc = "read"
		}
		nm := name.Text
		inet := u.tokNet.Checked
		go func() {
			var r newTokenResp
			if err := u.api.send("POST", "/api/tokens", map[string]any{"name": nm, "scope": sc, "internet": inet}, &r); err != nil {
				u.toast(err.Error(), true)
				return
			}
			fyne.Do(func() {
				name.SetText("")
				u.tokNet.SetChecked(false)
				u.tokSecret.SetText(r.Secret)
				u.tokCmd.SetText(r.Command)
				u.newTok.Show()
			})
			u.toast("Token \""+r.Token.Name+"\" dibuat.", false)
			u.loadTokens()
		}()
	}
	form := container.NewBorder(nil, nil, nil, container.NewHBox(container.New(fixedW(230), scope), u.tokNet, create), name)

	u.tokSecret = widget.NewEntry()
	u.tokCmd = widget.NewMultiLineEntry()
	u.tokCmd.Wrapping = fyne.TextWrapBreak
	u.tokCmd.SetMinRowsVisible(3)
	copyBtn := func(label string, e *widget.Entry) *widget.Button {
		return widget.NewButtonWithIcon("Salin "+strings.ToLower(label), theme.ContentCopyIcon(), func() {
			u.a.Clipboard().SetContent(e.Text)
			u.toast(label+" disalin.", false)
		})
	}
	u.newTok = newPanel(cAmber, cAmber, 10, 12, container.NewVBox(
		container.New(&hgap{8}, container.NewCenter(newIco("alert", cAmber, 16)), newText("Simpan sekarang. Token ini tidak akan ditampilkan lagi.", cText, 13.5, true)),
		newText("Token", cMuted, 12, true),
		container.NewBorder(nil, nil, nil, copyBtn("Token", u.tokSecret), u.tokSecret),
		newText("Daftarkan ke Claude Code (jalankan di terminal)", cMuted, 12, true),
		u.tokCmd,
		container.NewHBox(layout.NewSpacer(), copyBtn("Perintah", u.tokCmd)),
	))
	u.newTok.FillMix, u.newTok.StrokeMix = 0.09, 0.32
	u.newTok.Hide()
	createCard := card("Buat token", nil, nil, container.New(layout.NewCustomPaddedLayout(14, 14, 16, 16), container.NewVBox(form, u.newTok)))

	u.tokenCnt = newText("0", cMuted, 12, true)
	u.tokenList = widget.NewList(
		func() int { u.mu.Lock(); defer u.mu.Unlock(); return len(u.tokens) },
		func() fyne.CanvasObject {
			nm := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			sc := tag("full", cViolet)
			nt := tag("lokal + Tailscale", cBlue)
			meta := newText("", cMuted, 12.5, false)
			rev := widget.NewButton("Cabut", nil)
			rev.Importance = widget.DangerImportance
			tog := widget.NewButton("Izinkan internet", nil)
			tog.Importance = widget.LowImportance
			top := container.NewHBox(nm, container.NewCenter(sc), container.NewCenter(nt))
			return container.NewBorder(nil, nil, nil, container.NewHBox(container.NewCenter(tog), container.NewCenter(rev)),
				container.NewVBox(top, container.New(layout.NewCustomPaddedLayout(-10, 4, 8, 0), meta)))
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			u.mu.Lock()
			if id >= len(u.tokens) {
				u.mu.Unlock()
				return
			}
			t := u.tokens[id]
			u.mu.Unlock()
			c := o.(*fyne.Container)
			texts := c.Objects[0].(*fyne.Container)
			top := texts.Objects[0].(*fyne.Container)
			top.Objects[0].(*widget.Label).SetText(t.Name)
			sc := top.Objects[1].(*fyne.Container).Objects[0].(*panel)
			tc := cMuted
			if t.Scope == "full" {
				tc = cViolet
			}
			sc.Stroke = tc
			sc.Refresh()
			txt := sc.Content.(*fyne.Container).Objects[0].(*textw)
			txt.Color = tc
			txt.SetText(t.Scope)
			txt.Refresh()
			top.Refresh()
			if t.Internet {
				setTag(top.Objects[2].(*fyne.Container).Objects[0].(*panel), "internet", cRed)
			} else {
				setTag(top.Objects[2].(*fyne.Container).Objects[0].(*panel), "lokal + Tailscale", cBlue)
			}
			texts.Objects[1].(*fyne.Container).Objects[0].(*textw).SetText("Dibuat " + fmtTime(t.Created) + "   ·   terakhir dipakai " + fmtTime(t.LastUsed))
			btns := c.Objects[1].(*fyne.Container)
			tog := btns.Objects[0].(*fyne.Container).Objects[0].(*widget.Button)
			if t.Internet {
				tog.SetText("Larang internet")
			} else {
				tog.SetText("Izinkan internet")
			}
			tog.OnTapped = func() {
				allow := !t.Internet
				apply := func() {
					go func() {
						if err := u.api.send("POST", "/api/tokens/"+esc(t.ID)+"/internet", map[string]bool{"internet": allow}, nil); err != nil {
							u.toast(err.Error(), true)
							return
						}
						if allow {
							u.toast("Token \""+t.Name+"\" boleh dipakai dari internet.", false)
						} else {
							u.toast("Token \""+t.Name+"\" hanya untuk lokal dan Tailscale.", false)
						}
						u.loadTokens()
					}()
				}
				if !allow {
					apply()
					return
				}
				dialog.ShowConfirm("Izinkan dari internet?", "Token \""+t.Name+"\" akan diterima lewat Tailscale Funnel (internet) selama Funnel aktif.", func(ok bool) {
					if ok {
						apply()
					}
				}, u.w)
			}
			btns.Objects[1].(*fyne.Container).Objects[0].(*widget.Button).OnTapped = func() {
				dialog.ShowConfirm("Cabut token?", "Agent yang memakai token \""+t.Name+"\" langsung tidak bisa masuk lagi.", func(ok bool) {
					if !ok {
						return
					}
					go func() {
						if err := u.api.send("DELETE", "/api/tokens/"+esc(t.ID), nil, nil); err != nil {
							u.toast(err.Error(), true)
							return
						}
						u.toast("Token dicabut.", false)
						u.loadTokens()
					}()
				}, u.w)
			}
		})
	list := card("Token aktif", u.tokenCnt, nil, container.New(layout.NewCustomPaddedLayout(6, 6, 6, 6), u.tokenList))
	sub := widget.NewLabel("Setiap agent punya token sendiri. Token bisa dicabut kapan saja tanpa mengganggu agent lain.")
	return container.NewBorder(container.NewVBox(heading("Token agent", sub), createCard, vgap(8)), nil, nil, nil, list)
}

func (u *ui) loadTokens() {
	var list []token
	if err := u.api.get("/api/tokens", &list); err != nil {
		u.toast(err.Error(), true)
		return
	}
	u.mu.Lock()
	u.tokens = list
	u.mu.Unlock()
	fyne.Do(func() {
		u.tokenCnt.SetText(fmt.Sprint(len(list)))
		u.tokenList.Refresh()
	})
}

// ---------------- Log ----------------

var logCols = []struct {
	title string
	width float32
}{{"WAKTU", 150}, {"TOKEN", 140}, {"ASAL", 190}, {"TOOL", 170}, {"ARGUMEN", 260}, {"HASIL", 360}}

func (u *ui) logPage() fyne.CanvasObject {
	u.logFilter = widget.NewSelect([]string{"Semua token"}, func(string) { go u.loadLog() })
	u.logFilter.SetSelectedIndex(0)
	refresh := widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() { go u.loadLog() })
	refresh.Importance = widget.LowImportance
	u.logCnt = newText("0", cMuted, 12, true)

	u.logTable = widget.NewTableWithHeaders(
		func() (int, int) { u.mu.Lock(); defer u.mu.Unlock(); return len(u.acts), len(logCols) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("")
			l.Truncation = fyne.TextTruncateEllipsis
			return l
		},
		func(id widget.TableCellID, o fyne.CanvasObject) {
			u.mu.Lock()
			if id.Row >= len(u.acts) {
				u.mu.Unlock()
				return
			}
			a := u.acts[id.Row]
			u.mu.Unlock()
			l := o.(*widget.Label)
			l.Importance = widget.MediumImportance
			l.TextStyle = fyne.TextStyle{}
			switch id.Col {
			case 0:
				l.Importance = widget.LowImportance
				l.SetText(a.Time.Local().Format("02 Jan, 15.04.05"))
			case 1:
				l.TextStyle = fyne.TextStyle{Bold: true}
				l.SetText(a.Token)
			case 2:
				l.Importance = widget.LowImportance
				if a.Origin != nil && a.Origin.Kind == "internet" {
					l.Importance = widget.DangerImportance
				}
				l.SetText(a.Origin.String())
			case 3:
				l.TextStyle = fyne.TextStyle{Monospace: true}
				l.SetText(a.Tool)
			case 4:
				l.Importance = widget.LowImportance
				l.TextStyle = fyne.TextStyle{Monospace: true}
				l.SetText(a.Args)
			case 5:
				if a.OK {
					l.Importance = widget.SuccessImportance
					l.SetText("✓ " + a.Result)
				} else {
					l.Importance = widget.DangerImportance
					l.SetText("✗ " + a.Result)
				}
			}
			l.Refresh()
		})
	u.logTable.ShowHeaderColumn = false
	u.logTable.CreateHeader = func() fyne.CanvasObject {
		return container.New(layout.NewCustomPaddedLayout(0, 0, 8, 0), newText("", cMuted, 11.5, true))
	}
	u.logTable.UpdateHeader = func(id widget.TableCellID, o fyne.CanvasObject) {
		if id.Col >= 0 && id.Col < len(logCols) {
			o.(*fyne.Container).Objects[0].(*textw).SetText(logCols[id.Col].title)
		}
	}
	for i, c := range logCols {
		u.logTable.SetColumnWidth(i, c.width)
	}
	u.logTable.OnSelected = func(id widget.TableCellID) {
		u.mu.Lock()
		if id.Row >= len(u.acts) {
			u.mu.Unlock()
			return
		}
		a := u.acts[id.Row]
		u.mu.Unlock()
		res := widget.NewLabel(fmt.Sprintf("Waktu: %s\nToken: %s\nAsal: %s\nTool: %s\nArgumen: %s\nHasil: %s", a.Time.Local().Format("02 Jan 2006, 15.04.05"), a.Token, a.Origin.String(), a.Tool, a.Args, a.Result))
		res.Wrapping = fyne.TextWrapWord
		d := dialog.NewCustom("Detail aktivitas", "Tutup", container.NewVScroll(res), u.w)
		d.Resize(fyne.NewSize(640, 360))
		d.Show()
		u.logTable.UnselectAll()
	}
	right := container.NewHBox(container.New(fixedW(200), u.logFilter), refresh)
	sub := widget.NewLabel("Semua yang dilakukan agent dan aplikasi ini, disimpan 30 hari. Klik baris untuk detail.")
	return container.NewBorder(heading("Log aktivitas", sub), nil, nil, nil,
		card("Aktivitas", u.logCnt, right, container.New(layout.NewCustomPaddedLayout(0, 6, 6, 6), u.logTable)))
}

func (u *ui) loadLog() {
	var filter string
	fyne.DoAndWait(func() {
		if u.logFilter.SelectedIndex() > 0 {
			filter = u.logFilter.Selected
		}
	})
	path := "/api/activity"
	if filter != "" {
		path += "?token=" + esc(filter)
	}
	var acts []activity
	if err := u.api.get(path, &acts); err != nil {
		u.toast(err.Error(), true)
		return
	}
	var toks []token
	_ = u.api.get("/api/tokens", &toks)
	opts := []string{"Semua token", "dashboard"}
	for _, t := range toks {
		if !slices.Contains(opts, t.Name) {
			opts = append(opts, t.Name)
		}
	}
	u.mu.Lock()
	u.acts = acts
	u.mu.Unlock()
	fyne.Do(func() {
		cb := u.logFilter.OnChanged
		u.logFilter.OnChanged = nil
		u.logFilter.SetOptions(opts)
		if filter != "" {
			u.logFilter.SetSelected(filter)
		} else {
			u.logFilter.SetSelectedIndex(0)
		}
		u.logFilter.OnChanged = cb
		u.logCnt.SetText(fmt.Sprint(len(acts)))
		u.logTable.Refresh()
	})
}

// ---------------- Notifikasi (pojok kanan bawah, seperti Print Monitor) ----------------

func (u *ui) toast(msg string, isErr bool) {
	fyne.Do(func() {
		icon, c, dur := "check", cGreen, 3500*time.Millisecond
		if isErr {
			icon, c, dur = "x", cRed, 7*time.Second
		}
		l := widget.NewLabel(msg)
		l.Wrapping = fyne.TextWrapWord
		accent := newPanel(c, "", 2, 0, nil)
		accent.Min = fyne.NewSize(3, 0)
		var t *panel
		closeBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() { u.toasts.Remove(t) })
		closeBtn.Importance = widget.LowImportance
		t = newPanel(cCard, cLine, 10, 0, container.NewBorder(nil, nil,
			container.New(&hgap{10}, accent, container.New(layout.NewCustomPaddedLayout(10, 0, 0, 0), container.NewVBox(newIco(icon, c, 18)))),
			container.NewVBox(closeBtn), l))
		u.toasts.Add(t)
		if len(u.toasts.Objects) > 4 {
			u.toasts.Remove(u.toasts.Objects[0])
		}
		time.AfterFunc(dur, func() { fyne.Do(func() { u.toasts.Remove(t) }) })
	})
}
