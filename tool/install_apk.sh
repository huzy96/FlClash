#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$script_dir/.." && pwd)"
cd "$root"

apk=""
device="${ADB_DEVICE:-}"
connect=""
launch=0
launch_package=""
uninstall=0
verify=1
adb_bin="${ADB:-adb}"

usage() {
  cat <<'EOF'
Usage: tool/install_apk.sh [options]

Install an arm64 APK onto a connected Android device with adb. By default it
picks the newest dist/*-android-arm64.apk, falling back to the Flutter build
output.

Options:
  --apk PATH            APK to install (default: newest arm64 build)
  --device SERIAL       adb device to use; default is the only device, or the
                        USB one when a device is reachable over several transports
  --connect HOST:PORT   adb connect to a network device first
  --launch              Launch the app after installing
  --package NAME        Package to launch/verify (default: read from the APK)
  --uninstall           Uninstall the existing package before installing
  --no-verify           Skip the device-side SHA256 comparison
  -h, --help            Show this help.

Environment:
  ADB          adb binary (default: adb on PATH)
  ADB_DEVICE   default device serial

Examples:
  tool/install_apk.sh
  tool/install_apk.sh --device 192.168.1.15:5555 --launch
  tool/install_apk.sh --apk dist/FlClash-0.9.5-android-arm64.apk --uninstall
EOF
}

die() {
  echo "error: $*" >&2
  exit 1
}

while (($#)); do
  case "$1" in
    --apk)
      shift
      (($#)) || die "--apk needs a value"
      apk="$1"
      ;;
    --apk=*) apk="${1#*=}" ;;
    --device)
      shift
      (($#)) || die "--device needs a value"
      device="$1"
      ;;
    --device=*) device="${1#*=}" ;;
    --connect)
      shift
      (($#)) || die "--connect needs a value"
      connect="$1"
      ;;
    --connect=*) connect="${1#*=}" ;;
    --launch) launch=1 ;;
    --package)
      shift
      (($#)) || die "--package needs a value"
      launch_package="$1"
      ;;
    --package=*) launch_package="${1#*=}" ;;
    --uninstall) uninstall=1 ;;
    --no-verify) verify=0 ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      die "unknown argument: $1"
      ;;
  esac
  shift
done

command -v "$adb_bin" >/dev/null 2>&1 || die "adb not found (set ADB=/path/to/adb)"

if [[ -n "$connect" ]]; then
  echo "connecting to $connect"
  "$adb_bin" connect "$connect"
  [[ -n "$device" ]] || device="$connect"
fi

if [[ -z "$device" ]]; then
  device_list="$("$adb_bin" devices | awk 'NR > 1 && $2 == "device" { print $1 }')"
  devices=()
  while IFS= read -r serial; do
    [[ -n "$serial" ]] && devices+=("$serial")
  done <<< "$device_list"
  ((${#devices[@]})) || die "no adb device connected; plug in USB or use --connect HOST:PORT"
  if ((${#devices[@]} == 1)); then
    device="${devices[0]}"
  else
    usb=()
    for serial in "${devices[@]}"; do
      [[ "$serial" == *:* ]] && continue
      [[ "$serial" == *._adb-tls-connect._tcp ]] && continue
      usb+=("$serial")
    done
    if ((${#usb[@]} == 1)); then
      device="${usb[0]}"
    else
      echo "multiple devices attached:" >&2
      printf '  %s\n' "${devices[@]}" >&2
      die "pass --device SERIAL (or set ADB_DEVICE)"
    fi
  fi
fi

state="$("$adb_bin" -s "$device" get-state 2>/dev/null || true)"
[[ "$state" == "device" ]] || die "device '$device' is not online (state: ${state:-unavailable})"

find_apk() {
  local candidate
  candidate="$(ls -t dist/*-android-arm64.apk 2>/dev/null | head -1 || true)"
  if [[ -n "$candidate" ]]; then
    printf '%s\n' "$candidate"
    return 0
  fi
  for candidate in \
    build/app/outputs/flutter-apk/app-arm64-v8a-release.apk \
    build/app/outputs/apk/release/app-arm64-v8a-release.apk; do
    if [[ -f "$candidate" ]]; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
}

if [[ -z "$apk" ]]; then
  apk="$(find_apk)" || die "no arm64 APK found; build one with 'make package-android' or pass --apk"
fi
[[ -f "$apk" ]] || die "APK not found: $apk"
[[ -r "$apk" ]] || die "APK not readable: $apk"
[[ "$apk" == *.apk ]] || die "not an .apk file: $apk"

# aapt comes from the Android SDK and lets us verify/launch without guessing.
package_from_apk() {
  local aapt="" candidate
  for candidate in \
    "${ANDROID_HOME:-}/build-tools/"*/aapt \
    "${ANDROID_SDK_ROOT:-}/build-tools/"*/aapt \
    "$HOME/Library/Android/sdk/build-tools/"*/aapt; do
    [[ -x "$candidate" ]] && aapt="$candidate"
  done
  [[ -n "$aapt" ]] || return 0
  "$aapt" dump badging "$apk" 2>/dev/null |
    sed -n "s/^package: name='\([^']*\)'.*/\1/p" | head -1
}

pkg="$launch_package"
[[ -n "$pkg" ]] || pkg="$(package_from_apk)"
model="$("$adb_bin" -s "$device" getprop ro.product.model 2>/dev/null || echo unknown)"
size="$(du -h "$apk" | awk '{ print $1 }')"
sha="$(shasum -a 256 "$apk" | awk '{ print $1 }')"

echo "device : $model ($device)"
echo "apk    : $apk ($size)"
echo "sha256 : $sha"
if [[ -n "$pkg" ]]; then
  echo "package: $pkg"
fi

if ((uninstall)); then
  [[ -n "$pkg" ]] || die "--uninstall needs a package (pass --package or install an Android SDK with aapt)"
  echo "uninstalling $pkg"
  "$adb_bin" -s "$device" uninstall "$pkg" || true
fi

echo "installing..."
"$adb_bin" -s "$device" install -r "$apk"

if ((verify)) && [[ -n "$pkg" ]]; then
  remote_path="$("$adb_bin" -s "$device" shell pm path "$pkg" 2>/dev/null |
    sed -n 's/^package://p' | head -1)"
  if [[ -n "$remote_path" ]]; then
    remote_sha="$("$adb_bin" -s "$device" shell sha256sum "$remote_path" 2>/dev/null |
      awk '{ print $1 }' || true)"
    if [[ -n "$remote_sha" ]]; then
      if [[ "$remote_sha" == "$sha" ]]; then
        echo "device sha256 matches"
      else
        echo "warning: device sha256 differs: $remote_sha" >&2
      fi
    fi
  fi
fi

if ((launch)); then
  [[ -n "$pkg" ]] || die "--launch needs a package (pass --package or install an Android SDK with aapt)"
  echo "launching $pkg"
  "$adb_bin" -s "$device" shell monkey -p "$pkg" -c android.intent.category.LAUNCHER 1 >/dev/null
fi

echo "done."
