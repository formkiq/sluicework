#!/bin/bash
# Run manually on a clean disposable stock Ubuntu 24.04 image builder.
set -Eeuo pipefail
umask 077
[[ $(id -u) -eq 0 && ( $# -eq 1 || ( $# -eq 2 && ${2-} == --qualification ) ) ]]
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]]
case $(uname -m) in x86_64|aarch64) ;; *) exit 1 ;; esac
source_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
apt-get update -qq
apt-get install -y --no-install-recommends python3 ca-certificates
bundle=$(mktemp)
trap 'rm -f -- "$bundle"' EXIT
# The reviewed binary must match the dispatcher commit and builder architecture.
"$1" native-image-assets > "$bundle"
python3 "$source_root/infrastructure/spot-native-image/install-runtime.py" --bundle "$bundle"
if [[ $# -eq 2 ]]; then
  "$1" native-image-assets --qualification > "$bundle"
  python3 "$source_root/infrastructure/spot-native-image/install-runtime.py" --qualification --bundle "$bundle"
  printf 'Installed native-qualification-v2; add its separate qualification-version AMI tag only to this disposable trial image.\n'
fi
printf 'Prepared native lifecycle v6 assets; register a fresh private, version-tagged AMI and qualify it before use.\n'
