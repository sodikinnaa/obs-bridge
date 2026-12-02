# User Story: OBS Bridge

**OBS Bridge** adalah satu program Go yang berjalan di background di PC yang menjalankan OBS. Program ini menjadi perantara antara agent (Claude Code) dan OBS Studio:

```
Agent (Claude, di PC ini atau laptop lain lewat Tailscale)
   │  HTTP + Authorization: Bearer <token>
   ▼
OBS Bridge (Go, satu binary, systemd user service)
   ├─ /mcp   → endpoint MCP (Streamable HTTP), wajib token
   ├─ /      → dashboard web
   └─ ws://127.0.0.1:4455 → obs-websocket (password OBS tidak pernah keluar dari bridge)
```

Lewat bridge ini agent bisa menyiapkan scene, mengubah source, dan memasukkan file ke OBS. Streamer memantau dan mengatur aksesnya dari dashboard di browser, mirip dashboard printer CUPS di `localhost:631`.

Setiap user story diberi nomor. Pakai nomor ini di prompt ("kerjakan US-05") dan di pesan commit (`US-05: tool status OBS`).

Setiap kriteria selesai diberi poin, totalnya 10 per story. User story dinyatakan selesai kalau semua kriterianya terpenuhi.

Status:

- ✅ selesai: semua kriteria sudah terpenuhi di kode.
- 🟡 sebagian: fitur ada, tetapi ada kriteria yang belum terpenuhi (ditandai ⚠️).
- ⬜ belum: belum dikerjakan.

Peran: **streamer** (orang yang live, memakai dashboard dan memberi perintah ke agent), **agent** (Claude yang memanggil tool MCP dengan token), **developer** (yang memasang dan merawat bridge).

## Kondisi awal (2 Desember 2026)

- OBS Studio 32.2.0 versi **snap** di Ubuntu 24.04. Config ada di `~/snap/obs-studio/common/.config/obs-studio/`.
- obs-websocket 5.7.4 sudah termuat, port `4455`, auth wajib, password sudah ada. **Server websocket masih mati** (`server_enabled: false`). Setelah dicentang sekali di Tools → WebSocket Server Settings, port ini otomatis hidup setiap kali OBS dibuka, dan mati saat OBS ditutup.
- Snap OBS punya akses `home` dan `removable-media`, jadi file di `~/` (bukan folder tersembunyi) dan `/media/...` bisa dibaca OBS.
- Plugin Move Transition 3.2.2 sudah terpasang.
- Scene collection yang dipakai: "Live Stream" dengan scene Starting Soon, Live, BRB, Ending.
- Go 1.26.4 terpasang. Rencana library: SDK MCP resmi untuk Go (`github.com/modelcontextprotocol/go-sdk`) dan klien obs-websocket `github.com/andreykaipov/goobs`.
- Kode Go sudah ditulis (2 Desember 2026). 23 test lulus dengan `go test -race` memakai OBS palsu. Uji jalan ke OBS asli: bridge mendeteksi "websocket mati" dengan benar; tool belum dicoba ke OBS asli karena websocket belum diaktifkan.
- ⚠️ `obs-bridge install` (systemd service dan ikon menu) sudah ditulis tetapi belum dijalankan di PC ini.

## Fase 1: Bridge dan koneksi

### US-01 Bridge berjalan di background 🟡

Sebagai streamer, saya ingin bridge selalu siap tanpa harus saya buka manual, supaya agent bisa memakai OBS kapan saja.

Kriteria selesai:

- ⚠️ Satu binary `obs-bridge` (Linux amd64). Perintah `obs-bridge install` memasang systemd user service yang otomatis jalan saat login; `obs-bridge uninstall` mencopotnya. (3 poin)
- Config di `~/.config/obs-bridge/config.toml`: alamat dengarkan (default `127.0.0.1:8765`), alamat OBS, folder aset. Bisa ditambah alamat Tailscale supaya agent dari laptop lain bisa masuk. (3 poin)
- Data (token, log aktivitas) disimpan di `~/.local/share/obs-bridge/` dengan izin file `0600`. (2 poin)
- `obs-bridge status` menampilkan apakah service jalan, alamatnya, dan status koneksi ke OBS. (2 poin)

### US-02 Sambung ke OBS ✅

Sebagai streamer, saya ingin bridge tersambung ke OBS sendiri, tanpa saya menyalin password OBS ke mana-mana.

Kriteria selesai:

- Password obs-websocket dibaca otomatis dari `config.json` OBS (path snap dulu, lalu `~/.config/obs-studio/`). Bisa ditimpa di config bridge kalau perlu. (3 poin)
- Kalau OBS belum dibuka, bridge menunggu dan mencoba lagi berkala (maksimal tiap 5 detik). Begitu OBS hidup, bridge tersambung sendiri. Kalau OBS ditutup, bridge kembali menunggu tanpa ikut berhenti. (3 poin)
- Kalau OBS terbuka tetapi websocket belum diaktifkan, atau password salah, status menampilkan penyebabnya dan cara memperbaikinya. (2 poin)
- Password OBS tidak pernah muncul di log, dashboard, atau hasil tool. (2 poin)

### US-03 Token akses ✅

Sebagai streamer, saya ingin memberi setiap agent tokennya sendiri, supaya saya bisa mencabut satu agent tanpa mengganggu yang lain.

Kriteria selesai:

- Token dibuat dengan nama (misalnya "Claude PC", "Claude laptop") dan izin: `read` (hanya melihat) atau `full` (boleh mengubah). (3 poin)
- Token acak minimal 32 byte, berawalan `obsb_`, hanya ditampilkan sekali saat dibuat, dan disimpan sebagai hash. (3 poin)
- Token bisa dicabut dan langsung tidak berlaku. Setiap token mencatat kapan dibuat dan kapan terakhir dipakai. (2 poin)
- Token juga bisa dibuat dari terminal (`obs-bridge token create <nama>`), untuk setup tanpa dashboard. (2 poin)

### US-04 Endpoint MCP ✅

Sebagai agent, saya ingin tersambung ke bridge lewat MCP dengan token saya.

Kriteria selesai:

- Endpoint `/mcp` memakai transport Streamable HTTP. (3 poin)
- Tanpa `Authorization: Bearer <token>` atau dengan token yang salah/dicabut, jawabannya 401. Token `read` yang memanggil tool pengubah ditolak dengan pesan jelas. (3 poin)
- Pendaftaran cukup satu perintah, dan perintah ini ditampilkan di dashboard saat token dibuat: `claude mcp add --transport http obs http://localhost:8765/mcp --header "Authorization: Bearer <token>"`. (2 poin)
- Kalau OBS belum tersambung, tool tetap bisa dipanggil dan mengembalikan pesan "OBS belum tersambung" beserta penyebabnya, bukan error koneksi MCP. (2 poin)

### US-05 Status OBS ✅

Sebagai streamer, saya ingin bertanya "OBS lagi gimana?" dan dapat ringkasan.

Kriteria selesai:

- Tool `obs_status` mengembalikan versi OBS, scene collection, profile, scene di Program dan Preview, dan apakah Studio Mode aktif. (5 poin)
- Juga status streaming dan recording (aktif/tidak, durasi). (3 poin)
- Juga FPS aktif, CPU, dan frame yang terlewat (dari `GetStats`). (2 poin)

## Fase 2: Dashboard

### US-06 Akses dashboard 🟡

Sebagai streamer, saya ingin membuka dashboard semudah membuka aplikasi.

Kriteria selesai:

- ⚠️ `obs-bridge install` juga memasang ikon "OBS Bridge" di menu aplikasi Ubuntu yang membuka `http://localhost:8765` di browser. (3 poin)
- Dari `127.0.0.1` dashboard langsung terbuka. Dari alamat lain (misalnya Tailscale) dashboard meminta password admin. (4 poin)
- Password admin diatur lewat `obs-bridge admin-password`, disimpan sebagai hash. Kalau belum diatur, dashboard hanya bisa dibuka dari `127.0.0.1`. (3 poin)

### US-07 Halaman status ✅

Sebagai streamer, saya ingin melihat sekilas apakah semuanya siap sebelum live.

Kriteria selesai:

- Menampilkan status koneksi OBS (tersambung, menunggu OBS, websocket mati, password salah) beserta langkah perbaikannya. (4 poin)
- Menampilkan scene di Program dan Preview, status live dan recording, FPS, dan frame terlewat. (4 poin)
- Diperbarui otomatis tanpa reload halaman (paling lambat tiap 2 detik). (2 poin)

### US-08 Halaman token ✅

Sebagai streamer, saya ingin mengelola token agent dari dashboard.

Kriteria selesai:

- Tabel token: nama, izin, dibuat, terakhir dipakai. (3 poin)
- Tombol "Buat token": token dan perintah `claude mcp add` lengkap ditampilkan sekali, dengan tombol salin. (4 poin)
- Tombol "Cabut" dengan konfirmasi. (3 poin)

### US-09 Halaman scene dan source ✅

Sebagai streamer, saya ingin mengecek hasil kerja agent tanpa membuka OBS.

Kriteria selesai:

- Daftar scene; klik scene menampilkan source di dalamnya dan screenshot scene itu. (4 poin)
- Tombol pindah scene ke Program atau Preview. (3 poin)
- Toggle tampil/sembunyi per source. (3 poin)

### US-10 Halaman aset ✅

Sebagai streamer, saya ingin memasukkan file ke folder aset OBS dari browser.

Kriteria selesai:

- Upload dengan drag & drop atau pilih file, ditambah progress bar. (4 poin)
- Daftar file: nama, ukuran, jenis, tanggal, dan source yang memakainya. Gambar ditampilkan thumbnail-nya. (4 poin)
- Tombol hapus, ditolak kalau file masih dipakai source. (2 poin)

### US-11 Log aktivitas ✅

Sebagai streamer, saya ingin tahu agent mana mengubah apa, supaya bisa melacak kalau tampilan tiba-tiba berubah.

Kriteria selesai:

- Setiap pemanggilan tool dicatat: waktu, nama token, tool, ringkasan argumen, berhasil/gagal. (4 poin)
- Dashboard menampilkan log terbaru dan bisa difilter per token. (3 poin)
- Log disimpan 30 hari. Nilai rahasia (password, token, isi file) tidak ikut dicatat. (3 poin)

## Fase 3: Scene

### US-12 Lihat scene dan isinya ✅

Sebagai agent, saya ingin melihat semua scene dan source di dalamnya, supaya tahu apa yang mau diubah sebelum mengubahnya.

Kriteria selesai:

- Tool `list_scenes` mengembalikan nama scene sesuai urutan di OBS, dan menandai mana yang di Program dan Preview. (4 poin)
- Tool `list_sources` untuk satu scene mengembalikan tiap item: nama, jenis input, id item, terlihat/tidak, terkunci/tidak, posisi, dan ukuran. (4 poin)
- Nama scene yang tidak ada menghasilkan error berisi daftar scene yang tersedia. (2 poin)

### US-13 Buat, ganti nama, dan hapus scene ✅

Sebagai streamer, saya ingin menyuruh agent membuat scene baru, misalnya "Sesi Q&A".

Kriteria selesai:

- Tool `create_scene`. Kalau nama sudah ada, tidak membuat duplikat dan melaporkannya. (3 poin)
- Tool `rename_scene`. (2 poin)
- Tool `remove_scene`. Scene yang sedang di Program tidak bisa dihapus. (3 poin)
- Tool `duplicate_scene` menyalin semua source (sebagai referensi ke input yang sama) beserta posisinya. (2 poin)

### US-14 Pindah scene ✅

Sebagai streamer, saya ingin bilang "pindah ke BRB" dan scene-nya berpindah.

Kriteria selesai:

- Tool `switch_scene` dengan target `program` atau `preview`. Default: kalau Studio Mode aktif, ke Preview; kalau tidak, ke Program. (4 poin)
- Tool `transition_to_program` memindahkan Preview ke Program (tombol Transition di Studio Mode). (3 poin)
- Pemindahan memakai transisi yang sedang aktif. (3 poin)

### US-15 Atur transisi ✅

Sebagai streamer, saya ingin memakai transisi Move dari plugin yang sudah terpasang.

Kriteria selesai:

- Tool `list_transitions` mengembalikan transisi yang ada beserta yang aktif. (3 poin)
- Tool `set_transition` mengganti transisi aktif dan durasinya. (4 poin)
- Kalau transisi Move belum dibuat di OBS, pesan error menjelaskan cara menambahkannya (Scene Transitions → + → Move). (3 poin)

### US-16 Siapkan paket scene live ✅

Sebagai streamer, saya ingin menyuruh agent "siapkan scene live Saweria" dan semua scene standar langsung jadi.

Kriteria selesai:

- Tool `setup_scene_pack` membuat scene yang belum ada dari template: Starting Soon, Live, BRB, Ending. (3 poin)
- Template bisa diisi: gambar background, URL Mediashare dan Topup Alert Saweria, judul teks. Source Saweria dibuat sekali lalu dipakai ulang di semua scene. (4 poin)
- Aman diulang: scene atau source yang sudah ada diperbarui, tidak digandakan. (3 poin)

## Fase 4: Source

### US-17 Tambah source ✅

Sebagai agent, saya ingin menambah source ke scene tanpa perlu tahu nama jenis input OBS di Linux.

Kriteria selesai:

- Tool `add_source` dengan jenis yang mudah: `image`, `media`, `browser`, `text`, `color`. Dipetakan ke `image_source`, `ffmpeg_source`, `browser_source`, `text_ft2_source_v2`, `color_source_v3`. (4 poin)
- Kalau nama source sudah ada di scene lain, source itu dipakai ulang di scene ini (bukan input baru), kecuali diminta membuat baru. (3 poin)
- Posisi dan ukuran bisa diisi saat membuat, termasuk preset `fullscreen`. (3 poin)

### US-18 Ubah isi source ✅

Sebagai streamer, saya ingin mengganti URL alert Saweria, teks judul, atau gambar background lewat agent.

Kriteria selesai:

- Tool `get_source_settings` mengembalikan setting source saat ini. (3 poin)
- Tool `update_source_settings` mengubah sebagian setting saja; setting lain tidak berubah. (4 poin)
- Jalan pintas: `set_text` untuk source teks dan `set_browser_url` untuk browser source (sekalian refresh). (3 poin)

### US-19 Atur tampilan source ✅

Sebagai streamer, saya ingin bilang "kecilkan kamera ke pojok kanan bawah" atau "sembunyikan alert".

Kriteria selesai:

- Tool `set_source_transform`: posisi, ukuran (skala atau piksel), rotasi, crop, dan preset posisi (`fullscreen`, `top-left`, `top-right`, `bottom-left`, `bottom-right`, `center`). (5 poin)
- Tool `set_source_visible` dan `set_source_locked`. (3 poin)
- Tool `reorder_source` memindahkan source ke atas, ke bawah, atau ke urutan tertentu. (2 poin)

### US-20 Hapus source ✅

Sebagai agent, saya ingin menghapus source dari scene tanpa sengaja menghapus input yang dipakai scene lain.

Kriteria selesai:

- Tool `remove_source` default hanya mengeluarkan source dari satu scene. (4 poin)
- Opsi `delete_input: true` menghapus input sepenuhnya. Hasilnya menyebutkan scene lain yang ikut kehilangan source itu. (4 poin)
- Source yang terkunci tidak dihapus kecuali `force: true`. (2 poin)

### US-21 Filter source ✅

Sebagai streamer, saya ingin menambah efek (misalnya Move Source atau chroma key) lewat agent.

Kriteria selesai:

- Tool `list_filters` untuk satu source. (2 poin)
- Tool `add_filter`, `update_filter`, `remove_filter`, dan `set_filter_enabled`. (6 poin)
- Jenis filter Move Transition (`move_source_filter`, `move_value_filter`) bisa dipakai. (2 poin)

### US-22 Audio ✅

Sebagai streamer, saya ingin bilang "mute mic" atau "kecilkan suara mediashare".

Kriteria selesai:

- Tool `list_audio` mengembalikan input audio beserta volume (dB) dan status mute. (3 poin)
- Tool `set_volume` (dalam dB atau persen) dan `set_mute` (on/off/toggle). (5 poin)
- Volume di atas 0 dB ditolak supaya suara tidak pecah. (2 poin)

## Fase 5: File

Semua file disimpan di folder aset (default `~/OBS-Assets`, bisa diganti di config). Folder ini bisa dibaca OBS snap.

### US-23 Upload file lewat MCP ✅

Sebagai agent, saya ingin memasukkan file ke OBS, baik saat saya di PC yang sama maupun dari laptop lain.

Kriteria selesai:

- Tool `upload_file` menerima salah satu dari: `path` (file di PC bridge), `url` (http/https), atau `content_base64` (untuk agent dari komputer lain, maksimal 20 MB). (4 poin)
- Nama file yang sudah ada tidak ditimpa kecuali `overwrite: true`; kalau tidak, diberi akhiran angka. (3 poin)
- Hanya ekstensi yang didukung OBS yang diterima (png, jpg, jpeg, gif, webp, bmp, mp4, mov, mkv, webm, mp3, wav, ogg, flac, html). (3 poin)

### US-24 Batasan unduhan dari URL ✅

Sebagai streamer, saya ingin unduhan dari URL tidak memenuhi disk atau mengambil file yang salah.

Kriteria selesai:

- Batas ukuran unduhan (default 500 MB, bisa diubah di config). Unduhan yang melebihi batas dibatalkan dan file setengah jadi dihapus. (4 poin)
- Jenis file dicek dari ekstensi dan `Content-Type`; yang tidak cocok ditolak. (3 poin)
- URL ke alamat lokal atau jaringan privat (`127.0.0.1`, `192.168.x.x`, `10.x.x.x`, dll.) ditolak. (3 poin)

### US-25 Upload sekaligus pasang ✅

Sebagai streamer, saya ingin bilang "pakai gambar ini jadi background BRB" dalam satu langkah.

Kriteria selesai:

- `upload_file` dengan `scene` dan `source_name`: kalau source ada, path-nya diganti; kalau belum ada, source dibuat. (4 poin)
- Jenis source dipilih otomatis dari ekstensi: gambar ke image, video/audio ke media, HTML ke browser source lokal. (4 poin)
- Hasilnya menyebutkan path file dan source yang diubah atau dibuat. (2 poin)

### US-26 Kelola aset lewat MCP ✅

Sebagai agent, saya ingin tahu file apa saja yang sudah ada sebelum mengunggah lagi.

Kriteria selesai:

- Tool `list_assets` mengembalikan nama, ukuran, jenis, tanggal, dan source yang memakai tiap file. (4 poin)
- Tool `delete_asset` menghapus file, dan menolak kalau file masih dipakai source mana pun (menyebutkan source-nya). (4 poin)
- Path di luar folder aset (misalnya `../`) ditolak. (2 poin)

## Fase 6: Pengaman dan verifikasi

### US-27 Screenshot untuk cek hasil ✅

Sebagai agent, saya ingin melihat hasil perubahan, supaya bisa memastikan tampilannya benar sebelum lapor ke streamer.

Kriteria selesai:

- Tool `screenshot` untuk satu scene atau source, dikembalikan sebagai gambar MCP. (5 poin)
- Default lebar 960 px supaya ringan; bisa diubah. (2 poin)
- Tanpa argumen, mengambil scene di Program. (3 poin)

### US-28 Pengaman saat live ✅

Sebagai streamer, saya ingin agent tidak merusak tampilan yang sedang ditonton penonton.

Kriteria selesai:

- Saat streaming atau recording aktif, perubahan pada scene yang sedang di Program (hapus source, hapus scene, ganti setting, sembunyikan source) ditolak kecuali `confirm_live: true`. (5 poin)
- Pesan penolakan menjelaskan alasannya dan menyarankan mengubah lewat Preview (Studio Mode). (3 poin)
- Pindah scene dan atur volume tetap boleh tanpa konfirmasi. (2 poin)

### US-29 Perintah mentah ✅

Sebagai developer, saya ingin bisa memanggil request obs-websocket apa pun yang belum punya tool sendiri.

Kriteria selesai:

- Tool `obs_request` dengan `request_type` dan `request_data`, hasilnya JSON mentah. Hanya untuk token `full`. (4 poin)
- Request yang menghentikan stream/recording atau mengubah profile/scene collection ditolak kecuali `confirm: true`. (4 poin)
- Deskripsi tool menyertakan link ke dokumentasi protokol obs-websocket 5. (2 poin)

### US-30 Pesan error yang jelas ✅

Sebagai streamer, saya ingin tahu kenapa perintah gagal tanpa membaca kode error OBS.

Kriteria selesai:

- Error obs-websocket diterjemahkan ke Bahasa Indonesia (misalnya kode 600 "Scene atau source tidak ditemukan"), dengan kode asli tetap disertakan. (4 poin)
- Error menyertakan saran langkah berikutnya bila ada (misalnya daftar nama yang mirip). (3 poin)
- Error tidak membuat bridge berhenti; tool lain dan dashboard tetap jalan. (3 poin)

## Fase 7: Akses dari luar lewat Tailscale

Tujuannya: agent di perangkat lain bisa memakai bridge lewat alamat yang tetap. Ada tiga tingkat, dari yang paling aman:

| Cara | Siapa yang bisa akses | Alamat |
|---|---|---|
| Tailscale biasa | perangkat di akun Tailscale streamer | `http://obs-pc.tailnet-contoh.ts.net:8765` |
| Tailscale Serve | perangkat di akun Tailscale streamer | `https://obs-pc.tailnet-contoh.ts.net` |
| Tailscale Funnel | semua orang di internet | `https://obs-pc.tailnet-contoh.ts.net` |

Kondisi di PC ini (2 Desember 2026):

- Tailscale 1.104.7 terpasang dan login. IP `100.64.0.10`, nama `obs-pc.tailnet-contoh.ts.net`. Keduanya tetap selama perangkat tidak dihapus dari akun Tailscale.
- Sertifikat HTTPS Tailscale sudah aktif untuk nama itu. Serve dan Funnel belum dinyalakan.
- Login perangkat kedaluwarsa 27 Mei 2027 (key expiry belum dimatikan).
- Bridge masih hanya mendengar di `127.0.0.1:8765` sampai `obs-bridge remote tailscale` dijalankan (menambahkan `100.64.0.10:8765` ke `listen`).
- Celah proxy sudah ditutup di kode (US-33): permintaan dari `127.0.0.1` yang membawa header proxy (`Tailscale-User-Login`, `Tailscale-Funnel-Request`, `X-Forwarded-*`, `Forwarded`, dan lain-lain) tidak dianggap lokal. Service yang sedang berjalan harus dipasang ulang dulu (`obs-bridge install`); `obs-bridge remote serve` dan `remote public` menolak jalan kalau service masih versi lama.
- Perintah yang dipakai: `obs-bridge remote [status|tailscale|tailscale off|serve|public|off]`, `obs-bridge token create <nama> --internet`, `obs-bridge token internet <id> ya|tidak`. Config baru: `public_dashboard = false`.
- ⚠️ Serve dan Funnel belum dicoba sungguhan di PC ini (hanya diuji dengan `tailscale` palsu). Saat dicoba pertama kali, `tailscale serve` mungkin minta izin: jalankan sekali `sudo tailscale set --operator=$USER`. Funnel juga harus diizinkan di policy akun Tailscale (atribut `funnel`).

### US-31 Akses privat lewat Tailscale ✅

Sebagai streamer, saya ingin agent di laptop atau server saya bisa memakai bridge lewat alamat Tailscale yang tetap, supaya saya tidak perlu mengubah config agent setiap kali IP rumah berubah.

Kriteria selesai:

- Bridge bisa mendengar di IP Tailscale (`100.64.0.10:8765`) selain `127.0.0.1`, cukup lewat `listen` di config. Kalau IP itu belum ada (Tailscale mati atau belum login), bridge tetap jalan di `127.0.0.1` dan menulis peringatan di log. (3 poin)
- Nama `obs-pc.tailnet-contoh.ts.net` diterima oleh pemeriksaan Host tanpa harus ditulis manual di `allowed_hosts`; bridge membacanya dari `tailscale status`. (2 poin)
- Endpoint MCP dari alamat Tailscale tetap wajib token; dashboard dari alamat itu wajib password admin. (3 poin)
- Halaman Status (aplikasi dan dashboard web) menampilkan alamat MCP lewat Tailscale beserta tombol salin, lengkap dengan perintah `claude mcp add` untuk perangkat lain. (2 poin)

### US-32 HTTPS lewat Tailscale Serve 🟡

Sebagai streamer, saya ingin alamat bridge memakai HTTPS tanpa nomor port, supaya agent dan aplikasi yang mewajibkan HTTPS bisa tersambung.

Kriteria selesai:

- ⚠️ Perintah `obs-bridge remote serve` menjalankan `tailscale serve --bg` ke `127.0.0.1:8765` dan menampilkan alamat `https://obs-pc.tailnet-contoh.ts.net/mcp`. Pengaturan ini tetap aktif setelah PC restart. (3 poin) — kode memakai `tailscale serve --bg --https=443 http://127.0.0.1:8765`; belum dijalankan di PC ini, jadi bertahan setelah restart belum dibuktikan.
- `obs-bridge remote off` mematikan Serve dan Funnel sekaligus. (2 poin)
- Perintah ditolak dengan pesan yang jelas kalau US-33 belum aktif, Tailscale belum login, atau sertifikat HTTPS belum diaktifkan di akun Tailscale (beserta link ke pengaturannya). (3 poin)
- `obs-bridge status` dan halaman Status menampilkan mode akses saat ini: lokal saja, Tailscale, Serve, atau Funnel. (2 poin)

### US-33 Permintaan lewat proxy tidak dianggap lokal ✅

Sebagai streamer, saya ingin dashboard tetap meminta password untuk semua orang selain saya yang duduk di depan PC ini, walaupun permintaannya diteruskan oleh Tailscale.

Kriteria selesai:

- Permintaan dari `127.0.0.1` yang membawa header proxy (`Tailscale-User-Login`, `Tailscale-Funnel-Request`, `X-Forwarded-For`, `Forwarded`) tidak dianggap lokal. Dashboard meminta password admin. (4 poin)
- Pemeriksaan Host tetap berlaku untuk nama `ts.net`; permintaan dengan Host lain ditolak. (2 poin)
- Batas percobaan login dihitung per alamat asal yang sebenarnya (dari header Tailscale), bukan per `127.0.0.1`, supaya satu penyerang tidak bisa mengunci semua orang. (2 poin)
- Ada test untuk permintaan lokal biasa, permintaan lewat Serve, dan permintaan lewat Funnel. (2 poin)

### US-34 Akses publik lewat Tailscale Funnel 🟡

Sebagai streamer, saya ingin agent yang tidak bisa ikut Tailscale (misalnya layanan cloud) bisa memakai bridge, tetapi hanya kalau saya sengaja menyalakannya.

Kriteria selesai:

- ⚠️ `obs-bridge remote public` menyalakan Funnel hanya setelah konfirmasi ketik `ya` di terminal. Sebelum konfirmasi, perintah ini menampilkan siapa saja yang bisa mengakses dan risikonya. (3 poin) — alur konfirmasi diuji; `tailscale funnel --bg --https=443 http://127.0.0.1:8765` belum dijalankan sungguhan, dan pengenalan header `Tailscale-Funnel-Request` belum dicocokkan dengan permintaan Funnel asli.
- Funnel ditolak kalau password admin belum diatur atau terlalu pendek (kurang dari 12 karakter). (2 poin)
- Secara default hanya `/mcp` yang dibuka ke internet. Dashboard lewat Funnel harus diaktifkan terpisah di config (`public_dashboard = true`). (3 poin)
- Aplikasi desktop dan dashboard menampilkan penanda merah "PUBLIK" selama Funnel aktif, dengan tombol untuk mematikannya. (2 poin)

### US-35 Pengaman tambahan untuk akses dari luar ✅

Sebagai streamer, saya ingin tahu dan bisa menghentikan akses dari luar dengan cepat, karena bridge bisa mengubah siaran yang sedang ditonton.

Kriteria selesai:

- Setelah 10 token salah dalam 5 menit dari alamat yang sama, alamat itu diblokir 15 menit. (3 poin)
- Log aktivitas mencatat asal permintaan: lokal, nama perangkat Tailscale, atau internet (Funnel) beserta IP-nya. (3 poin)
- Token bisa dibatasi: "hanya lokal dan Tailscale" (default untuk token baru) atau "boleh dari internet". Token tanpa izin internet ditolak lewat Funnel. (2 poin)
- Tombol "Matikan akses luar" di aplikasi desktop menjalankan `obs-bridge remote off` dalam satu klik. (2 poin)
