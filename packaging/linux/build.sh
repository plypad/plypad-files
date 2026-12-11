#!/usr/bin/env bash
# Copyright (C) 2026 Plypad LLC
# SPDX-License-Identifier: AGPL-3.0-only
# Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

# Builds Plypad Files for Linux (amd64, arm64) into packaging/linux/dist:
#   plypad-files-installer-<arch>.sh   single-file installer
#   plypad-files-linux-<arch>.tar.gz   install.sh + uninstall.sh + binaries
#   plypad-files-home-<arch>.tar.gz    unpack into ~ (no script)
#   SHA256SUMS
#
#   bash packaging/linux/build.sh
#
# Needs Go 1.21+ (it switches to the pinned toolchains below), python3, tar, gzip.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
SRC="$ROOT/launcher"
AGENT_SRC="$ROOT/engine"
ICONS="$ROOT/packaging/icons"
LDIST="$HERE/dist"
WORK="$HERE/_work"
LAUNCHER="$WORK/launcher"
LAUNCHER_GO="go1.26.1"
AGENT_GO="go1.22.5"

export GOFLAGS="-buildvcs=false -trimpath"
export CGO_ENABLED=0

die() { echo "   ❌ $*" >&2; exit 1; }

# Fails if a binary contains a path of the build machine.
check_no_paths() {
  local f p n
  for f in "$@"; do
    for p in "$HOME" "$ROOT" "/home/" "go/pkg/mod" "C:/Users" "/Users/"; do
      n=$(grep -acF "$p" "$f" || true)
      [ "$n" = "0" ] || die "$(basename "$f") contains '$p' ($n)"
    done
  done
  echo "   no build paths: $(for f in "$@"; do basename "$f"; done | tr '\n' ' ')"
}

# Fails the build if the binary lacks any of the given marker strings.
check_markers() {
  local bin="$1"; shift
  local missing=()
  for m in "$@"; do
    grep -qaiF "$m" "$bin" || missing+=("$m")
  done
  if [ ${#missing[@]} -eq 0 ]; then
    echo "   markers OK: $*"
  else
    echo "   ❌ $bin is missing markers: ${missing[*]}" >&2
    exit 1
  fi
}

# Reproducible tar.gz: fixed order, dates, owners and modes; gzip without a timestamp.
repro_tgz() {
  tar --sort=name --mtime='2026-01-01 00:00:00Z' --owner=0 --group=0 --numeric-owner \
      --mode='u+rwX,go+rX,go-w' -cf - -C "$2" . | gzip -9n > "$1"
}

echo "== 0. toolchains and version =="
[ "$(GOTOOLCHAIN=$LAUNCHER_GO go env GOVERSION)" = "$LAUNCHER_GO" ] || die "cannot use $LAUNCHER_GO"
[ "$(GOTOOLCHAIN=$AGENT_GO go env GOVERSION)" = "$AGENT_GO" ] || die "cannot use $AGENT_GO"
APP_VER="$(grep -oP "APP_VERSION = '\K[0-9.]+" "$SRC/web/index.html" | head -1)"
[ -n "$APP_VER" ] || die "APP_VERSION not found in launcher/web/index.html"
echo "   $LAUNCHER_GO / $AGENT_GO, version $APP_VER"

echo "== 1. launcher work copy, page without comments =="
rm -rf "$WORK" "$LDIST"; mkdir -p "$WORK" "$LDIST"
cp -a "$SRC" "$LAUNCHER"
rm -f "$LAUNCHER/rsrc_windows_amd64.syso"
python3 -I "$ROOT/tools/clean_web.py" "$SRC/web/index.html" "$LAUNCHER/web/index.html"
python3 -I - "$LAUNCHER/web/index.html" <<'PYCHK' || die "the cleaned page still has a comment or Cyrillic text"
import re, sys
p = open(sys.argv[1], encoding='utf-8').read()
m = re.search(r'<!--|/\*|[\u0400-\u04ff]', p) or re.search(r'^\s*//', p, re.M)
if m:
    print('   left:', repr(m.group(0)), 'near', p[max(0, m.start()-40):m.start()+40].replace('\n', ' '))
    sys.exit(1)
PYCHK
echo "   page cleaned"

# On Linux the app runs as a systemd user unit. The launcher starts the engine
# from its own directory, so both binaries go into the same directory.
for ARCH in amd64 arm64; do
  echo "== linux/$ARCH =="
  STAGE="$LDIST/stage-linux-$ARCH"
  rm -rf "$STAGE"; mkdir -p "$STAGE"

  ( cd "$LAUNCHER"  && GOTOOLCHAIN=$LAUNCHER_GO GOOS=linux GOARCH=$ARCH go build -ldflags "-s -w" -o "$STAGE/plypad-files" . )
  ( cd "$AGENT_SRC" && GOTOOLCHAIN=$AGENT_GO GOOS=linux GOARCH=$ARCH go build -ldflags "-s -w" -o "$STAGE/plypod_agent" . )
  echo "   $(file "$STAGE/plypad-files" | cut -d, -f1-2)"
  check_markers "$STAGE/plypad-files" PLYPAD_LOCAL_GATE /api/chat/generate "APP_VERSION = '$APP_VER'"
  check_markers "$STAGE/plypod_agent" sanitizeSDP PLYPOD_V4_SRFLX
  check_no_paths "$STAGE/plypad-files" "$STAGE/plypod_agent"

  # Icons: the prebuilt set of sizes from icons/, so desktop environments
  # do not have to downscale a single large image.
  mkdir -p "$STAGE/icons"
  cp "$ICONS/"plypad-files-*.png "$STAGE/icons/"

  cat > "$STAGE/plypad-files.service" <<'UNIT'
[Unit]
Description=Plypad Files - your folder, anywhere
After=network-online.target
Wants=network-online.target

[Service]
# The folder is read from folder.txt in ~/.config/plypad-files, written by
# `plypad-files --provision --dir` during installation.
Environment=PLYPAD_FILES_PORT=8777
ExecStart=%h/.local/share/plypad-files-app/plypad-files
# Restart=always rather than on-failure: the tray library can exit with code 0
# when the desktop has no tray host. "Quit" in the tray stops the unit explicitly.
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
UNIT

  cat > "$STAGE/install.sh" <<'INST'
#!/usr/bin/env bash
# Installs Plypad Files for the current user. No root required.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
APP="$HOME/.local/share/plypad-files-app"
UNIT="$HOME/.config/systemd/user"
APPS="$HOME/.local/share/applications"
# Config directory (identity + folder.txt): os.UserConfigDir()/plypad-files
CFG="${XDG_CONFIG_HOME:-$HOME/.config}/plypad-files"

# Folder: argument -> already configured folder -> default.
# --provision overwrites folder.txt, so an upgrade without an argument keeps the current folder.
EXISTING="$(cat "$CFG/folder.txt" 2>/dev/null || true)"
if [ $# -ge 1 ]; then
  FOLDER="$1"
elif [ -n "$EXISTING" ]; then
  FOLDER="$EXISTING"
else
  FOLDER="$HOME/Plypad"
fi

# Make a relative path absolute: the service reads folder.txt from a different working directory.
case "$FOLDER" in
  /*) ;;
  *)  FOLDER="$(pwd 2>/dev/null || echo "$HOME")/$FOLDER" ;;
esac

# Stop the running service before copying: Linux refuses to overwrite a running binary (ETXTBSY).
systemctl --user stop plypad-files.service 2>/dev/null || true

HICOLOR="$HOME/.local/share/icons/hicolor"
mkdir -p "$APP" "$UNIT" "$APPS"
install -m 0755 "$HERE/plypad-files" "$APP/plypad-files"
install -m 0755 "$HERE/plypod_agent" "$APP/plypod_agent"
install -m 0644 "$HERE/plypad-files.service" "$UNIT/plypad-files.service"
# Icons go into the hicolor theme at every size.
for f in "$HERE/icons/"plypad-files-*.png; do
  sz="${f##*-}"; sz="${sz%.png}"
  install -Dm 0644 "$f" "$HICOLOR/${sz}x${sz}/apps/plypad-files.png"
done
# The uninstaller goes next to $APP, not inside it, because it removes $APP itself.
install -m 0755 "$HERE/uninstall.sh" "$HOME/.local/share/plypad-files-uninstall.sh"

# Folder, identity and registration. The service is enabled only if this step succeeds.
if ! "$APP/plypad-files" --provision --dir "$FOLDER"; then
  echo "ERROR: could not prepare the folder $FOLDER" >&2
  echo "The service was NOT enabled. Check the permissions on that path and run install.sh again." >&2
  exit 1
fi

cat > "$APPS/plypad-files.desktop" <<DESK
[Desktop Entry]
Type=Application
Name=Plypad Files
Comment=Your folder, anywhere
Exec=sh -c "systemctl --user start plypad-files.service; sleep 1; exec $APP/plypad-files --open"
Icon=plypad-files
Terminal=false
Categories=Network;FileTransfer;
DESK
desktop-file-validate "$APPS/plypad-files.desktop" 2>/dev/null || \
  echo "  ⚠️  the menu entry failed validation; the menu will not launch it"
update-desktop-database "$APPS" 2>/dev/null || true
gtk-update-icon-cache -f -t "$HOME/.local/share/icons/hicolor" 2>/dev/null || true

systemctl --user daemon-reload
systemctl --user enable --now plypad-files.service
# Keep the folder available when you are not logged in to a graphical session.
# ${USER:-$(id -un)}: a bare $USER would abort the script under `set -u` if it is unset.
loginctl enable-linger "${USER:-$(id -un)}" 2>/dev/null || true

echo
echo "Done. Folder: $FOLDER"
# If port 8777 is taken, the app picks a free one and writes it to port.txt.
_p="$(cat "$CFG/port.txt" 2>/dev/null | tr -d '[:space:]')"
echo "Open http://127.0.0.1:${_p:-8777} and link this computer to your account on plypad.com."
echo
echo "  status:     systemctl --user status plypad-files"
echo "  logs:       journalctl --user -u plypad-files -f"
echo "  uninstall:  bash ~/.local/share/plypad-files-uninstall.sh"
INST
  chmod +x "$STAGE/install.sh"

  cat > "$STAGE/uninstall.sh" <<'UNINST'
#!/usr/bin/env bash
# Uninstalls Plypad Files. Your files folder is NOT touched.
# No set -e: removal must run to the end even if some parts are already gone.
set -uo pipefail
# If the current directory no longer exists, move to the home directory.
pwd >/dev/null 2>&1 || cd "$HOME" 2>/dev/null || cd /
APP="$HOME/.local/share/plypad-files-app"
UNIT="$HOME/.config/systemd/user/plypad-files.service"
DESK="$HOME/.local/share/applications/plypad-files.desktop"
# Config directory (identity, folder.txt, logs): os.UserConfigDir()/plypad-files
CFG="${XDG_CONFIG_HOME:-$HOME/.config}/plypad-files"

FOLDER="$(cat "$CFG/folder.txt" 2>/dev/null || true)"

systemctl --user disable --now plypad-files.service 2>/dev/null || true
rm -f "$UNIT" "$DESK"
rm -f "$HOME/.local/share/icons/hicolor/"*/apps/plypad-files.png
systemctl --user daemon-reload 2>/dev/null || true
update-desktop-database "$HOME/.local/share/applications" 2>/dev/null || true
gtk-update-icon-cache -f -t "$HOME/.local/share/icons/hicolor" 2>/dev/null || true
rm -rf "$APP" "$CFG"

echo "Removed: program, autostart, menu entry, icon, device link."
if [ -n "$FOLDER" ]; then
  echo "Your files folder was NOT touched: $FOLDER"
else
  echo "Your files folder was NOT touched."
fi

# Remove this script as the very last step.
rm -f "$HOME/.local/share/plypad-files-uninstall.sh"
UNINST
  chmod +x "$STAGE/uninstall.sh"

  cat > "$STAGE/README.txt" <<'RM'
Plypad Files (free) - Linux

bash install.sh                  first install: folder ~/Plypad
                                 upgrade: keeps the current folder
bash install.sh /path/to/folder  set or change the folder
bash uninstall.sh                uninstall (your files folder stays)

Installs for the current user only, no root required.
The server listens on 127.0.0.1:8777 only, so it is not reachable directly
from outside or from the local network. Remote access goes through an
encrypted tunnel set up via plypad.com.

UPDATING
Running install.sh again updates the program in place. The service is
stopped before the files are replaced; the folder, the account link and this
computer's entry in your account are kept - no new device is created.

The computer's link (device.id and device.key) is stored in
~/.config/plypad-files and the installer does not touch it.

If you delete that directory, the computer shows up in your account as a NEW
device: the old entry stays, and you have to link it again with a code.
uninstall.sh does exactly that, because uninstalling should remove the link.

Do not delete device.key on its own while keeping device.id: the computer
will no longer be able to register. Delete both files together to fix it.
RM

  TAR="$LDIST/plypad-files-linux-$ARCH.tar.gz"
  repro_tgz "$TAR" "$STAGE"
  rm -rf "$STAGE"
  echo "   -> $(basename "$TAR")  $(du -h "$TAR" | cut -f1)"

  # Self-extracting installer: one file instead of "download, unpack, run".
  # The header ends with a marker line followed by the tar.gz bytes, and must
  # `exit` before the marker so bash never tries to execute the archive.
  SFX="$LDIST/plypad-files-installer-$ARCH.sh"
  cat > "$SFX" <<'SFXHDR'
#!/usr/bin/env bash
# Plypad Files installer for Linux. No root required.
#
#   bash plypad-files-installer-*.sh                    folder ~/Plypad
#   bash plypad-files-installer-*.sh /path/to/folder    custom folder
#
# To uninstall later:  bash ~/.local/share/plypad-files-uninstall.sh
set -euo pipefail
# If the current directory no longer exists, move to the home directory.
pwd >/dev/null 2>&1 || cd "$HOME" 2>/dev/null || cd /
LINE="$(awk '/^__PLYPAD_PAYLOAD__$/ { print NR + 1; exit 0 }' "$0")"
if [ -z "${LINE:-}" ]; then
  echo "The installer is damaged: the archive boundary was not found." >&2
  echo "Download the file again; it was probably truncated during the download." >&2
  exit 1
fi
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
if ! tail -n +"$LINE" "$0" | tar xzf - -C "$TMP" 2>/dev/null; then
  echo "Could not unpack the installer." >&2
  echo "Make sure the file was downloaded completely and that $TMP has free space." >&2
  exit 1
fi
bash "$TMP/install.sh" "$@"
exit $?
__PLYPAD_PAYLOAD__
SFXHDR
  cat "$TAR" >> "$SFX"
  chmod +x "$SFX"
  echo "   -> $(basename "$SFX")  $(du -h "$SFX" | cut -f1)   (single file, nothing to unpack)"

  # Home tarball: paths are relative to the home directory, so `tar xzf ... -C ~`
  #    puts everything in place, including the default.target.wants symlink.
  #    No script and no root; the folder is ~/Plypad and the service starts at next login.
  HOMEPKG="$LDIST/stage-home-$ARCH"
  rm -rf "$HOMEPKG"
  mkdir -p "$HOMEPKG/.local/share/plypad-files-app" \
           "$HOMEPKG/.local/share/applications" \
           "$HOMEPKG/.config/systemd/user/default.target.wants"
  # Reuse the files from the tarball built above ($STAGE is already removed).
  TMPX="$(mktemp -d)"
  tar xzf "$TAR" -C "$TMPX"
  install -m 0755 "$TMPX/plypad-files" "$TMPX/plypod_agent" "$HOMEPKG/.local/share/plypad-files-app/"
  install -m 0644 "$TMPX/plypad-files.service" "$HOMEPKG/.config/systemd/user/plypad-files.service"
  install -m 0755 "$TMPX/uninstall.sh" "$HOMEPKG/.local/share/plypad-files-uninstall.sh"
  for f in "$TMPX/icons/"plypad-files-*.png; do
      sz="${f##*-}"; sz="${sz%.png}"
      install -Dm 0644 "$f" "$HOMEPKG/.local/share/icons/hicolor/${sz}x${sz}/apps/plypad-files.png"
  done
  rm -rf "$TMPX"
  # Relative symlink, the same one `systemctl --user enable` creates.
  ln -sf ../plypad-files.service "$HOMEPKG/.config/systemd/user/default.target.wants/plypad-files.service"
  # Exec uses sh -c because .desktop files do not expand ~ or $HOME. The service is
  # started before --open, since --open only opens the browser.
  #
  # The .desktop spec requires this argument in double quotes with $ escaped as \\$;
  # verify any change with desktop-file-validate.
  cat > "$HOMEPKG/.local/share/applications/plypad-files.desktop" <<'DESK'
[Desktop Entry]
Type=Application
Name=Plypad Files
Comment=Your folder, anywhere
Exec=sh -c "systemctl --user start plypad-files.service; sleep 1; exec \\$HOME/.local/share/plypad-files-app/plypad-files --open"
Icon=plypad-files
Terminal=false
Categories=Network;FileTransfer;
DESK
  if command -v desktop-file-validate >/dev/null 2>&1; then
      desktop-file-validate "$HOMEPKG/.local/share/applications/plypad-files.desktop" \
          || { echo "   ❌ the home tarball menu entry is invalid; the menu will not launch it"; exit 1; }
  fi
  # The readme goes inside the app directory, not into the root of the home directory.
  cat > "$HOMEPKG/.local/share/plypad-files-app/README.txt" <<'RM'
Plypad Files - unpack into your home directory:

  tar xzf plypad-files-home-*.tar.gz -C ~

That's it. The program starts at your next login.

To start it right away without logging in again:
  systemctl --user daemon-reload && systemctl --user start plypad-files

Open:            http://127.0.0.1:8777
Default folder:  ~/Plypad
Uninstall:       bash ~/.local/share/plypad-files-uninstall.sh

Your files folder is kept when you uninstall.
RM
  HOMETAR="$LDIST/plypad-files-home-$ARCH.tar.gz"
  repro_tgz "$HOMETAR" "$HOMEPKG"
  rm -rf "$HOMEPKG"
  echo "   -> $(basename "$HOMETAR")  $(du -h "$HOMETAR" | cut -f1)   (tar xzf ... -C ~   and done)"
done

rm -rf "$WORK"

echo "== checksums =="
cd "$LDIST"
sha256sum plypad-files-*.tar.gz plypad-files-installer-*.sh > SHA256SUMS
echo "   SHA256SUMS written"

echo
echo "== done: $LDIST =="
ls -la "$LDIST"
