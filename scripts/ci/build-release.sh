#!/usr/bin/env bash
# Build the portable WebDAV CLI and journal utility with the pinned rclone module.
set -euo pipefail
version=${1:?expected v0.0.x}
out=${2:?expected output directory}
if [[ ! $version =~ ^v0\.0\.(0|[1-9][0-9]*)$ ]]; then
  echo "Invalid release tag: $version" >&2
  exit 2
fi
go mod download github.com/rclone/rclone
rclone_dir=$(go list -m -f '{{.Dir}}' github.com/rclone/rclone)
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export CGO_ENABLED=0
for target in darwin-arm64 darwin-amd64 linux-amd64 linux-arm64; do
  export GOOS=${target%-*} GOARCH=${target#*-}
  name="TboxRclone-$version-$target"
  dir="$work/$name"
  mkdir "$dir"
  echo "Building $name"
  go build -trimpath -ldflags "-s -w -X github.com/rclone/rclone/fs.VersionSuffix=TboxRclone-$version" \
    -o "$dir/tboxrclone" ./cmd/tboxrclone
  go build -trimpath -ldflags "-s -w" -o "$dir/tbox-state" ./cmd/tbox-state
  base="https://github.com/NytePlus/TboxRclone/blob/$version"
  sed -e "s|](docs/|]($base/docs/|g" -e "s|](go.mod)|]($base/go.mod)|g" README.md > "$dir/README.md"
  sed -e "s|](\.\./design/|]($base/docs/design/|g" \
      -e "s|](operations\.md|]($base/docs/user/operations.md|g" \
      -e "s|](configuration\.md|]($base/docs/user/configuration.md|g" \
      docs/user/getting-started.md > "$dir/onboarding.md"
  cp "$rclone_dir/COPYING" "$dir/rclone-LICENSE.txt"
  tar -czf "$out/$name.tar.gz" -C "$work" "$name"
done
