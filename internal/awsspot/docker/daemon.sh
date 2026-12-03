#!/bin/bash
# Root-owned service, manually starts rootless Docker under the job identity.
# No user systemd/D-Bus service is exposed to workflow code. Mapping helpers may
# elevate only during this separate startup, never in the job's NNP process.
set -Eeuo pipefail
exec /usr/sbin/runuser -u runner -- /usr/bin/env -i \
  HOME=/home/runner PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  TMPDIR=/home/runner/tmp XDG_RUNTIME_DIR=/run/sluicework-docker \
  DOCKERD_ROOTLESS_ROOTLESSKIT_NET=slirp4netns \
  DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=true \
  /usr/bin/dockerd-rootless.sh --config-file=/etc/sluicework/docker-daemon.json
