#!/usr/bin/env bash
# Backward-compatible wrapper around scripts/package-macos.sh
set -euo pipefail
cd "$(dirname "$0")"
arch="$(uname -m)"
[[ "$arch" == "x86_64" ]] && arch="amd64"
exec bash ../../scripts/package-macos.sh --arch "$arch" --out-dir ../../bin --arm64-bin "../../bin/polywire-desktop" --amd64-bin "../../bin/polywire-desktop"
