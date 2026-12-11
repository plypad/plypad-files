#!/usr/bin/env bash
# Copyright (C) 2026 Plypad LLC
# SPDX-License-Identifier: AGPL-3.0-only
# Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

# Builds Plypad Files for macOS into packaging/macos/dist:
#   PlypadFiles.dmg   one universal app for Apple silicon and Intel
#   SHA256SUMS
#
#   bash packaging/macos/build.sh
#
# Runs on a Mac with Go 1.21+ (it switches to the pinned toolchains below), python3 and
# the Xcode Command Line Tools. To sign and notarize, set
#   DEVELOPER_ID="Developer ID Application: <name> (<team id>)"
#   AC_KEYCHAIN_PROFILE=<profile saved with xcrun notarytool store-credentials>
# Without them the app is signed ad hoc, and Gatekeeper blocks a downloaded copy.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
SRC="$ROOT/launcher"
AGENT_SRC="$ROOT/engine"
MASTER="$ROOT/launcher/winres/icon-master.png"
MDIST="$HERE/dist"
WORK="$HERE/_work"
LAUNCHER="$WORK/launcher"
APP="$WORK/Plypad Files.app"
DMG="$MDIST/PlypadFiles.dmg"
VOL="Plypad Files"
LAUNCHER_GO="go1.26.1"
AGENT_GO="go1.22.5"
MIN_MACOS="12.0"

export GOFLAGS="-buildvcs=false -trimpath"
export MACOSX_DEPLOYMENT_TARGET="$MIN_MACOS"

die() { echo "   ❌ $*" >&2; exit 1; }

# Fails the build if the binary lacks any of the given marker strings.
check_markers() {
  local bin="$1"; shift
  local missing=()
  for m in "$@"; do
    grep -qaiF -- "$m" "$bin" || missing+=("$m")
  done
  [ ${#missing[@]} -eq 0 ] || die "$(basename "$bin") is missing markers: ${missing[*]}"
  echo "   markers OK: $*"
}

# Secret files found on this Mac (keys, device identities, .env, TURN credentials) must
# not reach the build. Only their values are collected, into a private temporary
# folder, and compared; nothing is printed. The Team ID is public: it is in every
# signature.
SECRET_FRAGS=""
DMGWORK=""
cleanup() {
  [ -n "$SECRET_FRAGS" ] && rm -rf "$SECRET_FRAGS"
  [ -n "$DMGWORK" ] && rm -rf "$DMGWORK"
  return 0
}
trap cleanup EXIT

secret_fragments() {
  [ -n "$SECRET_FRAGS" ] && return 0
  SECRET_FRAGS="$(mktemp -d /tmp/plypad-secrets.XXXXXX)"
  local public dirs=()
  public="$(printf '%s' "${DEVELOPER_ID:-}" | grep -oE '\([A-Z0-9]{10}\)' | tr -d '()' || true)"
  for d in "$HOME/Desktop" "$HOME/Downloads" "$HOME/Library/Application Support/plypad-files" ${PRIVACY_SECRET_DIRS:-}; do
    [ -d "$d" ] && dirs+=("$d")
  done
  [ ${#dirs[@]} -gt 0 ] || { echo 0 > "$SECRET_FRAGS/count"; return 0; }
  { find "${dirs[@]}" -maxdepth 6 -type f \
      \( -name device.key -o -name device.id -o -name .env -o -name '.env.*' -o -name turn.json \
         -o -name '*.p8' -o -name '*.key' -o -name '*.pem' -o -name .apple-env -o -name 'AuthKey_*' \) \
      -not -name .env.example -not -path '*/node_modules/*' -not -path '*/vendor/*' -print0 2>/dev/null || true; } \
    | python3 -I -c '
import sys, os, re, json
out, public, n = sys.argv[1], set(sys.argv[2].split()), 0
def keep(v):
    v = v.strip().strip("\"'"'"'")
    if v in public or len(v) < 10 or "://" in v or v.startswith(("/", "~")):
        return None
    return v if re.search(r"\d", v) else None
for path in sys.stdin.buffer.read().split(b"\0"):
    if not path:
        continue
    try:
        txt = open(path, encoding="utf-8").read()
    except Exception:
        continue
    vals = []
    if "-----BEGIN" in txt:
        if "PRIVATE KEY" not in txt:
            continue
        vals = [l for l in txt.splitlines() if l and not l.startswith("-----") and len(l) >= 16]
    elif path.endswith(b".json"):
        def walk(o):
            if isinstance(o, dict): [walk(x) for x in o.values()]
            elif isinstance(o, list): [walk(x) for x in o]
            elif isinstance(o, str): vals.append(o)
        try: walk(json.loads(txt))
        except Exception: pass
    elif "=" in txt:
        vals = [l.split("=", 1)[1] for l in txt.splitlines() if "=" in l and not l.lstrip().startswith("#")]
    else:
        vals = [txt]
    vals = sorted({k for k in (keep(v) for v in vals) if k})
    if vals:
        n += 1
        with open(os.path.join(out, "%03d.frag" % n), "w") as f:
            f.write("\n".join(vals) + "\n")
print(n)
' "$SECRET_FRAGS" "$public" > "$SECRET_FRAGS/count"
}

# Fails if anything under a folder carries a trace of this Mac: home path, account or
# full name, computer name, the source folder, compiler scratch paths or a secret value.
# Mach-O files are checked without their code signature, which must name the signer.
privacy_scan() {
  local dir="$1" hits="" f p probe tmp host full frag
  local pats=("$HOME" "/Users/$(id -un)" "$(id -un)" "$ROOT" "/var/folders/" "go-build")
  full="$(id -F 2>/dev/null || true)"; [ -n "$full" ] && pats+=("$full")
  host="$(scutil --get ComputerName 2>/dev/null || hostname -s)"
  case "plypad files" in *"$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')"*) ;; *) [ -n "$host" ] && pats+=("$host") ;; esac
  secret_fragments
  tmp="$(mktemp -d /tmp/plypad-scan.XXXXXX)"
  while IFS= read -r -d '' f; do
    probe="$f"
    if file -b "$f" | grep -q 'Mach-O'; then
      probe="$tmp/probe"; cp "$f" "$probe"
      codesign --remove-signature "$probe" 2>/dev/null || true
    fi
    for p in "${pats[@]}"; do
      [ -n "$p" ] && grep -qaF -- "$p" "$probe" && hits+="      ${f#"$dir"/}: \"$p\""$'\n'
    done
    for frag in "$SECRET_FRAGS"/*.frag; do
      [ -f "$frag" ] && grep -qaF -f "$frag" "$probe" && hits+="      ${f#"$dir"/}: a secret value from this Mac"$'\n'
    done
  done < <(find "$dir" -type f -print0)
  rm -rf "$tmp"
  if [ -n "$hits" ]; then
    printf '   ❌ traces of this Mac in %s:\n%s' "$(basename "$dir")" "$hits" >&2
    return 1
  fi
  echo "   no traces of this Mac: $(find "$dir" -type f | wc -l | tr -d ' ') files, ${#pats[@]} patterns, $(cat "$SECRET_FRAGS/count") secret files"
}

# Mount point of an attached image, from hdiutil's plist (its text output is localised).
mount_point() {
  plutil -extract system-entities json -o - - | python3 -I -c \
    'import json, sys; print(next(e["mount-point"] for e in json.load(sys.stdin) if "mount-point" in e))'
}

echo "== 0. tools and version =="
for t in clang sips iconutil tiffutil hdiutil lipo codesign plutil python3 shasum; do
  command -v "$t" >/dev/null || die "$t not found (install the Xcode Command Line Tools)"
done
[ "$(GOTOOLCHAIN=$LAUNCHER_GO go env GOVERSION)" = "$LAUNCHER_GO" ] || die "cannot use $LAUNCHER_GO"
[ "$(GOTOOLCHAIN=$AGENT_GO go env GOVERSION)" = "$AGENT_GO" ] || die "cannot use $AGENT_GO"
APP_VER="$(grep -oE "APP_VERSION = '[0-9]+\.[0-9]+\.[0-9]+'" "$SRC/web/index.html" | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)"
[ -n "$APP_VER" ] || die "APP_VERSION not found in launcher/web/index.html"
echo "   $LAUNCHER_GO / $AGENT_GO, version $APP_VER, macOS $MIN_MACOS+"

echo "== 1. launcher work copy, macOS files, page without comments =="
rm -rf "$WORK"; mkdir -p "$WORK/tmp" "$MDIST"; rm -f "$DMG" "$MDIST/SHA256SUMS"
cp -a "$SRC" "$LAUNCHER"
rm -f "$LAUNCHER"/rsrc_windows_*.syso
# The macOS files replace these fallbacks for other systems.
rm -f "$LAUNCHER"/{platform,folder,tray,singleton,chat}_other.go
cp "$HERE"/launcher/* "$LAUNCHER/"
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

echo "== 2. icons and disk image background =="
( cd "$HERE/macassets" && GOTOOLCHAIN=$LAUNCHER_GO CGO_ENABLED=1 go build -o "$WORK/macassets" . )
"$WORK/macassets" template "$MASTER" "$WORK/tray.png" "$WORK/tray@2x.png"
tiffutil -cathidpicheck "$WORK/tray.png" "$WORK/tray@2x.png" -out "$LAUNCHER/trayTemplate.tiff" >/dev/null 2>&1
"$WORK/macassets" appicon "$MASTER" "$WORK/icon.png"
IS="$WORK/AppIcon.iconset"
mkdir -p "$IS"
while read -r px name; do
  sips -z "$px" "$px" "$WORK/icon.png" --out "$IS/$name" >/dev/null
done <<'SIZES'
16 icon_16x16.png
32 icon_16x16@2x.png
32 icon_32x32.png
64 icon_32x32@2x.png
128 icon_128x128.png
256 icon_128x128@2x.png
256 icon_256x256.png
512 icon_256x256@2x.png
512 icon_512x512.png
1024 icon_512x512@2x.png
SIZES
iconutil -c icns "$IS" -o "$WORK/AppIcon.icns"
cp "$WORK/AppIcon.icns" "$LAUNCHER/plypad.icns"
"$WORK/macassets" dmgbg "$WORK/bg.png" "$WORK/bg@2x.png"
tiffutil -cathidpicheck "$WORK/bg.png" "$WORK/bg@2x.png" -out "$WORK/background.tiff" >/dev/null 2>&1
echo "   tray icon, app icon, background"

echo "== 3. tests =="
( cd "$LAUNCHER" && GOTOOLCHAIN=$LAUNCHER_GO CGO_ENABLED=1 PLYPAD_APPDIR="$WORK/test-appdir" TMPDIR="$WORK/tmp" \
    go test -count=1 . )
( cd "$AGENT_SRC" && GOTOOLCHAIN=$AGENT_GO CGO_ENABLED=0 TMPDIR="$WORK/tmp" go test -mod=vendor -count=1 . )

echo "== 4. launcher and engine (arm64 + x86_64) =="
for ARCH in arm64 amd64; do
  CARCH=$([ "$ARCH" = amd64 ] && echo x86_64 || echo arm64)
  ( cd "$LAUNCHER" && GOTOOLCHAIN=$LAUNCHER_GO CGO_ENABLED=1 GOOS=darwin GOARCH=$ARCH \
      CC="clang -target $CARCH-apple-macos$MIN_MACOS" go build -ldflags "-s -w" -o "$WORK/plypad-files-$ARCH" . )
  ( cd "$AGENT_SRC" && GOTOOLCHAIN=$AGENT_GO CGO_ENABLED=0 GOOS=darwin GOARCH=$ARCH \
      go build -mod=vendor -ldflags "-s -w" -o "$WORK/plypod_agent-$ARCH" . )
done
lipo -create "$WORK/plypad-files-amd64" "$WORK/plypad-files-arm64" -output "$WORK/plypad-files"
lipo -create "$WORK/plypod_agent-amd64" "$WORK/plypod_agent-arm64" -output "$WORK/plypod_agent"
for b in plypad-files plypod_agent; do
  [ "$(lipo -archs "$WORK/$b")" = "x86_64 arm64" ] || die "$b: slices $(lipo -archs "$WORK/$b")"
done
check_markers "$WORK/plypad-files" PLYPAD_LOCAL_GATE /api/chat/generate "APP_VERSION = '$APP_VER'" --macos-dialog
check_markers "$WORK/plypod_agent" sanitizeSDP PLYPOD_V4_SRFLX

echo "== 5. app bundle =="
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
# The launcher starts the engine from its own folder.
install -m 0755 "$WORK/plypad-files" "$WORK/plypod_agent" "$APP/Contents/MacOS/"
cp "$WORK/AppIcon.icns" "$APP/Contents/Resources/AppIcon.icns"
sed "s/__VERSION__/$APP_VER/g" "$HERE/Info.plist" > "$APP/Contents/Info.plist"
plutil -lint -s "$APP/Contents/Info.plist"
privacy_scan "$APP" || die "the app carries traces of this Mac"

echo "== 6. signature =="
if [ -n "${DEVELOPER_ID:-}" ]; then
  # Inside out: the engine first, then the bundle, which covers the launcher.
  codesign --force --options runtime --timestamp --sign "$DEVELOPER_ID" "$APP/Contents/MacOS/plypod_agent"
  codesign --force --options runtime --timestamp --sign "$DEVELOPER_ID" --identifier com.plypad.files "$APP"
else
  echo "   ad hoc: DEVELOPER_ID is not set"
  codesign --force --deep --sign - --identifier com.plypad.files "$APP"
fi
codesign --verify --deep --strict "$APP"
echo "   signature verified"

if [ -n "${DEVELOPER_ID:-}" ] && [ -n "${AC_KEYCHAIN_PROFILE:-}" ]; then
  echo "== 6b. notarize the app =="
  # The ticket is stapled to the app as well, so the copy in Applications opens offline.
  ditto -c -k --keepParent "$APP" "$WORK/app.zip"
  xcrun notarytool submit "$WORK/app.zip" --keychain-profile "$AC_KEYCHAIN_PROFILE" --wait
  rm -f "$WORK/app.zip"
  xcrun stapler staple "$APP"
fi

echo "== 7. disk image =="
# An image already mounted under this name would take the name, and Finder would lay
# out that one instead.
for dev in $(hdiutil info -plist | python3 -I -c '
import plistlib, sys
for img in plistlib.loads(sys.stdin.buffer.read()).get("images", []):
    for e in img.get("system-entities", []):
        if e.get("mount-point", "").startswith("/Volumes/Plypad Files"):
            print(e["dev-entry"])
'); do
  hdiutil detach "$dev" -quiet 2>/dev/null || hdiutil detach "$dev" -force -quiet || true
done
# Built in /tmp: Finder records the path of the image file in the window background
# alias, and a path under the home folder would carry the account name.
DMGWORK="$(mktemp -d /tmp/plypad-dmg.XXXXXX)"
STAGE="$DMGWORK/stage"
mkdir -p "$STAGE/.background" "$STAGE/.fseventsd"
: > "$STAGE/.fseventsd/no_log"
cp -R "$APP" "$STAGE/"
ln -s /Applications "$STAGE/Applications"
cp "$WORK/background.tiff" "$STAGE/.background/background.tiff"
RW="$DMGWORK/$VOL.dmg"
hdiutil create -srcfolder "$STAGE" -volname "$VOL" -fs HFS+ -format UDRW \
  -size "$(( $(du -sk "$STAGE" | cut -f1) + 20480 ))k" "$RW" >/dev/null
BROWSE=$([ "${SKIP_DMG_LAYOUT:-}" = "1" ] && echo -nobrowse || true)
PLIST="$(hdiutil attach "$RW" -readwrite -noverify -noautoopen $BROWSE -plist)"
MNT="$(printf '%s' "$PLIST" | mount_point)"
VOLNAME="$(basename "$MNT")"
# Only Finder writes the window layout (.DS_Store). The first run asks to allow the
# terminal to control Finder; SKIP_DMG_LAYOUT=1 keeps the default window.
if [ "${SKIP_DMG_LAYOUT:-}" != "1" ]; then
  osascript >/dev/null 2>&1 <<APPLESCRIPT && echo "   window laid out" || echo "   window layout skipped"
tell application "Finder"
	tell disk "$VOLNAME"
		open
		set current view of container window to icon view
		set toolbar visible of container window to false
		set statusbar visible of container window to false
		set the bounds of container window to {200, 120, 840, 520}
		set opts to the icon view options of container window
		set arrangement of opts to not arranged
		set icon size of opts to 128
		set text size of opts to 13
		set background picture of opts to file ".background:background.tiff"
		set position of item "Plypad Files.app" of container window to {160, 205}
		set position of item "Applications" of container window to {480, 205}
		close
		open
		update without registering applications
		delay 1
	end tell
end tell
APPLESCRIPT
fi
# Finder removes the volume icon from a volume it opened, so it goes in afterwards.
cp "$WORK/AppIcon.icns" "$MNT/.VolumeIcon.icns"
"$WORK/macassets" customicon "$MNT"
sync
hdiutil detach "$MNT" -quiet || hdiutil detach "$MNT" -force -quiet
hdiutil convert "$RW" -format UDZO -imagekey zlib-level=9 -o "$DMG" >/dev/null
rm -rf "$DMGWORK"; DMGWORK=""

SCANMNT="$(hdiutil attach "$DMG" -readonly -nobrowse -noverify -noautoopen -plist | mount_point)"
if privacy_scan "$SCANMNT"; then
  hdiutil detach "$SCANMNT" -quiet || hdiutil detach "$SCANMNT" -force -quiet
else
  hdiutil detach "$SCANMNT" -quiet || hdiutil detach "$SCANMNT" -force -quiet
  rm -f "$DMG"
  die "the disk image carries traces of this Mac"
fi
"$WORK/macassets" seticon "$DMG" "$WORK/AppIcon.icns"

if [ -n "${DEVELOPER_ID:-}" ]; then
  echo "== 8. sign and notarize the disk image =="
  codesign --force --timestamp --sign "$DEVELOPER_ID" "$DMG"
  if [ -n "${AC_KEYCHAIN_PROFILE:-}" ]; then
    xcrun notarytool submit "$DMG" --keychain-profile "$AC_KEYCHAIN_PROFILE" --wait
    xcrun stapler staple "$DMG"
    spctl -a -t install "$DMG"
    echo "   accepted by Gatekeeper"
  fi
fi

rm -rf "$WORK"

echo "== checksums =="
( cd "$MDIST" && shasum -a 256 PlypadFiles.dmg > SHA256SUMS )
echo "   SHA256SUMS written"

echo
echo "== done: $MDIST =="
ls -la "$MDIST"
