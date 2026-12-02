#!/bin/sh
# Perbarui cache ikon dan menu, lalu beri tahu cara menyalakan service.
command -v gtk-update-icon-cache >/dev/null 2>&1 && gtk-update-icon-cache -f -t /usr/share/icons/hicolor >/dev/null 2>&1 || true
command -v update-desktop-database >/dev/null 2>&1 && update-desktop-database -q /usr/share/applications >/dev/null 2>&1 || true
if [ "$1" = "configure" ] || [ "$1" = "1" ] || [ "$1" = "2" ]; then
  echo ""
  echo "OBS Bridge terpasang. Nyalakan service untuk akun kamu (tanpa sudo):"
  echo "  systemctl --user enable --now obs-bridge.service"
  echo "Lalu buka \"OBS Bridge\" dari menu aplikasi."
fi
exit 0
