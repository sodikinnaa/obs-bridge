package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Mode akses dari luar.
const (
	ModeLocal     = "lokal"
	ModeTailscale = "tailscale"
	ModeServe     = "serve"
	ModeFunnel    = "funnel"
)

const tsCertURL = "https://login.tailscale.com/admin/dns"

// tsRunner menjalankan perintah tailscale; diganti di tes.
type tsRunner func(ctx context.Context, args ...string) ([]byte, error)

func execTailscale(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "tailscale", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("perintah tailscale tidak ditemukan (Tailscale belum terpasang?)")
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("%w: %s", err, msg)
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

// TSStatus adalah ringkasan `tailscale status --json`.
type TSStatus struct {
	BackendState string   `json:"backend_state"`
	DNSName      string   `json:"dns_name"`
	IPs          []string `json:"ips"`
	CertDomains  []string `json:"cert_domains"`
	// Peers: IP Tailscale -> nama perangkat.
	Peers map[string]string `json:"-"`
}

func (s *TSStatus) Running() bool { return s != nil && s.BackendState == "Running" }

// ShortName adalah label pertama nama MagicDNS, misalnya "obs-pc".
func (s *TSStatus) ShortName() string {
	if s == nil {
		return ""
	}
	n, _, _ := strings.Cut(s.DNSName, ".")
	return n
}

type tsPeerJSON struct {
	HostName     string
	DNSName      string
	TailscaleIPs []string
}

func parseTSStatus(b []byte) (*TSStatus, error) {
	var raw struct {
		BackendState string
		Self         *tsPeerJSON
		Peer         map[string]*tsPeerJSON
		CertDomains  []string
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("jawaban tailscale status tidak dikenali: %w", err)
	}
	st := &TSStatus{BackendState: raw.BackendState, CertDomains: raw.CertDomains, Peers: map[string]string{}}
	if raw.Self != nil {
		st.DNSName = strings.TrimSuffix(raw.Self.DNSName, ".")
		st.IPs = raw.Self.TailscaleIPs
	}
	for _, p := range raw.Peer {
		if p == nil {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimSuffix(p.DNSName, "."), ".")
		if name == "" {
			name = p.HostName
		}
		for _, ip := range p.TailscaleIPs {
			st.Peers[ip] = name
		}
	}
	return st, nil
}

// serveConfig adalah bagian `tailscale serve status --json` yang kita perlukan.
type serveConfig struct {
	TCP map[string]struct {
		HTTPS bool `json:"HTTPS"`
		HTTP  bool `json:"HTTP"`
	} `json:"TCP"`
	Web map[string]struct {
		Handlers map[string]struct {
			Proxy string `json:"Proxy"`
		} `json:"Handlers"`
	} `json:"Web"`
	AllowFunnel map[string]bool `json:"AllowFunnel"`
}

// RemoteState adalah mode akses yang sedang berlaku.
type RemoteState struct {
	Mode string `json:"mode"`
	// ServeURL: alamat https Serve/Funnel yang meneruskan ke bridge ini.
	ServeURL string `json:"serve_url,omitempty"`
	// Public: Funnel aktif (bisa diakses dari internet).
	Public bool `json:"public"`
	// Other: Serve/Funnel mengarah ke tempat lain (bukan bridge ini).
	ServeOther bool   `json:"serve_other,omitempty"`
	Error      string `json:"error,omitempty"`
}

// proxiesTo mengecek apakah target proxy Serve mengarah ke port lokal bridge.
func proxiesTo(target, port string) bool {
	if target == "" {
		return false
	}
	if !strings.Contains(target, "://") {
		target = "http://" + target
	}
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	return u.Port() == port && (h == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())))
}

func parseServeState(b []byte, port string) (RemoteState, error) {
	var sc serveConfig
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &sc); err != nil {
			return RemoteState{}, fmt.Errorf("jawaban tailscale serve status tidak dikenali: %w", err)
		}
	}
	st := RemoteState{}
	hostports := make([]string, 0, len(sc.Web))
	for hp := range sc.Web {
		hostports = append(hostports, hp)
	}
	slices.Sort(hostports)
	for _, hp := range hostports {
		mine := false
		for _, h := range sc.Web[hp].Handlers {
			if proxiesTo(h.Proxy, port) {
				mine = true
			}
		}
		if !mine {
			st.ServeOther = true
			continue
		}
		u := "https://" + strings.TrimSuffix(hp, ":443")
		if sc.AllowFunnel[hp] {
			st.Mode, st.Public, st.ServeURL = ModeFunnel, true, u
		} else if st.Mode == "" {
			st.Mode, st.ServeURL = ModeServe, u
		}
	}
	return st, nil
}

// Tailscale membungkus perintah tailscale dengan cache kecil.
type Tailscale struct {
	Run tsRunner

	mu      sync.Mutex
	st      *TSStatus
	stErr   error
	stAt    time.Time
	serve   RemoteState
	serveOK bool
	serveAt time.Time
	port    string
}

func NewTailscale(run tsRunner) *Tailscale {
	if run == nil {
		run = execTailscale
	}
	return &Tailscale{Run: run}
}

func (t *Tailscale) run(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return t.Run(ctx, args...)
}

// Status selalu membaca ulang `tailscale status --json`.
func (t *Tailscale) Status(ctx context.Context) (*TSStatus, error) {
	b, err := t.run(ctx, "status", "--json")
	var st *TSStatus
	if len(b) > 0 {
		// tailscale status keluar dengan kode bukan 0 kalau belum login, tapi
		// JSON-nya tetap berguna.
		if s, perr := parseTSStatus(b); perr == nil {
			st, err = s, nil
		}
	}
	if st == nil && err == nil {
		err = errors.New("tailscale status kosong")
	}
	t.mu.Lock()
	t.st, t.stErr, t.stAt = st, err, time.Now()
	t.mu.Unlock()
	return st, err
}

// Cached mengembalikan status dari cache (paling lama 1 menit); nil kalau
// Tailscale tidak ada atau tidak jalan.
func (t *Tailscale) Cached() *TSStatus {
	t.mu.Lock()
	fresh := !t.stAt.IsZero() && time.Since(t.stAt) < time.Minute
	st := t.st
	t.mu.Unlock()
	if fresh {
		return st
	}
	st, _ = t.Status(context.Background())
	return st
}

// ServeState membaca konfigurasi Serve/Funnel untuk port bridge.
func (t *Tailscale) ServeState(ctx context.Context, port string) (RemoteState, error) {
	b, err := t.run(ctx, "serve", "status", "--json")
	if err != nil {
		return RemoteState{}, err
	}
	st, err := parseServeState(b, port)
	if err == nil {
		t.mu.Lock()
		t.serve, t.serveOK, t.serveAt, t.port = st, true, time.Now(), port
		t.mu.Unlock()
	}
	return st, err
}

// CachedServeState seperti ServeState, dengan cache 10 detik.
func (t *Tailscale) CachedServeState(port string) (RemoteState, error) {
	t.mu.Lock()
	if t.serveOK && t.port == port && time.Since(t.serveAt) < 10*time.Second {
		st := t.serve
		t.mu.Unlock()
		return st, nil
	}
	t.mu.Unlock()
	return t.ServeState(context.Background(), port)
}

func (t *Tailscale) invalidate() {
	t.mu.Lock()
	t.serveOK, t.stAt = false, time.Time{}
	t.mu.Unlock()
}

// friendlyTSError menerjemahkan error dari perintah tailscale yang mengubah pengaturan.
func friendlyTSError(err error) error {
	if err == nil {
		return nil
	}
	m := strings.ToLower(err.Error())
	if strings.Contains(m, "access denied") || strings.Contains(m, "permission") || strings.Contains(m, "operator") || strings.Contains(m, "not allowed") {
		return &UserError{Msg: "Tailscale menolak perintah karena izin. Jalankan sekali: sudo tailscale set --operator=$USER, lalu ulangi. (" + err.Error() + ")"}
	}
	if strings.Contains(m, "funnel") && (strings.Contains(m, "not enabled") || strings.Contains(m, "attribute") || strings.Contains(m, "policy")) {
		return &UserError{Msg: "Funnel belum diizinkan untuk perangkat ini di akun Tailscale. Ikuti link yang ditampilkan Tailscale atau aktifkan Funnel di https://login.tailscale.com/admin/acls. (" + err.Error() + ")"}
	}
	return &UserError{Msg: "Perintah tailscale gagal: " + err.Error()}
}

// CheckReady memastikan Tailscale login dan sertifikat HTTPS aktif (syarat Serve/Funnel).
func (t *Tailscale) CheckReady(ctx context.Context) (*TSStatus, error) {
	st, err := t.Status(ctx)
	if st == nil {
		if err == nil {
			err = errors.New("status tidak diketahui")
		}
		return nil, &UserError{Msg: "Tailscale tidak bisa dibaca: " + err.Error()}
	}
	if !st.Running() {
		return nil, &UserError{Msg: fmt.Sprintf("Tailscale belum login atau belum aktif (status: %s). Jalankan: tailscale up", orDefault(st.BackendState, "tidak diketahui"))}
	}
	if st.DNSName == "" || len(st.CertDomains) == 0 {
		return nil, &UserError{Msg: "Sertifikat HTTPS Tailscale belum diaktifkan di akun Tailscale. Aktifkan MagicDNS dan HTTPS Certificates di " + tsCertURL + ", lalu ulangi."}
	}
	return st, nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func target(port string) string { return "http://127.0.0.1:" + port }

// EnableServe menyalakan Tailscale Serve (HTTPS 443) ke bridge. Tetap aktif setelah restart.
func (t *Tailscale) EnableServe(ctx context.Context, port string) error {
	defer t.invalidate()
	// Kalau Funnel sedang aktif, matikan dulu supaya hasilnya hanya Serve.
	if st, err := t.ServeState(ctx, port); err == nil && st.Public {
		if _, err := t.run(ctx, "funnel", "--https=443", "off"); err != nil {
			return friendlyTSError(err)
		}
	}
	_, err := t.run(ctx, "serve", "--bg", "--https=443", target(port))
	return friendlyTSError(err)
}

// EnableFunnel menyalakan Tailscale Funnel (HTTPS 443, terbuka ke internet) ke bridge.
func (t *Tailscale) EnableFunnel(ctx context.Context, port string) error {
	defer t.invalidate()
	_, err := t.run(ctx, "funnel", "--bg", "--https=443", target(port))
	return friendlyTSError(err)
}

// Off mematikan Funnel dan Serve yang mengarah ke bridge.
func (t *Tailscale) Off(ctx context.Context, port string) error {
	defer t.invalidate()
	st, err := t.ServeState(ctx, port)
	if err != nil {
		return friendlyTSError(err)
	}
	if st.Mode != ModeServe && st.Mode != ModeFunnel {
		return nil
	}
	var lastErr error
	if st.Public {
		if _, err := t.run(ctx, "funnel", "--https=443", "off"); err != nil {
			lastErr = err
		}
	}
	if _, err := t.run(ctx, "serve", "--https=443", "off"); err != nil {
		lastErr = err
	}
	st, err = t.ServeState(ctx, port)
	if err != nil {
		return friendlyTSError(err)
	}
	if st.Mode == ModeServe || st.Mode == ModeFunnel {
		// Serve ke bridge masih ada di port lain: kosongkan seluruh config Serve.
		if !st.ServeOther {
			if _, err := t.run(ctx, "serve", "reset"); err != nil {
				lastErr = err
			}
			if st, err = t.ServeState(ctx, port); err == nil && st.Mode == "" {
				return nil
			}
		}
		if lastErr == nil {
			lastErr = errors.New("Serve/Funnel ke bridge masih aktif setelah dimatikan")
		}
		return friendlyTSError(lastErr)
	}
	return nil
}
