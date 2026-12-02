package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed web
var webFS embed.FS

const sessionCookie = "obsb_session"

type Web struct {
	b   *Bridge
	mcp http.Handler
	ts  *Tailscale

	mu       sync.Mutex
	sessions map[string]time.Time
	failures map[string][]time.Time

	// mcpFails: token salah per alamat asal (US-35).
	mcpFails *failLimiter

	// allowedHosts di-cache; dihitung ulang tiap menit karena IP bisa berubah.
	hostsMu  sync.Mutex
	hosts    map[string]bool
	hostsAt  time.Time
	ifaceIPs func() []string

	// listen: hasil membuka tiap alamat listen ("" = berhasil, selain itu pesan error).
	listenMu sync.Mutex
	listen   map[string]string
}

// defaultTSRunner bisa diganti di tes supaya tidak memanggil tailscale sungguhan.
var defaultTSRunner tsRunner = execTailscale

func NewWeb(b *Bridge, server *mcp.Server) *Web {
	w := &Web{
		b:        b,
		ts:       NewTailscale(defaultTSRunner),
		sessions: map[string]time.Time{},
		failures: map[string][]time.Time{},
		mcpFails: newFailLimiter(10, 5*time.Minute, 15*time.Minute),
		ifaceIPs: interfaceIPs,
		listen:   map[string]string{},
	}
	verifier := func(ctx context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
		o := w.origin(r)
		t, ok := b.store.VerifyToken(token)
		if !ok {
			if o.Kind != OriginLocal {
				w.mcpFails.Fail(o.RateKey())
			}
			return nil, fmt.Errorf("%w: token tidak dikenal atau sudah dicabut", auth.ErrInvalidToken)
		}
		if o.Kind == OriginInternet && !t.Internet {
			b.store.Log(Activity{Token: t.Name, Tool: "koneksi_mcp", OK: false, Origin: &o,
				Result: "Ditolak: token ini tidak diizinkan dipakai dari internet."})
			return nil, fmt.Errorf("%w: token %q tidak diizinkan dipakai dari internet. Izinkan di tab Token atau dengan: obs-bridge token internet %s ya", auth.ErrInvalidToken, t.Name, t.ID)
		}
		return &auth.TokenInfo{Scopes: []string{t.Scope}, UserID: t.ID, Extra: map[string]any{"name": t.Name, "origin": o}}, nil
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		SessionTimeout: time.Hour,
		Logger:         slog.New(slog.DiscardHandler),
		// Tailscale Serve/Funnel meneruskan dari 127.0.0.1 dengan Host nama ts.net,
		// yang ditolak pengaman DNS rebinding bawaan SDK (403). /mcp sudah wajib
		// bearer token, dan situs jahat tidak bisa mengirim token itu, jadi
		// pengaman SDK tidak diperlukan di sini.
		DisableLocalhostProtection: true,
	})
	w.mcp = auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(h)
	return w
}

// failLimiter memblokir sebuah kunci (alamat asal) setelah max kegagalan
// dalam window, selama block.
type failLimiter struct {
	mu            sync.Mutex
	max           int
	window, block time.Duration
	now           func() time.Time
	fails         map[string][]time.Time
	until         map[string]time.Time
}

func newFailLimiter(max int, window, block time.Duration) *failLimiter {
	return &failLimiter{max: max, window: window, block: block, now: time.Now, fails: map[string][]time.Time{}, until: map[string]time.Time{}}
}

// Blocked mengembalikan sisa waktu blokir (0 kalau tidak diblokir).
func (l *failLimiter) Blocked(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	u, ok := l.until[key]
	if !ok {
		return 0
	}
	if d := u.Sub(l.now()); d > 0 {
		return d
	}
	delete(l.until, key)
	return 0
}

func (l *failLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var recent []time.Time
	for _, t := range l.fails[key] {
		if now.Sub(t) < l.window {
			recent = append(recent, t)
		}
	}
	recent = append(recent, now)
	if len(recent) >= l.max {
		l.until[key] = now.Add(l.block)
		delete(l.fails, key)
		return
	}
	l.fails[key] = recent
	// Bersihkan kunci lama supaya peta tidak tumbuh terus.
	if len(l.fails) > 10000 {
		for k, v := range l.fails {
			if len(v) == 0 || now.Sub(v[len(v)-1]) > l.window {
				delete(l.fails, k)
			}
		}
	}
}

// SetListenResult dicatat oleh cmdServe untuk tiap alamat listen.
func (w *Web) SetListenResult(addr string, err error) {
	w.listenMu.Lock()
	defer w.listenMu.Unlock()
	if err != nil {
		w.listen[addr] = err.Error()
	} else {
		w.listen[addr] = ""
	}
}

// boundListen mengembalikan alamat listen yang berhasil dibuka. Kalau belum
// ada catatan (misalnya di tes), semua alamat di config dianggap terbuka.
func (w *Web) boundListen() []string {
	w.listenMu.Lock()
	defer w.listenMu.Unlock()
	var out []string
	for _, a := range w.b.cfg.Listen {
		if e, ok := w.listen[a]; !ok && len(w.listen) == 0 || ok && e == "" {
			out = append(out, a)
		}
	}
	return out
}

// origin seperti requestOrigin, ditambah nama perangkat Tailscale kalau diketahui.
func (w *Web) origin(r *http.Request) Origin {
	o := requestOrigin(r)
	if o.Kind == OriginTailscale && o.IP != "" {
		if st := w.ts.Cached(); st != nil {
			if n := st.Peers[o.IP]; n != "" {
				o.Who = n
			} else if slices.Contains(st.IPs, o.IP) {
				o.Who = st.ShortName()
			}
		}
	}
	return o
}

func interfaceIPs() []string {
	var out []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP.String())
		}
	}
	return out
}

func (w *Web) allowedHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	w.hostsMu.Lock()
	defer w.hostsMu.Unlock()
	if w.hosts == nil || time.Since(w.hostsAt) > time.Minute {
		m := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}
		anyAddr := false
		for _, l := range w.b.cfg.Listen {
			if h, _, err := net.SplitHostPort(l); err == nil {
				if ip := net.ParseIP(h); h == "" || (ip != nil && ip.IsUnspecified()) {
					anyAddr = true
				} else {
					m[strings.ToLower(h)] = true
				}
			}
		}
		if anyAddr {
			for _, ip := range w.ifaceIPs() {
				m[ip] = true
			}
		}
		for _, h := range w.b.cfg.AllowedHosts {
			m[strings.ToLower(h)] = true
		}
		// Nama MagicDNS dan IP Tailscale PC ini diterima otomatis (US-31).
		if st := w.ts.Cached(); st != nil && st.DNSName != "" {
			m[strings.ToLower(st.DNSName)] = true
			m[strings.ToLower(st.ShortName())] = true
			for _, ip := range st.IPs {
				m[ip] = true
			}
		}
		w.hosts, w.hostsAt = m, time.Now()
	}
	return w.hosts[host]
}

func (w *Web) newSession() string {
	id := randString(32)
	w.mu.Lock()
	w.sessions[id] = time.Now().Add(12 * time.Hour)
	w.mu.Unlock()
	return id
}

func (w *Web) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	exp, ok := w.sessions[c.Value]
	if ok && time.Now().After(exp) {
		delete(w.sessions, c.Value)
		return false
	}
	return ok
}

// dashAccess: nil kalau boleh; kalau tidak, kode HTTP dan pesan.
func (w *Web) dashAccess(r *http.Request) (int, string) {
	if requestOrigin(r).Kind == OriginLocal || w.validSession(r) {
		return 0, ""
	}
	if !w.b.store.HasAdminPassword() {
		return http.StatusForbidden, "Dashboard hanya bisa dibuka dari PC ini. Untuk membuka dari komputer lain, atur dulu password admin dengan: obs-bridge admin-password"
	}
	return http.StatusUnauthorized, "Silakan login dengan password admin."
}

func writeJSON2(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, code int, msg string) {
	writeJSON2(w, code, map[string]string{"error": msg})
}

func apiFail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var ue *UserError
	var nc *ErrNotConnected
	var oe *OBSError
	switch {
	case errors.As(err, &ue), errors.As(err, &oe):
		code = http.StatusBadRequest
	case errors.As(err, &nc):
		code = http.StatusServiceUnavailable
	}
	apiErr(w, code, FriendlyError(err))
}

// api membungkus handler API dashboard: cek akses dan, untuk aksi yang
// mengubah sesuatu, header X-OBS-Bridge (pelindung CSRF: browser tidak bisa
// mengirim header khusus lintas situs tanpa izin CORS).
func (w *Web) api(mutating bool, h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if code, msg := w.dashAccess(r); code != 0 {
			apiErr(rw, code, msg)
			return
		}
		if mutating {
			if r.Header.Get("X-OBS-Bridge") != "1" {
				apiErr(rw, http.StatusForbidden, "Permintaan ditolak (header X-OBS-Bridge tidak ada).")
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !strings.HasSuffix(o, "://"+r.Host) {
				apiErr(rw, http.StatusForbidden, "Permintaan dari situs lain ditolak.")
				return
			}
		}
		h(rw, r)
	}
}

func (w *Web) logDash(r *http.Request, tool, args string, err error) {
	o := w.origin(r)
	a := Activity{Token: "dashboard", Tool: tool, Args: args, OK: err == nil, Origin: &o}
	if err != nil {
		a.Result = FriendlyError(err)
	}
	w.b.store.Log(a)
}

func (w *Web) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", w.mcp)

	page := func(name string, needAuth bool) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			if needAuth {
				if code, msg := w.dashAccess(r); code == http.StatusUnauthorized {
					http.Redirect(rw, r, "/login", http.StatusSeeOther)
					return
				} else if code != 0 {
					http.Error(rw, msg, code)
					return
				}
			}
			b, err := webFS.ReadFile("web/" + name)
			if err != nil {
				http.NotFound(rw, r)
				return
			}
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			rw.Header().Set("Cache-Control", "no-store")
			rw.Header().Set("X-Frame-Options", "DENY")
			rw.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
			rw.Write(b)
		}
	}
	mux.HandleFunc("GET /{$}", page("index.html", true))
	mux.HandleFunc("GET /login", page("login.html", false))
	mux.HandleFunc("GET /icon.svg", func(rw http.ResponseWriter, r *http.Request) {
		b, _ := webFS.ReadFile("web/icon.svg")
		rw.Header().Set("Content-Type", "image/svg+xml")
		rw.Header().Set("Cache-Control", "max-age=86400")
		rw.Write(b)
	})

	mux.HandleFunc("POST /api/login", func(rw http.ResponseWriter, r *http.Request) {
		// Dihitung per alamat asal yang sebenarnya, bukan per 127.0.0.1 milik proxy.
		ip := requestOrigin(r).RateKey()
		w.mu.Lock()
		var recent []time.Time
		for _, t := range w.failures[ip] {
			if time.Since(t) < 10*time.Minute {
				recent = append(recent, t)
			}
		}
		w.failures[ip] = recent
		w.mu.Unlock()
		if len(recent) >= 10 {
			apiErr(rw, http.StatusTooManyRequests, "Terlalu banyak percobaan gagal. Coba lagi 10 menit lagi.")
			return
		}
		var in struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			apiErr(rw, http.StatusBadRequest, "Permintaan tidak valid.")
			return
		}
		if !w.b.store.CheckAdminPassword(in.Password) {
			w.mu.Lock()
			w.failures[ip] = append(w.failures[ip], time.Now())
			w.mu.Unlock()
			time.Sleep(300 * time.Millisecond)
			apiErr(rw, http.StatusUnauthorized, "Password salah.")
			return
		}
		http.SetCookie(rw, &http.Cookie{Name: sessionCookie, Value: w.newSession(), Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 12 * 3600})
		writeJSON2(rw, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/logout", func(rw http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil {
			w.mu.Lock()
			delete(w.sessions, c.Value)
			w.mu.Unlock()
		}
		http.SetCookie(rw, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
		writeJSON2(rw, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("GET /api/status", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		st, err := w.b.Status(r.Context())
		if err != nil {
			apiFail(rw, err)
			return
		}
		o := w.origin(r)
		writeJSON2(rw, http.StatusOK, map[string]any{
			"status": st, "local": o.Kind == OriginLocal, "origin": o, "asset_dir": w.b.cfg.AssetDir,
			"mcp_url": w.mcpURL(r), "admin_password_set": w.b.store.HasAdminPassword(),
			"remote": w.remoteInfo(),
		})
	}))

	// Matikan Serve dan Funnel (sama dengan obs-bridge remote off). Hanya dari PC ini.
	mux.HandleFunc("POST /api/remote/off", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		if requestOrigin(r).Kind != OriginLocal {
			apiErr(rw, http.StatusForbidden, "Akses luar hanya bisa dimatikan dari PC ini (aplikasi OBS Bridge atau perintah obs-bridge remote off).")
			return
		}
		err := remoteOff(r.Context(), w.ts, w.b.cfg)
		w.logDash(r, "matikan_akses_luar", "", err)
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]any{"ok": true, "message": "Serve dan Funnel dimatikan. Bridge sekarang hanya bisa dipakai dari PC ini dan Tailscale (kalau alamat Tailscale ada di listen).", "remote": w.remoteInfo()})
	}))

	mux.HandleFunc("GET /api/tokens", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		t, err := w.b.store.ListTokens()
		if err != nil {
			apiFail(rw, err)
			return
		}
		if t == nil {
			t = []Token{}
		}
		writeJSON2(rw, http.StatusOK, t)
	}))
	mux.HandleFunc("POST /api/tokens", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Name     string `json:"name"`
			Scope    string `json:"scope"`
			Internet bool   `json:"internet"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			apiErr(rw, http.StatusBadRequest, "Permintaan tidak valid.")
			return
		}
		t, secret, err := w.b.store.CreateToken(in.Name, in.Scope, in.Internet)
		w.logDash(r, "buat_token", fmt.Sprintf(`{"name":%q,"scope":%q,"internet":%t}`, in.Name, in.Scope, in.Internet), err)
		if err != nil {
			apiErr(rw, http.StatusBadRequest, err.Error())
			return
		}
		t.Hash = ""
		writeJSON2(rw, http.StatusOK, map[string]any{"token": t, "secret": secret, "command": claudeAddCommand(w.mcpURL(r), secret)})
	}))
	mux.HandleFunc("POST /api/tokens/{id}/internet", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Internet bool `json:"internet"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			apiErr(rw, http.StatusBadRequest, "Permintaan tidak valid.")
			return
		}
		t, err := w.b.store.SetTokenInternet(r.PathValue("id"), in.Internet)
		w.logDash(r, "izin_internet_token", fmt.Sprintf(`{"name":%q,"internet":%t}`, t.Name, in.Internet), err)
		if err != nil {
			apiErr(rw, http.StatusNotFound, err.Error())
			return
		}
		writeJSON2(rw, http.StatusOK, t)
	}))
	mux.HandleFunc("DELETE /api/tokens/{id}", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		t, err := w.b.store.RevokeToken(r.PathValue("id"))
		w.logDash(r, "cabut_token", fmt.Sprintf(`{"name":%q}`, t.Name), err)
		if err != nil {
			apiErr(rw, http.StatusNotFound, err.Error())
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("GET /api/scenes", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		s, err := w.b.ListScenes(r.Context())
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, s)
	}))
	mux.HandleFunc("GET /api/scenes/{scene}/sources", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		s, err := w.b.ListSources(r.Context(), r.PathValue("scene"))
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, s)
	}))
	mux.HandleFunc("POST /api/scenes/switch", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Scene  string `json:"scene"`
			Target string `json:"target"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			apiErr(rw, http.StatusBadRequest, "Permintaan tidak valid.")
			return
		}
		msg, err := w.b.SwitchScene(r.Context(), in.Scene, in.Target)
		w.logDash(r, "switch_scene", fmt.Sprintf(`{"scene":%q,"target":%q}`, in.Scene, in.Target), err)
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]string{"message": msg})
	}))
	mux.HandleFunc("POST /api/sources/visible", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Scene   string `json:"scene"`
			Source  string `json:"source"`
			Visible bool   `json:"visible"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			apiErr(rw, http.StatusBadRequest, "Permintaan tidak valid.")
			return
		}
		err := w.b.SetVisible(r.Context(), in.Scene, in.Source, in.Visible)
		w.logDash(r, "set_source_visible", fmt.Sprintf(`{"scene":%q,"source":%q,"visible":%t}`, in.Scene, in.Source, in.Visible), err)
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("GET /api/screenshot", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		width, _ := strconv.Atoi(r.URL.Query().Get("width"))
		img, _, err := w.b.Screenshot(r.Context(), r.URL.Query().Get("source"), width)
		if err != nil {
			apiFail(rw, err)
			return
		}
		rw.Header().Set("Content-Type", "image/jpeg")
		rw.Header().Set("Cache-Control", "no-store")
		rw.Write(img)
	}))

	mux.HandleFunc("GET /api/assets", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		list, known, err := w.b.ListAssets(r.Context())
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]any{"folder": w.b.cfg.AssetDir, "files": list, "usage_known": known})
	}))
	mux.HandleFunc("POST /api/assets", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		limit := int64(w.b.cfg.MaxDownloadMB) << 20
		r.Body = http.MaxBytesReader(rw, r.Body, limit+1<<20)
		mr, err := r.MultipartReader()
		if err != nil {
			apiErr(rw, http.StatusBadRequest, "Upload harus multipart/form-data.")
			return
		}
		var saved []map[string]any
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				apiErr(rw, http.StatusBadRequest, "Upload terputus atau terlalu besar.")
				return
			}
			if part.FormName() != "file" || part.FileName() == "" {
				part.Close()
				continue
			}
			p, n, err := w.b.saveAsset(part.FileName(), false, part, limit)
			part.Close()
			w.logDash(r, "upload_file", fmt.Sprintf(`{"filename":%q}`, part.FileName()), err)
			if err != nil {
				apiFail(rw, err)
				return
			}
			saved = append(saved, map[string]any{"name": filepath.Base(p), "path": p, "size_bytes": n})
		}
		if len(saved) == 0 {
			apiErr(rw, http.StatusBadRequest, "Tidak ada file yang diunggah.")
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]any{"files": saved})
	}))
	mux.HandleFunc("GET /api/assets/{name}/file", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		p, err := w.b.assetPath(r.PathValue("name"))
		if err != nil {
			apiFail(rw, err)
			return
		}
		ct := mime.TypeByExtension(filepath.Ext(p))
		if ct == "" || strings.HasPrefix(ct, "text/html") {
			ct = "application/octet-stream" // HTML tidak dirender di origin dashboard
		}
		rw.Header().Set("Content-Type", ct)
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.Header().Set("Content-Security-Policy", "sandbox")
		http.ServeFile(rw, r, p)
	}))
	mux.HandleFunc("DELETE /api/assets/{name}", w.api(true, func(rw http.ResponseWriter, r *http.Request) {
		err := w.b.DeleteAsset(r.Context(), r.PathValue("name"))
		w.logDash(r, "delete_asset", fmt.Sprintf(`{"name":%q}`, r.PathValue("name")), err)
		if err != nil {
			apiFail(rw, err)
			return
		}
		writeJSON2(rw, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("GET /api/activity", w.api(false, func(rw http.ResponseWriter, r *http.Request) {
		a := w.b.store.RecentActivity(r.URL.Query().Get("token"), 200)
		if a == nil {
			a = []Activity{}
		}
		writeJSON2(rw, http.StatusOK, a)
	}))

	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		o := requestOrigin(r)
		if r.URL.Path == "/mcp" {
			// Alamat yang terlalu sering mengirim token salah diblokir sementara.
			if d := w.mcpFails.Blocked(o.RateKey()); d > 0 && o.Kind != OriginLocal {
				rw.Header().Set("Retry-After", strconv.Itoa(int(d.Seconds())+1))
				http.Error(rw, fmt.Sprintf("Terlalu banyak token salah dari alamat ini. Coba lagi %d menit lagi.", int(d.Minutes())+1), http.StatusTooManyRequests)
				return
			}
			w.mcp.ServeHTTP(rw, r)
			return
		}
		// Lewat Funnel (internet) hanya /mcp yang terbuka, kecuali public_dashboard = true.
		if o.Kind == OriginInternet && !w.b.cfg.PublicDashboard {
			http.Error(rw, "Dashboard tidak dibuka untuk internet. Lewat alamat ini hanya endpoint /mcp yang bisa dipakai. (Ubah public_dashboard = true di config bridge kalau memang perlu.)", http.StatusForbidden)
			return
		}
		// Dashboard dilindungi juga dari DNS rebinding.
		if !w.allowedHost(r.Host) {
			http.Error(rw, "Host tidak diizinkan. Tambahkan ke allowed_hosts di config bridge.", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(rw, r)
	})
}

func (w *Web) mcpURL(r *http.Request) string {
	host := r.Host
	if host == "" {
		host = strings.TrimPrefix(w.b.cfg.LocalURL(), "http://")
	}
	scheme := "http"
	// Lewat Tailscale Serve: proxy di PC ini memakai https.
	if o := requestOrigin(r); o.Kind != OriginLocal && o.Via != "" && r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + host + "/mcp"
}

// MCPAddress adalah alamat MCP untuk perangkat lain.
type MCPAddress struct {
	Label   string `json:"label"`
	URL     string `json:"url"`
	Command string `json:"command"`
}

// remoteInfo merangkum mode akses dari luar untuk halaman Status.
func (w *Web) remoteInfo() map[string]any {
	ts := w.ts.Cached()
	bound := w.boundListen()
	port := w.b.cfg.LocalPort()
	state, err := RemoteState{}, error(nil)
	if ts.Running() {
		state, err = w.ts.CachedServeState(port)
	}
	mode, urls := computeMode(ts, bound, state)
	var addrs []MCPAddress
	for _, u := range urls {
		addrs = append(addrs, MCPAddress{Label: u[0], URL: u[1], Command: claudeAddCommand(u[1], "<TOKEN>")})
	}
	var listen []map[string]any
	w.listenMu.Lock()
	for _, a := range w.b.cfg.Listen {
		e, ok := w.listen[a]
		listen = append(listen, map[string]any{"addr": a, "ok": !ok && len(w.listen) == 0 || ok && e == "", "error": e})
	}
	w.listenMu.Unlock()
	out := map[string]any{
		"mode": mode, "public": state.Public, "public_dashboard": w.b.cfg.PublicDashboard,
		"mcp_urls": addrs, "listen": listen, "serve_other": state.ServeOther,
	}
	if err != nil {
		out["error"] = FriendlyError(err)
	}
	if ts != nil {
		out["tailscale"] = map[string]any{"running": ts.Running(), "state": ts.BackendState, "dns_name": ts.DNSName, "ips": ts.IPs, "https": len(ts.CertDomains) > 0}
	} else {
		out["tailscale"] = nil
	}
	return out
}

// computeMode menentukan mode akses dan alamat MCP untuk perangkat lain.
// urls berisi pasangan {label, url}.
func computeMode(ts *TSStatus, bound []string, state RemoteState) (mode string, urls [][2]string) {
	mode = ModeLocal
	if state.Mode == ModeServe || state.Mode == ModeFunnel {
		mode = state.Mode
		label := "Tailscale Serve (HTTPS, perangkat di akun Tailscale)"
		if state.Public {
			label = "Tailscale Funnel (HTTPS, PUBLIK: siapa saja di internet)"
		}
		urls = append(urls, [2]string{label, state.ServeURL + "/mcp"})
	}
	if !ts.Running() {
		return mode, urls
	}
	for _, a := range bound {
		h, port, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		ip := net.ParseIP(h)
		if h == "" || (ip != nil && ip.IsUnspecified()) || isTailscaleIP(ip) {
			if mode == ModeLocal {
				mode = ModeTailscale
			}
			if ts.DNSName != "" {
				urls = append(urls, [2]string{"Tailscale (nama MagicDNS)", "http://" + net.JoinHostPort(ts.DNSName, port) + "/mcp"})
			}
			for _, tip := range ts.IPs {
				if p := net.ParseIP(tip); p != nil && p.To4() != nil {
					urls = append(urls, [2]string{"Tailscale (IP)", "http://" + net.JoinHostPort(tip, port) + "/mcp"})
				}
			}
			break
		}
	}
	return mode, urls
}

func claudeAddCommand(url, secret string) string {
	return fmt.Sprintf(`claude mcp add --transport http obs %s --header "Authorization: Bearer %s"`, url, secret)
}

// sortedKeys dipakai di tes.
func sortedKeys[M ~map[string]V, V any](m M) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	slices.Sort(k)
	return k
}
