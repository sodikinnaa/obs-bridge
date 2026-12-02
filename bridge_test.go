package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type harness struct {
	t     *testing.T
	fake  *fakeOBS
	cfg   *Config
	store *Store
	obs   *OBS
	b     *Bridge
	srv   *httptest.Server
	full  string
	read  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fake := newFakeOBS(t, "rahasia-obs")
	dir := t.TempDir()
	cfg := &Config{Listen: []string{"127.0.0.1:8765"}, OBSURL: fake.URL(), OBSPassword: "rahasia-obs",
		AssetDir: filepath.Join(dir, "OBS-Assets"), MaxDownloadMB: 1, DataDir: filepath.Join(dir, "data")}
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	obs := &OBS{URL: cfg.OBSURL, Password: cfg.obsPassword, Retry: 50 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go obs.Run(ctx)
	wctx, wcancel := context.WithTimeout(ctx, 3*time.Second)
	defer wcancel()
	if err := obs.WaitConnected(wctx); err != nil {
		t.Fatalf("tidak tersambung ke OBS palsu: %v (%+v)", err, obs.Status())
	}
	b := NewBridge(cfg, obs, store)
	srv := httptest.NewServer(NewWeb(b, NewMCPServer(b)).Handler())
	t.Cleanup(srv.Close)
	_, full, _ := store.CreateToken("Claude PC", ScopeFull, false)
	_, read, _ := store.CreateToken("Pemantau", ScopeRead, false)
	return &harness{t: t, fake: fake, cfg: cfg, store: store, obs: obs, b: b, srv: srv, full: full, read: read}
}

type bearerRT struct{ tok string }

func (r bearerRT) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if r.tok != "" {
		req.Header.Set("Authorization", "Bearer "+r.tok)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (h *harness) connect(token string) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerRT{token}}, MaxRetries: -1}, nil)
}

func (h *harness) session(token string) *mcp.ClientSession {
	h.t.Helper()
	s, err := h.connect(token)
	if err != nil {
		h.t.Fatalf("connect: %v", err)
	}
	h.t.Cleanup(func() { s.Close() })
	return s
}

// call memanggil tool dan mengembalikan teks gabungan serta apakah error.
func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if args == nil {
		args = map[string]any{}
	}
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func mustOK(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	txt, isErr := call(t, s, name, args)
	if isErr {
		t.Fatalf("%s gagal: %s", name, txt)
	}
	return txt
}

func mustErr(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, want ...string) string {
	t.Helper()
	txt, isErr := call(t, s, name, args)
	if !isErr {
		t.Fatalf("%s seharusnya gagal, tetapi: %s", name, txt)
	}
	for _, w := range want {
		if !strings.Contains(txt, w) {
			t.Fatalf("%s: pesan error tidak berisi %q:\n%s", name, w, txt)
		}
	}
	return txt
}

// ---------------- US-01/02: koneksi ----------------

func TestOBSAuthAndReconnect(t *testing.T) {
	fake := newFakeOBS(t, "benar")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bad := &OBS{URL: fake.URL(), Password: func() (string, error) { return "salah", nil }, Retry: 20 * time.Millisecond}
	go bad.Run(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for bad.Status().State != StateAuthFailed && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := bad.Status(); st.State != StateAuthFailed || strings.Contains(st.Message+st.Fix, "salah\"") {
		t.Fatalf("status password salah tidak terdeteksi: %+v", st)
	}

	good := &OBS{URL: fake.URL(), Password: func() (string, error) { return "benar", nil }, Retry: 20 * time.Millisecond}
	go good.Run(ctx)
	wctx, wc := context.WithTimeout(ctx, 2*time.Second)
	defer wc()
	if err := good.WaitConnected(wctx); err != nil {
		t.Fatal(err)
	}
	if v := good.Status().OBSVersion; v != "32.2.0" {
		t.Fatalf("versi OBS = %q", v)
	}

	// OBS "ditutup": koneksi putus, lalu bridge menyambung sendiri.
	fake.dropConnections()
	deadline = time.Now().Add(2 * time.Second)
	reconnected := false
	sawDrop := false
	for time.Now().Before(deadline) {
		st := good.Status()
		if st.State != StateConnected {
			sawDrop = true
		}
		if sawDrop && st.State == StateConnected {
			reconnected = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !reconnected {
		t.Fatalf("tidak menyambung ulang: %+v", good.Status())
	}
	var v map[string]any
	if err := good.Call(ctx, "GetVersion", nil, &v); err != nil {
		t.Fatalf("panggilan setelah reconnect gagal: %v", err)
	}
}

func TestOBSNotRunningAndWSDisabled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := &OBS{URL: "ws://127.0.0.1:1", Retry: 20 * time.Millisecond, WSEnabled: func() (bool, bool) { return false, true }}
	go o.Run(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for o.Status().State == StateConnecting && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	st := o.Status()
	if st.State != StateWSDisabled || !strings.Contains(st.Fix, "Enable WebSocket server") {
		t.Fatalf("status = %+v", st)
	}
	err := o.Call(ctx, "GetVersion", nil, nil)
	if msg := FriendlyError(err); !strings.Contains(msg, "OBS belum tersambung") || !strings.Contains(msg, "Saran") {
		t.Fatalf("pesan = %q", msg)
	}
}

func TestOBSPasswordFromOBSConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	os.WriteFile(p, []byte(`{"alerts_enabled":false,"auth_required":true,"first_load":false,"server_enabled":true,"server_password":"dari-obs","server_port":4455}`), 0o600)
	t.Setenv("OBS_WS_CONFIG", p)
	t.Setenv("OBS_WS_PASSWORD", "")
	c := &Config{}
	pw, err := c.obsPassword()
	if err != nil || pw != "dari-obs" {
		t.Fatalf("password = %q, %v", pw, err)
	}
	if en, known := c.obsWSEnabled(); !en || !known {
		t.Fatal("server_enabled tidak terbaca")
	}
	c.OBSPassword = "manual"
	if pw, _ := c.obsPassword(); pw != "manual" {
		t.Fatal("password di config bridge harus menang")
	}
}

func TestLoadConfigCreatesDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OBS_BRIDGE_CONFIG", filepath.Join(dir, "cfg", "config.toml"))
	t.Setenv("OBS_BRIDGE_DATA", filepath.Join(dir, "data"))
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen[0] != "127.0.0.1:8765" || c.OBSURL != "ws://127.0.0.1:4455" || c.MaxDownloadMB != 500 || !strings.HasSuffix(c.AssetDir, "OBS-Assets") {
		t.Fatalf("config default salah: %+v", c)
	}
	if c.LocalURL() != "http://localhost:8765" {
		t.Fatal(c.LocalURL())
	}
	fi, _ := os.Stat(c.ConfigPath)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("izin config = %v", fi.Mode().Perm())
	}
}

// ---------------- US-03/04: token & MCP ----------------

func TestTokenStore(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir)
	tok, secret, err := s.CreateToken("Claude laptop", ScopeRead, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "obsb_") || len(secret) < 40 {
		t.Fatalf("token terlalu pendek: %q", secret)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "tokens.json"))
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("token tersimpan dalam bentuk asli")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "tokens.json")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("izin tokens.json = %v", fi.Mode().Perm())
	}
	if got, ok := s.VerifyToken(secret); !ok || got.Scope != ScopeRead || got.Name != "Claude laptop" {
		t.Fatalf("verify gagal: %+v %v", got, ok)
	}
	if _, ok := s.VerifyToken(secret + "x"); ok {
		t.Fatal("token salah diterima")
	}
	if _, _, err := s.CreateToken("x", "admin", false); err == nil {
		t.Fatal("scope tidak valid diterima")
	}
	if _, _, err := s.CreateToken("  ", ScopeFull, false); err == nil {
		t.Fatal("nama kosong diterima")
	}
	// Perintah CLI (store lain) mencabut token; service yang jalan langsung ikut.
	cli, _ := OpenStore(dir)
	time.Sleep(10 * time.Millisecond)
	if _, err := cli.RevokeToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.VerifyToken(secret); ok {
		t.Fatal("token yang dicabut masih berlaku")
	}
	list, _ := s.ListTokens()
	if len(list) != 0 {
		t.Fatalf("list = %+v", list)
	}
}

func TestMCPAuth(t *testing.T) {
	h := newHarness(t)
	if _, err := h.connect(""); err == nil {
		t.Fatal("tanpa token seharusnya ditolak")
	}
	if _, err := h.connect("obsb_palsu"); err == nil {
		t.Fatal("token palsu seharusnya ditolak")
	}
	// HTTP mentah: 401.
	resp, _ := http.Post(h.srv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	ro := h.session(h.read)
	tools, err := ro.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) < 30 {
		t.Fatalf("tools: %v, %d", err, len(tools.Tools))
	}
	mustOK(t, ro, "list_scenes", nil)
	mustErr(t, ro, "create_scene", map[string]any{"name": "X"}, "hanya berizin read")
	if h.fake.called("CreateScene") != 0 {
		t.Fatal("token read berhasil mengubah OBS")
	}

	rw := h.session(h.full)
	mustOK(t, rw, "create_scene", map[string]any{"name": "Sesi Q&A"})

	// Token dicabut: koneksi baru ditolak.
	list, _ := h.store.ListTokens()
	for _, tk := range list {
		if tk.Name == "Claude PC" {
			h.store.RevokeToken(tk.ID)
		}
	}
	if _, err := h.connect(h.full); err == nil {
		t.Fatal("token yang dicabut masih bisa masuk")
	}
}

func TestToolsWhenOBSDown(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{Listen: []string{"127.0.0.1:8765"}, OBSURL: "ws://127.0.0.1:1", AssetDir: filepath.Join(dir, "a"), MaxDownloadMB: 1}
	store, _ := OpenStore(filepath.Join(dir, "d"))
	obs := &OBS{URL: cfg.OBSURL, Retry: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go obs.Run(ctx)
	b := NewBridge(cfg, obs, store)
	srv := httptest.NewServer(NewWeb(b, NewMCPServer(b)).Handler())
	t.Cleanup(srv.Close)
	_, tok, _ := store.CreateToken("a", ScopeFull, false)
	h := &harness{t: t, srv: srv}
	s := h.session(tok)
	txt := mustOK(t, s, "obs_status", nil)
	if !strings.Contains(txt, `"state"`) || strings.Contains(txt, `"program_scene"`) {
		t.Fatalf("obs_status = %s", txt)
	}
	mustErr(t, s, "list_scenes", nil, "OBS belum tersambung", "Saran")
	// Bridge tetap hidup setelah error.
	mustOK(t, s, "list_assets", nil)
}

// ---------------- US-05/12-16: status & scene ----------------

func TestStatusAndScenes(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)

	var st OBSStatusOut
	json.Unmarshal([]byte(mustOK(t, s, "obs_status", nil)), &st)
	if st.OBSVersion != "32.2.0" || st.ProgramScene != "Live" || st.SceneCollection != "Live Stream" || st.Stats == nil || st.Stats.FPS != 30 || st.Streaming == nil {
		t.Fatalf("status = %+v", st)
	}

	var scenes []SceneOut
	json.Unmarshal([]byte(mustOK(t, s, "list_scenes", nil)), &scenes)
	if len(scenes) != 4 || scenes[0].Name != "Starting Soon" || !scenes[1].IsProgram {
		t.Fatalf("scenes = %+v", scenes)
	}

	var items []SceneItem
	json.Unmarshal([]byte(mustOK(t, s, "list_sources", map[string]any{"scene": "Live"})), &items)
	if len(items) != 2 || items[0].Name != "Saweria Mediashare" || items[0].Kind != "browser_source" {
		t.Fatalf("items = %+v", items)
	}
	mustErr(t, s, "list_sources", map[string]any{"scene": "live"}, "tidak ditemukan", `"Live"`)

	mustOK(t, s, "create_scene", map[string]any{"name": "Sesi Q&A"})
	if txt := mustOK(t, s, "create_scene", map[string]any{"name": "Sesi Q&A"}); !strings.Contains(txt, "sudah ada") {
		t.Fatal(txt)
	}
	if h.fake.called("CreateScene") != 1 {
		t.Fatal("scene digandakan")
	}
	mustOK(t, s, "rename_scene", map[string]any{"scene": "Sesi Q&A", "new_name": "Q&A"})
	mustErr(t, s, "rename_scene", map[string]any{"scene": "Q&A", "new_name": "BRB"}, "sudah dipakai")
	mustErr(t, s, "remove_scene", map[string]any{"scene": "Live"}, "sedang tayang")
	mustOK(t, s, "remove_scene", map[string]any{"scene": "Q&A"})

	mustOK(t, s, "set_source_transform", map[string]any{"scene": "Live", "source": "Kamera", "preset": "bottom-right", "width": 480})
	mustOK(t, s, "set_source_locked", map[string]any{"scene": "Live", "source": "Kamera", "locked": true})
	txt := mustOK(t, s, "duplicate_scene", map[string]any{"scene": "Live", "new_name": "Live 2"})
	if !strings.Contains(txt, "2 source") {
		t.Fatal(txt)
	}
	h.fake.mu.Lock()
	dup := h.fake.items["Live 2"]
	if len(dup) != 2 || dup[0].source != "Kamera" || !dup[0].locked || num(dup[0].tr, "positionX") != 1420 {
		t.Fatalf("duplikat salah: %+v", dup[0])
	}
	h.fake.mu.Unlock()

	// Pindah scene.
	mustErr(t, s, "switch_scene", map[string]any{"scene": "BRB", "target": "preview"}, "Studio Mode tidak aktif")
	mustOK(t, s, "switch_scene", map[string]any{"scene": "BRB"})
	if h.fake.program != "BRB" {
		t.Fatal("program tidak pindah")
	}
	h.fake.mu.Lock()
	h.fake.studio = true
	h.fake.mu.Unlock()
	if txt := mustOK(t, s, "switch_scene", map[string]any{"scene": "Ending"}); !strings.Contains(txt, "Preview") {
		t.Fatal(txt)
	}
	mustOK(t, s, "transition_to_program", nil)
	if h.fake.program != "Ending" {
		t.Fatalf("program = %s", h.fake.program)
	}
}

func TestTransitions(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	if txt := mustOK(t, s, "list_transitions", nil); !strings.Contains(txt, `"current": "Fade"`) || !strings.Contains(txt, `"duration_ms": 300`) {
		t.Fatal(txt)
	}
	mustErr(t, s, "set_transition", map[string]any{"name": "Move"}, "Scene Transitions klik + → Move")
	mustErr(t, s, "set_transition", map[string]any{"duration_ms": 10}, "50 sampai 20000")
	h.fake.mu.Lock()
	h.fake.transNames = append(h.fake.transNames, "Move")
	h.fake.mu.Unlock()
	mustOK(t, s, "set_transition", map[string]any{"name": "Move", "duration_ms": 700})
	if h.fake.transCur != "Move" || h.fake.transDur != 700 {
		t.Fatalf("transisi = %s %d", h.fake.transCur, h.fake.transDur)
	}
}

func TestScenePackIdempotent(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	bg := filepath.Join(h.cfg.AssetDir, "bg.png")
	os.MkdirAll(h.cfg.AssetDir, 0o755)
	os.WriteFile(bg, []byte("png"), 0o644)
	h.fake.mu.Lock()
	h.fake.scenes = []string{"Live"} // scene lain belum ada
	h.fake.mu.Unlock()

	args := map[string]any{"background_image": "bg.png", "mediashare_url": "https://saweria.co/widgets/ms", "topup_alert_url": "https://saweria.co/widgets/alert", "title": "Live Ngoding"}
	txt := mustOK(t, s, "setup_scene_pack", args)
	if !strings.Contains(txt, `scene "BRB" dibuat`) {
		t.Fatal(txt)
	}
	count := func() (int, int) {
		h.fake.mu.Lock()
		defer h.fake.mu.Unlock()
		n := 0
		for _, l := range h.fake.items {
			n += len(l)
		}
		return len(h.fake.inputs), n
	}
	in1, it1 := count()
	txt = mustOK(t, s, "setup_scene_pack", args)
	in2, it2 := count()
	if in1 != in2 || it1 != it2 {
		t.Fatalf("pengulangan menggandakan: input %d→%d, item %d→%d (%s)", in1, in2, it1, it2, txt)
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	if u := h.fake.inputs["Saweria Mediashare"].settings["url"]; u != "https://saweria.co/widgets/ms" {
		t.Fatalf("URL mediashare tidak diperbarui: %v", u)
	}
	if h.fake.inputs["Teks Starting Soon"].settings["text"] != "Live Ngoding" {
		t.Fatal("judul salah")
	}
	for _, sc := range packScenes {
		names := map[string]int{}
		for _, it := range h.fake.items[sc] {
			names[it.source]++
		}
		if names["Saweria Topup Alert"] != 1 || names["Saweria Mediashare"] != 1 {
			t.Fatalf("widget di %s: %v", sc, names)
		}
	}
	if bgItems := h.fake.items["BRB"]; bgItems[0].source != "Background" || h.fake.items["BRB"][0].tr["boundsType"] != boundsInner {
		t.Fatalf("background BRB tidak di paling bawah/fullscreen: %+v", bgItems[0])
	}
}

// ---------------- US-17-22: source ----------------

func TestSources(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)

	mustOK(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Judul", "kind": "text", "text": "Halo", "transform": map[string]any{"preset": "center"}})
	mustOK(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Latar", "kind": "color", "color": "#ff0000"})
	h.fake.mu.Lock()
	if c := h.fake.inputs["Latar"].settings["color"]; c != float64(0xff0000ff) {
		t.Fatalf("warna = %v", c)
	}
	h.fake.mu.Unlock()
	// Pakai ulang source yang sudah ada.
	if txt := mustOK(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Kamera"}); !strings.Contains(txt, "sudah ada") {
		t.Fatal(txt)
	}
	mustErr(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Kamera"}, "sudah ada di scene")
	mustErr(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Kamera", "kind": "image", "create_new": true}, "sudah dipakai")
	mustErr(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Baru"}, "kind wajib")
	mustErr(t, s, "add_source", map[string]any{"scene": "BRB", "name": "Baru", "kind": "hologram"}, "tidak dikenal")

	mustOK(t, s, "set_text", map[string]any{"source": "Judul", "text": "Istirahat"})
	mustErr(t, s, "set_text", map[string]any{"source": "Kamera", "text": "x"}, "bukan teks")
	mustOK(t, s, "set_browser_url", map[string]any{"source": "Saweria Mediashare", "url": "https://saweria.co/widgets/baru"})
	if h.fake.called("PressInputPropertiesButton") != 1 {
		t.Fatal("browser tidak di-refresh")
	}
	mustOK(t, s, "update_source_settings", map[string]any{"source": "Saweria Mediashare", "settings": map[string]any{"css": "body{}"}})
	got := mustOK(t, s, "get_source_settings", map[string]any{"source": "Saweria Mediashare"})
	if !strings.Contains(got, "widgets/baru") || !strings.Contains(got, `"css"`) || !strings.Contains(got, `"width"`) {
		t.Fatalf("setting lain hilang: %s", got)
	}
	mustErr(t, s, "get_source_settings", map[string]any{"source": "Saweria Mediasare"}, `mungkin maksudnya: "Saweria Mediashare"`)

	mustOK(t, s, "set_source_visible", map[string]any{"scene": "Live", "source": "Kamera", "visible": false})
	mustOK(t, s, "reorder_source", map[string]any{"scene": "Live", "source": "Kamera", "position": "top"})
	h.fake.mu.Lock()
	live := h.fake.items["Live"]
	if live[len(live)-1].source != "Kamera" || live[len(live)-1].enabled {
		t.Fatalf("urutan/visibilitas salah")
	}
	h.fake.mu.Unlock()
	mustErr(t, s, "reorder_source", map[string]any{"scene": "Live", "source": "Kamera", "position": "9"}, "1 sampai 2")

	// Hapus: default hanya dari scene ini.
	mustOK(t, s, "set_source_locked", map[string]any{"scene": "Starting Soon", "source": "Saweria Mediashare", "locked": true})
	mustErr(t, s, "remove_source", map[string]any{"scene": "Starting Soon", "source": "Saweria Mediashare"}, "terkunci")
	mustOK(t, s, "remove_source", map[string]any{"scene": "Starting Soon", "source": "Saweria Mediashare", "force": true})
	if h.fake.inputs["Saweria Mediashare"] == nil {
		t.Fatal("input ikut terhapus")
	}
	txt := mustOK(t, s, "remove_source", map[string]any{"scene": "BRB", "source": "Kamera", "delete_input": true})
	if !strings.Contains(txt, `"Live"`) {
		t.Fatalf("scene lain tidak disebut: %s", txt)
	}

	// Filter.
	mustOK(t, s, "add_filter", map[string]any{"source": "Judul", "name": "Geser", "kind": "move_source_filter"})
	mustErr(t, s, "add_filter", map[string]any{"source": "Judul", "name": "X", "kind": "sulap"}, "tidak dikenal")
	if txt := mustOK(t, s, "list_filters", map[string]any{"source": "Judul"}); !strings.Contains(txt, "move_source_filter") {
		t.Fatal(txt)
	}

	// Audio.
	txt = mustOK(t, s, "list_audio", nil)
	if !strings.Contains(txt, "Mic/Aux") || strings.Contains(txt, "Judul") {
		t.Fatalf("list_audio = %s", txt)
	}
	mustErr(t, s, "set_volume", map[string]any{"source": "Mic/Aux", "db": 3}, "di atas 0 dB")
	mustOK(t, s, "set_volume", map[string]any{"source": "Mic/Aux", "percent": 50})
	mustErr(t, s, "set_volume", map[string]any{"source": "Judul", "db": -3}, "tidak punya audio")
	if txt := mustOK(t, s, "set_mute", map[string]any{"source": "Mic/Aux", "state": "on"}); !strings.Contains(txt, "di-mute") {
		t.Fatal(txt)
	}
	mustOK(t, s, "set_mute", map[string]any{"source": "Mic/Aux", "state": "toggle"})
	if h.fake.inputs["Mic/Aux"].muted || h.fake.inputs["Mic/Aux"].volMul != 0.5 {
		t.Fatal("audio salah")
	}
}

func TestComputeTransform(t *testing.T) {
	cur := map[string]any{"sourceWidth": 1280.0, "sourceHeight": 720.0, "scaleX": 1.0, "scaleY": 1.0, "boundsType": boundsNone}
	w := 480.0
	tr, err := computeTransform(cur, 1920, 1080, TransformIn{Preset: "bottom-right", Width: &w})
	if err != nil {
		t.Fatal(err)
	}
	if tr["boundsWidth"] != 480.0 || tr["boundsHeight"] != 270.0 || tr["positionX"] != 1420.0 || tr["positionY"] != 790.0 {
		t.Fatalf("bottom-right = %v", tr)
	}
	tr, _ = computeTransform(cur, 1920, 1080, TransformIn{Preset: "fullscreen"})
	if tr["boundsWidth"] != 1920.0 || tr["positionX"] != 0.0 {
		t.Fatalf("fullscreen = %v", tr)
	}
	sc := 0.5
	tr, _ = computeTransform(cur, 1920, 1080, TransformIn{Preset: "center", Scale: &sc})
	if tr["positionX"] != 640.0 || tr["positionY"] != 360.0 || tr["boundsType"] != boundsNone {
		t.Fatalf("center = %v", tr)
	}
	if _, err := computeTransform(cur, 1920, 1080, TransformIn{Preset: "kiri"}); err == nil {
		t.Fatal("preset salah diterima")
	}
}

// ---------------- US-28: pengaman live ----------------

func TestLiveGuard(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	h.fake.mu.Lock()
	h.fake.streaming = true
	h.fake.mu.Unlock()

	mustErr(t, s, "set_source_visible", map[string]any{"scene": "Live", "source": "Kamera", "visible": false}, "sedang streaming", "confirm_live")
	mustErr(t, s, "remove_source", map[string]any{"scene": "Live", "source": "Kamera"}, "sedang tayang")
	mustErr(t, s, "set_browser_url", map[string]any{"source": "Saweria Mediashare", "url": "https://a.b/c"}, "sedang streaming")
	mustErr(t, s, "set_source_transform", map[string]any{"scene": "Live", "source": "Kamera", "preset": "center"}, "Preview")
	if h.fake.called("SetSceneItemEnabled")+h.fake.called("RemoveSceneItem")+h.fake.called("SetInputSettings") != 0 {
		t.Fatal("perubahan tetap terkirim ke OBS")
	}
	// Scene yang tidak tayang boleh.
	mustOK(t, s, "set_source_visible", map[string]any{"scene": "Starting Soon", "source": "Saweria Mediashare", "visible": false})
	// Dengan konfirmasi boleh.
	mustOK(t, s, "set_source_visible", map[string]any{"scene": "Live", "source": "Kamera", "visible": false, "confirm_live": true})
	// Pindah scene dan volume tetap boleh.
	mustOK(t, s, "switch_scene", map[string]any{"scene": "BRB"})
	mustOK(t, s, "set_volume", map[string]any{"source": "Mic/Aux", "db": -6})
}

// ---------------- US-23-27: file & screenshot ----------------

var pngBytes = []byte("\x89PNG\r\n\x1a\nfake")

func TestUploadBase64AndAttach(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	b64 := base64.StdEncoding.EncodeToString(pngBytes)

	mustErr(t, s, "upload_file", map[string]any{"content_base64": b64}, "filename wajib")
	mustErr(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": "x.exe"}, "tidak didukung")
	mustErr(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": "../x.png"}, "tidak valid")
	mustErr(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": ".x.png"}, "titik")
	mustErr(t, s, "upload_file", map[string]any{"content_base64": b64, "url": "https://x/y.png", "filename": "a.png"}, "tepat satu")

	txt := mustOK(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": "bg.png", "scene": "BRB", "source_name": "Background BRB"})
	want := filepath.Join(h.cfg.AssetDir, "bg.png")
	if !strings.Contains(txt, want) || !strings.Contains(txt, "dibuat") {
		t.Fatal(txt)
	}
	if b, _ := os.ReadFile(want); !bytes.Equal(b, pngBytes) {
		t.Fatal("isi file salah")
	}
	h.fake.mu.Lock()
	in := h.fake.inputs["Background BRB"]
	if in == nil || in.kind != "image_source" || in.settings["file"] != want {
		t.Fatalf("source tidak dibuat dengan benar: %+v", in)
	}
	h.fake.mu.Unlock()

	// Nama sama tanpa overwrite: diberi akhiran angka, lalu source yang ada diganti filenya.
	txt = mustOK(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": "bg.png", "scene": "BRB", "source_name": "Background BRB"})
	want2 := filepath.Join(h.cfg.AssetDir, "bg-1.png")
	if !strings.Contains(txt, want2) || !strings.Contains(txt, "diganti") {
		t.Fatal(txt)
	}
	mustOK(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": "bg.png", "overwrite": true})
	if _, err := os.Stat(filepath.Join(h.cfg.AssetDir, "bg-2.png")); err == nil {
		t.Fatal("overwrite membuat file baru")
	}
	// File video ke source gambar ditolak.
	mustErr(t, s, "upload_file", map[string]any{"content_base64": b64, "filename": "v.mp4", "scene": "BRB", "source_name": "Background BRB"}, "tidak bisa diisi file media")

	// Upload dari path lokal.
	src := filepath.Join(t.TempDir(), "intro.mp4")
	os.WriteFile(src, []byte("mp4"), 0o644)
	mustOK(t, s, "upload_file", map[string]any{"path": src, "scene": "Starting Soon", "source_name": "Intro"})
	h.fake.mu.Lock()
	if in := h.fake.inputs["Intro"]; in.kind != "ffmpeg_source" || in.settings["local_file"] != filepath.Join(h.cfg.AssetDir, "intro.mp4") {
		t.Fatalf("intro = %+v", in)
	}
	h.fake.mu.Unlock()

	// Tidak ada file sementara tertinggal.
	ents, _ := os.ReadDir(h.cfg.AssetDir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("file sementara tertinggal: %s", e.Name())
		}
	}

	// list_assets & delete_asset.
	txt = mustOK(t, s, "list_assets", nil)
	if !strings.Contains(txt, `"Background BRB"`) || !strings.Contains(txt, "intro.mp4") {
		t.Fatalf("list_assets = %s", txt)
	}
	mustErr(t, s, "delete_asset", map[string]any{"name": "bg-1.png"}, "masih dipakai", "Background BRB")
	mustOK(t, s, "delete_asset", map[string]any{"name": "bg.png"})
	mustErr(t, s, "delete_asset", map[string]any{"name": "../data/tokens.json"}, "tidak valid")
	mustErr(t, s, "delete_asset", map[string]any{"name": "tidak-ada.png"}, "tidak ada")
}

func TestUploadLiveGuardBeforeCopy(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	h.fake.mu.Lock()
	h.fake.streaming = true
	h.fake.mu.Unlock()
	mustErr(t, s, "upload_file", map[string]any{"content_base64": base64.StdEncoding.EncodeToString(pngBytes), "filename": "a.png", "scene": "Live", "source_name": "Saweria Mediashare"}, "sedang streaming")
	if _, err := os.Stat(filepath.Join(h.cfg.AssetDir, "a.png")); err == nil {
		t.Fatal("file tetap disalin walau ditolak")
	}
}

func TestDownload(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/logo.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
		case "/palsu.png":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>"))
		case "/besar.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(bytes.Repeat([]byte("x"), 2<<20)) // 2 MB > batas 1 MB
		default:
			http.NotFound(w, r)
		}
	}))
	defer files.Close()

	// Default: alamat lokal ditolak (SSRF).
	mustErr(t, s, "upload_file", map[string]any{"url": files.URL + "/logo.png"}, "jaringan privat")
	mustErr(t, s, "upload_file", map[string]any{"url": "file:///etc/passwd"}, "http://")

	h.b.download = safeHTTPClient(true)
	txt := mustOK(t, s, "upload_file", map[string]any{"url": files.URL + "/logo.png"})
	if !strings.Contains(txt, "logo.png") {
		t.Fatal(txt)
	}
	mustErr(t, s, "upload_file", map[string]any{"url": files.URL + "/palsu.png"}, "tidak cocok")
	mustErr(t, s, "upload_file", map[string]any{"url": files.URL + "/besar.mp4"}, "batas 1 MB")
	mustErr(t, s, "upload_file", map[string]any{"url": files.URL + "/hilang.png"}, "404")
	ents, _ := os.ReadDir(h.cfg.AssetDir)
	if len(ents) != 1 {
		t.Fatalf("file setengah jadi tertinggal: %v", ents)
	}
}

func TestIPBlocked(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.24", "172.16.0.1", "100.101.102.103", "169.254.1.1", "::1", "fd00::1", "0.0.0.0"} {
		if !ipBlocked(parseIP(ip)) {
			t.Errorf("%s seharusnya diblokir", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "104.16.0.1", "2606:4700::1"} {
		if ipBlocked(parseIP(ip)) {
			t.Errorf("%s seharusnya boleh", ip)
		}
	}
}

func TestScreenshot(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	ctx := context.Background()
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "screenshot", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	var img *mcp.ImageContent
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			img = ic
		}
	}
	if img == nil || string(img.Data) != "JPEG:Live" || img.MIMEType != "image/jpeg" {
		t.Fatalf("gambar = %+v", img)
	}
	mustErr(t, s, "screenshot", map[string]any{"source": "BRBB"}, `"BRB"`)
}

// ---------------- US-29/30, log ----------------

func TestRawRequestAndErrors(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	if txt := mustOK(t, s, "obs_request", map[string]any{"request_type": "GetHotkeyList"}); !strings.Contains(txt, "StartStreaming") {
		t.Fatal(txt)
	}
	mustErr(t, s, "obs_request", map[string]any{"request_type": "StopStream"}, "confirm: true")
	if h.fake.called("StopStream") != 0 {
		t.Fatal("StopStream terkirim tanpa konfirmasi")
	}
	mustOK(t, s, "obs_request", map[string]any{"request_type": "StopStream", "confirm": true})
	mustErr(t, s, "obs_request", map[string]any{"request_type": "Ngawur"}, "tidak dikenal OBS", "kode OBS 204")

	ro := h.session(h.read)
	mustErr(t, ro, "obs_request", map[string]any{"request_type": "GetHotkeyList"}, "read")
}

func TestActivityLog(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.full)
	mustOK(t, s, "upload_file", map[string]any{"content_base64": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 3000)), "filename": "a.png"})
	mustErr(t, s, "create_scene", map[string]any{"name": ""})
	acts := h.store.RecentActivity("Claude PC", 10)
	if len(acts) < 2 {
		t.Fatalf("log = %+v", acts)
	}
	if acts[0].Tool != "create_scene" || acts[0].OK || acts[1].Tool != "upload_file" || !acts[1].OK {
		t.Fatalf("urutan/isi log salah: %+v", acts[:2])
	}
	if !strings.Contains(acts[1].Args, "<4000 karakter>") {
		t.Fatalf("isi file ikut tercatat: %s", acts[1].Args)
	}
	raw, _ := os.ReadFile(filepath.Join(h.cfg.DataDir, "activity.jsonl"))
	if bytes.Contains(raw, []byte(h.full)) || bytes.Contains(raw, []byte("rahasia-obs")) {
		t.Fatal("rahasia tercatat di log")
	}

	// Entri lebih dari 30 hari dibuang.
	h.store.Log(Activity{Time: time.Now().Add(-31 * 24 * time.Hour), Token: "lama", Tool: "x", OK: true})
	h.store.PruneLog(time.Now())
	if len(h.store.RecentActivity("lama", 10)) != 0 {
		t.Fatal("log lama tidak dibuang")
	}
	if len(h.store.RecentActivity("Claude PC", 10)) < 2 {
		t.Fatal("log baru ikut terbuang")
	}
}

func TestFriendlyError(t *testing.T) {
	msg := FriendlyError(&OBSError{RequestType: "GetInputSettings", Code: 600, Comment: "No source"})
	if !strings.Contains(msg, "Scene atau source tidak ditemukan") || !strings.Contains(msg, "kode OBS 600") {
		t.Fatal(msg)
	}
	if got := similar("starting son", []string{"Starting Soon", "Live", "BRB"}, 3); len(got) == 0 || got[0] != "Starting Soon" {
		t.Fatal(got)
	}
	if c, err := parseColor("#112233"); err != nil || c != 0xff332211 {
		t.Fatalf("%x %v", c, err)
	}
	if _, err := parseColor("merah"); err == nil {
		t.Fatal("warna salah diterima")
	}
}

// ---------------- Dashboard ----------------

func dashReq(h *harness, method, path, remote, host string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	r.RemoteAddr = remote
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	NewWebForTest(h).ServeHTTP(w, r)
	return w
}

var webCache = map[*harness]http.Handler{}

func NewWebForTest(h *harness) http.Handler {
	if hd, ok := webCache[h]; ok {
		return hd
	}
	hd := NewWeb(h.b, NewMCPServer(h.b)).Handler()
	webCache[h] = hd
	return hd
}

func TestDashboardAccess(t *testing.T) {
	h := newHarness(t)
	local, remote := "127.0.0.1:5000", "100.70.1.2:5000"
	csrf := map[string]string{"X-OBS-Bridge": "1", "Content-Type": "application/json"}

	if w := dashReq(h, "GET", "/", local, "localhost:8765", nil, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "OBS Bridge") {
		t.Fatalf("dashboard lokal: %d", w.Code)
	}
	// DNS rebinding: host asing ditolak.
	if w := dashReq(h, "GET", "/api/tokens", local, "evil.example:8765", nil, nil); w.Code != 403 {
		t.Fatalf("host asing: %d", w.Code)
	}
	// CSRF: aksi tanpa header khusus ditolak.
	if w := dashReq(h, "POST", "/api/tokens", local, "localhost:8765", strings.NewReader(`{"name":"x"}`), nil); w.Code != 403 {
		t.Fatalf("tanpa header CSRF: %d", w.Code)
	}
	if w := dashReq(h, "POST", "/api/tokens", local, "localhost:8765", strings.NewReader(`{"name":"x"}`), map[string]string{"X-OBS-Bridge": "1", "Origin": "http://evil.example"}); w.Code != 403 {
		t.Fatalf("origin asing: %d", w.Code)
	}
	// Buat token dari dashboard: perintah claude mcp add ikut dikembalikan.
	w := dashReq(h, "POST", "/api/tokens", local, "localhost:8765", strings.NewReader(`{"name":"Claude laptop","scope":"read"}`), csrf)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "claude mcp add --transport http obs http://localhost:8765/mcp") {
		t.Fatalf("buat token: %d %s", w.Code, w.Body)
	}

	// Dari luar tanpa password admin: ditolak.
	h.cfg.Listen = append(h.cfg.Listen, "100.64.0.5:8765")
	webCache = map[*harness]http.Handler{}
	if w := dashReq(h, "GET", "/api/status", remote, "100.64.0.5:8765", nil, nil); w.Code != 403 || !strings.Contains(w.Body.String(), "admin-password") {
		t.Fatalf("remote tanpa admin: %d %s", w.Code, w.Body)
	}
	h.store.SetAdminPassword("kuncirahasia")
	if w := dashReq(h, "GET", "/", remote, "100.64.0.5:8765", nil, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("remote tanpa login harus diarahkan ke /login: %d", w.Code)
	}
	if w := dashReq(h, "POST", "/api/login", remote, "100.64.0.5:8765", strings.NewReader(`{"password":"salah"}`), csrf); w.Code != 401 {
		t.Fatalf("password salah: %d", w.Code)
	}
	w = dashReq(h, "POST", "/api/login", remote, "100.64.0.5:8765", strings.NewReader(`{"password":"kuncirahasia"}`), csrf)
	if w.Code != 200 {
		t.Fatalf("login: %d", w.Code)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("cookie sesi tidak aman")
	}
	r := httptest.NewRequest("GET", "/api/status", nil)
	r.RemoteAddr, r.Host = remote, "100.64.0.5:8765"
	r.AddCookie(cookie)
	rec := httptest.NewRecorder()
	NewWebForTest(h).ServeHTTP(rec, r)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"program_scene":"Live"`) {
		t.Fatalf("status setelah login: %d %s", rec.Code, rec.Body)
	}
}

func TestDashboardAPI(t *testing.T) {
	h := newHarness(t)
	local, host := "127.0.0.1:5000", "localhost:8765"
	csrf := map[string]string{"X-OBS-Bridge": "1", "Content-Type": "application/json"}

	if w := dashReq(h, "GET", "/api/scenes", local, host, nil, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"is_program":true`) {
		t.Fatalf("scenes: %d %s", w.Code, w.Body)
	}
	if w := dashReq(h, "GET", "/api/scenes/Live/sources", local, host, nil, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Kamera") {
		t.Fatalf("sources: %d", w.Code)
	}
	if w := dashReq(h, "GET", "/api/screenshot?source=BRB", local, host, nil, nil); w.Code != 200 || w.Body.String() != "JPEG:BRB" {
		t.Fatalf("screenshot: %d", w.Code)
	}
	if w := dashReq(h, "POST", "/api/scenes/switch", local, host, strings.NewReader(`{"scene":"BRB","target":"program"}`), csrf); w.Code != 200 || h.fake.program != "BRB" {
		t.Fatalf("switch: %d %s", w.Code, w.Body)
	}
	if w := dashReq(h, "POST", "/api/sources/visible", local, host, strings.NewReader(`{"scene":"Live","source":"Kamera","visible":false}`), csrf); w.Code != 200 {
		t.Fatalf("visible: %d", w.Code)
	}

	// Upload multipart.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "poster.png")
	fw.Write(pngBytes)
	mw.Close()
	w := dashReq(h, "POST", "/api/assets", local, host, &buf, map[string]string{"X-OBS-Bridge": "1", "Content-Type": mw.FormDataContentType()})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "poster.png") {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := dashReq(h, "GET", "/api/assets", local, host, nil, nil); !strings.Contains(w.Body.String(), "poster.png") {
		t.Fatal("aset tidak terdaftar")
	}
	if w := dashReq(h, "GET", "/api/assets/poster.png/file", local, host, nil, nil); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), pngBytes) {
		t.Fatalf("file: %d", w.Code)
	}
	if w := dashReq(h, "GET", "/api/assets/..%2Fdata%2Ftokens.json/file", local, host, nil, nil); w.Code == 200 {
		t.Fatal("path traversal lolos")
	}
	if w := dashReq(h, "DELETE", "/api/assets/poster.png", local, host, nil, map[string]string{"X-OBS-Bridge": "1"}); w.Code != 200 {
		t.Fatalf("hapus: %d %s", w.Code, w.Body)
	}

	// Log aktivitas dashboard tercatat.
	w = dashReq(h, "GET", "/api/activity?token=dashboard", local, host, nil, nil)
	if !strings.Contains(w.Body.String(), "switch_scene") || !strings.Contains(w.Body.String(), "upload_file") {
		t.Fatalf("activity: %s", w.Body)
	}
}
