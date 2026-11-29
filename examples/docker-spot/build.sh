#!/bin/bash
# Run from a trusted checked-out source revision, as an ordinary workflow step.
set -Eeuo pipefail
: "${AL2023_IMAGE:?Set a reviewed digest-pinned Amazon Linux 2023 image}"
[[ $AL2023_IMAGE =~ ^public\.ecr\.aws/amazonlinux/amazonlinux@sha256:[a-f0-9]{64}$ ]]
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]]
if [[ -n ${DOCKER_HOST:-} ]]; then [[ $DOCKER_HOST == unix://* ]]; fi
python3 - <<'PY'
import json,subprocess
p=json.loads(subprocess.check_output(['docker','info','--format','{{json .}}']))
assert p['OSType']=='linux' and p['Architecture'] in ('x86_64','amd64')
print('Docker server version:',p['ServerVersion'])
PY
image=sluicework-al2023-trial:local
container=sluicework-al2023-export
cleanup() {
  docker rm -f "$container" >/dev/null 2>&1 || true
  docker image rm -f "$image" >/dev/null 2>&1 || true
}
trap cleanup EXIT
context=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
docker build --platform=linux/amd64 --pull --build-arg "BUILD_IMAGE=$AL2023_IMAGE" --tag "$image" "$context"
docker create --name "$container" "$image"
mkdir -p dist
docker cp "$container:/out/bootstrap" dist/bootstrap
chmod 0755 dist/bootstrap
# Fresh target runtime, no compiler layer or dependency installation is reused.
docker run --platform=linux/amd64 --rm --network=none \
  --mount "type=bind,src=$PWD/dist,dst=/artifact,readonly" \
  "$AL2023_IMAGE" /artifact/bootstrap
