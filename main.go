package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"
)

const usage = `OBS Bridge %s: penghubung agent (MCP) ke OBS Studio.

Pemakaian:
  obs-bridge [serve]                 jalankan bridge (dipakai oleh service)
  obs-bridge install                 pasang service systemd (otomatis jalan saat login) dan ikon menu aplikasi
  obs-bridge open                    buka jendela aplikasi OBS Bridge
  obs-bridge uninstall               copot service dan ikon
  obs-bridge status                  cek service, alamat, dan koneksi ke OBS
  obs-bridge token create <nama> [--scope read|full] [--internet]
  obs-bridge token list
  obs-bridge token revoke <id>
  obs-bridge token internet <id> ya|tidak   izinkan/larang token dipakai dari internet (Funnel)
  obs-bridge admin-password          atur password dashboard untuk akses dari komputer lain
  obs-bridge remote [status]         mode akses dari luar (lokal, Tailscale, Serve, Funnel)
  obs-bridge remote tailscale [off]  dengarkan di IP Tailscale (http://<nama>.ts.net:8765)
  obs-bridge remote serve            HTTPS lewat Tailscale Serve (perangkat di akun Tailscale)
  obs-bridge remote public           HTTPS lewat Tailscale Funnel (PUBLIK, perlu konfirmasi)
  obs-bridge remote off              matikan Serve dan Funnel

Config: ~/.config/obs-bridge/config.toml
`

func main() {
	log.SetFlags(log.LstdFlags)
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = cmdServe()
	case "install":
		err = cmdInstall()
	case "uninstall":
		err = cmdUninstall()
	case "status":
		err = cmdStatus()
	case "open":
		err = cmdOpen()
	case "token":
		err = cmdToken(args)
	case "admin-password":
		err = cmdAdminPassword()
	case "remote":
		err = cmdRemote(args)
	case "help", "-h", "--help":
		fmt.Printf(usage, Version)
	case "version", "--version":
		fmt.Println(Version)
	default:
		fmt.Fprintf(os.Stderr, usage, Version)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Gagal:", FriendlyError(err))
		os.Exit(1)
	}
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	return h == "localhost" || (ip != nil && ip.IsLoopback())
}

func newOBS(cfg *Config) *OBS {
	o := &OBS{URL: cfg.OBSURL, Password: cfg.obsPassword}
	if isLoopbackURL(cfg.OBSURL) {
		o.WSEnabled = cfg.obsWSEnabled
	}
	return o
}

func cmdServe() error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	obs := newOBS(cfg)
	go obs.Run(ctx)
	b := NewBridge(cfg, obs, store)
	web := NewWeb(b, NewMCPServer(b))
	handler := web.Handler()

	go func() {
		for {
			_ = store.PruneLog(time.Now())
			select {
			case <-ctx.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	}()

	var (
		smu     sync.Mutex
		servers []*http.Server
	)
	errc := make(chan error, len(cfg.Listen))
	serve := func(addr string, ln net.Listener) {
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		smu.Lock()
		servers = append(servers, srv)
		smu.Unlock()
		web.SetListenResult(addr, nil)
		log.Printf("OBS Bridge %s mendengarkan di http://%s (dashboard) dan http://%s/mcp (MCP)", Version, addr, addr)
		go func() { errc <- srv.Serve(ln) }()
	}
	onFail := func(addr string, err error) { web.SetListenResult(addr, err) }
	if err := startListeners(ctx, cfg.Listen, net.Listen, serve, onFail, 30*time.Second); err != nil {
		return err
	}
	log.Printf("OBS: %s, folder aset: %s", cfg.OBSURL, cfg.AssetDir)

	go func() {
		last := ""
		for ctx.Err() == nil {
			st := obs.Status()
			if st.State != last {
				log.Printf("Status OBS: %s. %s", st.State, st.Message)
				last = st.State
			}
			time.Sleep(time.Second)
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	smu.Lock()
	defer smu.Unlock()
	for _, s := range servers {
		s.Shutdown(sctx)
	}
	return nil
}

// startListeners membuka semua alamat listen. Alamat yang gagal (misalnya IP
// Tailscale saat Tailscale mati) dicatat di log dan dicoba lagi tiap retry,
// sementara alamat lain tetap dilayani. Error hanya kalau tidak satu pun terbuka.
func startListeners(ctx context.Context, addrs []string, listen func(network, addr string) (net.Listener, error),
	serve func(addr string, ln net.Listener), onFail func(addr string, err error), retry time.Duration) error {
	var failed []string
	var firstErr error
	for _, addr := range addrs {
		ln, err := listen("tcp", addr)
		if err != nil {
			log.Printf("Peringatan: tidak bisa mendengarkan %s: %v. Bridge tetap jalan di alamat lain dan mencoba lagi tiap %s.", addr, err, retry)
			onFail(addr, err)
			failed = append(failed, addr)
			if firstErr == nil {
				firstErr = fmt.Errorf("tidak bisa mendengarkan %s: %w", addr, err)
			}
			continue
		}
		serve(addr, ln)
	}
	if len(failed) == len(addrs) {
		if firstErr == nil {
			firstErr = errors.New("tidak ada alamat listen di config")
		}
		return firstErr
	}
	if len(failed) > 0 {
		go func() {
			for len(failed) > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(retry):
				}
				var still []string
				for _, addr := range failed {
					ln, err := listen("tcp", addr)
					if err != nil {
						onFail(addr, err)
						still = append(still, addr)
						continue
					}
					log.Printf("Alamat %s sekarang tersedia.", addr)
					serve(addr, ln)
				}
				failed = still
			}
		}()
	}
	return nil
}

// --- install / uninstall ---

func unitPath() string {
	return filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "systemd", "user", "obs-bridge.service")
}

func desktopPath() string {
	return filepath.Join(xdgDir("XDG_DATA_HOME", ".local/share"), "applications", "obs-bridge.desktop")
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func cmdInstall() error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	unit := fmt.Sprintf(`[Unit]
Description=OBS Bridge (MCP + dashboard untuk OBS Studio)
After=graphical-session.target network-online.target

[Service]
ExecStart=%q serve
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, exe)
	if err := os.MkdirAll(filepath.Dir(unitPath()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath(), []byte(unit), 0o644); err != nil {
		return err
	}
	if err := writeIcon(); err != nil {
		return err
	}
	app := appExe()
	if app == "" {
		app = filepath.Join(filepath.Dir(exe), "obs-bridge-app")
		fmt.Println("Peringatan: obs-bridge-app belum ada di", filepath.Dir(exe), "; ikon menu akan berfungsi setelah file itu ditaruh di sana.")
	}
	desktop := desktopEntry(app)
	if err := os.MkdirAll(filepath.Dir(desktopPath()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(desktopPath(), []byte(desktop), 0o644); err != nil {
		return err
	}
	if err := run("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := run("systemctl", "--user", "enable", "--now", "obs-bridge.service"); err != nil {
		return err
	}
	_ = run("systemctl", "--user", "restart", "obs-bridge.service")
	fmt.Printf("Terpasang.\n- Service: %s (otomatis jalan saat login)\n- Aplikasi: \"OBS Bridge\" di menu aplikasi (atau jalankan: obs-bridge open)\n- Dashboard: %s\n- Config: %s\n", unitPath(), cfg.LocalURL(), cfg.ConfigPath)
	return nil
}

func cmdUninstall() error {
	_ = run("systemctl", "--user", "disable", "--now", "obs-bridge.service")
	for _, p := range []string{unitPath(), desktopPath(), iconPath()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_ = run("systemctl", "--user", "daemon-reload")
	fmt.Println("Service dan ikon dicopot. Config dan data (token, log) tidak dihapus.")
	return nil
}

func cmdStatus() error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	out, _ := exec.Command("systemctl", "--user", "is-active", "obs-bridge.service").Output()
	svc := strings.TrimSpace(string(out))
	if svc == "" {
		svc = "tidak terpasang"
	}
	fmt.Printf("Service:   %s\nDashboard: %s\nMCP:       %s/mcp\n", svc, cfg.LocalURL(), cfg.LocalURL())
	printRemote(context.Background(), cfg, NewTailscale(nil))
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(cfg.LocalURL() + "/api/status")
	if err != nil {
		fmt.Println("Bridge:    tidak menjawab (", err, ")")
		return nil
	}
	defer resp.Body.Close()
	var r struct {
		Status OBSStatusOut `json:"status"`
	}
	b, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(b, &r); err != nil {
		fmt.Println("Bridge:    jawaban tidak dikenali:", strings.TrimSpace(string(b)))
		return nil
	}
	c := r.Status.Connection
	fmt.Printf("OBS:       %s (%s)\n           %s\n", c.State, c.URL, c.Message)
	if c.Fix != "" {
		fmt.Printf("           Saran: %s\n", c.Fix)
	}
	if c.State == StateConnected {
		fmt.Printf("           OBS %s, Program: %s\n", r.Status.OBSVersion, r.Status.ProgramScene)
	}
	return nil
}

// --- token & admin ---

func openStoreOnly() (*Config, *Store, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return nil, nil, err
	}
	s, err := OpenStore(cfg.DataDir)
	return cfg, s, err
}

func cmdToken(args []string) error {
	if len(args) == 0 {
		return errors.New("pakai: obs-bridge token create|list|revoke|internet")
	}
	cfg, store, err := openStoreOnly()
	if err != nil {
		return err
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		scope := fs.String("scope", ScopeFull, "izin token: read atau full")
		internet := fs.Bool("internet", false, "boleh dipakai dari internet (Tailscale Funnel)")
		// Izinkan --scope sebelum atau sesudah nama.
		var name []string
		rest := args[1:]
		for len(rest) > 0 {
			if err := fs.Parse(rest); err != nil {
				return err
			}
			rest = fs.Args()
			if len(rest) > 0 {
				name = append(name, rest[0])
				rest = rest[1:]
			}
		}
		t, secret, err := store.CreateToken(strings.Join(name, " "), *scope, *internet)
		if err != nil {
			return err
		}
		where := "lokal dan Tailscale saja"
		if t.Internet {
			where = "boleh dari internet"
		}
		fmt.Printf("Token %q (izin %s, %s) dibuat. Simpan sekarang, token ini tidak akan ditampilkan lagi:\n\n  %s\n\nDaftarkan ke Claude Code:\n\n  %s\n", t.Name, t.Scope, where, secret, claudeAddCommand(cfg.LocalURL()+"/mcp", secret))
	case "list":
		toks, err := store.ListTokens()
		if err != nil {
			return err
		}
		if len(toks) == 0 {
			fmt.Println("Belum ada token. Buat dengan: obs-bridge token create <nama>")
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAMA\tIZIN\tDARI\tDIBUAT\tTERAKHIR DIPAKAI")
		for _, t := range toks {
			last := "-"
			if !t.LastUsed.IsZero() {
				last = t.LastUsed.Local().Format("2006-01-02 15:04")
			}
			from := "lokal+tailscale"
			if t.Internet {
				from = "internet"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Name, t.Scope, from, t.Created.Local().Format("2006-01-02 15:04"), last)
		}
		w.Flush()
	case "internet":
		if len(args) < 3 {
			return errors.New("pakai: obs-bridge token internet <id> ya|tidak")
		}
		var allow bool
		switch strings.ToLower(args[2]) {
		case "ya", "on", "true":
			allow = true
		case "tidak", "off", "false":
		default:
			return errors.New("pakai: obs-bridge token internet <id> ya|tidak")
		}
		t, err := store.SetTokenInternet(args[1], allow)
		if err != nil {
			return err
		}
		if allow {
			fmt.Printf("Token %q sekarang boleh dipakai dari internet (Tailscale Funnel).\n", t.Name)
		} else {
			fmt.Printf("Token %q sekarang hanya bisa dipakai dari PC ini, jaringan lokal, dan Tailscale.\n", t.Name)
		}
	case "revoke":
		if len(args) < 2 {
			return errors.New("pakai: obs-bridge token revoke <id>")
		}
		t, err := store.RevokeToken(args[1])
		if err != nil {
			return err
		}
		fmt.Printf("Token %q dicabut.\n", t.Name)
	default:
		return fmt.Errorf("perintah token %q tidak dikenal", args[0])
	}
	return nil
}

func readSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	var s string
	_, err := fmt.Fscanln(os.Stdin, &s)
	return s, err
}

func cmdAdminPassword() error {
	_, store, err := openStoreOnly()
	if err != nil {
		return err
	}
	pw, err := readSecret(fmt.Sprintf("Password admin baru (minimal 8 karakter, minimal %d untuk Funnel): ", PublicMinPassword))
	if err != nil {
		return err
	}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		pw2, err := readSecret("Ulangi password: ")
		if err != nil {
			return err
		}
		if pw != pw2 {
			return errors.New("password tidak sama")
		}
	}
	if err := store.SetAdminPassword(pw); err != nil {
		return err
	}
	fmt.Println("Password admin disimpan. Dashboard sekarang bisa dibuka dari alamat lain di config (misalnya Tailscale) dengan login.")
	return nil
}
