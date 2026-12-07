#!/bin/bash
# Independently installable Persona Link: the menu bar App "Persona Link" (apple/PersonaLink/App: the connection and
# pairing, the Windows tray's counterpart; docs/operations/link.md "Tray and menu bar App") around persona-link,
# persona-node, Persona Screen and Persona Input. The App only shows and pairs: launchd runs the connector
# (persona-link install), so quitting the App leaves the connection up.
#   ./scripts/app/mac-link.sh build|install|release <dir>|snapshot <dir>|verify-screen|verify-input
#   snapshot <dir>: the menu in every state, the pairing and rename windows and the icons, light and dark, as PNGs
# The bundle id is PERSONA_LINK_BUNDLE_ID, else mac.link_bundle_id in ~/.config/persona/config.json, else the app's
# registered identity (PERSONA_BUNDLE_ID, else app.bundle_id) + ".link". Never a placeholder: macOS keeps Persona
# Screen's Screen Recording grant per bundle id, so a later build with another id has to be allowed again (#7569).
# UNIVERSAL=1 builds for Apple silicon and Intel together. `verify-screen` and `verify-input` check that Persona Screen
# and Persona Input build to the same bits from two clean copies at different paths (no bundle id needed).
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$PWD
_CLEANUP_DIRS=()
_cleanup_dirs() {
  local d
  for d in ${_CLEANUP_DIRS[@]+"${_CLEANUP_DIRS[@]}"}; do
    [ -n "$d" ] && rm -rf "$d"
  done
}
_register_cleanup() {
  _CLEANUP_DIRS+=("$1")
  trap _cleanup_dirs EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}
link_id() {
  ID=${PERSONA_LINK_BUNDLE_ID:-$(python3 scripts/persona_config.py get mac.link_bundle_id 2>/dev/null || true)}
  if [ -z "$ID" ]; then
    APP_ID=${PERSONA_BUNDLE_ID:-$(python3 scripts/persona_config.py get app.bundle_id 2>/dev/null || true)}
    [ -n "$APP_ID" ] || { echo "Persona Link needs a bundle id: set mac.link_bundle_id or app.bundle_id in ~/.config/persona/config.json, or PERSONA_LINK_BUNDLE_ID (docs/operations/config.md)" >&2; exit 2; }
    ID=$APP_ID.link
  fi
}
PKG="$ROOT/apple/PersonaLink"
OUT="$PKG/build"
APP="$OUT/Persona Link.app"
APP_PKG="$PKG/App"

# Persona Screen (#3954) and Persona Input (#7775, docs/extensions/computer-use.md "Pixel scrolling"): helper apps of
# their own, whose Screen Recording and Accessibility permissions macOS ties to their code while they are signed ad hoc.
# A Persona Link update must not change their bits unless their own sources changed (#7927): each executable is built
# with `swift build -c release` (linked with -S: no debug symbols, so no paths of this checkout), kept by a hash of its
# sources, the one narrow kit it uses (PersonaScreenCore, PersonaInputKit), its Info.plist template and the
# architectures, and reused byte for byte whatever builds Persona Link later (another checkout path, another Xcode).
# `verify-screen` / `verify-input` check that two clean copies at different paths build the same bits.
# With mac.link_signing_identity (or PERSONA_LINK_SIGNING_IDENTITY) the two helpers are signed with that certificate
# instead, and their permissions follow the certificate across any change (docs/operations/persona-link-install.md).
SCREEN_PKG="$PKG"
SCREEN_SOURCES=(apple/PersonaLink/Sources/PersonaScreen apple/PersonaLink/Package.swift apple/PersonaLink/PersonaScreen-Info.plist
                apple/Packages/PersonaScreenCore)
SCREEN_CACHE=${PERSONA_SCREEN_CACHE:-$HOME/.persona/cache/persona-screen}
INPUT_PKG="$PKG/Input"
INPUT_SOURCES=(apple/PersonaLink/Input apple/Packages/PersonaInputKit)
INPUT_CACHE=${PERSONA_INPUT_CACHE:-$HOME/.persona/cache/persona-input}
# sources_key "<archs>" <paths…>: a hash of those paths' Swift files and plists (not tests or build output) and the
# architectures.
sources_key() {
  local archs=$1
  shift
  { (cd "$ROOT" && find "$@" -type f \( -name '*.swift' -o -name '*.plist' \) \
      -not -path '*/.build/*' -not -path '*/Tests/*' | LC_ALL=C sort | while IFS= read -r f; do shasum -a 256 "$f"; done)
    echo "$archs"; } | shasum -a 256 | cut -c1-24
}
# swift_build_helper <package dir> <scratch dir> <product> <archs…>: builds it and prints its executable's path.
swift_build_helper() {
  local pkg=$1 scratch=$2 product=$3 bin_dir flags=()
  shift 3
  for a in "$@"; do flags+=(--arch "$a"); done
  xcrun swift build -c release --package-path "$pkg" --scratch-path "$scratch" --product "$product" "${flags[@]}" >&2 || return 1
  bin_dir=$(xcrun swift build -c release --package-path "$pkg" --scratch-path "$scratch" --product "$product" "${flags[@]}" --show-bin-path) || return 1
  echo "$bin_dir/$product"
}
# cached_helper <cache> <key> <package dir> <product> <archs…>: prints the kept executable, building it first if the key
# is new.
cached_helper() {
  local cache=$1 key=$2 pkg=$3 product=$4 dir scratch bin
  shift 4
  dir="$cache/$key"
  if [ ! -x "$dir/$product" ]; then
    scratch=$(mktemp -d "${TMPDIR:-/tmp}/$product.XXXXXX") || return 1
    if ! bin=$(swift_build_helper "$pkg" "$scratch" "$product" "$@"); then
      rm -rf "$scratch"
      return 1
    fi
    if ! { mkdir -p "$cache" && rm -rf "$dir.part" && mkdir "$dir.part" &&
           cp "$bin" "$dir.part/$product" && rm -rf "$dir" && mv "$dir.part" "$dir"; }; then
      rm -rf "$dir.part" "$scratch"
      return 1
    fi
    rm -rf "$scratch"
  fi
  echo "$dir/$product"
}
screen_binary() { cached_helper "$SCREEN_CACHE" "$(sources_key "$*" "${SCREEN_SOURCES[@]}")" "$SCREEN_PKG" PersonaScreen "$@"; }
input_binary() { cached_helper "$INPUT_CACHE" "$(sources_key "$*" "${INPUT_SOURCES[@]}")" "$INPUT_PKG" PersonaInput "$@"; }
# The certificate the helpers are signed with (its name as `security find-identity` prints it, or its SHA-1); "-",
# ad hoc, without one.
signing_identity() {
  local id=${PERSONA_LINK_SIGNING_IDENTITY:-$(python3 scripts/persona_config.py get mac.link_signing_identity 2>/dev/null || true)}
  if [ -z "$id" ] && [ "${1:-}" = install ]; then
    python3 server/internal/update/macsign.py identity "/Applications/Persona Link.app" "${PERSONA_HOME:-$HOME/.persona}"
  else
    echo "${id:--}"
  fi
}
# helper_bundle <bundle> <executable> <product> <Info.plist template> <placeholder> <bundle id> <identity>
helper_bundle() {
  mkdir -p "$1/Contents/MacOS"
  cp "$2" "$1/Contents/MacOS/$3"
  sed -e "s/$5/$6/" "$4" > "$1/Contents/Info.plist"
  if [ "${PERSONA_LINK_RELEASE_SIGNING:-0}" = 1 ]; then
    local sign_args=(--force --sign "$7" --options runtime --timestamp)
    [ -z "${PERSONA_SIGNING_KEYCHAIN:-}" ] || sign_args+=(--keychain "$PERSONA_SIGNING_KEYCHAIN")
    codesign "${sign_args[@]}" "$1"
  else
    # No timestamp: the signature is for this Mac's permissions, not a distribution, and a local build needs no network.
    codesign --force --sign "$7" --timestamp=none "$1"
  fi
}
screen_bundle() { helper_bundle "$1" "$2" PersonaScreen "$PKG/PersonaScreen-Info.plist" __SCREEN_BUNDLE_ID__ "$3" "${4:--}"; }
input_bundle() { helper_bundle "$1" "$2" PersonaInput "$INPUT_PKG/PersonaInput-Info.plist" __INPUT_BUNDLE_ID__ "$3" "${4:--}"; }
# verify_helper <screen|input>: two clean builds from copies at two different paths, ad-hoc signed: the same executable
# and the same signature.
verify_helper() {
  local which=$1 work arch out=() hashes=() name product pkg sources
  case "$which" in
    screen) name="Persona Screen"; product=PersonaScreen; pkg=apple/PersonaLink; sources=("${SCREEN_SOURCES[@]}") ;;
    input) name="Persona Input"; product=PersonaInput; pkg=apple/PersonaLink/Input; sources=("${INPUT_SOURCES[@]}") ;;
  esac
  work=$(mktemp -d "${TMPDIR:-/tmp}/$product-verify.XXXXXX")
  _register_cleanup "$work"
  arch=$(uname -m)
  for copy in first "second copy"; do
    local root="$work/$copy/repo" path bin
    for path in "${sources[@]}"; do
      mkdir -p "$root/$(dirname "$path")"
      rsync -a --exclude .build --exclude build "$ROOT/$path" "$root/$(dirname "$path")/"
    done
    bin=$(swift_build_helper "$root/$pkg" "$work/$copy/scratch" "$product" "$arch")
    "${which}_bundle" "$work/$copy/$name.app" "$bin" "example.persona.link.$which"
    out+=("$(shasum -a 256 < "$bin" | cut -c1-16)")
    hashes+=("$(codesign -dvvv "$work/$copy/$name.app" 2>&1 | sed -n 's/^CDHash=//p')")
  done
  rm -rf "$work"
  if [ "${out[0]}" = "${out[1]}" ] && [ "${hashes[0]}" = "${hashes[1]}" ] && [ -n "${hashes[0]}" ]; then
    echo "verify-$which: same executable ${out[0]} and cdhash ${hashes[0]} from two paths"
  else
    echo "verify-$which: DIFFERENT executable ${out[0]} / ${out[1]}, cdhash ${hashes[0]} / ${hashes[1]}"
    return 1
  fi
}

# menu_app <archs…>: the menu bar App's executable, resources and Info.plist in $APP (its helpers come after).
menu_app() {
  # xcodebuild builds the Swift package (swift build's default backend can't find the developer directory everywhere).
  (cd "$APP_PKG" && xcodebuild -quiet -scheme PersonaLink -configuration Release -derivedDataPath "$OUT/dd" \
    -destination 'generic/platform=macOS' ARCHS="$*" ONLY_ACTIVE_ARCH=NO build)
  local products="$OUT/dd/Build/Products/Release"
  mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
  cp "$products/PersonaLink" "$APP/Contents/MacOS/PersonaLink"
  # The String Catalog's and icons' resource bundle (Package.swift), in Contents/Resources where Bundle.module looks.
  cp -R "$products/PersonaLink_PersonaLink.bundle" "$APP/Contents/Resources/"
  local sparkle_fw=""
  for candidate in \
    "$products/Sparkle.framework" \
    "$products/PackageFrameworks/Sparkle.framework" \
    "$OUT/dd/SourcePackages/artifacts/sparkle/Sparkle/Sparkle.xcframework/macos-arm64_x86_64/Sparkle.framework" \
    "$APP_PKG/.build/artifacts/sparkle/Sparkle/Sparkle.xcframework/macos-arm64_x86_64/Sparkle.framework"; do
    if [ -d "$candidate" ]; then
      sparkle_fw="$candidate"
      break
    fi
  done
  if [ -z "$sparkle_fw" ]; then
    sparkle_fw="$(find "$OUT/dd" -maxdepth 8 -type d -name 'Sparkle.framework' 2>/dev/null | head -n 1 || true)"
  fi
  if [ -z "$sparkle_fw" ] || [ ! -d "$sparkle_fw" ]; then
    echo "PersonaLink: Sparkle.framework was not found under $OUT/dd or $APP_PKG/.build" >&2
    exit 1
  fi
  mkdir -p "$APP/Contents/Frameworks"
  rm -rf "$APP/Contents/Frameworks/Sparkle.framework"
  ditto "$sparkle_fw" "$APP/Contents/Frameworks/Sparkle.framework"
  if ! command -v otool >/dev/null 2>&1 || ! command -v install_name_tool >/dev/null 2>&1; then
    echo "PersonaLink: otool and install_name_tool are required to embed Sparkle.framework" >&2
    exit 1
  fi
  if ! otool -l "$APP/Contents/MacOS/PersonaLink" | grep -q '@executable_path/../Frameworks'; then
    install_name_tool -add_rpath '@executable_path/../Frameworks' "$APP/Contents/MacOS/PersonaLink"
  fi
  if ! otool -l "$APP/Contents/MacOS/PersonaLink" | grep -q '@executable_path/../Frameworks'; then
    echo "PersonaLink: failed to configure @executable_path/../Frameworks rpath" >&2
    exit 1
  fi
  # xcodebuild links the package with the SDK version left at the deployment target (vtool -show-build: sdk 15.0),
  # and macOS keeps an app linked against an old SDK in the old look: a square, bordered menu bar panel instead of
  # the system's own on macOS 26 and later (docs/lessons/macos.md). Record the SDK it was really built against.
  local minos sdk
  minos=$(/usr/libexec/PlistBuddy -c 'Print LSMinimumSystemVersion' "$APP_PKG/Info.plist")
  sdk=$(xcrun --sdk macosx --show-sdk-version)
  vtool -set-build-version macos "$minos" "$sdk" -replace -output "$APP/Contents/MacOS/PersonaLink" "$APP/Contents/MacOS/PersonaLink" 2>/dev/null
  if vtool -show-build "$APP/Contents/MacOS/PersonaLink" | awk '$1 == "sdk" { print $2 }' | grep -qvx "$sdk"; then
    echo "PersonaLink: the SDK version is not $sdk after vtool" >&2; exit 1
  fi
  local bundle_version="${PERSONA_LINK_VERSION:-0.1}"
  local bundle_build="${PERSONA_LINK_BUILD:-$(date +%Y%m%d%H%M)}"
  local feed_url="${PERSONA_LINK_SPARKLE_FEED_URL:-}"
  local ed_key="${PERSONA_LINK_SPARKLE_PUBLIC_ED_KEY:-${SPARKLE_PUBLIC_ED_KEY:-}}"
  LINK_PLIST_SRC="$APP_PKG/Info.plist" LINK_PLIST_DST="$APP/Contents/Info.plist" \
  LINK_BUNDLE_ID="$ID" LINK_VERSION="$bundle_version" LINK_BUILD="$bundle_build" \
  LINK_FEED_URL="$feed_url" LINK_ED_KEY="$ed_key" python3 - <<'PY'
import os
from pathlib import Path
text = Path(os.environ["LINK_PLIST_SRC"]).read_text(encoding="utf-8")
replacements = {
    "__BUNDLE_ID__": os.environ["LINK_BUNDLE_ID"],
    "__VERSION__": os.environ["LINK_VERSION"],
    "__BUILD__": os.environ["LINK_BUILD"],
    "__SPARKLE_FEED_URL__": os.environ["LINK_FEED_URL"],
    "__SPARKLE_PUBLIC_ED_KEY__": os.environ["LINK_ED_KEY"],
}
for k, v in replacements.items():
    text = text.replace(k, v)
Path(os.environ["LINK_PLIST_DST"]).write_text(text, encoding="utf-8")
PY
  # Finder's icon: the Mac icon (scripts/assets/make_icon.py link) at the sizes an .icns holds.
  local set="$OUT/AppIcon.iconset"
  rm -rf "$set"
  mkdir -p "$set"
  for s in 16 32 128 256; do
    sips -z $s $s "$APP_PKG/AppIcon.png" --out "$set/icon_${s}x${s}.png" >/dev/null
    sips -z $((s * 2)) $((s * 2)) "$APP_PKG/AppIcon.png" --out "$set/icon_${s}x${s}@2x.png" >/dev/null
  done
  iconutil -c icns "$set" -o "$APP/Contents/Resources/AppIcon.icns"
  rm -rf "$set"
}

sign_release_bundle() {
  local identity="$1" screen="$2" input="$3"
  local common=(--force --sign "$identity" --options runtime --timestamp)
  [ -z "${PERSONA_SIGNING_KEYCHAIN:-}" ] || common+=(--keychain "$PERSONA_SIGNING_KEYCHAIN")

  local sparkle="$APP/Contents/Frameworks/Sparkle.framework"
  [ -d "$sparkle" ] || { echo "PersonaLink: missing embedded Sparkle.framework for release signing" >&2; exit 1; }
  local sparkle_cur="$sparkle/Versions/Current"
  for required in \
    "$sparkle_cur/XPCServices/Downloader.xpc" \
    "$sparkle_cur/XPCServices/Installer.xpc" \
    "$sparkle_cur/Updater.app" \
    "$sparkle_cur/Autoupdate"; do
    [ -e "$required" ] || { echo "PersonaLink: missing Sparkle component for release signing: $required" >&2; exit 1; }
  done

  codesign "${common[@]}" --preserve-metadata=entitlements "$sparkle_cur/XPCServices/Downloader.xpc"
  codesign "${common[@]}" --preserve-metadata=entitlements "$sparkle_cur/XPCServices/Installer.xpc"
  codesign "${common[@]}" "$sparkle_cur/Autoupdate"
  codesign "${common[@]}" "$sparkle_cur/Updater.app"
  codesign "${common[@]}" "$sparkle"
  codesign --verify --strict --verbose=2 "$sparkle"
  local dl_entitlements=""
  dl_entitlements="$(codesign -d --entitlements - --xml "$sparkle_cur/XPCServices/Downloader.xpc")"
  if ! grep -q 'com.apple.security.network.client' <<< "$dl_entitlements"; then
    echo "PersonaLink: Downloader.xpc is missing com.apple.security.network.client entitlement after signing" >&2
    exit 1
  fi

  codesign "${common[@]}" --identifier "$ID.helper" "$APP/Contents/Helpers/persona-link"
  codesign "${common[@]}" --identifier "$ID.persona-node" "$APP/Contents/Helpers/persona-node"
  codesign "${common[@]}" "$screen"
  codesign "${common[@]}" "$input"
  codesign "${common[@]}" --identifier "$ID" "$APP"
}

build() {
  local version archs=() helpers=() nodes=()
  link_id
  if [ -n "${PERSONA_LINK_VERSION:-}" ]; then
    version="$PERSONA_LINK_VERSION"
  else
    version="$(git describe --tags --match 'v[0-9]*' --always --dirty)-$(date +%Y%m%d%H%M)"
  fi
  if [ "${UNIVERSAL:-}" = 1 ]; then archs=(arm64 x86_64); else archs=("$(uname -m)"); fi
  mkdir -p "$OUT"
  # The runtime packages persona-node carries, the Claude Code plugin among them (docs/operations/link.md "Claude Code
  # plugin"); without this the node builds with none and says the plugin is unavailable.
  (cd server && go generate ./internal/runtimepkg)
  for a in "${archs[@]}"; do
    local goarch=$a
    [ "$a" = x86_64 ] && goarch=amd64
    (cd server && GOOS=darwin GOARCH=$goarch CGO_ENABLED=0 go build -buildvcs=false -tags "$(cat build-tags.txt)" -trimpath \
      -ldflags "-s -w -X main.version=$version" -o "$OUT/persona-link-$a" ./cmd/persona-link)
    helpers+=("$OUT/persona-link-$a")
    # The resident node the independent installer can set up (persona-link node install --node-bin).
    (cd server && GOOS=darwin GOARCH=$goarch CGO_ENABLED=0 go build -buildvcs=false -tags "$(cat build-tags.txt)" -trimpath \
      -ldflags "-s -w -X main.version=$version" -o "$OUT/persona-node-$a" ./cmd/persona-node)
    nodes+=("$OUT/persona-node-$a")
  done
  local identity screen="$APP/Contents/Helpers/Persona Screen.app" input="$APP/Contents/Helpers/Persona Input.app"
  identity=$(signing_identity "${1:-}")
  if [ "${PERSONA_LINK_RELEASE_SIGNING:-0}" = 1 ] && { [ -z "$identity" ] || [ "$identity" = "-" ]; }; then
    echo "Persona Link release signing requires PERSONA_LINK_SIGNING_IDENTITY" >&2
    exit 2
  fi
  rm -rf "$APP"
  menu_app "${archs[@]}"
  mkdir -p "$APP/Contents/Helpers"
  lipo -create "${helpers[@]}" -output "$APP/Contents/Helpers/persona-link"
  lipo -create "${nodes[@]}" -output "$APP/Contents/Helpers/persona-node"
  local screen_bin input_bin
  screen_bin=$(screen_binary "${archs[@]}")
  input_bin=$(input_binary "${archs[@]}")
  screen_bundle "$screen" "$screen_bin" "$ID.screen" "$identity"
  input_bundle "$input" "$input_bin" "$ID.input" "$identity"
  mkdir -p "$APP/Contents/Library/LaunchAgents"
  for plist in com.persona.node.agent.plist com.persona.link.agent.plist; do
    sed "s/__BUNDLE_ID__/$ID/g" "$APP_PKG/LaunchAgents/$plist" > "$APP/Contents/Library/LaunchAgents/$plist"
  done
  if [ "${PERSONA_LINK_RELEASE_SIGNING:-0}" = 1 ]; then
    sign_release_bundle "$identity" "$screen" "$input"
  else
    # The app and both service programs carry the same local identity as the permission-bearing helpers.
    codesign --force --sign "$identity" --timestamp=none --identifier "$ID.helper" "$APP/Contents/Helpers/persona-link"
    codesign --force --sign "$identity" --timestamp=none --identifier "$ID.persona-node" "$APP/Contents/Helpers/persona-node"
    # The App last, sealing the helpers as they are (no --deep: Persona Screen's and Persona Input's own signatures stay).
    codesign --force --sign "$identity" --timestamp=none --identifier "$ID" "$APP"
  fi
  codesign --verify --strict "$APP/Contents/Helpers/persona-link" "$APP/Contents/Helpers/persona-node" "$screen" "$input" "$APP"
  echo "built $APP ($ID, persona-link $version)"
}

release_bundle() {
  local out_dir="$1"
  [ -n "${PERSONA_LINK_BUNDLE_ID:-}" ] || { echo "release requires PERSONA_LINK_BUNDLE_ID" >&2; exit 2; }
  local identity
  identity=$(signing_identity)
  [ -n "$identity" ] && [ "$identity" != "-" ] || { echo "release requires Developer ID PERSONA_LINK_SIGNING_IDENTITY" >&2; exit 2; }
  local ver="${PERSONA_LINK_VERSION:-}" build_num="${PERSONA_LINK_BUILD:-}"
  [[ "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || { echo "PERSONA_LINK_VERSION must be a semantic version" >&2; exit 2; }
  [[ "$build_num" =~ ^[0-9]+$ ]] || { echo "PERSONA_LINK_BUILD must be numeric" >&2; exit 2; }
  [ -n "${APPLE_API_KEY_ID:-}" ] && [ -n "${APPLE_API_ISSUER:-}" ] || { echo "release requires APPLE_API_KEY_ID and APPLE_API_ISSUER" >&2; exit 2; }
  if [ -z "${APPLE_API_KEY:-}" ] && [ -z "${APPLE_API_KEY_PATH:-}" ]; then
    echo "release requires APPLE_API_KEY or APPLE_API_KEY_PATH" >&2
    exit 2
  fi

  UNIVERSAL=1 PERSONA_LINK_RELEASE_SIGNING=1 build

  mkdir -p "$out_dir"
  out_dir="$(cd "$out_dir" && pwd)"
  local work key_file dmg_stage zip_name zip_path dmg_path notarize_zip
  work=$(mktemp -d "${TMPDIR:-/tmp}/persona-link-release.XXXXXX")
  _register_cleanup "$work"

  if [ -n "${APPLE_API_KEY_PATH:-}" ]; then
    key_file="$APPLE_API_KEY_PATH"
  else
    key_file="$work/AuthKey.p8"
    (umask 077 && printf '%s\n' "$APPLE_API_KEY" > "$key_file")
  fi

  notarize_zip="$work/notarize-app.zip"
  ditto -c -k --keepParent "$APP" "$notarize_zip"
  xcrun notarytool submit "$notarize_zip" --key "$key_file" --key-id "$APPLE_API_KEY_ID" --issuer "$APPLE_API_ISSUER" --wait
  xcrun stapler staple "$APP"
  xcrun stapler validate "$APP"
  spctl --assess --type execute --verbose=2 "$APP"

  zip_name="Persona-Link-$ver-mac-universal.zip"
  zip_path="$out_dir/$zip_name"
  rm -f "$zip_path"
  ditto -c -k --keepParent "$APP" "$zip_path"

  dmg_stage="$work/dmg"
  mkdir -p "$dmg_stage"
  ditto "$APP" "$dmg_stage/Persona Link.app"
  ln -s /Applications "$dmg_stage/Applications"
  dmg_path="$out_dir/Persona-Link-$ver-mac-universal.dmg"
  rm -f "$dmg_path"
  hdiutil create -volname "Persona Link" -srcfolder "$dmg_stage" -ov -format UDZO "$dmg_path"
  local dmg_sign=(--force --sign "$identity" --timestamp)
  [ -z "${PERSONA_SIGNING_KEYCHAIN:-}" ] || dmg_sign+=(--keychain "$PERSONA_SIGNING_KEYCHAIN")
  codesign "${dmg_sign[@]}" "$dmg_path"
  xcrun notarytool submit "$dmg_path" --key "$key_file" --key-id "$APPLE_API_KEY_ID" --issuer "$APPLE_API_ISSUER" --wait
  xcrun stapler staple "$dmg_path"
  xcrun stapler validate "$dmg_path"

  if [ -n "${SPARKLE_EDDSA_PRIVATE_KEY:-}" ] && [ -n "${PERSONA_LINK_DOWNLOAD_BASE_URL:-}" ]; then
    local channel=release appcast_name=appcast.xml
    if [[ "$ver" == *-beta.* ]]; then
      channel=beta
      appcast_name=appcast-beta.xml
    fi
    python3 scripts/release/sparkle_appcast.py generate \
      --archive "$zip_path" \
      --url "${PERSONA_LINK_DOWNLOAD_BASE_URL%/}/$zip_name" \
      --version "$build_num" \
      --short-version "$ver" \
      --channel "$channel" \
      --out "$out_dir/$appcast_name"
  fi
}

# install_bridge: the iPhone helper (persona-iphone-bridge, docs/extensions/iphone-bridge.md "Releases") built for this
# Mac and put at ~/.persona/bin, where the node looks for it. Outside the app bundle: Persona Screen and Persona Input are
# left as they are. Optional: without a Rust toolchain it says so, and the app can install a release's build later.
install_bridge() {
  local out
  out=$(mktemp -d)
  _register_cleanup "$out"
  local plat
  plat="darwin/$(uname -m | sed 's/x86_64/amd64/')"
  local said
  said=$(native/iphone-bridge/release.sh "$out" "$plat" || true)
  if [[ "$said" == *": built"* ]] && [ -x "$out/persona-iphone-bridge-${plat/\//-}" ]; then
    mkdir -p "$HOME/.persona/bin"
    cp "$out/persona-iphone-bridge-${plat/\//-}" "$HOME/.persona/bin/.persona-iphone-bridge.new"
    mv -f "$HOME/.persona/bin/.persona-iphone-bridge.new" "$HOME/.persona/bin/persona-iphone-bridge"
    echo "installed $("$HOME/.persona/bin/persona-iphone-bridge" version) at ~/.persona/bin/persona-iphone-bridge"
  else
    echo "note: the iPhone helper wasn't built here (needs a Rust toolchain); the app can install a release's build"
  fi
  rm -rf "${out:?}"
}

case "${1:-build}" in
  build) build ;;
  release)
    [ -n "${2:-}" ] || { echo "usage: $0 release <out-dir>" >&2; exit 2; }
    release_bundle "$2" ;;
  install)
    build install
    python3 scripts/app/install_mac_link.py "$APP" "/Applications/Persona Link.app"
    pkill -x PersonaLink 2>/dev/null && sleep 1 || true
    # The helpers have stable paths for the node's Persona Screen lookup. launchd owns the connector and its login
    # startup; the menu bar App only shows and pairs it, and starts at login when its menu says so.
    "/Applications/Persona Link.app/Contents/Helpers/persona-link" install --node-bin "/Applications/Persona Link.app/Contents/Helpers/persona-node"
    open "/Applications/Persona Link.app"
    echo "installed Persona Link: /Applications/Persona Link.app (menu bar) and ~/.persona/bin/persona-link (launchd com.persona.link)"
    install_bridge ;;
  snapshot)
    [ -n "${2:-}" ] || { echo "usage: $0 snapshot <dir>" >&2; exit 2; }
    build
    "$APP/Contents/MacOS/PersonaLink" --snapshot "$2"
    ls "$2" ;;
  verify-screen) verify_helper screen ;;
  verify-input) verify_helper input ;;
  *) echo "usage: $0 [build|install|release <out-dir>|snapshot <dir>|verify-screen|verify-input]" >&2; exit 2 ;;
esac
