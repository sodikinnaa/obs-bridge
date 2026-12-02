package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const remoteUsage = `Pakai:
  obs-bridge remote [status]      tampilkan mode akses dari luar dan alamat MCP
  obs-bridge remote tailscale     dengarkan juga di IP Tailscale (http, port bridge)
  obs-bridge remote tailscale off berhenti mendengarkan di IP Tailscale
  obs-bridge remote serve         HTTPS lewat Tailscale Serve (hanya perangkat di akun Tailscale)
  obs-bridge remote public        HTTPS lewat Tailscale Funnel (PUBLIK, siapa saja di internet)
  obs-bridge remote off           matikan Serve dan Funnel`

// remoteOff mematikan Serve dan Funnel ke bridge (dipakai CLI dan API).
func remoteOff(ctx context.Context, ts *Tailscale, cfg *Config) error {
	return ts.Off(ctx, cfg.LocalPort())
}

func cmdRemote(args []string) error {
	sub := "status"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	ts := NewTailscale(nil)
	ctx := context.Background()
	switch sub {
	case "status":
		return remoteStatus(ctx, cfg, ts)
	case "tailscale":
		if len(args) > 0 && args[0] == "off" {
			return remoteTailscaleOff(ctx, cfg, ts)
		}
		return remoteTailscale(ctx, cfg, ts)
	case "serve":
		return remoteServe(ctx, cfg, ts)
	case "public", "funnel":
		return remotePublic(ctx, cfg, ts, os.Stdin, os.Stdout)
	case "off":
		if err := remoteOff(ctx, ts, cfg); err != nil {
			return err
		}
		fmt.Println("Serve dan Funnel dimatikan. Alamat https Tailscale tidak lagi meneruskan ke bridge.")
		if tsListening(cfg.Listen) {
			fmt.Println("Catatan: bridge masih mendengarkan di IP Tailscale (perangkat di akun Tailscale masih bisa masuk dengan token).\nUntuk menutupnya juga: obs-bridge remote tailscale off")
		}
		return nil
	case "help", "-h", "--help":
		fmt.Println(remoteUsage)
		return nil
	}
	return fmt.Errorf("perintah remote %q tidak dikenal.\n%s", sub, remoteUsage)
}

func tsListening(listen []string) bool {
	for _, a := range listen {
		h, _, err := net.SplitHostPort(a)
		if err == nil && isTailscaleIP(net.ParseIP(h)) {
			return true
		}
	}
	return false
}

func modeLabel(mode string) string {
	switch mode {
	case ModeTailscale:
		return "Tailscale (http, perangkat di akun Tailscale)"
	case ModeServe:
		return "Serve (https, perangkat di akun Tailscale)"
	case ModeFunnel:
		return "Funnel (https, PUBLIK: siapa saja di internet)"
	}
	return "lokal saja (hanya PC ini)"
}

// remoteSummary menghitung mode dan alamat dari config (dipakai CLI).
func remoteSummary(ctx context.Context, cfg *Config, ts *Tailscale) (string, [][2]string, *TSStatus, RemoteState) {
	st, _ := ts.Status(ctx)
	var rs RemoteState
	if st.Running() {
		rs, _ = ts.ServeState(ctx, cfg.LocalPort())
	}
	mode, urls := computeMode(st, cfg.Listen, rs)
	return mode, urls, st, rs
}

func printRemote(ctx context.Context, cfg *Config, ts *Tailscale) {
	mode, urls, st, _ := remoteSummary(ctx, cfg, ts)
	fmt.Printf("Akses luar: %s\n", modeLabel(mode))
	if st == nil {
		fmt.Println("           Tailscale tidak terbaca (belum terpasang?)")
	} else if !st.Running() {
		fmt.Printf("           Tailscale tidak aktif (%s)\n", st.BackendState)
	}
	for _, u := range urls {
		fmt.Printf("           %s: %s\n", u[0], u[1])
	}
}

func remoteStatus(ctx context.Context, cfg *Config, ts *Tailscale) error {
	mode, urls, st, rs := remoteSummary(ctx, cfg, ts)
	fmt.Printf("Mode akses: %s\n", modeLabel(mode))
	if st == nil {
		fmt.Println("Tailscale:  tidak terbaca (belum terpasang?)")
	} else {
		fmt.Printf("Tailscale:  %s, %s %v\n", st.BackendState, orDefault(st.DNSName, "-"), st.IPs)
		if len(st.CertDomains) == 0 {
			fmt.Println("            Sertifikat HTTPS belum aktif (perlu untuk serve/public): " + tsCertURL)
		}
	}
	fmt.Printf("Listen:     %s\n", strings.Join(cfg.Listen, ", "))
	if rs.ServeOther {
		fmt.Println("Catatan:    ada pengaturan Tailscale Serve lain yang tidak mengarah ke bridge.")
	}
	if len(urls) == 0 {
		fmt.Println("\nBelum ada akses dari perangkat lain. Pilihan:\n  obs-bridge remote tailscale   (paling sederhana)\n  obs-bridge remote serve       (https)")
		return nil
	}
	fmt.Println("\nAlamat MCP untuk perangkat lain:")
	for _, u := range urls {
		fmt.Printf("  %s\n    %s\n    %s\n", u[0], u[1], claudeAddCommand(u[1], "<TOKEN>"))
	}
	if mode == ModeFunnel && !cfg.PublicDashboard {
		fmt.Println("\nLewat Funnel hanya /mcp yang terbuka. Dashboard tetap tertutup untuk internet.")
	}
	return nil
}

// restartIfRunning me-restart service supaya perubahan listen berlaku.
func restartIfRunning() bool {
	out, _ := exec.Command("systemctl", "--user", "is-active", "obs-bridge.service").Output()
	if strings.TrimSpace(string(out)) != "active" {
		return false
	}
	return exec.Command("systemctl", "--user", "restart", "obs-bridge.service").Run() == nil
}

func remoteTailscale(ctx context.Context, cfg *Config, ts *Tailscale) error {
	st, err := ts.Status(ctx)
	if st == nil {
		return &UserError{Msg: "Tailscale tidak bisa dibaca: " + err.Error()}
	}
	if !st.Running() {
		return &UserError{Msg: fmt.Sprintf("Tailscale belum login atau belum aktif (status: %s). Jalankan: tailscale up", orDefault(st.BackendState, "tidak diketahui"))}
	}
	var ip string
	for _, a := range st.IPs {
		if p := net.ParseIP(a); p != nil && p.To4() != nil {
			ip = a
			break
		}
	}
	if ip == "" {
		return errors.New("IP Tailscale (IPv4) tidak ditemukan")
	}
	addr := net.JoinHostPort(ip, cfg.LocalPort())
	if slices.Contains(cfg.Listen, addr) {
		fmt.Printf("Bridge sudah mendengarkan di %s.\n", addr)
	} else {
		if err := setListen(cfg.ConfigPath, append(slices.Clone(cfg.Listen), addr)); err != nil {
			return err
		}
		fmt.Printf("Ditambahkan ke listen di %s: %s\n", cfg.ConfigPath, addr)
		if restartIfRunning() {
			fmt.Println("Service obs-bridge di-restart.")
		} else {
			fmt.Println("Restart bridge supaya berlaku: systemctl --user restart obs-bridge")
		}
	}
	u := "http://" + net.JoinHostPort(st.DNSName, cfg.LocalPort()) + "/mcp"
	fmt.Printf("\nAlamat MCP untuk perangkat di akun Tailscale:\n  %s\n\nDi perangkat lain (buat token dulu: obs-bridge token create <nama>):\n  %s\n", u, claudeAddCommand(u, "<TOKEN>"))
	if _, store, err := openStoreOnly(); err == nil && !store.HasAdminPassword() {
		fmt.Println("\nDashboard dari perangkat lain wajib password admin. Atur dengan: obs-bridge admin-password")
	}
	return nil
}

func remoteTailscaleOff(ctx context.Context, cfg *Config, ts *Tailscale) error {
	var keep []string
	for _, a := range cfg.Listen {
		h, _, err := net.SplitHostPort(a)
		if err == nil && isTailscaleIP(net.ParseIP(h)) {
			continue
		}
		keep = append(keep, a)
	}
	if len(keep) == len(cfg.Listen) {
		fmt.Println("Bridge tidak mendengarkan di IP Tailscale.")
		return nil
	}
	if len(keep) == 0 {
		keep = []string{"127.0.0.1:" + cfg.LocalPort()}
	}
	if err := setListen(cfg.ConfigPath, keep); err != nil {
		return err
	}
	fmt.Printf("IP Tailscale dihapus dari listen di %s.\n", cfg.ConfigPath)
	if restartIfRunning() {
		fmt.Println("Service obs-bridge di-restart.")
	} else {
		fmt.Println("Restart bridge supaya berlaku: systemctl --user restart obs-bridge")
	}
	return nil
}

// checkRunningBridge memastikan service yang sedang jalan sudah memakai
// pemeriksaan asal permintaan (US-33). Versi lama menganggap semua permintaan
// lewat Tailscale Serve sebagai lokal, sehingga dashboard terbuka tanpa password.
func checkRunningBridge(cfg *Config) (running bool, err error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(cfg.LocalURL() + "/api/status")
	if err != nil {
		return false, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var r map[string]json.RawMessage
	if json.Unmarshal(b, &r) != nil || r["remote"] == nil || r["origin"] == nil {
		return true, &UserError{Msg: "Service obs-bridge yang sedang berjalan masih versi lama: permintaan lewat Tailscale akan dianggap lokal dan dashboard terbuka tanpa password.",
			Hint: "Pasang ulang versi ini dulu: obs-bridge install (atau systemctl --user restart obs-bridge setelah mengganti file), lalu ulangi."}
	}
	return true, nil
}

func remoteServe(ctx context.Context, cfg *Config, ts *Tailscale) error {
	running, err := checkRunningBridge(cfg)
	if err != nil {
		return err
	}
	st, err := ts.CheckReady(ctx)
	if err != nil {
		return err
	}
	if err := ts.EnableServe(ctx, cfg.LocalPort()); err != nil {
		return err
	}
	u := "https://" + st.DNSName + "/mcp"
	fmt.Printf("Tailscale Serve aktif (tetap aktif setelah PC restart). Hanya perangkat di akun Tailscale yang bisa masuk.\n\nAlamat MCP:\n  %s\n\nDi perangkat lain:\n  %s\n\nDashboard: https://%s (wajib password admin)\nMatikan dengan: obs-bridge remote off\n", u, claudeAddCommand(u, "<TOKEN>"), st.DNSName)
	if !running {
		fmt.Println("\nPeringatan: bridge belum berjalan di PC ini. Jalankan: systemctl --user start obs-bridge")
	}
	return nil
}

func remotePublic(ctx context.Context, cfg *Config, ts *Tailscale, in io.Reader, out io.Writer) error {
	_, store, err := openStoreOnly()
	if err != nil {
		return err
	}
	if !store.HasAdminPassword() {
		return &UserError{Msg: "Funnel ditolak: password admin belum diatur.", Hint: fmt.Sprintf("Atur dulu (minimal %d karakter): obs-bridge admin-password", PublicMinPassword)}
	}
	long, known := store.AdminPasswordLong()
	if !known {
		pw, err := readSecret("Panjang password admin belum tercatat. Masukkan password admin saat ini untuk diperiksa: ")
		if err != nil {
			return err
		}
		if err := store.RecordAdminPasswordLength(pw); err != nil {
			return &UserError{Msg: "Funnel ditolak: " + err.Error()}
		}
		long, _ = store.AdminPasswordLong()
	}
	if !long {
		return &UserError{Msg: fmt.Sprintf("Funnel ditolak: password admin kurang dari %d karakter.", PublicMinPassword), Hint: "Ganti dengan yang lebih panjang: obs-bridge admin-password"}
	}
	running, err := checkRunningBridge(cfg)
	if err != nil {
		return err
	}
	st, err := ts.CheckReady(ctx)
	if err != nil {
		return err
	}
	toks, _ := store.ListTokens()
	var inet []string
	for _, t := range toks {
		if t.Internet {
			inet = append(inet, t.Name)
		}
	}
	u := "https://" + st.DNSName + "/mcp"
	dash := "Dashboard TIDAK ikut terbuka (hanya /mcp)."
	if cfg.PublicDashboard {
		dash = "Dashboard IKUT terbuka ke internet (public_dashboard = true), dilindungi password admin."
	}
	fmt.Fprintf(out, `PERHATIAN: Tailscale Funnel membuka bridge ke SELURUH INTERNET.

Siapa yang bisa mengakses:
  - Siapa saja di internet yang tahu alamat %s
    (nama ini tercatat di log sertifikat publik, jadi mudah ditemukan).
  - Hanya agent yang membawa token berizin internet yang bisa memakai tool.
    Token berizin internet saat ini: %s
  - %s

Risikonya:
  - Kalau token bocor, orang lain bisa mengganti scene, menyembunyikan source,
    mengunggah file, dan mengubah siaran yang sedang ditonton.
  - Bridge diblokir sementara untuk alamat yang 10 kali mengirim token salah,
    tetapi tidak bisa mencegah pemakaian token yang bocor. Cabut token itu.
  - Funnel tetap aktif setelah PC restart sampai dimatikan dengan:
    obs-bridge remote off

`, u, orDefault(strings.Join(inet, ", "), "belum ada (izinkan dengan: obs-bridge token internet <id> ya)"), dash)
	fmt.Fprint(out, "Ketik ya untuk menyalakan Funnel: ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(strings.ToLower(line)) != "ya" {
		fmt.Fprintln(out, "Dibatalkan. Funnel tidak dinyalakan.")
		return nil
	}
	if err := ts.EnableFunnel(ctx, cfg.LocalPort()); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nFunnel AKTIF. Alamat MCP publik:\n  %s\n\nDi perangkat lain:\n  %s\n\nMatikan kapan saja: obs-bridge remote off (atau tombol \"Matikan akses luar\" di aplikasi).\n", u, claudeAddCommand(u, "<TOKEN>"))
	if !running {
		fmt.Fprintln(out, "\nPeringatan: bridge belum berjalan di PC ini. Jalankan: systemctl --user start obs-bridge")
	}
	return nil
}
