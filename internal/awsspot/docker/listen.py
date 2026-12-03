#!/usr/bin/python3
"""Root supervisor; only the trusted listener can invoke the UID trampoline."""
import json
from pathlib import Path
import subprocess
import time

try:
    config = json.loads(Path('/run/sluicework-spot/config.json').read_text())
    subprocess.run(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/env', '-i',
                    'HOME=/var/lib/sluicework-agent', 'TMPDIR=/var/lib/sluicework-agent/tmp',
                    'PATH=/usr/local/bin:/usr/bin:/bin', '/opt/sluicework-runner/run.sh'],
                   cwd='/opt/sluicework-runner', timeout=max(1, config['expires']-int(time.time())), check=False)
finally:
    subprocess.run(['/usr/bin/systemctl', 'poweroff', '--no-block'], check=False)
