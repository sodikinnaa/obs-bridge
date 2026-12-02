package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	// Alamat HTTP yang didengarkan bridge. Tambahkan IP Tailscale supaya agent
	// dari komputer lain bisa masuk, misalnya "100.101.102.103:8765".
	Listen []string `toml:"listen"`
	// Nama host tambahan yang boleh dipakai membuka dashboard (misalnya nama MagicDNS Tailscale).
	AllowedHosts []string `toml:"allowed_hosts"`
	OBSURL       string   `toml:"obs_url"`
	// Kosongkan supaya password dibaca otomatis dari config obs-websocket.
	OBSPassword   string `toml:"obs_password"`
	AssetDir      string `toml:"asset_dir"`
	MaxDownloadMB int    `toml:"max_download_mb"`
	// Kalau true, dashboard dan API dashboard juga terbuka lewat Tailscale Funnel
	// (internet), tetap dengan password admin. Default: hanya /mcp yang terbuka.
	PublicDashboard bool `toml:"public_dashboard"`

	ConfigPath string `toml:"-"`
	DataDir    string `toml:"-"`
}

const defaultConfig = `# Config OBS Bridge

# Alamat yang didengarkan. Tambahkan IP Tailscale PC ini supaya agent dari
# laptop lain bisa masuk (atau jalankan: obs-bridge remote tailscale), misalnya:
# listen = ["127.0.0.1:8765", "100.101.102.103:8765"]
# Kalau sebuah alamat belum ada (misalnya Tailscale mati), bridge tetap jalan
# di alamat lain dan mencoba lagi tiap 30 detik.
listen = ["127.0.0.1:8765"]

# Nama host tambahan untuk membuka dashboard. Nama MagicDNS dan IP Tailscale
# sudah diterima otomatis.
allowed_hosts = []

# Lewat Tailscale Funnel (obs-bridge remote public) hanya /mcp yang terbuka ke
# internet. Ubah ke true kalau dashboard juga perlu dibuka dari internet
# (tetap wajib password admin).
public_dashboard = false

# Alamat obs-websocket.
obs_url = "ws://127.0.0.1:4455"

# Kosongkan supaya password dibaca otomatis dari config obs-websocket di OBS.
obs_password = ""

# Folder tempat file yang diunggah disimpan. Harus bisa dibaca OBS snap
# (di dalam home, bukan folder tersembunyi, atau di /media).
asset_dir = "~/OBS-Assets"

# Batas ukuran unduhan dari URL, dalam MB.
max_download_mb = 500
`

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func xdgDir(env, fallback string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	return filepath.Join(homeDir(), fallback)
}

func expandHome(p string) string {
	if p == "~" {
		return homeDir()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir(), p[2:])
	}
	return p
}

// LoadConfig membaca config; kalau belum ada, file default dibuat.
func LoadConfig() (*Config, error) {
	path := os.Getenv("OBS_BRIDGE_CONFIG")
	if path == "" {
		path = filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "obs-bridge", "config.toml")
	}
	dataDir := os.Getenv("OBS_BRIDGE_DATA")
	if dataDir == "" {
		dataDir = filepath.Join(xdgDir("XDG_DATA_HOME", ".local/share"), "obs-bridge")
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(defaultConfig), 0o600); err != nil {
			return nil, err
		}
	}
	var c Config
	if _, err := toml.DecodeFile(path, &c); err != nil {
		return nil, fmt.Errorf("config %s tidak valid: %w", path, err)
	}
	c.ConfigPath = path
	c.DataDir = dataDir
	c.applyDefaults()
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	if len(c.Listen) == 0 {
		c.Listen = []string{"127.0.0.1:8765"}
	}
	if c.OBSURL == "" {
		c.OBSURL = "ws://127.0.0.1:4455"
	}
	if c.AssetDir == "" {
		c.AssetDir = "~/OBS-Assets"
	}
	c.AssetDir = expandHome(c.AssetDir)
	if c.MaxDownloadMB <= 0 {
		c.MaxDownloadMB = 500
	}
}

// LocalURL adalah alamat dashboard yang bisa dibuka dari PC ini.
func (c *Config) LocalURL() string {
	for _, l := range c.Listen {
		host, port, err := net.SplitHostPort(l)
		if err != nil {
			continue
		}
		if ip := net.ParseIP(host); host == "" || host == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
			return "http://localhost:" + port
		}
	}
	return "http://" + c.Listen[0]
}

// LocalPort adalah port alamat loopback bridge (target Tailscale Serve/Funnel).
func (c *Config) LocalPort() string {
	_, port, err := net.SplitHostPort(strings.TrimPrefix(c.LocalURL(), "http://"))
	if err != nil {
		return "8765"
	}
	return port
}

var listenLineRe = regexp.MustCompile(`(?ms)^listen\s*=\s*\[.*?\]`)

// setListen menulis ulang baris listen di file config tanpa mengubah bagian lain.
func setListen(path string, addrs []string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	q := make([]string, len(addrs))
	for i, a := range addrs {
		q[i] = strconv.Quote(a)
	}
	line := "listen = [" + strings.Join(q, ", ") + "]"
	var out string
	if loc := listenLineRe.FindIndex(b); loc != nil {
		out = string(b[:loc[0]]) + line + string(b[loc[1]:])
	} else {
		out = line + "\n\n" + string(b)
	}
	if _, err := toml.Decode(out, &Config{}); err != nil {
		return fmt.Errorf("gagal mengubah listen di %s: %w", path, err)
	}
	return writeFileAtomic(path, []byte(out))
}

// --- Config obs-websocket milik OBS ---

type obsWSConfig struct {
	ServerEnabled  bool   `json:"server_enabled"`
	AuthRequired   bool   `json:"auth_required"`
	ServerPassword string `json:"server_password"`
	ServerPort     int    `json:"server_port"`
}

func obsWSConfigPaths() []string {
	h := homeDir()
	rel := filepath.Join("obs-studio", "plugin_config", "obs-websocket", "config.json")
	return []string{
		filepath.Join(h, "snap", "obs-studio", "common", ".config", rel),
		filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), rel),
		filepath.Join(h, ".var", "app", "com.obsproject.Studio", "config", rel),
	}
}

func readOBSWSConfig() (*obsWSConfig, string, error) {
	if p := os.Getenv("OBS_WS_CONFIG"); p != "" {
		return readOBSWSConfigAt(p)
	}
	var firstErr error
	for _, p := range obsWSConfigPaths() {
		c, path, err := readOBSWSConfigAt(p)
		if err == nil {
			return c, path, nil
		}
		if firstErr == nil && !errors.Is(err, os.ErrNotExist) {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = errors.New("config obs-websocket tidak ditemukan (OBS belum pernah dibuka?)")
	}
	return nil, "", firstErr
}

func readOBSWSConfigAt(p string) (*obsWSConfig, string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err
	}
	var c obsWSConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, "", fmt.Errorf("%s tidak valid: %w", p, err)
	}
	return &c, p, nil
}

func (c *Config) obsPassword() (string, error) {
	if c.OBSPassword != "" {
		return c.OBSPassword, nil
	}
	if v := os.Getenv("OBS_WS_PASSWORD"); v != "" {
		return v, nil
	}
	wc, _, err := readOBSWSConfig()
	if err != nil {
		return "", err
	}
	return wc.ServerPassword, nil
}

func (c *Config) obsWSEnabled() (bool, bool) {
	wc, _, err := readOBSWSConfig()
	if err != nil {
		return false, false
	}
	return wc.ServerEnabled, true
}
