package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func iconPath() string {
	return filepath.Join(xdgDir("XDG_DATA_HOME", ".local/share"), "icons", "hicolor", "scalable", "apps", "obs-bridge.svg")
}

// appExe mencari obs-bridge-app di folder yang sama dengan obs-bridge, lalu di PATH.
func appExe() string {
	if exe, err := os.Executable(); err == nil {
		exe, _ = filepath.EvalSymlinks(exe)
		p := filepath.Join(filepath.Dir(exe), "obs-bridge-app")
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p
		}
	}
	if p, err := exec.LookPath("obs-bridge-app"); err == nil {
		return p
	}
	return ""
}

// cmdOpen membuka aplikasi desktop OBS Bridge.
func cmdOpen() error {
	app := appExe()
	if app == "" {
		return errors.New("obs-bridge-app tidak ditemukan. Build dengan: go build -o obs-bridge-app ./cmd/obs-bridge-app, lalu taruh di folder yang sama dengan obs-bridge")
	}
	cmd := exec.Command(app)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("gagal membuka aplikasi: %w", err)
	}
	return cmd.Process.Release()
}

func writeIcon() error {
	b, err := webFS.ReadFile("web/icon.svg")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(iconPath()), 0o755); err != nil {
		return err
	}
	return os.WriteFile(iconPath(), b, 0o644)
}

func desktopEntry(app string) string {
	return fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=OBS Bridge
GenericName=Penghubung Agent ke OBS
Comment=Atur OBS lewat agent: status, scene, aset, token, dan log
Exec=%q
Icon=obs-bridge
Terminal=false
Categories=AudioVideo;Video;
StartupWMClass=OBS Bridge
Keywords=obs;stream;mcp;saweria;
`, app)
}
