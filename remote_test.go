package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func init() {
	// Tes tidak boleh memanggil tailscale sungguhan.
	defaultTSRunner = func(context.Context, ...string) ([]byte, error) {
		return nil, errors.New("tailscale tidak tersedia di tes")
	}
}

const fakeTSStatus = `{"BackendState":"Running",
 "Self":{"HostName":"obs-pc","DNSName":"obs-pc.tailnet-contoh.ts.net.","TailscaleIPs":["100.64.0.10","fd7a:115c:a1e0::a"]},
 "Peer":{"nodekey:1":{"HostName":"Laptop","DNSName":"laptop-ku.tailnet-contoh.ts.net.","TailscaleIPs":["100.80.1.2"]}},
 "CertDomains":["obs-pc.tailnet-contoh.ts.net"]}`

const tsHost = "obs-pc.tailnet-contoh.ts.net"

// fakeTS meniru perintah tailscale yang dipakai bridge.
type fakeTS struct {
	mu       sync.Mutex
	status   string
	serve    bool
	funnel   bool
	calls    []string
	denyEdit bool
}

func (f *fakeTS) run(_ context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := strings.Join(args, " ")
	f.calls = append(f.calls, cmd)
	switch {
	case cmd == "status --json":
		return []byte(f.status), nil
	case cmd == "serve status --json":
		if !f.serve {
			return []byte("{}"), nil
		}
		return []byte(fmt.Sprintf(`{"TCP":{"443":{"HTTPS":true}},"Web":{"%s:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8765"}}}},"AllowFunnel":{"%s:443":%t}}`, tsHost, tsHost, f.funnel)), nil
	}
	if f.denyEdit {
		return nil, errors.New("exit status 1: Access denied: serve config denied")
	}
	switch {
	case strings.HasPrefix(cmd, "serve --bg --https=443 http://127.0.0.1:"):
		f.serve = true
	case strings.HasPrefix(cmd, "funnel --bg --https=443 http://127.0.0.1:"):
		f.serve, f.funnel = true, true
	case cmd == "funnel --https=443 off":
		f.funnel = false
	case cmd == "serve --https=443 off", cmd == "serve reset":
		f.serve, f.funnel = false, false
	default:
		return nil, fmt.Errorf("perintah tidak dikenal: %s", cmd)
	}
	return nil, nil
}

func (f *fakeTS) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// remoteWeb membuat Web dengan Tailscale palsu dan server HTTP-nya.
func remoteWeb(t *testing.T, h *harness) (*Web, *fakeTS, *httptest.Server) {
	t.Helper()
	f := &fakeTS{status: fakeTSStatus}
	w := NewWeb(h.b, NewMCPServer(h.b))
	w.ts = NewTailscale(f.run)
	srv := httptest.NewServer(w.Handler())
	t.Cleanup(srv.Close)
	return w, f, srv
}

func req(hd http.Handler, method, path, remote, host string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(hdr["body"]))
	r.RemoteAddr, r.Host = remote, host
	for k, v := range hdr {
		if k != "body" {
			r.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	hd.ServeHTTP(rec, r)
	return rec
}

var (
	serveHdr  = map[string]string{"X-Forwarded-For": "100.80.1.2", "X-Forwarded-Proto": "https", "X-Forwarded-Host": tsHost, "Tailscale-User-Login": "streamer@github", "Tailscale-User-Name": "Streamer", "Host": tsHost}
	funnelHdr = map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Forwarded-Proto": "https", "X-Forwarded-Host": tsHost, "Tailscale-Funnel-Request": "?1", "Host": tsHost}
)

func with(base map[string]string, kv ...string) map[string]string {
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// ---------------- US-33: asal permintaan ----------------

func TestRequestOrigin(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		hdr    map[string]string
		kind   string
		ip     string
		via    string
	}{
		{"lokal biasa", "127.0.0.1:5000", nil, OriginLocal, "127.0.0.1", ""},
		{"lokal IPv6", "[::1]:5000", nil, OriginLocal, "::1", ""},
		{"lewat Serve", "127.0.0.1:5000", serveHdr, OriginTailscale, "100.80.1.2", "serve"},
		{"lewat Funnel", "127.0.0.1:5000", funnelHdr, OriginInternet, "203.0.113.9", "funnel"},
		{"funnel walau ada login palsu", "127.0.0.1:5000", with(funnelHdr, "Tailscale-User-Login", "x@y"), OriginInternet, "203.0.113.9", "funnel"},
		{"proxy tanpa tanda Tailscale", "127.0.0.1:5000", map[string]string{"X-Forwarded-For": "198.51.100.7, 10.0.0.1"}, OriginInternet, "198.51.100.7", "proxy"},
		{"header Forwarded saja", "127.0.0.1:5000", map[string]string{"Forwarded": `for="[2001:db8::1]:4711";proto=https`}, OriginInternet, "2001:db8::1", "proxy"},
		{"X-Forwarded-Proto saja", "127.0.0.1:5000", map[string]string{"X-Forwarded-Proto": "https"}, OriginInternet, "", "proxy"},
		{"langsung dari IP Tailscale", "100.80.1.2:6000", nil, OriginTailscale, "100.80.1.2", ""},
		{"langsung dari IPv6 Tailscale", "[fd7a:115c:a1e0::5]:6000", nil, OriginTailscale, "fd7a:115c:a1e0::5", ""},
		{"header palsu dari IP Tailscale diabaikan", "100.80.1.2:6000", with(serveHdr, "X-Forwarded-For", "127.0.0.1"), OriginTailscale, "100.80.1.2", ""},
		{"header palsu dari internet diabaikan", "203.0.113.50:6000", with(serveHdr, "X-Forwarded-For", "127.0.0.1"), OriginInternet, "203.0.113.50", ""},
		{"jaringan rumah", "192.168.1.20:6000", nil, OriginLAN, "192.168.1.20", ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		o := requestOrigin(r)
		if o.Kind != c.kind || o.IP != c.ip || o.Via != c.via {
			t.Errorf("%s: dapat %+v, ingin kind=%s ip=%s via=%s", c.name, o, c.kind, c.ip, c.via)
		}
		if (c.kind == OriginLocal) != isLocalRequest(r) {
			t.Errorf("%s: isLocalRequest salah", c.name)
		}
	}
}

func TestDashboardViaServeNeedsLogin(t *testing.T) {
	h := newHarness(t)
	_, _, srv := remoteWeb(t, h)
	hd := srv.Config.Handler
	lo := "127.0.0.1:40000"

	// Tanpa password admin: ditolak (bukan dianggap lokal).
	if w := req(hd, "GET", "/api/tokens", lo, tsHost, serveHdr); w.Code != 403 || !strings.Contains(w.Body.String(), "admin-password") {
		t.Fatalf("lewat Serve tanpa admin: %d %s", w.Code, w.Body)
	}
	h.store.SetAdminPassword("kuncirahasia")
	if w := req(hd, "GET", "/", lo, tsHost, serveHdr); w.Code != http.StatusSeeOther {
		t.Fatalf("dashboard lewat Serve harus diarahkan ke login: %d", w.Code)
	}
	if w := req(hd, "GET", "/api/status", lo, tsHost, serveHdr); w.Code != 401 {
		t.Fatalf("API lewat Serve tanpa login: %d", w.Code)
	}
	// Host lain tetap ditolak walau lewat proxy.
	if w := req(hd, "GET", "/login", lo, "evil.example", serveHdr); w.Code != 403 {
		t.Fatalf("host asing: %d", w.Code)
	}
	if w := req(hd, "GET", "/login", lo, "lain.tailnet-contoh.ts.net", serveHdr); w.Code != 403 {
		t.Fatalf("nama ts.net lain: %d", w.Code)
	}
	// Remote off hanya dari PC ini.
	if w := req(hd, "POST", "/api/remote/off", lo, tsHost, with(serveHdr, "X-OBS-Bridge", "1")); w.Code == 200 {
		t.Fatalf("remote off lewat Serve seharusnya ditolak: %d", w.Code)
	}

	// Login lewat Serve, lalu status menampilkan asal dan alamat https.
	csrf := with(serveHdr, "X-OBS-Bridge", "1", "Content-Type", "application/json", "body", `{"password":"kuncirahasia"}`)
	w := req(hd, "POST", "/api/login", lo, tsHost, csrf)
	if w.Code != 200 {
		t.Fatalf("login lewat Serve: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest("GET", "/api/status", nil)
	r.RemoteAddr, r.Host = lo, tsHost
	for k, v := range serveHdr {
		r.Header.Set(k, v)
	}
	r.AddCookie(w.Result().Cookies()[0])
	rec := httptest.NewRecorder()
	hd.ServeHTTP(rec, r)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"local":false`) || !strings.Contains(body, `"who":"laptop-ku"`) || !strings.Contains(body, `"mcp_url":"https://`+tsHost+`/mcp"`) {
		t.Fatalf("status lewat Serve: %d %s", rec.Code, body)
	}
}

func TestLoginRateLimitPerRealIP(t *testing.T) {
	h := newHarness(t)
	_, _, srv := remoteWeb(t, h)
	hd := srv.Config.Handler
	h.store.SetAdminPassword("kuncirahasia")
	bad := func(ip string) int {
		return req(hd, "POST", "/api/login", "127.0.0.1:40000", tsHost, with(serveHdr, "X-Forwarded-For", ip, "body", `{"password":"salah"}`)).Code
	}
	for i := 0; i < 10; i++ {
		bad("100.80.1.2")
	}
	if c := bad("100.80.1.2"); c != http.StatusTooManyRequests {
		t.Fatalf("penyerang harus diblokir: %d", c)
	}
	if c := bad("100.80.1.3"); c != http.StatusUnauthorized {
		t.Fatalf("pengguna lain ikut terkunci: %d", c)
	}
}

// ---------------- US-34: Funnel ----------------

func TestFunnelBlocksDashboard(t *testing.T) {
	h := newHarness(t)
	_, _, srv := remoteWeb(t, h)
	hd := srv.Config.Handler
	h.store.SetAdminPassword("kuncirahasia-panjang")
	for _, p := range []string{"/", "/login", "/api/status", "/api/tokens"} {
		if w := req(hd, "GET", p, "127.0.0.1:40000", tsHost, funnelHdr); w.Code != 403 || !strings.Contains(w.Body.String(), "public_dashboard") {
			t.Fatalf("%s lewat Funnel: %d %s", p, w.Code, w.Body)
		}
	}
	// /mcp tetap terbuka (dan wajib token).
	if w := req(hd, "POST", "/mcp", "127.0.0.1:40000", tsHost, funnelHdr); w.Code != 401 {
		t.Fatalf("/mcp lewat Funnel: %d", w.Code)
	}
	// Dengan public_dashboard: tetap wajib login.
	h.cfg.PublicDashboard = true
	if w := req(hd, "GET", "/", "127.0.0.1:40000", tsHost, funnelHdr); w.Code != http.StatusSeeOther {
		t.Fatalf("public_dashboard tanpa login: %d", w.Code)
	}
	if w := req(hd, "GET", "/api/status", "127.0.0.1:40000", tsHost, funnelHdr); w.Code != 401 {
		t.Fatalf("public_dashboard API tanpa login: %d", w.Code)
	}
}

type hdrRT struct {
	tok string
	hdr map[string]string
}

func (r hdrRT) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if r.tok != "" {
		req.Header.Set("Authorization", "Bearer "+r.tok)
	}
	for k, v := range r.hdr {
		if k == "Host" {
			req.Host = v // Tailscale Serve/Funnel meneruskan Host asli (nama ts.net)
			continue
		}
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func connectVia(srv *httptest.Server, tok string, hdr map[string]string) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: hdrRT{tok, hdr}}, MaxRetries: -1}, nil)
}

func TestFunnelTokenNeedsInternetPermission(t *testing.T) {
	h := newHarness(t)
	_, _, srv := remoteWeb(t, h)

	if _, err := connectVia(srv, h.full, funnelHdr); err == nil {
		t.Fatal("token tanpa izin internet diterima lewat Funnel")
	}
	// Token yang sama boleh lewat Serve (Tailscale).
	s, err := connectVia(srv, h.full, serveHdr)
	if err != nil {
		t.Fatalf("token lewat Serve ditolak: %v", err)
	}
	mustOK(t, s, "list_scenes", nil)
	s.Close()

	_, inet, _ := h.store.CreateToken("Agent cloud", ScopeRead, true)
	s, err = connectVia(srv, inet, funnelHdr)
	if err != nil {
		t.Fatalf("token berizin internet ditolak: %v", err)
	}
	defer s.Close()
	mustOK(t, s, "list_scenes", nil)

	// Log mencatat asal: Tailscale (nama perangkat) dan internet (IP).
	var sawTS, sawNet, sawDenied bool
	for _, a := range h.store.RecentActivity("", 50) {
		if a.Origin == nil {
			continue
		}
		switch {
		case a.Token == "Claude PC" && a.Tool == "list_scenes" && a.Origin.Kind == OriginTailscale && a.Origin.Who == "laptop-ku" && a.Origin.IP == "100.80.1.2":
			sawTS = true
		case a.Token == "Agent cloud" && a.Origin.Kind == OriginInternet && a.Origin.IP == "203.0.113.9" && a.Origin.Via == "funnel":
			sawNet = true
		case a.Token == "Claude PC" && !a.OK && a.Origin.Kind == OriginInternet:
			sawDenied = true
		}
	}
	if !sawTS || !sawNet || !sawDenied {
		t.Fatalf("asal tidak tercatat lengkap: ts=%v net=%v ditolak=%v %+v", sawTS, sawNet, sawDenied, h.store.RecentActivity("", 10))
	}
}

// ---------------- US-35: blokir token salah ----------------

func TestMCPBearerFailureBlocking(t *testing.T) {
	h := newHarness(t)
	_, _, srv := remoteWeb(t, h)
	post := func(tok string, hdr map[string]string) int {
		r, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; i < 10; i++ {
		if c := post("obsb_salah", funnelHdr); c != 401 {
			t.Fatalf("percobaan %d: %d", i, c)
		}
	}
	if c := post("obsb_salah", funnelHdr); c != http.StatusTooManyRequests {
		t.Fatalf("setelah 10 token salah: %d", c)
	}
	if c := post(h.full, funnelHdr); c != http.StatusTooManyRequests {
		t.Fatalf("alamat yang diblokir masih bisa masuk dengan token benar: %d", c)
	}
	// Alamat lain dan PC ini tidak ikut terblokir.
	s, err := connectVia(srv, h.full, serveHdr)
	if err != nil {
		t.Fatalf("alamat Tailscale ikut terblokir: %v", err)
	}
	s.Close()
	for i := 0; i < 12; i++ {
		post("obsb_salah", nil)
	}
	s, err = connectVia(srv, h.full, nil)
	if err != nil {
		t.Fatalf("PC ini terblokir: %v", err)
	}
	s.Close()
}

func TestFailLimiterWindow(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	l := newFailLimiter(10, 5*time.Minute, 15*time.Minute)
	l.now = func() time.Time { return now }
	// 9 kegagalan, lalu jeda lebih dari 5 menit: belum diblokir.
	for i := 0; i < 9; i++ {
		l.Fail("a")
	}
	now = now.Add(6 * time.Minute)
	l.Fail("a")
	if l.Blocked("a") != 0 {
		t.Fatal("kegagalan lama ikut dihitung")
	}
	for i := 0; i < 9; i++ {
		l.Fail("a")
	}
	if d := l.Blocked("a"); d != 15*time.Minute {
		t.Fatalf("blokir = %v", d)
	}
	now = now.Add(15*time.Minute + time.Second)
	if l.Blocked("a") != 0 {
		t.Fatal("blokir tidak berakhir setelah 15 menit")
	}
}

// ---------------- US-31: listen & host ----------------

type fakeListener struct{ addr string }

func (f *fakeListener) Accept() (net.Conn, error) { select {} }
func (f *fakeListener) Close() error              { return nil }
func (f *fakeListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestStartListenersTolerateFailure(t *testing.T) {
	var mu sync.Mutex
	tsUp := false
	listen := func(_, addr string) (net.Listener, error) {
		mu.Lock()
		defer mu.Unlock()
		if addr == "100.64.0.10:8765" && !tsUp {
			return nil, errors.New("cannot assign requested address")
		}
		return &fakeListener{addr}, nil
	}
	served := make(chan string, 4)
	failed := map[string]bool{}
	var fmu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := startListeners(ctx, []string{"127.0.0.1:8765", "100.64.0.10:8765"}, listen,
		func(addr string, _ net.Listener) { served <- addr },
		func(addr string, _ error) { fmu.Lock(); failed[addr] = true; fmu.Unlock() }, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("satu alamat gagal tidak boleh menghentikan bridge: %v", err)
	}
	if a := <-served; a != "127.0.0.1:8765" {
		t.Fatal(a)
	}
	fmu.Lock()
	if !failed["100.64.0.10:8765"] {
		t.Fatal("kegagalan tidak dicatat")
	}
	fmu.Unlock()
	mu.Lock()
	tsUp = true
	mu.Unlock()
	select {
	case a := <-served:
		if a != "100.64.0.10:8765" {
			t.Fatal(a)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("alamat Tailscale tidak dicoba lagi")
	}

	// Semua gagal: error.
	bad := func(_, addr string) (net.Listener, error) { return nil, errors.New("gagal") }
	if err := startListeners(ctx, []string{"127.0.0.1:1"}, bad, func(string, net.Listener) {}, func(string, error) {}, time.Hour); err == nil {
		t.Fatal("tanpa alamat yang terbuka seharusnya error")
	}
}

func TestAutoAllowedTailscaleHosts(t *testing.T) {
	h := newHarness(t)
	w, f, _ := remoteWeb(t, h)
	for _, host := range []string{tsHost, tsHost + ":443", "obs-pc:8765", "100.64.0.10:8765", "[fd7a:115c:a1e0::a]:8765", "localhost:8765"} {
		if !w.allowedHost(host) {
			t.Errorf("%s seharusnya diterima", host)
		}
	}
	for _, host := range []string{"evil.example", "lain.tailnet-contoh.ts.net", "100.80.1.2:8765"} {
		if w.allowedHost(host) {
			t.Errorf("%s seharusnya ditolak", host)
		}
	}
	// Di-cache: tailscale status tidak dipanggil untuk tiap permintaan.
	n := 0
	for _, c := range f.commands() {
		if c == "status --json" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("tailscale status dipanggil %d kali", n)
	}

	// Tailscale tidak ada: bridge tetap jalan, hanya localhost.
	w2 := NewWeb(h.b, NewMCPServer(h.b))
	if w2.allowedHost(tsHost) || !w2.allowedHost("localhost:8765") {
		t.Fatal("tanpa Tailscale hanya localhost yang diterima")
	}
}

func TestStatusShowsTailscaleAddresses(t *testing.T) {
	h := newHarness(t)
	h.cfg.Listen = []string{"127.0.0.1:8765", "100.64.0.10:8765"}
	w, f, _ := remoteWeb(t, h)
	w.SetListenResult("127.0.0.1:8765", nil)
	w.SetListenResult("100.64.0.10:8765", nil)
	hd := w.Handler()
	body := req(hd, "GET", "/api/status", "127.0.0.1:5000", "localhost:8765", nil).Body.String()
	for _, want := range []string{`"mode":"tailscale"`, "http://" + tsHost + ":8765/mcp", "http://100.64.0.10:8765/mcp", "claude mcp add --transport http obs http://" + tsHost + ":8765/mcp", `"public":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("status tidak berisi %q:\n%s", want, body)
		}
	}
	// IP Tailscale gagal dibuka: tidak ditawarkan.
	w.SetListenResult("100.64.0.10:8765", errors.New("cannot assign requested address"))
	body = req(hd, "GET", "/api/status", "127.0.0.1:5000", "localhost:8765", nil).Body.String()
	if !strings.Contains(body, `"mode":"lokal"`) || !strings.Contains(body, "cannot assign") {
		t.Fatalf("status setelah gagal listen:\n%s", body)
	}

	// Funnel aktif: mode funnel, public true.
	f.mu.Lock()
	f.serve, f.funnel = true, true
	f.mu.Unlock()
	w.ts.invalidate()
	body = req(hd, "GET", "/api/status", "127.0.0.1:5000", "localhost:8765", nil).Body.String()
	if !strings.Contains(body, `"mode":"funnel"`) || !strings.Contains(body, `"public":true`) || !strings.Contains(body, "https://"+tsHost+"/mcp") {
		t.Fatalf("status funnel:\n%s", body)
	}

	// Tombol "Matikan akses luar": hanya dari PC ini, mematikan Serve dan Funnel.
	if c := req(hd, "POST", "/api/remote/off", "127.0.0.1:5000", "localhost:8765", nil).Code; c != 403 {
		t.Fatalf("tanpa header CSRF: %d", c)
	}
	rec := req(hd, "POST", "/api/remote/off", "127.0.0.1:5000", "localhost:8765", map[string]string{"X-OBS-Bridge": "1"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"public":false`) {
		t.Fatalf("remote off: %d %s", rec.Code, rec.Body)
	}
	if f.serve || f.funnel {
		t.Fatal("Serve/Funnel masih aktif")
	}
}

// ---------------- US-32: perintah tailscale ----------------

func TestTailscaleServeFunnelOff(t *testing.T) {
	f := &fakeTS{status: fakeTSStatus}
	ts := NewTailscale(f.run)
	ctx := context.Background()
	if _, err := ts.CheckReady(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ts.EnableServe(ctx, "8765"); err != nil {
		t.Fatal(err)
	}
	st, _ := ts.ServeState(ctx, "8765")
	if st.Mode != ModeServe || st.Public || st.ServeURL != "https://"+tsHost {
		t.Fatalf("%+v", st)
	}
	if err := ts.EnableFunnel(ctx, "8765"); err != nil {
		t.Fatal(err)
	}
	if st, _ := ts.ServeState(ctx, "8765"); st.Mode != ModeFunnel || !st.Public {
		t.Fatalf("%+v", st)
	}
	// Serve lagi dari Funnel: Funnel dimatikan.
	if err := ts.EnableServe(ctx, "8765"); err != nil {
		t.Fatal(err)
	}
	if st, _ := ts.ServeState(ctx, "8765"); st.Mode != ModeServe {
		t.Fatalf("%+v", st)
	}
	ts.EnableFunnel(ctx, "8765")
	if err := ts.Off(ctx, "8765"); err != nil {
		t.Fatal(err)
	}
	if st, _ := ts.ServeState(ctx, "8765"); st.Mode != "" {
		t.Fatalf("masih aktif: %+v", st)
	}
	if !slices.Contains(f.commands(), "funnel --https=443 off") || !slices.Contains(f.commands(), "serve --https=443 off") {
		t.Fatalf("perintah: %v", f.commands())
	}

	// Izin ditolak: pesan menyebut operator.
	f.denyEdit = true
	if err := ts.EnableServe(ctx, "8765"); err == nil || !strings.Contains(err.Error(), "sudo tailscale set --operator=$USER") {
		t.Fatalf("pesan izin: %v", err)
	}

	// Belum login / sertifikat belum aktif.
	f.status = `{"BackendState":"NeedsLogin","Self":{"DNSName":"","TailscaleIPs":[]}}`
	if _, err := ts.CheckReady(ctx); err == nil || !strings.Contains(err.Error(), "belum login") {
		t.Fatalf("belum login: %v", err)
	}
	f.status = strings.Replace(fakeTSStatus, `"CertDomains":["obs-pc.tailnet-contoh.ts.net"]`, `"CertDomains":null`, 1)
	if _, err := ts.CheckReady(ctx); err == nil || !strings.Contains(err.Error(), tsCertURL) {
		t.Fatalf("tanpa sertifikat: %v", err)
	}
}

func TestParseServeStateOtherTarget(t *testing.T) {
	st, err := parseServeState([]byte(`{"Web":{"x.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3000"}}}},"AllowFunnel":{"x.ts.net:443":true}}`), "8765")
	if err != nil || st.Mode != "" || st.Public || !st.ServeOther {
		t.Fatalf("%+v %v", st, err)
	}
	st, _ = parseServeState([]byte(`{"Web":{"x.ts.net:8443":{"Handlers":{"/":{"Proxy":"localhost:8765"}}}}}`), "8765")
	if st.Mode != ModeServe || st.ServeURL != "https://x.ts.net:8443" {
		t.Fatalf("%+v", st)
	}
}

func TestRemotePublicConfirmAndPassword(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OBS_BRIDGE_CONFIG", filepath.Join(dir, "config.toml"))
	t.Setenv("OBS_BRIDGE_DATA", filepath.Join(dir, "data"))
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = []string{"127.0.0.1:8765"}
	// Bridge tidak dicek lewat jaringan: arahkan ke port yang pasti tertutup.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	store, _ := OpenStore(cfg.DataDir)
	f := &fakeTS{status: fakeTSStatus}
	ts := NewTailscale(f.run)
	ctx := context.Background()
	var out bytes.Buffer

	if err := remotePublic(ctx, cfg, ts, strings.NewReader("ya\n"), &out); err == nil || !strings.Contains(err.Error(), "belum diatur") {
		t.Fatalf("tanpa password admin: %v", err)
	}
	store.SetAdminPassword("pendek123")
	if err := remotePublic(ctx, cfg, ts, strings.NewReader("ya\n"), &out); err == nil || !strings.Contains(err.Error(), "kurang dari 12") {
		t.Fatalf("password pendek: %v", err)
	}
	store.SetAdminPassword("password-yang-panjang")
	// Bridge dicek di alamat yang tertutup (anggap belum jalan).
	cfg.Listen = []string{closed}
	out.Reset()
	if err := remotePublic(ctx, cfg, ts, strings.NewReader("tidak\n"), &out); err != nil {
		t.Fatal(err)
	}
	if f.funnel || !strings.Contains(out.String(), "Dibatalkan") || !strings.Contains(out.String(), "SELURUH INTERNET") {
		t.Fatalf("tanpa ya Funnel tidak boleh nyala:\n%s", out.String())
	}
	out.Reset()
	if err := remotePublic(ctx, cfg, ts, strings.NewReader("ya\n"), &out); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(closed)
	if !slices.Contains(f.commands(), "funnel --bg --https=443 http://127.0.0.1:"+port) {
		t.Fatalf("funnel tidak dinyalakan: %v\n%s", f.commands(), out.String())
	}

	// Password lama tanpa catatan panjang: tidak dianggap cukup tanpa dicek.
	os.WriteFile(filepath.Join(cfg.DataDir, "admin.json"), []byte(`{"password_hash":"x"}`), 0o600)
	if _, known := store.AdminPasswordLong(); known {
		t.Fatal("panjang password lama seharusnya tidak diketahui")
	}
}

func TestSetListenPreservesConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	os.WriteFile(p, []byte(defaultConfig+"\n# catatan saya\n"), 0o600)
	if err := setListen(p, []string{"127.0.0.1:8765", "100.64.0.10:8765"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	var c Config
	if _, err := toml.Decode(string(b), &c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Listen, []string{"127.0.0.1:8765", "100.64.0.10:8765"}) || c.OBSURL != "ws://127.0.0.1:4455" {
		t.Fatalf("%+v", c)
	}
	if !strings.Contains(string(b), "# catatan saya") || !strings.Contains(string(b), `# listen = ["127.0.0.1:8765", "100.101.102.103:8765"]`) {
		t.Fatalf("bagian lain config berubah:\n%s", b)
	}
}
