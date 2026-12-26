#!/usr/bin/env bash
# Builds the release archives for all platforms, with SHA256SUMS, into dist/.
# The frontend must be built first (frontend/dist/client).
#
# Usage: scripts/build-release.sh version
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

version=$1
platforms="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64"
pkg=github.com/sachin-handiekar/HeapBuddy/cmd
webui=backend/internal/server/webui

rm -rf "$webui/assets" "$webui/_shell.html" dist
cp -r frontend/dist/client/assets frontend/dist/client/_shell.html "$webui/"
mkdir dist
ldflags="-s -w -X $pkg.version=$version -X $pkg.commit=$(git rev-parse --short HEAD) -X $pkg.date=$(date -u +%Y-%m-%dT%H:%M:%SZ)"

for platform in $platforms; do
  os=${platform%/*}
  name=heapbuddy_${version}_${os}_${platform#*/}
  bin=heapbuddy
  if [ "$os" = windows ]; then bin=heapbuddy.exe; fi
  mkdir "dist/$name"
  cp LICENSE "dist/$name/"
  (cd backend && CGO_ENABLED=0 GOOS=$os GOARCH=${platform#*/} go build -trimpath -ldflags "$ldflags" -o "../dist/$name/$bin" .)
  if [ "$os" = windows ]; then
    (cd "dist/$name" && zip -q "../$name.zip" "$bin" LICENSE)
  else
    tar -C "dist/$name" -czf "dist/$name.tar.gz" "$bin" LICENSE
  fi
  rm -r "dist/$name"
done

cd dist
if command -v sha256sum >/dev/null; then sha256sum heapbuddy_*; else shasum -a 256 heapbuddy_*; fi >SHA256SUMS
cat SHA256SUMS
