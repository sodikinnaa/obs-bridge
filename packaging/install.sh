#!/bin/sh
# Pasang OBS Bridge untuk user saat ini (tanpa sudo).
# Jalankan dari folder hasil ekstrak arsip: ./install.sh
# Hapus: ./install.sh --uninstall
set -e
DIR=$(cd "$(dirname "$0")" && pwd)
BIN="$HOME/.local/bin"

if [ "$1" = "--uninstall" ]; then
  "$BIN/obs-bridge" uninstall 2>/dev/null || true
  rm -f "$BIN/obs-bridge" "$BIN/obs-bridge-app"
  echo "OBS Bridge dihapus. Config dan data (token, log) tetap di ~/.config/obs-bridge dan ~/.local/share/obs-bridge."
  exit 0
fi

mkdir -p "$BIN"
for f in obs-bridge obs-bridge-app; do
  # salin ke file sementara lalu mv supaya aman walau program sedang berjalan
  cp "$DIR/$f" "$BIN/.$f.new" && chmod 755 "$BIN/.$f.new" && mv -f "$BIN/.$f.new" "$BIN/$f"
done
# Pasang service systemd user, ikon, dan menu aplikasi.
"$BIN/obs-bridge" install
