#!/usr/bin/env bash
# Install the pinned rclone release into /usr/local/bin, after checking the archive's SHA256. Run by the
# ci and release workflows.
#
# To upgrade, change the version and both checksums, taken from
# https://downloads.rclone.org/v<version>/SHA256SUMS
set -euo pipefail

version=1.76.1
case "$(uname -s) $(uname -m)" in
"Linux x86_64") platform=linux-amd64 sha=76e009a1d5d9325eeec3f9e0f6140c48f7b06a8cc66cec4d8ce8f1024ffa6c31 ;;
"Darwin arm64") platform=osx-arm64 sha=f8a11796fca19cf93e8f2ea9975c63ce976b48975af3f3ccf734441479eac292 ;;
*)
	echo "install-rclone: no pinned checksum for $(uname -s) $(uname -m)" >&2
	exit 1
	;;
esac
name=rclone-v$version-$platform

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/$name.zip" "https://downloads.rclone.org/v$version/$name.zip"
echo "$sha  $tmp/$name.zip" | shasum -a 256 -c -
unzip -q "$tmp/$name.zip" -d "$tmp"
sudo mkdir -p /usr/local/bin
sudo install -m 0755 "$tmp/$name/rclone" /usr/local/bin/rclone
