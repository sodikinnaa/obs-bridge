<p align="center"><img src="web/icon.svg" width="96" alt="Logo OBS Bridge"></p>

<h1 align="center">OBS Bridge</h1>

<p align="center">
Penghubung agent AI (Claude Code dan klien MCP lain) ke <b>OBS Studio</b>.<br>
Agent bisa menyiapkan scene, mengubah source, dan memasukkan file ke OBS. Kamu memantau dan mengatur aksesnya dari aplikasi desktop.
</p>

---

```
Agent (Claude) ──HTTP + token──▶ OBS Bridge ──ws://127.0.0.1:4455──▶ OBS Studio
  di PC ini, atau perangkat lain   ├─ /mcp   endpoint MCP (wajib token)
  lewat Tailscale                  ├─ /      dashboard web
                                   └─ aplikasi desktop (Fyne)
```

Satu binary Go berjalan di background (systemd user service) di PC yang menjalankan OBS. Password obs-websocket tidak pernah keluar dari PC ini: bridge membacanya sendiri dari config OBS.

## Fitur

**Untuk agent (35 tool MCP)**
- Status OBS: scene Program/Preview, streaming/recording, FPS, CPU, frame terlewat.
- Scene: buat, ganti nama, hapus, duplikat, pindah ke Program/Preview, transisi, dan paket scene siap live (Starting Soon, Live, BRB, Ending).
- Source: tambah gambar/video/browser/teks/warna, ubah isi, posisi dan ukuran dengan preset (`full`, `kanan-bawah`, ...), tampil/sembunyi, kunci, urutan, filter, dan audio.
- File: upload dari path, URL, atau base64, sekaligus dipasang ke source.
- Screenshot scene supaya agent bisa mengecek hasilnya sendiri.
- `obs_request` untuk request obs-websocket 5 apa pun yang belum punya tool sendiri.

**Untuk streamer**
- Aplikasi desktop native dengan tema terang, gelap, atau ikuti sistem: status, scene dengan screenshot, aset (seret file ke jendela), token, dan log aktivitas.
- Dashboard web dengan isi yang sama, untuk dibuka dari perangkat lain.
- Token per agent (`read` atau `full`) yang bisa dicabut kapan saja. Semua aksi tercatat di log selama 30 hari.

**Pengaman**
- Saat live, perubahan pada scene yang sedang tayang ditolak kecuali agent menyertakan `confirm_live: true`.
- Request yang bisa menghentikan siaran atau mengganti profile wajib `confirm: true`.
- Unduhan dari URL ke alamat lokal atau jaringan privat diblokir.
- Dashboard dilindungi dari CSRF dan DNS rebinding. Dari alamat selain PC ini, dashboard wajib password admin.
- Error OBS diterjemahkan ke Bahasa Indonesia, lengkap dengan saran perbaikan.

**Akses dari luar lewat Tailscale**
- Alamat tetap untuk agent di laptop atau server lain, dari privat sampai publik (lihat [Akses dari perangkat lain](#akses-dari-perangkat-lain)).
- Asal setiap permintaan (lokal, perangkat Tailscale, internet) tercatat di log.
- Alamat yang berkali-kali salah token diblokir sementara.
- Token baru hanya bisa dipakai dari internet kalau diizinkan khusus.

## Kebutuhan

- Linux dengan systemd. Dikembangkan di Ubuntu 24.04 dengan OBS snap; OBS dari apt atau flatpak juga dikenali.
- OBS Studio 28 atau lebih baru (sudah termasuk obs-websocket 5).
- Go 1.26 atau lebih baru untuk build.
- Library pengembangan untuk aplikasi desktop (Fyne). Di Ubuntu:
  ```bash
  sudo apt install gcc libgl1-mesa-dev xorg-dev libxkbcommon-dev libwayland-dev wayland-protocols
  ```
- Opsional: [Tailscale](https://tailscale.com) untuk akses dari perangkat lain.

## Download

Ambil versi terbaru di halaman [Releases](https://github.com/sodikinnaa/obs-bridge/releases/latest):

| Sistem | File | Cara pasang |
|---|---|---|
| Debian / Ubuntu | `obs-bridge_<versi>_amd64.deb` (atau `arm64`) | `sudo apt install ./obs-bridge_<versi>_amd64.deb` lalu `systemctl --user enable --now obs-bridge.service` |
| Linux lain | `obs-bridge_<versi>_linux_amd64.tar.gz` (atau `arm64`) | ekstrak, lalu `./install.sh` (tanpa sudo, memasang ke `~/.local/bin`) |

| Windows | `obs-bridge_<versi>_windows_amd64.exe` (atau `arm64`), atau `.zip` berisi exe, README, dan LICENSE | lihat [Windows](#windows) |

Setelah terpasang, lanjutkan dari langkah 1 dan 3 di bawah.

## Windows

Build Windows berisi **bridge saja** (`obs-bridge.exe`, tanpa aplikasi desktop dan tanpa service otomatis). Fitur MCP, token, dan dashboard web tetap tersedia.

1. Aktifkan WebSocket di OBS (Tools → WebSocket Server Settings → *Enable WebSocket server*). Di Windows password OBS tidak dibaca otomatis; isi `obs_password` di config kalau WebSocket-nya memakai password.
2. Unduh `obs-bridge_<versi>_windows_amd64.exe` dari [Releases](https://github.com/sodikinnaa/obs-bridge/releases/latest) (pilih `arm64` untuk Windows on ARM), simpan misalnya sebagai `C:\obs-bridge\obs-bridge.exe`.
3. Jalankan di PowerShell:
   ```powershell
   .\obs-bridge.exe token create "Claude PC"
   .\obs-bridge.exe serve
   ```
   Biarkan jendela tetap terbuka selama bridge dipakai. Windows SmartScreen mungkin memberi peringatan karena file belum ditandatangani: pilih *More info* lalu *Run anyway*.
4. Daftarkan ke Claude Code seperti biasa: `claude mcp add --transport http obs http://localhost:8765/mcp --header "Authorization: Bearer obsb_..."`

Belum didukung di Windows: `install` / `uninstall` (systemd), `status`, `remote` (memakai `systemctl`), dan aplikasi desktop `obs-bridge-app`. Untuk jalan otomatis saat login, buat shortcut ke `obs-bridge.exe serve` di folder `shell:startup`. Config ada di folder profil pengguna (`%USERPROFILE%\.config\obs-bridge\config.toml`), dan lokasi data mengikuti pola yang sama.

## Pasang dari source

1. **Aktifkan WebSocket di OBS (sekali saja):** Tools → WebSocket Server Settings → centang *Enable WebSocket server* → Apply. Password tidak perlu disalin.

2. **Build dan pasang:**
   ```bash
   git clone https://github.com/sodikinnaa/obs-bridge.git
   cd obs-bridge
   go build -o obs-bridge .
   go build -o obs-bridge-app ./cmd/obs-bridge-app   # build pertama sekitar 2 menit
   install -m 755 obs-bridge obs-bridge-app ~/.local/bin/
   obs-bridge install
   ```
   Service jalan otomatis setiap login. Aplikasi **OBS Bridge** muncul di menu aplikasi, atau buka dengan `obs-bridge open`. Menutup aplikasi tidak mematikan service.

3. **Buat token dan daftarkan ke Claude Code.** Buat token di aplikasi (tab **Token**), lalu salin perintah yang ditampilkan. Bisa juga dari terminal:
   ```bash
   obs-bridge token create "Claude PC"
   claude mcp add --transport http obs http://localhost:8765/mcp --header "Authorization: Bearer obsb_..."
   ```
   Restart Claude Code, lalu coba: *"lihat scene OBS saya"*.

## Perintah

| Perintah | Fungsi |
|---|---|
| `obs-bridge open` | buka aplikasi desktop (opsi `obs-bridge-app --tab scene --theme light\|dark\|system`) |
| `obs-bridge status` | cek service, koneksi ke OBS, dan mode akses |
| `obs-bridge token create <nama> [--scope read\|full] [--internet]` | buat token (hanya ditampilkan sekali) |
| `obs-bridge token list` / `token revoke <id>` | lihat / cabut token |
| `obs-bridge token internet <id> ya\|tidak` | izinkan atau larang token dipakai dari internet |
| `obs-bridge admin-password` | password dashboard untuk akses dari perangkat lain |
| `obs-bridge remote [status\|tailscale\|serve\|public\|off]` | atur akses dari luar (lihat di bawah) |
| `obs-bridge uninstall` | copot service dan ikon (token dan log tetap disimpan) |

## Akses dari perangkat lain

Bridge awalnya hanya bisa dibuka dari PC ini. Ada tiga tingkat akses lewat Tailscale:

| Perintah | Siapa yang bisa akses | Alamat MCP |
|---|---|---|
| `obs-bridge remote tailscale` | perangkat di akun Tailscale-mu | `http://<nama-pc>.<tailnet>.ts.net:8765/mcp` |
| `obs-bridge remote serve` | perangkat di akun Tailscale-mu | `https://<nama-pc>.<tailnet>.ts.net/mcp` |
| `obs-bridge remote public` | **semua orang di internet** (Tailscale Funnel) | `https://<nama-pc>.<tailnet>.ts.net/mcp` |

`obs-bridge remote off` mematikan Serve dan Funnel. Aplikasi desktop juga punya tombol **Matikan akses luar**.

- Alamat Tailscale tetap walaupun PC restart atau pindah jaringan. Supaya tidak perlu login ulang tiap 180 hari, matikan *key expiry* untuk PC ini di admin console Tailscale.
- `serve` dan `public` butuh HTTPS aktif di tailnet (admin console → DNS → HTTPS Certificates). Kalau Tailscale menolak izin, jalankan sekali `sudo tailscale set --operator=$USER`.
- Dari perangkat lain, dashboard selalu minta password admin. Atur dulu dengan `obs-bridge admin-password`.
- `remote public` minta konfirmasi dan password admin minimal 12 karakter. Lewat Funnel hanya `/mcp` yang terbuka; dashboard ikut terbuka hanya kalau `public_dashboard = true`. Token harus diizinkan dari internet (`--internet`).

Bridge ini bisa mengubah siaran yang sedang ditonton. Pakai `remote public` hanya kalau agent-nya memang tidak bisa ikut Tailscale, dan matikan setelah tidak dipakai.

## Config

`~/.config/obs-bridge/config.toml` (dibuat otomatis):

```toml
listen = ["127.0.0.1:8765"]   # `remote tailscale` menambahkan IP Tailscale di sini
allowed_hosts = []             # nama host tambahan untuk dashboard (nama Tailscale dikenali otomatis)
public_dashboard = false       # dashboard ikut terbuka lewat Funnel?
obs_url = "ws://127.0.0.1:4455"
obs_password = ""              # kosong = dibaca otomatis dari config OBS
asset_dir = "~/OBS-Assets"     # harus bisa dibaca OBS (untuk OBS snap: di dalam home, bukan folder tersembunyi)
max_download_mb = 500
```

Data (token dalam bentuk hash, password admin, log aktivitas) disimpan di `~/.local/share/obs-bridge/` dengan izin baca hanya untuk pemiliknya.

## Pengembangan

```bash
go test -race ./...
```

CI (`.github/workflows/ci.yml`) menjalankan gofmt, vet, test, dan build di setiap push ke `main`. Rilis dibuat otomatis saat tag versi didorong:

```bash
git tag v0.2.0 && git push origin v0.2.0
```

Workflow `release.yml` membangun `obs-bridge` dan `obs-bridge-app` untuk amd64 dan arm64 di Ubuntu 22.04, membuat paket `.deb` (nfpm) dan arsip `tar.gz`, lalu mengunggahnya ke GitHub Release beserta `checksums.txt`.

Test memakai OBS palsu (`fakeobs_test.go`) yang meniru protokol obs-websocket 5, dan `tailscale` palsu, jadi tidak menyentuh OBS maupun Tailscale asli.

Struktur:

| File | Isi |
|---|---|
| `main.go`, `remote.go` | CLI, service systemd, perintah `remote` |
| `obs.go` | klien obs-websocket 5 dengan reconnect otomatis |
| `bridge.go`, `assets.go` | logika scene, source, transform, upload |
| `tools.go` | definisi tool MCP |
| `web.go`, `origin.go`, `tailscale.go` | HTTP, dashboard API, asal permintaan, Tailscale |
| `store.go` | token, password admin, log aktivitas |
| `web/` | dashboard web |
| `cmd/obs-bridge-app/` | aplikasi desktop (Fyne) |
| `docs/user-stories.md` | user story dan statusnya |

## Lisensi

[MIT](LICENSE)
