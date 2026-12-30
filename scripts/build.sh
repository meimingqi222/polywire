#!/usr/bin/env bash
# One-command build script for Polywire CLI & Desktop (Wails v3).
#
# Examples:
#   ./scripts/build.sh                              # local CLI + desktop (into bin/ and Polywire.app)
#   ./scripts/build.sh --release                    # packaged artifacts for current OS/arch into dist/
#   ./scripts/build.sh --os all --arch all --release --package
#   ./scripts/build.sh --target cli --os darwin --arch arm64 --out-dir dist
#   SKIP_WEB=1 ./scripts/build.sh                   # reuse existing web/dist
#
# Flags:
#   --target all|cli|desktop   What to build (default: all)
#   --os darwin|linux|windows|all  Target OS (default: host OS; "all" = darwin+linux+windows)
#   --arch arm64|amd64|universal2|all  Target arch (default: host arch; universal2 for darwin; "all" = arm64+amd64)
#   --out-dir DIR              Output dir (default: bin for local build, dist for --release)
#   --release                  Put binaries in DIR with target-suffixed names (or standard names inside packages)
#   --package                  Also produce zip/dmg archives for desktop / tar.gz for CLI
#   --version VER              Version string embedded into ldflags & Info.plist (default: git describe or 0.2.0-dev)
#   --update-manifest          Write update.json into out_dir for the self-updater (implies --release)
#   --skip-web                 Skip frontend build (assumes web/dist already built)
#   --keep-bin                 Also copy local-named binaries (bin/polywire, bin/polywire-desktop) for convenience
#
# Notes:
#   - CLI always builds with CGO_ENABLED=0 (pure Go, zero libc dependency).
#   - Desktop uses Wails v3:
#       darwin: requires macOS + Xcode CLT (CGO_ENABLED=1).
#       linux/windows: builds with -tags purego and CGO_ENABLED=0 (cross-compilable without GTK headers).
set -euo pipefail

root_dir="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root_dir"

host_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$host_os" in
  darwin) host_os="darwin" ;;
  linux) host_os="linux" ;;
  mingw*|msys*|cygwin*) host_os="windows" ;;
  *) echo "unsupported host OS: $host_os" >&2; exit 1 ;;
esac

host_arch_raw="$(uname -m)"
case "$host_arch_raw" in
  x86_64|amd64) host_arch="amd64" ;;
  arm64|aarch64) host_arch="arm64" ;;
  *) host_arch="$host_arch_raw" ;;
esac

target="all"
target_os="$host_os"
target_arch="$host_arch"
release=0
package=0
update_manifest=0
skip_web="${SKIP_WEB:-0}"
keep_bin=1
out_dir=""
version="${VERSION:-}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --target) target="$2"; shift 2 ;;
    --os) target_os="$2"; shift 2 ;;
    --arch) target_arch="$2"; shift 2 ;;
    --out-dir) out_dir="$2"; shift 2 ;;
    --release) release=1; keep_bin=0; shift ;;
    --package) package=1; release=1; shift ;;
    --update-manifest) update_manifest=1; release=1; shift ;;
    --version) version="$2"; shift 2 ;;
    --skip-web) skip_web=1; shift ;;
    --keep-bin) keep_bin=1; shift ;;
    -h|--help)
      sed -n '2,25p' "$0"
      exit 0
      ;;
    *) echo "unknown argument: $1 (use --help)" >&2; exit 2 ;;
  esac
done

if [[ -z "$version" ]]; then
  if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    version="$(git describe --tags --always --dirty 2>/dev/null || echo "0.2.0-dev")"
  else
    version="0.2.0-dev"
  fi
fi
version_clean="${version#v}"

if [[ -z "$out_dir" ]]; then
  if [[ "$release" -eq 1 ]]; then out_dir="dist"; else out_dir="bin"; fi
fi
if [[ "$out_dir" != /* ]]; then out_dir="$root_dir/$out_dir"; fi
mkdir -p "$out_dir"

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }

# 1. Frontend assets (go:embed consumes web/dist)
if [[ "$skip_web" != "1" ]]; then
  log "Building web frontend (bun)"
  if command -v bun >/dev/null 2>&1; then
    (cd web && bun run build)
  elif command -v npm >/dev/null 2>&1; then
    (cd web && npm ci --no-audit --no-fund && npm run build)
  else
    echo "error: neither bun nor npm found" >&2
    exit 1
  fi
fi

ldflags="-s -w -X main.desktopVersion=$version_clean"
cli_ldflags="-s -w -X main.version=$version_clean"

# Expand target OS list
oses=()
if [[ "$target_os" == "all" ]]; then oses=(darwin linux windows); else
  IFS=',' read -ra oses <<< "$target_os"
fi

build_cli() {
  local goos="$1" goarch="$2"
  local suffix=""
  [[ "$goos" == "windows" ]] && suffix=".exe"
  local outfile
  if [[ "$release" -eq 1 || "$goos" != "$host_os" || "$goarch" != "$host_arch" ]]; then
    outfile="$out_dir/polywire-$goos-$goarch$suffix"
  else
    outfile="$out_dir/polywire$suffix"
  fi
  log "Building CLI ($goos/$goarch) -> ${outfile#$root_dir/}"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags "$cli_ldflags" -o "$outfile" ./cmd/polywire

  if [[ "$package" -eq 1 ]]; then
    (cd "$out_dir" && tar -czf "polywire-$version_clean-$goos-$goarch.tar.gz" "$(basename "$outfile")")
  fi
}

build_desktop_darwin() {
  local arch="$1" # arm64, amd64, or universal2
  local tmp_dir
  tmp_dir="$(mktemp -d)"

  if [[ "$arch" == "universal2" ]]; then
    log "Building desktop macOS universal2"
    (cd cmd/polywire-desktop && GOWORK=off CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 \
      go build -trimpath -ldflags "$ldflags" -o "$tmp_dir/arm64" .)
    (cd cmd/polywire-desktop && GOWORK=off CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 \
      go build -trimpath -ldflags "$ldflags" -o "$tmp_dir/amd64" .)
  else
    (cd cmd/polywire-desktop && GOWORK=off CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
      go build -trimpath -ldflags "$ldflags" -o "$tmp_dir/$arch" .)
  fi

  if [[ "$(uname -s)" == "Darwin" ]]; then
    local pkg_args=(--arch "$arch" --out-dir "$out_dir" --version "$version_clean")
    if [[ "$arch" == "universal2" ]]; then
      pkg_args+=(--arm64-bin "$tmp_dir/arm64" --amd64-bin "$tmp_dir/amd64")
    else
      [[ "$arch" == "arm64" ]] && pkg_args+=(--arm64-bin "$tmp_dir/$arch") || pkg_args+=(--amd64-bin "$tmp_dir/$arch")
    fi
    [[ "$package" -eq 1 ]] && pkg_args+=(--dmg)
    bash "$root_dir/scripts/package-macos.sh" "${pkg_args[@]}"

    # Also update local bin/Polywire.app and bin/polywire-desktop for dev convenience
    if [[ "$keep_bin" -eq 1 ]]; then
      if [[ "$out_dir" != "$root_dir/bin" ]]; then
        rm -rf "$root_dir/bin/Polywire.app"
        cp -R "$out_dir/Polywire.app" "$root_dir/bin/Polywire.app"
      fi
      cp "$out_dir/Polywire.app/Contents/MacOS/polywire-desktop" "$root_dir/bin/polywire-desktop"
    fi
    if [[ "$package" -eq 1 ]]; then
      (cd "$out_dir" && ditto -c -k --sequesterRsrc --keepParent "Polywire.app" "Polywire-$version_clean-macos-$arch.zip")
    fi
  else
    echo "warning: cross-built macOS CLI-only; skipping .app packaging on non-macOS host" >&2
  fi
  rm -rf "$tmp_dir"
}

build_desktop_other() {
  local goos="$1" goarch="$2"
  local suffix=""
  [[ "$goos" == "windows" ]] && suffix=".exe"
  local outfile
  if [[ "$release" -eq 1 || "$goos" != "$host_os" || "$goarch" != "$host_arch" ]]; then
    outfile="$out_dir/polywire-desktop-$goos-$goarch$suffix"
  else
    outfile="$out_dir/polywire-desktop$suffix"
  fi
  log "Building desktop ($goos/$goarch, purego) -> ${outfile#$root_dir/}"
  local desktop_ldflags="$ldflags"
  if [[ "$goos" == "windows" ]]; then
    # Build as a GUI-subsystem executable so launching the desktop app does not
    # open an extra console window.
    desktop_ldflags="$ldflags -H=windowsgui"
  fi
  # Wails v3 purego backend: no CGO / GTK dev headers needed at compile time
  (cd cmd/polywire-desktop && GOWORK=off CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -tags purego -trimpath -ldflags "$desktop_ldflags" -o "$outfile" .)

  if [[ "$package" -eq 1 ]]; then
    if [[ "$goos" == "windows" ]] && command -v zip >/dev/null 2>&1; then
      (cd "$out_dir" && zip -q -j "polywire-desktop-$version_clean-$goos-$goarch.zip" "$(basename "$outfile")")
    else
      (cd "$out_dir" && tar -czf "polywire-desktop-$version_clean-$goos-$goarch.tar.gz" "$(basename "$outfile")")
    fi
  fi
}

for o in "${oses[@]}"; do
  arches=()
  if [[ "$target_arch" == "all" ]]; then
    arches=(arm64 amd64)
  else
    IFS=',' read -ra arches <<< "$target_arch"
  fi

  for a in "${arches[@]}"; do
    real_arch="$a"
    [[ "$a" == "universal2" ]] && real_arch="arm64" # placeholder handled below

    if [[ "$target" == "all" || "$target" == "cli" ]]; then
      if [[ "$a" == "universal2" ]]; then
        build_cli "$o" arm64
        build_cli "$o" amd64
      else
        build_cli "$o" "$real_arch"
      fi
    fi

    if [[ "$target" == "all" || "$target" == "desktop" ]]; then
      if [[ "$o" == "darwin" ]]; then
        if [[ "$a" == "universal2" ]]; then
          build_desktop_darwin universal2
        else
          build_desktop_darwin "$a"
        fi
      else
        build_desktop_other "$o" "$a"
      fi
    fi
  done
done

if [[ "$update_manifest" -eq 1 ]]; then
  write_update_manifest() {
    local url_base="$1"
    local version="$2"
    local file name size sha
    local tmp="$out_dir/update.json.tmp"
    {
      printf '{\n'
      printf '  "version": "%s",\n' "$version"
      printf '  "assets": [\n'
      local first=1
      for file in "$out_dir"/*.tar.gz "$out_dir"/*.zip "$out_dir"/*.dmg; do
        [[ -f "$file" ]] || continue
        name="$(basename "$file")"
        size="$(stat -f %z "$file" 2>/dev/null || stat -c %s "$file")"
        if command -v shasum >/dev/null 2>&1; then
          sha="$(shasum -a 256 "$file" | awk '{print $1}')"
        else
          sha="$(sha256sum "$file" | awk '{print $1}')"
        fi
        [[ "$first" -eq 1 ]] || printf ',\n'
        first=0
        printf '    {"name": "%s", "url": "%s/%s", "size": %s, "sha256": "%s"}' \
          "$name" "$url_base" "$name" "$size" "$sha"
      done
      printf '\n  ]\n}\n'
    } > "$tmp"
    mv "$tmp" "$out_dir/update.json"
  }
  if [[ -n "${POLYWIRE_UPDATE_URL_BASE:-}" ]]; then
    write_update_manifest "${POLYWIRE_UPDATE_URL_BASE%/}" "$version_clean"
  elif [[ "${GITHUB_REPOSITORY:-}" == */* && "${GITHUB_REF:-}" == refs/tags/* ]]; then
    write_update_manifest "https://github.com/${GITHUB_REPOSITORY}/releases/download/${GITHUB_REF_NAME}" "$version_clean"
  else
    log "Skipping update.json: set POLYWIRE_UPDATE_URL_BASE or run on a tag"
  fi
fi

log "Done. Outputs in ${out_dir#$root_dir/}/"
ls -lh "$out_dir" | sed -n '2,40p'
