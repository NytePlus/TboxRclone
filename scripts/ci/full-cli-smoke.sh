#!/usr/bin/env bash
# Run against a packaged CGO-disabled build, using only temporary local data.
set -euo pipefail
cli=${1:?path to unpacked tboxrclone}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME="$work" RCLONE_CONFIG="$work/empty.conf" RCLONE_PLUGIN_PATH=
touch "$RCLONE_CONFIG"

"$cli" help backends > "$work/backends"
for backend in sjtu local sftp s3 crypt webdav drive onedrive azureblob union; do
  grep -Eq "^[[:space:]]+${backend}[[:space:]]" "$work/backends"
done
for command in sync bisync move purge rcat rcd; do
  "$cli" "$command" --help >/dev/null
done
for service in webdav sftp http s3; do
  "$cli" serve "$service" --help >/dev/null
done
mkdir "$work/source" "$work/target"
printf 'round trip\n' | "$cli" rcat "$work/source/sample"
"$cli" sync "$work/source" "$work/target"
cmp "$work/source/sample" "$work/target/sample"

# No version lookup: even a stock build rejects the invalid version locally.
for command in selfupdate self-update; do
  if "$cli" "$command" --version invalid > "$work/result" 2>&1; then
    echo "unexpected upstream update success" >&2
    exit 1
  fi
  grep -Fq 'TboxRclone cannot self-update' "$work/result"
done
"$cli" selfupdate --check --version v0.0.0 > "$work/check"
grep -Fq 'would install rclone version v0.0.0' "$work/check"

# The pinned loader scans this directory even when Go's plugin.Open is a stub.
mkdir "$work/plugins"
touch "$work/plugins/librcloneplugin_fixture.so"
RCLONE_PLUGIN_PATH="$work/plugins" "$cli" version > "$work/version" 2>&1
grep -Fq 'plugin: not implemented' "$work/version"
