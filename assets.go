package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

var assetKinds = map[string]string{
	".png": "image", ".jpg": "image", ".jpeg": "image", ".gif": "image", ".webp": "image", ".bmp": "image",
	".mp4": "media", ".mov": "media", ".mkv": "media", ".webm": "media",
	".mp3": "media", ".wav": "media", ".ogg": "media", ".flac": "media",
	".html": "browser",
}

const maxBase64Bytes = 20 << 20

func assetKind(name string) string { return assetKinds[strings.ToLower(filepath.Ext(name))] }

func supportedExts() string {
	var e []string
	for k := range assetKinds {
		e = append(e, strings.TrimPrefix(k, "."))
	}
	slices.Sort(e)
	return strings.Join(e, ", ")
}

func cleanPath(p string) string {
	if strings.HasPrefix(p, "file://") {
		if u, err := url.Parse(p); err == nil {
			p = u.Path
		}
	}
	return filepath.Clean(p)
}

// --- Klien unduhan yang menolak alamat lokal/privat ---

var blockedNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"100.64.0.0/10", "198.18.0.0/15", "0.0.0.0/8", "fc00::/7", "64:ff9b::/96"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

func ipBlocked(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	for _, n := range blockedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

var errBlockedAddr = errors.New("alamat lokal/privat tidak boleh diunduh")

func safeHTTPClient(allowPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !allowPrivate {
		d.Control = func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ipBlocked(ip) {
				return errBlockedAddr
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: 30 * time.Minute,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           d.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("terlalu banyak redirect")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("redirect ke skema selain http/https ditolak")
			}
			return nil
		},
	}
}

// --- Folder aset ---

func (b *Bridge) assetDir() (string, error) {
	d := b.cfg.AssetDir
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", fmt.Errorf("folder aset %s tidak bisa dibuat: %w", d, err)
	}
	return d, nil
}

// safeAssetName memvalidasi nama file di dalam folder aset.
func safeAssetName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", userErr("Nama file %q tidak valid. Pakai nama file saja, tanpa folder.", name)
	}
	if strings.HasPrefix(name, ".") {
		return "", userErr("Nama file tidak boleh diawali titik (file tersembunyi tidak bisa dibaca OBS snap).")
	}
	if assetKind(name) == "" {
		return "", &UserError{Msg: fmt.Sprintf("Jenis file %q tidak didukung.", filepath.Ext(name)), Hint: "pakai salah satu: " + supportedExts()}
	}
	return name, nil
}

func uniqueName(dir, name string) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	cand := name
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, cand)); errors.Is(err, os.ErrNotExist) {
			return cand
		}
		cand = fmt.Sprintf("%s-%d%s", base, i, ext)
	}
}

// saveAsset menulis r ke folder aset lewat file sementara. Kalau r lebih dari
// limit byte, file dibuang.
func (b *Bridge) saveAsset(name string, overwrite bool, r io.Reader, limit int64) (string, int64, error) {
	name, err := safeAssetName(name)
	if err != nil {
		return "", 0, err
	}
	dir, err := b.assetDir()
	if err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(r, limit+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, fmt.Errorf("gagal menyimpan file: %w", err)
	}
	if n > limit {
		return "", 0, userErr("File lebih besar dari batas %d MB, dibatalkan.", limit>>20)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", 0, err
	}
	if !overwrite {
		name = uniqueName(dir, name)
	}
	dest := filepath.Join(dir, name)
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return "", 0, err
	}
	return dest, n, nil
}

type UploadIn struct {
	Path          string `json:"path,omitempty" jsonschema:"path file di PC yang menjalankan bridge"`
	URL           string `json:"url,omitempty" jsonschema:"URL http/https untuk diunduh"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"isi file dalam base64 (untuk agent di komputer lain), maksimal 20 MB"`
	Filename      string `json:"filename,omitempty" jsonschema:"nama file tujuan; default diambil dari path/URL. Wajib kalau pakai content_base64"`
	Overwrite     bool   `json:"overwrite,omitempty" jsonschema:"timpa file dengan nama sama; default false (diberi akhiran angka)"`
	Scene         string `json:"scene,omitempty" jsonschema:"kalau diisi bersama source_name, file langsung dipasang ke source di scene ini"`
	SourceName    string `json:"source_name,omitempty" jsonschema:"nama source yang diganti filenya atau dibuat"`
	ConfirmLive   bool   `json:"confirm_live,omitempty" jsonschema:"izinkan mengubah source yang sedang tayang saat live"`
}

type UploadOut struct {
	File    string `json:"file"`
	Size    int64  `json:"size_bytes"`
	Kind    string `json:"kind"`
	Source  string `json:"source,omitempty"`
	Scene   string `json:"scene,omitempty"`
	Action  string `json:"action,omitempty"`
	Message string `json:"message"`
}

func contentTypeOK(kind, ct string) bool {
	if ct == "" {
		return true
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	switch mt {
	case "application/octet-stream", "binary/octet-stream":
		return true
	}
	switch kind {
	case "image":
		return strings.HasPrefix(mt, "image/")
	case "media":
		return strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "audio/") || mt == "application/ogg"
	case "browser":
		return mt == "text/html"
	}
	return false
}

func (b *Bridge) Upload(ctx context.Context, in UploadIn) (*UploadOut, error) {
	n := 0
	for _, s := range []string{in.Path, in.URL, in.ContentBase64} {
		if s != "" {
			n++
		}
	}
	if n != 1 {
		return nil, userErr("Isi tepat satu dari path, url, atau content_base64.")
	}
	if (in.Scene == "") != (in.SourceName == "") {
		return nil, userErr("scene dan source_name harus diisi bersamaan (atau dikosongkan keduanya).")
	}
	// Cek pengaman live sebelum file disalin, supaya tidak ada file yatim.
	if in.SourceName != "" {
		if _, err := b.requireScene(ctx, in.Scene); err != nil {
			return nil, err
		}
		if err := b.guardSource(ctx, in.SourceName, in.ConfirmLive, "mengganti file-nya"); err != nil {
			return nil, err
		}
	}

	var dest string
	var size int64
	var err error
	switch {
	case in.Path != "":
		p := expandHome(in.Path)
		fi, serr := os.Stat(p)
		if serr != nil {
			return nil, userErr("File %q tidak bisa dibaca: %v", in.Path, serr)
		}
		if !fi.Mode().IsRegular() {
			return nil, userErr("%q bukan file biasa.", in.Path)
		}
		name := in.Filename
		if name == "" {
			name = filepath.Base(p)
		}
		if _, err := safeAssetName(name); err != nil {
			return nil, err
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return nil, oerr
		}
		defer f.Close()
		dest, size, err = b.saveAsset(name, in.Overwrite, f, fi.Size())
	case in.ContentBase64 != "":
		if in.Filename == "" {
			return nil, userErr("filename wajib diisi kalau memakai content_base64.")
		}
		if _, err := safeAssetName(in.Filename); err != nil {
			return nil, err
		}
		data := in.ContentBase64
		if i := strings.Index(data, ";base64,"); i >= 0 && strings.HasPrefix(data, "data:") {
			data = data[i+8:]
		}
		if base64.StdEncoding.DecodedLen(len(data)) > maxBase64Bytes+3 {
			return nil, userErr("content_base64 lebih dari 20 MB. Untuk file besar pakai url atau upload lewat dashboard.")
		}
		raw, derr := base64.StdEncoding.DecodeString(data)
		if derr != nil {
			return nil, userErr("content_base64 bukan base64 yang valid.")
		}
		dest, size, err = b.saveAsset(in.Filename, in.Overwrite, bytes.NewReader(raw), maxBase64Bytes)
	default:
		dest, size, err = b.downloadAsset(ctx, in.URL, in.Filename, in.Overwrite)
	}
	if err != nil {
		return nil, err
	}
	out := &UploadOut{File: dest, Size: size, Kind: assetKind(dest), Message: fmt.Sprintf("File disimpan di %s.", dest)}
	if in.SourceName != "" {
		action, err := b.attachFile(ctx, in.Scene, in.SourceName, dest)
		if err != nil {
			return nil, fmt.Errorf("file sudah disimpan di %s, tetapi gagal dipasang: %s", dest, FriendlyError(err))
		}
		out.Scene, out.Source, out.Action = in.Scene, in.SourceName, action
		out.Message += " " + action
	}
	return out, nil
}

func (b *Bridge) downloadAsset(ctx context.Context, rawURL, name string, overwrite bool) (string, int64, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", 0, userErr("URL harus diawali http:// atau https://.")
	}
	if name == "" {
		name = path.Base(u.Path)
	}
	if _, err := safeAssetName(name); err != nil {
		return "", 0, &UserError{Msg: FriendlyError(err), Hint: "isi filename dengan ekstensi yang benar, misalnya background.png."}
	}
	kind := assetKind(name)
	limit := int64(b.cfg.MaxDownloadMB) << 20
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", "obs-bridge/"+Version)
	resp, err := b.download.Do(req)
	if err != nil {
		if errors.Is(err, errBlockedAddr) {
			return "", 0, userErr("URL menuju alamat lokal atau jaringan privat, ditolak demi keamanan.")
		}
		return "", 0, userErr("Gagal mengunduh %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, userErr("Server menjawab %s untuk %s.", resp.Status, rawURL)
	}
	if !contentTypeOK(kind, resp.Header.Get("Content-Type")) {
		return "", 0, userErr("Isi URL berjenis %q, tidak cocok dengan file %s.", resp.Header.Get("Content-Type"), name)
	}
	if resp.ContentLength > limit {
		return "", 0, userErr("File %d MB lebih besar dari batas %d MB.", resp.ContentLength>>20, b.cfg.MaxDownloadMB)
	}
	return b.saveAsset(name, overwrite, resp.Body, limit)
}

// attachFile memasang file ke source: mengganti path kalau source ada,
// atau membuat source baru sesuai jenis file.
func (b *Bridge) attachFile(ctx context.Context, scene, source, file string) (string, error) {
	kind := assetKind(file)
	var inputKind string
	var settings map[string]any
	switch kind {
	case "image":
		inputKind, settings = "image_source", map[string]any{"file": file}
	case "media":
		inputKind, settings = "ffmpeg_source", map[string]any{"is_local_file": true, "local_file": file}
	case "browser":
		inputKind, settings = "browser_source", map[string]any{"is_local_file": true, "local_file": file}
	}
	existing, _, err := b.findInput(ctx, source)
	if err != nil {
		return "", err
	}
	if existing != nil && existing.Kind != inputKind {
		return "", userErr("Source %q berjenis %s, tidak bisa diisi file %s.", source, existing.Kind, kind)
	}
	if existing == nil && kind == "browser" {
		cw, ch, err := b.canvas(ctx)
		if err != nil {
			return "", err
		}
		settings["width"], settings["height"] = int(cw), int(ch)
	}
	id, added, created, err := b.ensureInScene(ctx, scene, source, inputKind, settings)
	if err != nil {
		return "", err
	}
	switch {
	case created:
		if kind != "browser" {
			_ = b.applyTransform(ctx, scene, id, TransformIn{Preset: "fullscreen"})
		}
		return fmt.Sprintf("Source %s baru %q dibuat di scene %q.", kind, source, scene), nil
	case added:
		return fmt.Sprintf("File source %q diganti dan source ditambahkan ke scene %q.", source, scene), nil
	default:
		return fmt.Sprintf("File source %q diganti.", source), nil
	}
}

type AssetOut struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Size     int64     `json:"size_bytes"`
	Kind     string    `json:"kind"`
	Modified time.Time `json:"modified"`
	UsedBy   []string  `json:"used_by"`
}

func (b *Bridge) ListAssets(ctx context.Context) ([]AssetOut, bool, error) {
	dir, err := b.assetDir()
	if err != nil {
		return nil, false, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	used, uerr := b.usedFiles(ctx)
	known := uerr == nil
	out := []AssetOut{}
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || assetKind(e.Name()) == "" {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		u := used[cleanPath(p)]
		if u == nil {
			u = []string{}
		}
		out = append(out, AssetOut{Name: e.Name(), Path: p, Size: fi.Size(), Kind: assetKind(e.Name()), Modified: fi.ModTime(), UsedBy: u})
	}
	slices.SortFunc(out, func(a, c AssetOut) int { return c.Modified.Compare(a.Modified) })
	return out, known, nil
}

func (b *Bridge) assetPath(name string) (string, error) {
	n, err := safeAssetName(name)
	if err != nil {
		return "", err
	}
	dir, err := b.assetDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, n)
	if !strings.HasPrefix(p, filepath.Clean(dir)+string(filepath.Separator)) {
		return "", userErr("Path di luar folder aset ditolak.")
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", userErr("File %q tidak ada di folder aset.", name)
	}
	if !fi.Mode().IsRegular() {
		return "", userErr("%q bukan file biasa.", name)
	}
	return p, nil
}

func (b *Bridge) DeleteAsset(ctx context.Context, name string) error {
	p, err := b.assetPath(name)
	if err != nil {
		return err
	}
	used, err := b.usedFiles(ctx)
	if err != nil {
		return &UserError{Msg: "Tidak bisa memastikan file ini tidak dipakai OBS, jadi tidak dihapus.", Hint: FriendlyError(err)}
	}
	if u := used[cleanPath(p)]; len(u) > 0 {
		return &UserError{Msg: fmt.Sprintf("File %q masih dipakai source %s.", name, quoteJoin(u)), Hint: "ganti file source itu atau hapus source-nya dulu."}
	}
	return os.Remove(p)
}

var osStat = os.Stat
