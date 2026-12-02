package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// api berbicara dengan service obs-bridge lewat API dashboard di localhost.
type api struct {
	base string
	c    *http.Client
	up   *http.Client // tanpa batas waktu, untuk upload besar
}

// bridgeURL membaca alamat bridge dari config (alamat loopback pertama).
func bridgeURL() string {
	if v := os.Getenv("OBS_BRIDGE_URL"); v != "" {
		return v
	}
	path := os.Getenv("OBS_BRIDGE_CONFIG")
	if path == "" {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			h, _ := os.UserHomeDir()
			dir = filepath.Join(h, ".config")
		}
		path = filepath.Join(dir, "obs-bridge", "config.toml")
	}
	var c struct {
		Listen []string `toml:"listen"`
	}
	if _, err := toml.DecodeFile(path, &c); err == nil {
		for _, l := range c.Listen {
			host, port, err := net.SplitHostPort(l)
			if err != nil {
				continue
			}
			if ip := net.ParseIP(host); host == "" || host == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
				return "http://localhost:" + port
			}
		}
	}
	return "http://localhost:8765"
}

func newAPI() *api {
	return &api{base: bridgeURL(), c: &http.Client{Timeout: 15 * time.Second}, up: &http.Client{}}
}

type apiError struct{ msg string }

func (e *apiError) Error() string { return e.msg }

func (a *api) do(client *http.Client, req *http.Request, out any) error {
	resp, err := client.Do(req)
	if err != nil {
		return &apiError{"Bridge tidak bisa dihubungi. Pastikan service obs-bridge berjalan (obs-bridge status)."}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &apiError{e.Error}
		}
		return &apiError{fmt.Sprintf("Bridge menjawab %s", resp.Status)}
	}
	if out == nil {
		return nil
	}
	if p, ok := out.(*[]byte); ok {
		*p = b
		return nil
	}
	return json.Unmarshal(b, out)
}

func (a *api) get(path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, a.base+path, nil)
	if err != nil {
		return err
	}
	return a.do(a.c, req, out)
}

// send mengirim aksi yang mengubah sesuatu (dengan header pelindung CSRF bridge).
func (a *api) send(method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("X-OBS-Bridge", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return a.do(a.c, req, out)
}

// upload mengirim file ke folder aset tanpa memuat seluruh isinya ke memori.
func (a *api) upload(name string, src io.Reader) error {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		fw, err := mw.CreateFormFile("file", name)
		if err == nil {
			_, err = io.Copy(fw, src)
		}
		if err == nil {
			err = mw.Close()
		}
		pw.CloseWithError(err)
	}()
	req, err := http.NewRequest(http.MethodPost, a.base+"/api/assets", pr)
	if err != nil {
		return err
	}
	req.Header.Set("X-OBS-Bridge", "1")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return a.do(a.up, req, nil)
}

func esc(s string) string { return url.PathEscape(s) }

// --- Tipe jawaban API ---

type connStatus struct {
	State   string `json:"state"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
	URL     string `json:"url"`
	WSVer   string `json:"websocket_version"`
}

type output struct {
	Active   bool   `json:"active"`
	Duration string `json:"duration"`
}

type statusResp struct {
	Status struct {
		Bridge struct {
			Version string `json:"version"`
		} `json:"bridge"`
		Connection      connStatus `json:"connection"`
		OBSVersion      string     `json:"obs_version"`
		SceneCollection string     `json:"scene_collection"`
		Profile         string     `json:"profile"`
		ProgramScene    string     `json:"program_scene"`
		PreviewScene    string     `json:"preview_scene"`
		StudioMode      bool       `json:"studio_mode"`
		Streaming       *output    `json:"streaming"`
		Recording       *output    `json:"recording"`
		Stats           *struct {
			FPS   float64 `json:"fps"`
			CPU   float64 `json:"cpu_percent"`
			RSkip int     `json:"render_skipped_frames"`
			OSkip int     `json:"output_skipped_frames"`
		} `json:"stats"`
	} `json:"status"`
	MCPURL   string     `json:"mcp_url"`
	AssetDir string     `json:"asset_dir"`
	Local    bool       `json:"local"`
	Remote   remoteInfo `json:"remote"`
}

type mcpAddress struct {
	Label   string `json:"label"`
	URL     string `json:"url"`
	Command string `json:"command"`
}

type remoteInfo struct {
	Mode            string       `json:"mode"`
	Public          bool         `json:"public"`
	PublicDashboard bool         `json:"public_dashboard"`
	MCPURLs         []mcpAddress `json:"mcp_urls"`
	Error           string       `json:"error"`
	Listen          []struct {
		Addr  string `json:"addr"`
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"listen"`
	Tailscale *struct {
		Running bool     `json:"running"`
		State   string   `json:"state"`
		DNSName string   `json:"dns_name"`
		IPs     []string `json:"ips"`
	} `json:"tailscale"`
}

// origin: asal permintaan di log aktivitas.
type origin struct {
	Kind string `json:"kind"`
	IP   string `json:"ip"`
	Who  string `json:"who"`
	User string `json:"user"`
	Via  string `json:"via"`
}

func (o *origin) String() string {
	if o == nil {
		return "-"
	}
	ip := ""
	if o.IP != "" {
		ip = " · " + o.IP
	}
	switch o.Kind {
	case "lokal":
		return "lokal"
	case "tailscale":
		who := o.Who
		if who == "" {
			who = o.User
		}
		return strings.TrimSpace("Tailscale "+who) + ip
	case "lan":
		return "jaringan lokal" + ip
	}
	if o.Via == "funnel" {
		return "internet (Funnel)" + ip
	}
	return "internet" + ip
}

type scene struct {
	Name      string `json:"name"`
	IsProgram bool   `json:"is_program"`
	IsPreview bool   `json:"is_preview"`
}

type sceneItem struct {
	Name    string  `json:"name"`
	Kind    string  `json:"kind"`
	Visible bool    `json:"visible"`
	Locked  bool    `json:"locked"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
}

type asset struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Size     int64     `json:"size_bytes"`
	Kind     string    `json:"kind"`
	Modified time.Time `json:"modified"`
	UsedBy   []string  `json:"used_by"`
}

type assetsResp struct {
	Folder     string  `json:"folder"`
	Files      []asset `json:"files"`
	UsageKnown bool    `json:"usage_known"`
}

type token struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Scope    string    `json:"scope"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used"`
	Internet bool      `json:"internet"`
}

type newTokenResp struct {
	Token   token  `json:"token"`
	Secret  string `json:"secret"`
	Command string `json:"command"`
}

type activity struct {
	Time   time.Time `json:"time"`
	Token  string    `json:"token"`
	Tool   string    `json:"tool"`
	Args   string    `json:"args"`
	OK     bool      `json:"ok"`
	Result string    `json:"result"`
	Origin *origin   `json:"origin"`
}

var errNoScene = errors.New("belum ada scene dipilih")
