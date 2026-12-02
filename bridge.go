package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Bridge berisi semua operasi OBS yang dipakai tool MCP dan dashboard.
type Bridge struct {
	cfg   *Config
	obs   *OBS
	store *Store
	// download dipakai upload dari URL. Di produksi menolak alamat privat.
	download *http.Client
	started  time.Time
}

func NewBridge(cfg *Config, obs *OBS, store *Store) *Bridge {
	return &Bridge{cfg: cfg, obs: obs, store: store, download: safeHTTPClient(false), started: time.Now()}
}

// --- Tipe data OBS ---

type sceneList struct {
	Program string `json:"currentProgramSceneName"`
	Preview string `json:"currentPreviewSceneName"`
	Scenes  []struct {
		Name  string `json:"sceneName"`
		Index int    `json:"sceneIndex"`
	} `json:"scenes"`
}

// Names mengembalikan nama scene dengan urutan seperti di panel Scenes OBS (atas ke bawah).
func (s sceneList) Names() []string {
	sc := slices.Clone(s.Scenes)
	slices.SortFunc(sc, func(a, b struct {
		Name  string `json:"sceneName"`
		Index int    `json:"sceneIndex"`
	}) int {
		return b.Index - a.Index
	})
	out := make([]string, len(sc))
	for i, v := range sc {
		out[i] = v.Name
	}
	return out
}

type rawSceneItem struct {
	SourceName string         `json:"sourceName"`
	ID         int            `json:"sceneItemId"`
	InputKind  string         `json:"inputKind"`
	SourceType string         `json:"sourceType"`
	Enabled    bool           `json:"sceneItemEnabled"`
	Locked     bool           `json:"sceneItemLocked"`
	Index      int            `json:"sceneItemIndex"`
	IsGroup    bool           `json:"isGroup"`
	Transform  map[string]any `json:"sceneItemTransform"`
}

type SceneItem struct {
	Name    string  `json:"name"`
	ID      int     `json:"item_id"`
	Kind    string  `json:"kind"`
	Visible bool    `json:"visible"`
	Locked  bool    `json:"locked"`
	Order   int     `json:"order"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
}

type inputInfo struct {
	Name string `json:"inputName"`
	Kind string `json:"inputKind"`
}

func num(m map[string]any, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return 0
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

// --- Helper ---

func (b *Bridge) scenes(ctx context.Context) (sceneList, error) {
	var s sceneList
	err := b.obs.Call(ctx, "GetSceneList", nil, &s)
	return s, err
}

func (b *Bridge) requireScene(ctx context.Context, name string) (sceneList, error) {
	s, err := b.scenes(ctx)
	if err != nil {
		return s, err
	}
	if strings.TrimSpace(name) == "" {
		return s, userErr("Nama scene wajib diisi.")
	}
	if !slices.Contains(s.Names(), name) {
		return s, notFoundErr("Scene", name, s.Names())
	}
	return s, nil
}

func (b *Bridge) inputs(ctx context.Context) ([]inputInfo, error) {
	var r struct {
		Inputs []inputInfo `json:"inputs"`
	}
	err := b.obs.Call(ctx, "GetInputList", nil, &r)
	return r.Inputs, err
}

func (b *Bridge) findInput(ctx context.Context, name string) (*inputInfo, []inputInfo, error) {
	ins, err := b.inputs(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range ins {
		if ins[i].Name == name {
			return &ins[i], ins, nil
		}
	}
	return nil, ins, nil
}

func (b *Bridge) requireInput(ctx context.Context, name string) (*inputInfo, error) {
	in, all, err := b.findInput(ctx, name)
	if err != nil {
		return nil, err
	}
	if in == nil {
		names := make([]string, len(all))
		for i, v := range all {
			names[i] = v.Name
		}
		return nil, notFoundErr("Source", name, names)
	}
	return in, nil
}

func (b *Bridge) rawItems(ctx context.Context, scene string) ([]rawSceneItem, error) {
	var r struct {
		Items []rawSceneItem `json:"sceneItems"`
	}
	err := b.obs.Call(ctx, "GetSceneItemList", map[string]any{"sceneName": scene}, &r)
	return r.Items, err
}

func toSceneItem(it rawSceneItem) SceneItem {
	kind := it.InputKind
	if it.IsGroup {
		kind = "group"
	} else if kind == "" {
		kind = strings.ToLower(strings.TrimPrefix(it.SourceType, "OBS_SOURCE_TYPE_"))
	}
	t := it.Transform
	return SceneItem{
		Name: it.SourceName, ID: it.ID, Kind: kind, Visible: it.Enabled, Locked: it.Locked, Order: it.Index,
		X: round1(num(t, "positionX")), Y: round1(num(t, "positionY")),
		Width: round1(num(t, "width")), Height: round1(num(t, "height")),
	}
}

func (b *Bridge) findItem(ctx context.Context, scene, source string) (rawSceneItem, error) {
	if _, err := b.requireScene(ctx, scene); err != nil {
		return rawSceneItem{}, err
	}
	items, err := b.rawItems(ctx, scene)
	if err != nil {
		return rawSceneItem{}, err
	}
	var names []string
	for _, it := range items {
		if it.SourceName == source {
			return it, nil
		}
		names = append(names, it.SourceName)
	}
	return rawSceneItem{}, notFoundErr(fmt.Sprintf("Source di scene %q dengan nama", scene), source, names)
}

func (b *Bridge) canvas(ctx context.Context) (float64, float64, error) {
	var v struct {
		W float64 `json:"baseWidth"`
		H float64 `json:"baseHeight"`
	}
	if err := b.obs.Call(ctx, "GetVideoSettings", nil, &v); err != nil {
		return 0, 0, err
	}
	if v.W == 0 || v.H == 0 {
		return 1920, 1080, nil
	}
	return v.W, v.H, nil
}

type outputStatus struct {
	Active   bool    `json:"outputActive"`
	Duration float64 `json:"outputDuration"`
	Timecode string  `json:"outputTimecode"`
}

// liveState melaporkan apakah stream atau recording sedang aktif.
func (b *Bridge) liveState(ctx context.Context) (stream, record outputStatus, err error) {
	if err = b.obs.Call(ctx, "GetStreamStatus", nil, &stream); err != nil {
		return
	}
	err = b.obs.Call(ctx, "GetRecordStatus", nil, &record)
	return
}

func liveWhat(stream, record outputStatus) string {
	switch {
	case stream.Active && record.Active:
		return "streaming dan recording"
	case stream.Active:
		return "streaming"
	case record.Active:
		return "recording"
	}
	return ""
}

// guardScene menolak perubahan pada scene yang sedang di Program saat live,
// kecuali confirm bernilai true.
func (b *Bridge) guardScene(ctx context.Context, scene string, confirm bool, action string) error {
	if confirm {
		return nil
	}
	stream, record, err := b.liveState(ctx)
	if err != nil {
		return err
	}
	what := liveWhat(stream, record)
	if what == "" {
		return nil
	}
	s, err := b.scenes(ctx)
	if err != nil {
		return err
	}
	if s.Program != scene {
		return nil
	}
	return &UserError{
		Msg:  fmt.Sprintf("Ditolak: OBS sedang %s dan scene %q sedang tayang di Program, jadi %s akan langsung terlihat penonton.", what, scene, action),
		Hint: "ubah lewat Preview dulu (aktifkan Studio Mode, siapkan perubahan di scene Preview, lalu transition_to_program), atau ulangi dengan confirm_live: true kalau memang mau diubah saat tayang.",
	}
}

// guardSource menolak perubahan pada source yang tampil di scene Program saat live.
func (b *Bridge) guardSource(ctx context.Context, source string, confirm bool, action string) error {
	if confirm {
		return nil
	}
	stream, record, err := b.liveState(ctx)
	if err != nil {
		return err
	}
	what := liveWhat(stream, record)
	if what == "" {
		return nil
	}
	s, err := b.scenes(ctx)
	if err != nil {
		return err
	}
	items, err := b.rawItems(ctx, s.Program)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.SourceName == source {
			return &UserError{
				Msg:  fmt.Sprintf("Ditolak: OBS sedang %s dan source %q tampil di scene Program %q, jadi %s akan langsung terlihat penonton.", what, source, s.Program, action),
				Hint: "ulangi dengan confirm_live: true kalau memang mau diubah saat tayang.",
			}
		}
	}
	return nil
}

// --- Status ---

type OBSStatusOut struct {
	Bridge struct {
		Version string    `json:"version"`
		Started time.Time `json:"started"`
	} `json:"bridge"`
	Connection      ConnStatus `json:"connection"`
	OBSVersion      string     `json:"obs_version,omitempty"`
	SceneCollection string     `json:"scene_collection,omitempty"`
	Profile         string     `json:"profile,omitempty"`
	ProgramScene    string     `json:"program_scene,omitempty"`
	PreviewScene    string     `json:"preview_scene,omitempty"`
	StudioMode      bool       `json:"studio_mode"`
	Streaming       *OutputOut `json:"streaming,omitempty"`
	Recording       *OutputOut `json:"recording,omitempty"`
	Stats           *StatsOut  `json:"stats,omitempty"`
}

type OutputOut struct {
	Active   bool   `json:"active"`
	Duration string `json:"duration,omitempty"`
}

type StatsOut struct {
	FPS                 float64 `json:"fps"`
	CPUPercent          float64 `json:"cpu_percent"`
	RenderSkippedFrames int     `json:"render_skipped_frames"`
	OutputSkippedFrames int     `json:"output_skipped_frames"`
	RenderTotalFrames   int     `json:"render_total_frames"`
}

// Version diisi saat build rilis: -ldflags "-X main.Version=..."
var Version = "0.1.0-dev"

func fmtDuration(ms float64) string {
	d := time.Duration(ms) * time.Millisecond
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

// Status mengumpulkan ringkasan OBS. Kalau OBS belum tersambung, hanya
// bagian koneksi yang diisi (tanpa error).
func (b *Bridge) Status(ctx context.Context) (*OBSStatusOut, error) {
	out := &OBSStatusOut{Connection: b.obs.Status()}
	out.Bridge.Version = Version
	out.Bridge.Started = b.started
	if out.Connection.State != StateConnected {
		return out, nil
	}
	var v struct {
		OBSVersion string `json:"obsVersion"`
	}
	if err := b.obs.Call(ctx, "GetVersion", nil, &v); err != nil {
		return nil, err
	}
	out.OBSVersion = v.OBSVersion
	var coll struct {
		Current string `json:"currentSceneCollectionName"`
	}
	if err := b.obs.Call(ctx, "GetSceneCollectionList", nil, &coll); err != nil {
		return nil, err
	}
	out.SceneCollection = coll.Current
	var prof struct {
		Current string `json:"currentProfileName"`
	}
	if err := b.obs.Call(ctx, "GetProfileList", nil, &prof); err != nil {
		return nil, err
	}
	out.Profile = prof.Current
	s, err := b.scenes(ctx)
	if err != nil {
		return nil, err
	}
	out.ProgramScene = s.Program
	var sm struct {
		Enabled bool `json:"studioModeEnabled"`
	}
	if err := b.obs.Call(ctx, "GetStudioModeEnabled", nil, &sm); err != nil {
		return nil, err
	}
	out.StudioMode = sm.Enabled
	if sm.Enabled {
		out.PreviewScene = s.Preview
	}
	stream, record, err := b.liveState(ctx)
	if err != nil {
		return nil, err
	}
	out.Streaming = &OutputOut{Active: stream.Active}
	if stream.Active {
		out.Streaming.Duration = fmtDuration(stream.Duration)
	}
	out.Recording = &OutputOut{Active: record.Active}
	if record.Active {
		out.Recording.Duration = fmtDuration(record.Duration)
	}
	var st struct {
		FPS    float64 `json:"activeFps"`
		CPU    float64 `json:"cpuUsage"`
		RSkip  int     `json:"renderSkippedFrames"`
		OSkip  int     `json:"outputSkippedFrames"`
		RTotal int     `json:"renderTotalFrames"`
	}
	if err := b.obs.Call(ctx, "GetStats", nil, &st); err != nil {
		return nil, err
	}
	out.Stats = &StatsOut{FPS: round1(st.FPS), CPUPercent: round1(st.CPU), RenderSkippedFrames: st.RSkip, OutputSkippedFrames: st.OSkip, RenderTotalFrames: st.RTotal}
	return out, nil
}

// --- Scene ---

type SceneOut struct {
	Name      string `json:"name"`
	IsProgram bool   `json:"is_program"`
	IsPreview bool   `json:"is_preview"`
}

func (b *Bridge) ListScenes(ctx context.Context) ([]SceneOut, error) {
	s, err := b.scenes(ctx)
	if err != nil {
		return nil, err
	}
	var sm struct {
		Enabled bool `json:"studioModeEnabled"`
	}
	if err := b.obs.Call(ctx, "GetStudioModeEnabled", nil, &sm); err != nil {
		return nil, err
	}
	out := []SceneOut{}
	for _, n := range s.Names() {
		out = append(out, SceneOut{Name: n, IsProgram: n == s.Program, IsPreview: sm.Enabled && n == s.Preview})
	}
	return out, nil
}

func (b *Bridge) ListSources(ctx context.Context, scene string) ([]SceneItem, error) {
	if _, err := b.requireScene(ctx, scene); err != nil {
		return nil, err
	}
	items, err := b.rawItems(ctx, scene)
	if err != nil {
		return nil, err
	}
	// Urutan seperti panel Sources OBS: paling atas dulu.
	slices.SortFunc(items, func(a, c rawSceneItem) int { return c.Index - a.Index })
	out := make([]SceneItem, 0, len(items))
	for _, it := range items {
		out = append(out, toSceneItem(it))
	}
	return out, nil
}

// SwitchScene memindahkan scene. target: "program", "preview", atau "" (otomatis).
func (b *Bridge) SwitchScene(ctx context.Context, scene, target string) (string, error) {
	if _, err := b.requireScene(ctx, scene); err != nil {
		return "", err
	}
	var sm struct {
		Enabled bool `json:"studioModeEnabled"`
	}
	if err := b.obs.Call(ctx, "GetStudioModeEnabled", nil, &sm); err != nil {
		return "", err
	}
	switch target {
	case "":
		target = "program"
		if sm.Enabled {
			target = "preview"
		}
	case "program", "preview":
	default:
		return "", userErr(`target harus "program" atau "preview".`)
	}
	if target == "preview" {
		if !sm.Enabled {
			return "", &UserError{Msg: "Studio Mode tidak aktif, jadi tidak ada Preview.", Hint: `pakai target "program", atau aktifkan Studio Mode di OBS.`}
		}
		if err := b.obs.Call(ctx, "SetCurrentPreviewScene", map[string]any{"sceneName": scene}, nil); err != nil {
			return "", err
		}
		return fmt.Sprintf("Scene %q sekarang di Preview. Panggil transition_to_program untuk menayangkannya.", scene), nil
	}
	if err := b.obs.Call(ctx, "SetCurrentProgramScene", map[string]any{"sceneName": scene}, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("Scene %q sekarang tayang di Program.", scene), nil
}

func (b *Bridge) SetVisible(ctx context.Context, scene, source string, visible bool) error {
	it, err := b.findItem(ctx, scene, source)
	if err != nil {
		return err
	}
	return b.obs.Call(ctx, "SetSceneItemEnabled", map[string]any{"sceneName": scene, "sceneItemId": it.ID, "sceneItemEnabled": visible}, nil)
}

// Screenshot mengembalikan JPEG dari scene/source.
func (b *Bridge) Screenshot(ctx context.Context, source string, width int) ([]byte, string, error) {
	if source == "" {
		s, err := b.scenes(ctx)
		if err != nil {
			return nil, "", err
		}
		source = s.Program
	}
	if width <= 0 {
		width = 960
	}
	width = max(8, min(width, 4096))
	var r struct {
		ImageData string `json:"imageData"`
	}
	err := b.obs.Call(ctx, "GetSourceScreenshot", map[string]any{
		"sourceName": source, "imageFormat": "jpg", "imageWidth": width, "imageCompressionQuality": 80,
	}, &r)
	if err != nil {
		if oe, ok := err.(*OBSError); ok && oe.Code == 600 {
			s, _ := b.scenes(ctx)
			ins, _ := b.inputs(ctx)
			names := s.Names()
			for _, in := range ins {
				names = append(names, in.Name)
			}
			return nil, "", notFoundErr("Scene atau source", source, names)
		}
		return nil, "", err
	}
	data := r.ImageData
	if i := strings.IndexByte(data, ','); i >= 0 {
		data = data[i+1:]
	}
	img, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, "", fmt.Errorf("screenshot dari OBS tidak bisa dibaca: %w", err)
	}
	return img, source, nil
}

// --- Transform ---

type TransformIn struct {
	Preset     string   `json:"preset,omitempty" jsonschema:"posisi cepat: fullscreen, center, top-left, top-right, bottom-left, bottom-right"`
	X          *float64 `json:"x,omitempty" jsonschema:"posisi X dalam piksel kanvas"`
	Y          *float64 `json:"y,omitempty" jsonschema:"posisi Y dalam piksel kanvas"`
	Width      *float64 `json:"width,omitempty" jsonschema:"lebar tampil dalam piksel (rasio dijaga kalau height tidak diisi)"`
	Height     *float64 `json:"height,omitempty" jsonschema:"tinggi tampil dalam piksel (rasio dijaga kalau width tidak diisi)"`
	Scale      *float64 `json:"scale,omitempty" jsonschema:"skala, 1 = ukuran asli"`
	Rotation   *float64 `json:"rotation,omitempty" jsonschema:"rotasi dalam derajat"`
	Margin     *float64 `json:"margin,omitempty" jsonschema:"jarak dari tepi untuk preset pojok, default 20 piksel"`
	CropLeft   *int     `json:"crop_left,omitempty"`
	CropRight  *int     `json:"crop_right,omitempty"`
	CropTop    *int     `json:"crop_top,omitempty"`
	CropBottom *int     `json:"crop_bottom,omitempty"`
}

func (t TransformIn) empty() bool {
	return t.Preset == "" && t.X == nil && t.Y == nil && t.Width == nil && t.Height == nil && t.Scale == nil &&
		t.Rotation == nil && t.CropLeft == nil && t.CropRight == nil && t.CropTop == nil && t.CropBottom == nil
}

const (
	alignTopLeft = 5 // OBS_ALIGN_LEFT | OBS_ALIGN_TOP
	boundsNone   = "OBS_BOUNDS_NONE"
	boundsInner  = "OBS_BOUNDS_SCALE_INNER"
)

// computeTransform menerjemahkan permintaan sederhana menjadi SetSceneItemTransform.
func computeTransform(cur map[string]any, cw, ch float64, t TransformIn) (map[string]any, error) {
	out := map[string]any{}
	sw, sh := num(cur, "sourceWidth"), num(cur, "sourceHeight")
	if t.Rotation != nil {
		out["rotation"] = *t.Rotation
	}
	for k, v := range map[string]*int{"cropLeft": t.CropLeft, "cropRight": t.CropRight, "cropTop": t.CropTop, "cropBottom": t.CropBottom} {
		if v != nil {
			if *v < 0 {
				return nil, userErr("Nilai crop tidak boleh negatif.")
			}
			out[k] = *v
		}
	}
	if t.Preset == "fullscreen" {
		out["positionX"], out["positionY"] = 0.0, 0.0
		out["alignment"] = alignTopLeft
		out["boundsType"] = boundsInner
		out["boundsAlignment"] = 0
		out["boundsWidth"], out["boundsHeight"] = cw, ch
		return out, nil
	}

	// Ukuran tampil saat ini.
	var w, h float64
	if bt, _ := cur["boundsType"].(string); bt != "" && bt != boundsNone {
		w, h = num(cur, "boundsWidth"), num(cur, "boundsHeight")
	} else {
		w, h = sw*math.Abs(num(cur, "scaleX")), sh*math.Abs(num(cur, "scaleY"))
	}

	switch {
	case t.Width != nil || t.Height != nil:
		aspect := cw / ch
		if sw > 0 && sh > 0 {
			aspect = sw / sh
		} else if w > 0 && h > 0 {
			aspect = w / h
		}
		switch {
		case t.Width != nil && t.Height != nil:
			w, h = *t.Width, *t.Height
		case t.Width != nil:
			w, h = *t.Width, *t.Width/aspect
		default:
			w, h = *t.Height*aspect, *t.Height
		}
		if w < 1 || h < 1 {
			return nil, userErr("Lebar dan tinggi minimal 1 piksel.")
		}
		out["boundsType"] = boundsInner
		out["boundsAlignment"] = 0
		out["boundsWidth"], out["boundsHeight"] = w, h
	case t.Scale != nil:
		if *t.Scale <= 0 {
			return nil, userErr("Skala harus lebih dari 0.")
		}
		out["boundsType"] = boundsNone
		out["scaleX"], out["scaleY"] = *t.Scale, *t.Scale
		w, h = sw**t.Scale, sh**t.Scale
	}

	if t.Preset != "" {
		m := 20.0
		if t.Margin != nil {
			m = *t.Margin
		}
		var x, y float64
		switch t.Preset {
		case "center":
			x, y = (cw-w)/2, (ch-h)/2
		case "top-left":
			x, y = m, m
		case "top-right":
			x, y = cw-w-m, m
		case "bottom-left":
			x, y = m, ch-h-m
		case "bottom-right":
			x, y = cw-w-m, ch-h-m
		default:
			return nil, userErr("Preset %q tidak dikenal. Pilihan: fullscreen, center, top-left, top-right, bottom-left, bottom-right.", t.Preset)
		}
		out["alignment"] = alignTopLeft
		out["positionX"], out["positionY"] = round1(x), round1(y)
	}
	if t.X != nil {
		out["positionX"] = *t.X
	}
	if t.Y != nil {
		out["positionY"] = *t.Y
	}
	return out, nil
}

func (b *Bridge) applyTransform(ctx context.Context, scene string, itemID int, t TransformIn) error {
	if t.empty() {
		return nil
	}
	var cur struct {
		T map[string]any `json:"sceneItemTransform"`
	}
	if err := b.obs.Call(ctx, "GetSceneItemTransform", map[string]any{"sceneName": scene, "sceneItemId": itemID}, &cur); err != nil {
		return err
	}
	cw, ch, err := b.canvas(ctx)
	if err != nil {
		return err
	}
	tr, err := computeTransform(cur.T, cw, ch, t)
	if err != nil {
		return err
	}
	return b.obs.Call(ctx, "SetSceneItemTransform", map[string]any{"sceneName": scene, "sceneItemId": itemID, "sceneItemTransform": tr}, nil)
}

// --- Source ---

var friendlyKinds = map[string]string{
	"image":   "image_source",
	"media":   "ffmpeg_source",
	"browser": "browser_source",
	"text":    "text_ft2_source_v2",
	"color":   "color_source_v3",
}

// parseColor mengubah "#RRGGBB" atau "#RRGGBBAA" menjadi warna ABGR milik OBS.
func parseColor(s string) (int64, error) {
	h := strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(h) == 6 {
		h += "ff"
	}
	if len(h) != 8 {
		return 0, userErr("Warna %q tidak valid, pakai format #RRGGBB atau #RRGGBBAA.", s)
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, userErr("Warna %q tidak valid, pakai format #RRGGBB atau #RRGGBBAA.", s)
	}
	r, g, bl, a := (v>>24)&0xff, (v>>16)&0xff, (v>>8)&0xff, v&0xff
	return int64(a<<24 | bl<<16 | g<<8 | r), nil
}

func defaultTextSettings(text string) map[string]any {
	return map[string]any{
		"text": text,
		"font": map[string]any{"face": "Sans", "size": 72, "style": "Bold", "flags": 1},
	}
}

// ensureInScene memastikan input name ada di scene. Kalau input belum ada,
// input dibuat dengan kind dan settings. Kalau sudah ada dan settings tidak
// kosong, settings diperbarui. Mengembalikan id item, apakah item baru
// ditambahkan ke scene, dan apakah input baru dibuat.
func (b *Bridge) ensureInScene(ctx context.Context, scene, name, kind string, settings map[string]any) (int, bool, bool, error) {
	in, _, err := b.findInput(ctx, name)
	if err != nil {
		return 0, false, false, err
	}
	if in == nil {
		var r struct {
			ID int `json:"sceneItemId"`
		}
		err := b.obs.Call(ctx, "CreateInput", map[string]any{
			"sceneName": scene, "inputName": name, "inputKind": kind, "inputSettings": settings, "sceneItemEnabled": true,
		}, &r)
		return r.ID, true, true, err
	}
	if len(settings) > 0 {
		if err := b.obs.Call(ctx, "SetInputSettings", map[string]any{"inputName": name, "inputSettings": settings, "overlay": true}, nil); err != nil {
			return 0, false, false, err
		}
	}
	items, err := b.rawItems(ctx, scene)
	if err != nil {
		return 0, false, false, err
	}
	for _, it := range items {
		if it.SourceName == name {
			return it.ID, false, false, nil
		}
	}
	var r struct {
		ID int `json:"sceneItemId"`
	}
	err = b.obs.Call(ctx, "CreateSceneItem", map[string]any{"sceneName": scene, "sourceName": name, "sceneItemEnabled": true}, &r)
	return r.ID, true, false, err
}

// usedFiles memetakan path file ke nama source yang memakainya.
func (b *Bridge) usedFiles(ctx context.Context) (map[string][]string, error) {
	ins, err := b.inputs(ctx)
	if err != nil {
		return nil, err
	}
	used := map[string][]string{}
	for _, in := range ins {
		switch in.Kind {
		case "image_source", "ffmpeg_source", "browser_source", "slideshow", "slideshow_v2", "vlc_source":
		default:
			continue
		}
		var r struct {
			S map[string]any `json:"inputSettings"`
		}
		if err := b.obs.Call(ctx, "GetInputSettings", map[string]any{"inputName": in.Name}, &r); err != nil {
			continue
		}
		for _, k := range []string{"file", "local_file"} {
			if p, ok := r.S[k].(string); ok && p != "" {
				used[cleanPath(p)] = append(used[cleanPath(p)], in.Name)
			}
		}
	}
	return used, nil
}
