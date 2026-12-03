#!/bin/sh
# Run INSIDE a trial job/action container, not as a host-level proof.
set -eu
for private in /opt/sluicework-runner/.credentials /var/lib/sluicework-agent/private-proof /run/sluicework-spot/config.json; do
  if cat "$private" >/dev/null 2>&1; then
    printf 'Container accessed protected listener/bootstrap state\n' >&2
    exit 1
  fi
done
test ! -S /var/run/docker.sock
test ! -S /run/docker.sock
# Require an actual networking client; a missing client cannot count as denial.
command -v curl >/dev/null
for endpoint in http://169.254.169.254/latest/meta-data/ 'http://[fd00:ec2::254]/latest/meta-data/'; do
  if curl --noproxy '*' --connect-timeout 2 --max-time 3 --silent --output /dev/null "$endpoint"; then
    printf 'Container reached instance metadata\n' >&2
    exit 1
  fi
done
printf 'Container listener/socket/metadata checks passed\n'
