#!/usr/bin/python3
"""Actions-only root supervisor; collect allowlisted diagnostics before shutdown."""
import json
import os
from pathlib import Path
import pwd
import runpy
import subprocess
import time

assets = Path('/usr/local/libexec/sluicework-docker')
policy = runpy.run_path(str(assets/'collect.py'))
collect = policy['collect']
delivery = policy['Delivery']()
deadline = None
seen = set()
export_console = False
uid = pwd.getpwnam('runner').pw_uid


def emit(final=False):
    try:
        records = collect('/home/runner/tmp/.sluicework-hook-diagnostics', uid, seen)
    except Exception:
        records = []
    try:
        delivery.pump(records, final=final, deadline=deadline)
    except Exception:
        pass  # Diagnostics never replace the listener result or delay poweroff.


try:
    config = json.loads(Path('/run/sluicework-spot/config.json').read_text())
    export_console = config.get('hookDiagnosticsConsole') is True
    delivery.enabled = export_console
    child = subprocess.Popen(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/env', '-i',
                              'HOME=/var/lib/sluicework-agent', 'TMPDIR=/var/lib/sluicework-agent/tmp',
                              'PATH=/usr/local/bin:/usr/bin:/bin', '/opt/sluicework-runner/run.sh'], cwd='/opt/sluicework-runner')
    deadline = time.monotonic() + max(1, config['expires']-int(time.time()))
    while child.poll() is None:
        emit()
        if time.monotonic() >= deadline:
            child.kill()
            child.wait(timeout=5)
            break
        try:
            child.wait(timeout=0.5)
        except subprocess.TimeoutExpired:
            pass
finally:
    emit(final=True)
    subprocess.run(['/usr/bin/systemctl', 'poweroff', '--no-block'], check=False)
