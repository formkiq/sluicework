#!/usr/bin/python3
"""Actions-only root supervisor; collect allowlisted diagnostics before shutdown."""
import json
import os
from pathlib import Path
import pwd
import runpy
import signal
import sys
import subprocess
import time

assets = Path('/usr/local/libexec/sluicework-docker')
sys.path.insert(0, str(assets))
policy = runpy.run_path(str(assets/'collect.py'))
collect = policy['collect']
delivery = policy['Delivery']()
deadline = None
seen = set()
export_console = False
uploader = None
stopping = False
child = None

def request_stop(*_):
    global stopping
    stopping = True
    if child is not None and child.poll() is None:
        try: os.killpg(child.pid, signal.SIGTERM)
        except OSError: pass

signal.signal(signal.SIGTERM, request_stop)
signal.signal(signal.SIGINT, request_stop)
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
    if config.get('hookGrant') is not None:
        try:
            acknowledged = runpy.run_path(str(assets/'ack_delivery.py'))
            delivery.sink = acknowledged['Outbox']().put
            uploader = subprocess.Popen(['/usr/bin/python3', str(assets/'ack_delivery.py')],
                env={'PATH':'/usr/bin:/bin'}, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, close_fds=True)
        except Exception:
            delivery.sink = None
    child = subprocess.Popen(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/env', '-i',
                              'HOME=/var/lib/sluicework-agent', 'TMPDIR=/var/lib/sluicework-agent/tmp',
                              'PATH=/usr/local/bin:/usr/bin:/bin', '/opt/sluicework-runner/run.sh'], cwd='/opt/sluicework-runner', start_new_session=True, close_fds=True)
    deadline = time.monotonic() + max(1, config['expires']-int(time.time()))
    while child.poll() is None and not stopping:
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
    if uploader is not None:
        try:
            uploader.terminate()
            uploader.wait(timeout=max(0.001, min(1, (deadline or time.monotonic())-time.monotonic())))
        except Exception:
            try: uploader.kill()
            except OSError: pass
    subprocess.run(['/usr/bin/systemctl', 'poweroff', '--no-block'], check=False)
