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
verbose=""                       # '' | -v | -vv, forwarded to package.dart
watch="${BUILD_WATCH:-1}"        # 1 = print live build progress while waiting
watch_interval="${BUILD_WATCH_INTERVAL:-20}"
watcher_pid=""

usage() {
  cat <<'EOF'
Usage: tool/install_apk.sh [options]

Build a fresh arm64 APK and install it on a connected Android device with adb.
The build runs `dart tool/package.dart android --arch arm64`; the resulting
dist/*-android-arm64.apk is then installed. Pass --apk to skip the build and
install an existing file.

Options:
  --apk PATH            Install this APK without building it
  --device SERIAL       adb device to use; default is the only device, or the
                        USB one when a device is reachable over several transports
  --connect HOST:PORT   adb connect to a network device first
  --launch              Launch the app after installing
  --package NAME        Package to launch/verify (default: read from the APK)
  --uninstall           Uninstall the existing package before installing
  --no-verify           Skip the device-side SHA256 comparison
  -v, --verbose         Pass -v to the build (prints each Flutter subcommand)
  -vv                   Pass -vv (more build detail)
  --no-watch            Disable the live build progress printer
  --watch-interval N    Seconds between progress lines (default: 20)
  -h, --help            Show this help.

Environment:
  ADB          adb binary (default: adb on PATH)
  ADB_DEVICE   default device serial
  BUILD_WATCH              set to 0 to disable live progress (default: 1)
  BUILD_WATCH_INTERVAL     progress interval in seconds (default: 20)

Notes:
  The quiet "Running Gradle task 'assembleRelease'" step also cross-compiles
  the Rust native assets (cargo/rustc for Android) and resolves Gradle
  dependencies. -v prints the subcommands; the watcher prints which process
  is running and the elapsed build time.

Examples:
  tool/install_apk.sh                       # build, then install over USB
  tool/install_apk.sh --device 192.168.1.15:5555 --launch
  tool/install_apk.sh --apk dist/FlClash-0.9.5-android-arm64.apk --uninstall
EOF
}

die() {
  echo "error: $*" >&2
  exit 1
}

format_duration() {
  local seconds="$1"
  printf '%02d:%02d' "$((seconds / 60))" "$((seconds % 60))"
}

# Gradle's assembleRelease output is quiet for minutes: Flutter cross-compiles
# the Rust native assets and Gradle resolves dependencies. Sample the process
# tree so the wait shows what is actually running.
watch_build() {
  local start=$SECONDS elapsed procs
  while sleep "$watch_interval"; do
    elapsed=$((SECONDS - start))
    printf '\n[build %s] active build processes:\n' "$(format_duration "$elapsed")" >&2
    procs="$(ps -Ao pid=,etime=,command= 2>/dev/null \
      | grep -Ei 'cargo|rustc|gradle|kotlin|dart tool/package' \
      | grep -v grep | cut -c1-140 | head -8 || true)"
    if [[ -n "$procs" ]]; then
      printf '%s\n' "$procs" >&2
    else
      echo '  (none matched - Gradle is likely resolving dependencies)' >&2
    fi
  done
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
    -v | --verbose) verbose="-v" ;;
    -vv) verbose="-vv" ;;
    --no-watch) watch=0 ;;
    --watch) watch=1 ;;
    --watch-interval)
      shift
      (($#)) || die "--watch-interval needs a value"
      watch_interval="$1"
      ;;
    --watch-interval=*) watch_interval="${1#*=}" ;;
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

build_apk() {
  echo "building arm64 APK..."
  local rustup_bin jdk
  rustup_bin="$(brew --prefix rustup 2>/dev/null || true)"
  if [[ -n "$rustup_bin" && -x "$rustup_bin/bin/rustup" ]]; then
    PATH="$rustup_bin/bin:$PATH"
    export PATH
  fi
  if [[ -z "${ANDROID_HOME:-}" && -d "$HOME/Library/Android/sdk" ]]; then
    ANDROID_HOME="$HOME/Library/Android/sdk"
    export ANDROID_HOME
  fi
  if [[ -z "${JAVA_HOME:-}" ]]; then
    jdk="$(brew --prefix openjdk@17 2>/dev/null || true)"
    if [[ -n "$jdk" ]]; then
      JAVA_HOME="$jdk"
      export JAVA_HOME
      PATH="$jdk/bin:$PATH"
      export PATH
    fi
  fi
  local started=$SECONDS code=0
  if [[ "$watch" == "1" ]]; then
    watch_build &
    watcher_pid=$!
  fi
  if env -u HTTP_PROXY -u HTTPS_PROXY -u http_proxy -u https_proxy \
    RUSTUP_TOOLCHAIN="${RUSTUP_TOOLCHAIN:-1.99.0}" \
    PUB_HOSTED_URL="${PUB_HOSTED_URL:-https://pub.flutter-io.cn}" \
    GOPROXY="${GOPROXY:-https://goproxy.cn}" \
    dart tool/package.dart android --arch arm64 ${verbose:+"$verbose"}; then
    code=0
  else
    code=$?
  fi
  if [[ -n "$watcher_pid" ]]; then
    kill "$watcher_pid" 2>/dev/null || true
    wait "$watcher_pid" 2>/dev/null || true
    watcher_pid=""
  fi
  echo "build took $(format_duration $((SECONDS - started)))"
  ((code == 0)) || die "build failed with exit $code"
  apk="$(ls -t dist/*-android-arm64.apk 2>/dev/null | head -1 || true)"
  [[ -n "$apk" ]] || die "build finished but no arm64 APK found in dist/"
}

if [[ -z "$apk" ]]; then
  lock_was_clean=1
  git diff --quiet HEAD -- pubspec.lock || lock_was_clean=0
  cleanup_lock() {
    if [[ -n "$watcher_pid" ]]; then
      kill "$watcher_pid" 2>/dev/null || true
    fi
    if ((lock_was_clean)); then
      git checkout -- pubspec.lock 2>/dev/null || true
    fi
  }
  trap cleanup_lock EXIT
  build_apk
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
