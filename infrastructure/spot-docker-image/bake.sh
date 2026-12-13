#!/bin/bash
# Run ONLY on a clean disposable Ubuntu 24.04 x86-64 image builder. Does not
# launch an EC2 instance or publish an AMI; the operator owns that change set.
set -Eeuo pipefail
[[ $(id -u) == 0 && $(uname -m) == x86_64 ]]
[[ ${GITHUB_ACTIONS:-} != true ]]
for existing_user in runner sluicework-agent; do
  if id "$existing_user" >/dev/null 2>&1; then
    printf 'Refusing an existing runner host; use a clean disposable builder.\n' >&2
    exit 1
  fi
done
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]]
source_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
asset_root=/usr/local/libexec/sluicework-docker
[[ ! -e /opt/sluicework-runner && ! -e /opt/sluicework-worker && ! -e /var/lib/sluicework-docker.img ]]
export DEBIAN_FRONTEND=noninteractive
# Prevent package post-install hooks from starting a privileged Docker service.
[[ ! -e /usr/sbin/policy-rc.d ]]
trap 'rm -f /usr/sbin/policy-rc.d' EXIT
printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d
chmod 0755 /usr/sbin/policy-rc.d
apt-get update -qq
apt-get install -y --no-install-recommends ca-certificates curl gnupg uidmap slirp4netns fuse-overlayfs build-essential e2fsprogs util-linux procps iptables python3 sudo apparmor acl
install -d -m 0755 /etc/apt/keyrings
curl --fail --silent --show-error --proto '=https' --tlsv1.2 https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
fingerprint=$(gpg --batch --show-keys --with-colons /etc/apt/keyrings/docker.asc | awk -F: '$1=="fpr" {print $10; exit}')
[[ $fingerprint == 9DC858229FC7DD38854AE2D88D81803C0EBFCD88 ]]
chmod 0644 /etc/apt/keyrings/docker.asc
printf '%s\n' 'deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable' > /etc/apt/sources.list.d/docker.list
apt-get update -qq
apt-get install -y --no-install-recommends \
  docker-ce=5:29.10.1-1~ubuntu.24.04~noble \
  docker-ce-cli=5:29.10.1-1~ubuntu.24.04~noble \
  docker-ce-rootless-extras=5:29.10.1-1~ubuntu.24.04~noble \
  containerd.io=2.4.2-4~ubuntu.24.04~noble \
  docker-buildx-plugin=0.39.1-1~ubuntu.24.04~noble
apt-mark hold docker-ce docker-ce-cli docker-ce-rootless-extras containerd.io docker-buildx-plugin
for service in docker.service docker.socket containerd.service; do systemctl mask --now "$service"; done
[[ ! -S /run/docker.sock ]]
for user in runner sluicework-agent; do
  if ! id "$user" >/dev/null 2>&1; then
    if [[ $user == runner ]]; then useradd --system --user-group --create-home --home-dir /home/runner --shell /bin/bash "$user"
    else useradd --system --user-group --create-home --home-dir /var/lib/sluicework-agent --shell /usr/sbin/nologin "$user"; fi
  fi
  [[ $(id -u "$user") != 0 ]]
  usermod --gid "$user" --groups '' "$user"
  passwd --lock "$user"
done
# A fixed disjoint range, never root or the listener's host identity.
python3 - "$source_root/internal/awsspot/docker/prepare.py" <<'PY'
import runpy,sys
runpy.run_path(sys.argv[1])['reserve_subordinate_ids']()
PY
install -d -m 0755 "$asset_root" /usr/local/share/sluicework /etc/sluicework
for file in prepare.py probe.py daemon.sh deny-containers.js worker-launch.c probe.c bootstrap.py listen.py supervise.py lifecycle.py; do
  install -m 0555 "$source_root/internal/awsspot/docker/$file" "$asset_root/$file"
done
for file in collect.py ack_delivery.py; do
  install -m 0555 "$source_root/internal/awsspot/containers/$file" "$asset_root/$file"
done
install -m 0555 "$source_root/internal/awsspot/job-start.py" "$asset_root/job-start.py"
cc -O2 -Wall -Wextra -Werror -D_FORTIFY_SOURCE=3 -fstack-protector-strong -fPIE -pie -Wl,-z,relro,-z,now \
  -o "$asset_root/worker-launch" "$asset_root/worker-launch.c"
chown root:sluicework-agent "$asset_root/worker-launch"
chmod 4750 "$asset_root/worker-launch"
cc -static -O2 -Wall -Wextra -Werror -o /usr/local/share/sluicework/docker-probe "$asset_root/probe.c"
chmod 0555 /usr/local/share/sluicework/docker-probe
python3 - "$source_root/internal/awsspot/docker/prepare.py" <<'PY'
import hashlib,json,runpy,sys
from pathlib import Path
assets=Path('/usr/local/libexec/sluicework-docker')
m={'version':'ubuntu24.04-docker29.10.1-v11','dockerVersion':'29.10.1','runnerVersion':'2.338.2','workerProtocol':'anonymous-pipe-spawnclient-v1','probeSHA256':hashlib.sha256(Path('/usr/local/share/sluicework/docker-probe').read_bytes()).hexdigest(),'workerLaunchSHA256':hashlib.sha256((assets/'worker-launch').read_bytes()).hexdigest()}
m.update(runpy.run_path(sys.argv[1])['validate_no_sudo']())
p=Path('/etc/sluicework/docker-image.json');p.write_text(json.dumps(m)+'\n');p.chmod(0o644)
PY
systemctl daemon-reload
# Package-supplied rootlesskit AppArmor policy is retained. No global AppArmor,
# user-namespace, or host networking restriction is disabled by this recipe.
printf 'Prepared reviewed image version ubuntu24.04-docker29.10.1-v11; bake and tag a private AMI before enabling its profile.\n'
