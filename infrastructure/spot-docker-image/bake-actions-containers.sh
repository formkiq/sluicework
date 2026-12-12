#!/bin/bash
# Separate overlay image, built from the reviewed shared v10 shell recipe.
# Execute only on a clean disposable Ubuntu 24.04 x64 builder.
set -Eeuo pipefail
source_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
/bin/bash "$source_root/infrastructure/spot-docker-image/bake.sh"
apt-get install -y --no-install-recommends busybox-static
install -m 0555 /bin/busybox /usr/local/share/sluicework/container-busybox
/usr/bin/python3 "$source_root/infrastructure/spot-docker-image/install-container-overlay.py"
asset_root=/usr/local/libexec/sluicework-docker
cc -O2 -Wall -Wextra -Werror -D_FORTIFY_SOURCE=3 -fstack-protector-strong -fPIE -pie -Wl,-z,relro,-z,now \
  -o "$asset_root/worker-launch" "$asset_root/worker-launch.c"
chown root:sluicework-agent "$asset_root/worker-launch"
chmod 4750 "$asset_root/worker-launch"
python3 - <<'PY'
import hashlib,json
from pathlib import Path
p=Path('/etc/sluicework/docker-image.json');m=json.loads(p.read_text())
m['version']='ubuntu24.04-docker29.10.1-actions-v19'
m['workerLaunchSHA256']=hashlib.sha256(Path('/usr/local/libexec/sluicework-docker/worker-launch').read_bytes()).hexdigest()
m['containerProbeSHA256']=hashlib.sha256(Path('/usr/local/share/sluicework/container-busybox').read_bytes()).hexdigest()
p.write_text(json.dumps(m)+'\n')
PY
printf 'Prepared experimental actions-v19 image; real Spot qualification is required before activation.\n'
